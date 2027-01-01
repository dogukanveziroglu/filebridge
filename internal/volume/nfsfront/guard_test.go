//go:build unix

package nfsfront

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
)

// guardFor is set in the process that is the guard in these tests. It is a folder with the table of mounts, a line for each, and with "open" while a program has a
// file open.
const guardFor = "FILEBRIDGE_TEST_GUARD"

// engineFor is set in a process that is the engine, with the same folder.
const engineFor = "FILEBRIDGE_TEST_ENGINE"

// standsInTests is after how long the guard takes such an engine for one that stands still.
const standsInTests = 3 * time.Second

// guardedMac is the Mac of that process.
type guardedMac struct {
	*fakeMac
	folder string
	one    sync.Mutex // who changes the table
}

func (c *guardedMac) table() (all []line, err error) {
	text, err := os.ReadFile(filepath.Join(c.folder, "table"))
	for i, from := range strings.Fields(string(text)) {
		all = append(all, line{kind: "nfs", from: from, at: from, number: uint32(i), owner: uint32(os.Geteuid())}.understood())
	}
	return all, err
}

func (c *guardedMac) unmount(at string, _ bool) error {
	c.one.Lock()
	defer c.one.Unlock()
	text, err := os.ReadFile(filepath.Join(c.folder, "table"))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.folder, "table"), bytes.ReplaceAll(text, []byte(at+"\n"), nil), 0o600)
}

func (c *guardedMac) hasOpen(writer) bool {
	_, err := os.Stat(filepath.Join(c.folder, "open"))
	return err == nil
}

func (c *guardedMac) isWritten(string) bool {
	_, err := os.Stat(filepath.Join(c.folder, "written"))
	return err == nil
}

// isGuard runs the guard if this process is one. The front starts the program itself for that, and that is the one with the tests here.
func isGuard() bool {
	if slices.Equal(os.Args[1:], []string{"engine", "guard"}) {
		signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		if err := Guard(os.NewFile(3, "the line"), slog.New(slog.NewTextHandler(os.Stderr, nil))); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	folder := os.Getenv(guardFor)
	if folder == "" {
		return false
	}
	if os.Getenv(engineFor) != "" {
		isEngine(folder)
		return true
	}
	f := newFront(slog.New(slog.NewTextHandler(os.Stderr, nil)), Parts{}, &guardedMac{fakeMac: newFakeMac(), folder: folder})
	f.stands = standsInTests
	if err := f.guards(os.NewFile(3, "the line")); err != nil {
		f.log.Error("the guard has failed", "error", err)
		os.Exit(1)
	}
	return true
}

// guardBench is the side of the engine.
type guardBench struct {
	*testing.T
	*keeper
	folder string
	pid    func() int
}

func newGuardBench(t *testing.T) *guardBench {
	folder, err := os.MkdirTemp(socketsIn(), "fb-test-") // that of the test can have a path that is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	b := &guardBench{T: t, folder: folder}
	b.keeper = newKeeper(func() (*exec.Cmd, error) {
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), guardFor+"="+b.folder)
		c.Stderr = os.Stderr
		return c, nil
	}, slog.New(slog.NewTextHandler(t.Output(), nil)))
	b.pid = func() int {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.guard.process.Pid
	}
	b.writesTable("")
	return b
}

func (b *guardBench) writesTable(text string) {
	b.Helper()
	if err := os.WriteFile(filepath.Join(b.folder, "table"), []byte(text), 0o600); err != nil {
		b.Fatal(err)
	}
}

func (b *guardBench) hasMount(from string) bool {
	text, _ := os.ReadFile(filepath.Join(b.folder, "table"))
	return strings.Contains(string(text), from+"\n")
}

// mounts makes a mount with a server that has an answer for every file.
func (b *guardBench) mounts() (from string, s *socket, server *nfs3.Server) {
	b.Helper()
	s, err := listen(b.folder)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	from = "<" + s.path + ">:/word"
	s.Listener.(*net.UnixListener).SetUnlinkOnClose(false) // an engine that is killed deletes nothing
	server = nfs3.Serve(leftListener{s}, answering{}, slog.New(slog.DiscardHandler))
	text, _ := os.ReadFile(filepath.Join(b.folder, "table"))
	b.writesTable(string(text) + from + "\n")
	if err := b.keeps(from, s); err != nil {
		b.Fatal(err)
	}
	return from, s, server
}

