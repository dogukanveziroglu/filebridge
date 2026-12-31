package nfsfront

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// If the engine is killed, macOS gives its mounts up after eight or nine seconds. That is an unmount with force: what the client has not sent is gone, and a
// program that closes its file after that hears that all is well (tried). On Linux it hears an error. So the engine starts a second process before the first mount
// in which programs can write: the guard. It holds the sockets of these mounts from the start, and takes connections only when the engine has gone. Then it
// refuses every write and every change, so that each program hears an error at its next write or its close, and after some seconds it takes the mounts away.
//
// The guard knows no server, no password and no file. It gets the sockets through a pair of sockets that has no name, so nobody else can give it one, or be
// answered by it in place of the engine. It hears of the end of the engine because the system closes the other end of that pair.
//
// An engine that stands still, such as one in a debugger or after Ctrl+Z, is as bad: the client gives it up after 28 seconds. So the engine says all the time that
// it goes on, and if that ends while programs save, the guard takes over. It has the connections of the client too, and ends them, so that the client comes to the
// guard. When the engine goes on after that, it finds the word that the guard has said before, and takes no file for whole any more.

const (
	// standsFor is after how long an engine that says nothing stands still, and standsLooks how often the guard has to find that. The client gives an engine up that
	// does not answer for 28 seconds, and then it is too late.
	standsFor, standsLooks = 15 * time.Second, 5
	// settlesIn is how long what was on its way to the engine can need until it is here, see GetAttr of refuser.
	settlesIn = time.Second
	// guardedFor is how long a mount stays at most after the end of the engine, and refusesFor at least. restsFor is how long nobody may have written before it goes,
	// if no program is known that still has a file open there for writing.
	guardedFor, refusesFor, restsFor = 10 * time.Second, 2 * time.Second, 1500 * time.Millisecond
	// errorTakes is how long the answer to a write waits, see Write of refuser.
	errorTakes = 300 * time.Millisecond
	// passesIn is how long the next engine waits for a guard that is still at work.
	passesIn = guardedFor + 3*time.Second
)

// guarded is what the engine tells the guard, one line for each. With Path comes a socket.
type guarded struct {
	From    string          `json:"from,omitempty"` // by which the table of mounts knows it
	Path    string          `json:"path,omitempty"` // of the socket
	IsGone  bool            `json:"is_gone,omitempty"`
	Writers []guardedWriter `json:"writers,omitempty"` // the programs that have files open there for writing
	// Files are those that programs are writing now, and Closed is one that is no longer such a file.
	Files  []guardedFile `json:"files,omitempty"`
	Closed []byte        `json:"closed,omitempty"`
	// Conn is a new connection of the client by its number, which comes with it, and Ended one that has gone.
	Conn  int `json:"conn,omitempty"`
	Ended int `json:"ended,omitempty"`
	// Beat is said all the time, and the guard says it too. Speaks is the first of all, with the other line, on which the guard says that it takes over.
	Beat   int `json:"beat,omitempty"`
	Speaks int `json:"speaks,omitempty"`
}

// errReplaced is what the guard of another version says.
const errReplaced = "filebridge was replaced by another version while its engine ran. Stop the engine and start it again"

// guardedWriter is a program with the number that a file has for it.
type guardedWriter struct {
	PID  int    `json:"pid"`
	FD   int    `json:"fd"`
	File []byte `json:"file"` // its handle
}

// guardedFile is a file with what the client has to hear about it, see GetAttr of refuser.
type guardedFile struct {
	Handle []byte    `json:"handle"`
	Attr   nfs3.Attr `json:"attr"`
}

// refuser answers in place of a dead engine. Whoever changes something hears an error. Nobody else gets an answer, until the mount has gone: find and rsync take
// an error for a folder without files (tried), and a mirror would delete its copies.
type refuser struct {
	began    time.Time
	last     atomic.Int64 // when somebody has last written or changed something, in nanoseconds
	verifier nfs3.Verifier
	files    map[nfs3.Handle]nfs3.Attr // that programs were writing at the end of the engine

	mu      sync.Mutex
	heard   map[nfs3.Handle]bool // those of them of which a program has heard an error since
	refused map[nfs3.Handle]bool // other files that somebody has written since
	changed chan struct{}        // closed at the next one
}

func newRefuser(files map[nfs3.Handle]nfs3.Attr) *refuser {
	r := &refuser{began: time.Now(), files: files, heard: map[nfs3.Handle]bool{}, refused: map[nfs3.Handle]bool{}, changed: make(chan struct{})}
	r.last.Store(time.Now().UnixNano())
	copy(r.verifier[:], fmt.Sprint(time.Now().UnixNano()))
	return r
}

