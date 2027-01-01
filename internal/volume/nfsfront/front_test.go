package nfsfront

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about the front without macOS: what it does with the table of mounts, with programs that are in the way, and with an engine that is dead.
// Those in front_darwin_test.go ask the system itself.

// fakeMac is a computer in memory.
type fakeMac struct {
	mu      sync.Mutex
	all     []line
	number  uint32
	options string
	news    chan struct{}
	pids    map[int]bool

	fails     error                                 // of the table
	coverErr  error                                 // of the held folder
	asked     func()                                // before somebody hears of that
	mounting  func(from, at string) (string, error) // in place of a mount
	going     string                                // somebody is just unmounting this, so the table does not have it
	unmounted []string                              // how it was asked
	busy      func() bool
	unmounts  func(at string) error // before anything else
	programs  []wire.Program
	looks     func()      // before somebody hears of them
	writes    func() bool // isWritten
	refuses   error       // of an unmount with force
	sends     func()      // what the client does before an unmount without force: it sends all that it has
	returns   func()      // before an unmount that has worked says so
}

func newFakeMac() *fakeMac {
	return &fakeMac{number: 40, news: make(chan struct{}, 100), pids: map[int]bool{os.Getpid(): true}}
}

func (c *fakeMac) problem() error { return nil }

func (c *fakeMac) table() ([]line, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(c.all), func(l line) bool { return l.at == c.going }), c.fails
}

func (c *fakeMac) isCovered(folder *volume.Own) (bool, error) {
	if c.asked != nil {
		c.asked()
	}
	at, err := folder.Where()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := errors.Join(err, c.coverErr); err != nil {
		return false, err
	}
	return slices.ContainsFunc(c.all, func(l line) bool { return l.at == at }), nil
}

// goes lets somebody begin to unmount what is at a place, and with "" end that in vain.
func (c *fakeMac) goes(at string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.going = at
	c.tell()
}

func (c *fakeMac) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fails = err
}

// add puts something into the table, as if it were mounted.
func (c *fakeMac) add(kind, from, at string) line {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.number++
	l := line{kind: kind, from: from, at: at, number: c.number, owner: uint32(os.Geteuid())}.understood()
	c.all = append(c.all, l)
	c.tell()
	return l
}

func (c *fakeMac) tell() {
	select {
	case c.news <- struct{}{}:
	default:
	}
}

func (c *fakeMac) mount(_ context.Context, from, at, options string) (string, error) {
	c.mu.Lock()
	c.options = options
	c.mu.Unlock()
	if c.mounting != nil {
		return c.mounting(from, at)
	}
	c.add("nfs", from, at)
	return "", nil
}

func (c *fakeMac) unmount(at string, force bool) error {
	if c.unmounts != nil {
		if err := c.unmounts(at); err != nil {
			return err
		}
	}
	if !force && c.sends != nil {
		c.sends()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unmounted = append(c.unmounted, fmt.Sprintf("%s %v", at, force))
	if !force && c.busy != nil && c.busy() {
		return syscall.EBUSY
	}
	if force && c.refuses != nil {
		return c.refuses
	}
	i := slices.IndexFunc(c.all, func(l line) bool { return l.at == at })
	if i < 0 {
		return syscall.EINVAL
	}
	c.all = slices.Delete(c.all, i, i+1)
	c.tell()
	if c.returns != nil {
		c.mu.Unlock()
		defer c.mu.Lock()
		c.returns()
	}
	return nil
}

func (c *fakeMac) users(string) []wire.Program {
	if c.looks != nil {
		c.looks()
	}
	return c.programs
}

func (c *fakeMac) isWritten(string) bool { return c.writes != nil && c.writes() }

func (c *fakeMac) hasOpen(w writer) bool { return c.writes != nil && c.writes() }

func (c *fakeMac) isAlive(pid int) bool { return c.pids[pid] }
func (c *fakeMac) isMine(info fs.FileInfo) bool {
	return !strings.HasSuffix(info.Name(), "-of-another-user")
}

func (c *fakeMac) watch() (wait func(time.Duration), end func()) {
	return func(most time.Duration) {
		select {
		case <-c.news:
		case <-time.After(most):
		}
	}, func() {}
}

// fakeServer takes connections and says nothing.
type fakeServer struct {
	net.Listener
	handler  nfs3.Handler
	isClosed atomic.Bool
	ended    chan struct{}
}

func (s *fakeServer) Close() {
	if !s.isClosed.Swap(true) {
		_ = s.Listener.Close()
		close(s.ended)
	}
}

func (s *fakeServer) Ended() <-chan struct{} { return s.ended }

// oneFile is a handler that nobody asks for anything here.
type oneFile struct {
	nfs3.Handler
	isClosed atomic.Bool
}

func (h *oneFile) Close() error { h.isClosed.Store(true); return nil }

type noView struct{ volume.View }

// macBench is a front with all that is around it.
type macBench struct {
	*front
	t       *testing.T
	mac     *fakeMac
	handler *oneFile
	server  *fakeServer
	home    string
}

func newMacBench(t *testing.T) *macBench {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &macBench{t: t, mac: newFakeMac(), handler: &oneFile{}, home: home}
	b.front = newFront(slog.New(slog.DiscardHandler), Parts{
		Handler: func(volume.View, volume.Mount) (nfs3.Handler, string) { return b.handler, "/word" },
		Serve: func(l net.Listener, h nfs3.Handler, _ *slog.Logger) Server {
			b.server = &fakeServer{Listener: l, handler: h, ended: make(chan struct{})}
			t.Cleanup(b.server.Close)
			return b.server
		},
	}, b.mac)
	b.busyLimit = 50 * time.Millisecond
	if b.sockets, err = os.MkdirTemp(b.sockets, "fb-test-"); err != nil { // that of the test can have a path that is too long
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(b.sockets) })
	return b
}

