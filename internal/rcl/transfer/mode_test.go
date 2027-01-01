//go:build unix

package transfer

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What a program has made private is never open to others at the server, also not while it arrives. It gets the permissions that the program
// has said, whether it takes the place of another file or not, and also after a restart of the engine.
func TestUploadWithAMode(t *testing.T) {
	usual := fs.FileMode(newMode(t))
	withRights(t, func(t *testing.T, to *target) {
		source := localDisk(t)
		source.write("a", text(3<<20))
		for name, test := range map[string]struct {
			mode      *changes.Mode
			old, want fs.FileMode // old is 0 if no file has the name
			isOpen    bool        // whether everybody may read it anyway
		}{
			"made private":           {changes.NewMode(0o600, changes.ModeMade), 0, 0o600, false},
			"made to start":          {changes.NewMode(0o755, changes.ModeMade), 0, usual | usual&0o444>>2, true},
			"set private":            {changes.NewMode(0o600, changes.ModeSet), 0, 0o600, false},
			"set for the group":      {changes.NewMode(0o640, changes.ModeSet), 0, 0o640, false},
			"set to open":            {changes.NewMode(0o664, changes.ModeSet), 0, 0o664, true},
			"private before":         {changes.NewMode(0o600, changes.ModeBase), 0, 0o600, false},
			"made private, over":     {changes.NewMode(0o600, changes.ModeMade), 0o644, 0o600, false},
			"set private, over":      {changes.NewMode(0o600, changes.ModeSet), 0o666, 0o600, false},
			"set to open, over":      {changes.NewMode(0o644, changes.ModeSet), 0o600, 0o644, true},
			"private before, opened": {changes.NewMode(0o600, changes.ModeBase), 0o644, 0o644, true},
		} {
			for _, isRestarted := range []bool{false, true} {
				if isRestarted && name == "made to start" && usual&0o077 != 0 {
					continue
				}
				files := New(runtime)
				path := filepath.Join(to.root, name)
				if test.old != 0 {
					to.write(name, theOld)
					if err := os.Chmod(path, test.old); err != nil {
						t.Fatal(err)
					}
				}
				u := newUpload(t, files, source.at("a"), to.at(name))
				u.Replaces, u.Mode = true, test.mode
				look := func(when string) {
					if info, err := os.Stat(filepath.Join(to.root, partial(u))); err == nil && !test.isOpen && info.Mode()&^test.want&0o077 != 0 {
						t.Errorf("%s: %s, the temporary file has the mode %v", name, when, info.Mode())
					}
				}
				r, err := files.Upload(t.Context(), u, func(queue.Progress) { look("while it arrives") })
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				look("at the end")
				if isRestarted {
					files = New(runtime)
					files.heard[to.id] = files.heard[to.id].Add(-goesOnFor) // as if nothing of the last engine could still be on its way
				}
				if test.old == 0 {
					err = files.Commit(t.Context(), u, r)
				} else {
					folder, folderErr := files.TrashFolder(t.Context(), to.at(""), "op")
					if folderErr != nil {
						t.Fatal(folderErr)
					}
					_, err = files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/" + name + map[bool]string{true: " 2"}[isRestarted]})
				}
				if err != nil {
					t.Errorf("%s, restarted %v: %v", name, isRestarted, err)
				} else if mode := fs.FileMode(modeOf(t, path)); mode != test.want {
					t.Errorf("%s, restarted %v: the file has the mode %o, want %o", name, isRestarted, mode, test.want)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// A copy that has to go to another name can be for fewer people than the one before.
func TestCommitWithAnotherMode(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		files, source := New(runtime), localDisk(t)
		source.write("a", theNew)
		u := newUpload(t, files, source.at("a"), to.at("a"))
		u.Replaces = true
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		to.write("a", theirText)
		wantExists(t, files.Commit(t.Context(), u, r))
		u.Target.Path, u.Mode = "a (conflict)", changes.NewMode(0o600, changes.ModeBase)
		if err := files.Commit(t.Context(), u, r); err != nil {
			t.Fatal(err)
		}
		if mode := modeOf(t, filepath.Join(to.root, "a (conflict)")); mode != 0o600 {
			t.Errorf("the copy has the mode %o", mode)
		}
	})
}

// A server that says yes and changes nothing keeps no permissions, and nobody can expect any there. If it refuses, others could read what
// must be private, so that does not go there. Everything else does.
func TestPrivateFileOnAServerWithoutRights(t *testing.T) {
	t.Parallel()
	if newMode(t)&0o077 == 0 {
		t.Skip("new files are private here")
	}
	for name, isRefusing := range map[string]bool{"says yes": false, "refuses": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ofModes sync.Map // the ids of the requests about permissions
			to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				const setstat, fsetstat, permissions = 9, 10, 4
				ignoreMode(packet)
				if kind := packet[4]; kind == setstat || kind == fsetstat {
					if flags := packet[13+binary.BigEndian.Uint32(packet[9:]):]; flags[3]&permissions != 0 {
						ofModes.Store([4]byte(packet[5:9]), true)
						changeNothing(packet)
					}
				}
				return testssh.Fate{}
			}, OnAnswer: func(_ byte, packet []byte) []byte {
				const denied = 3
				if _, isOfModes := ofModes.LoadAndDelete([4]byte(packet[5:9])); isOfModes && isRefusing {
					packet[12] = denied
				}
				return packet
			}})
			files, source := New(runtime), localDisk(t)
			source.write("a", theNew)
			usual := newMode(t)
			for _, test := range []struct {
				name         string
				mode         *changes.Mode
				old, isShut  bool
				isMadeByThem fs.FileMode // what the server gives the copy by itself, or 0
			}{
				{name: "private", mode: changes.NewMode(0o600, changes.ModeMade), isShut: true},
				{name: "private, over", mode: changes.NewMode(0o600, changes.ModeMade), old: true, isShut: true},
				{name: "to start", mode: changes.NewMode(0o755, changes.ModeMade)},
				{name: "less than the server gives", mode: changes.NewMode(0o644, changes.ModeSet), isMadeByThem: 0o666},
				{name: "less than the old one", mode: changes.NewMode(0o444, changes.ModeSet), old: true, isMadeByThem: 0o666},
			} {
				path := filepath.Join(to.root, test.name)
				if test.old {
					to.write(test.name, theOld)
					if err := os.Chmod(path, max(test.isMadeByThem, fs.FileMode(usual))); err != nil {
						t.Fatal(err)
					}
				}
				u := newUpload(t, files, source.at("a"), to.at(test.name))
				u.Replaces, u.Mode = true, test.mode
				r, err := files.Upload(t.Context(), u, ignore)
				if err == nil && test.isMadeByThem != 0 {
					err = os.Chmod(filepath.Join(to.root, partial(u)), test.isMadeByThem)
				}
				if err == nil && !test.old {
					err = files.Commit(t.Context(), u, r)
				} else if err == nil {
					folder, folderErr := files.TrashFolder(t.Context(), to.at(""), "op")
					if folderErr != nil {
						t.Fatal(folderErr)
					}
					_, err = files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/" + test.name})
				}
				text, _ := os.ReadFile(path)
				if isGone := test.isShut && isRefusing; !isGone && (err != nil || string(text) != theNew) {
					t.Errorf("%s: %q, %v", test.name, text, err)
				} else if isGone {
					wantCode(t, err, wire.CodeRemoteDenied)
					if string(text) == theNew {
						t.Errorf("%s: others can read it", test.name)
					}
					if err := files.Discard(t.Context(), u); err != nil {
						t.Error(err)
					}
				}
			}
			to.write("there", theOld)
			if err := os.Chmod(filepath.Join(to.root, "there"), fs.FileMode(usual)); err != nil {
				t.Fatal(err)
			}
			if _, err := files.SetMode(t.Context(), to.at("there"), *changes.NewMode(0o600, changes.ModeSet)); isRefusing {
				wantCode(t, err, wire.CodeRemoteDenied)
			} else if !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("to close a file: %v", err)
			}
			if now, err := files.SetMode(t.Context(), to.at("there"), *changes.NewMode(0o755, changes.ModeSet)); isRefusing && (err != nil || uint32(now) != usual) {
				t.Errorf("to let others start a file: %o, %v", now, err)
			}
		})
	}
}

