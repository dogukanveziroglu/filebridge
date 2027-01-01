//go:build unix

package transfer

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/hash"
	"golang.org/x/crypto/ssh"
)

// outside is a folder of the user that nothing of an upload has to do with.
type outside struct{ root string }

// notYours is as long as the new file, so that no size tells them apart.
var notYours = strings.Repeat("P", len(theNew))

func newOutside(t testing.TB) outside {
	t.Helper()
	o := outside{t.TempDir()}
	o.fill(t)
	return o
}

func (o outside) fill(t testing.TB) {
	t.Helper()
	then, soon := time.Date(2023, 4, 5, 6, 7, 8, 0, time.UTC), time.Now().Add(time.Hour)
	for _, err := range []error{
		os.MkdirAll(o.root, 0o700), os.WriteFile(o.at("file"), []byte(notYours), 0o640), os.Chmod(o.at("file"), 0o640), os.Chtimes(o.at("file"), then, then),
		os.WriteFile(o.at("young"), []byte(notYours), 0o640), os.Chmod(o.at("young"), 0o640), os.Chtimes(o.at("young"), soon, soon),
		os.Mkdir(o.at("folder"), 0o750), os.Chmod(o.at("folder"), 0o750), os.Chtimes(o.at("folder"), then, then),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (o outside) at(name string) string { return filepath.Join(o.root, name) }

// state is everything that must stay.
func (o outside) state(t testing.TB) map[string]string {
	t.Helper()
	all := tree(t, o.root)
	for name := range all {
		info, err := os.Lstat(o.at(name))
		if err != nil {
			t.Fatal(err)
		}
		all[name] += fmt.Sprint(" ", info.Mode(), info.ModTime().UTC())
	}
	return all
}

// swaps are what somebody else can give the name of a new file to.
var swaps = map[string]func(o outside, name string) error{
	"a link to a file":        func(o outside, name string) error { return os.Symlink(o.at("file"), name) },
	"a link to a folder":      func(o outside, name string) error { return os.Symlink(o.at("folder"), name) },
	"a link to nothing":       func(o outside, name string) error { return os.Symlink(o.at("none"), name) },
	"a second name of a file": func(o outside, name string) error { return os.Link(o.at("file"), name) },
	"a name of a young file":  func(o outside, name string) error { return os.Link(o.at("young"), name) },
	"another file":            func(_ outside, name string) error { return os.WriteFile(name, []byte(theirText), 0o600) },
	"a folder":                func(_ outside, name string) error { return os.Mkdir(name, 0o700) },
}

// swap gives the name of a new file to something else, if the file is there.
func swap(t testing.TB, what string, o outside, name string) bool {
	if os.Rename(name, name+" of before") != nil {
		return false
	}
	if err := swaps[what](o, name); err != nil {
		t.Error(err)
	}
	return true
}

// Another account that may write into the folder gives the name of a new file to something else, before any request of an upload, and
// of what comes after it. What that leads to stays as it is, and so does the old version, if the upload replaces one.
func TestUploadWritesOnlyIntoItsFile(t *testing.T) {
	t.Parallel()
	const closing, fstat, setstat, fsetstat, extended = 4, 8, 9, 10, 200
	for server, change := range map[string]func(root string, packet []byte){
		"openssh":  func(string, []byte) {},
		"new name": func(string, []byte) {}, // the upload replaces nothing
		"late time": func(root string, packet []byte) {
			if packet[4] == closing {
				files, _ := filepath.Glob(filepath.Join(root, "*", "fb-*.partial"))
				for _, name := range files {
					if info, err := os.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(theNew)) && info.Sys().(*syscall.Stat_t).Nlink == 1 {
						_ = os.Chtimes(name, time.Time{}, time.Now())
					}
				}
			}
		},
		// A new file gets its permissions when it is complete, whatever comes with the request.
		"late permissions": func(root string, packet []byte) {
			if packet[4] == closing {
				files, _ := filepath.Glob(filepath.Join(root, "*", "fb-*.partial"))
				for _, name := range files {
					if info, err := os.Lstat(name); err == nil && info.Mode().IsRegular() && info.Mode().Perm() != 0o640 {
						_ = os.Chmod(name, 0o600)
					}
				}
			}
			ignoreMode(packet)
		},
		"changes only by name": func(_ string, packet []byte) {
			if packet[4] == fstat || packet[4] == fsetstat {
				packet[4] = extended
				copy(packet[13:], "none")
			}
		},
	} {
		for what := range swaps {
			t.Run(server+"/"+what, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				var requests atomic.Int32
				var before atomic.Pointer[func(n int32, packet []byte)]
				to := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
					if do := before.Load(); do != nil {
						(*do)(requests.Add(1), packet)
					}
					change(root, packet)
					return testssh.Fate{}
				}})
				source := localDisk(t)
				source.write("a.txt", theNew)
				then := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
				if err := os.Chtimes(filepath.Join(source.root, "a.txt"), then, then); err != nil {
					t.Fatal(err)
				}
				target, done := "a.txt", 0
				if server == "new name" {
					target = "b.txt"
				}
				for at, wasReached := int32(1), true; wasReached; at++ {
					s := &scene{to: to, folder: fmt.Sprintf("docs%d", at), files: New(runtime)}
					s.putOld(t, "a.txt")
					if err := os.Chmod(s.onDisk("a.txt"), 0o600); err != nil {
						t.Fatal(err)
					}
					trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
					if err != nil {
						t.Fatal(err)
					}
					s.old = queue.Old{Place: trash + "/a.txt"}
					s.u = newUpload(t, s.files, source.at("a.txt"), to.at(s.folder+"/"+target))
					s.u.Replaces = target == "a.txt"
					other := newOutside(t)
					want, isExchanged, isByName := other.state(t), false, false
					do := func(n int32, packet []byte) {
						if n == at {
							isExchanged = swap(t, what, other, s.onDisk(s.temp()))
							isByName = packet[4] == setstat // no look can show it any more, see section 11 of the design
						}
					}
					requests.Store(0)
					before.Store(&do)
					s.r, err = s.files.Upload(t.Context(), s.u, ignore)
					if err == nil && s.u.Replaces {
						_, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
					} else if err == nil {
						err = s.files.Commit(t.Context(), s.u, s.r)
					}
					before.Store(nil)
					wasReached = requests.Load() >= at
					if isExchanged {
						done++
					} else if err != nil {
						t.Errorf("request %d: %v", at, err)
					}
					if got := other.state(t); !maps.Equal(got, want) && !isByName {
						t.Errorf("exchanged at request %d: outside is\n%q\nwant\n%q\n%v", at, got, want, err)
					}
					hasOld := false
					for _, name := range []string{"a.txt", s.place()} {
						content, _ := os.ReadFile(s.onDisk(name))
						hasOld = hasOld || string(content) == theOld
					}
					if !hasOld {
						t.Errorf("exchanged at request %d: the old version is gone: %v", at, err)
					}
					if content, readErr := os.ReadFile(s.onDisk(target)); err == nil && string(content) != theNew {
						t.Errorf("exchanged at request %d: %q, %v counts as the new version", at, content, readErr)
					}
				}
				if done < 5 {
					t.Errorf("only %d moments were tried", done)
				}
			})
		}
	}
}

