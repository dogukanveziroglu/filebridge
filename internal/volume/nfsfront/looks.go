package nfsfront

import (
	"sync"
	"sync/atomic"
	"time"
)

const (
	// mostAtOnce is how many programs are asked about side by side.
	mostAtOnce = 8
	// slowAfter is how long a question about one program counts for that. Whoever has no answer by then waits for a server, and needs no processor: with eight such
	// programs, nobody would ask about the others.
	slowAfter = 100 * time.Millisecond
	// answersIn is how long somebody waits for an answer about one program.
	answersIn = time.Second
)

// looks are questions of one kind to the system about programs. A program can have something open at another server that does not answer, and whoever asks about that
// waits as well, for as long as that is so. If the program starts another one in its place meanwhile, the system says nothing at all about it until then, not even
// that it is there (tried on macOS 26, run 53142337380). Nobody can end such a question, and each one holds a thread of this process. So there is no second one of
// the same kind about the same program.
type looks struct {
	mu   sync.Mutex
	held map[int]int // so many questions about a program have had no answer in time, and have none yet
}

// each asks about each of some programs. It is false if nobody could say something about all of them within limit.
func (l *looks) each(pids []int, limit time.Duration, ask func(pid int)) bool {
	late := make(chan struct{})
	timer := time.AfterFunc(limit, func() { close(late) })
	defer timer.Stop()
	isAll, isLate := len(pids) > 0, false
	open := map[int]bool{}
	places := make(chan struct{}, mostAtOnce)
	var all sync.WaitGroup
asking:
	for _, pid := range pids {
		select {
		case places <- struct{}{}:
		case <-late:
			break asking
		}
		l.mu.Lock()
		isHeld := l.held[pid] > 0
		if !isHeld {
			open[pid] = true
		}
		l.mu.Unlock()
		if isHeld {
			isAll = false
			<-places
			continue
		}
		leaves := sync.OnceFunc(func() { <-places })
		slow := time.AfterFunc(slowAfter, leaves)
		all.Go(func() {
			ask(pid)
			slow.Stop()
			leaves()
			l.mu.Lock()
			defer l.mu.Unlock()
			delete(open, pid)
			if !isLate {
				return
			}
			if l.held[pid]--; l.held[pid] == 0 {
				delete(l.held, pid)
			}
		})
	}
	done := make(chan struct{})
	go func() { all.Wait(); close(done) }()
	select {
	case <-done:
		select {
		case <-late: // perhaps not all of them were asked about
			return false
		default:
			return isAll
		}
	case <-late:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	isLate = true
	if l.held == nil {
		l.held = map[int]int{}
	}
	for pid := range open {
		l.held[pid]++
	}
	return false
}

// finds asks whether something is so for one of some programs. isUnsure: for none of those that have answered within limit, and not all have.
func (l *looks) finds(pids []int, limit time.Duration, ask func(pid int) bool) (is, isUnsure bool) {
	var found atomic.Bool
	isAll := l.each(pids, limit, func(pid int) {
		if ask(pid) {
			found.Store(true)
		}
	})
	is = found.Load()
	return is, !is && !isAll
}

// answerAbout asks something about one program. ok is false if nobody can say it now.
func answerAbout[T any](l *looks, pid int, ask func() T) (is T, ok bool) {
	said := make(chan T, 1)
	if !l.each([]int{pid}, answersIn, func(int) { said <- ask() }) {
		return is, false
	}
	return <-said, true
}