// refusesFile is refuses for what a program has written into a file.
func (r *refuser) refusesFile(h nfs3.Handle) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.refused
	if _, isKnown := r.files[h]; isKnown {
		in = r.heard
	}
	if !in[h] {
		in[h] = true
		close(r.changed)
		r.changed = make(chan struct{})
	}
	return r.refuses()
}

// isUnknown reports whether there is a file for which no program has heard an error, and of which nobody knows who has it open.
func (r *refuser) isUnknown(writers []guardedWriter) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for file := range r.files {
		if !r.heard[file] && !slices.ContainsFunc(writers, func(w guardedWriter) bool { return nfs3.Handle(w.File) == file }) {
			return true
		}
	}
	return false
}

func (r *refuser) refuses() error {
	r.last.Store(time.Now().UnixNano())
	return nfs3.ErrIO
}

func silent(ctx context.Context) error {
	<-ctx.Done()
	return nfs3.ErrIO
}

func (r *refuser) Mount(context.Context, *nfs3.Caller, string) (nfs3.Handle, error) {
	return "", nfs3.ErrAcces
}
func (r *refuser) Unmounted(string) {}

// GetAttr has an answer for files that programs write. At each close of one, the system asks for its attributes, for those who watch the disk (add_fsevent), and the
// program would wait for that until the mount has gone. The close of its next file would be fine then (tried). What the attributes say is how the file was when
// somebody has begun to write it.
//
// But if a write is an error, so is this. The client goes by the attributes that the file has changed, writes once more what it has of it, and gives the error to
// whoever has asked for them: the program that writes closes the file then, and hears that all is well (read: nfs_getattr_internal; tried). When an engine has stood
// still, the client has writes and questions on their way, and all of them come at once. So in the first second, nobody gets an answer before the writes are there.
func (r *refuser) GetAttr(ctx context.Context, h nfs3.Handle) (*nfs3.Attr, error) {
	var settled <-chan time.Time
	attr, isKnown := r.files[h]
	if isKnown {
		timer := time.NewTimer(time.Until(r.began.Add(settlesIn)))
		defer timer.Stop()
		settled = timer.C
	}
	for {
		r.mu.Lock()
		isRefused, changed := r.refused[h] || r.heard[h], r.changed
		r.mu.Unlock()
		if isRefused {
			return nil, nfs3.ErrIO
		}
		select {
		case <-changed:
		case <-settled:
			return &attr, nil
		case <-ctx.Done():
			return nil, nfs3.ErrIO
		}
	}
}
func (r *refuser) Access(ctx context.Context, _ *nfs3.Caller, _ nfs3.Handle, _ nfs3.Access) (nfs3.Access, *nfs3.Attr, error) {
	return 0, nil, silent(ctx)
}
func (r *refuser) Lookup(ctx context.Context, _ nfs3.Handle, _ string) (nfs3.Lookup, error) {
	return nfs3.Lookup{}, silent(ctx)
}
func (r *refuser) ReadLink(ctx context.Context, _ nfs3.Handle) (string, *nfs3.Attr, error) {
	return "", nil, silent(ctx)
}
func (r *refuser) Read(ctx context.Context, _ nfs3.Handle, _ uint64, _ uint32) (nfs3.Read, error) {
	return nfs3.Read{}, silent(ctx)
}
func (r *refuser) ReadDir(ctx context.Context, _ nfs3.Handle, _ uint64, _ nfs3.Verifier, _ bool, _ int) (nfs3.List, error) {
	return nfs3.List{}, silent(ctx)
}
func (r *refuser) FSStat(ctx context.Context, _ nfs3.Handle) (nfs3.FSStat, error) {
	return nfs3.FSStat{}, silent(ctx)
}
func (r *refuser) FSInfo(ctx context.Context, _ nfs3.Handle) (nfs3.FSInfo, error) {
	return nfs3.FSInfo{}, silent(ctx)
}
func (r *refuser) PathConf(ctx context.Context, _ nfs3.Handle) (nfs3.PathConf, error) {
	return nfs3.PathConf{}, silent(ctx)
}

func (r *refuser) SetAttr(context.Context, *nfs3.Caller, nfs3.Handle, nfs3.SetAttr, *time.Time) (nfs3.Change, error) {
	return nfs3.Change{}, r.refuses()
}

// Write is an error, but not at once. macOS calls sync(2) for all disks each half minute (launchd, tried). That starts every write that the client still has, waits for
// none of them, and takes the error of each file that has one by then, without a word to anybody (read: nfs_vfs_sync, nfs_flush). The client tells an error only once,
// so the program that had written closed its file and heard that all is well (tried). So the error comes when that has gone on.
func (r *refuser) Write(ctx context.Context, h nfs3.Handle, _ uint64, _ []byte, _ nfs3.Stable) (nfs3.Write, error) {
	err := r.refusesFile(h)
	timer := time.NewTimer(errorTakes)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	return nfs3.Write{}, err
}

