//go:build unix

package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
)

// A half that will take the place of a private file is as private as that, and the new one has its permissions at the end. If the old one is gone by then,
// it is a new file like every other one.
func TestHalfKeepsRights(t *testing.T) {
	const size = 6 << 20
	content := bytesOf(size)
	withRights(t, func(t *testing.T, to *target) {
		for _, test := range []struct {
			mode   os.FileMode
			isGone bool
			want   uint32
		}{{0o600, false, 0o600}, {0o644, false, 0o644}, {0o600, true, newMode(t)}} {
			disk, files := localDisk(t), New(runtime)
			disk.write("film", content)
			to.write("docs/film", "the old one")
			old := filepath.Join(to.root, "docs", "film")
			if err := os.Chmod(old, test.mode); err != nil {
				t.Fatal(err)
			}
			seen, err := files.Look(t.Context(), to.at("docs/film"))
			if err != nil {
				t.Fatal(err)
			}
			trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
			if err != nil {
				t.Fatal(err)
			}
			k := newPersistent(t, files, disk.at("film"), to.at("docs/film"))
			k.u.Replaces = true
			var cancel context.CancelFunc
			k.ctx, cancel = context.WithCancel(t.Context())
			k.say = func(p queue.Progress) {
				k.progress(p)
				if p.Bytes > size/2 {
					cancel()
				}
			}
			if _, err := k.try(); err == nil || k.half == nil || !k.half.GoesOn {
				t.Fatalf("%v, and it has left %+v", err, k.half)
			}
			cancel()
			if mode := modeOf(t, filepath.Join(to.root, partial(k.u))); mode&^uint32(test.mode) != 0 {
				t.Errorf("the half of a file with %o has %o", test.mode, mode)
			}
			k.ctx, k.say, k.files = t.Context(), k.progress, New(runtime)
			r, err := k.try()
			if err != nil || k.resumed != 1 || k.anew != 0 {
				t.Fatalf("%v, %d went on, and %q", err, k.resumed, k.why)
			}
			if test.isGone {
				if err := os.Remove(old); err != nil {
					t.Fatal(err)
				}
				if err := k.files.Commit(t.Context(), k.u, r); err != nil {
					t.Fatal(err)
				}
			} else if kept, err := k.files.Replace(t.Context(), k.u, r, queue.Old{Place: trash + "/film", Seen: &seen}); err != nil || kept.Warning != "" {
				t.Fatalf("%+v, %v", kept, err)
			}
			to.wantFile(t, "docs/film", content)
			if mode := modeOf(t, old); mode != test.want {
				t.Errorf("after a file with %o, the new one has %o, want %o", test.mode, mode, test.want)
			}
			if err := os.RemoveAll(filepath.Join(to.root, "docs")); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// Nobody goes on with a half that cannot be opened any more, or that is open to more people than the file whose place it will take. The next try would
// find it like that too, so the file begins anew and does not fail.
func TestHalfThatNobodyMayUse(t *testing.T) {
	const size = 6 << 20
	content := bytesOf(size)
	check := func(t *testing.T, to *target) {
		for name, mode := range map[string]os.FileMode{"closed": 0, "open": 0o666} {
			t.Run(name, func(t *testing.T) {
				disk, files := localDisk(t), New(runtime)
				disk.write("film", content)
				k := newPersistent(t, files, disk.at("film"), to.at(name))
				if mode != 0 {
					to.write(name, "the old one")
					if err := os.Chmod(filepath.Join(to.root, name), 0o600); err != nil {
						t.Fatal(err)
					}
					k.u.Replaces = true
				}
				var stop context.CancelFunc
				k.ctx, stop = context.WithCancel(t.Context())
				k.say = func(p queue.Progress) {
					if k.progress(p); p.Bytes > size/2 {
						stop()
					}
				}
				if _, err := k.try(); err == nil || k.half == nil || !k.half.GoesOn {
					t.Fatalf("%v, and it has left %+v", err, k.half)
				}
				stop()
				if err := os.Chmod(filepath.Join(to.root, partial(k.u)), mode); err != nil {
					t.Fatal(err)
				}
				k.ctx, k.say = t.Context(), k.progress
				_, err := k.try()
				if errors.As(err, new(queue.BeginsAnew)) {
					_, err = k.try()
				} else if mode == 0 { // the other one can also be closed for everybody, or the server keeps no permissions
					t.Error("it went on")
				}
				if err != nil {
					t.Error(err)
				}
			})
		}
	}
	withRights(t, check)
	t.Run("smb", func(t *testing.T) { check(t, smbShare(t, "data", nil)) })
}
