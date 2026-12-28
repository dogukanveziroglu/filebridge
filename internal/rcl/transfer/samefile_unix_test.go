//go:build unix

package transfer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe" // for sameFile

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// sameFile is what the engine asks whether two looks at the local disk have shown the same file. A test that changes it cannot run
// beside others.
//
//go:linkname sameFile github.com/dogukanveziroglu/filebridge/internal/rcl.sameFile
var sameFile func(a, b os.FileInfo) bool

func withSameFile(t *testing.T, is bool) {
	before := sameFile
	sameFile = func(_, _ os.FileInfo) bool { return is }
	t.Cleanup(func() { sameFile = before })
}

// prepared makes everything ready for a copy that replaces "a.txt", which has this mode, or for one with a new name if that is 0.
func prepared(t testing.TB, to *target, mode os.FileMode) *scene {
	t.Helper()
	source := localDisk(t)
	source.write("a.txt", theNew)
	then := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
	s := &scene{to: to, folder: fmt.Sprintf("docs%d", number.Add(1)), files: New(runtime)}
	s.putOld(t, "a.txt")
	trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
	if err := errors.Join(err, os.Chtimes(filepath.Join(source.root, "a.txt"), then, then)); err != nil {
		t.Fatal(err)
	}
	s.old = queue.Old{Place: trash + "/a.txt"}
	name := "b.txt"
	if mode != 0 {
		name = "a.txt"
		if err := os.Chmod(s.onDisk(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	s.u = newUpload(t, s.files, source.at("a.txt"), to.at(s.folder+"/"+name))
	s.u.Replaces = mode != 0
	return s
}

func (s *scene) upload(t testing.TB) (err error) {
	s.r, err = s.files.Upload(t.Context(), s.u, ignore)
	return err
}

// finish gives the copy its final name.
func (s *scene) finish(t testing.TB) error {
	if !s.u.Replaces {
		return s.files.Commit(t.Context(), s.u, s.r)
	}
	_, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	return err
}

func (s *scene) wantNew(t testing.TB, mode os.FileMode) {
	t.Helper()
	name := s.u.Target.Path
	s.to.wantFile(t, name, theNew)
	if info, err := os.Lstat(filepath.Join(s.to.root, name)); err != nil || mode != 0 && info.Mode() != mode {
		t.Errorf("%s: %v, %v; want the mode %v", name, info, err, mode)
	}
}

// Some disks, such as many of FUSE, show another number for the same file at each look. Everything is copied there all the same.
func TestCopyToADiskThatNumbersFilesAnew(t *testing.T) {
	withSameFile(t, false)
	to := localDisk(t)
	for _, mode := range []os.FileMode{0, 0o644, 0o640, 0o600} {
		for _, step := range []string{"", "proven again", "restart", "between the renames", "old one gone"} {
			t.Run(fmt.Sprint(mode, "/", step), func(t *testing.T) {
				if mode == 0 && (step == "between the renames" || step == "old one gone") {
					t.Skip("nothing is replaced")
				}
				s, want := prepared(t, to, mode), mode
				if err := s.upload(t); err != nil {
					t.Fatal(err)
				}
				var err error
				switch step {
				case "proven again":
					age(s.files, s.u)
				case "restart":
					s.restart()
				case "between the renames":
					err = os.Rename(s.onDisk("a.txt"), s.onDisk(s.place()))
					s.restart()
				case "old one gone":
					err = os.Remove(s.onDisk("a.txt"))
					want = 0 // that of a new file
				}
				if err := errors.Join(err, s.finish(t)); err != nil {
					t.Error(err)
				}
				s.wantNew(t, want)
			})
		}
	}
	files, u := New(runtime), queue.Upload{Item: "anew", Target: to.at("")}
	u.Target.Path = partial(u)
	for range 2 {
		if err := files.Mark(t.Context(), u); err != nil {
			t.Error(err)
		}
	}
	if step, err := files.TimeStep(t.Context(), u); err != nil || step == 0 {
		t.Errorf("the step is %v, %v", step, err)
	}

	// Another file with the same size and the same time is still another one.
	s := prepared(t, to, 0o644)
	if err := s.upload(t); err != nil {
		t.Fatal(err)
	}
	exchangeAlike(t, s)
	if err := s.finish(t); !errors.Is(err, queue.ErrDamaged) {
		t.Errorf("another file: %v", err)
	}
	s.to.wantFile(t, s.folder+"/a.txt", theOld)
	if info, err := os.Lstat(s.onDisk(s.temp())); err != nil || info.Mode() != 0o600 {
		t.Errorf("the private file is %v, %v", info, err)
	}
}

// exchangeAlike gives the temporary name to a private file with the same size and the same time.
func exchangeAlike(t testing.TB, s *scene) {
	t.Helper()
	temp := s.onDisk(s.temp())
	info, err := os.Lstat(temp)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Rename(temp, temp+".before"), os.WriteFile(temp, []byte(notYours), 0o600), os.Chtimes(temp, info.ModTime(), info.ModTime())); err != nil {
		t.Fatal(err)
	}
}

// Many disks give a new file the number of one that was deleted a moment ago. It does not count as the copy.
func TestANumberThatIsUsedAgain(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("the system has nothing else that tells them apart")
	}
	withSameFile(t, true)
	to := localDisk(t)
	for _, mode := range []os.FileMode{0, 0o644} {
		s := prepared(t, to, mode)
		if err := s.upload(t); err != nil {
			t.Fatal(err)
		}
		exchangeAlike(t, s)
		if err := s.finish(t); err == nil {
			t.Errorf("replaces %v: another file counts as the copy", s.u.Replaces)
		}
		if mode != 0 {
			to.wantFile(t, s.folder+"/a.txt", theOld)
			if info, err := os.Lstat(s.onDisk(s.temp())); err != nil || info.Mode() != 0o600 {
				t.Errorf("the private file is %v, %v", info, err)
			}
		}
	}
}

// A server refuses to describe an open file, or to change it, in any words, or leaves out the time. It gets all copies and markers all
// the same.
func TestCopyWhereOpenFilesAreRefused(t *testing.T) {
	t.Parallel()
	const fstat, fsetstat, status, attrs = 8, 10, 101, 105
	for kind, name := range map[byte]string{fstat: "fstat", fsetstat: "fsetstat"} {
		for _, answer := range []uint32{0, 2, 3, 4, 5, 8} {
			if answer == 0 && kind != fstat {
				continue // see TestUploadWhereNoOpenFileGetsATime
			}
			t.Run(fmt.Sprint(name, "/", answer), func(t *testing.T) {
				t.Parallel()
				to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
					if packet[4] == kind && answer != 0 {
						binary.BigEndian.PutUint32(packet[13:], 1<<30) // no file has this handle
					}
					return testssh.Fate{}
				}, OnAnswer: func(request byte, packet []byte) []byte {
					if request == kind && packet[4] == status {
						binary.BigEndian.PutUint32(packet[9:], answer)
					} else if request == kind && packet[4] == attrs {
						clear(packet[37:41]) // the time, which the library shows like this if it is missing
					}
					return packet
				}})
				for _, mode := range []os.FileMode{0, 0o644, 0o600} {
					for _, isOld := range []bool{false, true} {
						s := prepared(t, to, mode)
						err := s.upload(t)
						if err == nil && isOld {
							age(s.files, s.u)
						}
						if err == nil {
							err = s.finish(t)
						}
						if err != nil {
							t.Errorf("mode %v: %v", mode, err)
							continue
						}
						s.wantNew(t, mode)
					}
				}
				files, u := New(runtime), queue.Upload{Item: "refused", Target: to.at("")}
				u.Target.Path = partial(u)
				for range 2 {
					if err := files.Mark(t.Context(), u); err != nil {
						t.Error(err)
					}
				}
				if step, err := files.TimeStep(t.Context(), u); err != nil || step != time.Second {
					t.Errorf("the step is %v, %v", step, err)
				}
			})
		}
	}
}

