//go:build unix

package transfer

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withRights runs a test on the local disk and on a real SFTP server, the two that have permissions.
func withRights(t *testing.T, test func(t *testing.T, to *target)) {
	t.Run("local", func(t *testing.T) { t.Parallel(); test(t, localDisk(t)) })
	t.Run("openssh", func(t *testing.T) { t.Parallel(); test(t, openSSH(t, nil)) })
}

// modeOf returns the bits of a file, with those that give a program the rights of its owner.
func modeOf(t testing.TB, name string) uint32 {
	t.Helper()
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(info.Sys().(*syscall.Stat_t).Mode) & 0o7777
}

func groupOf(t testing.TB, name string) int {
	t.Helper()
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	return int(info.Sys().(*syscall.Stat_t).Gid)
}

// otherGroup returns a second group of the user, or -1. In a user namespace, the system shows the others with a number that
// nobody can give to a file.
func otherGroup(t testing.TB) int {
	t.Helper()
	file := filepath.Join(t.TempDir(), "x")
	groups, err := os.Getgroups()
	if err := errors.Join(err, os.WriteFile(file, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		if group != os.Getgid() && os.Chown(file, -1, group) == nil {
			return group
		}
	}
	return -1
}

// newMode is what a new file gets here.
func newMode(t testing.TB) uint32 {
	t.Helper()
	name := filepath.Join(t.TempDir(), "x")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return modeOf(t, name)
}

// The new file has the permissions of the old one, and not one more at any time.
func TestReplaceKeepsRights(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		group := otherGroup(t)
		for _, test := range []struct {
			mode, want uint32
			inGroup    bool
		}{
			{0o600, 0o600, false}, {0o644, 0o644, false}, {0o755, 0o755, false}, {0o666, 0o666, false}, {0o444, 0o444, false},
			{0o640, 0o640, true}, {0o4755, 0o755, false}, {0o2775, 0o775, true},
			{0, 0o400, false}, // nobody could prove the new file otherwise
		} {
			s := newScene(t, to)
			if mode := modeOf(t, s.onDisk(s.temp())); mode != 0o600 {
				t.Errorf("the temporary file has the mode %o", mode)
			}
			old := s.onDisk("a.txt")
			want := groupOf(t, old)
			if test.inGroup && group >= 0 {
				want = group
				if err := os.Chown(old, -1, group); err != nil {
					t.Fatal(err)
				}
			}
			if err := syscall.Chmod(old, test.mode); err != nil {
				t.Fatal(err)
			}
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			if err != nil || kept.Warning != "" {
				t.Errorf("%o: %+v, %v", test.mode, kept, err)
			}
			if mode, group := modeOf(t, old), groupOf(t, old); mode != test.want || group != want {
				t.Errorf("%o became %o, group %d became %d", test.mode, mode, want, group)
			}
			if mode, group := modeOf(t, s.onDisk(s.place())), groupOf(t, s.onDisk(s.place())); mode != test.mode || group != want {
				t.Errorf("the old file had %o and has %o in the trash, with the group %d", test.mode, mode, group)
			}
			if err := os.Chmod(s.onDisk(s.place()), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// Before any request, somebody closes the old file for others, or saves a private version over it, or puts a link in
// its place. Whatever is in the trash in the end, the new file is not open to more people, and neither is the
// temporary one at any time.
func TestReplaceWhileTheRightsChange(t *testing.T) {
	t.Parallel()
	make := faultyServers["openssh"]
	mode := func(name string) uint32 {
		info, err := os.Lstat(name)
		if err != nil {
			return 0
		}
		return uint32(info.Mode().Perm())
	}
	for what, test := range map[string]struct {
		mode os.FileMode // of the old file
		do   func(s *scene) error
	}{
		"closes it": {0o644, func(s *scene) error { return os.Chmod(s.onDisk("a.txt"), 0o600) }},
		"saves a private one": {0o644, func(s *scene) error {
			if _, err := os.Lstat(s.onDisk("a.txt")); err != nil {
				return err
			}
			return deeds["saves over it"](s)
		}},
		"makes a link": {0o600, func(s *scene) error {
			return errors.Join(os.Rename(s.onDisk("a.txt"), s.onDisk("real.txt")), os.Symlink("real.txt", s.onDisk("a.txt")))
		}},
	} {
		for at, isOver := 1, false; !isOver; at++ {
			f := &faults{}
			s := newScene(t, make(t, f))
			s.old.Seen = nil
			if err := os.Chmod(s.onDisk("a.txt"), test.mode); err != nil {
				t.Fatal(err)
			}
			isOver = true
			widest, did := uint32(0), false
			f.before = func(n int) {
				if n == at {
					isOver = false
					did = mode(s.onDisk(s.place())) == 0 && test.do(s) == nil
				}
				widest |= mode(s.onDisk(s.temp()))
			}
			f.arm(t, nil)
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			f.disarm()
			widest |= mode(s.onDisk(s.temp()))
			if widest&^uint32(test.mode)&0o077 != 0 {
				t.Errorf("%s before request %d: the temporary file had the mode %o", what, at, widest)
			}
			if old := s.onDisk(s.place()); did && err == nil && mode(s.onDisk("a.txt"))&^mode(old)&0o077 != 0 {
				t.Errorf("%s before request %d: the old file has %o, and the new one %o; %+v", what, at, mode(old), mode(s.onDisk("a.txt")), kept)
			}
		}
	}
}

// Somebody has the name for a moment after a private file has gone to the trash. The next call finds nothing to
// replace, but the new version of that file stays private.
func TestReplaceAPrivateFileAgain(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		s := newScene(t, to)
		s.old.Seen = nil
		if err := os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())); err != nil {
			t.Fatal(err)
		}
		s.write("a.txt", theirText)
		s.restart()
		s.wait()
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != queue.ErrExists || kept.Old == nil {
			t.Errorf("%+v, %v", kept, err)
		}
		if err := os.Remove(s.onDisk("a.txt")); err != nil {
			t.Fatal(err)
		}
		first := s.place()
		s.old.Place = folderOf(s.old.Place) + "/a (2).txt"
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != nil || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o600 {
			t.Errorf("the old version has 600, and the new one %o", mode)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew, first: theOld})
	})
	// Or the private file has gone for a moment, so its new version was about to be open to all, when it comes back.
	t.Run("back again", func(t *testing.T) {
		t.Parallel()
		f := &faults{refuse: []int{1}}
		s := newFaultyScene(t, faultyServers["openssh"](t, f), f)
		f.beforeRename = func(n int) {
			if n == 2 {
				if err := os.Rename(s.onDisk("elsewhere"), s.onDisk("a.txt")); err != nil {
					t.Error(err)
				}
			}
		}
		f.arm(t, nil)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !isAnswer(err) || err == nil || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		if err := os.Rename(s.onDisk("a.txt"), s.onDisk("elsewhere")); err != nil {
			t.Fatal(err)
		}
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		s.wantReplaced(t, kept, err)
		if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o600 {
			t.Errorf("the old version has 600, and the new one %o", mode)
		}
	})
	// The same if this engine has sent everything itself.
	t.Run("in one go", func(t *testing.T) {
		t.Parallel()
		f := &faults{}
		s := newScene(t, faultyServers["openssh"](t, f))
		f.beforeRename = func(n int) {
			if n == 2 {
				s.write("a.txt", theirText)
			}
		}
		f.arm(t, nil)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != queue.ErrExists || kept.Old == nil {
			t.Errorf("%+v, %v", kept, err)
		}
		if err := os.Remove(s.onDisk("a.txt")); err != nil {
			t.Fatal(err)
		}
		s.old = queue.Old{Place: folderOf(s.old.Place) + "/a (2).txt"}
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != nil || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o600 {
			t.Errorf("the old version has 600, and the new one %o", mode)
		}
	})
}

