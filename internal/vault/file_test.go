//go:build unix

package vault

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestFile(t *testing.T) {
	dir := t.TempDir()
	testSource(t, File{}, filepath.Join(dir, "key"), filepath.Join(dir, "other key"))
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the folder is not empty afterwards: %v, %v", left, err)
	}
}

func TestFileIsPrivateAndText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	if err := (File{}).Put(newContext(t), path, newKey(1)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o600 {
		t.Errorf("the mode is %v, want 0600", info.Mode())
	}
	if text, err := os.ReadFile(path); err != nil || len(text) != 2*keySize+1 || text[2*keySize] != '\n' {
		t.Errorf("the file has %d bytes, %v; want one line of text", len(text), err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Errorf("the folder has %v, %v; want the key only", files, err)
	}
}

// The key is the only way to all saved passwords, so nothing at its place may be lost.
func TestFilePutNeverReplaces(t *testing.T) {
	const content = "something of the user"
	for name, prepare := range map[string]func(path string) error{
		"file":   func(path string) error { return os.WriteFile(path, []byte(content), 0o600) },
		"empty":  func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"folder": func(path string) error { return os.Mkdir(path, 0o700) },
		// Its target can be on a disk that is not there at the moment.
		"dead link": func(path string) error { return os.Symlink("missing", path) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "key")
			if err := prepare(path); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			err = (File{}).Put(newContext(t), path, newKey(1))
			if err == nil || !strings.Contains(err.Error(), "not replaced") {
				t.Errorf("Put: %v, want an error that says so", err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Errorf("it was changed: %v, %v", after, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Errorf("the folder has %v, %v; want nothing new", files, err)
			}
			// It is no key either, so it is not ours to delete.
			if err := (File{}).Delete(newContext(t), path); err == nil {
				t.Error("Delete has deleted it")
			}
			if _, err := os.Lstat(path); err != nil {
				t.Error(err)
			}
		})
	}
}

// Whoever moves or deletes the key file has to get rid of the key. So there is no second name for
// it as soon as something can take long, and nothing at all after an error.
func TestFilePutLeavesNoSecondName(t *testing.T) {
	dir := t.TempDir()
	var during []os.DirEntry
	defer func(sync func(string) error) { syncFolder = sync }(syncFolder)
	syncFolder = func(path string) (err error) {
		during, err = os.ReadDir(path)
		return errors.Join(err, errors.New("the disk is gone"))
	}
	if err := (File{}).Put(newContext(t), filepath.Join(dir, "key"), newKey(1)); err == nil || !strings.Contains(err.Error(), "the disk is gone") {
		t.Errorf("Put: %v, want the error of the sync", err)
	}
	if len(during) != 1 || during[0].Name() != "key" {
		t.Errorf("during the sync, the folder has %v; want the key only", during)
	}
	if after, err := os.ReadDir(dir); err != nil || len(after) != 0 {
		t.Errorf("after the error, the folder has %v, %v; want nothing", after, err)
	}
}

func TestFilePutOnceAmongMany(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = (File{}).Put(t.Context(), path, newKey(byte(i))) })
	}
	wg.Wait()
	winner := -1
	for i, err := range errs {
		if err == nil && winner >= 0 {
			t.Fatalf("both %d and %d have stored their key", winner, i)
		} else if err == nil {
			winner = i
		}
	}
	if winner < 0 {
		t.Fatalf("nobody has stored a key: %v", errs)
	}
	wantKey(t, File{}, path, newKey(byte(winner)))
}

func TestFileRefusesWhatOthersCanUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := (File{}).Put(newContext(t), path, newKey(1)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []fs.FileMode{0o640, 0o620, 0o604, 0o602, 0o610, 0o601, 0o666} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		key, err := (File{}).Get(newContext(t), path)
		if key != nil || err == nil || !strings.Contains(err.Error(), "open to other users") {
			t.Errorf("mode %v: got %d bytes, %v; want a refusal", mode, len(key), err)
		}
		if errors.Is(err, ErrNotFound) {
			t.Errorf("mode %v: the file is reported as missing", mode)
		}
	}
	for _, mode := range []fs.FileMode{0o600, 0o400} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		wantKey(t, File{}, path, newKey(1))
	}

	// Only root could make a file that belongs to somebody else, so change the user instead.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkInfo(info, path, os.Geteuid()); err != nil {
		t.Error(err)
	}
	if err := checkInfo(info, path, os.Geteuid()+1); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("the file of another user: %v, want a refusal", err)
	}
}

// Nothing that is there but cannot be used may be reported as missing: a new key would be made.
func TestFileErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, content []byte, mode fs.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	text, err := encode(newKey(1))
	if err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"relative":    "key",
		"empty name":  "",
		"empty file":  write("empty", nil, 0o600),
		"half":        write("half", text[:32], 0o600),
		"huge":        write("huge", bytes.Repeat(append(text, '\n'), 1000), 0o600),
		"folder":      dir,
		"pipe":        pipe,
		"below a key": filepath.Join(write("key", text, 0o600), "key"),
	}
	if os.Geteuid() != 0 { // root can read everything
		tests["unreadable"] = write("unreadable", text, 0o200)
	}
	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			key, err := (File{}).Get(newContext(t), path)
			if err == nil || key != nil || errors.Is(err, ErrNotFound) {
				t.Errorf("Get = %d bytes, %v; want another error than ErrNotFound", len(key), err)
			}
			if err != nil && strings.Contains(err.Error(), string(text[:32])) {
				t.Errorf("the error shows the key: %v", err)
			}
		})
	}
}

func TestFilePutFails(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	if err := (File{}).Put(newContext(t), filepath.Join(missing, "key"), newKey(1)); err == nil || !strings.Contains(err.Error(), "there is no folder "+missing) {
		t.Errorf("Put without a folder: %v", err)
	}
	if err := (File{}).Put(newContext(t), "key", newKey(1)); err == nil || !strings.Contains(err.Error(), "full path") {
		t.Errorf("Put with a relative path: %v", err)
	}
	if os.Geteuid() == 0 {
		return // root can write everywhere
	}
	closed := filepath.Join(dir, "closed")
	if err := os.Mkdir(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := (File{}).Put(newContext(t), filepath.Join(closed, "key"), newKey(1)); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Put in a folder without write access: %v", err)
	}
}

// Some file systems, such as a network share, show every new file to everybody.
func TestFileKeyIsNotWrittenWhereOthersRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	tmp, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	if err := tmp.Chmod(0o644); err != nil {
		t.Fatal(err)
	}
	if err := write(tmp, path, []byte("the key")); err == nil || !strings.Contains(err.Error(), "does not keep a key safe") {
		t.Errorf("write: %v, want a refusal", err)
	}
	if text, err := os.ReadFile(path); err != nil || len(text) != 0 {
		t.Errorf("the file has the content %q, %v", text, err)
	}
}

// Secrets that a service manager or a container provides are often links.
func TestFileFollowsLinks(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := (File{}).Put(newContext(t), target, newKey(1)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	wantKey(t, File{}, link, newKey(1))
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (File{}).Get(newContext(t), link); err == nil {
		t.Error("the mode of the target was not checked")
	}
}