// folder makes one as the engine does.
func (b *macBench) folder(name string) string {
	b.t.Helper()
	at := filepath.Join(b.home, name)
	if err := os.Mkdir(at, volume.Closed); err != nil {
		b.t.Fatal(err)
	}
	return at
}

func (b *macBench) mountAt(at string) *macMount {
	b.t.Helper()
	m, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Name: "NAS", Place: at, IsOurs: true})
	if err != nil {
		b.t.Fatal(err)
	}
	return m.(*macMount)
}

func wantModeOf(t *testing.T, at string, want fs.FileMode) {
	t.Helper()
	if info, err := os.Lstat(at); err != nil || info.Mode().Perm() != want {
		t.Errorf("%s has %v, %v, want %v", at, info, err, want)
	}
}

func wantClosedSoon(t *testing.T, what string, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: never", what)
	}
}

func TestFrontMounts(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	b.mac.mounting = func(from, at string) (string, error) {
		wantModeOf(t, at, volume.ToMount) // whoever looks into it now gets an error
		b.mac.add("nfs", from, at)
		return "mount_nfs: warning: option \"nocallumnt\" not known", nil
	}
	m := b.mountAt(at)
	wantModeOf(t, at, volume.Closed)
	socket := b.server.Addr().String()
	for _, want := range []string{"rdonly", "soft", "dumbtimer", "mutejukebox", "proto=ticotsord", "port=" + socket, "mountport=" + socket} {
		if !slices.Contains(strings.Split(b.mac.options, ","), want) {
			t.Errorf("the options are %s, without %s", b.mac.options, want)
		}
	}
	if got := m.Places(); !slices.Equal(got, []string{at}) || m.Number() != 41 {
		t.Errorf("it is at %q, number %d", got, m.Number())
	}
	if err := m.Unmount(false); err != nil {
		t.Error(err)
	}
	wantClosedSoon(t, "gone", m.Gone())
	wantClosedSoon(t, "ended", m.Ended())
	if !b.server.isClosed.Load() || !b.handler.isClosed.Load() || len(m.Places()) != 0 {
		t.Errorf("after the unmount: server closed %v, handler closed %v, places %q", b.server.isClosed.Load(), b.handler.isClosed.Load(), m.Places())
	}
	if err := m.Unmount(false); err != nil {
		t.Errorf("once more: %v", err)
	}
}

