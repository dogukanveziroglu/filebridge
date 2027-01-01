package transfer

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/unix"
)

// withFilms mounts disks in things in the trash, in every way that needs no rights, and returns a check that
// everything is still on them.
func withFilms(t *testing.T, to *target) (check func()) {
	t.Helper()
	at := func(name string) string { return filepath.Join(to.root, name) }
	to.write("home/letter", "precious")
	to.write("home/sub/photo", "precious")
	to.write("one file", "precious")
	for name, below := range map[string]string{"disk": "usb", "folder of the disk": "a/bind", "itself": ".", "closed": "secret/usb", "file": ""} {
		to.write(inTrash+"/"+name+"/before", "B")
		to.write(inTrash+"/"+name+"/z/after", "A")
		folder(t, to.root, inTrash+"/"+name+"/"+below)
	}
	to.write(inTrash+"/file/z/bound", "")
	mount(t, "tmpfs", at(inTrash+"/disk/usb"), "tmpfs", "")
	mount(t, at("home"), at(inTrash+"/folder of the disk/a/bind"), "", "") // which has the number of this disk
	mount(t, at("home"), at(inTrash+"/itself"), "", "")
	mount(t, "tmpfs", at(inTrash+"/closed/secret/usb"), "tmpfs", "")
	mount(t, at("one file"), at(inTrash+"/file/z/bound"), "", "")
	to.write(inTrash+"/disk/usb/film", "precious")
	to.write(inTrash+"/closed/secret/usb/film", "precious")
	if err := os.Chmod(at(inTrash+"/closed/secret"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(at(inTrash+"/closed/secret"), 0o700) })
	return func() {
		t.Helper()
		wantTree(t, at("home"), map[string]string{"letter": "precious", "sub/": "", "sub/photo": "precious"})
		to.wantFile(t, "one file", "precious")
		disks := mountsIn(t, at(inTrash), "usb") // the folders around them can have other places now
		if len(disks) != 2 {
			t.Errorf("the disks are %q", disks)
		}
		for _, disk := range disks {
			if film, err := os.ReadFile(disk + "/film"); err != nil && !errors.Is(err, os.ErrPermission) || err == nil && string(film) != "precious" {
				t.Errorf("the film on %s: %q, %v", disk, film, err)
			}
		}
	}
}

// What is on a disk that is mounted in a folder in the trash stays, and on this computer all of the folder.
func TestEraseWithDisks(t *testing.T) {
	if !withDisks(t) {
		return
	}
	for _, name := range []string{"local", "openssh", "package sftp"} {
		var to *target
		switch name {
		case "local":
			to = localDisk(t)
		case "openssh":
			to = openSSH(t, nil) // whose program sees the same disks
		default:
			to, _ = sftpOn(t, testssh.Config{})
		}
		check := withFilms(t, to)
		to.write(inTrash+"/plain/x", "X")
		things := []string{"disk", "folder of the disk", "itself", "closed", "file"}
		before := map[string]map[string]string{}
		for _, thing := range things {
			before[thing] = tree(t, filepath.Join(to.root, inTrash, thing))
		}
		for range 2 {
			n, err := to.erase(t, to.things(t, append(things, "plain")...))
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			check()
			if err, isOver := n.ended["plain"]; !isOver || err != nil {
				t.Errorf("%s: a folder without a disk: %t, %v", name, isOver, err)
			}
			for _, thing := range things {
				err := n.ended[thing]
				if err == nil {
					t.Errorf("%s: %s is gone", name, thing)
					continue
				}
				staysWhole := name == "local" || name == "openssh" && thing == "disk"
				if staysWhole && (wire.CodeOf(err) != wire.CodeInUse || n.parts[thing] || !strings.Contains(err.Error(), "disk is mounted")) {
					t.Errorf("%s: %s: partly %t, %v", name, thing, n.parts[thing], err)
				}
				if staysWhole {
					wantTree(t, filepath.Join(to.root, inTrash, thing), before[thing])
				}
			}
		}
		// Without the disks, everything goes.
		for _, thing := range []string{"disk/usb", "folder of the disk/a/bind", "itself", "closed/secret/usb", "file/z/bound"} {
			unmountIn(t, filepath.Join(to.root, inTrash), filepath.Base(thing))
		}
		e := to.things(t, things...)
		for i := range e.Things {
			e.Things[i].Kind = wire.Folder // also of what is only in work
		}
		n, err := to.erase(t, e)
		n.wantGone(t, err, things...)
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
		wantTree(t, filepath.Join(to.root, "home"), map[string]string{"letter": "precious", "sub/": "", "sub/photo": "precious"})
	}
}