// leftListener deletes no socket.
type leftListener struct{ *socket }

func (l leftListener) Close() error { return l.Listener.Close() }

// ends is what the system does with an engine that is killed: all that it has open is closed, and nobody deletes the socket.
func (b *guardBench) ends(servers ...*nfs3.Server) {
	b.mu.Lock()
	guard, mounts := b.guard, b.keeper.mounts
	b.guard, b.keeper.mounts = nil, map[string]*kept{}
	b.mu.Unlock()
	_ = guard.line.Close()
	for _, m := range mounts {
		_ = m.socket.Close()
	}
	for _, s := range servers {
		s.Close()
	}
}

type answering struct{ nfs3.ReadOnly }

func (answering) Mount(context.Context, *nfs3.Caller, string) (nfs3.Handle, error) { return "h", nil }
func (answering) Unmounted(string)                                                 {}
func (answering) GetAttr(context.Context, nfs3.Handle) (*nfs3.Attr, error) {
	return &nfs3.Attr{Type: nfs3.Regular, Size: 7}, nil
}
func (answering) Access(context.Context, *nfs3.Caller, nfs3.Handle, nfs3.Access) (nfs3.Access, *nfs3.Attr, error) {
	return 0, nil, nil
}
func (answering) Lookup(context.Context, nfs3.Handle, string) (nfs3.Lookup, error) {
	return nfs3.Lookup{}, nfs3.ErrNoEnt
}
func (answering) ReadLink(context.Context, nfs3.Handle) (string, *nfs3.Attr, error) {
	return "", nil, nfs3.ErrInval
}
func (answering) Read(context.Context, nfs3.Handle, uint64, uint32) (nfs3.Read, error) {
	return nfs3.Read{IsEnd: true}, nil
}
func (answering) ReadDir(context.Context, nfs3.Handle, uint64, nfs3.Verifier, bool, int) (nfs3.List, error) {
	return nfs3.List{IsEnd: true}, nil
}
func (answering) FSStat(context.Context, nfs3.Handle) (nfs3.FSStat, error) {
	return nfs3.FSStat{}, nil
}
func (answering) FSInfo(context.Context, nfs3.Handle) (nfs3.FSInfo, error) {
	return nfs3.FSInfo{}, nil
}
func (answering) PathConf(context.Context, nfs3.Handle) (nfs3.PathConf, error) {
	return nfs3.PathConf{}, nil
}
func (answering) Write(_ context.Context, _ nfs3.Handle, _ uint64, data []byte, _ nfs3.Stable) (nfs3.Write, error) {
	return nfs3.Write{Count: uint32(len(data)), Committed: nfs3.FileSync}, nil
}

func (b *guardBench) client(s *socket) *nfs3test.Client {
	b.Helper()
	conn, err := net.Dial("unix", s.path)
	if err != nil {
		b.Fatal(err)
	}
	c := nfs3test.New(conn)
	b.Cleanup(c.Close)
	return c
}

