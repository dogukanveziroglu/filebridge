//go:build unix

package transfer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	system "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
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
			const rename = 18
			switch {
			case isDeaf.Load() && changeNothing(packet):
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

// changeNothing makes a request of SFTP to change a file one that changes nothing, and reports whether it was one. After the
// kind of the request there are an id, a path or the number of an open file with its length, and what shall change.
func changeNothing(packet []byte) bool {
	const setstat, fsetstat = 9, 10
	if ignoreMode(packet); packet[4] != setstat && packet[4] != fsetstat {
		return false
	}
	clear(packet[13+binary.BigEndian.Uint32(packet[9:]):][:4])
	return true
}

// ignoreMode lets a request for a new file ask for what every other one gets, if it brings a mode along.
func ignoreMode(packet []byte) {
	const open, hasMode = 3, 4 // SSH_FXP_OPEN, SSH_FILEXFER_ATTR_PERMISSIONS
	if at := len(packet) - 8; packet[4] == open && binary.BigEndian.Uint32(packet[at:]) == hasMode {
		binary.BigEndian.PutUint32(packet[at+4:], 0o666)
	}
}

// If no file has the name after all, the new one gets what every new file gets.
func TestReplaceNothing(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		for name, call := range map[string]func(s *scene) error{
			"Commit": func(s *scene) error { return s.files.Commit(t.Context(), s.u, s.r) },
			"Replace": func(s *scene) error {
				s.u.Replaces = false // as in an upload that the queue has read from its database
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
		changeNothing(packet)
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

// openFiles returns the files below a folder that others can open, by their numbers.
func openFiles(t testing.TB, root string) map[uint64]string {
	open := map[uint64]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || path == root {
			return nil // it has gone meanwhile
		}
		if isClosed := info.Mode()&0o077 == 0; isClosed && info.IsDir() {
			return filepath.SkipDir
		} else if !isClosed && info.Mode().IsRegular() {
			open[info.Sys().(*syscall.Stat_t).Ino] = path
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	return open
}

// Whoever opens a file goes on reading it, also when it is closed for others later. So the file that gets the new version was
// never open to anybody who cannot read the old one.
func TestUploadWasNeverOpen(t *testing.T) {
	t.Parallel()
	if newMode(t)&0o077 == 0 {
		t.Skip("new files are private here")
	}
	root := t.TempDir()
	var mu sync.Mutex
	seen := map[uint64]string{}
	look := func() {
		mu.Lock()
		defer mu.Unlock()
		maps.Copy(seen, openFiles(t, root))
	}
	to := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func([]byte) testssh.Fate {
		look()
		return testssh.Fate{}
	}})
	files, source, group := New(runtime), localDisk(t), otherGroup(t)
	source.write("a", theNew)
	for _, test := range []struct {
		mode    uint32 // of the old file, or 0 if there is none and a program has made the new one private
		inGroup bool
		temp    fs.FileMode
		isOpen  bool
	}{{0o600, false, 0o600, false}, {0o604, false, 0o604, true}, {0o640, true, 0o600, false}, {0o666, false, 0o600, true}, {0, false, 0o600, false}} {
		if test.inGroup && group < 0 {
			continue
		}
		name := fmt.Sprintf("%o/a", test.mode)
		to.write(name, theOld)
		old := filepath.Join(root, name)
		if err := errors.Join(os.Chmod(filepath.Dir(old), 0o755), os.Chmod(old, fs.FileMode(test.mode))); err != nil {
			t.Fatal(err)
		}
		if test.inGroup {
			if err := os.Chown(old, -1, group); err != nil {
				t.Fatal(err)
			}
		}
		u := newUpload(t, files, source.at("a"), to.at(name))
		u.Replaces = true
		want := map[string]string{"a": theOld}
		if test.mode == 0 {
			u.Mode = changes.NewMode(0o600, changes.ModeMade)
			delete(want, "a")
			if err := os.Remove(old); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := files.Upload(t.Context(), u, ignore); err != nil {
			t.Fatal(err)
		}
		look()
		info, err := os.Stat(filepath.Join(root, partial(u)))
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		_, wasOpen := seen[info.Sys().(*syscall.Stat_t).Ino]
		mu.Unlock()
		if info.Mode() != test.temp || wasOpen != test.isOpen {
			t.Errorf("%o: the temporary file has the mode %v, and was open: %v", test.mode, info.Mode(), wasOpen)
		}
		if mode := files.items[u.Item].newMode; uint32(mode) != newMode(t) {
			t.Errorf("%o: a new file gets %o, not %o", test.mode, newMode(t), mode)
		}
		want[path.Base(partial(u))] = theNew
		wantTree(t, filepath.Dir(old), want)
		if err := files.Discard(t.Context(), u); err != nil {
			t.Error(err)
		}
		delete(want, path.Base(partial(u)))
		wantTree(t, filepath.Dir(old), want)
	}
}

// The connection can be lost at any moment, and with it the engine. Then what is left is deleted, and the old file is untouched.
func TestUploadOfAPrivateFileIsCut(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", theNew)
	for _, fate := range []testssh.Fate{{Lost: true}, {Mute: true}} {
		for at, wasCut := int32(1), true; wasCut; at++ {
			root := t.TempDir()
			var requests atomic.Int32
			requests.Store(-1 << 20)
			to := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func([]byte) testssh.Fate {
				if requests.Add(1) == at {
					return fate
				}
				return testssh.Fate{}
			}})
			to.write(".a", theOld)
			u := newUpload(t, New(runtime), source.at("a"), to.at(".a"))
			u.Replaces = true
			requests.Store(0)
			_, err := New(runtime).Upload(t.Context(), u, ignore)
			if wasCut = requests.Load() >= at; !wasCut && err != nil {
				t.Fatal(err)
			}
			files := New(runtime)
			err = files.Discard(t.Context(), u)
			for try := 0; err != nil && try < 3; try++ { // as the queue does, because the first one can meet the lost connection
				err = files.Discard(t.Context(), u)
			}
			if err != nil {
				t.Errorf("%+v at request %d: %v", fate, at, err)
			}
			wantTree(t, root, map[string]string{".a": theOld})
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
				t.Errorf("%+v at request %d: %v, %v", fate, at, entries, err)
			}
		}
	}
}

// Somebody who can change the folder exchanges the temporary file for a link to a private file of the user, at any moment.
// That file stays private.
func TestReplaceDoesNotOpenAPrivateFile(t *testing.T) {
	t.Parallel()
	for at, wasReached := int32(1), true; wasReached; at++ {
		root := t.TempDir()
		precious := filepath.Join(t.TempDir(), "precious")
		if err := os.WriteFile(precious, []byte("P"), 0o600); err != nil {
			t.Fatal(err)
		}
		var requests atomic.Int32
		var change func()
		to := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func([]byte) testssh.Fate {
			if requests.Add(1) == at && change != nil {
				change()
			}
			return testssh.Fate{}
		}})
		s := newScene(t, to)
		if err := os.Chmod(s.onDisk("a.txt"), 0o666); err != nil {
			t.Fatal(err)
		}
		temp, isLinked := s.onDisk(s.temp()), false
		change = func() {
			if os.Remove(temp) == nil {
				isLinked = os.Symlink(precious, temp) == nil
			}
		}
		requests.Store(0)
		_, _ = s.files.Replace(t.Context(), s.u, s.r, s.old)
		wasReached = requests.Load() >= at
		if mode := modeOf(t, precious); mode != 0o600 {
			t.Errorf("exchanged at request %d (%v): the private file has the mode %o", at, isLinked, mode)
		}
		if at == 1 && !isLinked {
			t.Error("nothing was exchanged")
		}
	}
}