// mountsIn returns the places below a folder where a disk is mounted, of those whose last name is the given one.
func mountsIn(t *testing.T, folder, name string) (places []string) {
	t.Helper()
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(table)) {
		at := strings.ReplaceAll(strings.Fields(line)[4], `\040`, " ")
		if strings.HasPrefix(at, folder+"/") && filepath.Base(at) == name {
			places = append(places, at)
		}
	}
	return places
}

func unmountIn(t *testing.T, folder, name string) {
	t.Helper()
	for _, at := range mountsIn(t, folder, name) {
		if err := unix.Unmount(at, unix.MNT_DETACH); err != nil {
			t.Errorf("%s: %v", at, err)
		}
	}
}

// The connection reaches the folder by a second way, as an NFS export does. The disk in it has only the path of
// the first one, and through the second one there is an empty folder.
func TestEraseWithADiskThatHasAnotherPath(t *testing.T) {
	if !withDisks(t) {
		return
	}
	data, share := localDisk(t), localDisk(t)
	mount(t, "tmpfs", data.root, "tmpfs", "")
	data.write(inTrash+"/project/a", "A")
	folder(t, data.root, inTrash+"/project/usb")
	mount(t, "tmpfs", filepath.Join(data.root, inTrash, "project/usb"), "tmpfs", "")
	data.write(inTrash+"/project/usb/film", "precious")
	mount(t, data.root, share.root, "", "")
	before := tree(t, data.root)
	n, err := share.erase(t, share.things(t, "project"))
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "project", wire.CodeInUse)
	wantTree(t, data.root, before)
}

// Somebody mounts disks while the folder is being deleted. What is on them stays, and so does what a folder
// has below its disk.
func TestEraseWhileDisksAreMounted(t *testing.T) {
	if !withDisks(t) {
		return
	}
	defer goruntime.GOMAXPROCS(goruntime.GOMAXPROCS(max(4, goruntime.GOMAXPROCS(0)))) // with one, nothing is mounted before all is deleted
	for _, name := range []string{"local", "openssh"} {
		to := localDisk(t)
		if name == "openssh" {
			to = openSSH(t, nil)
		}
		films := map[string]string{}
		for i := range 50 {
			films[fmt.Sprint(i)] = "film"
			to.write(fmt.Sprintf("films/%d", i), "film")
		}
		in := filepath.Join(to.root, inTrash)
		const folders = 70
		leaf := func(i int) string { return filepath.Join(in, "big", fmt.Sprint(i%7), fmt.Sprint(i)) }
		// Rounds in which nothing was mounted between the first deletion and the last one say nothing.
		rounds, good := 0, 0
		for ; good < 5 && rounds < 300; rounds++ {
			makeTree(t, to, "big", folders, 5)
			stop, done := make(chan bool), make(chan int)
			go func() {
				hasBegun := func() bool {
					for i := range folders {
						if _, err := os.Lstat(leaf(i) + "/0"); err != nil {
							return true
						}
					}
					return false
				}
				for !hasBegun() {
					select {
					case <-stop:
						done <- 0
						return
					default:
					}
				}
				mounted := 0
				// Over SFTP, the folders have got other places by then.
				for _, pattern := range []string{"big/*/*", "fb-*.partial/fb-*/*"} {
					places, _ := filepath.Glob(filepath.Join(in, pattern))
					for _, place := range slices.Backward(places) { // against the walk, which mostly begins at the other end
						if unix.Mount(filepath.Join(to.root, "films"), place, "", unix.MS_BIND, "") == nil {
							mounted++
						}
					}
				}
				done <- mounted
			}()
			n, err := to.erase(t, to.things(t, "big"))
			close(stop)
			mounted := <-done
			if left := tree(t, filepath.Join(to.root, "films")); !maps.Equal(left, films) {
				t.Fatalf("%s: a disk was emptied: %v, %v, it has %v", name, err, n.ended, left)
			}
			if mounted > 0 && n.ended["big"] != nil {
				good++
			}
			unmountAll(t, in)
			e := to.things(t, "big")
			e.Things[0].Kind = wire.Folder
			n, err = to.erase(t, e)
			n.wantGone(t, err, "big")
		}
		if good < 5 {
			t.Errorf("%s: only in %d of %d rounds something was mounted in time", name, good, rounds)
		}
	}
}

// unmountAll unmounts everything below a folder.
func unmountAll(t *testing.T, folder string) {
	t.Helper()
	for {
		table, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil {
			t.Fatal(err)
		}
		isThere := false
		for line := range strings.Lines(string(table)) {
			at := strings.ReplaceAll(strings.Fields(line)[4], `\040`, " ")
			if strings.HasPrefix(at, folder+"/") {
				isThere = true
				_ = unix.Unmount(at, unix.MNT_DETACH)
			}
		}
		if !isThere {
			return
		}
	}
}