// A server that does not know how to make only a new file gets the copies all the same, but not those that replace a file.
func TestUploadWhereNoFileIsExclusive(t *testing.T) {
	t.Parallel()
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		const open, exclusive, extended = 3, 0x20, 200
		if packet[4] == open {
			if flags := packet[13+binary.BigEndian.Uint32(packet[9:]):]; binary.BigEndian.Uint32(flags)&exclusive != 0 {
				packet[4] = extended
			}
		}
		return testssh.Fate{}
	}})
	files, source := New(runtime), localDisk(t)
	source.write("a", theNew)
	copyTo(t, files, source.at("a"), to.at("new"))
	to.wantFile(t, "new", theNew)
	u := newUpload(t, files, source.at("a"), to.at("new"))
	u.Replaces = true
	if _, err := files.Upload(t.Context(), u, ignore); err == nil {
		t.Error("nobody knows whose file has the new version")
	}

	// Somebody puts something in its place all the same. The file that it leads to does not lose its content.
	other := newOutside(t)
	want := other.state(t)
	u = queue.Upload{Item: "mark", Target: to.at("")}
	u.Target.Path = partial(u)
	if err := os.Symlink(other.at("file"), filepath.Join(to.root, u.Target.Path)); err != nil {
		t.Fatal(err)
	}
	if err := withBackend(t, to.id, func(b *rcl.Backend) error {
		_, _, err := b.PutNew(t.Context(), rcl.NewFile{Name: u.Target.Path, Content: strings.NewReader(theNew), Size: int64(len(theNew))})
		return err
	}); !errors.Is(err, os.ErrExist) {
		t.Errorf("got error %v", err)
	}
	if got := other.state(t); !maps.Equal(got, want) {
		t.Errorf("outside is\n%q\nwant\n%q", got, want)
	}
}

// Servers differ in when and how they set the time and the permissions of a file. The copy has its content, the time of its source and
// no more readers than the old version in any case, also with only one connection to the server.
func TestReplaceOnServersWithHabits(t *testing.T) {
	t.Parallel()
	const closing, write, fstat, fsetstat, extended = 4, 6, 8, 10, 200
	var isWritten atomic.Bool
	then := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
	for name, change := range map[string]func(temp string, packet []byte){
		"none": func(string, []byte) {},
		"sets the time after the last part": func(temp string, packet []byte) { // of a source that was changed a moment before
			if packet[4] == write {
				isWritten.Store(true)
			} else if packet[4] == closing && isWritten.Swap(false) {
				_ = os.Chtimes(temp, time.Time{}, then.Add(time.Second))
			}
		},
		"sets the permissions at the end": func(temp string, packet []byte) {
			if packet[4] == closing {
				_ = os.Chmod(temp, 0o600)
			}
			if packet[4] == fsetstat && binary.BigEndian.Uint32(packet[13+binary.BigEndian.Uint32(packet[9:]):]) == 4 {
				changeNothing(packet)
			}
		},
		"changes only by name": func(_ string, packet []byte) {
			if packet[4] == fstat || packet[4] == fsetstat {
				packet[4] = extended
				copy(packet[13:], "none")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var temp atomic.Pointer[string]
			to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				if name := temp.Load(); name != nil {
					change(*name, packet)
				}
				return testssh.Fate{}
			}})
			source, files := localDisk(t), New(runtime)
			for _, size := range []int{0, 5, 100, 300_000} {
				content := text(size)
				source.write("a", content)
				to.write("a", theOld)
				if err := errors.Join(os.Chtimes(filepath.Join(source.root, "a"), then, then), os.Chmod(filepath.Join(to.root, "a"), 0o600)); err != nil {
					t.Fatal(err)
				}
				u := newUpload(t, files, source.at("a"), to.at("a"))
				u.Replaces = true
				name := filepath.Join(to.root, partial(u))
				temp.Store(&name)
				if _, err := files.Upload(t.Context(), u, ignore); err != nil {
					t.Fatalf("%d bytes: %v", size, err)
				}
				temp.Store(nil)
				to.wantFile(t, partial(u), content)
				if info, err := os.Lstat(name); err != nil || !info.ModTime().Equal(then) || info.Mode() != 0o600 {
					t.Errorf("%d bytes: the time is %v and the mode %v, %v", size, info.ModTime().UTC(), info.Mode(), err)
				}
			}
		})
	}
}

