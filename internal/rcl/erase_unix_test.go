//go:build linux || darwin

package rcl

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs/config/configmap"
	"golang.org/x/sys/unix"
)

// trash is where the tests delete things, always below a folder of their own.
const trash = ".filebridge-trash/2026-12-25_100000_abc"

// inOwnTrash runs fn with the open folder of an operation below dir, which has to be a folder of the test.
func inOwnTrash(t testing.TB, dir string, fn func(trash *TrashOnDisk)) {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if own, err := filepath.EvalSymlinks(filepath.Dir(t.TempDir())); err != nil || !isIn(own, real) || real == own {
		t.Fatalf("%s is no folder of the test: %v", real, err)
	}
	open, err := onlyLocal(t).OpenTrash(real[1:]+"/"+trash, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	fn(open)
}

// onlyLocal is the local disk without a runtime.
func onlyLocal(t testing.TB) *Backend {
	t.Helper()
	f, err := local.NewFs(t.Context(), "test", "/", configmap.Simple{})
	if err != nil {
		t.Fatal(err)
	}
	return newBackend(&opening{}, f)
}

// put makes files with the folders above them, and folders for names that end in a slash.
func put(t testing.TB, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(dir, name)
		err := os.MkdirAll(filepath.Dir(path), 0o700)
		if strings.HasSuffix(name, "/") {
			err = os.MkdirAll(path, 0o700)
		} else if err == nil {
			err = os.WriteFile(path, []byte(name), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func quiet(int64) {}

func yes() bool { return true }

// eraseAll deletes a thing, and fails unless all of it is gone.
func eraseAll(t testing.TB, dir, name string) (things int64) {
	t.Helper()
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		_, stays, err := open.Erase(t.Context(), name, yes, func(n int64) { things += n })
		if err != nil || stays != nil || isThere(filepath.Join(dir, trash, name)) {
			t.Errorf("%s is still there: %v, %v", name, stays, err)
		}
	})
	return things
}

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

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

// countdown is a context that ends when somebody has asked for its end a number of times.
type countdown struct {
	context.Context
	left atomic.Int64
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// The walk can end before each name. It leaves nothing open, and the next one goes on.
func TestEraseEndsAnywhere(t *testing.T) {
	for at := int64(0); ; at++ {
		dir := t.TempDir()
		put(t, dir, trash+"/thing/a", trash+"/thing/sub/b", trash+"/thing/sub/deeper/c", trash+"/thing/empty/", "keep/a")
		if err := os.Symlink("../../../keep", filepath.Join(dir, trash, "thing/link")); err != nil {
			t.Fatal(err)
		}
		isOver := false
		inOwnTrash(t, dir, func(open *TrashOnDisk) {
			before := openFiles(t)
			ctx := &countdown{Context: t.Context()}
			ctx.left.Store(at)
			gone := int64(0)
			partly, stays, err := open.Erase(ctx, "thing", yes, func(n int64) { gone += n })
			if stays != nil || err != nil && !errors.Is(err, context.Canceled) || partly != (gone > 0) {
				t.Fatalf("after %d names: partly %t with %d things, %v, %v", at, partly, gone, stays, err)
			}
			isOver = err == nil
			if after := openFiles(t); after != before {
				t.Errorf("%d files are open, and before there were %d", after, before)
			}
		})
		eraseAll(t, dir, "thing")
		if !isThere(filepath.Join(dir, "keep/a")) {
			t.Fatal("something outside of the trash is gone")
		}
		if isOver {
			if at < 10 {
				t.Errorf("it was over after %d names", at)
			}
			return
		}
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

// hooked is a context that calls a function each time when somebody asks for its end.
type hooked struct {
	context.Context
	hook  func(asked int)
	asked *int
}

func (h *hooked) Err() error {
	*h.asked++
	h.hook(*h.asked)
	return h.Context.Err()
}

// Somebody exchanges folders for links all the time.
func TestEraseWhileFoldersBecomeLinks(t *testing.T) {
	dir := t.TempDir()
	want := map[string]bool{}
	for i := range 50 {
		put(t, dir, fmt.Sprintf("keep/%d", i))
		want[fmt.Sprint(i)] = true
	}
	thing := filepath.Join(dir, trash, "thing")
	for range 100 {
		for i := range 30 {
			put(t, dir, fmt.Sprintf("%s/thing/%d/file", trash, i))
		}
		done := make(chan bool)
		go func() {
			defer close(done)
			for i := range 30 {
				path := filepath.Join(thing, fmt.Sprint(i))
				if os.Rename(path, path+"x") == nil {
					_ = os.Symlink(filepath.Join(dir, "keep"), path)
				}
			}
		}()
		inOwnTrash(t, dir, func(open *TrashOnDisk) {
			if _, _, err := open.Erase(t.Context(), "thing", yes, quiet); err != nil {
				t.Error(err)
			}
		})
		<-done
		eraseAll(t, dir, "thing")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "keep"))
	got := map[string]bool{}
	for _, entry := range entries {
		got[entry.Name()] = true
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("%d of %d files are left behind the links, %v", len(got), len(want), err)
	}
}

// A program goes on writing into the folder for a while. All of that goes too.
func TestEraseWhatGrows(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, trash+"/thing/first")
	inOwnTrash(t, dir, func(open *TrashOnDisk) {
		_, stays, err := open.Erase(&hooked{t.Context(), func(asked int) {
			if asked < 1000 {
				_ = os.WriteFile(filepath.Join(dir, trash, "thing", fmt.Sprint(asked)), nil, 0o600)
			}
		}, new(int)}, "thing", yes, quiet)
		if err != nil || stays != nil || isThere(filepath.Join(dir, trash, "thing")) {
			t.Errorf("%v, %v", stays, err)
		}
	})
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