// Everybody on this computer can know the handle of the volume, so nobody else may come to the server.
func TestFrontIsClosedForOthers(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	folders := func() []string {
		all, err := filepath.Glob(filepath.Join(b.sockets, "*"))
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	isClosed := func(what string) {
		t.Helper()
		all := folders()
		if len(all) != 1 || filepath.Dir(b.server.Addr().String()) != all[0] || b.server.Addr().Network() != "unix" {
			t.Fatalf("%s: the server is at %s, and there is %q", what, b.server.Addr(), all)
		}
		wantModeOf(t, all[0], 0o700)
	}
	b.mac.mounting = func(from, at string) (string, error) {
		isClosed("while it mounts")
		b.mac.add("nfs", from, at)
		return "", nil
	}
	m := b.mountAt(at)
	isClosed("afterwards")
	if l, _, err := m.line(); err != nil || l == nil || l.pid != os.Getpid() || l.socket != b.server.Addr().String() || !b.isServed(*l) {
		t.Errorf("the table has %+v, %v", l, err)
	}
	if err := m.Unmount(true); err != nil {
		t.Error(err)
	}
	if left := folders(); len(left) != 0 {
		t.Errorf("after the unmount there is %q", left)
	}
}

// An engine that was killed leaves the folder of its socket. The system can have taken its mount away long before the next one comes.
func TestFrontSweepsSocketsOfDeadEngines(t *testing.T) {
	b := newMacBench(t)
	dead := func(name string, age time.Duration) string {
		l := deadSocket(t, b.sockets, name)
		when := time.Now().Add(-age)
		if err := os.Chtimes(filepath.Dir(l), when, when); err != nil {
			t.Fatal(err)
		}
		return filepath.Dir(l)
	}
	old, young, other, mounted := dead("filebridge-99999970-a", time.Hour), dead("filebridge-99999970-b", 0), dead("somebody-else", time.Hour), dead("filebridge-99999970-c", time.Hour)
	b.mac.add("nfs", "<"+filepath.Join(mounted, "nfs")+">:/word", "/a")
	strange := dead("filebridge-99999970-of-another-user", time.Hour)
	full := dead("filebridge-99999970-d", time.Hour)
	if err := errors.Join(os.WriteFile(filepath.Join(full, "of somebody"), nil, 0o600), os.Chtimes(full, time.Unix(1, 0), time.Unix(1, 0))); err != nil {
		t.Fatal(err)
	}
	at, err := listen(b.sockets)
	if err != nil {
		t.Fatal(err)
	}
	defer at.Close()
	alive := filepath.Dir(at.path)
	if err := os.Chtimes(alive, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	b.sweeps()
	for folder, isThere := range map[string]bool{old: false, young: true, other: true, mounted: true, full: true, alive: true, strange: true} {
		if _, err := os.Stat(folder); (err == nil) != isThere {
			t.Errorf("%s: %v", folder, err)
		}
	}
	if !isHeard(at.path) {
		t.Error("the server that is alive has lost its socket")
	}
}

func TestFrontCannotMount(t *testing.T) {
	const place = "/home/ada/NAS"
	for said, want := range map[string]string{
		"mount_nfs: can't mount / from <> onto /Volumes/probe: Operation not permitted":                           "macOS does not let you mount anything at " + place,
		"mount_nfs: warning: option \"a\" not known\nmount_nfs: can't mount /a: b from <> onto /c: Resource busy": "Something else is mounted at",
		"mount_nfs: can't mount / from <> onto /a: Operation timed out":                                           "macOS cannot reach filebridge on this Mac, so it shows nothing at " + place + ": Operation timed out",
		"mount_nfs: something new": "does not mount anything at " + place + ": something new",
	} {
		if got := whyNot(place, said); !strings.Contains(got, want) {
			t.Errorf("%s: got %s", said, got)
		}
	}

	b := newMacBench(t)
	at := b.folder("NAS")
	mount := func() error {
		t.Helper()
		m, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Name: "NAS", Place: at, IsOurs: true})
		if m != nil || err == nil {
			t.Fatalf("got %v, %v", m, err)
		}
		wantModeOf(t, at, volume.Closed)
		if all, _ := b.mac.table(); len(all) != 0 || !b.server.isClosed.Load() {
			t.Errorf("left are %+v, and the server is closed: %v", all, b.server.isClosed.Load())
		}
		return err
	}
	b.mac.mounting = func(string, string) (string, error) {
		return "mount_nfs: can't mount / from <> onto /x: Operation not permitted", errors.New("exit status 1")
	}
	if err := mount(); wire.CodeOf(err) != wire.CodeMountUnavailable || !strings.Contains(err.Error(), "Choose a folder in your home folder") {
		t.Errorf("a place that is not allowed: %v", err)
	}
	// It is not there, although the program says nothing.
	b.mac.mounting = func(string, string) (string, error) { return "", nil }
	if err := mount(); !strings.Contains(err.Error(), "has gone right after it was mounted") {
		t.Errorf("nothing came: %v", err)
	}
	// It has mounted something, and then it did not end in time.
	b.mac.mounting = func(from, at string) (string, error) {
		b.mac.add("nfs", from, at)
		return "", errors.New("signal: killed")
	}
	if err := mount(); !strings.Contains(err.Error(), "signal: killed") {
		t.Errorf("a program that was ended: %v", err)
	}
	// The system does not let it end in time, as on a Mac that has too much to do. Then the volume has to come back by itself.
	b.limit = 200 * time.Millisecond
	b.mac.mounting = func(from, at string) (string, error) {
		time.Sleep(3 * b.limit / 2)
		b.mac.add("nfs", from, at)
		return "", errors.New("signal: killed")
	}
	if err := mount(); wire.CodeOf(err) != wire.CodeRemoteTimeout || !strings.Contains(err.Error(), "has not mounted anything at "+at+" within") {
		t.Errorf("a program that has taken too long: %v", err)
	}
	// And one that ends only much later: what comes then goes again.
	goOn := make(chan struct{})
	b.limit, b.leaving = 20*time.Millisecond, 20*time.Millisecond
	b.mac.mounting = func(from, at string) (string, error) {
		<-goOn
		b.mac.add("nfs", from, at)
		return "", nil
	}
	if _, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Place: at, IsOurs: true}); wire.CodeOf(err) != wire.CodeRemoteTimeout {
		t.Errorf("a program that hangs: %v", err)
	}
	close(goOn)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		b.mac.mu.Lock()
		isAway := len(b.mac.all) == 0 && len(b.mac.unmounted) == 3
		b.mac.mu.Unlock()
		if isAway {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("what came too late stays")
		}
	}
}