// A server refuses to set the time of an open file, in any words, or says yes and does nothing. The copy gets it by its name.
func TestUploadWhereNoOpenFileGetsATime(t *testing.T) {
	t.Parallel()
	const fsetstat, status = 10, 101
	source, files := localDisk(t), New(runtime)
	then := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
	for _, answer := range []uint32{0, 2, 3, 4, 5, 8} {
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			if packet[4] == fsetstat {
				changeNothing(packet)
			}
			return testssh.Fate{}
		}, OnAnswer: func(request byte, packet []byte) []byte {
			if request == fsetstat && packet[4] == status {
				binary.BigEndian.PutUint32(packet[9:], answer)
			}
			return packet
		}})
		for _, size := range []int{0, 5, 100_000} {
			for _, replaces := range []bool{false, true} {
				name, content := fmt.Sprint(size, replaces), text(size)
				source.write(name, content)
				if err := os.Chtimes(filepath.Join(source.root, name), then, then); err != nil {
					t.Fatal(err)
				}
				u := newUpload(t, files, source.at(name), to.at(name))
				if u.Replaces = replaces; replaces {
					to.write(name, theOld)
					if err := os.Chmod(filepath.Join(to.root, name), 0o666); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := files.Upload(t.Context(), u, ignore); err != nil {
					t.Errorf("answer %d, %s: %v", answer, name, err)
					continue
				}
				to.wantFile(t, partial(u), content)
				if info, err := os.Lstat(filepath.Join(to.root, partial(u))); err != nil || !info.ModTime().Equal(then) {
					t.Errorf("answer %d, %s: %v, %v", answer, name, info, err)
				}
			}
		}
	}
}

// Another account gives the temporary name to a private file in the same folder, but only while the engine looks at the name, and
// once more after the proof. The file stays private, and does not count as the copy.
func TestOnlyTheProvenFileCounts(t *testing.T) {
	t.Parallel()
	const open, read, write, fstat, stat = 3, 5, 6, 8, 17
	for _, replaces := range []bool{true, false} {
		for _, isOld := range []bool{false, true} { // the first proof
			t.Run(fmt.Sprint(replaces, "/", isOld), func(t *testing.T) {
				t.Parallel()
				var before atomic.Pointer[func(kind byte)]
				to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
					if do := before.Load(); do != nil {
						(*do)(packet[4])
					}
					return testssh.Fate{}
				}})
				source := localDisk(t)
				source.write("a.txt", theNew)
				s := &scene{to: to, folder: "docs", files: New(runtime)}
				s.putOld(t, "a.txt")
				trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
				if err != nil {
					t.Fatal(err)
				}
				s.old = queue.Old{Place: trash + "/a.txt"}
				target := "a.txt"
				if !replaces {
					target = "b.txt"
				}
				s.u = newUpload(t, s.files, source.at("a.txt"), to.at("docs/"+target))
				s.u.Replaces = replaces
				s.write("private", notYours)
				then := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
				if err := errors.Join(os.Chmod(s.onDisk("private"), 0o600), os.Chtimes(s.onDisk("private"), then, then), os.Chmod(s.onDisk("a.txt"), 0o644)); err != nil {
					t.Fatal(err)
				}
				exchange := func() {
					temp, private, other := s.onDisk(s.temp()), s.onDisk("private"), s.onDisk("other")
					if err := errors.Join(os.Rename(temp, other), os.Rename(private, temp), os.Rename(other, private)); err != nil {
						t.Error(err)
					}
				}
				// Each of them is the request before which the names are exchanged, after the last one.
				var next []byte
				do := func(kind byte) {
					if len(next) > 0 && kind == next[0] {
						if next = next[1:]; kind != write {
							exchange()
						}
					}
				}
				call := func(kinds []byte, fn func() error) error {
					next = kinds
					before.Store(&do)
					defer before.Store(nil)
					return fn()
				}
				upload := func() (err error) {
					s.r, err = s.files.Upload(t.Context(), s.u, ignore)
					return err
				}
				finish := func() (err error) {
					if replaces {
						_, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
						return err
					}
					return s.files.Commit(t.Context(), s.u, s.r)
				}
				if isOld {
					err = upload()
					age(s.files, s.u)
				} else if err = call([]byte{write, stat, open}, upload); err == nil {
					exchange()
				}
				if err != nil || len(next) > 0 {
					t.Fatalf("%v, %v", err, next)
				}
				if isOld {
					// STAT sees the private file, OPEN gets the copy. FSTAT of that handle shows the different time even
					// after another exchange. The background reader of rclone need not have sent a READ yet.
					err = call([]byte{stat, open, fstat}, finish)
					if len(next) > 0 || wire.CodeOf(err) != wire.CodeRemoteError || !strings.HasSuffix(err.Error(), errNotSame(partial(s.u)).Error()) {
						t.Fatalf("the open file differs from the one by name: %v, requests left %v", err, next)
					}
					to.wantFile(t, partial(s.u), notYours)
					// Now both STAT and OPEN see the private file. Put the copy back under the temporary name when the
					// server reads from the open handle. Only the bytes prove that this is the wrong file.
					err = call([]byte{read}, finish)
					if !errors.Is(err, queue.ErrDamaged) {
						t.Errorf("other bytes in the open file: %v", err)
					}
					to.wantFile(t, partial(s.u), theNew)
					to.wantFile(t, s.folder+"/private", notYours)
					to.wantFile(t, s.folder+"/a.txt", theOld)
					if !replaces {
						to.wantNone(t, s.u.Target.Path)
					}
				} else {
					err = finish()
				}
				if len(next) > 0 {
					t.Errorf("there was no request %v", next)
				}
				content, _ := os.ReadFile(s.onDisk(target))
				if err == nil && string(content) != theNew {
					t.Errorf("%q counts as the new version", content)
				}
				entries, err := os.ReadDir(s.onDisk(""))
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					content, _ := os.ReadFile(s.onDisk(entry.Name()))
					if info, err := entry.Info(); string(content) == notYours && (err != nil || info.Mode().Perm() != 0o600) {
						t.Errorf("the private file is %v, %v", info, err)
					}
				}
			})
		}
	}
}