// The owner of something can always change its permissions, also if he may not read it himself.
func TestSetModeOfWhatNobodyMayRead(t *testing.T) {
	t.Parallel()
	to, files := localDisk(t), New(runtime)
	to.write("docs/a", theOld)
	link(t, to.root, "link", "docs/a")
	file, folder := filepath.Join(to.root, "docs/a"), filepath.Join(to.root, "docs")
	for _, shut := range []fs.FileMode{0o200, 0} {
		if err := errors.Join(os.Chmod(file, shut), syscall.Chmod(folder, 0o2100)); err != nil {
			t.Fatal(err)
		}
		_, throughLink := files.SetMode(t.Context(), to.at("link"), *changes.NewMode(0o644, changes.ModeSet))
		wantCode(t, throughLink, wire.CodeRemoteDenied)
		if is := modeOf(t, file); is != uint32(shut) {
			t.Errorf("through a link, a file with the mode %o has got %o", shut, is)
		}
		now, err := files.SetMode(t.Context(), to.at("docs/a"), *changes.NewMode(0o640, changes.ModeSet))
		if is := modeOf(t, file); err != nil || now != 0o640 || is != 0o640 {
			t.Errorf("a file with the mode %o: %o, %v, and it has %o", shut, now, err, is)
		}
		now, err = files.SetMode(t.Context(), to.at("docs"), *changes.NewMode(0o750, changes.ModeSet))
		if is := modeOf(t, folder); err != nil || now != 0o750 || is != 0o2750 {
			t.Errorf("a folder that nobody may list: %o, %v, and it has %o", now, err, is)
		}
	}
}