// When the command returns late and the rollback fails, the caller can still take the mount away.
func TestFrontKeepsALateMountThatCouldNotBeUndone(t *testing.T) {
	b := newMacBench(t)
	b.limit, b.leaving = 50*time.Millisecond, time.Millisecond
	at := b.folder("NAS")
	goOn := make(chan struct{})
	b.mac.mounting = func(from, at string) (string, error) {
		<-goOn
		b.mac.add("nfs", from, at)
		return "", nil
	}
	var busy atomic.Bool
	busy.Store(true)
	b.mac.unmounts = func(string) error {
		if busy.Load() {
			return syscall.EPERM
		}
		return nil
	}
	m, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Place: at, IsOurs: true})
	if m == nil || wire.CodeOf(err) != wire.CodeRemoteTimeout {
		close(goOn)
		t.Fatalf("the command is still running: %v, %v", m, err)
	}
	if got := m.Places(); !slices.Equal(got, []string{at}) || m.Number() != 0 {
		t.Errorf("before the command ends: %q, %d", got, m.Number())
	}
	if err := m.Unmount(true); wire.CodeOf(err) != wire.CodeRemoteTimeout {
		t.Errorf("before the command ends: %v", err)
	}
	close(goOn)
	for until := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		err = m.Unmount(true)
		if wire.CodeOf(err) == wire.CodeInternal {
			break
		}
		if wire.CodeOf(err) != wire.CodeRemoteTimeout || time.Now().After(until) {
			t.Fatalf("after the command ends: %v", err)
		}
	}
	busy.Store(false)
	if err := m.Unmount(true); err != nil {
		t.Fatal(err)
	}
	wantClosedSoon(t, "ended", m.Ended())
}

// An error from mount_nfs or the table need not mean that the mount has gone.
func TestFrontKeepsServingWhenTheMountCannotBeUndone(t *testing.T) {
	for _, problem := range []string{"unmount fails", "table fails", "unmount in progress"} {
		t.Run(problem, func(t *testing.T) {
			b := newMacBench(t)
			b.limit, b.every = 100*time.Millisecond, time.Millisecond
			at := b.folder("NAS")
			b.mac.mounting = func(from, at string) (string, error) {
				b.mac.add("nfs", from, at)
				switch problem {
				case "table fails":
					b.mac.fail(errors.New("no memory"))
					return "", nil
				case "unmount in progress":
					b.mac.goes(at)
				}
				return "", errors.New("signal: killed")
			}
			b.mac.unmounts = func(string) error { return syscall.EPERM }
			m, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Place: at, IsOurs: true})
			if m == nil || err == nil {
				t.Fatalf("got %v, %v", m, err)
			}
			if !strings.Contains(err.Error(), "may still be mounted") || strings.Contains(err.Error(), "has gone") {
				t.Errorf("the mount is still there: %v", err)
			}
			b.mac.fail(nil)
			b.mac.goes("")
			if b.server.isClosed.Load() || b.handler.isClosed.Load() {
				t.Error("the system still has the mount but the server has gone")
			}
			if problem == "unmount fails" {
				if m.Number() == 0 {
					t.Error("the mount that has stayed has no number")
				}
				b.mac.unmounts = nil
				if err := m.Unmount(true); err != nil {
					t.Fatal(err)
				}
			} else if err := b.mac.unmountLast(); err != nil {
				t.Fatal(err)
			}
			b.mac.tell()
			wantClosedSoon(t, "the server", b.server.Ended())
			for until := time.Now().Add(2 * time.Second); !b.handler.isClosed.Load(); time.Sleep(time.Millisecond) {
				if time.Now().After(until) {
					t.Fatal("the mount has gone but the handler stays")
				}
			}
		})
	}
}

// A mount for which macOS needed too long can still come, and goes only then. The next try waits for that, or the volume would stay off.
func TestFrontMountsAfterALateOne(t *testing.T) {
	b := newMacBench(t)
	b.busyPause = time.Millisecond
	at := b.folder("NAS")
	b.mac.add("nfs", fmt.Sprintf("<%s/filebridge-%d-1/nfs>:/word", b.sockets, os.Getpid()), at)
	tries := 0
	b.mac.mounting = func(from, at string) (string, error) {
		if tries++; tries < 3 {
			return "mount_nfs: can't mount / from <> onto /x: Resource busy", errors.New("exit status 1")
		}
		if err := b.mac.unmount(at, true); err != nil {
			t.Error(err)
		}
		b.mac.add("nfs", from, at)
		return "", nil
	}
	b.mountAt(at)
}

type savesToo struct{ volume.Writable }