// Another file that has the temporary name does not count as the copy, also if it has the same size, and on this computer also if it
// has the same time.
func TestCommitOfAnotherFile(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		_, isOnDisk := withBackend(t, to.id, func(b *rcl.Backend) fs.Fs { return b.Fs }).(*local.Fs)
		for _, isOld := range []bool{false, true} {
			for _, hasTime := range []bool{false, true} {
				if hasTime && !isOnDisk {
					continue // nobody can ask the server for more
				}
				files, source := New(runtime), localDisk(t)
				source.write("a", theNew)
				u := newUpload(t, files, source.at("a"), to.at(fmt.Sprintf("b%d", number.Add(1))))
				r, err := files.Upload(t.Context(), u, ignore)
				if err != nil {
					t.Fatal(err)
				}
				name := filepath.Join(to.root, partial(u))
				if isOld {
					age(files, u)
					if err := withBackend(t, to.id, func(b *rcl.Backend) error {
						o, err := lookAt(t.Context(), b, partial(u))
						if err == nil {
							err = files.items[u.Item].prove(t.Context(), b, o, content{size: r.Size, sums: map[hash.Type]string{proof: r.SHA256}})
						}
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
				made, err := os.Lstat(name)
				if err == nil {
					err = os.Rename(name, name+".before")
				}
				if err == nil {
					err = os.WriteFile(name, []byte(notYours), 0o600)
				}
				then := made.ModTime()
				if !hasTime {
					then = then.Add(-time.Hour)
				}
				if err := errors.Join(err, os.Chtimes(name, then, then)); err != nil {
					t.Fatal(err)
				}
				if err := files.Commit(t.Context(), u, r); wire.CodeOf(err) != wire.CodeChanged {
					t.Errorf("proven again: %v, the same time: %v: %v", isOld, hasTime, err)
				}
			}
		}
	})
}

// With this option, rclone shows when the permissions of a file have changed last.
func TestReplaceOnADiskWithOtherTimes(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"mtime", "atime", "btime", "ctime"} {
		root := t.TempDir()
		to := onDisk(t, connect(t, "local", root, map[string]string{"time_type": option}), root)
		s, source := &scene{to: to, folder: "docs", files: New(runtime)}, localDisk(t)
		s.putOld(t, "a.txt")
		source.write("a.txt", theNew)
		then := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
		if err := errors.Join(os.Chmod(s.onDisk("a.txt"), 0o640), os.Chtimes(filepath.Join(source.root, "a.txt"), then, then)); err != nil {
			t.Fatal(err)
		}
		trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
		if err != nil {
			t.Fatal(err)
		}
		s.old, s.u = queue.Old{Place: trash + "/a.txt"}, newUpload(t, s.files, source.at("a.txt"), to.at("docs/a.txt"))
		s.u.Replaces = true
		if s.r, err = s.files.Upload(t.Context(), s.u, ignore); err != nil {
			t.Fatal(err)
		}
		if _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != nil {
			t.Errorf("%s: %v", option, err)
		}
		to.wantFile(t, "docs/a.txt", theNew)
	}
}

