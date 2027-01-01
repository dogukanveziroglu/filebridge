package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	system "runtime"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
)

// These tests are about Replace for a file that a program gives the name of another one, see queue.Upload.Renames.

// fileTime is the time of such a file. No server has it from anything else.
var fileTime = time.Date(2023, 4, 5, 6, 7, 8, 0, time.UTC)

// newOverScene is newScene without a copy. from is the path of the new file in the folder.
func newOverScene(t testing.TB, to *target, from string) *scene {
	t.Helper()
	s := &scene{to: to, folder: fmt.Sprintf("docs%d", number.Add(1)), files: New(runtime)}
	s.putOld(t, "a.txt")
	s.putNew(t, from)
	trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
	if err != nil {
		t.Fatal(err)
	}
	s.u = queue.Upload{Item: fmt.Sprintf("over%d", number.Add(1)), Source: to.at(s.folder + "/" + from), Target: to.at(s.folder + "/a.txt"), Renames: true}
	for at, seen := range map[wire.Location]*wire.Entry{s.u.Source: &s.u.Seen, s.u.Target: new(wire.Entry)} {
		if *seen, err = s.files.Look(t.Context(), at); err != nil {
			t.Fatal(err)
		}
		if at == s.u.Target {
			s.old.Seen = seen
		}
	}
	s.old.Place = trash + "/a.txt"
	return s
}

func (s *scene) putNew(t testing.TB, name string) {
	t.Helper()
	s.write(name, theNew)
	if err := os.Chtimes(s.onDisk(name), fileTime, fileTime); err != nil {
		t.Fatal(err)
	}
}

// renameOver calls Replace until somebody knows how it has ended, as the queue does.
func (s *scene) renameOver(t testing.TB, f *faults) (queue.Kept, error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for call := 1; ; call++ {
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		s.u.Again = true
		if isAnswer(err) {
			return kept, err
		}
		if f != nil && (errors.Is(err, queue.ErrAtWork) || call == 3) {
			f.release()
		}
		if errors.Is(err, queue.ErrAtWork) {
			s.wait()
		}
		if time.Now().After(deadline) {
			t.Fatalf("it never ends: %v; %q", err, s.inFolder(t))
		}
	}
}

func (s *scene) wantOver(t testing.TB, kept queue.Kept, err error) {
	t.Helper()
	if err != nil || kept.Old == nil || kept.Old.Path != s.old.Place || *kept.Old.Size != int64(len(theOld)) || kept.Warning != "" {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld})
}

func TestReplaceWithAFileOfItsOwn(t *testing.T) {
	everyServer(t, func(t *testing.T, to *target) {
		for _, from := range []string{"new.txt", "in/b.txt"} {
			s := newOverScene(t, to, from)
			hasModes := withBackend(t, to.id, func(b *rcl.Backend) bool {
				_, isLocal := b.Fs.(*local.Fs)
				return hasRights(b) && !(isLocal && system.GOOS == "windows") // which has no modes
			})
			if hasModes {
				for name, mode := range map[string]os.FileMode{from: 0o640, "a.txt": 0o600} {
					if err := os.Chmod(s.onDisk(name), mode); err != nil {
						t.Fatal(err)
					}
				}
			}
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			s.wantOver(t, kept, err)
			if info, err := os.Stat(s.onDisk("a.txt")); err != nil || hasModes && info.Mode() != 0o640 || !info.ModTime().Equal(fileTime) {
				t.Errorf("the file has become %v, %v", info, err)
			}
			for range 2 { // and it can be called again, also after a restart, and with Ask
				s.u.Again = true
				kept, err := s.renameOver(t, nil)
				s.wantOver(t, kept, err)
				s.restart()
				s.old.Ask = true
			}
			if n := len(s.files.items); n != 0 {
				t.Errorf("%d renames are remembered", n)
			}
		}
	})
}

// Whatever becomes of one request, in the end both files are where they belong, each exactly once, also if the engine stops after it.
func TestReplaceWithAFileOfItsOwnAndAFault(t *testing.T) {
	for name, make := range faultyServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &faults{}
			s := newOverScene(t, make(t, f), "in/b.txt")
			f.arm(t, nil)
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			s.wantOver(t, kept, err)
			for at, request := range f.requests() {
				if request == "EPSV" { // see eachFault
					continue
				}
				t.Run(fmt.Sprintf("%d %s", at+1, request), func(t *testing.T) {
					t.Parallel()
					for _, is := range fatesOf(request) {
						f := &faults{}
						s := newOverScene(t, make(t, f), "in/b.txt")
						f.arm(t, map[int]fate{at + 1: is})
						if at%2 == 0 {
							_, _ = s.files.Replace(t.Context(), s.u, s.r, s.old)
							s.u.Again = true
							s.restart()
						}
						kept, err := s.renameOver(t, f)
						f.release()
						s.wantOver(t, kept, err)
						if n := len(s.files.items); n != 0 {
							t.Errorf("%d renames are remembered", n)
						}
						if t.Failed() {
							t.Fatalf("fate %d; %q", is, f.requests())
						}
					}
				})
			}
		})
	}
}

