package transfer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/unix"
)

// withDisks runs a test once more as a program that may mount disks of its own, and reports whether this
// is that program.
func withDisks(t *testing.T) bool {
	t.Helper()
	const inside = "FILEBRIDGE_TEST_WITH_DISKS"
	if os.Getenv(inside) != "" {
		return true
	}
	c := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	c.Env = append(os.Environ(), inside+"=1")
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
	}
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Skipf("this system does not allow a program with disks of its own: %v", err)
	}
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	} else if !strings.Contains(string(out), "--- PASS") {
		t.Skipf("%s", out)
	}
	return false
}

// mount makes at a place for a disk. If the kind is "", what is there is a folder or file of source.
func mount(t testing.TB, source, at, kind, options string) {
	t.Helper()
	flags := uintptr(0)
	if kind == "" {
		flags = syscall.MS_BIND
	}
	if err := syscall.Mount(source, at, kind, flags, options); err != nil {
		t.Skipf("no disk can be mounted: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Unmount(at, syscall.MNT_DETACH) })
}

// A disk is mounted in the folder. Whoever moves it would take the disk along, and who deletes it would
// put what is on it into the trash.
func TestMoveWithDisks(t *testing.T) {
	if !withDisks(t) {
		return
	}
	to := localDisk(t)
	folder(t, to.root, "disk/usb/inner")
	for _, name := range []string{"with a disk/deeper/usb", "usb"} {
		folder(t, to.root, name)
		mount(t, "tmpfs", filepath.Join(to.root, name), "tmpfs", "")
	}
	to.write("with a disk/deeper/usb/important", "I")
	to.write("a", "A")
	to.write("file with a disk", "")
	mount(t, filepath.Join(to.root, "a"), filepath.Join(to.root, "file with a disk"), "", "")
	folder(t, to.root, "with a folder/inner") // of the same disk, so its number says nothing
	mount(t, filepath.Join(to.root, "disk"), filepath.Join(to.root, "with a folder/inner"), "", "")
	files := New(runtime)
	before := tree(t, to.root)
	for _, from := range []string{"with a disk", "with a disk/deeper", "with a disk/deeper/usb", "with a folder", "with a folder/inner"} {
		err := moveAsForetold(t, files, to.root, newMove(to, from, "new", wire.Folder))
		wantRefused(t, files.CanMove(t.Context(), to.at(from), wire.Folder), wire.CodeInUse)
		wantRefused(t, err, wire.CodeInUse)
		if refused := (*queue.Refused)(nil); !errors.As(err, &refused) || !refused.Lasting {
			t.Errorf("%s: the queue would try again in vain", from)
		}
	}
	wantRefused(t, moveAsForetold(t, files, to.root, newMove(to, "file with a disk", "new", wire.File)), wire.CodeInUse)
	for from, kind := range map[string]wire.EntryKind{"a": wire.File, "disk": wire.Folder} {
		m := newMove(to, from, "usb/"+from, kind)
		for _, m.Again = range []bool{false, true} {
			if err := files.Move(t.Context(), m); !errors.Is(err, queue.ErrCannotMove) {
				t.Errorf("%s to another disk: got error %v, want ErrCannotMove", from, err)
			}
		}
	}
	wantTree(t, to.root, before)
}

// The connection reaches the folder by a second way, as an NFS export does. The disk in it has only the
// path of the first one.
func TestMoveWithADiskThatHasAnotherPath(t *testing.T) {
	if !withDisks(t) {
		return
	}
	data, share := t.TempDir(), localDisk(t)
	mount(t, "tmpfs", data, "tmpfs", "")
	folder(t, data, "project/usb")
	folder(t, data, "other")
	mount(t, "tmpfs", filepath.Join(data, "project/usb"), "tmpfs", "")
	important := filepath.Join(data, "project/usb/important")
	if err := os.WriteFile(important, []byte("I"), 0o600); err != nil {
		t.Fatal(err)
	}
	mount(t, data, share.root, "", "")
	files := New(runtime)
	trash, err := files.TrashFolder(t.Context(), share.at(""), "op1")
	if err != nil {
		t.Fatal(err)
	}
	err = moveAsForetold(t, files, share.root, newMove(share, "project", trash+"/project", wire.Folder))
	wantRefused(t, err, wire.CodeInUse)
	if !strings.Contains(err.Error(), "project/usb") {
		t.Errorf("the user cannot know which disk: %v", err)
	}
	if content, err := os.ReadFile(important); err != nil || string(content) != "I" {
		t.Errorf("%q, %v", content, err)
	}
	if err := moveAsForetold(t, files, share.root, newMove(share, "other", trash+"/other", wire.Folder)); err != nil {
		t.Errorf("a folder without a disk: %v", err)
	}
}

// Such a disk takes two spellings for one name, also some that differ in more than one character.
func TestMoveOnADiskThatIgnoresCase(t *testing.T) {
	if !withDisks(t) {
		return
	}
	for name, make := range map[string]func(root string) *target{
		"local":   func(root string) *target { return onDisk(t, connect(t, "local", root, nil), root) },
		"openssh": func(root string) *target { return openSSHOn(t, root, nil) },
		"webdav":  func(root string) *target { return webDAVOn(t, root, nil) },
	} {
		disk := t.TempDir()
		mount(t, "tmpfs", disk, "tmpfs", "casefold")
		root := filepath.Join(disk, "folder")
		folder(t, disk, "folder")
		if out, err := exec.Command("chattr", "+F", root).CombinedOutput(); err != nil {
			t.Skipf("%v: %s", err, out)
		}
		to, files := make(root), New(runtime)
		to.write("Photo.JPG", "P")
		to.write("Stra\u00dfe.txt", "S")
		to.write("cafe\u0301", "C")
		to.write("Dir/x", "X")
		to.write("other", "O")
		for from, place := range map[string]string{
			"Photo.JPG": "photo.jpg", "Stra\u00dfe.txt": "Strasse.txt", "cafe\u0301": "Caf\u00e9", "Dir": "DIR",
		} {
			kind := wire.File
			if from == "Dir" {
				kind = wire.Folder
			}
			if err := files.Move(t.Context(), newMove(to, from, place, kind)); err != nil {
				t.Errorf("%s: %s to %s: %v", name, from, place, err)
			}
			if err := files.Move(t.Context(), newMove(to, "other", from, wire.File)); err != queue.ErrExists {
				t.Errorf("%s: another file to %s: got error %v, want ErrExists", name, from, err)
			}
		}
		wantTree(t, to.root, map[string]string{
			"photo.jpg": "P", "Strasse.txt": "S", "Caf\u00e9": "C", "DIR/": "", "DIR/x": "X", "other": "O",
		})
	}
}

// Nobody can see whether something has reached the disk, only that the folders were opened to make sure
// of it.
func TestMoveFlushesTheFolders(t *testing.T) {
	t.Parallel()
	to := localDisk(t)
	to.write("docs/a", "A")
	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(watch)
	// changes returns what has happened in docs since the last call.
	changes := func() (names string) {
		buffer := [64 << 10]byte{}
		n, _ := unix.Read(watch, buffer[:])
		for at := 0; at < n; {
			event := (*unix.InotifyEvent)(unsafe.Pointer(&buffer[at]))
			name := unix.ByteSliceToString(buffer[at+unix.SizeofInotifyEvent:][:event.Len])
			at += unix.SizeofInotifyEvent + int(event.Len)
			switch {
			case event.Mask&unix.IN_OPEN != 0 && name == "":
				names += "flushed "
			case event.Mask&(unix.IN_CREATE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO) != 0:
				names += name + " "
			}
		}
		return names
	}
	if _, err := unix.InotifyAddWatch(watch, filepath.Join(to.root, "docs"), unix.IN_OPEN|unix.IN_CREATE|unix.IN_MOVE); err != nil {
		t.Skip(err)
	}
	files := New(runtime)
	trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	if got := changes(); got != ".filebridge-trash flushed " {
		t.Errorf("a new trash: %q", got)
	}
	for _, m := range []queue.Move{newMove(to, "docs/a", trash+"/a", wire.File), newMove(to, trash+"/a", "docs/b", wire.File)} {
		if err := files.Move(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		if got := changes(); got != "a flushed " && got != "b flushed " {
			t.Errorf("%s to %s: %q", m.From, m.To, got)
		}
	}
}