// Nobody ever writes into a pipe that has got the name of the copy.
func TestNobodyWaitsForAPipe(t *testing.T) {
	t.Parallel()
	to, files, source := localDisk(t), New(runtime), localDisk(t)
	source.write("a", theNew)
	u := newUpload(t, files, source.at("a"), to.at("b"))
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(to.root, partial(u))
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = withBackend(t, to.id, func(b *rcl.Backend) error {
			o, err := lookAt(t.Context(), b, partial(u))
			if err := errors.Join(err, os.Remove(name), syscall.Mkfifo(name, 0o600)); err != nil {
				t.Error(err)
				return nil
			}
			if _, err := verify(t.Context(), b, o, content{size: r.Size, sums: map[hash.Type]string{proof: r.SHA256}}); err == nil {
				t.Error("a pipe counts as the copy")
			}
			if err := b.Flush(partial(u)); err == nil {
				t.Error("a pipe is flushed")
			}
			return nil
		})
	}()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Error("somebody waits")
		for range 2 {
			if pipe, err := os.OpenFile(name, os.O_RDWR, 0); err == nil { // lets them go on
				defer func() { _ = pipe.Close() }()
			}
		}
	}
}

// Some servers do not say how large a file is before they send it.
func TestPutNewWithoutASize(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		then := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
		for _, size := range []int{0, 5, 300_000} {
			name, content := fmt.Sprint(size), text(size)
			if err := withBackend(t, to.id, func(b *rcl.Backend) error {
				_, _, err := b.PutNew(t.Context(), rcl.NewFile{Name: name, Content: strings.NewReader(content), Size: -1, Time: then})
				return err
			}); err != nil {
				t.Errorf("%d bytes: %v", size, err)
			}
			to.wantFile(t, name, content)
			if info, err := os.Lstat(filepath.Join(to.root, name)); err != nil || !info.ModTime().Equal(then) {
				t.Errorf("%d bytes: %v, %v", size, info, err)
			}
		}
	})
}