// Somebody mounts a disk on the thing in the moment in which the server moves it. The system lets that happen after
// the move, and the disk is at the new place.
func TestEraseWhenADiskComesAlong(t *testing.T) {
	if !withDisks(t) {
		return
	}
	var to *target
	var once sync.Once
	to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, target string, do func() error) error {
		err := do()
		if method == "Rename" && err == nil {
			once.Do(func() {
				if err := unix.Mount(filepath.Join(to.root, "films"), target, "", unix.MS_BIND, ""); err != nil {
					t.Error(err)
				}
			})
		}
		return err
	}})
	to.write("films/a", "precious")
	to.write("films/sub/b", "precious")
	to.write(inTrash+"/thing/x", "X")
	films := map[string]string{"a": "precious", "sub/": "", "sub/b": "precious"}
	e := to.things(t, "thing")
	for range 2 { // the second one finds it in work
		n, err := to.erase(t, e)
		if err != nil {
			t.Error(err)
		}
		n.wantReason(t, "thing", wire.CodeInUse, "another disk may be mounted there")
		wantTree(t, filepath.Join(to.root, "films"), films)
	}
	unmountAll(t, filepath.Join(to.root, inTrash))
	n, err := to.erase(t, e)
	n.wantGone(t, err, "thing")
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
	wantTree(t, filepath.Join(to.root, "films"), films)
}

// People empty the trash when the disk is full, and then nobody can make a folder there.
func TestEraseOnAFullDisk(t *testing.T) {
	if !withDisks(t) {
		return
	}
	for _, name := range []string{"local", "openssh", "package sftp"} {
		for thing, files := range map[string][]string{
			"files": {"a", "b", "sub/c"}, "folders": {"2019/a", "2019/b", "2020/deeper/c"}, "one": {"a"}, "nothing": nil,
		} {
			to := localDisk(t)
			switch name {
			case "openssh":
				to = openSSH(t, nil)
			case "package sftp":
				to, _ = sftpOn(t, testssh.Config{})
			}
			mount(t, "tmpfs", to.root, "tmpfs", "nr_inodes=100")
			folder(t, to.root, inTrash+"/"+thing)
			for _, file := range files {
				to.write(inTrash+"/"+thing+"/"+file, "x")
			}
			check := precious(t, to, inTrash+"/other")
			to.write(inTrash+"/other/x", "X")
			before := tree(t, filepath.Join(to.root, inTrash))
			for i := range 100 {
				if err := os.WriteFile(filepath.Join(to.root, fmt.Sprint("fill", i)), nil, 0o600); errors.Is(err, unix.ENOSPC) {
					break
				}
			}
			n, err := to.erase(t, to.things(t, thing))
			check()
			if name == "package sftp" && thing != "nothing" { // nothing can be tried out here, and nobody knows this server
				n.wantReason(t, thing, wire.CodeRemoteError, "perhaps its disk is full")
				wantTree(t, filepath.Join(to.root, inTrash), before)
				continue
			}
			n.wantGone(t, err, thing)
			for path := range before {
				if strings.HasPrefix(path, thing+"/") {
					delete(before, path)
				}
			}
			wantTree(t, filepath.Join(to.root, inTrash), before)
		}
	}
}

// After a power failure, a thing that nobody has flushed can be back, and no list has it any more. Nobody can
// see whether something has reached the disk, only that the folder was opened to make sure of it.
func TestEraseFlushesTheFolder(t *testing.T) {
	t.Parallel()
	to := localDisk(t)
	to.write(inTrash+"/a", "A")
	e := to.things(t, "a")
	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(watch)
	if _, err := unix.InotifyAddWatch(watch, filepath.Join(to.root, inTrash), unix.IN_OPEN|unix.IN_DELETE); err != nil {
		t.Skip(err)
	}
	happened := func() (events string) {
		buffer := [4096]byte{}
		n, _ := unix.Read(watch, buffer[:])
		for at := 0; at < n; {
			event := (*unix.InotifyEvent)(unsafe.Pointer(&buffer[at]))
			at += unix.SizeofInotifyEvent + int(event.Len)
			switch {
			case event.Mask&unix.IN_DELETE != 0:
				events += "deleted "
			case event.Len == 0:
				events += "flushed "
			}
		}
		return events
	}
	for _, want := range []string{"deleted flushed ", "flushed "} { // also if the call before has not told it
		var before string
		checkOwn(t, to.root)
		if err := New(runtime).Erase(t.Context(), e, queue.Erasing{Gone: func(int64) {}, Ended: func(string, bool, error) {
			before = happened()
		}}); err != nil {
			t.Fatal(err)
		}
		if before != want {
			t.Errorf("before the end was told: %q, want %q", before, want)
		}
	}
}
