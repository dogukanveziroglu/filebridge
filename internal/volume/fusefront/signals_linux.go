package fusefront

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
)

const (
	// How long a program that catches INT, QUIT or TERM waits at most, once it got one. Its handler can only run when the call has returned.
	patience = time.Second
	// The kernel tells of a signal once for each call. So the front looks again.
	lookAgain = 100 * time.Millisecond
)

// question is the context of what a program has asked for. It ends when the program is ending, and not with every signal: a timer, a child
// that has ended or a new size of the window would otherwise become an error out of nothing.
//
// Most answers are there at once, so it looks for signals only if somebody wants to wait.
type question struct {
	context.Context // that of the request, which ends with the first signal
	begun           time.Time
	again           <-chan struct{} // if it is closed, the question ends too, because somebody else can answer it now; see read
	once            sync.Once
	ends, answered  chan struct{}
	isOver          atomic.Bool
}

func ask(request context.Context) *question { return &question{Context: request, begun: time.Now()} }

// Done implements context.Context.
func (q *question) Done() <-chan struct{} {
	q.once.Do(func() {
		q.ends, q.answered = make(chan struct{}), make(chan struct{})
		go q.watch()
	})
	return q.ends
}

func (q *question) watch() {
	defer close(q.ends)
	defer q.isOver.Store(true)
	select {
	case <-q.answered:
		return
	case <-q.again:
		return
	case <-q.Context.Done():
	}
	program, _ := fuse.FromContext(q.Context)
	again := time.NewTicker(lookAgain)
	defer again.Stop()
	for !isEnding(program.Pid, time.Since(q.begun)) {
		select {
		case <-q.answered:
			return
		case <-q.again:
			return
		case <-again.C:
		}
	}
}

// Err implements context.Context.
func (q *question) Err() error {
	if q.isOver.Load() {
		return context.Canceled
	}
	return nil
}

// close has to be called when the answer is there.
func (q *question) close() {
	isWatched := true
	q.once.Do(func() { isWatched = false })
	if isWatched {
		close(q.answered)
	}
}

// mask is a set of signals, as the kernel writes it.
type mask uint64

func signals(all ...syscall.Signal) (m mask) {
	for _, s := range all {
		m |= 1 << (s - 1)
	}
	return m
}

var (
	// These only stop a program, or do nothing by default.
	harmless = signals(syscall.SIGSTOP, syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU, syscall.SIGCONT, syscall.SIGCHLD, syscall.SIGURG, syscall.SIGWINCH)
	// With these somebody wants the program to end, also if it does something else before.
	wishes = signals(syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM)
)

// isEnding reports whether a signal is about to end a thread that has waited for some time.
func isEnding(thread uint32, waited time.Duration) bool {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", thread))
	if err != nil {
		// It is gone, or nobody here can see it, and then it must not hang. Without room for another open file, nobody knows it yet.
		return !errors.Is(err, syscall.EMFILE) && !errors.Is(err, syscall.ENFILE)
	}
	return endsWith(string(status), waited)
}

func endsWith(status string, waited time.Duration) bool {
	get := func(name string) mask {
		_, rest, _ := strings.Cut(status, "\n"+name+":\t")
		text, _, _ := strings.Cut(rest, "\n")
		m, _ := strconv.ParseUint(text, 16, 64)
		return mask(m)
	}
	pending := (get("SigPnd") | get("ShdPnd")) &^ (get("SigBlk") | get("SigIgn"))
	return pending&^(get("SigCgt")|harmless) != 0 || waited >= patience && pending&wishes != 0
}