// openSSHWith returns the server of OpenSSH as a program that does something else first, such as "umask 022".
func openSSHWith(t testing.TB, command string) string {
	t.Helper()
	program, text := filepath.Join(t.TempDir(), "server"), "#!/bin/sh\n"+command+"\nexec '"+testssh.OpenSSH(t)+"'\n"
	syscall.ForkLock.RLock() // or a program that another test starts now has the file open for a moment, and nobody can start it
	err := os.WriteFile(program, []byte(text), 0o700)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

// stranger is another account on the computer of a server. It looks at everything there all the time, opens what the permissions allow it to
// open, and can read that for ever.
type stranger struct {
	root     string
	isMember bool // of the group that all files have

	mu     sync.Mutex
	opened []*os.File
}

func (s *stranger) look(t testing.TB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reads, enters := os.FileMode(0o004), os.FileMode(0o001)
	if s.isMember {
		reads, enters = 0o044, 0o011
	}
	_ = filepath.WalkDir(s.root, func(name string, _ iofs.DirEntry, _ error) error {
		info, err := os.Lstat(name)
		switch {
		case err != nil: // it has gone meanwhile
			return nil
		case info.IsDir() && name != s.root && info.Mode()&enters == 0:
			return filepath.SkipDir
		case !info.Mode().IsRegular() || info.Mode()&reads == 0:
			return nil
		}
		for _, file := range s.opened {
			if has, err := file.Stat(); err == nil && os.SameFile(has, info) {
				return nil
			}
		}
		if file, err := os.Open(name); err == nil {
			s.opened = append(s.opened, file)
			t.Cleanup(func() { _ = file.Close() })
		}
		return nil
	})
}

// hasRead reports whether something with this text in it was ever open for the stranger.
func (s *stranger) hasRead(t testing.TB, content string) bool {
	t.Helper()
	s.look(t)
	for _, file := range s.opened {
		found, err := io.ReadAll(io.NewSectionReader(file, 0, 1<<30))
		if err != nil {
			t.Error(err)
		}
		if strings.Contains(string(found), content) {
			return true
		}
	}
	return false
}

// putVersion writes the next version of the file old, which has these permissions, and returns what PutNew says about its mode.
func putVersion(t testing.TB, to *target, name, content string, size int64, old os.FileMode) (mode os.FileMode, err error) {
	t.Helper()
	if err := os.Chmod(filepath.Join(to.root, "old"), old); err != nil {
		t.Fatal(err)
	}
	return putFile(t, to, rcl.NewFile{Name: name, Content: strings.NewReader(content), Size: size, Time: time.Now(), Replaces: "old"})
}

func putFile(t testing.TB, to *target, n rcl.NewFile) (mode os.FileMode, err error) {
	t.Helper()
	err = withBackend(t, to.id, func(b *rcl.Backend) (err error) {
		_, mode, err = b.PutNew(t.Context(), n)
		return err
	})
	return mode, err
}

// Nobody who cannot read the old version can read the new one while it arrives, and neither can anybody whom a program has shut out of a new
// file. OpenSSH gives a file the mode that comes with the request. Other servers ignore that, give a file its permissions only when it is
// complete, do not show it before, or change nothing about it.
func TestNewVersionIsNotOpenForOthers(t *testing.T) {
	const open, closing, lstat, fstat, fsetstat, mkdir, rename, extended = 3, 4, 7, 8, 10, 14, 18, 200
	content := text(3000)
	for name, habits := range map[string]struct {
		ignoresMode, isHidden, staysPut bool
		gets                            os.FileMode // what every new file has when it is complete
	}{
		"openssh":                  {gets: 0o644},
		"no mode with the request": {ignoresMode: true, gets: 0o644}, "late permissions": {ignoresMode: true, gets: 0o640},
		"shows it late": {ignoresMode: true, isHidden: true, gets: 0o640}, "takes the mode, and shows it late": {isHidden: true, gets: 0o644},
		"changes nothing that is open": {ignoresMode: true, staysPut: true, gets: 0o644},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			var isComplete, hasFolder atomic.Bool
			var strangers atomic.Pointer[[2]*stranger]
			to := trusted(t, testssh.Config{Dir: root, Program: openSSHWith(t, "umask 022"), OnRequest: func(packet []byte) testssh.Fate {
				if now := strangers.Load(); now != nil && (isComplete.Load() || !habits.isHidden) { // nobody can open what the server does not show
					now[0].look(t)
					now[1].look(t)
				}
				isNew := bytes.Contains(packet, []byte("new")) && !isComplete.Load()
				switch packet[4] {
				case open:
					if isComplete.Store(false); habits.ignoresMode {
						ignoreMode(packet)
					}
				case closing:
					found, _ := filepath.Glob(filepath.Join(root, "new*"))
					inside, _ := filepath.Glob(filepath.Join(root, "new*.new*", "*.new"))
					for _, name := range append(found, inside...) {
						if info, err := os.Lstat(name); err == nil && info.Mode().IsRegular() && habits.ignoresMode && info.Mode().Perm() == 0o644 {
							_ = os.Chmod(name, habits.gets)
						}
					}
					isComplete.Store(true)
				case fstat, lstat:
					if habits.isHidden && (packet[4] == fstat || isNew && !bytes.HasSuffix(packet, []byte(".new"))) {
						packet[4] = lstat
						copy(packet[13:], "/gone")
						binary.BigEndian.PutUint32(packet[9:], min(5, binary.BigEndian.Uint32(packet[9:])))
					}
				case mkdir:
					hasFolder.Store(true)
				}
				if habits.staysPut && (packet[4] == fsetstat || packet[4] == rename && !isComplete.Load()) {
					packet[4] = extended
					copy(packet[13:], "none")
				}
				return testssh.Fate{}
			}})
			to.write("old", theOld)
			for i := range 24 {
				size, isKnown, old, isOfProgram := []int{0, 5, 3000}[i%3], i%2 == 0, []os.FileMode{0o640, 0o600}[i/6%2], i >= 12
				// The group can read the old version with 0640, and the others cannot read any.
				strangers.Store(&[2]*stranger{{root: root}, {root: root, isMember: old == 0o600}})
				name, said := fmt.Sprintf("new %d %v beside %v", size, isKnown, old), int64(-1)
				if isKnown {
					said = int64(size)
				}
				var mode os.FileMode
				var err error
				if isOfProgram {
					mode, err = putFile(t, to, rcl.NewFile{Name: name, Content: strings.NewReader(content[:size]), Size: said, Time: time.Now(), Shuts: 0o077 &^ old})
				} else {
					mode, err = putVersion(t, to, name, content[:size], said, old)
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
				to.wantFile(t, name, content[:size])
				for _, one := range strangers.Load() {
					if size > 0 && one.hasRead(t, content[:size]) {
						t.Errorf("%s: somebody else has read it", name)
					}
				}
				// It has what every new file gets there, or that is known.
				info, err := os.Lstat(filepath.Join(root, name))
				if err != nil || info.Mode()&^old != 0 || (info.Mode() == habits.gets) != (mode == 0) || mode != 0 && mode != habits.gets {
					t.Errorf("%s: %v, %v, and a new file gets %v", name, info, err, mode)
				}
				if err := os.Remove(filepath.Join(root, name)); err != nil { // the next stranger may read this one
					t.Error(err)
				}
			}
			if hasFolder.Load() != habits.ignoresMode {
				t.Errorf("a folder for the file: %v", hasFolder.Load())
			}
		})
	}
}

// Another account that may write into the folder can put something else in the place of any name there, between any two requests. It must not
// read the new version of a file that it cannot read, nor say what that gets.
func TestStrangerReadsNoNewVersion(t *testing.T) {
	t.Parallel()
	content := text(3000)
	put := func(mode os.FileMode) func(name string) error {
		return func(name string) error { return errors.Join(os.WriteFile(name, nil, 0o600), os.Chmod(name, mode)) }
	}
	folder := func(name string) error { return errors.Join(os.Mkdir(name, 0o700), os.Chmod(name, 0o777)) }
	for what, theirs := range map[string]struct {
		name string
		put  func(name string) error
	}{
		"a file for nobody else": {"new", put(0o600)}, "a file for everybody": {"new", put(0o777)}, "a folder": {"new", folder},
		"their folder": {"new.new", folder},
	} {
		for _, isForLong := range []bool{false, true} {
			t.Run(fmt.Sprint(what, "/", isForLong), func(t *testing.T) {
				t.Parallel()
				for at, isOver := int32(1), false; !isOver; at++ {
					root := t.TempDir()
					one, name := &stranger{root: root, isMember: true}, filepath.Join(root, theirs.name)
					var n atomic.Int32
					to := trusted(t, testssh.Config{Dir: root, Program: openSSHWith(t, "umask 022"), OnRequest: func([]byte) testssh.Fate {
						one.look(t)
						switch now := n.Add(1); {
						case now == at:
							_ = os.Rename(name, name+" of the user")
							if err := theirs.put(name); err != nil {
								t.Error(err)
							}
						case now == at+1 && !isForLong:
							if err := os.RemoveAll(name); err != nil {
								t.Error(err)
							}
							_ = os.Rename(name+" of the user", name)
						}
						one.look(t)
						return testssh.Fate{}
					}})
					to.write("old", theOld)
					mode, err := putVersion(t, to, "new", content, int64(len(content)), 0o600)
					if one.hasRead(t, content) {
						t.Errorf("at request %d: the stranger has read it, and the result is %v", at, err)
					}
					if mode&^0o644 != 0 {
						t.Errorf("at request %d: every new file gets %v", at, mode)
					}
					isOver = n.Load() < at
				}
			})
		}
	}
}

