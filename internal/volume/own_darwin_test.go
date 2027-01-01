package volume

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// TestOpenOwnRetry exchanges two folders on either side of the open, without depending on how fast a second program is.
func TestOpenOwnRetry(t *testing.T) {
	const (
		same = iota
		before
		after
	)
	for _, test := range []struct {
		name             string
		exchange         int
		openErr, modeErr error
	}{
		{"unchanged", same, nil, nil},
		{"renamed after the open", after, nil, nil},
		{"renamed before the open", before, nil, nil},
		{"renamed when the open fails", before, unix.EIO, nil},
		{"open fails", same, unix.EIO, nil},
		{"restore fails", same, nil, unix.EPERM},
		{"both fail", same, unix.EIO, unix.EPERM},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			place, moved := filepath.Join(home, "NAS"), filepath.Join(home, "old")
			if err := os.Mkdir(place, Closed); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(place)
			if err != nil {
				t.Fatal(err)
			}
			check := func(path string, want fs.FileMode) {
				t.Helper()
				now, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := now.Mode().Perm(); got != want {
					t.Errorf("mode of %s is %o, want %o", path, got, want)
				}
			}
			exchange := func() {
				t.Helper()
				if err := os.Rename(place, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(place, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			open := func(path string, how int, perm uint32) (int, error) {
				calls++
				if how != unix.O_SEARCH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC {
					t.Fatalf("unexpected open flags %#x", how)
				}
				if calls == 1 {
					return -1, unix.EACCES // also for a user who can open a closed folder
				}
				if calls == 2 {
					check(path, ToMount)
					if test.exchange == before {
						exchange()
					}
					if test.openErr != nil {
						return -1, test.openErr
					}
				}
				fd, err := unix.Open(path, how, perm)
				if calls == 2 && test.exchange == after && err == nil {
					exchange()
				}
				return fd, err
			}
			var restored *Own
			own, err := openOwn(place, info, open, func(o *Own, mode fs.FileMode) error {
				restored = o
				if test.modeErr != nil {
					return test.modeErr
				}
				return o.Chmod(mode)
			})
			if own != nil {
				defer own.Close()
			}
			wantOK := test.exchange != before && test.openErr == nil && test.modeErr == nil
			if (err == nil) != wantOK || (own != nil) != wantOK {
				t.Fatalf("open returned %v, %v", own, err)
			}
			for _, want := range []error{test.openErr, test.modeErr} {
				if want != nil && !errors.Is(err, want) {
					t.Errorf("error %v does not include %v", err, want)
				}
			}
			if test.exchange != same {
				check(place, 0o700)
			}
			if test.exchange == before {
				if restored != nil {
					t.Error("the engine tried to change the permissions of the replacement")
				}
				return
			}
			if restored == nil {
				t.Fatal("no attempt to restore the permissions")
			}
			if test.exchange == after {
				check(moved, Closed)
			}
			if !wantOK {
				if _, err := restored.Stat(); !errors.Is(err, fs.ErrClosed) {
					t.Errorf("the folder was left open after an error: %v", err)
				}
			}
			if test.exchange == same && test.modeErr == nil {
				check(place, Closed)
			}
		})
	}
}