// The server takes no permissions, so the new file stays closed for others. Whoever ends the replacement says so, also
// if the renames have needed several calls, or another engine.
func TestReplaceWarnsAboutRights(t *testing.T) {
	t.Parallel()
	for _, isRestarted := range []bool{false, true} {
		var isDeaf, isAway atomic.Bool
		var renames atomic.Int32
		s := newScene(t, trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			const setstat, rename = 9, 18
			switch {
			case packet[4] == setstat && isDeaf.Load():
				changeNothing(packet)
			case packet[4] == rename && renames.Add(1) > 1 && isAway.Load():
				return testssh.Fate{Lost: true}
			}
			return testssh.Fate{}
		}}))
		if err := os.Chmod(s.onDisk("a.txt"), 0o644); err != nil {
			t.Fatal(err)
		}
		isDeaf.Store(true)
		isAway.Store(true)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		if isRestarted {
			s.restart()
		}
		isAway.Store(false)
		if kept, err := s.replace(t, nil); err != nil || kept.Old == nil || kept.Warning == "" {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld})
		if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o600 {
			t.Errorf("the new file has the mode %o", mode)
		}
	}
}

// changeNothing makes a request of SFTP to change a file one that changes nothing. After the kind of the request there
// are an id, a path with its length, and what shall change.
func changeNothing(packet []byte) {
	clear(packet[13+binary.BigEndian.Uint32(packet[9:]):][:4])
}

