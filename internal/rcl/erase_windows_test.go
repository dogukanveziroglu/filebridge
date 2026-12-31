package rcl

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs/config/configmap"
	"golang.org/x/sys/windows"
)

// openFiles returns always the same: what the walk forgets to close can be neither moved nor deleted here, and the tests see that.
func openFiles(testing.TB) int { return 0 }

// itself is the path of something as Windows takes it without changing its name.
func itself(path string) string { return `\\?\` + path }

func run(t testing.TB, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Skipf("%s %q: %v: %s", name, args, err, out)
	}
}

// wantStays tries to delete a thing that has to stay as it is, with all of these files.
func wantStays(t testing.TB, dir, name string, why error, code wire.Code, files ...string) {
	t.Helper()
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		partly, stays, err := open.Erase(t.Context(), name, yes, func(n int64) {
			if n != 0 {
				t.Errorf("%d things are gone", n)
			}
		})
		if err != nil || partly || !errors.Is(stays, why) || wire.CodeOf(stays) != code {
			t.Errorf("%s: partly %t, %v (%s), %v; want %v", name, partly, stays, wire.CodeOf(stays), err, why)
		}
		if known := (*wire.Error)(nil); errors.As(stays, &known) && strings.Contains(known.Message, string(code)) {
			t.Errorf("the code is in the text for people: %s", known.Message)
		}
	})
	for _, file := range files {
		if content, err := os.ReadFile(filepath.Join(dir, trash, file)); err != nil || len(content) == 0 {
			t.Errorf("%s: %q, %v", file, content, err)
		}
	}
}

// openAs opens a file as another program does, with what others may do meanwhile.
func openAs(t testing.TB, path string, access, share uint32) (closeIt func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = windows.CloseHandle(h) }
}

// Links and junctions go, and what they lead to stays, also if one is the thing itself.
func TestEraseJunctions(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "keep/letter", "keep/sub/a", trash+"/thing/sub/file", trash+"/other")
	keep, thing := filepath.Join(dir, "keep"), filepath.Join(dir, trash, "thing")
	run(t, "cmd", "/c", "mklink", "/J", filepath.Join(thing, "junction"), keep)
	run(t, "cmd", "/c", "mklink", "/J", filepath.Join(thing, "sub", "nowhere"), filepath.Join(dir, "none"))
	run(t, "cmd", "/c", "mklink", "/J", filepath.Join(dir, trash, "alone"), keep)
	run(t, "cmd", "/c", "mklink", "/J", filepath.Join(thing, "drive"), filepath.VolumeName(dir)+`\`)
	for name, target := range map[string]string{"link to a folder": keep, "link to a file": filepath.Join(keep, "letter"), "link to nothing": filepath.Join(dir, "none")} {
		if err := os.Symlink(target, filepath.Join(thing, name)); err != nil {
			t.Skip(err)
		}
	}
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		for name, want := range map[string]wire.EntryKind{"alone": wire.Link, "thing": wire.Folder, "other": wire.File} {
			if entry, err := open.Look(name); err != nil || entry.Kind != want || (entry.Size != nil) != (want == wire.File) || entry.MTime == nil {
				t.Errorf("%s: %+v, %v", name, entry, err)
			}
		}
		for path, want := range map[string]bool{"alone": true, "thing": false, "thing/junction": true, "thing/link to nothing": true, "thing/sub": false, "thing/none": false, "other/below": false} {
			if got, err := open.IsLink(path); err != nil || got != want {
				t.Errorf("%s is a link: %t, %v", path, got, err)
			}
		}
		if _, err := open.Look("nothing"); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("nothing: %v", err)
		}
	})
	eraseAll(t, dir, "alone")
	if n := eraseAll(t, dir, "thing"); n != 9 {
		t.Errorf("%d things are gone", n)
	}
	for _, name := range []string{"keep/letter", "keep/sub/a", trash + "/other"} {
		if content, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(content) != name {
			t.Errorf("%s: %q, %v", name, content, err)
		}
	}
}

// The trash itself, or the folder of the operation, is a junction to somewhere else.
func TestEraseInATrashThatIsAJunction(t *testing.T) {
	for _, own := range []string{filepath.Dir(trash), trash} {
		dir := t.TempDir()
		put(t, dir, "elsewhere/2026-12-25_100000_abc/thing/a", "elsewhere/thing/a", ".filebridge-trash/")
		if own != trash {
			if err := os.Remove(filepath.Join(dir, own)); err != nil {
				t.Fatal(err)
			}
		}
		run(t, "cmd", "/c", "mklink", "/J", filepath.Join(dir, own), filepath.Join(dir, "elsewhere"))
		path := filepath.ToSlash(dir[len(filepath.VolumeName(dir))+1:]) + "/" + trash
		if open, err := onlyLocal(t).OpenTrash(path, 2); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("%s: %v, %v", own, open, err)
		}
	}
	dir := t.TempDir()
	put(t, dir, trash) // a file
	path := filepath.ToSlash(dir[len(filepath.VolumeName(dir))+1:]) + "/" + trash
	if _, err := onlyLocal(t).OpenTrash(path, 2); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("a file: %v", err)
	}
	if _, err := onlyLocal(t).OpenTrash(path+"x", 2); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("nothing: %v", err)
	}
}

// A drive can stand for a folder of a server, which shows its own links as folders.
func TestEraseNothingOfAnotherComputer(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/a")
	drive, path, _ := strings.Cut(filepath.ToSlash(dir), ":/")
	share := `\\localhost\` + drive + "$" // which every Windows has for its administrators
	if _, err := os.Stat(share + `\`); err != nil {
		t.Skip(err)
	}
	f, err := local.NewFs(t.Context(), "test", share, configmap.Simple{})
	if err != nil {
		t.Fatal(err)
	}
	if open, err := newBackend(&opening{}, f).OpenTrash(path+"/"+trash, 2); wire.CodeOf(err) != wire.CodeCannotErase || !strings.Contains(err.Error(), "of another computer") {
		t.Errorf("%v, %v", open, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(share+`\`+filepath.FromSlash(path), link); err != nil {
		t.Skip(err)
	}
	if open, err := onlyLocal(t).OpenTrash(path+"/link/"+trash, 2); wire.CodeOf(err) != wire.CodeCannotErase {
		t.Errorf("behind a link: %v, %v", open, err)
	}
	if !isThere(filepath.Join(dir, trash, "thing/a")) {
		t.Error("the file is gone")
	}
}

// A disk is mounted in a folder. The whole disk of the test is mounted there once more, so a walk that goes into it would find the test itself.
func TestEraseLeavesAMountedDiskAlone(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "keep/letter", trash+"/thing/a", trash+"/thing/sub/disk/", trash+"/thing/z")
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	if err != nil {
		t.Fatal(err)
	}
	volume := make([]uint16, windows.MAX_PATH)
	if err := windows.GetVolumeNameForVolumeMountPoint(root, &volume[0], uint32(len(volume))); err != nil {
		t.Skip(err)
	}
	at := filepath.Join(dir, trash, "thing", "sub", "disk")
	run(t, "mountvol", at, windows.UTF16ToString(volume))
	t.Cleanup(func() { _ = exec.Command("mountvol", at, "/D").Run() })
	wantStays(t, dir, "thing", ErrDisk, wire.CodeInUse, "thing/a", "thing/z", "thing/sub/disk/"+filepath.ToSlash(dir[3:])+"/keep/letter")
	if out, err := exec.Command("mountvol", at, "/D").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	eraseAll(t, dir, "thing")
	if !isThere(filepath.Join(dir, "keep/letter")) {
		t.Error("something on the disk is gone")
	}
}

// Something that nobody has chosen can have the chosen name as its short one, as soon as the chosen thing is gone.
func TestEraseByAShortName(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/a long name of somebody else.txt", trash+"/a long folder of somebody else/file")
	at := filepath.Join(dir, trash)
	for _, long := range []string{"a long name of somebody else.txt", "a long folder of somebody else"} {
		name, err := windows.UTF16PtrFromString(filepath.Join(at, long))
		if err != nil {
			t.Fatal(err)
		}
		text := make([]uint16, windows.MAX_LONG_PATH)
		if _, err := windows.GetShortPathName(name, &text[0], uint32(len(text))); err != nil {
			t.Fatal(err)
		}
		short := filepath.Base(windows.UTF16ToString(text))
		if short == long {
			t.Skip("this disk gives no short names")
		}
		inOwnTrash(t, dir, func(open *TrashOnDisk) {
			if entry, err := open.Look(short); wire.CodeOf(err) != wire.CodePathNotFound {
				t.Errorf("%s is %+v, %v", short, entry, err)
			}
			if partly, stays, err := open.Erase(t.Context(), short, yes, quiet); partly || stays != nil || err != nil {
				t.Errorf("%s: %t, %v, %v", short, partly, stays, err)
			}
		})
		if !isThere(filepath.Join(at, long)) {
			t.Errorf("%q was deleted as %s", long, short)
		}
		eraseAll(t, dir, long)
	}
}

// The usual calls of Windows cut dots and spaces from the end of a name, and mean another file then. They also know names that are no files.
func TestEraseNamesThatWindowsChanges(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/a", trash+"/thing/file", trash+"/thing/folder/a", trash+"/more/b")
	thing := filepath.Join(dir, trash, "thing")
	names := []string{"file.", "file ", "file. .", "aux", "con.txt", "a\xed\xa0\x80b", "ALLCAPS~1.TXT", ".x"}
	for _, name := range names {
		if err := os.WriteFile(itself(thing)+`\`+name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"folder.", "folder ", "..."} {
		if err := os.Mkdir(itself(thing)+`\`+name, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(itself(thing)+`\`+name+`\x`, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := eraseAll(t, dir, "thing"); n != int64(5+len(names)+3*2) {
		t.Errorf("%d things are gone", n)
	}
	// A stream of a file is no file, and goes with it.
	more := filepath.Join(dir, trash, "more")
	if err := os.WriteFile(more+`\b:stream`, []byte("hidden"), 0o600); err != nil {
		t.Skip(err)
	}
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		h := &walk{TrashOnDisk: open, ctx: t.Context(), alive: quiet, frames: open.frames[:len(open.frames):len(open.frames)], remains: &Remains{}}
		for _, name := range []string{"more:stream", "more::$INDEX_ALLOCATION", `more\b`, "more/b", "..", ".", ""} {
			if err := h.tree(name); err != nil || h.remains.count == 0 {
				t.Errorf("%q: %v, %d", name, err, h.remains.count)
			}
			h.remains.count = 0
		}
	})
	if !isThere(filepath.Join(more, "b")) {
		t.Error("the file is gone")
	}
	eraseAll(t, dir, "more")
}

// The usual calls take no path that is as long as this one, and a disk can have none that is much longer.
func TestEraseVeryDeepOnWindows(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/")
	at, err := openPath(filepath.Join(dir, trash, "thing"), toList, false)
	if err != nil {
		t.Fatal(err)
	}
	const levels = 300
	name, err := windows.NewNTUnicodeString(strings.Repeat("d", 100))
	if err != nil {
		t.Fatal(err)
	}
	for range levels {
		attributes := &windows.OBJECT_ATTRIBUTES{RootDirectory: at, ObjectName: name, Length: uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{}))}
		var next windows.Handle
		if err := windows.NtCreateFile(&next, toList|windows.SYNCHRONIZE, attributes, &windows.IO_STATUS_BLOCK{}, nil, windows.FILE_ATTRIBUTE_NORMAL, canBeMoved,
			windows.FILE_CREATE, windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0); err != nil {
			t.Fatal(err)
		}
		_ = windows.CloseHandle(at)
		at = next
	}
	_ = windows.CloseHandle(at)
	if n := eraseAll(t, dir, "thing"); n != levels+1 {
		t.Errorf("%d things are gone", n)
	}
}

// attributesOf returns the attributes of something, and of a link itself.
func attributesOf(t testing.TB, path string) uint32 {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return attributes
}

func setAttributes(t testing.TB, path string, attributes uint32) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err == nil {
		err = windows.SetFileAttributes(name, attributes)
	}
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

const readOnly = windows.FILE_ATTRIBUTE_READONLY

// onEveryDisk runs a test once more as on a disk that knows only the first way to delete. FAT32 and exFAT are like that.
func onEveryDisk(t *testing.T, test func(t *testing.T)) {
	for _, isOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("old %t", isOld), func(t *testing.T) {
			isOldDisk = isOld
			defer func() { isOldDisk = false }()
			test(t)
		})
	}
}

// The mark "read-only" keeps nothing in the trash. What a link leads to keeps it.
func TestEraseWhatIsReadOnly(t *testing.T) {
	onEveryDisk(t, func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, trash+"/alone", trash+"/thing/a", trash+"/thing/sub/deep/file", trash+"/thing/z", trash+"/folder/desktop.ini", "keep/letter", "keep/sub/a")
		at, keep := filepath.Join(dir, trash), filepath.Join(dir, "keep")
		for path, target := range map[string]string{at + `\thing\link`: keep + `\letter`, at + `\thing\folder`: keep, at + `\single`: keep + `\letter`} {
			if err := os.Symlink(target, path); err != nil && isNTFS(t, dir) {
				t.Skip(err)
			}
		}
		if isNTFS(t, dir) {
			run(t, "cmd", "/c", "mklink", "/J", at+`\thing\junction`, keep+`\sub`)
		}
		outside := []string{keep, keep + `\letter`, keep + `\sub`, keep + `\sub\a`}
		inside := []string{at + `\alone`, at + `\thing`, at + `\thing\sub`, at + `\thing\sub\deep\file`, at + `\folder`}
		for _, path := range append(outside, inside...) {
			setAttributes(t, path, readOnly)
			t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		}
		setAttributes(t, at+`\folder`, readOnly|windows.FILE_ATTRIBUTE_SYSTEM)
		setAttributes(t, at+`\folder\desktop.ini`, readOnly|windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_SYSTEM)
		for _, name := range []string{"alone", "thing", "folder", "single"} {
			eraseAll(t, dir, name)
		}
		for _, path := range outside {
			if attributesOf(t, path)&readOnly == 0 {
				t.Errorf("%s has lost its mark", path)
			}
		}
		if content, err := os.ReadFile(keep + `\sub\a`); err != nil || string(content) != "keep/sub/a" {
			t.Errorf("%q, %v", content, err)
		}
	})
}

// The mark belongs to a file and not to a name. A second name outside of the trash keeps it, and the content.
func TestEraseOneNameOfAReadOnlyFile(t *testing.T) {
	onEveryDisk(t, func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, "keep/letter", "keep/open", trash+"/thing/a")
		letter, name := filepath.Join(dir, "keep", "letter"), filepath.Join(dir, trash, "thing", "letter")
		if err := errors.Join(os.Link(letter, name), os.Link(filepath.Join(dir, "keep", "open"), filepath.Join(dir, trash, "open"))); err != nil {
			t.Skip(err)
		}
		setAttributes(t, letter, readOnly|windows.FILE_ATTRIBUTE_HIDDEN)
		t.Cleanup(func() { _ = os.Chmod(letter, 0o600) })
		eraseAll(t, dir, "open") // which has no mark, so no disk minds the second name
		if isOldDisk {
			inOwnTrash(t, dir, func(open *TrashOnDisk) {
				if _, stays, err := open.Erase(t.Context(), "thing", yes, quiet); err != nil || !errors.Is(stays, ErrReadOnly) || wire.CodeOf(stays) != wire.CodeRemoteDenied || !isThere(name) {
					t.Errorf("%v, %v", stays, err)
				}
			})
		} else {
			eraseAll(t, dir, "thing")
		}
		for _, path := range []string{letter, filepath.Join(dir, "keep", "open")} {
			if content, err := os.ReadFile(path); err != nil || string(content) != "keep/"+filepath.Base(path) {
				t.Errorf("%s: %q, %v", path, content, err)
			}
		}
		if got := attributesOf(t, letter); got&readOnly == 0 || got&windows.FILE_ATTRIBUTE_HIDDEN == 0 {
			t.Errorf("the file has the attributes %#x now", got)
		}
	})
}

// git marks everything that it keeps as read-only.
func TestEraseARepository(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/repo/docs/a.txt", trash+"/repo/b.txt")
	repo := filepath.Join(dir, trash, "repo")
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-q", "-m", "x"}, {"gc", "-q"}} {
		run(t, "git", append([]string{"-C", repo}, args...)...)
	}
	marked := 0
	if err := filepath.WalkDir(repo, func(path string, _ os.DirEntry, err error) error {
		if err == nil && attributesOf(t, path)&readOnly != 0 {
			marked++
		}
		return err
	}); err != nil || marked == 0 {
		t.Fatalf("%d of its files are marked, %v", marked, err)
	}
	eraseAll(t, dir, "repo")
}

// What a program has open stays, and all of the folder with it, unless the program has agreed that others delete it.
func TestEraseWhatAProgramHasOpen(t *testing.T) {
	dir := t.TempDir()
	const readAndWrite = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	put(t, dir, trash+"/alone", trash+"/thing/a", trash+"/thing/sub/file", trash+"/thing/z")
	for _, name := range []string{"thing/sub/file", "thing/sub"} {
		for _, share := range []uint32{0, windows.FILE_SHARE_READ, readAndWrite} {
			closeIt := openAs(t, filepath.Join(dir, trash, name), windows.GENERIC_READ, share)
			files := []string{"thing/a", "thing/z"}
			if share != 0 {
				files = append(files, "thing/sub/file")
			}
			wantStays(t, dir, "thing", ErrOpen, wire.CodeInUse, files...)
			closeIt()
		}
	}
	closeIt := openAs(t, filepath.Join(dir, trash, "alone"), windows.GENERIC_READ, readAndWrite)
	wantStays(t, dir, "alone", ErrOpen, wire.CodeInUse, "alone")
	closeIt()
	eraseAll(t, dir, "alone")

	closeIt = openAs(t, filepath.Join(dir, trash, "thing/sub/file"), windows.GENERIC_READ, readAndWrite|windows.FILE_SHARE_DELETE)
	defer closeIt()
	if isNTFS(t, dir) {
		eraseAll(t, dir, "thing")
		return
	}
	// The name stays until the program has ended, and so does the folder around it.
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		if partly, stays, err := open.Erase(t.Context(), "thing", yes, quiet); err != nil || !partly || wire.CodeOf(stays) != wire.CodeInUse {
			t.Errorf("partly %t, %v, %v", partly, stays, err)
		}
	})
	closeIt()
	eraseAll(t, dir, "thing")
}

// isNTFS reports whether a disk keeps who may do what, and gives a name free although a program has the file open.
func isNTFS(t testing.TB, dir string) bool {
	t.Helper()
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	if err != nil {
		t.Fatal(err)
	}
	name := make([]uint16, windows.MAX_PATH)
	if err := windows.GetVolumeInformation(root, nil, 0, nil, nil, nil, &name[0], uint32(len(name))); err != nil {
		t.Fatal(err)
	}
	kind := windows.UTF16ToString(name)
	return kind == "NTFS" || kind == "ReFS"
}

// A program that runs can be opened, and the system refuses only the deletion itself.
func TestEraseAProgramThatRuns(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/a", trash+"/more/a")
	ping, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"))
	if err != nil {
		t.Skip(err)
	}
	for _, isOld := range []bool{false, true} {
		isOldDisk = isOld
		defer func() { isOldDisk = false }()
		name := map[bool]string{false: "thing", true: "more"}[isOld]
		path := filepath.Join(dir, trash, name, "program.exe")
		if err := os.WriteFile(path, ping, 0o700); err != nil {
			t.Fatal(err)
		}
		setAttributes(t, path, readOnly)
		program := exec.Command(path, "-n", "60", "127.0.0.1")
		if err := program.Start(); err != nil {
			t.Skip(err)
		}
		inOwnTrash(t, dir, func(open *TrashOnDisk) {
			_, stays, err := open.Erase(t.Context(), name, yes, quiet)
			if err != nil || !errors.Is(stays, ErrOpen) || wire.CodeOf(stays) != wire.CodeInUse || !isThere(path) {
				t.Errorf("%v, %v", stays, err)
			}
		})
		if attributesOf(t, path)&readOnly == 0 {
			t.Errorf("old %t: the program is still there, and has lost its mark", isOld)
		}
		if err := program.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = program.Wait()
		eraseAll(t, dir, name)
	}
}

// Nobody can take a folder out of the trash while it is being emptied, or anything around it.
func TestEraseHoldsItsFolders(t *testing.T) {
	dir := t.TempDir()
	const all = 300
	put(t, dir, trash+"/thing/a/b/")
	for i := range all {
		put(t, dir, fmt.Sprintf("%s/thing/a/b/%d", trash, i))
	}
	tries := 0
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		_, stays, err := open.Erase(&hooked{t.Context(), func(asked int) {
			if asked == all/2 || asked == all+all/2 { // the first pass only looks
				for _, name := range []string{"thing/a/b", "thing/a", "thing", ""} {
					tries++
					if err := os.Rename(filepath.Join(dir, trash, name), filepath.Join(dir, "saved")); err == nil {
						t.Errorf("%q was taken away", name)
					}
				}
			}
		}, new(int)}, "thing", yes, quiet)
		if err != nil || stays != nil || tries != 8 {
			t.Errorf("%v, %v after %d tries", stays, err, tries)
		}
		if err := open.Flush(); err != nil {
			t.Error(err)
		}
		if err := open.Check(); err != nil {
			t.Error(err)
		}
	})
	// Nothing is open any more.
	if err := os.Rename(filepath.Join(dir, filepath.Dir(trash)), filepath.Join(dir, "saved")); err != nil {
		t.Error(err)
	}
}

// Somebody has closed a folder for everybody. Then all of the thing stays.
func TestEraseWhatNobodyMayDelete(t *testing.T) {
	dir := t.TempDir()
	if !isNTFS(t, dir) {
		t.Skip("this disk does not keep who may do what")
	}
	put(t, dir, trash+"/thing/a", trash+"/thing/sub/file")
	sub := filepath.Join(dir, trash, "thing", "sub")
	// The rights to delete the folder itself and what is in it, and to read the names. S-1-1-0 is everybody.
	run(t, "icacls", sub, "/deny", "*S-1-1-0:(DE,DC,RD)")
	run(t, "icacls", filepath.Dir(sub), "/deny", "*S-1-1-0:(DC)")
	t.Cleanup(func() {
		_ = exec.Command("icacls", filepath.Dir(sub), "/remove:d", "*S-1-1-0").Run()
		_ = exec.Command("icacls", sub, "/remove:d", "*S-1-1-0").Run()
	})
	wantStays(t, dir, "thing", os.ErrPermission, wire.CodeRemoteDenied, "thing/a", "thing/sub/file")
}

// Every reason that is about the disk ends the walk, and all others are about one thing.
func TestEndsAllOnWindows(t *testing.T) {
	for err, want := range map[error]bool{
		windows.ERROR_NOT_READY: true, &os.PathError{Err: windows.ERROR_IO_DEVICE}: true, windows.ERROR_NETNAME_DELETED: true,
		windows.ERROR_ACCESS_DENIED: false, ErrOpen: false, ErrReadOnly: false, ErrDisk: false, ErrMoved: false, windows.ERROR_DIR_NOT_EMPTY: false,
	} {
		if got := endsAll(err); got != want {
			t.Errorf("%v: %t", err, got)
		}
	}
}