// While the engine is there, nobody else answers. After its end every write and every change is an error, a commit has another verifier, so that the client writes
// all of it once more, and whoever reads waits until the mount has gone. Then the socket has gone too.
func TestGuard(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	from, s, server := b.mounts()
	_, other, otherServer := b.mounts()
	known := nfs3.Attr{Type: nfs3.Regular, Mode: 0o600, Size: 12, FileID: 7}
	watching{b.keeper, from}.opens("closed", known)
	watching{b.keeper, from}.opens("known", known)
	watching{b.keeper, from}.closes("closed")
	time.Sleep(100 * time.Millisecond) // until that is on its way
	c := b.client(s)
	c.Again = func() (net.Conn, error) { return net.Dial("unix", s.path) } // as that of the system does it when the engine has gone
	for range 20 {
		if w, err := b.client(s).Write(t.Context(), "h", 0, []byte("text"), nfs3.FileSync); err != nil || w.Count != 4 {
			t.Fatalf("while the engine is there: %+v, %v", w, err)
		}
	}
	ended := time.Now()
	b.ends(server, otherServer)
	if _, err := c.Write(t.Context(), "h", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write: %v", err)
	}
	if _, err := b.client(other).Create(t.Context(), &nfs3.Caller{}, "h", "new", nfs3.Create{}); err != nfs3.ErrIO {
		t.Errorf("a new file in the other mount: %v", err)
	}
	if _, _, err := c.Rename(t.Context(), "h", "a", "h", "b"); err != nfs3.ErrIO {
		t.Errorf("a rename: %v", err)
	}
	if v, _, err := c.Commit(t.Context(), "h", 0, 0); err != nil || v == (nfs3.Verifier{}) {
		t.Errorf("a commit: %x, %v", v, err)
	}
	once := b.client(s) // which does not come again
	// The system asks about a file at the end of its close.
	if attr, err := once.GetAttr(t.Context(), "known"); err != nil || attr.Size != 12 || attr.FileID != 7 {
		t.Errorf("about a file that a program was writing: %+v, %v", attr, err)
	}
	if _, err := once.Write(t.Context(), "known", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write into that: %v", err)
	}
	isSaid := make(chan error, 1)
	go func() { _, err := once.GetAttr(t.Context(), "closed"); isSaid <- err }()
	time.Sleep(100 * time.Millisecond)
	if len(isSaid) > 0 {
		t.Error("whoever looks at another file hears something")
	}
	if _, err := once.Write(t.Context(), "closed", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write into that: %v", err)
	}
	if err := <-isSaid; err != nfs3.ErrIO {
		t.Errorf("and then: %v", err)
	}
	for range 40 { // more than a stranger may ask at the same time
		go once.ReadDir(t.Context(), "h", 0, nfs3.Verifier{}, true, 100)
	}
	waits := make(chan error, 1)
	go func() { _, err := once.GetAttr(t.Context(), "another"); waits <- err }()
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-waits:
		t.Errorf("whoever looks hears %v", err)
	default:
	}
	if _, err := once.SetAttr(t.Context(), &nfs3.Caller{}, "h", nfs3.SetAttr{}, nil); err != nfs3.ErrIO {
		t.Errorf("while others wait: %v", err)
	}
	select {
	case err := <-waits:
		if took := time.Since(ended); err == nil || took < refusesFor || took > guardedFor {
			t.Errorf("whoever looks hears %v after %s", err, took)
		}
	case <-time.After(guardedFor + 5*time.Second):
		t.Fatal("whoever looks waits for ever")
	}
	for end := time.Now().Add(5 * time.Second); b.hasMount(from) || isThere(s.path) || isThere(other.path); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the mounts or their sockets are still there")
		}
	}
}

// Somebody asks for the attributes of a file, and the client has a write of it on its way. If the question has an answer, the client gives the error of the write to
// whoever has asked, and the program that writes hears of none.
func TestGuardSaysNothingOfAFileBeforeItsWrites(t *testing.T) {
	t.Parallel()
	r := newRefuser(map[nfs3.Handle]nfs3.Attr{"written": {Size: 1}, "done": {Size: 2}})
	asks := func(h nfs3.Handle) chan error {
		said := make(chan error, 1)
		go func() { _, err := r.GetAttr(t.Context(), h); said <- err }()
		return said
	}
	first, done := asks("written"), asks("done")
	if _, err := r.Write(t.Context(), "written", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("the write: %v", err)
	}
	if err := <-first; err != nfs3.ErrIO {
		t.Errorf("a question from before the write: %v", err)
	}
	if err := <-asks("written"); err != nfs3.ErrIO {
		t.Errorf("a question after it: %v", err)
	}
	if err := <-done; err != nil { // its close asks for this, and has nothing to write
		t.Errorf("about a file without a write: %v", err)
	}
	// To root, the engine says "denied" where he may not ask. The guard knows of nothing whether it is there, and must not say to anybody that it is not.
	over, end := context.WithCancel(t.Context())
	end()
	_, lookErr := r.Lookup(over, "folder", "a")
	_, attrErr := r.GetAttr(over, "folder")
	if lookErr != nfs3.ErrIO || attrErr != nfs3.ErrIO {
		t.Errorf("about what it does not know: %v, %v", lookErr, attrErr)
	}
}