// Commit says yes, with another verifier. The client tells nobody about an error here. But with another verifier it sends all once more that was not safe, and those
// writes are errors that a program hears.
func (r *refuser) Commit(context.Context, nfs3.Handle, uint64, uint32) (nfs3.Verifier, nfs3.Change, error) {
	_ = r.refuses()
	return r.verifier, nfs3.Change{}, nil
}
func (r *refuser) Create(context.Context, *nfs3.Caller, nfs3.Handle, string, nfs3.Create) (nfs3.Made, error) {
	return nfs3.Made{}, r.refuses()
}
func (r *refuser) MkDir(context.Context, *nfs3.Caller, nfs3.Handle, string, nfs3.SetAttr) (nfs3.Made, error) {
	return nfs3.Made{}, r.refuses()
}
func (r *refuser) SymLink(context.Context, *nfs3.Caller, nfs3.Handle, string, string, nfs3.SetAttr) (nfs3.Made, error) {
	return nfs3.Made{}, r.refuses()
}
func (r *refuser) Remove(context.Context, nfs3.Handle, string) (nfs3.Change, error) {
	return nfs3.Change{}, r.refuses()
}
func (r *refuser) RmDir(context.Context, nfs3.Handle, string) (nfs3.Change, error) {
	return nfs3.Change{}, r.refuses()
}
func (r *refuser) Rename(context.Context, nfs3.Handle, string, nfs3.Handle, string) (_, _ nfs3.Change, err error) {
	return nfs3.Change{}, nfs3.Change{}, r.refuses()
}
func (r *refuser) Link(context.Context, nfs3.Handle, nfs3.Handle, string) (*nfs3.Attr, nfs3.Change, error) {
	return nil, nfs3.Change{}, r.refuses()
}

// Guard is all that the second process does: it takes what the engine says on the line, until that ends.
func Guard(line *os.File, logger *slog.Logger) error {
	return newFront(logger, Parts{}, thisComputer()).guards(line)
}

func (f *front) guards(line *os.File) error {
	c, err := net.FileConn(line)
	_ = line.Close()
	if err != nil {
		return err
	}
	from, ok := c.(*net.UnixConn)
	if !ok {
		return errors.New("the engine starts this process itself")
	}
	defer from.Close()
	g := &guarding{front: f, from: from, mounts: map[string]*kept{}}
	type part struct {
		text  []byte
		files []*os.File
		err   error
	}
	parts := make(chan part)
	go func() {
		for err := error(nil); err == nil; {
			var p part
			p.text, p.files, p.err = receives(from)
			err = p.err
			parts <- p
		}
	}()
	// If the computer has slept, or this process itself has stood still, that is one look more, however long it was. So the engine has had its time too.
	looks := time.NewTicker(f.stands / standsLooks)
	defer looks.Stop()
	for quiet := 0; ; {
		select {
		case p := <-parts:
			quiet = 0
			g.files = append(g.files, p.files...)
			g.text = append(g.text, p.text...)
			if err := g.hears(); err != nil {
				return err
			}
			if p.err == nil {
				continue
			}
			// The engine has ended, whatever the reason.
			if !errors.Is(p.err, io.EOF) {
				f.log.Debug("the line to the engine has broken", "error", p.err)
			}
			if len(g.mounts) == 0 {
				return nil
			}
			f.log.Warn("the engine has ended without an unmount: programs that save in its folders hear an error, and then the folders go", "folders", len(g.mounts))
		case <-looks.C:
			if quiet++; quiet < standsLooks || !g.isSaving() || g.word == nil {
				continue
			}
			if _, err := g.word.Write([]byte("!")); err != nil { // before anything else, see isTaken of keeper
				continue // it has just ended
			}
			f.log.Warn("the engine stands still: programs that save in its folders hear an error, and then the folders go", "folders", len(g.mounts))
			_ = from.Close()
		}
		var all sync.WaitGroup
		for m := range maps.Values(g.mounts) {
			all.Go(func() { f.refusesFor(m) })
		}
		all.Wait()
		return nil
	}
}

// guarding is the guard with what it has heard from the engine.
type guarding struct {
	*front
	from   *net.UnixConn
	word   *os.File
	mounts map[string]*kept
	text   []byte     // that has no end yet
	files  []*os.File // that have come and belong to a line that has not
}