// Somebody else has given the name of the copy to a file of their own, with the same content and another time. The server refuses to
// change that, and nothing is sent for the name, which could lead to a file of the user by then.
func TestTheFileOfSomebodyElseGetsNoTime(t *testing.T) {
	t.Parallel()
	const closing, lstat, fstat, setstat, fsetstat, status, attrs = 4, 7, 8, 9, 10, 101, 105
	var isClosed atomic.Bool
	var temp atomic.Pointer[string]
	var byName atomic.Int32
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		switch packet[4] {
		case closing:
			if name := temp.Load(); name != nil && !isClosed.Swap(true) {
				if err := os.Chtimes(*name, time.Time{}, time.Now()); err != nil {
					t.Error(err)
				}
			}
		case setstat:
			byName.Add(1)
		case fsetstat:
			if isClosed.Load() {
				binary.BigEndian.PutUint32(packet[13:], 1<<30)
			}
		}
		return testssh.Fate{}
	}, OnAnswer: func(request byte, packet []byte) []byte {
		switch {
		case request == fsetstat && packet[4] == status && isClosed.Load():
			binary.BigEndian.PutUint32(packet[9:], 3) // permission denied
		case (request == lstat || request == fstat) && packet[4] == attrs && isClosed.Load():
			binary.BigEndian.PutUint32(packet[21:], 4242) // the owner
		}
		return packet
	}})
	s := prepared(t, to, 0)
	name := s.onDisk(s.temp())
	temp.Store(&name)
	if err := s.upload(t); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Errorf("got error %v", err)
	}
	if n := byName.Load(); n > 0 {
		t.Errorf("%d changes were sent for the name", n)
	}
}