// The system starts the writes of all files each half minute, does not wait for them, and takes the errors that are there by then. So those come a moment later. But
// nobody hears meanwhile that all is well.
func TestGuardRefusesAWriteOnlyAfterAMoment(t *testing.T) {
	t.Parallel()
	r := newRefuser(map[nfs3.Handle]nfs3.Attr{"file": {Size: 1}})
	began, refused := time.Now(), make(chan error, 1)
	go func() {
		_, err := r.Write(t.Context(), "file", 0, []byte("text"), nfs3.Unstable)
		refused <- err
	}()
	if _, err := r.GetAttr(t.Context(), "file"); err != nfs3.ErrIO || time.Since(began) >= errorTakes {
		t.Errorf("a question after %v: %v", time.Since(began), err)
	}
	if err := <-refused; err != nfs3.ErrIO || time.Since(began) < errorTakes {
		t.Errorf("the write after %v: %v", time.Since(began), err)
	}
}

// The engine has ended before it could find out who has a file open. So the guard waits longer, until somebody has heard an error for it.
func TestGuardWaitsForAFileThatSomebodyHasOpen(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	from, s, server := b.mounts()
	watching{b.keeper, from}.writes(nil)
	watching{b.keeper, from}.opens("file", nfs3.Attr{Type: nfs3.Regular})
	time.Sleep(100 * time.Millisecond) // until that is on its way
	b.ends(server)
	time.Sleep(refusesFor + restsFor + time.Second)
	if !b.hasMount(from) {
		t.Fatal("the mount has gone, and the program does not know that its file is lost")
	}
	if _, err := b.client(s).Write(t.Context(), "file", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write: %v", err)
	}
	for end := time.Now().Add(restsFor + 3*time.Second); b.hasMount(from); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the mount stays")
		}
	}
}

// Two programs were writing when the engine ended, and it had seen only one of them. That one hears an error and closes its file, also a second time that it has
// it open, as a shell and its child do. The other one has heard of nothing yet, so the mount stays.
func TestGuardWaitsForAFileBesideOneThatIsKnown(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	from, s, server := b.mounts()
	w := watching{b.keeper, from}
	w.opens("known", nfs3.Attr{Type: nfs3.Regular})
	w.writes(map[nfs3.Handle][]writer{"known": {{4711, 3}, {4712, 3}}})
	w.opens("other", nfs3.Attr{Type: nfs3.Regular})
	time.Sleep(100 * time.Millisecond) // until that is on its way
	b.ends(server)
	c := b.client(s)
	if _, err := c.Write(t.Context(), "known", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write: %v", err)
	}
	time.Sleep(refusesFor + restsFor + time.Second)
	if !b.hasMount(from) {
		t.Fatal("the mount has gone, and the other program does not know that its file is lost")
	}
	if _, err := c.Write(t.Context(), "other", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write into the other file: %v", err)
	}
	for end := time.Now().Add(restsFor + 3*time.Second); b.hasMount(from); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the mount stays")
		}
	}
}