// ProFTPD can show an upload only when it is complete, and gives an open file no other name then. It can also ignore the mode that comes
// with a new file.
func TestReplaceOnProFTPDOverSFTP(t *testing.T) {
	for name, settings := range map[string][]string{
		"default": nil, "shows it late": {"HiddenStores on"}, "ignores the mode": {"SFTPOptions IgnoreSFTPUploadPerms"},
		"both": {"HiddenStores on", "SFTPOptions IgnoreSFTPUploadPerms"}, "only for the group": {"HiddenStores on", "Umask 027"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to := proSFTP(t, settings...)
			for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
				s := prepared(t, to, mode)
				err := s.upload(t)
				if err == nil {
					err = s.finish(t)
				}
				if err != nil {
					t.Errorf("%v: %v", mode, err)
				}
				s.wantNew(t, mode)
			}
		})
	}
}

// A copy within a server that allows one connection needs that for both files.
func TestReplaceWithOneConnection(t *testing.T) {
	t.Parallel()
	key, root := testssh.NewKey(t, ssh.KeyAlgoED25519), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), HostKeys: []ssh.Signer{key}})
	if err := connections.Trust(store.TrustedKey{Address: server.Addr(), Type: key.PublicKey().Type(), Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal())}); err != nil {
		t.Fatal(err)
	}
	options := server.Options()
	options["pass"], options["connections"] = obscure.MustObscure(options["pass"]), "1"
	to, files := onDisk(t, connect(t, "sftp", root, options), root), New(runtime)
	content := text(3 << 20)
	to.write("new", content)
	to.write("a", theOld)
	if err := os.Chmod(filepath.Join(root, "a"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, to.at("new"), to.at("a"))
	u.Replaces = true
	if _, err := files.Upload(t.Context(), u, ignore); err != nil {
		t.Fatal(err)
	}
	to.wantFile(t, partial(u), content)
	if open := server.OpenConnections(); open != 1 {
		t.Errorf("%d connections are open", open)
	}
}

// The same on this computer, while the content arrives.
func TestUploadToDiskWritesOnlyIntoItsFile(t *testing.T) {
	t.Parallel()
	content := text(2 << 20)
	for what := range swaps {
		for _, replaces := range []bool{false, true} {
			t.Run(fmt.Sprint(what, "/", replaces), func(t *testing.T) {
				t.Parallel()
				to, other := localDisk(t), newOutside(t)
				want := other.state(t)
				var once sync.Once
				var temp atomic.Pointer[string]
				source, server := sftpServer(t, testssh.Config{OnRead: func(_ string, offset int64) error {
					if name := temp.Load(); name != nil && offset >= 3<<19 {
						once.Do(func() {
							for start := time.Now(); time.Since(start) < 20*time.Second; time.Sleep(time.Millisecond) {
								if info, err := os.Lstat(*name); err == nil && info.Size() > 0 {
									break
								}
							}
							if !swap(t, what, other, *name) {
								t.Error("nothing was exchanged")
							}
						})
					}
					return nil
				}})
				server.WriteFile("/a", content)
				to.write("a", theOld)
				files, target := New(runtime), "b"
				if replaces {
					target = "a"
				}
				u := newUpload(t, files, source.at("a"), to.at(target))
				u.Replaces = replaces
				name := filepath.Join(to.root, partial(u))
				temp.Store(&name)
				if _, err := files.Upload(t.Context(), u, ignore); err == nil {
					t.Error("the upload counts as done")
				}
				if got := other.state(t); !maps.Equal(got, want) {
					t.Errorf("outside is\n%q\nwant\n%q", got, want)
				}
				to.wantFile(t, "a", theOld)
				// It is not the file of the upload, so that must not take it away either.
				if _, err := os.Lstat(name); err != nil {
					t.Errorf("what somebody else has put there is gone: %v", err)
				}
			})
		}
	}
}