// hears takes the lines that are whole.
func (g *guarding) hears() error {
	for {
		i := slices.Index(g.text, '\n')
		if i < 0 {
			return nil
		}
		var said guarded
		if err := json.Unmarshal(g.text[:i], &said); err != nil {
			return fmt.Errorf("the engine says something that nobody understands: %w", err)
		}
		g.text = g.text[i+1:]
		var file *os.File
		if said.Speaks != 0 || said.Path != "" || said.Conn != 0 {
			if len(g.files) == 0 {
				return errors.New("a line has come without its file")
			}
			file, g.files = g.files[0], g.files[1:]
		}
		m := g.mounts[said.From]
		opens := func(m *kept) {
			for _, one := range said.Files {
				m.files[nfs3.Handle(one.Handle)] = one.Attr
			}
		}
		switch {
		case said.Speaks != 0:
			g.word = file
			if said.Speaks != guardSpeaks {
				_, _ = g.from.Write([]byte(errReplaced + "\n"))
				return errors.New(errReplaced)
			}
		case said.Beat != 0:
			_, _ = fmt.Fprintln(g.from, said.Beat) // or the engine has just ended
		case said.Path != "":
			m = &kept{guarded: said, socket: file, files: map[nfs3.Handle]nfs3.Attr{}, conns: map[int]*os.File{}}
			opens(m)
			g.mounts[said.From] = m
		case m == nil:
			if file != nil {
				_ = file.Close()
			}
		case said.IsGone:
			_ = m.socket.Close()
			for _, one := range m.conns {
				_ = one.Close()
			}
			delete(g.mounts, said.From)
		case said.Conn != 0:
			m.conns[said.Conn] = file
		case said.Ended != 0:
			if one := m.conns[said.Ended]; one != nil {
				_ = one.Close()
				delete(m.conns, said.Ended)
			}
		case said.Writers != nil:
			m.Writers = said.Writers
		case said.Closed != nil:
			delete(m.files, nfs3.Handle(said.Closed))
		default:
			opens(m)
		}
	}
}

// isSaving reports whether an engine that stands still is in the way of a program that saves. Otherwise it may stand still for as long as it likes.
func (g *guarding) isSaving() bool {
	for _, m := range g.mounts {
		if len(m.files) > 0 || g.isWrittenIn(m) {
			return true
		}
	}
	return false
}

// isWrittenIn asks the system whether somebody has a file of a mount open for writing. The client says nothing of a program that has opened one which was there,
// until that has written for five seconds.
func (f *front) isWrittenIn(m *kept) bool {
	all, err := f.os.table()
	i := indexOf(all, m.From)
	return err == nil && i >= 0 && f.os.isWritten(all[i].at)
}

// refusesFor answers for a mount of a dead engine until programs know it, and takes it away.
func (f *front) refusesFor(m *kept) {
	l, err := net.FileListener(m.socket)
	_ = m.socket.Close()
	if err != nil {
		f.log.Error("nobody answers for the folder of an engine that has ended", "error", err)
		return
	}
	began := time.Now()
	writers := slices.DeleteFunc(slices.Clone(m.Writers), func(w guardedWriter) bool { return w.PID == 0 })
	r := newRefuser(m.files)
	server := nfs3.ServeOne(&socket{Listener: l, path: m.Path}, r, f.log)
	defer server.Close()
	for _, one := range m.conns { // the engine that has ended does not end them as long as they are open here
		hangsUp(one)
	}
	// The client sends what a program has written also by itself, after five seconds, and then the program has not heard of the error yet. So as long as the system
	// says that somebody has a file open there for writing, the mount stays, whether the engine has seen that program or not.
	for time.Since(began) < guardedFor {
		time.Sleep(50 * time.Millisecond)
		isQuiet := time.Since(began) >= refusesFor && time.Since(time.Unix(0, r.last.Load())) >= restsFor
		// The engine has had no time to find out who has the others open.
		if isQuiet && !r.isUnknown(writers) && !slices.ContainsFunc(writers, func(w guardedWriter) bool { return f.os.hasOpen(writer{w.PID, w.FD}) }) && !f.isWrittenIn(m) {
			break
		}
	}
	if err := f.away(m.From); err != nil {
		f.log.Error("the folder of an engine that has ended stays", "error", textOf(err))
	}
}

// passes waits for the guard of a dead engine, so that programs hear of its end before the next engine takes the place. It is false if there is none, or if that
// takes too long.
func (f *front) passes(e line) bool {
	if f.os.isAlive(e.pid) || !isHeard(e.socket) {
		return false
	}
	for end := time.Now().Add(passesIn); time.Now().Before(end); time.Sleep(f.busyPause) {
		if all, err := f.os.table(); err == nil && indexOf(all, e.from) < 0 {
			return true
		}
	}
	return false
}