// The engine has ended before it could find out who has a file open. The client sends by itself what a program has written, and hears the error, and the program does
// not know of it yet. So the mount stays until that has closed its file.
func TestGuardWaitsForAProgramThatHasHeardNothing(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	from, s, server := b.mounts()
	watching{b.keeper, from}.opens("file", nfs3.Attr{Type: nfs3.Regular})
	if err := os.WriteFile(filepath.Join(b.folder, "written"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // until that is on its way
	b.ends(server)
	if _, err := b.client(s).Write(t.Context(), "file", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write: %v", err)
	}
	time.Sleep(refusesFor + restsFor + time.Second)
	if !b.hasMount(from) {
		t.Fatal("the mount has gone, and the program hears at its close that all is well")
	}
	_ = os.Remove(filepath.Join(b.folder, "written"))
	for end := time.Now().Add(3 * time.Second); b.hasMount(from); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the mount stays")
		}
	}
}

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// A program is known that has a file open. The mount stays until it has closed that, and not for ever.
func TestGuardWaitsForWriters(t *testing.T) {
	t.Parallel()
	for _, closes := range []bool{true, false} {
		b := newGuardBench(t)
		from, _, server := b.mounts()
		watching{b.keeper, from}.writes(map[nfs3.Handle][]writer{"file": {{4711, 3}}})
		if err := os.WriteFile(filepath.Join(b.folder, "open"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond) // until that is on its way
		ended := time.Now()
		b.ends(server)
		time.Sleep(refusesFor + 2*time.Second)
		if !b.hasMount(from) {
			t.Fatal("the mount has gone, and the program has the file open")
		}
		if closes {
			_ = os.Remove(filepath.Join(b.folder, "open"))
		}
		for b.hasMount(from) {
			if time.Since(ended) > guardedFor+5*time.Second {
				t.Fatal("the mount stays")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if took := time.Since(ended); (took < guardedFor) != closes {
			t.Errorf("closed: %t, and the mount has gone after %s", closes, took)
		}
	}
}

// Somebody kills the guard. The next one has all that there is, and also what has come since.
func TestGuardIsKilled(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	_, one, server := b.mounts()
	first := b.pid()
	_ = syscall.Kill(first, syscall.SIGKILL)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b.mu.Lock()
		isThere := b.guard != nil && b.guard.process.Pid != first
		b.mu.Unlock()
		if isThere {
			break
		}
		if time.Now().After(end) {
			t.Fatal("nobody starts it again")
		}
	}
	_, two, otherServer := b.mounts()
	if w, err := b.client(one).Write(t.Context(), "h", 0, []byte("text"), nfs3.FileSync); err != nil || w.Count != 4 {
		t.Fatalf("while the engine is there: %+v, %v", w, err)
	}
	b.ends(server, otherServer)
	for _, s := range []*socket{one, two} {
		if _, err := b.client(s).Write(t.Context(), "h", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
			t.Errorf("a write: %v", err)
		}
	}
}

// A mount goes before its line is sent, as when an unmount comes right after the mount, and its socket is closed by then. That is no reason to end the guard: nobody
// would answer for the other mounts until the next one is there.
func TestGuardWithoutTheLineOfAMountThatHasGone(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	_, other, server := b.mounts()
	pid := b.pid()
	s, err := listen(b.folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	file, err := s.Listener.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	m := &kept{guarded: guarded{From: "<" + s.path + ">:/word", Path: s.path}, socket: file, files: map[nfs3.Handle]nfs3.Attr{}, conns: map[int]*os.File{}, given: make(chan error, 1)}
	b.mu.Lock() // nobody sends anything between the two
	b.keeper.mounts[m.From] = m
	b.guard.gets(m)
	b.keeper.forgets(m.From)
	b.mu.Unlock()
	_, _, next := b.mounts() // returns when a guard has all that was said before
	if now := b.pid(); now != pid {
		t.Errorf("the guard was the process %d, and is %d now", pid, now)
	}
	b.ends(server, next)
	if _, err := b.client(other).Write(t.Context(), "h", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write in the other mount after the end of the engine: %v", err)
	}
}

// Without mounts there is no guard, also if the engine goes on.
func TestGuardGoesWithTheLastMount(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	one, _, _ := b.mounts()
	two, _, _ := b.mounts()
	pid := b.pid()
	b.leaves(one)
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("with one mount: %v", err)
	}
	b.leaves(two)
	for end := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the guard is still there")
		}
	}
	if !b.hasMount(one) || !b.hasMount(two) {
		t.Error("the guard has taken a mount of the engine away")
	}
	b.mounts()
	if b.pid() == pid {
		t.Error("the next mount has no guard")
	}
}