// Somebody takes the new file away for one request, right after its end, and brings it back. If the engine cannot know it again, the
// upload fails, and no other file counts as the copy.
func TestUploadOfAFileThatIsGoneForAMoment(t *testing.T) {
	t.Parallel()
	const closing, lstat = 4, 7
	for _, mode := range []os.FileMode{0, 0o644} {
		var step atomic.Int32
		var temp atomic.Pointer[string]
		to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			name := temp.Load()
			if name == nil {
				return testssh.Fate{}
			}
			var err error
			switch info, _ := os.Lstat(*name); {
			case packet[4] == closing && info != nil && info.Size() == int64(len(theNew)):
				step.CompareAndSwap(0, 1)
			case packet[4] == lstat && step.CompareAndSwap(1, 2):
				err = os.Rename(*name, *name+".away")
			case step.CompareAndSwap(2, 3):
				err = os.Rename(*name+".away", *name)
			}
			if err != nil {
				t.Error(err)
			}
			return testssh.Fate{}
		}})
		s := prepared(t, to, mode)
		name := s.onDisk(s.temp())
		temp.Store(&name)
		err := s.upload(t)
		temp.Store(nil)
		if step.Load() != 3 {
			t.Errorf("the file was not taken away: %d", step.Load())
		}
		if err == nil {
			t.Error("nobody knows the new file, and the upload counts as done")
		}
	}
}

// A server that says nothing about a full disk shows a shorter file. The reason has both sizes.
func TestUploadToAServerThatKeepsLess(t *testing.T) {
	t.Parallel()
	const closing = 4
	var temp atomic.Pointer[string]
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		if name := temp.Load(); name != nil && packet[4] == closing {
			if err := os.Truncate(*name, 3); err != nil {
				t.Error(err)
			}
		}
		return testssh.Fate{}
	}})
	s := prepared(t, to, 0)
	name := s.onDisk(s.temp())
	temp.Store(&name)
	if err := s.upload(t); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("it has 3 bytes instead of %d", len(theNew))) {
		t.Errorf("got error %v", err)
	}
}