// Servers can know changes only with the name of a file, and not those of an open one.
func TestReplaceOnAServerThatChangesByName(t *testing.T) {
	t.Parallel()
	const fstat, fsetstat, extended = 8, 10, 200
	for name, unknown := range map[string][]byte{"no changes": {fsetstat}, "no questions": {fstat, fsetstat}} {
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			if bytes.IndexByte(unknown, packet[4]) >= 0 {
				packet[4] = extended
				copy(packet[13:], "none") // in place of the number of the open file: an extension that no server knows
			}
			return testssh.Fate{}
		}})
		s := newScene(t, to)
		if err := os.Chmod(s.onDisk("a.txt"), 0o640); err != nil {
			t.Fatal(err)
		}
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if s.wantReplaced(t, kept, err); kept.Warning != "" {
			t.Errorf("%s: %s", name, kept.Warning)
		}
		if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o640 {
			t.Errorf("%s: the new file has the mode %o", name, mode)
		}
	}
}

// A server that gives every new file to its owner alone is asked for no more, also if it refuses to change permissions.
func TestUploadToAServerWithPrivateFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var isArmed atomic.Bool
	var folders atomic.Int32
	to := trusted(t, testssh.Config{Dir: root, Program: openSSHWith(t, "umask 077"), OnRequest: func(packet []byte) testssh.Fate {
		const mkdir = 14
		if isArmed.Load() && packet[4] == mkdir {
			folders.Add(1)
		}
		changeNothing(packet)
		return testssh.Fate{}
	}})
	files, source := New(runtime), localDisk(t)
	source.write("a", theNew)
	to.write("a", theOld)
	if err := os.Chmod(filepath.Join(root, "a"), 0o600); err != nil {
		t.Fatal(err)
	}
	isArmed.Store(true)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	u.Replaces = true
	if _, err := files.Upload(t.Context(), u, ignore); err != nil || folders.Load() != 0 {
		t.Errorf("%d folders, %v", folders.Load(), err)
	}
}