// The guard stands still, for example because somebody has stopped it. The engine goes on, and starts another one. Meanwhile somebody shows another server, and has
// to wait for that. The programs in the first folder do not.
func TestGuardStandsStill(t *testing.T) {
	t.Parallel()
	for _, isMounting := range []bool{false, true} {
		b := newGuardBench(t)
		from, _, _ := b.mounts()
		pid := b.pid()
		_ = syscall.Kill(pid, syscall.SIGSTOP)
		mounted := make(chan bool)
		go func() {
			defer close(mounted)
			if isMounting {
				b.mounts()
			}
		}()
		var many []writer
		for i := range 2000 {
			many = append(many, writer{100000 + i, i})
		}
		steps := 0
		for end := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
			watching{b.keeper, from}.writes(map[nfs3.Handle][]writer{"file": many})
			b.mu.Lock()
			isNew := b.guard != nil && b.guard.process.Pid != pid
			b.mu.Unlock()
			if isNew {
				break
			}
			steps++
			if time.Now().After(end) {
				t.Fatal("nobody starts another one")
			}
		}
		if steps < 20 {
			t.Errorf("mounting: %t. The engine could do only %d steps until there was another guard", isMounting, steps)
		}
		<-mounted
	}
}

// Nothing reaches the guard any more, although it is there. It would take the engine for one that stands still, and take the folders away as soon as a program saves.
func TestGuardThatNothingReaches(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	b.every = 100 * time.Millisecond
	start := b.start
	b.start = func() (*exec.Cmd, error) { return exec.Command("sh", "-c", "echo 1 >&3; exec sleep 600"), nil }
	b.mounts()
	first := b.pid()
	b.mu.Lock()
	b.start = start
	_ = b.guard.line.CloseWrite()
	b.mu.Unlock()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b.mu.Lock()
		isNew := b.guard != nil && b.guard.process.Pid != first
		b.mu.Unlock()
		if isNew {
			break
		}
		if time.Now().After(end) {
			_ = syscall.Kill(first, syscall.SIGKILL)
			t.Fatal("nobody starts another one")
		}
	}
	if err := syscall.Kill(first, 0); err == nil {
		t.Error("the one before is still there")
	}
}

// After an update, an engine that still runs starts the guard of another version. Both notice that, and the person hears what to do.
func TestGuardOfAnotherVersion(t *testing.T) {
	t.Parallel()
	ours, its, err := pairOfSockets()
	if err != nil {
		t.Fatal(err)
	}
	defer ours.Close()
	word, itsWord, err := pairOfSockets()
	if err != nil {
		t.Fatal(err)
	}
	defer word.Close()
	defer itsWord.Close()
	ended := make(chan error, 1)
	go func() { ended <- newFront(slog.New(slog.DiscardHandler), Parts{}, newFakeMac()).guards(its) }()
	if err := sendsWith(ours, []byte(`{"speaks":4711}`+"\n"), itsWord); err != nil {
		t.Fatal(err)
	}
	if said, _ := io.ReadAll(ours); string(said) != errReplaced+"\n" {
		t.Errorf("the guard says %q", said)
	}
	if err := <-ended; err == nil || err.Error() != errReplaced {
		t.Errorf("the guard has ended with %v", err)
	}

	b := newGuardBench(t)
	b.start = func() (*exec.Cmd, error) {
		return exec.Command("sh", "-c", `echo "$1" >&3; exit 1`, "sh", errReplaced), nil
	}
	s, err := listen(b.folder)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := b.keeps("<"+s.path+">:/word", s); err == nil || err.Error() != errReplaced {
		t.Errorf("the engine says %v", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.keeper.mounts) > 0 {
		t.Error("the engine goes on with a mount that has not come")
	}
}

// isEngine is an engine in a process of its own, with one mount. It says where its socket is, and at each line that it gets, whether the guard has taken over.
func isEngine(folder string) {
	k := newKeeper(func() (*exec.Cmd, error) {
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), guardFor+"="+folder, engineFor+"=")
		c.Stderr = os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return c, nil
	}, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	k.every = standsInTests / 10
	s, err := listen(folder)
	if err != nil {
		panic(err)
	}
	from := "<" + s.path + ">:/word"
	nfs3.Serve(s, answering{}, slog.New(slog.DiscardHandler))
	if err := os.WriteFile(filepath.Join(folder, "table"), []byte(from+"\n"), 0o600); err != nil {
		panic(err)
	}
	if err := k.keeps(from, s); err != nil {
		panic(err)
	}
	w := watching{k, from}
	if os.Getenv(engineFor) == "saves" {
		w.opens("known", nfs3.Attr{Type: nfs3.Regular})
	}
	k.mu.Lock()
	fmt.Println(s.path, k.guard.process.Pid)
	k.mu.Unlock()
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		for isBusy := true; isBusy; time.Sleep(time.Millisecond) { // until the guard has all, also the last connection
			k.mu.Lock()
			isBusy = k.guard != nil && len(k.guard.outbox)+len(k.guard.sent) > 0
			k.mu.Unlock()
		}
		fmt.Println(w.isTaken())
	}
}

