//go:build unix

package rcl

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
)

// Somebody has given the name of an open file to another one. That does not get its time.
func TestSetTimeOnDisk(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the time goes to what has the name")
	}
	name, other := filepath.Join(t.TempDir(), "new"), filepath.Join(t.TempDir(), "other")
	then, now := time.Date(2023, 4, 5, 6, 7, 8, 0, time.UTC), time.Date(2025, 6, 7, 8, 9, 10, 123456789, time.UTC)
	if err := errors.Join(os.WriteFile(name, nil, 0o600), os.WriteFile(other, nil, 0o600), os.Chtimes(other, then, then)); err != nil {
		t.Fatal(err)
	}
	file, _, err := openToRead(t.Context(), name, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := errors.Join(os.Remove(name), os.Link(other, name), setTimeOnDisk(file, now)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(other); err != nil || !info.ModTime().Equal(then) {
		t.Errorf("the other file: %v, %v", info, err)
	}
	if info, err := file.Stat(); err != nil || !info.ModTime().Equal(now) {
		t.Errorf("the new file: %v, %v", info, err)
	}
}

// After a read error, rclone goes on where it was. That is the same file for whoever proves it, unless something else has its name by now.
func TestOpenBackGoesOn(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	name := filepath.Join(root, "a")
	if err := os.WriteFile(name, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	// With this option, rclone hides the file that it has opened for a part.
	here := s.add("c_here", "alias", map[string]string{"remote": ":local,no_check_updated=true:" + root})
	err := r.Use(t.Context(), []string{here}, func(ctx context.Context, b []*Backend) error {
		o, err := b[0].Fs.NewObject(ctx, "a")
		if err != nil {
			return err
		}
		opened := func(options ...fs.OpenOption) (os.FileInfo, string) {
			in, err := OpenBack(ctx, o, options...)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = in.Close() }()
			info, err := b[0].OpenedBack(ctx, "a", in)
			rest, readErr := io.ReadAll(in)
			if err := errors.Join(err, readErr); err != nil {
				t.Fatal(err)
			}
			return info, string(rest)
		}
		first, all := opened()
		again, rest := opened(&fs.RangeOption{Start: 4, End: -1})
		if first == nil || !IsSame(first, again, false) || all != "0123456789" || rest != "456789" {
			t.Errorf("got %q and %q, of %v and %v", all, rest, first, again)
		}
		if _, part := opened(&fs.RangeOption{Start: 2, End: 4}); part != "234" {
			t.Errorf("a part in the middle: %q", part)
		}
		if err := errors.Join(os.Remove(name), os.WriteFile(name, []byte("0123456789"), 0o600)); err != nil {
			return err
		}
		if other, _ := opened(&fs.RangeOption{Start: 4, End: -1}); IsSame(first, other, false) {
			t.Error("another file counts as the same one")
		}
		// Nobody waits for a pipe.
		if err := errors.Join(os.Remove(name), syscall.Mkfifo(name, 0o600)); err != nil {
			return err
		}
		if in, err := OpenBack(ctx, o, &fs.RangeOption{Start: 4, End: -1}); err == nil {
			_ = in.Close()
			t.Error("a pipe was opened")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
