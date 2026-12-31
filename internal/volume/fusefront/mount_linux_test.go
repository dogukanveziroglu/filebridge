package fusefront

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestFilesAndFolders(t *testing.T) {
	m := newMemory("a.txt", "docs/b with a space.txt", "docs/deep/c.txt")
	total, free := int64(100<<20), int64(25<<20)
	m.space = wire.Space{Total: &total, Free: &free}
	s := mountView(t, m)
	s.want(`cat "$M/a.txt" "$M/docs/b with a space.txt"`, "content of a.txtcontent of docs/b with a space.txt")
	s.want(`cd $M && find . | sort`, ".\n./a.txt\n./docs\n./docs/b with a space.txt\n./docs/deep\n./docs/deep/c.txt")
	s.want(`stat -c "%A %h %s %F" $M $M/docs $M/a.txt`, "drwxr-x--- 1 0 directory\ndrwxr-x--- 1 0 directory\n-rw------- 1 16 regular file")
	s.want(`[ $(stat -c "%u %g" $M/a.txt) = "$(id -u) $(id -g)" ] 2>/dev/null; stat -c %u-%g $M/a.txt | grep -cx $(id -u)-$(id -g)`, "1")
	s.want(`TZ=UTC stat -c "%x|%y|%z" $M/a.txt`, strings.TrimSuffix(strings.Repeat("2026-12-24 18:00:00.000000000 +0000|", 3), "|"))
	s.want(`df --output=size,avail,fstype,source $M | tail -1`, "102400 25600 fuse.sshfs filebridge:NAS")
	s.want(`cp -r $M/docs copied && diff -r $M/docs copied && echo same`, "same")
	s.want(`echo more >>copied/deep/c.txt && touch copied/new && rm -r copied && echo "it belongs to the user"`, "it belongs to the user")
	s.want(`cat $M/none 2>&1 | grep -o "No such file or directory"`, "No such file or directory")
	for _, change := range []string{"touch $M/new", "mkdir $M/new", "rm -f $M/a.txt", "mv $M/a.txt $M/b.txt", "rmdir $M/docs", "ln -s x $M/link", "chmod 600 $M/a.txt", "truncate -s 0 $M/a.txt"} {
		if got := s.sh(change); !strings.Contains(got, "Read-only file system") {
			t.Errorf("%s: got %q", change, got)
		}
	}
	s.want(`sh -c 'echo x >>$M/a.txt' 2>&1 | grep -o "Read-only file system"`, "Read-only file system")
	if got := s.sh(`gio info -f $M`); !strings.Contains(got, "filesystem::remote: TRUE") && !strings.Contains(got, "not found") {
		t.Errorf("file managers do not know that it is a remote folder: %s", got)
	}
}

func TestSpaceThatNobodyKnows(t *testing.T) {
	for _, test := range []struct {
		name        string
		total, free int64 // -1: nobody knows it
		want        string
	}{
		{"nothing", -1, -1, "1099511627776 1099511627776"},
		{"only what is free", -1, 10 << 20, "1099511627776 10240"},
		{"only the total", 10 << 20, -1, "10240 10240"},
		{"nonsense", 10 << 20, 20 << 20, "10240 10240"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := newMemory()
			if test.total >= 0 {
				m.space.Total = &test.total
			}
			if test.free >= 0 {
				m.space.Free = &test.free
			}
			mountView(t, m).want(`df --output=size,avail $M | tail -1 | tr -s " " | sed "s/^ //"`, test.want)
		})
	}
}