// otherEngine is such a process, as the test sees it.
type otherEngine struct {
	*guardBench
	path   string
	guard  int
	c      *exec.Cmd
	in     io.Writer
	out    *bufio.Reader
	client *nfs3test.Client // which comes again when its connection has ended, as that of the system
}

func (b *guardBench) startsEngine(kind string) *otherEngine {
	b.Helper()
	e := &otherEngine{guardBench: b, c: exec.CommandContext(b.Context(), os.Args[0])}
	e.c.Env = append(os.Environ(), guardFor+"="+b.folder, engineFor+"="+kind)
	e.c.Stderr = os.Stderr
	e.in, _ = e.c.StdinPipe()
	out, _ := e.c.StdoutPipe()
	e.out = bufio.NewReader(out)
	if err := e.c.Start(); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		_ = e.c.Process.Kill()
		_ = e.c.Wait()
		_ = syscall.Kill(e.guard, syscall.SIGCONT)
	})
	if _, err := fmt.Fscan(e.out, &e.path, &e.guard); err != nil {
		b.Fatal(err)
	}
	_, _ = e.out.ReadString('\n')
	conn, err := net.Dial("unix", e.path)
	if err != nil {
		b.Fatal(err)
	}
	e.client = nfs3test.New(conn)
	e.client.Again = func() (net.Conn, error) { return net.Dial("unix", e.path) }
	b.Cleanup(e.client.Close)
	if err := e.write(); err != nil {
		b.Fatalf("while the engine is there: %v", err)
	}
	if e.isTaken() {
		b.Fatal("the guard has taken over from the first moment on")
	}
	return e
}

func (e *otherEngine) write() error {
	_, err := e.client.Write(e.Context(), "known", 0, []byte("text"), nfs3.Unstable)
	return err
}

// signals returns when that has happened: a process can go on for a moment after a STOP.
func (e *otherEngine) signals(s syscall.Signal) {
	e.Helper()
	_ = e.c.Process.Signal(s)
	if s != syscall.SIGSTOP {
		return
	}
	for {
		var is syscall.WaitStatus // whose Stopped is false for a STOP on a Mac
		switch pid, err := syscall.Wait4(e.c.Process.Pid, &is, syscall.WUNTRACED, nil); {
		case err == syscall.EINTR:
		case err != nil || is.Exited() || is.Signaled():
			e.Fatalf("the engine does not stop: %v, %v", is, err)
		case pid == e.c.Process.Pid:
			return
		}
	}
}

// isTaken asks the engine.
func (e *otherEngine) isTaken() bool {
	e.Helper()
	fmt.Fprintln(e.in)
	said, err := e.out.ReadString('\n')
	if err != nil {
		e.Fatal(err)
	}
	return said == "true\n"
}

// The engine is killed or stands still while a program saves. The connection of the client is open in both processes, so it has to end all the same.
func TestGuardTakesTheConnections(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGKILL, syscall.SIGSTOP} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			b := newGuardBench(t)
			e := b.startsEngine("saves")
			written := filepath.Join(b.folder, "written")
			if err := os.WriteFile(written, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			e.signals(signal)
			if signal == syscall.SIGKILL {
				_ = e.c.Wait()
			}
			if err := e.write(); err != nfs3.ErrIO {
				t.Errorf("a write: %v", err)
			}
			if signal == syscall.SIGSTOP {
				// It goes on before the mount has gone. From its first moment on it must not answer any more, or a program would hear that all is well.
				e.signals(syscall.SIGCONT)
				var all sync.WaitGroup
				for range 50 { // side by side, because each one waits for errorTakes
					all.Go(func() {
						conn, err := net.Dial("unix", e.path)
						if err != nil {
							t.Error(err)
							return
						}
						c := nfs3test.New(conn)
						defer c.Close()
						if _, err := c.Write(t.Context(), "known", 0, []byte("text"), nfs3.Unstable); err == nil {
							t.Error("the engine has taken a write after the guard has refused one")
						}
					})
				}
				all.Wait()
				if !e.isTaken() {
					t.Error("the engine does not know that the guard has taken over")
				}
				if err := e.write(); err != nfs3.ErrIO {
					t.Errorf("the next write: %v", err)
				}
			}
			_ = os.Remove(written)
			for end := time.Now().Add(guardedFor + 10*time.Second); b.hasMount(e.path + ">:/word"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the mount stays")
				}
			}
		})
	}
}