// Without the bit that gives the group of a folder to its files, the file would have another group than a new one gets, and
// then it is not open for that group.
func TestUploadIntoAFolderForAGroup(t *testing.T) {
	t.Parallel()
	group := otherGroup(t)
	if group < 0 {
		t.Skip("the user has only one group")
	}
	for name, losesBit := range map[string]bool{"needs no other folder": false, "keeps the bit": false, "loses it": true} {
		root := t.TempDir()
		to := trusted(t, testssh.Config{Dir: root, Program: openSSHWith(t, "umask 022"), OnRequest: func(packet []byte) testssh.Fate {
			const setstat, bit = 9, 0o2000
			if name != "needs no other folder" {
				ignoreMode(packet)
			}
			if packet[4] == setstat && losesBit { // the mode is the last thing in it
				mode := packet[len(packet)-4:]
				binary.BigEndian.PutUint32(mode, binary.BigEndian.Uint32(mode)&^bit)
			}
			return testssh.Fate{}
		}})
		files, source := New(runtime), localDisk(t)
		source.write("a", theNew)
		to.write("a", theOld)
		if err := errors.Join(os.Chmod(filepath.Join(root, "a"), 0o600), os.Chown(root, -1, group), os.Chmod(root, 0o770|fs.ModeSetgid)); err != nil {
			t.Fatal(err)
		}
		u := newUpload(t, files, source.at("a"), to.at("a"))
		u.Replaces = true
		if _, err := files.Upload(t.Context(), u, ignore); err != nil {
			t.Fatal(err)
		}
		hasGroup := groupOf(t, filepath.Join(root, partial(u))) == group
		wantGroup := !losesBit || system.GOOS != "linux" // where every file has the group of its folder
		want := uint32(0o644)
		if !wantGroup {
			want = want&0o700 | want>>3&want&7*0o11
		}
		if mode := uint32(files.items[u.Item].newMode); hasGroup != wantGroup || mode != want {
			t.Errorf("%s: it has the group: %v; the mode for a new file is %o, want %o", name, hasGroup, mode, want)
		}
	}
}

// Some servers let nobody delete anything, and some refuse names that begin with a dot. A file there can still be replaced,
// because that needs only new files and new names.
func TestReplaceAPrivateFileOnAStrictServer(t *testing.T) {
	t.Parallel()
	const remove, mkdir, rmdir, extended = 13, 14, 15, 200
	var isStrict atomic.Bool
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		if kind := packet[4]; !isStrict.Load() || kind != remove && kind != rmdir && kind != mkdir {
			return testssh.Fate{}
		}
		if packet[4] == mkdir {
			if name := packet[13:][:binary.BigEndian.Uint32(packet[9:])]; bytes.HasPrefix(name[bytes.LastIndexByte(name, '/')+1:], []byte(".")) {
				t.Errorf("%s begins with a dot", name)
			}
			return testssh.Fate{}
		}
		packet[4] = extended // the path is the name of an extension then, and OpenSSH says that it does not know it
		return testssh.Fate{}
	}})
	s := newScene(t, to)
	if err := os.Chmod(s.onDisk("a.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.files.Discard(t.Context(), s.u); err != nil {
		t.Fatal(err)
	}
	isStrict.Store(true)
	s.u.Item += "b"
	var err error
	if s.r, err = s.files.Upload(t.Context(), s.u, ignore); err != nil {
		t.Fatal(err)
	}
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	if err != nil || kept.Old == nil || kept.Warning != "" {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld, "fb-" + s.u.Item + ".new.partial/fb-" + s.u.Item + ".open": ""})
	if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o600 {
		t.Errorf("the new file has the mode %o", mode)
	}
}

