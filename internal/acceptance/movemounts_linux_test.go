package acceptance

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// inOwnWorld makes a program run in a world of its own, in which a script has mounted disks that nobody
// else sees. In the script, $0 is the folder base. The program takes the place of the shell.
func inOwnWorld(base, script string) func(c *exec.Cmd) {
	return func(c *exec.Cmd) {
		c.Args = append([]string{"sh", "-c", script + "\n" + `exec "$@"`, base, c.Path}, c.Args[1:]...)
		c.Path = "/bin/sh"
		c.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
		}
	}
}

// needDisks skips the test where the system does not allow that.
func needDisks(t *testing.T, base string) {
	t.Helper()
	try := exec.Command("true")
	inOwnWorld(base, `mount -t tmpfs tmpfs "$0" || exit 1`)(try)
	if out, err := try.CombinedOutput(); err != nil {
		t.Skipf("this system does not allow a process with a disk of its own: %v %s", err, out)
	}
}

// startWithDisks starts an engine in such a world. The place that is returned shows base as the engine
// sees it.
func startWithDisks(t *testing.T, base, script string) *place {
	t.Helper()
	needDisks(t, base)
	e := prepare(t)
	e.init()
	e.wrap = inOwnWorld(base, script)
	e.launch()
	p := onThisComputer(e, base)
	p.root = seenBy(e.process.Process.Pid, base)
	return p
}

// seenBy is the path of a folder in the world of a process.
func seenBy(pid int, folder string) string {
	return filepath.Join(fmt.Sprintf("/proc/%d/root", pid), folder)
}

// A folder with a mounted disk in it would take the disk along. Its content would then be in the
// trash, for whoever empties that.
func TestFolderWithAMountedDiskStays(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	put(t, base, map[string]string{
		"photos/2024/a.jpg": "a", "photos/deep/my usb disk/": "", "photos/my usb": "a name that begins in the same way",
		"way to photos": "-> photos", "other/": "",
	})
	p := startWithDisks(t, base, `mount -t tmpfs tmpfs "$0/photos/deep/my usb disk" && mkdir "$0/photos/deep/my usb disk/films" || exit 1`)
	const disk = "photos/deep/my usb disk"
	put(t, p.root, map[string]string{disk + "/films/b.mkv": "b", disk + "/c.mkv": "c"})
	before := inventory(t, p.root)
	inPhotos := p.add("local", filepath.Join(base, "photos"), nil)
	for name, at := range map[string]wire.Location{
		"far above":                    p.at("photos"),
		"right above":                  p.at("photos/deep"),
		"the disk itself":              p.at(disk),
		"below a link":                 p.at("way to photos/deep"),
		"through another connection":   {Connection: inPhotos, Path: "deep"},
		"through that of the computer": {Connection: wire.LocalID, Path: strings.TrimPrefix(base, "/") + "/photos/deep"},
	} {
		elsewhere := wire.Location{Connection: at.Connection}
		switch at.Connection {
		case inPhotos:
			elsewhere.Path = "2024"
		case wire.LocalID:
			elsewhere.Path = strings.TrimPrefix(base, "/") + "/other"
		default:
			elsewhere.Path = "other"
		}
		for operation, request := range takingAway(at, elsewhere) {
			var reason wire.ErrorPayload
			if tr, err := p.ask(request); err != nil {
				reason = wire.ErrorPayload{Code: wire.CodeOf(err), Message: err.Error()}
			} else {
				reason = p.leftAlone(tr.ID)
			}
			if reason.Code != wire.CodeInUse || !strings.Contains(reason.Message, "my usb disk") {
				t.Errorf("%s %s: the reason does not name the disk: %+v", operation, name, reason)
			}
			p.tidyTrash("")
			p.tidyTrash("photos")
			p.tidyTrash("photos/deep")
			for _, folder := range []string{"photos", "photos/deep"} {
				before.anyTime(folder)
			}
			p.want(before)
		}
	}

	// What is on the disk has its trash there, and what has no disk in it can go.
	now := before
	deleted, trash := p.deletedNow(disk+"/films", disk+"/c.mkv")
	now = p.want(now.after(t, []string{filepath.Dir(trash), trash}, rename{disk + "/films", trash + "/films"}, rename{disk + "/c.mkv", trash + "/c.mkv"}))
	p.whole(p.restore(deleted), 2)
	p.tidyTrash(disk)
	before.anyTime(disk)
	now = p.want(before)
	// Between two disks nothing can be renamed, and nobody makes a copy instead.
	if reason := p.leftAlone(p.move("other", p.sources(disk+"/films")...)); reason.Code != wire.CodeCannotMove {
		t.Errorf("from one disk to another: %+v", reason)
	}
	p.want(now)
	p.whole(p.move("other", p.sources("photos/2024", "photos/my usb", "way to photos")...), 3)
	p.want(now.after(t, nil, rename{"photos/2024", "other/2024"}, rename{"photos/my usb", "other/my usb"}, rename{"way to photos", "other/way to photos"}))
}