// A comma begins another option, and one of them opens the folder for all users.
func TestNameOfAVolumeIsNoOption(t *testing.T) {
	f := testFront(t)
	options := func(s *server) (options, source string) {
		t.Helper()
		all, err := table()
		if err != nil {
			t.Fatal(err)
		}
		text, _ := os.ReadFile("/proc/self/mountinfo")
		for i, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
			if all[i].at == s.place {
				words := strings.Fields(line)
				return words[5] + " " + words[len(words)-1], words[len(words)-2]
			}
		}
		t.Fatal("it is not in the table")
		return "", ""
	}
	usual, _ := options(mountAt(t, f, newMemory(), volume.Mount{Volume: "v", Name: "NAS", Place: newPlace(t)}))
	if !strings.Contains(usual, "ro,nosuid,nodev,noexec") || !strings.Contains(usual, "default_permissions") || strings.Contains(usual, "allow_other") {
		t.Errorf("the options are %s", usual)
	}
	for name, want := range map[string]string{
		"Photos, 2024":          `filebridge:Photos,\0402024`,
		"docs,allow_other":      `filebridge:docs,allow_other`,
		"docs,rw,suid":          `filebridge:docs,rw,suid`,
		`a\b`:                   `filebridge:a\134b`,
		`docs\,allow_other`:     `filebridge:docs\134,allow_other`,
		`docs\\,allow_other,\`:  `filebridge:docs\134\134,allow_other,\134`,
		"fsname=x,subtype=ext4": `filebridge:fsname=x,subtype=ext4`,
		"Büro ü":                `filebridge:Büro\040ü`,
	} {
		got, source := options(mountAt(t, f, newMemory(), volume.Mount{Volume: "v", Name: name, Place: newPlace(t)}))
		if got != usual || source != want {
			t.Errorf("%q: got %s from %s", name, got, source)
		}
	}
}

// start begins a program that uses the volume, and ends it with the test.
func (s *server) start(name string, args ...string) *exec.Cmd {
	s.t.Helper()
	c := s.command(name, args...)
	if err := c.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return c
}

func pids(programs []wire.Program) (all []int) {
	for _, p := range programs {
		all = append(all, p.PID)
	}
	return all
}

// The folder says who uses it, also while the server is silent, and stays until they have gone or somebody insists.
func TestUnmountWhileProgramsUseTheFolder(t *testing.T) {
	m := newMemory("a", "dir/b", "silent")
	s := mountView(t, m)
	defer m.hold("read silent")()
	var want []int
	want = append(want, s.start("sh", "-c", `cd $M/dir && echo >"$0" && exec sleep 1000`, filepath.Join(filepath.Dir(s.place), "stands")).Process.Pid)
	want = append(want, s.start("sh", "-c", `exec sleep 1000 <$M/a`).Process.Pid)
	want = append(want, s.start("cat", s.at("silent")).Process.Pid)
	want = append(want, s.start("python3", "-c", `
import ctypes, os, sys, time
libc = ctypes.CDLL(None)
libc.mmap.restype = ctypes.c_void_p
fd = os.open(sys.argv[1], os.O_RDONLY)
libc.mmap(None, ctypes.c_size_t(4096), 1, 2, fd, ctypes.c_long(0))
os.close(fd)
open("mapped", "w").close()
time.sleep(1000)`, s.at("a")).Process.Pid)
	<-m.waiting
	soon(t, "all four use it", func() bool { return len(users(s.place)) == 4 && s.sh("ls stands mapped 2>&1 | wc -l") == "2" })
	slices.Sort(want)

	begun := time.Now()
	found := users(s.place)
	if !slices.Equal(pids(found), want) || time.Since(begun) > statLimit {
		t.Errorf("after %v: got %v, want %v", time.Since(begun), found, want)
	}
	if i := slices.IndexFunc(found, func(p wire.Program) bool { return p.Name == "cat" }); i < 0 {
		t.Errorf("the programs have no names: %v", found)
	}
	err := s.Unmount(false)
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeInUse || e.Details == nil || !slices.Equal(pids(e.Details.Programs), want) || !strings.Contains(e.Message, "cat (") || !strings.Contains(e.Message, " and 1 more") {
		t.Fatalf("got %v", err)
	}
	if isClosed(s.Gone()) || !slices.Equal(s.Places(), []string{s.place}) {
		t.Error("it has gone all the same")
	}
	if others := users(s.place + "2"); len(others) != 0 {
		t.Errorf("a place with a longer name: %v", others)
	}

	// With force, the folder is empty at once, and an open file goes on.
	open, err := os.Open(s.at("dir/b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Unmount(true); err != nil {
		t.Fatal(err)
	}
	if !isClosed(s.Gone()) || isClosed(s.Ended()) || len(s.Places()) != 0 {
		t.Error("it is still there, or the open files have gone too")
	}
	if text, err := io.ReadAll(open); err != nil || string(text) != "content of dir/b" {
		t.Errorf("the open file: %q, %v", text, err)
	}
	open.Close()
	if err := s.Unmount(true); err != nil {
		t.Errorf("once more: %v", err)
	}
}

// A file that one program has sent to another one is open, and belongs to neither of them until it is taken.
func TestUnmountWhileNobodyCanSayWhatUsesIt(t *testing.T) {
	s := mountView(t, newMemory("a"))
	end, begun := s.send("a"), time.Now()
	err := s.Unmount(false)
	if took := time.Since(begun); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "nobody can say what") || took < busyLimit || took > 10*busyLimit {
		t.Errorf("after %v: got %v", took, err)
	}
	end()

	time.AfterFunc(busyLimit/5, s.send("a")) // such as a program that is about to start another one
	if err := s.Unmount(false); err != nil {
		t.Errorf("used only for a moment: %v", err)
	}

	// The same on a slow computer, where the first try alone takes longer than the limit.
	f, ran := testFront(t), filepath.Join(t.TempDir(), "ran")
	s = mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: newPlace(t)})
	f.found = script(t, fmt.Sprintf(`said=$('%s' "$@" 2>&1); how=$?; echo >'%s'; sleep %f; echo "$said" >&2; exit $how`, f.found, ran, 1.1*busyLimit.Seconds()))
	end = s.send("a")
	unmounted := make(chan error, 1)
	go func() { unmounted <- s.Unmount(false) }()
	soon(t, "the first try is over", func() bool { return isRunning(ran) })
	end()
	if err := <-unmounted; err != nil {
		t.Errorf("used only for a moment on a slow computer: %v", err)
	}
}

// send sends an open file of the volume to nobody. Until the end, it is in use, and no program has it.
func (s *server) send(name string) (end func()) {
	s.t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	f, err := os.Open(s.at(name))
	if err != nil {
		s.t.Fatal(err)
	}
	if err := errors.Join(unix.Sendmsg(pair[0], []byte{1}, unix.UnixRights(int(f.Fd())), nil, 0), f.Close()); err != nil {
		s.t.Fatal(err)
	}
	return func() { _ = errors.Join(unix.Close(pair[0]), unix.Close(pair[1])) }
}

// The home folder can be bound to a second place too. What is unmounted at one of them goes at the other one, so a program there is in the way.
func TestProgramUsesTheVolumeAtItsSecondPlace(t *testing.T) {
	first, above := newOther(t), newOther(t)
	second := filepath.Join(above, "second")
	if err := unix.Mount("somebody", first, "tmpfs", 0, ""); err != nil {
		t.Skip("only root of a namespace can mount this: ", err)
	}
	place := filepath.Join(first, "NAS")
	if err := errors.Join(unix.Mount("", first, "", unix.MS_SHARED, ""), os.Mkdir(second, 0o700), unix.Mount(first, second, "", unix.MS_BIND, ""), os.Mkdir(place, 0o700)); err != nil {
		t.Fatal(err)
	}
	s := mountAt(t, testFront(t), newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place})
	if got := s.Places(); len(got) != 2 || !slices.Contains(got, filepath.Join(second, "NAS")) {
		t.Fatalf("it is at %v", got)
	}
	c := s.start("sh", "-c", `exec sleep 1000 <"$0/NAS/a"`, second)
	soon(t, "it uses the file", func() bool { return len(users(filepath.Join(second, "NAS"))) == 1 })
	err := s.Unmount(false)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || !slices.Equal(pids(e.Details.Programs), []int{c.Process.Pid}) {
		t.Errorf("got %v", err)
	}
	c.Process.Kill()
	ends(t, c)

	// The second place goes with the first one, so nobody has to unmount what hides it. And at its path is a server of the user, which stays.
	hidden := filepath.Join(second, "NAS")
	if err := errors.Join(unix.Mount("somebody", above, "tmpfs", 0, ""), os.MkdirAll(hidden, 0o700)); err != nil {
		t.Fatal(err)
	}
	other := s.start("sh", "-c", `cd "$0" && exec sleep 1000`, hidden)
	soon(t, "a program is in the folder of the user", func() bool { return len(users(hidden)) == 1 })
	end := s.send("a")
	if err := s.Unmount(false); wire.CodeOf(err) != wire.CodeInUse || !strings.Contains(err.Error(), "nobody can say what") {
		t.Errorf("something else uses it: %v", err)
	}
	end()
	other.Process.Kill()
	ends(t, other)
	mountTheirs(t, s.front, hidden)
	if err := s.Unmount(false); err != nil || len(s.Places()) != 0 || !isClosed(s.Gone()) {
		t.Errorf("%v, and it is at %v", err, s.Places())
	}
	if err := errors.Join(unix.Unmount(hidden, unix.MNT_DETACH), unix.Unmount(above, 0), unix.Unmount(second, 0)); err != nil {
		t.Errorf("what was mounted there is gone: %v", err)
	}
}

// The path is in what fusermount3 says, and can have any word in it.
func TestOnlyTheReasonSaysThatItIsBusy(t *testing.T) {
	f := testFront(t)
	place := filepath.Join(filepath.Dir(newPlace(t)), "is busy", "busybox")
	if err := os.MkdirAll(place, 0o700); err != nil {
		t.Fatal(err)
	}
	s := mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place})
	real := f.found
	defer func() { f.found = real }()
	f.found = script(t, `echo "fusermount3: failed to unmount $3: Invalid argument" >&2; exit 1`)
	err := s.Unmount(false)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInternal || e.Message != place+" cannot be unmounted: failed to unmount "+place+": Invalid argument" {
		t.Errorf("got %v", err)
	}
}

// Nothing can be written to this computer by somebody who believes that it goes to the server. And nobody can take the folder for an empty
// one: a program that mirrors it would delete its copies.
func TestFolderBelowTheMount(t *testing.T) {
	f := testFront(t)
	mode := func(place string) string {
		info, err := os.Stat(place)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().String()
	}
	for _, isOurs := range []bool{true, false} {
		place, want := newPlace(t), "drwx------"
		if isOurs {
			want = "d---------"
		}
		for _, before := range []os.FileMode{volume.Closed, 0o300, 0o400, 0o700} { // after an unmount, and after a crash
			if !isOurs && before != 0o700 {
				continue
			}
			if err := os.Chmod(place, before); err != nil {
				t.Fatal(err)
			}
			s := mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place, IsOurs: isOurs})
			if err := s.Unmount(false); err != nil {
				t.Fatal(err)
			}
			if got := mode(place); got != want {
				t.Errorf("ours: %v: the folder has %s after an unmount", isOurs, got)
			}
			if isOurs {
				as := ""
				if os.Getuid() == 0 { // of a namespace, and may do everything
					as = "setpriv --bounding-set=-all --inh-caps=-all "
				}
				s.want(as+`touch $M/x 2>&1 | grep -o "Permission denied"`, "Permission denied")
				s.want(as+`ls -A $M 2>&1 | grep -o "Permission denied"`, "Permission denied")
				s.want(`mkdir -p mirror && touch mirror/a && `+as+`rsync -a --delete $M/ mirror/ >/dev/null 2>&1; echo $?; ls mirror`, "23\na")
			}
		}
	}
	// Also if nothing could be mounted. And while fusermount3 is at work, everybody else gets an error too.
	place := newPlace(t)
	during := filepath.Join(filepath.Dir(place), "during")
	f.found = script(t, `stat -c %a "`+place+`" >"`+during+`"; echo no >&2; exit 1`)
	if _, err := f.Mount(newMemory(), volume.Mount{Volume: "v", Name: "NAS", Place: place, IsOurs: true}); err == nil {
		t.Fatal("it was mounted")
	}
	if got := mode(place); got != "d---------" {
		t.Errorf("the folder has %s after a mount that has failed", got)
	}
	if got, err := os.ReadFile(during); err != nil || string(got) != "300\n" {
		t.Errorf("while it is mounted, the folder has %q, %v", got, err)
	}
	os.Chmod(place, 0o700)
}

// inFolder returns what is in the folder of a volume that is off. It has to be opened for that. A volume that is still there would refuse it.
func inFolder(place string) ([]os.DirEntry, error) {
	info, err := os.Stat(place)
	if err == nil {
		err = os.Chmod(place, 0o700)
	}
	if err != nil {
		return nil, err
	}
	defer os.Chmod(place, info.Mode().Perm())
	return os.ReadDir(place)
}

func script(t *testing.T, text string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "fusermount3")
	if err := os.WriteFile(name, []byte("#!/bin/sh\n"+text+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return name
}

// The mount goes along if a folder above it gets another name.
func TestFolderAboveGetsAnotherName(t *testing.T) {
	s := mountView(t, newMemory("a"))
	up := filepath.Dir(s.place)
	if err := os.Rename(up, up+" 2"); err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(up+" 2", "NAS")
	if got := s.Places(); !slices.Equal(got, []string{now}) {
		t.Fatalf("it is at %v", got)
	}
	if text, err := os.ReadFile(filepath.Join(now, "a")); err != nil || string(text) != "content of a" {
		t.Errorf("got %q, %v", text, err)
	}
	if err := s.Unmount(false); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(now); err != nil || info.Mode().Perm() != volume.Closed || !isClosed(s.Gone()) {
		t.Errorf("after the unmount: %v, %v", info, err)
	}
	os.Chmod(now, 0o700)
}

// Somebody else unmounts it, also while a file is open. Then it is off, and can be mounted again beside the old one.
func TestSomebodyElseUnmounts(t *testing.T) {
	m := newMemory("a")
	s := mountView(t, m)
	open, err := os.Open(s.at("a"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	s.want("fusermount3 -uz $M; stat -c %a $M", "0")
	soon(t, "the front has seen it", func() bool { return isClosed(s.Gone()) })
	if isClosed(s.Ended()) {
		t.Fatal("the front has ended while a file is open")
	}
	other := newMemory("b")
	again := mountAt(t, s.front, other, volume.Mount{Volume: "v_test", Name: "NAS", Place: s.place, IsOurs: true})
	if text, err := io.ReadAll(open); err != nil || string(text) != "content of a" {
		t.Errorf("the old file: %q, %v", text, err)
	}
	s.want("ls $M; cat $M/b", "b\ncontent of b")
	open.Close()
	soon(t, "the old front has ended", func() bool { return isClosed(s.Ended()) })
	if len(s.Places()) != 0 || s.Unmount(true) != nil {
		t.Error("the old one believes that it has a place")
	}
	again.want("cat $M/b", "content of b")
}

// A container that has the home folder has a copy of the mount, and does not hear that it is gone here. It can run for days, and must not
// keep the volume from anything.
func TestContainerHasACopyOfTheMount(t *testing.T) {
	m := newMemory("a")
	s := mountView(t, m)
	container := s.start("unshare", "-m", "--propagation", "private", "sh", "-c", `echo >"$0" && exec sleep 1000`, filepath.Join(filepath.Dir(s.place), "runs"))
	for !isRunning(filepath.Join(filepath.Dir(s.place), "runs")) {
		if container.ProcessState != nil || exec.Command("unshare", "-m", "true").Run() != nil {
			t.Skip("nobody may copy the mounts here")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := s.Unmount(false); err != nil {
		t.Fatal(err)
	}
	if !isClosed(s.Gone()) || len(s.Places()) != 0 {
		t.Error("it is still there")
	}
	again := mountAt(t, s.front, newMemory("b"), volume.Mount{Volume: "v_test", Name: "NAS", Place: s.place, IsOurs: true})
	again.want("cat $M/b", "content of b")
	if isClosed(s.Ended()) {
		t.Error("the container has lost its copy")
	}
	container.Process.Kill()
	soon(t, "the old front has ended", func() bool { return isClosed(s.Ended()) })
	again.want("cat $M/b", "content of b")
}

func isRunning(mark string) bool {
	_, err := os.Stat(mark)
	return err == nil
}

// The system gives the number of a mount to the next one. Whoever has it no longer must not touch that one.
func TestNumberGoesToTheNextMount(t *testing.T) {
	f := testFront(t)
	f.every = time.Hour
	hasMet := false
	for range 50 {
		old := mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v_1", Name: "old", Place: newPlace(t)})
		// It can be busy for a moment, as in unmount.
		soon(t, "somebody has unmounted it", func() bool { return old.sh("fusermount3 -u $M") == "" })
		// The front of the old one may not know yet.
		next := mountAt(t, f, newMemory("b"), volume.Mount{Volume: "v_2", Name: "next", Place: newPlace(t)})
		if got := old.Places(); len(got) != 0 {
			t.Errorf("the old one is at %v", got)
		}
		if err := old.Unmount(true); err != nil {
			t.Error(err)
		}
		if next.Number() == old.Number() {
			hasMet = true
			if !old.Mounted.(*mounted).isAway() {
				t.Error("the old one counts as one that is still there, and what programs have saved in it as half")
			}
		}
		soon(t, "the old one has ended", func() bool { return isClosed(old.Gone()) })
		next.want("cat $M/b", "content of b")
		if err := next.Unmount(false); err != nil {
			t.Fatal(err)
		}
	}
	if !hasMet {
		t.Skip("this system has not given a number twice")
	}
}

// The place is chosen by the user, and the system writes some characters of it in another way.
func TestStrangePlaces(t *testing.T) {
	f := testFront(t)
	for _, name := range []string{"a b", " ", "-o allow_other", "--", "a,b", `back\slash`, `\040`, "two\nlines", "tab\t", "ü", "u\u0308", "a - b", "#", "'\"$HOME", "(deleted)"} {
		place := filepath.Join(filepath.Dir(newPlace(t)), name)
		if err := os.Mkdir(place, 0o700); err != nil {
			t.Fatal(err)
		}
		s := mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place, IsOurs: true})
		if got := s.Places(); !slices.Equal(got, []string{place}) {
			t.Errorf("%q: it is at %q", name, got)
		}
		program := s.command("sh", "-c", `cd "$M" && exec cat`)
		in, err := program.StdinPipe()
		if err == nil {
			err = program.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		soon(t, "a program uses it", func() bool { return slices.Equal(pids(users(place)), []int{program.Process.Pid}) })
		if err := s.Unmount(false); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("%q: got %v", name, err)
		}
		in.Close()
		ends(t, program)
		if err := s.Unmount(false); err != nil || !isClosed(s.Gone()) {
			t.Errorf("%q: %v", name, err)
		}
		if all, err := inFolder(place); err != nil || len(all) != 0 {
			t.Errorf("%q: %v, %v", name, all, err)
		}
	}
}

// Hundreds of programs wait for a server that is silent. Everything else goes on, and each of them can be ended.
func TestManyProgramsWait(t *testing.T) {
	const n = 200
	m := newMemory("good")
	s := mountView(t, m)
	var all []*exec.Cmd
	for i := range n {
		name := fmt.Sprint("silent ", i)
		m.put(name, name)
		defer m.hold([]string{"look ", "open ", "read "}[i%3] + name)()
		all = append(all, s.start("cat", s.at(name)))
	}
	for range n {
		<-m.waiting
	}
	begun := time.Now()
	s.want("cat $M/good; ls $M | wc -l; df $M | wc -l", fmt.Sprintf("content of good%d\n2", n+1))
	t.Log("the others needed", time.Since(begun))
	for _, c := range all {
		c.Process.Kill()
	}
	for _, c := range all {
		ends(t, c)
	}
}

// Many volumes come and go at the same time at the start and the end of the engine.
func TestManyMountsAtOnce(t *testing.T) {
	f := testFront(t)
	for n := range 32 {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			name := fmt.Sprint("file ", n)
			for range 5 {
				s := mountAt(t, f, newMemory(name), volume.Mount{Volume: fmt.Sprint("v_", n), Name: name, Place: newPlace(t), IsOurs: true})
				if got := s.Places(); !slices.Equal(got, []string{s.place}) {
					t.Errorf("it is at %v", got)
				}
				s.want("ls $M; cat $M/*", name+"\ncontent of "+name)
				if isClosed(s.Gone()) {
					t.Error("it has gone by itself")
				}
				if err := s.Unmount(n%2 == 0); err != nil && wire.CodeOf(err) != wire.CodeInUse {
					t.Error(err)
				}
			}
		})
	}
}

// If the connection to the kernel is cut, nobody can use the folder any more, and it must not stay like that.
func TestConnectionIsCut(t *testing.T) {
	s := mountView(t, newMemory("a"))
	if !cut(s.Number()) {
		t.Fatal("the mount has gone")
	}
	soon(t, "it has gone", func() bool { return isClosed(s.Gone()) && isClosed(s.Ended()) })
	s.want("stat -c %a $M", "0")
}

// An unmount would hit what somebody has mounted on top, or a server of the user at the same path on a disk that hides the volume.
func TestSomethingElseOnTop(t *testing.T) {
	for up := range 3 {
		s := mountView(t, newMemory("a"))
		on := s.place
		for range up {
			on = filepath.Dir(on)
		}
		if err := unix.Mount("somebody", on, "tmpfs", 0, ""); err != nil {
			t.Skip("only root of a namespace can mount this: ", err)
		}
		t.Cleanup(func() { unix.Unmount(on, unix.MNT_DETACH) }) // if the test ends early
		if on != s.place {
			if err := os.MkdirAll(s.place, 0o700); err != nil {
				t.Fatal(err)
			}
			mountTheirs(t, s.front, s.place)
		}
		before, err := table()
		if err != nil {
			t.Fatal(err)
		}
		for _, force := range []bool{false, true} {
			err := s.Unmount(force)
			if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Message != "Something else is mounted on top of "+on+". Unmount that first" {
				t.Errorf("%s, force %v: %v", on, force, err)
			}
		}
		if now, err := table(); err != nil || fmt.Sprint(now) != fmt.Sprint(before) || isClosed(s.Gone()) {
			t.Errorf("%s: something is gone: %v", on, err)
		}
		if err := unix.Unmount(on, unix.MNT_DETACH); err != nil {
			t.Fatal(err)
		}
		if err := s.Unmount(false); err != nil {
			t.Error(err)
		}
	}
}

// mountTheirs mounts a server of the user at a place, whose program has ended.
func mountTheirs(t *testing.T, f *front, place string) {
	t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	socket := os.NewFile(uintptr(pair[1]), "")
	err = f.helped("-o", "ro,subtype="+mountType+",fsname=ada@example.com:/", "--", place, socket)
	socket.Close()
	unix.Close(pair[0])
	if err != nil {
		t.Fatal(err)
	}
}

// The folder that the engine has made is below it then, and nobody may change the rights of what is on top.
func TestSomethingElseAtThePlace(t *testing.T) {
	f := testFront(t)
	theirs, place := newPlace(t), newPlace(t)
	if err := errors.Join(os.Chmod(theirs, 0o755), os.Chmod(place, volume.Closed)); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(theirs, place, "", unix.MS_BIND, ""); err != nil {
		t.Skip("only root of a namespace can mount this: ", err)
	}
	_, err := f.Mount(newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place, IsOurs: true})
	want := "The folder " + place + " cannot be opened: Something else is mounted at " + place + ". Unmount that first, or choose another place."
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Message != want {
		t.Errorf("got %v", err)
	}
	if info, err := os.Stat(theirs); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the folder of the user is %v, %v", info.Mode(), err)
	}
	if err := unix.Unmount(place, 0); err != nil {
		t.Fatal(err)
	}
	mountAt(t, f, newMemory("a"), volume.Mount{Volume: "v", Name: "NAS", Place: place, IsOurs: true})
}

// An engine without room for another open file cannot read the table of mounts. Then nobody may say that the folder is unmounted.
func TestNobodyCanSayWhatIsMounted(t *testing.T) {
	s := mountView(t, newMemory("a"))
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 3, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	_, isUnknown := table()
	places, unmounted, forced := s.Places(), s.Unmount(false), s.Unmount(true)
	cleaned, away := s.front.CleanUp(s.place, 0), s.front.away(s.place)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if isUnknown == nil {
		t.Fatal("the table can still be read")
	}
	if !slices.Equal(places, []string{s.place}) {
		t.Errorf("it is at %q", places)
	}
	for what, err := range map[string]error{"unmounted": unmounted, "unmounted with force": forced, "cleaned up": cleaned, "taken away": away} {
		if err == nil || !strings.Contains(err.Error(), "Nobody can say what is mounted") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if isClosed(s.Gone()) || !slices.Equal(s.Places(), []string{s.place}) {
		t.Error("it has gone")
	}
	if err := s.Unmount(false); err != nil || len(s.Places()) != 0 {
		t.Errorf("%v, and it is at %q", err, s.Places())
	}
}

// Only a folder of the volume can be bound to another place. A path below that place is not one from the top of the volume, so nobody may
// hear of it. But an unmount takes it along.
func TestFolderOfAVolumeElsewhere(t *testing.T) {
	s := mountView(t, newMemory("a", "docs/a"))
	bind := func(from, to string) {
		if err := unix.Mount(from, to, "", unix.MS_BIND, ""); err != nil {
			t.Skip("only root of a namespace can do this: ", err)
		}
	}
	part, whole := newPlace(t), newPlace(t)
	bind(s.at("docs"), part)
	bind(s.place, whole)
	got := s.Places()
	slices.Sort(got)
	want := []string{s.place, whole}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if err := s.Unmount(false); err != nil {
		t.Fatal(err)
	}
	for _, place := range []string{part, whole, s.place} {
		if all, err := os.ReadDir(place); err != nil || len(all) != 0 {
			t.Errorf("%s: %v, %v", place, all, err)
		}
	}

	// It does not count for the volume either, as a copy in a container.
	s = mountAt(t, s.front, newMemory("a", "docs/a"), volume.Mount{Volume: "v_test", Name: "NAS", Place: s.place})
	bind(s.at("docs"), part)
	s.want("fusermount3 -uz $M; stat -c %a $M", "0")
	soon(t, "the front has seen it", func() bool { return isClosed(s.Gone()) })
	if text, err := os.ReadFile(filepath.Join(part, "a")); err != nil || string(text) != "content of docs/a" || isClosed(s.Ended()) {
		t.Errorf("what is bound elsewhere has gone too: %q, %v", text, err)
	}
}

// The open device never reaches another program that the engine starts. That one would keep the mount alive after a crash.
func TestDeviceStaysInTheEngine(t *testing.T) {
	f := testFront(t)
	place := newPlace(t)
	file, err := f.open(volume.Mount{Name: "NAS", Place: place}, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer f.away(place)
	defer unix.Close(file)
	if flags, err := unix.FcntlInt(uintptr(file), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("other programs get it: %#x, %v", flags, err)
	}
	s := mountView(t, newMemory())
	files, _ := os.ReadDir("/proc/self/fd")
	n := 0
	for _, f := range files {
		if to, _ := os.Readlink("/proc/self/fd/" + f.Name()); to == devicePath {
			n++
			number, _ := strconv.Atoi(f.Name())
			if flags, err := unix.FcntlInt(uintptr(number), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
				t.Errorf("other programs get %s: %#x, %v", f.Name(), flags, err)
			}
		}
	}
	if n < 3 {
		t.Errorf("only %d open devices", n)
	}
	s.want("ls -l /proc/self/fd | grep -c fuse", "0")
}

// What fusermount3 says is for the user, and what it does not do in time is not waited for.
func TestProgramThatMountsFails(t *testing.T) {
	for _, test := range []struct{ name, script, want string }{
		{"refused", "echo 'fusermount3: mount failed: Permission denied' >&2; exit 1", "mount failed: Permission denied. Choose a folder in your home folder"},
		{"without a word", "exit 3", "exit status 3"},
		{"it does not end", "exec sleep 1000", "has not"},
		{"it says that it has mounted, and has not", "exit 0", "does not say how to use it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := testFront(t)
			if test.name == "it does not end" { // all others need the usual time on a slow computer
				f.limit = time.Second
			}
			f.found = script(t, test.script)
			begun := time.Now()
			mounted, err := f.Mount(newMemory(), volume.Mount{Volume: "v", Name: "NAS", Place: newPlace(t)})
			if mounted != nil || wire.CodeOf(err) != wire.CodeMountUnavailable || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, %v", mounted, err)
			}
			if test.name == "it does not end" && time.Since(begun) < f.limit {
				t.Error("nobody has waited")
			}
		})
	}
	// Two reasons at once are one text, without the codes that are for programs.
	f := testFront(t)
	helper, err := f.helper(system)
	if err != nil {
		t.Fatal(err)
	}
	s := mountView(t, newMemory("a"))
	f.found = script(t, "echo 'fusermount3: no room' >&2; exit 1")
	_, err = f.Mount(newMemory(), volume.Mount{Volume: "v", Name: "NAS", Place: s.place})
	want := "This computer does not mount anything at " + s.place + ": no room; Another engine of filebridge shows a server at " + s.place
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Message != want {
		t.Errorf("got %v", err)
	}

	// It has mounted something, but does not end. That is dead when its time is over.
	dead := newPlace(t)
	f.found = script(t, `case $1 in -o) "`+helper+`" "$@" && echo >"`+dead+`.mounted"; exec sleep 1000;; esac; exec "`+helper+`" "$@"`)
	for f.limit = time.Second; ; f.limit *= 4 { // a slow computer needs a part of it to mount it
		if _, err := f.Mount(newMemory(), volume.Mount{Volume: "v", Name: "NAS", Place: dead, IsOurs: true}); wire.CodeOf(err) != wire.CodeMountUnavailable {
			t.Errorf("got %v", err)
		}
		if isRunning(dead + ".mounted") {
			break
		} else if f.limit > 10*time.Second {
			t.Fatal("it has not mounted anything")
		}
	}
	soon(t, "the dead folder is away", func() bool {
		left, err := find(func(e entry) bool { return e.at == dead })
		return err == nil && len(left) == 0
	})

	place := filepath.Join(newPlace(t), "none")
	_, err = testFront(t).Mount(newMemory(), volume.Mount{Volume: "v", Name: "NAS", Place: place})
	if err == nil || !strings.Contains(err.Error(), "No such file or directory") || strings.Contains(err.Error(), "fusermount3") {
		t.Errorf("a folder that is not there: %v", err)
	}
	// What comes too late is taken away again.
	late := make(chan int)
	release := make(chan struct{})
	if _, ok := within(time.Millisecond, func() int { <-release; return 7 }, func(n int) { late <- n }); ok {
		t.Fatal("it was in time")
	}
	close(release)
	if n := <-late; n != 7 {
		t.Errorf("got %d", n)
	}
}

// The kernel gives the names that it knows back when it is told to. What somebody uses stays.
func TestKernelForgets(t *testing.T) {
	m := newMemory("dir/sub/file")
	for i := range 3000 {
		m.put(fmt.Sprintf("dir/file %04d", i), "x")
		m.put(fmt.Sprintf("busy/file %04d", i), "x")
	}
	f := testFront(t)
	f.quiet, f.atMost, f.pause = time.Hour, 1000, 0
	s := mountAt(t, f, m, volume.Mount{Volume: "v", Name: "NAS", Place: newPlace(t)})
	root := s.Mounted.(*mounted).root
	known := func() int64 { _, n := root.folders(); return n }
	stands := s.command("sh", "-c", "cd $M/dir/sub && read go && pwd -P && cat file")
	in, _ := stands.StdinPipe()
	var out strings.Builder
	stands.Stdout, stands.Stderr = &out, &out
	if err := stands.Start(); err != nil {
		t.Fatal(err)
	}
	open, err := os.Open(s.at("dir/file 0007"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	s.want(`ls -l $M/dir $M/busy | grep -c " file "`, "6000")
	if n := known(); n < 6000 {
		t.Fatalf("the kernel knows %d names", n)
	}
	time.Sleep(5 * f.every)
	if n := known(); n < 6000 {
		t.Errorf("somebody has just asked for them, and %d are left", n)
	}
	// Only the folder about which nobody has asked for long enough.
	root.GetChild("dir").Operations().(*inode).asked.Store(1)
	s.Mounted.(*mounted).tree.shown.Add(f.atMost)
	soon(t, "the names in the quiet folder are gone", func() bool { return known() < 3100 })
	time.Sleep(5 * f.every)
	if n := known(); n < 3000 {
		t.Errorf("the names in the other one are gone too, %d are left", n)
	}
	if text, err := io.ReadAll(open); err != nil || string(text) != "x" {
		t.Errorf("the open file: %q, %v", text, err)
	}
	in.Write([]byte("go\n"))
	stands.Wait()
	if out.String() != s.at("dir/sub")+"\ncontent of dir/sub/file" {
		t.Errorf("the shell in the folder: %s", out.String())
	}
	s.want(`ls -l $M/dir | grep -c " file "; cat "$M/dir/file 0007"`, "3000\nx")
}

// huge is a folder with many names, each of which is as long as that of a photo.
type huge struct {
	*memory
	names []volume.Named
	by    map[string]volume.Node
}

func newHuge(n int) *huge {
	h := &huge{memory: newMemory("dir/"), by: map[string]volume.Node{}}
	for i := range n {
		name := fmt.Sprintf("a photo with a name %07d.jpg", i)
		node := volume.Node{Path: "dir/" + name, File: "dir/" + name + "\x001", Kind: wire.File, Size: 5000, Version: "1"}
		h.names, h.by[node.Path] = append(h.names, volume.Named{Name: name, Node: node}), node
	}
	return h
}

func (h *huge) List(ctx context.Context, folder volume.Node) ([]volume.Named, error) {
	if folder.Path != "dir" {
		return h.memory.List(ctx, folder)
	}
	return h.names, h.ask(ctx, "list dir")
}

func (h *huge) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	if n, ok := h.by[folder.Path+"/"+name]; ok {
		return n, nil
	}
	return h.memory.Look(ctx, folder, name)
}

// A large folder comes completely and from one list. Nothing is remembered of its names as long as nobody asks about them, or every
// program that only goes through the folders would cost memory for each.
func TestHugeFolder(t *testing.T) {
	const n = 300_000
	h := newHuge(n)
	s := mountView(t, h)
	s.want(`ls $M/dir | wc -l`, fmt.Sprint(n))
	if lists := h.count("list dir"); lists != 1 {
		t.Errorf("it was listed %d times", lists)
	}
	if _, known := s.Mounted.(*mounted).root.folders(); known > n/100 {
		t.Errorf("the kernel knows %d names", known)
	}
	s.want(`stat -c %s "$M/dir/a photo with a name 0299999.jpg"`, "5000")
}