// Somebody at the server puts a link in the place of a folder right before its permissions change. What the link leads to stays closed.
func TestSetModeOfAFolderThatBecomesALink(t *testing.T) {
	t.Parallel()
	const lstat = 7
	var folder atomic.Pointer[string]
	var mu sync.Mutex
	looks := 0
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		mu.Lock()
		defer mu.Unlock()
		path := folder.Load()
		if path == nil || packet[4] != lstat || !strings.HasSuffix(string(packet), "/docs") {
			return testssh.Fate{}
		}
		if looks++; looks == 2 { // after the first look
			if err := errors.Join(os.Remove(*path), os.Symlink("keys", *path)); err != nil {
				t.Error(err)
			}
		}
		return testssh.Fate{}
	}})
	to.write("keys/id", theOld)
	keys, docs := filepath.Join(to.root, "keys"), filepath.Join(to.root, "docs")
	if err := errors.Join(os.Mkdir(docs, 0o700), os.Chmod(keys, 0o700)); err != nil {
		t.Fatal(err)
	}
	folder.Store(&docs)
	_, err := New(runtime).SetMode(t.Context(), to.at("docs"), *changes.NewMode(0o755, changes.ModeSet))
	if info, statErr := os.Lstat(docs); statErr != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the folder is no link (%v), so this proves nothing", statErr)
	}
	if mode := modeOf(t, keys); err == nil || mode != 0o700 {
		t.Errorf("another folder has the mode %o now: %v", mode, err)
	}
}