// The disk goes away in the middle of a move, as if somebody had pulled it out, and comes back
// later. Its folder is still there meanwhile, and empty. Nothing may go into it, because nobody would
// find it there when the disk is back.
func TestMoveToADiskThatIsNotMounted(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	put(t, base, map[string]string{"usb/": "", "keep/": "", "holiday.mp4": "the only one", "wedding.mp4": "another one"})
	// The disk itself stays in the folder keep, so that its content is still there when it comes
	// back. The files pull and plug say when, and the script answers with files too.
	p := startWithDisks(t, base, `
		mount -t tmpfs tmpfs "$0/keep" && mkdir "$0/keep/in" "$0/keep/out" && mount --bind "$0/keep" "$0/usb" || exit 1
		wait_for() { while [ ! -e "$0/$1" ]; do kill -0 $$ || exit; sleep 0.01; done; }
		(wait_for pull; umount -l "$0/usb" && : > "$0/pulled"; wait_for plug; mount --bind "$0/keep" "$0/usb" && : > "$0/plugged") &`)
	ask := func(question, answer string) {
		t.Helper()
		put(t, base, map[string]string{question: ""})
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
			if _, err := plain.Stat(filepath.Join(base, answer)); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("nobody has written %q", answer)
			}
		}
	}
	const files = 2000
	things, names := map[string]string{}, []string{}
	for i := range files {
		name := fmt.Sprintf("%04d.jpg", i)
		things["in/"+name] = name
		names = append(names, name)
	}
	put(t, p.disk("keep"), things)
	before := inventory(t, p.disk("keep"))

	// With the disk, this one cannot be done, and nobody makes a copy instead.
	only := p.move("usb", p.sources("holiday.mp4")...)
	if reason := p.leftAlone(only); reason.Code != wire.CodeCannotMove {
		t.Errorf("from one disk to another: %+v", reason)
	}
	// The engine stands still while the disk goes. It is quick, so this test looks at the disk itself to
	// see that it has begun. If it is done with all of them all the same, they go back in the same way.
	arrived := func(folder string) int {
		t.Helper()
		names, err := plain.ReadDir(p.disk("keep/" + folder))
		if err != nil {
			t.Fatal(err)
		}
		return len(names)
	}
	signal := func(s syscall.Signal) {
		t.Helper()
		if err := p.process.Process.Signal(s); err != nil {
			t.Fatal(err)
		}
	}
	from, to, id := "in", "out", ""
	for try := 1; ; try++ {
		var sources []wire.Location
		for _, name := range names {
			sources = append(sources, p.at("usb/"+from+"/"+name))
		}
		id = p.move("usb/"+to, wire.Sources(sources...)...)
		for deadline := time.Now().Add(time.Minute); arrived(to) < 5; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the move has not begun")
			}
		}
		signal(syscall.SIGSTOP)
		if err := awaitStopped(p.process.Process.Pid); err != nil {
			t.Fatal(err)
		}
		if arrived(from) > 0 {
			break
		}
		signal(syscall.SIGCONT)
		if try == 10 {
			t.Fatalf("the engine was always done with all %d files before it could be stopped", files)
		}
		p.whole(id, files)
		from, to = to, from
	}
	ask("pull", "pulled")
	signal(syscall.SIGCONT)
	// Without it, the system would allow both.
	p.transfer(http.MethodPost, only, "/retry")
	late := p.move("usb/"+to, p.sources("wedding.mp4")...) // the folder is missing now
	lost := func(what, id string) int64 {
		t.Helper()
		got := p.await(id, "waiting", hasStopped)
		if got.State != wire.TransferWaiting || got.Reason == nil || got.Reason.Code != wire.CodePathNotFound || got.Files.Failed != 0 {
			t.Fatalf("%s: %s", what, summary(got))
		}
		return got.Files.Done
	}
	done := lost("the move that had begun", id)
	lost("the move that was tried again", only)
	for _, id := range []string{id, only} {
		p.transfer(http.MethodPost, id, "/pause")
		p.transfer(http.MethodPost, id, "/resume")
	}
	time.Sleep(time.Second)
	if again := lost("after a pause", id); again != done {
		t.Errorf("without the disk, %d more files were moved", again-done)
	}
	lost("after a pause", only)
	p.transfer(http.MethodPost, late, "/cancel")
	// Outside of the world of the engine nothing was ever mounted there.
	wantTree(t, filepath.Join(base, "usb"), tree{})
	stays := func() {
		t.Helper()
		for name, content := range map[string]string{"holiday.mp4": "the only one", "wedding.mp4": "another one"} {
			if text := readFile(t, filepath.Join(base, name)); text != content {
				t.Errorf("%s has %q", name, text)
			}
		}
	}
	stays()
	p.nothingLostIn("keep", before)

	ask("plug", "plugged")
	p.whole(id, files) // by itself
	if reason := p.leftAlone(only); reason.Code != wire.CodeCannotMove {
		t.Errorf("when the disk is back: %+v", reason)
	}
	var ways []rename
	for _, name := range names {
		if to == "out" { // otherwise they are where they were
			ways = append(ways, rename{"in/" + name, "out/" + name})
		}
	}
	before.anyTime("in")
	before.anyTime("out")
	wantInventory(t, p.disk("keep"), before.after(t, nil, ways...))
	wantTree(t, filepath.Join(base, "usb"), tree{})
	stays()
}
