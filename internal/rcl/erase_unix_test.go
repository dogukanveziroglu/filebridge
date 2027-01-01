//go:build linux || darwin

package rcl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/unix"
)

// openFiles returns how many files this process has open.
func openFiles(t testing.TB) int {
	t.Helper()
	names, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skip(err)
	}
	return len(names)
}

// A path of this tree would be far too long for the system.
func TestEraseVeryDeep(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/")
	fd, err := unix.Open(filepath.Join(dir, trash, "thing"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Not with os.Root: go test writes down the full name of everything that it opens.
	const levels = 3000
	for range levels {
		name := strings.Repeat("d", 100)
		if err := unix.Mkdirat(fd, name, 0o700); err != nil {
			t.Fatal(err)
		}
		file, err := unix.Openat(fd, "file", unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = unix.Close(file), unix.Close(fd)
		fd = next
	}
	_ = unix.Close(fd)
	if n := eraseAll(t, dir, "thing"); n != 2*levels+1 {
		t.Errorf("%d things are gone", n)
	}
}

// Somebody takes a folder out of the trash while it is being emptied. The walk holds the folder and not its
// name, and must not follow it.
func TestEraseWhatSomebodyRescues(t *testing.T) {
	for name, from := range map[string]string{"a folder in it": "thing/a", "the thing": "thing", "the operation": ""} {
		dir := t.TempDir()
		const all = 5000
		put(t, dir, trash+"/thing/a/b/")
		for i := range all {
			put(t, dir, fmt.Sprintf("%s/thing/a/b/%d", trash, i))
		}
		saved := filepath.Join(dir, "saved")
		left := 0
		count := func() int {
			n := 0
			_ = filepath.WalkDir(saved, func(_ string, entry os.DirEntry, err error) error {
				if err == nil && !entry.IsDir() {
					n++
				}
				return err
			})
			return n
		}
		inOwnTrash(t, dir, func(open *TrashOnDisk) {
			// Every sign of life comes between two names.
			_, stays, err := open.Erase(&hooked{t.Context(), func(asked int) {
				if asked == all+1000 { // the first pass only looks for disks
					if err := os.Rename(filepath.Join(dir, trash, from), saved); err != nil {
						t.Fatal(err)
					}
					left = count()
				}
			}, new(int)}, "thing", yes, quiet)
			if from == "" {
				if wire.CodeOf(err) != wire.CodeRemoteError || !errors.Is(err, ErrMoved) {
					t.Errorf("%s: %v, %v", name, stays, err)
				}
			} else if err != nil || wire.CodeOf(stays) != wire.CodeChanged {
				t.Errorf("%s: %v, %v", name, stays, err)
			}
			if checkErr := open.Check(); (checkErr == nil) != (from != "") {
				t.Errorf("%s: is the folder still there? %v", name, checkErr)
			}
		})
		if n := count(); left == 0 || left == all || n < left-batch {
			t.Errorf("%s: there were %d files when it was moved, and now there are %d", name, left, n)
		}
	}
}

// The same with a folder that the walk has closed, because it is far below it. Nobody holds that one any more, and all
// the open ones are still where they were in it.
func TestEraseWhatSomebodyRescuesFromAbove(t *testing.T) {
	t.Parallel()
	// The walk has the first folders of a thing open, and the last ones. It closes 7 of these.
	const levels, all = alwaysOpen + mostOpen + 7, 3 * batch
	for _, level := range []int{alwaysOpen - 1, alwaysOpen, alwaysOpen + 1, alwaysOpen + 3, alwaysOpen + 6, alwaysOpen + 7} {
		dir := t.TempDir()
		deepest := trash + "/thing" + strings.Repeat("/d", levels-1)
		put(t, dir, deepest+"/")
		for i := range all {
			put(t, dir, fmt.Sprintf("%s/%d", deepest, i))
		}
		from, saved := filepath.Join(dir, trash, "thing"+strings.Repeat("/d", level)), filepath.Join(dir, "saved")
		inside := saved + strings.Repeat("/d", levels-1-level)
		count := func(folder string) int {
			names, _ := os.ReadDir(folder) // it can be gone
			return len(names)
		}
		left := 0
		inOwnTrash(t, dir, func(open *TrashOnDisk) {
			_, stays, err := open.Erase(&hooked{t.Context(), func(int) {
				if left > 0 {
					return
				}
				if n := count(filepath.Join(dir, deepest)); n < all { // the walk deletes
					if left = n; os.Rename(from, saved) != nil {
						t.Fatal("it cannot be moved")
					}
				}
			}, new(int)}, "thing", yes, quiet)
			if err != nil || wire.CodeOf(stays) != wire.CodeChanged || !strings.Contains(fmt.Sprint(stays), "thing"+strings.Repeat("/d", level)+`"`) {
				t.Errorf("level %d: %v, %v", level, stays, err)
			}
		})
		if n := count(inside); left == 0 || n < left-batch {
			t.Errorf("level %d: there were %d files when it was moved, and now there are %d", level, left, n)
		}
	}
}

// A file that is still open gets another name when it is deleted, on some disks. The walk must end all the
// same, and say why the folder stays.
func TestEraseWhatIsStillOpen(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/first")
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		partly, stays, err := open.Erase(&hooked{t.Context(), func(asked int) {
			if asked > 2 { // after the look for disks
				_ = os.WriteFile(filepath.Join(dir, trash, "thing", fmt.Sprintf(".fuse_hidden%d", asked)), nil, 0o600)
			}
		}, new(int)}, "thing", yes, quiet)
		if err != nil || !partly || !errors.Is(stays, ErrNotEmpty) || wire.CodeOf(stays) != wire.CodeInUse {
			t.Errorf("partly %t, %v, %v", partly, stays, err)
		}
	})
	eraseAll(t, dir, "thing")
}

func TestRemains(t *testing.T) {
	var r Remains
	if err := r.Err(); err != nil {
		t.Error(err)
	}
	r.Add("docs/a", unix.EACCES)
	if err := r.Err(); wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), `"docs/a" cannot be deleted: permission denied`) {
		t.Error(err)
	}
	r.Add("docs/b", ErrDisk)
	r.Add("docs/c", ErrMoved)
	if err := r.Err(); wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.HasSuffix(err.Error(), "permission denied") || !strings.Contains(err.Error(), "3 files and folders") {
		t.Error(err)
	}
}

// Every reason that is about the disk ends the walk, and all others are about one thing.
func TestEndsAll(t *testing.T) {
	for err, want := range map[error]bool{
		unix.EIO: true, &os.PathError{Err: unix.ESTALE}: true, unix.ENOSPC: true, errUnsure: true,
		unix.EACCES: false, unix.EPERM: false, unix.EROFS: false, unix.EBUSY: false, ErrDisk: false, ErrMoved: false,
	} {
		if got := endsAll(err); got != want {
			t.Errorf("%v: %t", err, got)
		}
	}
}