// A server can leave the mode and the owner out of its answer about an open file. That is still the same file.
func TestReplaceWithTwoAnswersAboutTheMode(t *testing.T) {
	t.Parallel()
	var temp atomic.Pointer[string]
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		const lstat, fstat, fsetstat = 7, 8, 10
		if name := temp.Load(); name != nil {
			switch packet[4] {
			case lstat:
				_ = os.Chmod(*name, 0o600)
			case fstat:
				_ = os.Chmod(*name, 0o400)
			case fsetstat:
				temp.Store(nil)
			}
		}
		return testssh.Fate{}
	}})
	s := newScene(t, to)
	if err := os.Chmod(s.onDisk("a.txt"), 0o640); err != nil {
		t.Fatal(err)
	}
	name := s.onDisk(s.temp())
	temp.Store(&name)
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	if err != nil || kept.Old == nil || kept.Warning != "" {
		t.Errorf("%+v, %v", kept, err)
	}
	if mode := modeOf(t, s.onDisk("a.txt")); mode != 0o640 {
		t.Errorf("the new file has the mode %o", mode)
	}
}

// withoutMode takes the owner and the mode out of an answer of SFTP that describes a file, as the protocol allows. One that
// describes a folder stays, because it would not be a folder without its mode.
func withoutMode(packet []byte) []byte {
	const attributes, size, owner, mode = 105, 1, 2, 4
	if packet[4] != attributes {
		return packet
	}
	has := binary.BigEndian.Uint32(packet[9:])
	begin := 13
	if has&size != 0 {
		begin += 8
	}
	end := begin
	if has&owner != 0 {
		end += 8
	}
	if has&mode != 0 {
		if binary.BigEndian.Uint32(packet[end:])&syscall.S_IFMT != syscall.S_IFREG {
			return packet
		}
		end += 4
	}
	short := append(bytes.Clone(packet[:begin]), packet[end:]...)
	binary.BigEndian.PutUint32(short, uint32(len(short)-4))
	binary.BigEndian.PutUint32(short[9:], has&^(owner|mode))
	return short
}

// A server can say less about a file than others. What it does not say is no reason to close the new file.
func TestReplaceWhereTheModeIsMissing(t *testing.T) {
	t.Parallel()
	const lstat, fstat = 7, 8
	for name, test := range map[string]struct {
		request byte
		want    uint32
		isTold  bool // that nobody knows who could use the old file
	}{"about an open file": {fstat, 0o640, false}, "about a name": {lstat, newMode(t), true}} {
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnAnswer: func(request byte, packet []byte) []byte {
			if request == test.request {
				return withoutMode(packet)
			}
			return packet
		}})
		source, files := localDisk(t), New(runtime)
		source.write("a", theNew)
		to.write("a", theOld)
		if err := os.Chmod(filepath.Join(to.root, "a"), 0o640); err != nil {
			t.Fatal(err)
		}
		folder, err := files.TrashFolder(t.Context(), to.at(""), "op1")
		if err != nil {
			t.Fatal(err)
		}
		u := newUpload(t, files, source.at("a"), to.at("a"))
		u.Replaces = true
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a"})
		if err != nil || kept.Old == nil || strings.HasPrefix(kept.Warning, "the server does not say who could use the old file") != test.isTold || !test.isTold && kept.Warning != "" {
			t.Errorf("%s: %+v, %v", name, kept, err)
		}
		if mode := modeOf(t, filepath.Join(to.root, "a")); mode != test.want {
			t.Errorf("%s: the new file has the mode %o, want %o", name, mode, test.want)
		}
	}
}