// A marker can be written once more under its name, which others have seen by then.
func TestMarkWritesOnlyIntoItsFile(t *testing.T) {
	everyDisk(t, func(t *testing.T, to *target) {
		hides := withBackend(t, to.id, func(b *rcl.Backend) bool { return b.Any(isWebDAV) })
		for what := range swaps {
			if what == "a link to nothing" && hides {
				continue // the server does not say that it is there, and nothing of the user can be lost
			}
			files, other := New(runtime), outside{filepath.Join(to.root, fmt.Sprintf("private%d", number.Add(1)))} // a server leads no link out of it
			other.fill(t)
			want := other.state(t)
			u := queue.Upload{Item: fmt.Sprintf("m%d", number.Add(1)), Target: to.at("")}
			u.Target.Path = partial(u)
			if err := files.Mark(t.Context(), u); err != nil {
				t.Fatal(err)
			}
			if !swap(t, what, other, filepath.Join(to.root, u.Target.Path)) {
				t.Fatal("nothing was exchanged")
			}
			err := files.Mark(t.Context(), u)
			if got := other.state(t); !maps.Equal(got, want) {
				t.Errorf("%s: outside is\n%q\nwant\n%q\n%v", what, got, want, err)
			}
		}
		// Nobody has exchanged it.
		files, u := New(runtime), queue.Upload{Item: "again", Target: to.at("")}
		u.Target.Path = partial(u)
		for range 2 {
			if err := files.Mark(t.Context(), u); err != nil {
				t.Error(err)
			}
		}
		to.wantFile(t, u.Target.Path, markText)
	})
}

// A server that lets nobody delete anything keeps a good marker, also if it does not keep its time.
func TestMarkAgainOnAStrictServer(t *testing.T) {
	t.Parallel()
	const setstat, fsetstat, remove, rmdir, extended = 9, 10, 13, 15, 200
	for want, keepsTimes := range map[time.Duration]bool{time.Second: true, 0: false} {
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			switch kind := packet[4]; {
			case kind == remove || kind == rmdir:
				packet[4] = extended
			case !keepsTimes && (kind == setstat || kind == fsetstat):
				changeNothing(packet)
			}
			return testssh.Fate{}
		}})
		files, u := New(runtime), queue.Upload{Item: "strict", Target: to.at("")}
		u.Target.Path = partial(u)
		for range 2 {
			if err := files.Mark(t.Context(), u); err != nil {
				t.Errorf("keeps times: %v: %v", keepsTimes, err)
			}
		}
		if step, err := files.TimeStep(t.Context(), u); err != nil || step != want {
			t.Errorf("the step is %v, want %v; %v", step, want, err)
		}
	}
}

// Somebody changes a good marker right after the engine has read it, on a server that keeps no times and lets nobody delete anything.
func TestMarkerThatSomebodyChanges(t *testing.T) {
	t.Parallel()
	const remove, extended = 13, 200
	theirs := strings.Repeat("x", len(markText))
	for what, change := range map[string]func(name string) error{
		"is something else": func(name string) error { return os.WriteFile(name, []byte(theirs), 0o600) },
		"is gone":           os.Remove,
	} {
		var marker atomic.Pointer[string]
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			if packet[4] == remove {
				packet[4] = extended
				if name := marker.Swap(nil); name != nil {
					if err := change(*name); err != nil {
						t.Error(err)
					}
				}
			}
			changeNothing(packet)
			return testssh.Fate{}
		}})
		files, u := New(runtime), queue.Upload{Item: "changed", Target: to.at("")}
		u.Target.Path = partial(u)
		if err := files.Mark(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(to.root, u.Target.Path)
		marker.Store(&name)
		err := files.Mark(t.Context(), u)
		switch what {
		case "is something else":
			if err == nil {
				t.Error("something else counts as a marker")
			}
			to.wantFile(t, u.Target.Path, theirs)
		case "is gone":
			if err != nil {
				t.Error(err)
			}
			to.wantFile(t, u.Target.Path, markText)
		}
	}
}

// The engine has ended between the two renames, and a private file has got the temporary name. It stays private: only what is proven
// gets the permissions of the old file.
func TestReplaceAfterARestartOpensNoOtherFile(t *testing.T) {
	withRights(t, func(t *testing.T, to *target) {
		for _, size := range []int{5, readsSoon + 1} { // a large one is not read at once
			source := localDisk(t)
			source.write("a.txt", text(size))
			s := &scene{to: to, folder: fmt.Sprintf("docs%d", number.Add(1)), files: New(runtime)}
			s.putOld(t, "a.txt")
			trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
			if err != nil {
				t.Fatal(err)
			}
			s.old = queue.Old{Place: trash + "/a.txt"}
			s.u = newUpload(t, s.files, source.at("a.txt"), to.at(s.folder+"/a.txt"))
			s.u.Replaces = true
			if s.r, err = s.files.Upload(t.Context(), s.u, ignore); err != nil {
				t.Fatal(err)
			}
			temp := s.onDisk(s.temp())
			if err := errors.Join(os.Chmod(s.onDisk("a.txt"), 0o644), os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())),
				os.Rename(temp, temp+".before"), os.WriteFile(temp, nil, 0o600), os.Truncate(temp, int64(size))); err != nil {
				t.Fatal(err)
			}
			s.restart()
			_, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
			if errors.Is(err, queue.ErrAtWork) { // what the engine before this one has sent could still happen
				s.wait()
				_, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
			}
			if !errors.Is(err, queue.ErrDamaged) {
				t.Errorf("%d bytes: %v", size, err)
			}
			if info, err := os.Lstat(temp); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%d bytes: the private file is %v, %v", size, info, err)
			}
			to.wantFile(t, s.folder+"/a.txt", theOld)
		}
	})
}
