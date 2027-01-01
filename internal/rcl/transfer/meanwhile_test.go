package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about a rename whose answer was lost, and that happens while the engine looks where things are. A server can do that long
// after the connection has ended.

// onEachMoment runs a test on every kind of server, once for each of the requests that follow the rename with the number late: right before
// that one, the server does the rename. It ends as soon as the work is done before that, or after more requests than there are in one look
// at everything. If isAgain, the engine is started again after its first call. In an encrypted folder the requests are the same and only the
// bytes are others, so some of these moments are enough there.
func onEachMoment(t *testing.T, late int, refuse []int, test func(t *testing.T, s *scene, f *faults, isAgain bool)) {
	const most = 30
	for kind, make := range faultyServers {
		for i := range 4 {
			isAgain, seals := i%2 == 1, password(i/2)
			first, every := 1, 1
			if seals != 0 {
				first, every = 1+(late+2*i)%5, 5
			}
			t.Run(fmt.Sprintf("%s, rename %d, started again %t, sealed %t", kind, late, isAgain, seals != 0), func(t *testing.T) {
				t.Parallel()
				f := &faults{}
				to := make(t, f)
				for after := first; after <= most; after += every {
					s := newFaultySceneIn(t, to, f, seals)
					s.files.looksAfter = time.Millisecond
					var rename atomic.Int64
					var hasHappened atomic.Bool
					f.renames, f.refuse = map[int]fate{late: tardy}, refuse
					f.beforeRename = func(n int) {
						if n == late {
							rename.Store(int64(len(f.requests())))
						}
					}
					f.before = func(n int) {
						if at := rename.Load(); at > 0 && n == int(at)+after && hasHappened.CompareAndSwap(false, true) {
							f.release()
						}
					}
					f.arm(t, nil)
					test(t, s, f, isAgain)
					isOver := !hasHappened.Load()
					f.release()
					f.disarm()
					if err := testaccess.Unshut(f.closed); err != nil {
						t.Error(err)
					}
					if t.Failed() {
						t.Fatalf("it has happened before request %d after it; %q", after, f.requests()[max(0, int(rename.Load())-1):])
					}
					if isOver {
						return
					}
				}
			})
		}
	}
}

// untilKnown makes a call until somebody knows how it has ended, and returns the last errors. After three calls or an ErrAtWork, the late
// rename happens at last, and then so much time goes by that nothing can happen any more. Nine calls are enough on every server, but one of
// SMB lets nobody open the file before it has seen the end of the connection with the rename, which can take a while on a slow computer.
func (s *scene) untilKnown(f *faults, isAgain bool, item string, isKnown func(err error) bool, call func() error) (said []error) {
	isHeld := false
	deadline := time.Now().Add(20 * time.Second)
	for calls := 1; calls <= 9 || isHeld && time.Now().Before(deadline); calls++ {
		if calls > 9 {
			said = said[1:]
			time.Sleep(5 * time.Millisecond)
		}
		err := call()
		if said = append(said, err); isKnown(err) {
			break
		}
		isHeld = strings.Contains(err.Error(), "the share access flags are incompatible")
		if errors.Is(err, queue.ErrAtWork) || calls == 3 {
			f.release()
			s.wait()
			if i := s.files.items[item]; i != nil && !i.late.since.IsZero() {
				i.late.since = i.late.since.Add(-goesOnFor)
			}
		}
		if calls == 1 && isAgain {
			s.restart()
		}
	}
	return said
}

// What has the final name since then is the copy, and not the file of somebody else.
func TestCommitWhileItsRenameHappens(t *testing.T) {
	onEachMoment(t, 1, nil, func(t *testing.T, s *scene, f *faults, isAgain bool) {
		if err := os.Remove(s.onDisk("a.txt")); err != nil {
			t.Fatal(err)
		}
		isKnown := func(err error) bool {
			return err == nil || errors.Is(err, queue.ErrExists) || errors.Is(err, queue.ErrDamaged) || wire.CodeOf(err) == wire.CodeChanged
		}
		said := s.untilKnown(f, isAgain, s.u.Item, isKnown, func() error { return s.files.Commit(t.Context(), s.u, s.r) })
		if said[len(said)-1] != nil {
			t.Errorf("got %q", said)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew})
	})
}

// The old file seems to be at both places then, or the new one has both names.
func TestReplaceWhileItsRenameHappens(t *testing.T) {
	for _, late := range []int{1, 2} {
		onEachMoment(t, late, nil, func(t *testing.T, s *scene, f *faults, isAgain bool) {
			if isAgain {
				_, _ = s.files.Replace(t.Context(), s.u, s.r, s.old)
				s.restart()
			}
			kept, err := s.replace(t, f)
			s.wantReplaced(t, kept, err)
		})
	}
}

// The new file could not get the name, so the old one goes back, and seems to be nowhere for a moment. Some servers put the new file over it
// if that gets the name then.
func TestReplaceWhileTheOldFileGoesBack(t *testing.T) {
	onEachMoment(t, 3, []int{2}, func(t *testing.T, s *scene, f *faults, isAgain bool) {
		if isAgain {
			_, _ = s.files.Replace(t.Context(), s.u, s.r, s.old)
			s.restart()
		}
		kept, err := s.replace(t, f)
		if err == nil {
			s.wantReplaced(t, kept, err)
			return
		}
		if !errors.As(err, new(*queue.Refused)) && !errors.Is(err, queue.ErrCannotMove) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
	})
}