// The guard has taken over, and the engine goes on and finds a reason to end it: one of the folders has gone, or a new one waits too long for an answer. As long as
// the guard answers for another folder, nobody may end it: a program would hear there that all is well.
func TestGuardThatHasTakenOverStays(t *testing.T) {
	t.Parallel()
	b := newGuardBench(t)
	b.every = time.Hour // it says nothing, as an engine that stands still
	one, _, _ := b.mounts()
	two, s, _ := b.mounts()
	watching{b.keeper, two}.opens("file", nfs3.Attr{Type: nfs3.Regular})
	b.mu.Lock()
	g := b.guard
	b.mu.Unlock()
	if err := os.WriteFile(filepath.Join(b.folder, "written"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); !(watching{b.keeper, two}.isTaken()); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the guard does not take over")
		}
	}
	b.mu.Lock()
	b.kills(g)
	b.mu.Unlock()
	b.leaves(one)
	c := b.client(s)
	c.Again = func() (net.Conn, error) { return net.Dial("unix", s.path) } // the engine can have taken the first one, and does not answer there
	limited, cancel := context.WithTimeout(t.Context(), 2*guardedFor)      // the socket is still there without the guard, and nobody would answer
	defer cancel()
	if _, err := c.Write(limited, "file", 0, []byte("text"), nfs3.Unstable); err != nfs3.ErrIO {
		t.Errorf("a write in the other folder: %v", err)
	}
}

// Nobody saves, so an engine may stand still for as long as it likes. And when the computer sleeps, both stand still, and it does not matter who is first after that.
func TestGuardLeavesAnEngineAlone(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"idle", "saves"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			b := newGuardBench(t)
			e := b.startsEngine(kind)
			if kind == "saves" {
				_ = syscall.Kill(e.guard, syscall.SIGSTOP)
			}
			e.signals(syscall.SIGSTOP)
			time.Sleep(3 * standsInTests)
			_ = syscall.Kill(e.guard, syscall.SIGCONT)
			time.Sleep(standsInTests / 10)
			e.signals(syscall.SIGCONT)
			time.Sleep(standsInTests)
			if e.isTaken() || !b.hasMount(e.path+">:/word") {
				t.Fatal("the guard has taken over")
			}
			if err := e.write(); err != nil {
				t.Errorf("a write: %v", err)
			}
		})
	}
}

// The next engine leaves the mount to a guard that is still at work.
func TestGuardIsLeftAlone(t *testing.T) {
	t.Parallel()
	b := newMacBench(t)
	s, err := listen(b.sockets)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dead := filepath.Join(filepath.Dir(filepath.Dir(s.path)), socketFolder+"99999999-x")
	if err := os.Rename(filepath.Dir(s.path), dead); err != nil {
		t.Fatal(err)
	}
	at := b.folder("NAS")
	b.mac.add("nfs", "<"+filepath.Join(dead, socketName)+">:/word", at)
	time.AfterFunc(500*time.Millisecond, func() {
		b.mac.mu.Lock()
		defer b.mac.mu.Unlock()
		b.mac.all = nil
	})
	began := time.Now()
	if err := b.CleanUp(at, 0); err != nil || time.Since(began) < 400*time.Millisecond || len(b.mac.unmounted) > 0 {
		t.Errorf("after %s: %v, %q", time.Since(began), err, b.mac.unmounted)
	}
}