// One that is only late is no reason to give up: the core tries it again by itself for a volume that has to come back.
func TestFrontCannotStartTheGuard(t *testing.T) {
	for _, test := range []struct {
		start func() (*exec.Cmd, error)
		code  wire.Code
		says  string
	}{
		{func() (*exec.Cmd, error) { return nil, errors.New("no guard") }, wire.CodeMountUnavailable, "no guard"},
		{func() (*exec.Cmd, error) { return exec.Command("sleep", "600"), nil }, wire.CodeRemoteTimeout, "Try it again"},
	} {
		b := newMacBench(t)
		at := b.folder("NAS")
		h := newHandler(newMemory(), volume.Mount{Volume: "v_1"})
		b.Handler = func(volume.View, volume.Mount) (nfs3.Handler, string) { return h, h.path }
		b.keeper = newKeeper(test.start, b.log)
		b.keeper.within = 200 * time.Millisecond
		m, err := b.Mount(savesToo{}, volume.Mount{Volume: "v_1", Place: at, IsOurs: true})
		if m != nil || wire.CodeOf(err) != test.code || !strings.Contains(err.Error(), test.says) {
			t.Fatalf("without the guard: %v, %v", m, err)
		}
		wantModeOf(t, at, volume.Closed)
		if b.mac.options != "" || !b.server.isClosed.Load() {
			t.Error("the mount was tried or its server has stayed")
		}
		wantClosedSoon(t, "the handler", h.ctx.Done())
		b.keeper.mu.Lock()
		if g := b.keeper.guard; g != nil {
			t.Errorf("nobody needs the guard %d, and it is still there", g.process.Pid)
		}
		b.keeper.mu.Unlock()
	}
}

// The kernel refuses every change only where programs can only read.
func TestFrontSaysWhoCanWrite(t *testing.T) {
	b := newMacBench(t)
	if err := b.MayWrite(); err != nil {
		t.Error(err)
	}
	for _, v := range []volume.View{noView{}, savesToo{}} {
		at := b.folder(fmt.Sprintf("%T", v))
		if _, err := b.Mount(v, volume.Mount{Volume: "v_1", Place: at, IsOurs: true}); err != nil {
			t.Fatal(err)
		}
		_, isWritable := v.(savesToo)
		if options := strings.Split(b.mac.options, ","); slices.Contains(options, "rdonly") == isWritable || !slices.Contains(options, "noexec") {
			t.Errorf("%T is mounted with %q", v, options)
		}
	}
}

func TestFrontRefusesALink(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	if err := os.Symlink(at, at+" 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Place: at + " 2", IsOurs: true}); wire.CodeOf(err) != wire.CodeBadRequest || b.server != nil {
		t.Errorf("a link in its place: %v", err)
	}
}

// Somebody can put his own folder there after the core has looked. It stays as it is.
func TestFrontMountsOnlyAtTheFolderOfTheEngine(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	for _, test := range []struct {
		mode   fs.FileMode
		isOurs bool
	}{{0o755, true}, {0o700, true}, {volume.Closed, false}} {
		if err := os.Chmod(at, test.mode); err != nil {
			t.Fatal(err)
		}
		_, err := b.Mount(noView{}, volume.Mount{Volume: "v_1", Place: at, IsOurs: test.isOurs})
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "is not the one that filebridge has made") || b.server != nil {
			t.Errorf("%o, made by the engine: %v: %v", test.mode, test.isOurs, err)
		}
		wantModeOf(t, at, test.mode)
	}
}

func TestFrontUnmountWhileInUse(t *testing.T) {
	b := newMacBench(t)
	m := b.mountAt(b.folder("NAS"))
	b.mac.busy = func() bool { return true }
	b.mac.programs = []wire.Program{{PID: 7, Name: "sleep"}}
	err := m.Unmount(false)
	e, _ := errors.AsType[*wire.Error](err)
	if wire.CodeOf(err) != wire.CodeInUse || e.Message != "sleep (7) uses this folder" || !slices.Equal(e.Details.Programs, b.mac.programs) {
		t.Errorf("got %v", err)
	}
	b.mac.programs = nil
	if err := m.Unmount(false); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "nobody can say what") {
		t.Errorf("nobody knows what uses it: %v", err)
	}
	if b.server.isClosed.Load() || len(m.Places()) != 1 {
		t.Error("it does not work any more, although it is still there")
	}
	tries := 0                // the system has looked into it for a moment
	b.busyLimit = time.Minute // a computer of the CI can stand still for longer than a second
	b.mac.busy = func() bool { tries++; return tries < 3 }
	if err := m.Unmount(false); err != nil || tries != 3 {
		t.Errorf("after %d tries: %v", tries, err)
	}
	m = b.mountAt(b.folder("beside a dead one")) // where each look takes long. Whoever was in the way has gone by then
	tries, b.busyLimit = 0, 50*time.Millisecond
	b.mac.looks = func() { time.Sleep(2 * b.busyLimit) }
	b.mac.busy = func() bool { tries++; return tries < 2 }
	if err := m.Unmount(false); err != nil {
		t.Errorf("after a look that took long: %v", err)
	}

	m = b.mountAt(b.folder("other"))
	b.mac.busy = func() bool { return true }
	if err := m.Unmount(true); err != nil || !strings.HasSuffix(b.mac.unmounted[len(b.mac.unmounted)-1], " true") {
		t.Errorf("with force: %v, %q", err, b.mac.unmounted)
	}
	wantClosedSoon(t, "ended", m.Ended())
}

