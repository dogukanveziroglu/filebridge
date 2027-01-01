//go:build linux || darwin || windows

package rcl

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs/config/configmap"
)

// This file has the tests of deleting for good on this computer that are the same on every system, and what the others need.

// trash is where the tests delete things, always below a folder of their own.
const trash = ".filebridge-trash/2026-12-25_100000_abc"

// inOwnTrash runs fn with the open folder of an operation below dir, which has to be a folder of the test.
func inOwnTrash(t testing.TB, dir string, fn func(trash *TrashOnDisk)) {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if own, err := filepath.EvalSymlinks(filepath.Dir(t.TempDir())); err != nil || !isIn(filepath.ToSlash(own), filepath.ToSlash(real)) || real == own {
		t.Fatalf("%s is no folder of the test: %v", real, err)
	}
	open, err := onlyLocal(t).OpenTrash(filepath.ToSlash(real[len(filepath.VolumeName(real))+1:])+"/"+trash, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	fn(open)
}

// onlyLocal is the local disk without a runtime, or the drive with the temporary files.
func onlyLocal(t testing.TB) *Backend {
	t.Helper()
	f, err := local.NewFs(t.Context(), "test", filepath.VolumeName(t.TempDir())+"/", configmap.Simple{})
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
		if err := os.Symlink("../../../keep", filepath.Join(dir, trash, "thing/link")); err != nil && runtime.GOOS != "windows" { // where not everybody may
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
