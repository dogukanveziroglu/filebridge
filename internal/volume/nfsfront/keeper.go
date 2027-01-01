package nfsfront

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

const (
	// guardAnswers is how long a new mount waits until the guard has its socket. After half of that, the guard is taken for one that stands still.
	guardAnswers = 10 * time.Second
	// guardTakes is how long a guard may take nothing of what the engine says, and guardMisses for how many beats it may have no answer.
	guardTakes, guardMisses = 5 * time.Second, 2
	// guardsAgain is the pause before the guard is started anew if it has ended by itself. It gets longer while none comes to work.
	guardsAgain, guardsLate = time.Second, time.Minute
	// beatsEvery is how often the engine says that it goes on. Both processes wake up for that, so it is no more often than it must be.
	beatsEvery = 3 * time.Second
	// guardSpeaks is another number whenever engine and guard would not understand each other any more. After an update, an engine that still runs starts the
	// guard of the next version.
	guardSpeaks = 1
)

// errLate means that the guard has not answered in time. It can be there a moment later.
var errLate = errors.New("the guard has not answered in time")

// keeper is the side of the engine: it starts the guard, and tells it what there is.
type keeper struct {
	start  func() (*exec.Cmd, error)
	log    *slog.Logger
	every  time.Duration // between two beats. Tests change it, and the next one
	within time.Duration // see guardAnswers

	mu         sync.Mutex // nobody waits for the guard with it: programs that save would wait too, in all mounts
	guard      *guardian  // or nil
	isStarting bool
	pause      time.Duration
	mounts     map[string]*kept
	connection int // the number of the last one
}

// kept is a mount with all that the guard has to know of it.
type kept struct {
	guarded
	socket *os.File
	files  map[nfs3.Handle]nfs3.Attr
	conns  map[int]*os.File // the connections of the client

	// These are only for the engine.
	by      *guardian  // who was told of it last
	given   chan error // gets nil as soon as a guard has it
	isGiven bool
	isTaken bool // the guard answers in place of the engine
}

// answers tells whoever waits for the guard with a new mount. Only the first answer counts.
func (m *kept) answers(err error) {
	select {
	case m.given <- err:
	default:
	}
}

// guardian is one process that is the guard. The lock of the keeper is for all that changes.
type guardian struct {
	process *os.Process
	line    *net.UnixConn
	word    *net.UnixConn // the guard says something here before it takes the mounts over, see isTaken

	outbox   []parcel
	poked    chan struct{}
	ended    chan struct{} // closed when the line has ended
	sent     []parcel      // with something to do as soon as the guard has them
	beat     int           // the last one, and the last one with an answer
	heard    int
	said     string // what it has against its work
	isKilled bool   // by the keeper
	hasTaken bool   // over, and its lines have ended
}

// parcel is a line for the guard.
type parcel struct {
	guarded
	with  *os.File // goes along
	mount *kept    // of which this is all
	then  *os.File // is closed when the guard has the line: macOS can lose what is still on its way when the last one who has it closes it
	beat  int      // after which it has it
}

func newKeeper(start func() (*exec.Cmd, error), log *slog.Logger) *keeper {
	return &keeper{start: start, log: log, every: beatsEvery, within: guardAnswers, pause: guardsAgain, mounts: map[string]*kept{}}
}

// keeps gives a socket to the guard, and returns when it has that.
func (k *keeper) keeps(from string, s *socket) error {
	l, ok := s.Listener.(*net.UnixListener)
	if !ok {
		return errors.New("this socket cannot be given to another process")
	}
	file, err := l.File()
	if err != nil {
		return err
	}
	m := &kept{guarded: guarded{From: from, Path: s.path}, socket: file, files: map[nfs3.Handle]nfs3.Attr{}, conns: map[int]*os.File{}, given: make(chan error, 1)}
	k.mu.Lock()
	k.mounts[from] = m
	first := k.guard
	if first != nil {
		first.gets(m)
	} else {
		k.starts(0)
	}
	k.mu.Unlock()
	share := func(c *net.UnixConn) net.Conn { return k.shares(m, c) }
	s.share.Store(&share)

	timer := time.NewTimer(k.within)
	defer timer.Stop()
	half := time.NewTimer(k.within / 2)
	defer half.Stop()
	for {
		select {
		case err = <-m.given:
		case <-half.C:
			k.mu.Lock()
			if first != nil && k.guard == first && !m.isGiven {
				k.kills(first)
			}
			k.mu.Unlock()
			continue
		case <-timer.C:
			err = errLate
		}
		if err != nil {
			k.leaves(from)
		}
		return err
	}
}