// If no file has the name after all, the new one gets what every new file gets.
func TestReplaceNothing(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		for name, call := range map[string]func(s *scene) error{
			"Commit": func(s *scene) error { return s.files.Commit(t.Context(), s.u, s.r) },
			"Replace": func(s *scene) error {
				kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
				if kept != (queue.Kept{}) {
					t.Errorf("%+v", kept)
				}
				return err
			},
		} {
			s := newScene(t, to)
			if err := os.Remove(s.onDisk("a.txt")); err != nil {
				t.Fatal(err)
			}
			if err := call(s); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if got, want := modeOf(t, s.onDisk("a.txt")), newMode(t); got != want {
				t.Errorf("%s: the new file has the mode %o, want %o", name, got, want)
			}
			if n := len(s.files.items); n != 0 {
				t.Errorf("%d uploads are remembered", n)
			}

			// After a restart, nobody knows what that is. The next upload finds it out.
			s = newScene(t, to)
			if err := os.Remove(s.onDisk("a.txt")); err != nil {
				t.Fatal(err)
			}
			s.restart()
			s.wait()
			if err := call(s); !errors.Is(err, queue.ErrDamaged) {
				t.Errorf("%s after a restart: %v", name, err)
			}
			s.wantFiles(t, map[string]string{s.temp(): theNew})
		}
	})
}

// As long as somebody has the name, Commit changes nothing, not even the permissions of the copy.
func TestCommitWhereAFileIs(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		s := newScene(t, to)
		wantExists(t, s.files.Commit(t.Context(), s.u, s.r))
		if mode := modeOf(t, s.onDisk(s.temp())); mode != 0o600 {
			t.Errorf("the temporary file has the mode %o", mode)
		}
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
	})
}

// A copy that finds nothing to replace is one like any other.
func TestUploadThatMayReplace(t *testing.T) {
	everyDisk(t, func(t *testing.T, to *target) {
		files, source := New(runtime), localDisk(t)
		source.write("a", theNew)
		if err := files.MakeFolder(t.Context(), to.at("dir")); err != nil {
			t.Fatal(err)
		}
		u := newUpload(t, files, source.at("a"), to.at("dir/new"))
		u.Replaces = true
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		if withBackend(t, to.id, hasRights) {
			if got, want := modeOf(t, filepath.Join(to.root, partial(u))), newMode(t); got != want {
				t.Errorf("the temporary file has the mode %o, want %o", got, want)
			}
		}
		if err := New(runtime).Commit(t.Context(), u, r); err != nil && newMode(t)&0o077 != 0 {
			t.Error(err)
		}

		// A folder with the name stays, and nothing is sent.
		folder(t, to.root, "dir/folder")
		before := tree(t, to.root)
		u = newUpload(t, files, source.at("a"), to.at("dir/folder"))
		u.Replaces = true
		_, err = files.Upload(t.Context(), u, ignore)
		wantExists(t, err)
		wantTree(t, to.root, before)
	})
}