// Somebody else has changed one of the two files, or an earlier call has come to any point. What is there afterwards is what the answer says, and nothing
// is gone.
func TestReplaceWithAFileOfItsOwnFromEveryState(t *testing.T) {
	everyServer(t, func(t *testing.T, to *target) {
		for what, test := range map[string]struct {
			does  func(s *scene)
			err   error // or changed, or nil
			isOld bool  // whether the old file is at its place in the trash afterwards
			want  map[string]string
		}{
			"the new one was changed": {func(s *scene) { s.write("b.txt", theirText) }, queue.ErrDamaged, false, map[string]string{"a.txt": theOld, "b.txt": theirText}},
			"the new one is gone":     {func(s *scene) { s.takes("b.txt") }, queue.ErrDamaged, false, map[string]string{"a.txt": theOld}},
			"the old one was changed": {func(s *scene) { s.write("a.txt", theirText) }, errChanged, false, map[string]string{"a.txt": theirText, "b.txt": theNew}},
			"the old one is gone":     {func(s *scene) { s.takes("a.txt") }, nil, false, map[string]string{"a.txt": theNew}},
			"between the two renames": {func(s *scene) { s.gives("a.txt", s.place()) }, nil, true, map[string]string{"a.txt": theNew, "trash": theOld}},
			"between, and the new one was changed": {func(s *scene) { s.gives("a.txt", s.place()); s.write("b.txt", theirText) }, queue.ErrDamaged, false,
				map[string]string{"a.txt": theOld, "b.txt": theirText}},
			"between, and somebody has made another one": {func(s *scene) { s.gives("a.txt", s.place()); s.write("a.txt", theirText) }, queue.ErrExists, true,
				map[string]string{"a.txt": theirText, "b.txt": theNew, "trash": theOld}},
			"it is done": {func(s *scene) { s.gives("a.txt", s.place()); s.gives("b.txt", "a.txt") }, nil, true, map[string]string{"a.txt": theNew, "trash": theOld}},
			"it is done, and somebody has used the old name again": {func(s *scene) { s.gives("a.txt", s.place()); s.gives("b.txt", "a.txt"); s.write("b.txt", theirText) },
				nil, true, map[string]string{"a.txt": theNew, "b.txt": theirText, "trash": theOld}},
			"it has two names": {func(s *scene) {
				s.gives("a.txt", s.place())
				if err := os.Link(s.onDisk("b.txt"), s.onDisk("a.txt")); err != nil {
					panic(err)
				}
			}, nil, true, map[string]string{"a.txt": theNew, "trash": theOld}},
			"another one looks like it": {func(s *scene) {
				s.gives("a.txt", s.place())
				s.write("a.txt", "THIS IS THE NEW FILE")
				if err := os.Chtimes(s.onDisk("a.txt"), fileTime, fileTime); err != nil {
					panic(err)
				}
			}, queue.ErrExists, true, map[string]string{"a.txt": "THIS IS THE NEW FILE", "b.txt": theNew, "trash": theOld}},
		} {
			s := newOverScene(t, to, "b.txt")
			test.does(s)
			s.restart()
			s.wait()
			s.u.Again = true
			kept, err := s.renameOver(t, nil)
			isRight := errors.Is(err, test.err)
			if test.err == errChanged {
				isRight = wire.CodeOf(err) == wire.CodeChanged
			}
			if !isRight || (kept.Old != nil) != test.isOld {
				t.Errorf("%s: it says %+v, %v", what, kept, err)
			}
			want := map[string]string{}
			for name, content := range test.want {
				if name == "trash" {
					name = s.place()
				}
				want[name] = content
			}
			t.Log(what)
			s.wantFiles(t, want)
		}
	})
}

func (s *scene) takes(name string) {
	if err := os.Remove(s.onDisk(name)); err != nil {
		panic(err)
	}
}

func (s *scene) gives(from, to string) {
	if err := os.MkdirAll(filepath.Dir(s.onDisk(to)), 0o755); err != nil {
		panic(err)
	}
	if err := os.Rename(s.onDisk(from), s.onDisk(to)); err != nil {
		panic(err)
	}
}

// The server refuses the second rename: the old file gets its name back, and the new one stays where it is, with everything that it had.
func TestReplaceWithAFileOfItsOwnIsRefused(t *testing.T) {
	for name, make := range faultyServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &faults{}
			s := newOverScene(t, make(t, f), "in/b.txt")
			f.closed, f.refuse = s.onDisk("in"), []int{2}
			f.arm(t, nil)
			kept, err := s.renameOver(t, f)
			if err == nil || kept.Old != nil || !errors.As(err, new(*queue.Refused)) && !errors.Is(err, queue.ErrCannotMove) {
				t.Errorf("%+v, %v", kept, err)
			}
			_ = os.Chmod(s.onDisk("in"), 0o700)
			s.wantFiles(t, map[string]string{"a.txt": theOld, "in/b.txt": theNew})
		})
	}
}