func TestFrontSomebodyElseUnmounts(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	b.every = time.Hour
	m := b.mountAt(at)
	b.mac.fail(errors.New("no memory")) // then nobody knows it
	b.mac.tell()
	if got := m.Places(); !slices.Equal(got, []string{at}) {
		t.Errorf("without a table it is at %q", got)
	}
	if err := m.Unmount(false); err == nil {
		t.Error("nobody can say what is mounted, and it counts as unmounted")
	}
	b.mac.fail(nil)
	if err := b.mac.unmount(at, false); err != nil {
		t.Fatal(err)
	}
	wantClosedSoon(t, "gone", m.Gone())
	wantClosedSoon(t, "ended", m.Ended())
}

// As soon as somebody begins to unmount it, the table does not have it any more, also if a program is in the way in the end. Without its server, the folder would
// be dead then.
func TestFrontWhileSomebodyUnmounts(t *testing.T) {
	b := newMacBench(t)
	b.every, b.limit = time.Millisecond, 300*time.Millisecond
	at := b.folder("NAS")
	m := b.mountAt(at)
	works := func(what string) {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		select {
		case <-m.Gone():
			t.Fatalf("%s: it counts as gone", what)
		default:
		}
		if got := m.Places(); !slices.Equal(got, []string{at}) || b.server.isClosed.Load() {
			t.Fatalf("%s: it is at %q, and the server is closed: %v", what, got, b.server.isClosed.Load())
		}
	}
	b.mac.goes(at)
	works("while somebody unmounts it")
	if err := m.Unmount(false); wire.CodeOf(err) != wire.CodeRemoteTimeout || !strings.Contains(err.Error(), "has begun to unmount "+at) {
		t.Errorf("an unmount beside one that does not end: %v", err)
	}
	b.mac.goes("")
	works("after a program was in the way")

	b.mac.busy = func() bool { return true }
	b.mac.programs = []wire.Program{{PID: 7, Name: "sleep"}}
	b.mac.unmounts = func(string) error {
		b.mac.goes(at)
		time.Sleep(20 * time.Millisecond)
		b.mac.goes("")
		return nil
	}
	if err := m.Unmount(false); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("our own unmount while a program uses it: %v", err)
	}
	works("after our own unmount in vain")

	// The other one is done, and somebody has mounted something else there before we have looked.
	b.mac.goes(at)
	ended := make(chan error, 1)
	go func() { ended <- m.Unmount(false) }()
	time.Sleep(50 * time.Millisecond)
	if len(ended) > 0 {
		t.Errorf("it has not waited for the other one: %v", <-ended)
	}
	b.mac.mu.Lock()
	b.mac.all, b.mac.going = nil, ""
	b.mac.mu.Unlock()
	b.mac.add("apfs", "/dev/disk9s1", at)
	if err := <-ended; err != nil {
		t.Errorf("after the other one: %v", err)
	}
	wantClosedSoon(t, "gone", m.Gone())
	if len(m.Places()) != 0 || !b.server.isClosed.Load() {
		t.Error("it is still there")
	}
}

func TestFrontWhileTheMountStatusIsUnknown(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	m := b.mountAt(at)
	b.mac.mu.Lock()
	b.mac.going, b.mac.coverErr = at, syscall.EIO
	b.mac.mu.Unlock()
	if len(m.Places()) == 0 {
		t.Error("a missing table entry and a failed query do not prove that the mount has gone")
	}
	b.mac.mu.Lock()
	b.mac.going, b.mac.coverErr = "", nil
	b.mac.mu.Unlock()
	if err := m.Unmount(true); err != nil {
		t.Fatal(err)
	}
	wantClosedSoon(t, "ended", m.Ended())
}

// "umount NAS && rmdir NAS": nobody can ask the folder below the mount any more. The volume must not count as mounted for ever then.
func TestFrontWhenTheFolderGoesToo(t *testing.T) {
	for what, problem := range map[string]error{"the folder is deleted": syscall.ENOENT, "its disk is away": syscall.EBADF} {
		t.Run(what, func(t *testing.T) {
			b := newMacBench(t)
			at := b.folder("NAS")
			m := b.mountAt(at)
			b.mac.mu.Lock()
			b.mac.all, b.mac.coverErr = nil, &fs.PathError{Op: "fgetattrlist", Path: at, Err: problem}
			b.mac.mu.Unlock()
			if got := m.Places(); len(got) != 0 {
				t.Errorf("it is still at %q", got)
			}
			b.mac.tell()
			wantClosedSoon(t, "gone", m.Gone())
			wantClosedSoon(t, "ended", m.Ended())
		})
	}
}