// leaves is for a mount that has gone.
func (k *keeper) leaves(from string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.forgets(from)
}

// forgets is leaves for a caller that holds the lock.
func (k *keeper) forgets(from string) {
	m := k.mounts[from]
	if m == nil {
		return
	}
	delete(k.mounts, from)
	_ = m.socket.Close()
	if k.guard == nil {
		return
	}
	if k.isNeeded() {
		k.guard.says(parcel{guarded: guarded{From: from, IsGone: true}})
		return
	}
	k.kills(k.guard) // before it hears that the engine has ended, or it would answer for this mount
	k.guard = nil
}

// isNeeded reports whether there is a mount for a guard. The caller holds the lock.
func (k *keeper) isNeeded() bool {
	for _, m := range k.mounts {
		if !m.isTaken {
			return true
		}
	}
	return false
}

// kills ends a guard, but not one that has taken over: it has to answer until its mounts have gone, and ends by itself then. The caller holds the lock.
func (k *keeper) kills(g *guardian) {
	if g.hasTaken || hasWord(g.word) {
		return
	}
	g.isKilled = true
	_ = g.process.Kill()
}

// shares lets the guard have a connection of the client too, so that it can end it when the engine stands still. It is nil if the guard has taken over.
func (k *keeper) shares(m *kept, c *net.UnixConn) net.Conn {
	file, err := c.File()
	if err != nil { // too many open files, for example. The client comes again
		_ = c.Close()
		return c
	}
	if k.isTaken(m) {
		_, _ = file.Close(), c.Close()
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.connection++
	m.conns[k.connection] = file
	if g := k.guard; g != nil && m.by == g {
		g.says(parcel{guarded: guarded{From: m.From, Conn: k.connection}, with: file})
	}
	return &shared{UnixConn: c, k: k, m: m, number: k.connection}
}

// shared is a connection that the guard has too.
type shared struct {
	*net.UnixConn
	k      *keeper
	m      *kept
	number int
	once   sync.Once
}

// Read has nothing more as soon as the guard has taken over: the client has sent it all once more, and got other answers.
func (c *shared) Read(b []byte) (int, error) {
	n, err := c.UnixConn.Read(b)
	if err == nil && c.k.isTaken(c.m) {
		return 0, io.EOF
	}
	return n, err
}

func (c *shared) Close() (err error) {
	c.once.Do(func() {
		_ = c.CloseRead() // this is for all who have it
		_ = c.CloseWrite()
		err = c.UnixConn.Close()
		c.k.mu.Lock()
		defer c.k.mu.Unlock()
		file := c.m.conns[c.number]
		delete(c.m.conns, c.number)
		if g := c.k.guard; g != nil && c.m.by == g && c.k.mounts[c.m.From] == c.m {
			g.says(parcel{guarded: guarded{From: c.m.From, Ended: c.number}, then: file})
			return
		}
		_ = file.Close()
	})
	return err
}

// isTaken reports whether the guard answers in place of the engine. It says so before it does anything else, and here nobody waits for anything. So if somebody
// has found out that no program has a file open any more, and this is false after that, the guard has refused nothing of that file.
func (k *keeper) isTaken(m *kept) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !m.isTaken && m.by != nil && hasWord(m.by.word) {
		m.isTaken = true
	}
	return m.isTaken
}

// watcher hears what programs do with the files of a mount. Nothing here waits for anything.
type watcher interface {
	writes(all map[nfs3.Handle][]writer) // the programs that have files open there for writing, all of them
	opens(file nfs3.Handle, attr nfs3.Attr)
	closes(file nfs3.Handle)
	isTaken() bool // the guard answers in place of this engine, see isTaken of handler
}

// watching tells the guard of one mount.
type watching struct {
	k    *keeper
	from string
}

func (w watching) tells(change func(m *kept) guarded) {
	w.k.mu.Lock()
	defer w.k.mu.Unlock()
	if m := w.k.mounts[w.from]; m != nil {
		what := change(m)
		what.From = w.from
		if g := w.k.guard; g != nil && m.by == g { // the next guard gets all that there is
			g.says(parcel{guarded: what})
		}
	}
}