// Links and special files can be told from files on these.
func TestUploadReplacesNoLink(t *testing.T) {
	for name, make := range map[string]func(t testing.TB) *target{
		"local":   func(t testing.TB) *target { return localDisk(t) },
		"openssh": func(t testing.TB) *target { return openSSH(t, nil) },
		"smb":     func(t testing.TB) *target { return smbShare(t, "data", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files, source, to := New(runtime), localDisk(t), make(t)
			source.write("a", theNew)
			to.write("real", theOld)
			link(t, to.root, "link", "real")
			link(t, to.root, "dead", "nowhere")
			names := []string{"link", "dead"}
			if name != "smb" { // Samba does not show a pipe
				if err := syscall.Mkfifo(filepath.Join(to.root, "pipe"), 0o600); err != nil {
					t.Fatal(err)
				}
				names = append(names, "pipe")
			}
			for _, name := range names {
				u := newUpload(t, files, source.at("a"), to.at(name))
				u.Replaces = true
				if _, err := files.Upload(t.Context(), u, ignore); err != queue.ErrExists {
					t.Errorf("%s: got error %v, want ErrExists", name, err)
				}
			}
			if entries, err := os.ReadDir(to.root); err != nil || len(entries) != len(names)+1 {
				t.Errorf("%v, %v", entries, err)
			}
		})
	}
}

// While it arrives, nobody else can read the new version of a private file, whatever becomes of the upload.
func TestUploadIsPrivate(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		files, source := New(runtime), localDisk(t)
		source.write("a", text(3<<20))
		to.write("a", theOld)
		u := newUpload(t, files, source.at("a"), to.at("a"))
		u.Replaces = true
		seen := 0
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if _, err := files.Upload(ctx, u, func(queue.Progress) {
			if info, err := os.Stat(filepath.Join(to.root, partial(u))); err == nil {
				if seen++; info.Mode() != 0o600 {
					t.Errorf("the temporary file has the mode %v", info.Mode())
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		if seen == 0 {
			t.Error("nobody has looked")
		}
		if err := files.Discard(t.Context(), u); err != nil {
			t.Error(err)
		}
		wantTree(t, to.root, map[string]string{"a": theOld})
	})
}

// A server that says yes to everything and keeps every file open to all is refused only if the old file is not.
func TestUploadToAServerWithoutRights(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	to := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		const setstat = 9
		if packet[4] == setstat {
			changeNothing(packet)
		}
		return testssh.Fate{}
	}})
	files, source := New(runtime), localDisk(t)
	source.write("a", theNew)
	for name, mode := range map[string]fs.FileMode{"open": 0o666, "private": 0o600} {
		to.write(name, theOld)
		if err := os.Chmod(filepath.Join(root, name), mode); err != nil {
			t.Fatal(err)
		}
		u := newUpload(t, files, source.at("a"), to.at(name))
		u.Replaces = true
		_, err := files.Upload(t.Context(), u, ignore)
		if newMode(t)&0o077 == 0 {
			continue
		}
		if name == "private" {
			wantCode(t, err, wire.CodeRemoteDenied)
		} else if err != nil {
			t.Error(err)
		}
	}
}

// Targets that cannot rename a file, or only by replacing another one, are told apart before anything is sent.
func TestUploadCannotReplace(t *testing.T) {
	t.Parallel()
	files, source := New(runtime), localDisk(t)
	source.write("a", theNew)
	disk := localDisk(t)
	for name, to := range map[string]*target{
		"memory":               memory(t),
		"s3":                   s3Bucket(t, nil, nil),
		"hasher over the disk": {id: connect(t, "hasher", "", map[string]string{"remote": disk.id + ":", "hashes": "md5"})},
	} {
		u := newUpload(t, files, source.at("a"), to.at("dir/a"))
		u.Replaces = true
		_, err := files.Upload(t.Context(), u, ignore)
		if !errors.Is(err, queue.ErrCannotMove) {
			t.Errorf("%s: got error %v, want ErrCannotMove", name, err)
		}
		if err := files.Discard(t.Context(), u); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		kept, err := files.Replace(t.Context(), u, queue.Receipt{}, queue.Old{Place: "dir/" + queue.TrashName + "/op/a"})
		if !errors.Is(err, queue.ErrCannotMove) || kept != (queue.Kept{}) {
			t.Errorf("%s: %+v, %v", name, kept, err)
		}
	}
	wantTree(t, disk.root, map[string]string{})
}