// The mount goes between the two questions of somebody who looks where it is. Then nobody may hear that it is still there: a mount would be taken for done.
func TestFrontGoesWhileSomebodyLooks(t *testing.T) {
	b := newMacBench(t)
	b.every = time.Hour
	at := b.folder("NAS")
	b.mac.mounting = func(from, at string) (string, error) {
		b.mac.add("nfs", from, at)
		<-b.mac.news // the front looks by itself only once
		return "", nil
	}
	m := b.mountAt(at)
	time.Sleep(50 * time.Millisecond) // it has done so
	b.mac.mu.Lock()
	b.mac.all = nil
	b.mac.mu.Unlock()
	b.mac.asked = m.leaves
	if got := m.Places(); len(got) != 0 {
		t.Errorf("it has gone, and is at %q", got)
	}
}

func TestFrontWhileSomebodyUnmountsAfterARename(t *testing.T) {
	b := newMacBench(t)
	old := b.folder("NAS")
	m := b.mountAt(old)
	now := old + " moved"
	if err := os.Rename(old, now); err != nil {
		t.Fatal(err)
	}
	// The table hides our mount while the system tries to unmount it. Its old place is already taken.
	b.mac.mu.Lock()
	b.mac.all[0].at, b.mac.going = now, now
	b.mac.mu.Unlock()
	b.mac.add("apfs", "/dev/disk1", old)
	if len(m.Places()) == 0 || b.server.isClosed.Load() {
		t.Error("a mount at the old place has ended the one at the new place")
	}
	b.mac.goes("") // the unmount failed
	if got := m.Places(); !slices.Equal(got, []string{now}) {
		t.Errorf("after the unmount failed it is at %q", got)
	}
	if err := m.Unmount(false); err != nil {
		t.Fatal(err)
	}
	wantClosedSoon(t, "ended", m.Ended())
}

// Something else at the same place or above it would be hit in place of ours.
func TestFrontBelowAnotherMount(t *testing.T) {
	b := newMacBench(t)
	at := b.folder("NAS")
	m := b.mountAt(at)
	for _, on := range []string{at, b.home} {
		b.mac.add("apfs", "/dev/disk9s1", on)
		if err := m.Unmount(true); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "on top of "+on) {
			t.Errorf("something at %s: %v", on, err)
		}
		if err := b.CleanUp("", m.Number()); err == nil {
			t.Errorf("something at %s: and nobody hears that ours stays", on)
		}
		if err := b.mac.unmountLast(); err != nil {
			t.Fatal(err)
		}
	}
	b.mac.add("apfs", "/dev/disk9s1", at+" 2") // beside it, although the name begins like that
	if err := m.Unmount(false); err != nil {
		t.Error(err)
	}
}

func (c *fakeMac) unmountLast() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all = c.all[:len(c.all)-1]
	return nil
}

// deadSocket is one that a server has left. The folder is that of an engine if its name says so.
func deadSocket(t *testing.T, in, folder string) string {
	t.Helper()
	path := filepath.Join(in, folder, "nfs")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	return path
}