// A server can leave the permissions out. Then nobody knows them, whoever asks: in a list, by the name, or for an open file.
func TestModeThatNobodyKnows(t *testing.T) {
	t.Parallel()
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnAnswer: func(_ byte, packet []byte) []byte { return withoutMode(packet) }})
	to.write("a", theOld)
	files := New(runtime)
	looked, err := files.Look(t.Context(), to.at("a"))
	if err != nil {
		t.Fatal(err)
	}
	stream, opened, err := files.Open(t.Context(), to.at("a"), looked, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if looked.Mode != 0 || opened.Mode != 0 {
		t.Errorf("a look says %o, and the open file %o", looked.Mode, opened.Mode)
	}
}

// Lists say who can use something, and a program can change it: exactly, and never through a link.
func TestSetMode(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("docs/a", theOld)
		to.write("real", theOld)
		link(t, to.root, "link", "real")
		folder, file := filepath.Join(to.root, "docs"), filepath.Join(to.root, "docs/a")
		if err := errors.Join(syscall.Chmod(folder, 0o2755), os.Chmod(file, 0o644), os.Chmod(filepath.Join(to.root, "real"), 0o600)); err != nil {
			t.Fatal(err)
		}
		listed := func(path string) uint32 {
			t.Helper()
			l, err := files.List(t.Context(), to.at(folderOf(path)))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range l.Entries {
				if e.Path == path {
					return e.Mode
				}
			}
			t.Errorf("%q is not in its list", path)
			return 0
		}
		if a, b := listed("docs"), listed("docs/a"); a != 0o755 || b != 0o644 {
			t.Errorf("the lists say %o and %o", a, b)
		}
		set := func(path string, bits fs.FileMode, from changes.ModeFrom) error {
			now, err := files.SetMode(t.Context(), to.at(path), *changes.NewMode(bits, from))
			if err == nil && uint32(now) != modeOf(t, filepath.Join(to.root, path))&0o777 {
				t.Errorf("%s has %o now, it says", path, now)
			}
			return err
		}
		for _, bits := range []fs.FileMode{0o600, 0o755, 0o644} {
			if err := errors.Join(set("docs", bits|0o700, changes.ModeSet), set("docs/a", bits, changes.ModeSet)); err != nil {
				t.Error(err)
			}
			if a, b := modeOf(t, folder), modeOf(t, file); a != uint32(bits)|0o2700 || b != uint32(bits) || listed("docs/a") != b {
				t.Errorf("set to %o, they have %o and %o, and the list says %o", bits, a, b, listed("docs/a"))
			}
		}
		if err := set("docs", 0o750, changes.ModeMade); err != nil || modeOf(t, folder) != 0o2750 {
			t.Errorf("made with 750, it has %o: %v", modeOf(t, folder), err)
		}
		if e, err := files.Look(t.Context(), to.at("docs/a")); err != nil || e.Mode != 0o644 {
			t.Errorf("a look says %+v, %v", e, err)
		}
		// What nobody may use is not the same as what nobody knows anything about.
		if err := errors.Join(syscall.Chmod(file, 0), os.Mkdir(filepath.Join(to.root, "shut"), 0)); err != nil {
			t.Fatal(err)
		}
		e, err := files.Look(t.Context(), to.at("docs/a"))
		if a, b := listed("docs/a"), listed("shut"); err != nil || a != 0o600 || b != 0o700 || e.Mode != 0o600 {
			t.Errorf("for a mode of 0, the lists say %o and %o, and a look %o (%v)", a, b, e.Mode, err)
		}
		wantCode(t, set("nothing", 0o600, changes.ModeSet), wire.CodePathNotFound)
		wantCode(t, set("link", 0o644, changes.ModeSet), wire.CodeRemoteDenied)
		if mode := modeOf(t, filepath.Join(to.root, "real")); mode != 0o600 {
			t.Errorf("through a link, a private file was opened: %o", mode)
		}
	})
	t.Run("without rights", func(t *testing.T) {
		t.Parallel()
		if _, err := New(runtime).SetMode(context.WithoutCancel(t.Context()), memory(t).at("a"), *changes.NewMode(0o600, changes.ModeSet)); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("got %v", err)
		}
	})
}
