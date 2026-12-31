package fusefront

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The tests start their own program as an engine that can be killed.
func TestMain(m *testing.M) {
	keptFor = math.MaxInt64 // or a test would fail that runs while an hour ends
	if os.Getenv("FRONT_TEST_APART") != "" {
		apart(func() {})
		r, w, err := os.Pipe()
		if err == nil {
			time.AfterFunc(10*time.Millisecond, func() { io.WriteString(w, "fine") })
			_, err = io.CopyN(os.Stdout, r, 4)
		}
		if err != nil {
			fmt.Println(err)
		}
		return
	}
	if place := os.Getenv("FRONT_TEST_PLACE"); place != "" {
		actAsEngine(place)
		return
	}
	os.Exit(m.Run())
}

// actAsEngine shows the files "a" and "silent", whose server never answers, and does what the lines of its input say.
func actAsEngine(place string) {
	m := newMemory("a", "silent")
	m.hold("look silent")
	var v volume.View = m
	if os.Getenv("FRONT_TEST_WRITES") != "" {
		v = writable{m}
	}
	f := newFront(slog.New(slog.DiscardHandler))
	f.found = os.Getenv("FRONT_TEST_HELPER")
	fmt.Println("begins")
	mounted, err := f.Mount(v, volume.Mount{Volume: "v_test", Name: "NAS", Place: place, IsOurs: true})
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println("mounted", mounted.Number())
	ask := func() {
		_, err := unix.Open(filepath.Join(place, "silent"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		fmt.Println("got an answer:", err)
	}
	go func() {
		for question := range m.waiting {
			fmt.Println("waits:", question)
		}
	}()
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		switch in.Text() {
		case "ask": // as every thread
			go ask()
		case "ask apart":
			go apart(ask)
		case "read": // with a call of Go, which asks whether the file can be polled
			text, err := os.ReadFile(filepath.Join(place, "a"))
			fmt.Println(string(text), err)
		case "start programs":
			file, err := os.Open(filepath.Join(place, "a"))
			ready := make(chan struct{})
			go func() {
				for !isClosed(ready) {
					runtime.GC()
				}
			}()
			for range 200 {
				err = cmp.Or(err, exec.Command("true").Run())
			}
			close(ready)
			file.Close()
			fmt.Println("started:", err)
		case "leave":
			fmt.Println("left:", mounted.Unmount(true))
			<-mounted.Ended()
			return
		}
	}
}

// readsAndWrites runs a test with an engine whose files can only be read, and with one in which programs can write.
func readsAndWrites(t *testing.T, test func(t *testing.T, env ...string)) {
	t.Run("only to read", func(t *testing.T) { test(t) })
	t.Run("to write", func(t *testing.T) { test(t, "FRONT_TEST_WRITES=1") })
}

// engine is a process with a mount.
type engine struct {
	t      *testing.T
	c      *exec.Cmd
	in     io.Writer
	lines  chan string
	number uint32
	gone   chan struct{}
}

// cut ends the connection of a mount, if that is in the table here. A number means nothing any more when its mount has gone: the kernel
// gives it to the next one, also in the namespace of a test that runs beside this one.
func cut(number uint32) bool {
	all, _ := find(func(e entry) bool { return e.number == number })
	return number != 0 && len(all) > 0 && os.WriteFile(fmt.Sprintf("/sys/fs/fuse/connections/%d/abort", number), []byte("1"), 0) == nil
}

func startEngine(t *testing.T, place string, env ...string) *engine {
	t.Helper()
	e := beginEngine(t, place, env...)
	if _, err := fmt.Sscanf(e.says(), "mounted %d", &e.number); err != nil {
		t.Fatal(err)
	}
	return e
}

// beginEngine returns right before the engine mounts.
func beginEngine(t *testing.T, place string, env ...string) *engine {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := &engine{t: t, c: exec.Command(self), lines: make(chan string, 100), gone: make(chan struct{})}
	e.c.Env = append(append(os.Environ(), "FRONT_TEST_PLACE="+place), env...)
	e.c.Stderr = t.Output()
	e.in, _ = e.c.StdinPipe()
	out, err := e.c.StdoutPipe()
	if err == nil {
		err = e.c.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for lines := bufio.NewScanner(out); lines.Scan(); {
			e.lines <- lines.Text()
		}
		e.c.Wait()
		close(e.gone)
	}()
	t.Cleanup(func() {
		e.c.Process.Kill()
		if !isClosed(e.gone) { // nothing but this ends a process that asks itself
			time.Sleep(100 * time.Millisecond)
			cut(e.number)
		}
		<-e.gone
		exec.Command("fusermount3", "-uz", "--", place).Run()
		os.Chmod(place, 0o700)
	})
	if got := e.says(); got != "begins" {
		t.Fatal(got)
	}
	return e
}

func (e *engine) says() string {
	e.t.Helper()
	select {
	case line := <-e.lines:
		return line
	case <-time.After(20 * time.Second):
		e.t.Fatal("the engine says nothing")
		return ""
	}
}

func (e *engine) told(line, want string) {
	e.t.Helper()
	fmt.Fprintln(e.in, line)
	if got := e.says(); got != want {
		e.t.Fatalf("%s: got %q", line, got)
	}
}

func isKilled(pid int) bool {
	threads, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", pid))
	for _, thread := range threads {
		text, _ := os.ReadFile(thread)
		if m := regexp.MustCompile(`SigPnd:\t([0-9a-f]+)`).FindSubmatch(text); m != nil {
			var pending uint64
			fmt.Sscanf(string(m[1]), "%x", &pending)
			if pending&(1<<(syscall.SIGKILL-1)) != 0 {
				return true
			}
		}
	}
	return false
}

// After a crash, programs get an error at once, and the next engine takes the folder away.
func TestDeadEngine(t *testing.T) {
	f := testFront(t)
	place := newPlace(t)
	e := startEngine(t, place)
	s := &server{t: t, front: f, place: place}
	reader := s.command("cat", s.at("silent"))
	if err := reader.Start(); err != nil {
		t.Fatal(err)
	}
	if got := e.says(); got != "waits: look silent" {
		t.Fatal(got)
	}
	standsThere := s.command("sleep", "1000")
	standsThere.Dir = place
	if err := standsThere.Start(); err != nil {
		t.Fatal(err)
	}
	defer ends(t, standsThere)
	defer standsThere.Process.Kill()

	// As long as it lives, the folder belongs to it.
	for name, err := range map[string]error{"by its place": f.CleanUp(place, 0), "by its number": f.CleanUp("", e.number)} {
		if wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("%s: a living engine has lost its folder: %v", name, err)
		}
	}
	s.want("cat $M/a", "content of a")

	e.c.Process.Kill()
	ends(t, reader)
	soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
	if err := unix.Statfs(place, new(unix.Statfs_t)); err != unix.ENOTCONN {
		t.Errorf("the folder of a dead engine says %v", err)
	}
	// Somebody gives the folder above it another name, so only its number says where it is.
	up := filepath.Dir(place)
	if err := os.Rename(up, up+" 2"); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(up+" 2", up)
	if err := f.CleanUp(place, 0); err != nil {
		t.Errorf("there is nothing at the old place: %v", err)
	}
	if err := f.CleanUp(place, e.number); err != nil {
		t.Error(err)
	}
	all, err := inFolder(filepath.Join(up+" 2", "NAS"))
	if err != nil || len(all) != 0 {
		t.Errorf("the folder has %v, %v", all, err)
	}
}