// The same for a move, and for one that changes only the spelling of the name: that can take two renames.
func TestMoveWhileItsRenameHappens(t *testing.T) {
	for _, test := range []struct {
		to   string
		late int
	}{{"b.txt", 1}, {"A.txt", 1}} {
		onEachMoment(t, test.late, nil, func(t *testing.T, s *scene, f *faults, isAgain bool) {
			m := queue.Move{Item: fmt.Sprintf("move%d", number.Add(1)), Connection: s.to.id, From: s.folder + "/a.txt", To: s.folder + "/" + test.to, Kind: wire.File}
			isKnown := func(err error) bool {
				return err == nil || isSettled(err) || errors.As(err, new(*queue.Refused)) || errors.Is(err, queue.ErrPartly) ||
					errors.Is(err, queue.ErrNotShown) || errors.Is(err, queue.ErrNotMoved)
			}
			said := s.untilKnown(f, isAgain, m.Item, isKnown, func() error {
				err := s.files.Move(t.Context(), m)
				m.Again = true
				return err
			})
			if said[len(said)-1] != nil {
				t.Errorf("got %q", said)
			}
			s.wantFiles(t, map[string]string{test.to: theOld, s.temp(): theNew})
		})
	}
}

// On the disk of this computer, nothing is on its way after the end of an engine. So nobody waits, although what has the name looks the same.
func TestCommitBesideAnotherCopyOnThisComputer(t *testing.T) {
	t.Parallel()
	source, to := localDisk(t), localDisk(t)
	source.write("a", theNew)
	files := New(runtime)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	to.write("a", theNew)
	temp, err := os.Stat(filepath.Join(to.root, partial(u)))
	if err == nil {
		err = os.Chtimes(filepath.Join(to.root, "a"), temp.ModTime(), temp.ModTime())
	}
	if err != nil {
		t.Fatal(err)
	}
	wantExists(t, files.Commit(t.Context(), u, r))
	wantExists(t, New(runtime).Commit(t.Context(), u, r))
	wantTree(t, to.root, map[string]string{"a": theNew, partial(u): theNew})
}

// OpenSSH gives a file its new name as a second one, and then takes the old one away. If that is gone by then, it takes the new one away
// too. So nobody deletes the old one, and nobody says that something else has the new one.
func TestFileThatHasTwoNamesForAMoment(t *testing.T) {
	for kind, make := range faultyServers {
		if kind == "webdav" {
			continue // such a server can copy a file first, see TestCommitAfterARestart
		}
		for _, isAgain := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, started again %t", kind, isAgain), func(t *testing.T) {
				t.Parallel()
				f := &faults{}
				to := make(t, f)
				const most = mostRounds + 1
				begin := func(from int) *scene { // the first rename that the server never sees
					s := newScene(t, to)
					s.files.looksAfter = time.Millisecond
					f.renames = map[int]fate{}
					for n := from; n <= most; n++ {
						f.renames[n] = lost
					}
					f.arm(t, nil)
					return s
				}
				both := func(s *scene, name, second string) {
					t.Helper()
					f.disarm()
					if err := os.Link(s.onDisk(name), s.onDisk(second)); err != nil {
						t.Fatal(err)
					}
					if isAgain {
						s.restart()
					}
				}
				goes := func(s *scene, name string) {
					t.Helper()
					if err := os.Remove(s.onDisk(name)); err != nil {
						t.Fatal(err)
					}
				}

				for _, isTheirs := range []bool{false, true} {
					s := begin(1)
					goes(s, "a.txt")
					if err := s.files.Commit(t.Context(), s.u, s.r); err == nil {
						t.Error("nobody can know that")
					}
					both(s, s.temp(), "a.txt")
					for range 2 {
						if err := s.files.Commit(t.Context(), s.u, s.r); !errors.Is(err, queue.ErrAtWork) {
							t.Errorf("the copy has both names: %v", err)
						}
					}
					if isTheirs { // somebody has made that, and nothing happens any more
						s.wait()
						wantExists(t, s.files.Commit(t.Context(), s.u, s.r))
						s.wantFiles(t, map[string]string{"a.txt": theNew, s.temp(): theNew})
						continue
					}
					goes(s, s.temp())
					if err := s.files.Commit(t.Context(), s.u, s.r); err != nil {
						t.Errorf("the copy has its name: %v", err)
					}
					s.wantFiles(t, map[string]string{"a.txt": theNew})
				}

				for from, step := range map[int]struct {
					old, new      string // names of the same file
					before, while map[string]string
				}{
					1: {"a.txt", "the place", map[string]string{"a.txt": theOld, "temp": theNew}, map[string]string{"a.txt": theOld, "temp": theNew, "the place": theOld}},
					2: {"temp", "a.txt", map[string]string{"the place": theOld, "temp": theNew}, map[string]string{"a.txt": theNew, "temp": theNew, "the place": theOld}},
				} {
					s := begin(from)
					name := func(what string) string {
						switch what {
						case "temp":
							return s.temp()
						case "the place":
							return s.place()
						}
						return what
					}
					waits := func(want map[string]string) {
						t.Helper()
						if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
							t.Errorf("rename %d: %+v, %v", from, kept, err)
						}
						files := map[string]string{}
						for what, content := range want {
							files[name(what)] = content
						}
						s.wantFiles(t, files)
					}
					waits(step.before)
					both(s, name(step.old), name(step.new))
					waits(step.while)
					goes(s, name(step.old))
					kept, err := s.replace(t, nil)
					s.wantReplaced(t, kept, err)
				}
			})
		}
	}
}