// While an old proof is made anew, a read fails, and rclone opens the file again by its name. Something else has that by then, so the
// file under the name was not read from its beginning. Some servers say only by the name what is open.
func TestProofOfOneFileOnly(t *testing.T) {
	t.Parallel()
	const read, fstat, status = 5, 8, 101
	for _, mode := range []os.FileMode{0, 0o644} {
		for _, saysNothing := range []bool{false, true} {
			for _, isEnd := range []bool{false, true} { // the name is exchanged after the last part, and nothing fails
				t.Run(fmt.Sprint(mode, "/", saysNothing, "/", isEnd), func(t *testing.T) {
					t.Parallel()
					if isEnd && !saysNothing {
						t.Skip("the engine asks about the open file, and the next look notices the other one")
					}
					var before atomic.Pointer[func()]
					var reads, fails atomic.Int32
					to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
						if packet[4] == read && before.Load() != nil {
							// The last request asks for something after the end.
							if n := reads.Add(1); !isEnd && n == 100 || isEnd && binary.BigEndian.Uint64(packet[17:]) >= uint64(len(theNew)) && n > 1 {
								(*before.Swap(nil))()
								if !isEnd {
									fails.Store(1)
									binary.BigEndian.PutUint32(packet[13:], 1<<30)
								}
							}
						}
						if packet[4] == fstat && saysNothing {
							packet[4] = 200
							copy(packet[13:], "none")
						}
						return testssh.Fate{}
					}})
					s := prepared(t, to, mode)
					content := theNew
					if !isEnd {
						content = text(8 << 20)
						if err := os.WriteFile(filepath.Join(rootOf(t, s.u.Source.Connection), "a.txt"), []byte(content), 0o600); err != nil {
							t.Fatal(err)
						}
						look, err := s.files.Look(t.Context(), s.u.Source)
						if err != nil {
							t.Fatal(err)
						}
						s.u.Seen = look
					}
					if err := s.upload(t); err != nil {
						t.Fatal(err)
					}
					age(s.files, s.u)
					temp, then := s.onDisk(s.temp()), time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
					other := "x" + content[1:]
					do := func() {
						if err := errors.Join(os.Rename(temp, temp+".before"), os.WriteFile(temp, []byte(other), 0o600), os.Chtimes(temp, then, then)); err != nil {
							t.Error(err)
						}
					}
					before.Store(&do)
					err := s.finish(t)
					if before.Load() != nil {
						t.Fatalf("nothing was exchanged: %v", err)
					}
					got, _ := os.ReadFile(filepath.Join(to.root, s.u.Target.Path))
					if err == nil && string(got) != content {
						t.Error("a file that nobody has read counts as the copy")
					}
					for _, name := range []string{temp, filepath.Join(to.root, s.u.Target.Path)} {
						if got, _ := os.ReadFile(name); string(got) == other {
							if info, err := os.Lstat(name); err != nil || info.Mode() != 0o600 {
								t.Errorf("the other file is %v, %v", info, err)
							}
						}
					}
				})
			}
		}
	}
}

func rootOf(t testing.TB, connection string) string {
	return withBackend(t, connection, func(b *rcl.Backend) string { return b.Fs.Root() })
}

// A program sets the time of the proven copy. That costs one more reading and nothing else, also if the server is away right then.
func TestSomethingTouchesTheCopy(t *testing.T) {
	const read = 5
	var isAway atomic.Bool
	disks := map[string]*target{"local": localDisk(t), "openssh": trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		return testssh.Fate{Lost: packet[4] == read && isAway.Load()}
	}})}
	for name, to := range disks {
		for _, step := range []string{"", "old one gone", "away"} {
			t.Run(name+"/"+step, func(t *testing.T) {
				if step == "away" && name == "local" {
					t.Skip("this disk is always there")
				}
				s := prepared(t, to, 0o644)
				if err := s.upload(t); err != nil {
					t.Fatal(err)
				}
				then := time.Now().Add(-time.Hour)
				err := os.Chtimes(s.onDisk(s.temp()), then, then)
				if step == "old one gone" {
					err = errors.Join(err, os.Remove(s.onDisk("a.txt")))
				}
				if err != nil {
					t.Fatal(err)
				}
				if step == "away" {
					err := os.Chmod(s.onDisk("a.txt"), 0o640) // so the copy has to change
					isAway.Store(true)
					if err = errors.Join(err, s.finish(t)); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
						t.Errorf("got error %v", err)
					}
					isAway.Store(false)
					if s.files.items[s.u.Item] == nil {
						t.Error("the engine does not know any more that it has made the copy")
					}
				}
				if err := s.finish(t); err != nil {
					t.Error(err)
				}
				s.wantNew(t, 0)
			})
		}
	}
}