// Where new files are private, the copy needs nothing to become one. But it can have got the permissions of an old file, which then
// goes away without being replaced.
func TestReplaceNothingWhereNewFilesArePrivate(t *testing.T) {
	t.Parallel()
	const content = theNew + " and longer"
	for name, test := range map[string]struct {
		isBack   bool // the old file, as soon as the copy gets its own permissions again, and then the connection is lost
		isHidden bool // the server does not say which permissions the copy has
		want     os.FileMode
	}{
		"it is gone": {want: 0o600}, "it comes back when the connection is lost": {isBack: true, want: 0o644},
		"nobody knows what the copy had": {isHidden: true, want: 0o644},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			program := filepath.Join(t.TempDir(), "server")
			if err := os.WriteFile(program, []byte("#!/bin/sh\numask 077\nexec "+testssh.OpenSSH(t)+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			old, place := filepath.Join(root, "a"), "" // where the old file is, and where it is to go
			var refuses, breaks atomic.Bool
			to := trusted(t, testssh.Config{Dir: root, Program: program, OnRequest: func(packet []byte) testssh.Fate {
				const setstat, fsetstat = 9, 10
				if packet[4] != setstat && packet[4] != fsetstat || !breaks.Swap(false) {
					return testssh.Fate{}
				}
				if err := os.Rename(old+" of before", old); err != nil {
					t.Error(err)
				}
				return testssh.Fate{Mute: true}
			}, OnAnswer: func(_ byte, packet []byte) []byte {
				const status, attributes, denied = 101, 105, 3
				if packet[4] == attributes && test.isHidden && binary.BigEndian.Uint64(packet[13:]) == uint64(len(content)) {
					return withoutMode(packet)
				}
				if packet[4] != status || !refuses.Load() || os.Rename(place, old) != nil {
					return packet
				}
				// The server has just moved it, and now it is back, as if that had been refused.
				refused := bytes.Clone(packet)
				binary.BigEndian.PutUint32(refused[9:], denied)
				return refused
			}})
			source, files := localDisk(t), New(runtime)
			source.write("a", content)
			to.write("a", theOld)
			if err := os.Chmod(old, 0o644); err != nil {
				t.Fatal(err)
			}
			folder, err := files.TrashFolder(t.Context(), to.at(""), "op1")
			if err != nil {
				t.Fatal(err)
			}
			u := newUpload(t, files, source.at("a"), to.at("a"))
			u.Replaces = true
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			place = filepath.Join(root, filepath.FromSlash(folder), "a")
			refuses.Store(true)
			if kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a"}); err == nil {
				t.Fatalf("%+v", kept)
			}
			if mode := modeOf(t, filepath.Join(root, partial(u))); mode != 0o644 {
				t.Errorf("the copy has the mode %o, so this test proves nothing", mode)
			}
			refuses.Store(false)
			if err := os.Rename(old, old+" of before"); err != nil {
				t.Fatal(err)
			}
			breaks.Store(test.isBack)
			kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a"})
			if err != nil || (kept.Old != nil) != test.isBack || kept.Warning != "" || breaks.Load() {
				t.Errorf("%+v, %v", kept, err)
			}
			if mode := os.FileMode(modeOf(t, old)); mode != test.want {
				t.Errorf("the new file has the mode %o, want %o", mode, test.want)
			}
		})
	}
}

// If the old file goes in the last moment, nothing is replaced, and there is nothing to say about its permissions.
func TestReplaceNothingWhereTheModeIsMissing(t *testing.T) {
	t.Parallel()
	for name, isRestarted := range map[string]bool{"one engine": false, "a new engine": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const lstat = 7
			var old atomic.Pointer[string] // the file that goes as soon as the server has described it
			to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnAnswer: func(request byte, packet []byte) []byte {
				if request != lstat {
					return packet
				}
				short := withoutMode(packet)
				if name := old.Load(); name != nil && len(short) < len(packet) && binary.BigEndian.Uint64(packet[13:]) == uint64(len(theOld)) {
					old.Store(nil)
					if err := os.Remove(*name); err != nil {
						t.Error(err)
					}
				}
				return short
			}})
			source, files := localDisk(t), New(runtime)
			source.write("a", theNew+" and longer")
			to.write("a", theOld)
			folder, err := files.TrashFolder(t.Context(), to.at(""), "op1")
			if err != nil {
				t.Fatal(err)
			}
			u := newUpload(t, files, source.at("a"), to.at("a"))
			u.Replaces = true
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			if isRestarted {
				// Nobody waits any more for what the engine before could have sent.
				files = New(runtime)
				files.heard[to.id] = time.Now().Add(-time.Hour)
				if err := os.Chmod(filepath.Join(to.root, partial(u)), 0o644); err != nil { // or nobody would know what a new file gets there
					t.Fatal(err)
				}
			}
			file := filepath.Join(to.root, "a")
			old.Store(&file)
			kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a"})
			if err != nil || kept.Old != nil || kept.Warning != "" {
				t.Errorf("%+v, %v", kept, err)
			}
			if old.Load() != nil {
				t.Error("the old file has not gone")
			}
			to.wantFile(t, "a", theNew+" and longer")
		})
	}
}

// Another account can put a link in the place of the folder that a cut upload leaves. What it leads to belongs to the user.
func TestDiscardFollowsNoLink(t *testing.T) {
	t.Parallel()
	to, files := openSSH(t, nil), New(runtime)
	source := localDisk(t)
	source.write("a", theNew)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	precious, begin := t.TempDir(), "fb-"+u.Item
	want := map[string]string{"new": "N", "open": "O", begin + ".new": "1", begin + ".open": "2"}
	for name, text := range want {
		if err := os.WriteFile(filepath.Join(precious, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(precious, filepath.Join(to.root, begin+".new.partial")); err != nil {
		t.Fatal(err)
	}
	if err := files.Discard(t.Context(), u); err != nil {
		t.Error(err)
	}
	wantTree(t, precious, want)
}