func (w watching) writes(all map[nfs3.Handle][]writer) {
	w.tells(func(m *kept) guarded {
		m.Writers = nil
		for file, by := range all {
			for _, one := range by {
				m.Writers = append(m.Writers, guardedWriter{one.pid, one.fd, []byte(file)})
			}
		}
		m.Writers = append(m.Writers, guardedWriter{}) // so that an empty list is something to say. No program has the number 0
		return guarded{Writers: m.Writers}
	})
}

func (w watching) opens(file nfs3.Handle, attr nfs3.Attr) {
	w.tells(func(m *kept) guarded {
		m.files[file] = attr
		return guarded{Files: []guardedFile{{[]byte(file), attr}}}
	})
}

func (w watching) closes(file nfs3.Handle) {
	w.tells(func(m *kept) guarded {
		delete(m.files, file)
		return guarded{Closed: []byte(file)}
	})
}

// isTaken reports whether the guard answers for this mount.
func (w watching) isTaken() bool {
	w.k.mu.Lock()
	m := w.k.mounts[w.from]
	w.k.mu.Unlock()
	return m != nil && w.k.isTaken(m)
}

// says puts a line on its way. The caller holds the lock.
func (g *guardian) says(what parcel) {
	g.outbox = append(g.outbox, what)
	select {
	case g.poked <- struct{}{}:
	default:
	}
}

// gets is says for all that there is of a mount.
func (g *guardian) gets(m *kept) {
	m.by = g
	what := m.guarded
	for file, attr := range m.files {
		what.Files = append(what.Files, guardedFile{[]byte(file), attr})
	}
	g.says(parcel{guarded: what, with: m.socket, mount: m})
	for number, file := range m.conns {
		g.says(parcel{guarded: guarded{From: m.From, Conn: number}, with: file})
	}
}

// starts lets somebody start a guard after a while. The caller holds the lock.
func (k *keeper) starts(after time.Duration) {
	if k.isStarting {
		return
	}
	k.isStarting = true
	time.AfterFunc(after, func() {
		g, c, err := k.launches()
		k.mu.Lock()
		defer k.mu.Unlock()
		k.isStarting = false
		if err != nil {
			k.fails(err)
			return
		}
		go k.looksAfter(g, c)
		if !k.isNeeded() {
			k.kills(g)
			return
		}
		k.guard = g
		for _, m := range k.mounts {
			if !m.isTaken {
				g.gets(m)
			}
		}
		go k.talks(g)
	})
}

// launches starts a process.
func (k *keeper) launches() (*guardian, *exec.Cmd, error) {
	c, err := k.start()
	if err != nil {
		return nil, nil, err
	}
	line, its, err := pairOfSockets()
	if err != nil {
		return nil, nil, err
	}
	defer its.Close()
	word, itsWord, err := pairOfSockets()
	if err != nil {
		_ = line.Close()
		return nil, nil, err
	}
	c.ExtraFiles = []*os.File{its}
	if err = c.Start(); err != nil {
		_, _, _ = line.Close(), word.Close(), itsWord.Close()
		return nil, nil, err
	}
	g := &guardian{process: c.Process, line: line, word: word, poked: make(chan struct{}, 1), ended: make(chan struct{})}
	g.says(parcel{guarded: guarded{Speaks: guardSpeaks}, with: itsWord, then: itsWord})
	return g, c, nil
}

// fails is for a guard that did not come to work. Whoever waits for it hears the reason, and for the others there is another one later. The caller holds the lock.
func (k *keeper) fails(err error) {
	for _, m := range k.mounts {
		if !m.isGiven {
			m.answers(err)
		}
	}
	for _, m := range k.mounts {
		if m.isGiven && !m.isTaken {
			k.log.Error("the process that answers programs after a crash of the engine does not start", "error", err)
			k.starts(k.pause)
			k.pause = min(2*k.pause, guardsLate)
			return
		}
	}
}