// The engine ends right after a rename, and a program puts the new file somewhere else and a link in its place, as git-annex does. If
// the connection follows links, the copy is good.
func TestCommitThroughALink(t *testing.T) {
	t.Parallel()
	for _, follows := range []bool{false, true} {
		root, store := t.TempDir(), filepath.Join(t.TempDir(), "store")
		s := prepared(t, onDisk(t, connect(t, "local", root, map[string]string{"copy_links": fmt.Sprint(follows)}), root), 0)
		if err := errors.Join(s.upload(t), s.finish(t), os.Rename(s.onDisk("b.txt"), store), os.Symlink(store, s.onDisk("b.txt"))); err != nil {
			t.Fatal(err)
		}
		s.restart()
		if err := s.finish(t); (err == nil) != follows {
			t.Errorf("follows links: %v: %v", follows, err)
		}
	}
}

// A server that lets nobody delete anything has the beginning of a marker, or a whole one without its time. It is written to its end.
// Anything else stays as it is.
func TestMarkAgainWhereNothingIsDeleted(t *testing.T) {
	t.Parallel()
	const remove, rmdir, extended = 13, 15, 200
	var before atomic.Pointer[func()]
	for name, to := range map[string]*target{
		"openssh": trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
			if do := before.Load(); do != nil {
				(*do)()
			}
			if packet[4] == remove || packet[4] == rmdir {
				packet[4] = extended
			}
			return testssh.Fate{}
		}}),
		"webdav": webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "DELETE" {
				w.WriteHeader(http.StatusForbidden)
			}
			return r.Method == "DELETE"
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := New(runtime)
			for _, content := range []string{"", markText[:10], markText, "something else", strings.Repeat("P", len(markText)), markText + "more"} {
				u := queue.Upload{Item: fmt.Sprintf("m%d", number.Add(1)), Target: to.at("")}
				u.Target.Path = partial(u)
				to.write(u.Target.Path, content)
				isOurs := strings.HasPrefix(markText, content)
				want := content
				if isOurs {
					want = markText
				}
				if err := files.Mark(t.Context(), u); (err == nil) != isOurs {
					t.Errorf("%q: %v", content, err)
				}
				to.wantFile(t, u.Target.Path, want)
				if step, err := files.TimeStep(t.Context(), u); name == "openssh" && isOurs && (err != nil || step != time.Second) {
					t.Errorf("%q: the step is %v, %v", content, step, err)
				}
			}

			// Another file of the user has the name of the marker.
			other := outside{filepath.Join(to.root, "private")}
			other.fill(t)
			want := other.state(t)
			for _, what := range []string{"a link to a file", "a second name of a file", "a name of a young file"} {
				u := queue.Upload{Item: fmt.Sprintf("m%d", number.Add(1)), Target: to.at("")}
				u.Target.Path = partial(u)
				if err := swaps[what](other, filepath.Join(to.root, u.Target.Path)); err != nil {
					t.Fatal(err)
				}
				if err := files.Mark(t.Context(), u); err == nil {
					t.Errorf("%s counts as a marker", what)
				}
			}
			if got := other.state(t); !maps.Equal(got, want) {
				t.Errorf("outside is\n%q\nwant\n%q", got, want)
			}

			// The name is exchanged before any request of a second try.
			for what := range swaps {
				for at, wasReached := int32(1), name == "openssh"; wasReached; at++ {
					u := queue.Upload{Item: fmt.Sprintf("m%d", number.Add(1)), Target: to.at("")}
					u.Target.Path = partial(u)
					to.write(u.Target.Path, markText[:10])
					var requests atomic.Int32
					do := func() {
						if requests.Add(1) == at {
							swap(t, what, other, filepath.Join(to.root, u.Target.Path))
						}
					}
					before.Store(&do)
					err := files.Mark(t.Context(), u)
					before.Store(nil)
					wasReached = requests.Load() >= at
					if got := other.state(t); !maps.Equal(got, want) {
						t.Fatalf("%s at request %d: outside is\n%q\nwant\n%q\n%v", what, at, got, want, err)
					}
				}
			}
		})
	}
}