// What a dead engine has left goes, without a question to it. Everything else stays.
func TestFrontCleanUp(t *testing.T) {
	b := newMacBench(t)
	b.mac.pids[99999971] = true
	// alive has a server, and dead has none any more.
	alive := func(pid int) string {
		path := filepath.Join(b.sockets, fmt.Sprintf("filebridge-%d-alive", pid), "nfs")
		if _, err := os.Stat(path); err != nil {
			if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			l, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Close() })
		}
		return "<" + path + ">:/word"
	}
	socket := deadSocket(t, b.sockets, "filebridge-99999971-dead")
	dead := "<" + socket + ">:/word"

	others := []line{
		b.mac.add("apfs", "/dev/disk3s1", "/"),
		b.mac.add("nfs", "127.0.0.1:/", "/a"), // of another program with a server
		b.mac.add("nfs", "nas:"+dead, "/a"),
		b.mac.add("smbfs", dead, "/a"),
		b.mac.add("nfs", "</private/tmp/filebridge-x-1/nfs>:/word", "/a"),
		b.mac.add("nfs", "</private/tmp/filebridge-99999970-1/other>:/word", "/a"),
		b.mac.add("nfs", "<nfs>:/word", "/a"),
	}
	b.mac.mu.Lock()
	ofAnother := line{kind: "nfs", from: dead, at: "/a", number: 90, owner: uint32(os.Geteuid()) + 1}.understood()
	b.mac.all = append(b.mac.all, ofAnother)
	b.mac.mu.Unlock()
	if err := b.CleanUp("/a", 90); err != nil || len(b.mac.unmounted) != 0 {
		t.Errorf("nothing there is of filebridge: %v, %q", err, b.mac.unmounted)
	}

	b.mac.add("nfs", alive(99999970), "/b") // the process is dead, whoever listens there
	b.mac.add("nfs", dead, "/b/below")      // its number has somebody else by now
	served := b.mac.add("nfs", alive(99999971), "/c")
	for _, at := range []string{"/b/below", "/b"} {
		if err := b.CleanUp(at, 0); err != nil {
			t.Errorf("%s: %v", at, err)
		}
	}
	if _, err := os.Stat(filepath.Dir(socket)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder of its socket: %v", err)
	}
	if err := b.CleanUp("/c", 0); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("another engine: %v", err)
	}
	if want := []string{"/b/below true", "/b true"}; !slices.Equal(b.mac.unmounted, want) {
		t.Errorf("unmounted are %q", b.mac.unmounted)
	}
	// By its number, wherever it is, also if another engine has something at the place.
	moved := b.mac.add("nfs", dead, "/d")
	if err := b.CleanUp("/c", moved.number); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("by its number: %v", err)
	}
	if left, _ := b.mac.table(); len(left) != len(others)+2 || left[len(left)-1] != served {
		t.Errorf("left are %+v", left)
	}

	b.mac.add("nfs", dead, "/e")
	b.mac.unmounts = func(string) error { return syscall.EPERM }
	if err := b.CleanUp("/e", 0); wire.CodeOf(err) != wire.CodeInternal || !strings.Contains(err.Error(), "/e cannot be unmounted") {
		t.Errorf("one that stays: %v", err)
	}
	b.mac.unmounts = func(at string) error { // the system itself was faster
		b.mac.mu.Lock()
		defer b.mac.mu.Unlock()
		b.mac.all = b.mac.all[:len(b.mac.all)-1]
		return syscall.EINVAL
	}
	if err := b.CleanUp("/e", 0); err != nil {
		t.Errorf("one that goes by itself: %v", err)
	}
	b.mac.add("nfs", dead, "/e")
	tries := 0
	b.mac.unmounts = func(string) error { // the system is about to: there is nothing at the path any more, and the table still has it
		if tries++; tries < 3 {
			return syscall.EINVAL
		}
		b.mac.mu.Lock()
		defer b.mac.mu.Unlock()
		b.mac.all = b.mac.all[:len(b.mac.all)-1]
		return syscall.EINVAL
	}
	if err := b.CleanUp("/e", 0); err != nil || tries != 3 {
		t.Errorf("one that is just going, after %d tries: %v", tries, err)
	}
	b.mac.add("nfs", dead, "/e")
	b.limit = 20 * time.Millisecond
	hangs := make(chan struct{})
	defer close(hangs)
	b.mac.unmounts = func(string) error { <-hangs; return syscall.EINVAL }
	if err := b.CleanUp("/e", 0); err == nil || !strings.Contains(err.Error(), "has not answered") {
		t.Errorf("a system that does not answer: %v", err)
	}
	b.mac.fail(errors.New("no memory"))
	if err := b.CleanUp("/e", 0); err == nil {
		t.Error("nobody can say what is mounted, and that counts as nothing")
	}
}

// The table goes on with the old path when a folder above gets another name. The mount goes along.
func TestFrontFolderAboveIsRenamed(t *testing.T) {
	b := newMacBench(t)
	if err := os.Mkdir(filepath.Join(b.home, "servers"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := b.mountAt(b.folder("servers/NAS"))
	if err := os.Rename(filepath.Join(b.home, "servers"), filepath.Join(b.home, "old")); err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(b.home, "old", "NAS")
	if got := m.Places(); !slices.Equal(got, []string{now}) {
		t.Errorf("it is at %q", got)
	}
	b.mac.unmounts = func(at string) error {
		if at != now {
			t.Errorf("unmounted is %s", at)
		}
		b.mac.mu.Lock()
		defer b.mac.mu.Unlock()
		b.mac.all[0].at = at // the fake one finds it only by that
		return nil
	}
	if err := m.Unmount(false); err != nil {
		t.Error(err)
	}
}

func TestFrontAbort(t *testing.T) {
	b := newMacBench(t)
	mine := b.mountAt(b.folder("NAS"))
	other := b.mac.add("nfs", "127.0.0.1:/", "/a")
	dead := b.mac.add("nfs", "</private/tmp/filebridge-99999970-1/nfs>:/word", "/b")
	b.Abort([]uint32{mine.Number(), other.number, dead.number, 4711})
	if want := []string{"/b true"}; !slices.Equal(b.mac.unmounted, want) {
		t.Errorf("unmounted are %q", b.mac.unmounted)
	}
	_ = mine.Unmount(true)
}