// talks sends what the engine has to say, and lets both sides know that the other one goes on. If the computer has slept or stood still, that is one beat more, and
// not all that would have come meanwhile.
func (k *keeper) talks(g *guardian) {
	beats := time.NewTicker(k.every)
	defer beats.Stop()
	asked, missed := 0, 0
	for {
		isDue := false
		select {
		case <-g.poked:
		case <-beats.C:
			isDue = true
		case <-g.ended:
			return
		}
		k.mu.Lock()
		if isDue {
			if missed++; g.heard >= asked {
				missed = 0
			}
			if missed >= guardMisses {
				k.log.Warn("the process that answers programs after a crash of the engine stands still, and another one takes its place", "process", g.process.Pid)
				k.kills(g)
				k.mu.Unlock()
				return
			}
		}
		all := g.outbox
		g.outbox = nil
		for i := range all {
			if all[i].with != nil || all[i].then != nil {
				isNew := all[i]
				isNew.beat = g.beat + 1
				g.sent = append(g.sent, isNew)
			}
		}
		if isDue || len(g.sent) > 0 && g.sent[len(g.sent)-1].beat > g.beat {
			g.beat++
			all = append(all, parcel{guarded: guarded{Beat: g.beat}})
		}
		if isDue {
			asked = g.beat
		}
		k.mu.Unlock()
		if err := g.sends(all); err != nil { // it has ended, or takes nothing
			k.mu.Lock()
			if errors.Is(err, os.ErrDeadlineExceeded) {
				k.kills(g)
			} else if !errors.Is(err, net.ErrClosed) && !g.hasTaken && !hasWord(g.word) { // if it is still there, it would hear nothing more, and take this engine for one that stands still
				_ = g.process.Kill() // which is not isKilled: if it ends by itself all the time, the next one waits
			}
			k.mu.Unlock()
			return
		}
	}
}

// sends writes lines, and those with a file by themselves.
func (g *guardian) sends(all []parcel) error {
	_ = g.line.SetWriteDeadline(time.Now().Add(guardTakes))
	var text []byte
	for _, one := range all {
		line, err := json.Marshal(one.guarded)
		if err != nil {
			return err
		}
		line = append(line, '\n')
		if one.with == nil {
			text = append(text, line...)
			continue
		}
		if len(text) > 0 {
			if _, err := g.line.Write(text); err != nil {
				return err
			}
			text = nil
		}
		if err := sendsWith(g.line, line, one.with); err != nil && !errors.Is(err, os.ErrClosed) { // the mount has just gone, and its line comes too
			return err
		}
	}
	if len(text) == 0 {
		return nil
	}
	_, err := g.line.Write(text)
	return err
}

// looksAfter hears what a guard says, until its line ends. If there are still mounts then, somebody has killed it, and the next one takes its place.
func (k *keeper) looksAfter(g *guardian, c *exec.Cmd) {
	lines := bufio.NewScanner(g.line)
	for lines.Scan() {
		beat, err := strconv.Atoi(lines.Text())
		k.mu.Lock()
		if err != nil {
			g.said = lines.Text()
		} else {
			g.heard = beat
			k.pause = guardsAgain
		}
		for len(g.sent) > 0 && g.sent[0].beat <= g.heard {
			if m := g.sent[0].mount; m != nil && !m.isGiven {
				m.isGiven = true
				m.answers(nil)
			}
			if g.sent[0].then != nil {
				_ = g.sent[0].then.Close()
			}
			g.sent = g.sent[1:]
		}
		k.mu.Unlock()
	}

	k.mu.Lock()
	isTaken := hasWord(g.word)
	g.hasTaken = isTaken
	for _, m := range k.mounts {
		if m.by == g {
			m.isTaken, m.by = m.isTaken || isTaken, nil
		}
	}
	for _, one := range append(g.sent, g.outbox...) {
		if one.then != nil {
			_ = one.then.Close()
		}
	}
	isOurs := k.guard == g
	if isOurs {
		k.guard = nil
	}
	close(g.ended)
	_, _ = g.line.Close(), g.word.Close()
	if isTaken {
		k.log.Error("the engine has stood still for so long that programs which save in its folders have heard an error, and the folders go")
	}
	k.mu.Unlock()
	err := c.Wait() // after a takeover, it goes on for some seconds

	k.mu.Lock()
	defer k.mu.Unlock()
	if !isOurs || k.guard != nil || !k.isNeeded() {
		return
	}
	if g.isKilled {
		k.starts(0)
		return
	}
	if g.heard == 0 {
		if g.said != "" {
			err = errors.New(g.said)
		} else if err == nil {
			err = errors.New("it has ended at once")
		}
		k.fails(err)
		return
	}
	k.log.Warn("the process that answers programs after a crash of the engine has ended, and is started again", "error", err)
	k.starts(k.pause)
}