// Wherever a crash comes in a mount: the engine ends, nobody hangs in the folder, and the next engine can use it.
func TestKilledWhileItMounts(t *testing.T) {
	f := testFront(t)
	place := newPlace(t)
	real, err := f.helper(system)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, script string }{
		{"before it is mounted", `echo now >%[1]s; sleep 0.2; exec %[2]s "$@"`},
		{"before the engine knows of it", `%[2]s "$@"; echo now >%[1]s; sleep 0.2`},
		{"right after that", `%[2]s "$@"; echo now >%[1]s`},
		{"at any other moment", `echo now >%[1]s; exec %[2]s "$@"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			mark := filepath.Join(t.TempDir(), "mark")
			slow := script(t, fmt.Sprintf(test.script, mark, real))
			for i := range 10 {
				os.Remove(mark)
				e := beginEngine(t, place, "FRONT_TEST_HELPER="+slow)
				soon(t, "it is at the point", func() bool { _, err := os.Stat(mark); return err == nil })
				time.Sleep(time.Duration(i) * 200 * time.Microsecond)
				e.c.Process.Kill()
				soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
				// The program that mounts for it can still be at work, and takes the mount away if nobody wants it.
				if err := f.CleanUp(place, 0); err != nil {
					t.Fatal(err)
				}
				soon(t, "that one has ended too", func() bool {
					for range 3 { // while one program takes the place of another one, it has no words that pgrep could find
						if exec.Command("pgrep", "-f", "--", place).Run() == nil {
							return false
						}
						time.Sleep(5 * time.Millisecond)
					}
					return true
				})
				if err := f.CleanUp(place, 0); err != nil {
					t.Fatal(err)
				}
				if all, err := inFolder(place); err != nil || len(all) != 0 {
					t.Fatalf("the folder has %v, %v", all, err)
				}
			}
		})
	}
	s := mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place, IsOurs: true})
	s.want("cat $M/a", "content of a")
}

// If the engine asks its own mount and is killed meanwhile, nothing ends it but Abort.
func TestEngineThatCannotEnd(t *testing.T) {
	f := testFront(t)
	place := newPlace(t)
	e := startEngine(t, place)
	e.told("ask", "waits: look silent")
	e.c.Process.Kill()
	soon(t, "the kernel wants to end it", func() bool { return isKilled(e.c.Process.Pid) })
	time.Sleep(300 * time.Millisecond)
	if isClosed(e.gone) {
		t.Skip("this kernel ends such an engine by itself")
	}
	f.Abort([]uint32{e.number})
	soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
	if err := f.CleanUp(place, e.number); err != nil {
		t.Error(err)
	}
}

// What the front asks its own mount can never keep the engine alive.
func TestEngineThatAsksApart(t *testing.T) {
	testFront(t)
	e := startEngine(t, newPlace(t))
	e.told("ask apart", "waits: look silent")
	e.c.Process.Kill()
	soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
}

// A program in Go registers each file that it opens, and the kernel asks the front about it. With one processor nobody could answer.
func TestEngineWithOneProcessorOpensItsOwnFile(t *testing.T) {
	readsAndWrites(t, func(t *testing.T, env ...string) {
		testFront(t)
		for range 5 {
			e := startEngine(t, newPlace(t), append(env, "GOMAXPROCS=1")...)
			e.told("read", "content of a <nil>")
			e.told("leave", "left: <nil>")
			soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
		}
	})
}

// Abort must not hit a mount of another program that has got the number. The table also has the mounts of whoever runs this test, and they
// are never named here: a mistake in Abort would cut them off. That of the test is a disk in memory, for which nothing can be cut.
func TestAbortLeavesOthersAlone(t *testing.T) {
	f := testFront(t)
	place := newPlace(t)
	e := startEngine(t, place)
	other := newOther(t)
	if err := unix.Mount("somebody", other, "tmpfs", 0, ""); err != nil {
		t.Skip("only root of a namespace can mount this: ", err)
	}
	all, err := table()
	if err != nil {
		t.Fatal(err)
	}
	last := all[len(all)-1]
	if last.at != other || last.number == 0 {
		t.Fatalf("the last mount is %v", last)
	}
	var said strings.Builder
	f.log = slog.New(slog.NewTextHandler(&said, nil))
	f.Abort([]uint32{last.number, 1<<20 - 1}) // and a mount that somebody has taken away, whose number nobody has
	if said.Len() > 0 {
		t.Errorf("it has tried to: %s", said.String())
	}
	s := &server{t: t, front: f, place: place}
	s.want("cat $M/a", "content of a")
	soon(t, "nobody waits for it", func() bool { // the kernel says that a file is closed when its program has gone on already
		waiting, _ := os.ReadFile(fmt.Sprintf("/sys/fs/fuse/connections/%d/waiting", e.number))
		return string(waiting) == "0\n"
	})
	f.Abort([]uint32{e.number}) // so it can be anybody's
	s.want("cat $M/a", "content of a")
	if !cut(e.number) {
		t.Fatal("the mount has gone")
	}
	// The engine lives, and takes the folder away by itself. Whoever wants to do that at the same moment has nothing to say.
	if err := f.CleanUp(place, 0); err != nil {
		t.Error(err)
	}
	soon(t, "the folder is empty", func() bool {
		all, err := os.ReadDir(place)
		return err == nil && len(all) == 0
	})
}

func newOther(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { unix.Unmount(dir, unix.MNT_DETACH) })
	return dir
}

// Two take away what a dead engine has left. The one that comes too late has nothing to complain about.
func TestCleanUpWhileSomebodyElseDoesIt(t *testing.T) {
	f := testFront(t)
	real, err := f.helper(system)
	if err != nil {
		t.Fatal(err)
	}
	place := newPlace(t)
	for _, test := range []struct {
		script string
		want   wire.Code
	}{{"exit 1", wire.CodeInternal}, {real + ` "$@"; echo "not mounted" >&2; exit 1`, ""}} {
		e := startEngine(t, place)
		e.c.Process.Kill()
		soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
		f.found = script(t, test.script)
		if err := f.CleanUp(place, 0); err == nil && test.want != "" || err != nil && wire.CodeOf(err) != test.want {
			t.Errorf("%s: got %v", test.script, err)
		}
		f.found = real
		if err := f.CleanUp(place, 0); err != nil {
			t.Fatal(err)
		}
	}
}

// Nothing but our own mounts is ever taken away.
func TestCleanUpLeavesOthersAlone(t *testing.T) {
	f := testFront(t)
	place := newOther(t)
	if err := unix.Mount("somebody", place, "tmpfs", 0, ""); err != nil {
		t.Skip("only root of a namespace can mount this: ", err)
	}
	all, err := table()
	if err != nil {
		t.Fatal(err)
	}
	last := all[len(all)-1]
	if last.at != place || last.number == 0 {
		t.Fatalf("the last mount is %v", last)
	}
	if err := f.CleanUp(place, last.number); err != nil {
		t.Error(err)
	}
	if now, _ := table(); len(now) != len(all) {
		t.Error("it is gone")
	}
}

// The folder with a dead mount can be on a server that does not answer. Then nobody knows whose mount it is, and a file that a program was just
// writing must not count as whole.
func TestNobodyCanAskAMount(t *testing.T) {
	f, place := testFront(t), newPlace(t)
	e := startEngine(t, place)
	e.c.Process.Kill()
	soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
	t.Cleanup(func() { f.CleanUp(place, 0) })
	was, goesOn := statfs, make(chan struct{})
	statfs = func(path string, is *unix.Statfs_t) error {
		<-goesOn
		return was(path, is)
	}
	isAway := (&mounted{number: e.number}).isAway()
	statfs = was
	close(goesOn)
	if isAway {
		t.Error("nobody has said whose mount it is, and it counts as one that somebody has unmounted")
	}
}

// Somebody has mounted a server of his own on top of a dead mount, and that one is dead too. Whoever takes away what is at the place would
// hit the wrong one.
func TestCleanUpBelowAnotherMount(t *testing.T) {
	f := testFront(t)
	place, theirs := newPlace(t), newPlace(t)
	e := startEngine(t, place)
	e.c.Process.Kill()
	soon(t, "the engine is gone", func() bool { return isClosed(e.gone) })
	isThere := func(how string) {
		t.Helper()
		if (&mounted{number: e.number}).isAway() {
			t.Errorf("%s: the dead mount counts as one that somebody has unmounted, and what programs have written in it as whole", how)
		}
	}
	isThere("with nothing on top")
	t.Cleanup(func() { f.helped("-uz", "--", theirs); f.CleanUp(place, 0) }) // whatever happens on the way
	mountTheirs(t, f, theirs)
	if err := unix.Mount(theirs, place, "", unix.MS_MOVE, ""); err != nil {
		t.Skip("only root of a namespace can do this: ", err)
	}
	for what, call := range map[string]func() error{"cleaned up": func() error { return f.CleanUp(place, e.number) }, "taken away": func() error { return f.away(place) }} {
		if e, ok := errors.AsType[*wire.Error](call()); !ok || e.Message != "Something else is mounted on top of "+place+". Unmount that first" {
			t.Errorf("%s: %v", what, e)
		}
	}
	isThere("below another mount")
	all, err := table()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(all); all[n-1].at != place || all[n-1].isOurs || all[n-2].at != place || !all[n-2].isOurs {
		t.Errorf("the last two mounts are %v", all[n-2:])
	}
	if err := unix.Unmount(place, unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}

	// A disk on a folder above hides the dead mount. It is still there, so nobody may say that it is away.
	for _, on := range []string{filepath.Dir(place), filepath.Dir(filepath.Dir(place))} {
		if err := unix.Mount("somebody", on, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		for what, call := range map[string]func() error{
			"by its place": func() error { return f.CleanUp(place, 0) }, "by its number": func() error { return f.CleanUp("", e.number) },
			"taken away": func() error { return f.away(place) },
		} {
			if e, ok := errors.AsType[*wire.Error](call()); !ok || e.Message != "Something else is mounted on top of "+on+". Unmount that first" {
				t.Errorf("%s, below %s: %v", what, on, e)
			}
		}
		isThere("below " + on)
		if err := unix.Unmount(on, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.CleanUp(place, e.number); err != nil {
		t.Error(err)
	}
	if left, err := find(func(e entry) bool { return e.at == place }); err != nil || len(left) != 0 {
		t.Errorf("left are %v, %v", left, err)
	}
}

// Somebody has given the folder above a dead mount another name, and another engine shows something at the old place. That one is seen first.
func TestCleanUpBesideAnotherEngine(t *testing.T) {
	f := testFront(t)
	home := t.TempDir()
	in := func(name string) string { return filepath.Join(home, name) }
	begins := func() *engine {
		if err := errors.Join(os.Mkdir(in("disk"), 0o700), os.Mkdir(in("disk/NAS"), volume.Closed)); err != nil {
			t.Fatal(err)
		}
		return startEngine(t, in("disk/NAS"))
	}
	dead := begins()
	dead.c.Process.Kill()
	soon(t, "the engine is gone", func() bool { return isClosed(dead.gone) })
	if err := os.Rename(in("disk"), in("old")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.helped("-uz", "--", in("old/NAS")) }) // whatever happens on the way
	living := begins()
	if err := f.CleanUp(in("disk/NAS"), dead.number); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("beside another engine: %v", err)
	}
	left, err := find(func(e entry) bool { return e.at == in("old/NAS") || e.at == in("disk/NAS") })
	if err != nil || len(left) != 1 || left[0].number != living.number {
		t.Errorf("left are %v, %v", left, err)
	}
}

func TestTableOfMounts(t *testing.T) {
	all := parseTable(strings.Join([]string{
		`29 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw`,
		`90 29 0:51 / /home/ada/filebridge/My\040NAS\011\134\012x ro,nosuid,nodev,relatime shared:40 - fuse.sshfs filebridge:My\040NAS ro,user_id=1000,group_id=1000`,
		`91 90 0:52 / /home/ada/filebridge/My\040NAS\011\134\012x/sshfs rw - fuse.sshfs ada@example.com:/ rw`,
		`92 29 0:53 / /mnt/a\040-\040b rw shared:1 master:2 - tmpfs filebridge:x rw`,
		`93 29 0:51 /docs /mnt/docs ro shared:40 - fuse.sshfs filebridge:My\040NAS ro`,
		`nonsense`, ``,
	}, "\n"))
	want := []entry{
		{id: "29", parent: "1", at: "/"},
		{id: "90", parent: "29", number: 51, at: "/home/ada/filebridge/My NAS\t\\\nx", isOurs: true},
		{id: "91", parent: "90", number: 52, at: "/home/ada/filebridge/My NAS\t\\\nx/sshfs"},
		{id: "92", parent: "29", number: 53, at: "/mnt/a - b"},
		{id: "93", parent: "29", number: 51, at: "/mnt/docs", isOurs: true, isPart: true},
	}
	if fmt.Sprint(all) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", all, want)
	}
}

// Which mount a path leads to, from the table alone.
func TestCoveredMounts(t *testing.T) {
	const ours = "9 5 0:51 / /mnt/disk/NAS ro - fuse.sshfs filebridge:NAS ro\n"
	const system = "1 1 0:1 / / rw - rootfs rootfs rw\n2 1 8:1 / / rw - ext4 /dev/a rw\n5 2 8:2 / /mnt rw - ext4 /dev/b rw\n"
	for _, test := range []struct{ name, table, want string }{
		{"nothing", system + ours, ""},
		{"at the same place", system + ours + "10 9 0:52 / /mnt/disk/NAS rw - tmpfs x rw", "/mnt/disk/NAS"},
		{"above, in the same mount", system + ours + "10 5 0:52 / /mnt/disk rw - tmpfs x rw", "/mnt/disk"},
		{"on the mount in which it is", system + ours + "10 5 0:52 / /mnt rw - tmpfs x rw", "/mnt"},
		{"above that one", strings.ReplaceAll(system, "/mnt", "/a/mnt") + strings.ReplaceAll(ours, "/mnt", "/a/mnt") + "10 2 0:52 / /a rw - tmpfs x rw", "/a"},
		{"the first line is on top", "10 5 0:52 / /mnt/disk rw - tmpfs x rw\n" + system + ours, "/mnt/disk"},
		{"it is on what covers the other one", system + "4 5 0:52 / /mnt/disk rw - tmpfs x rw\n" + strings.Replace(ours, " 5 ", " 4 ", 1), ""},
		{"names that only begin alike", system + ours + "10 5 0:52 / /mnt/dis rw - tmpfs x rw\n11 5 0:53 / /mnt/disk/NAS2 rw - tmpfs x rw", ""},
		{"something in it", system + ours + "10 9 0:52 / /mnt/disk/NAS/a rw - tmpfs x rw", ""},
		// Every path begins at the old root folder.
		{"on the root folder", system + ours + "10 2 0:52 / / rw - tmpfs x rw", ""},
		// Whoever has another root folder does not see in which mount that is.
		{"in a world of its own", ours, ""},
		{"above it, in a world of its own", ours + "10 5 0:52 / /mnt rw - tmpfs x rw", "/mnt"},
		// The table can change while somebody reads it.
		{"mounts that are in each other", "5 6 8:2 / /mnt rw - ext4 a rw\n6 5 8:3 / /mnt/disk/NAS rw - ext4 b rw\n" + ours, ""},
	} {
		all := parseTable(test.table)
		if got := all[slices.IndexFunc(all, func(e entry) bool { return e.isOurs })].coveredAt(all); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

// Every program closes its files at its end, and nothing ends it while it waits there. So nobody may ask the engine about that.
func TestProgramEndsWhileTheEngineIsStopped(t *testing.T) {
	readsAndWrites(t, func(t *testing.T, env ...string) {
		f := testFront(t)
		place := newPlace(t)
		e := startEngine(t, place, env...)
		s := &server{t: t, front: f, place: place}
		c := s.command("sh", "-c", `exec 3<"$M/a" && cat <&3 && exec sleep 1000`)
		out, err := c.StdoutPipe()
		if err == nil {
			err = c.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(out, make([]byte, len("content of a"))); err != nil {
			t.Fatal(err)
		}
		e.c.Process.Signal(syscall.SIGSTOP)
		defer e.c.Process.Signal(syscall.SIGCONT)
		soon(t, "the engine is stopped", func() bool {
			status, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", e.c.Process.Pid))
			return strings.Contains(string(status), "State:\tT")
		})
		c.Process.Kill()
		ends(t, c)
	})
}

// While it starts another program, a program in Go cannot collect its memory, and while it wants to, it cannot answer. The copies of its
// open files are closed just then.
func TestEngineStartsProgramsWithItsOwnFileOpen(t *testing.T) {
	readsAndWrites(t, func(t *testing.T, env ...string) {
		testFront(t)
		e := startEngine(t, newPlace(t), env...)
		e.told("start programs", "started: <nil>")
	})
}
