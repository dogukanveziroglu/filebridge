package transfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	system "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about renames that happen when nobody expects them any more, and about servers and disks that are
// away for a while.

// onEachServer runs a test on every kind of server, with faults that begin with the first request of Replace.
func onEachServer(t *testing.T, test func(t *testing.T, kind string, f *faults, s *scene)) {
	for kind, make := range faultyServers {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := &faults{}
			test(t, kind, f, newFaultyScene(t, make(t, f), f))
		})
	}
}

// newFaultyScene is a scene whose server can refuse a rename.
func newFaultyScene(t testing.TB, to *target, f *faults) *scene {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root may write into every folder")
	}
	s := newScene(t, to)
	f.closed = s.onDisk("")
	t.Cleanup(func() { _ = os.Chmod(f.closed, 0o700) }) // or nobody could delete it
	return s
}

// replaces reports whether a server gives a file a name that another one has, and so deletes that one.
func replaces(kind string) bool { return kind == "ftp" || kind == "sftp" }

// canReplaceOne reports whether the engine expects that. It does not know what an SFTP server does.
func canReplaceOne(kind string) bool { return replaces(kind) || kind == "openssh" }

// The answer to the second rename is missing, so the same is sent again, and that one is refused. The first one can
// still happen. If the old file had its name again by then, it would be gone.
func TestReplaceRefusedAfterALostAnswer(t *testing.T) {
	onEachServer(t, func(t *testing.T, _ string, f *faults, s *scene) {
		f.renames, f.refuse = map[int]fate{2: tardy}, []int{3}
		f.arm(t, nil)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{s.temp(): theNew, s.place(): theOld})
		f.release()
		kept, err := s.replace(t, nil)
		s.wantReplaced(t, kept, err)
	})
}

// If nothing comes from the first one, the old file gets its name back when the time is over.
func TestReplaceRefusedLaterOn(t *testing.T) {
	onEachServer(t, func(t *testing.T, _ string, f *faults, s *scene) {
		f.renames, f.refuse = map[int]fate{2: lost}, []int{3, 4}
		f.arm(t, nil)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wait()
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if !errors.As(err, new(*queue.Refused)) && !errors.Is(err, queue.ErrCannotMove) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
	})
}

// The other order: a server that is busy says no, and the next try has no answer. Then that one counts: it can have
// worked, so nothing is taken back. The same is sent once more, and harms nobody.
func TestReplaceOnABusyServer(t *testing.T) {
	t.Parallel()
	const busy, late, lost, done, refused = "450 somebody has it open", "late", "", "250 done", "553 not allowed"
	for name, test := range map[string]struct {
		answers []string // to the second rename and what follows
		isOver  bool     // after one call
	}{
		"only busy":           {[]string{busy, done}, true},
		"then lost":           {[]string{busy, lost, done}, true},
		"then late":           {[]string{busy, late, refused}, false},
		"busy again and lost": {[]string{busy, busy, lost, busy, done}, true},
	} {
		var mu sync.Mutex // each connection to the server is on its own
		renames, happens := 0, func() error { return nil }
		to := ftpServer(t, ftpConfig{onRename: func(do func() error) string {
			mu.Lock()
			defer mu.Unlock()
			renames++
			answer := done
			if n := renames - 2; n >= 0 && n < len(test.answers) {
				answer = test.answers[n]
			}
			switch {
			case answer == late:
				happens = do
				return ""
			case answer == done && do() != nil:
				return "550 failed"
			}
			return answer
		}})
		s := newScene(t, to)
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		mu.Lock()
		sent, late := renames, happens
		mu.Unlock()
		if sent != len(test.answers)+1 {
			t.Errorf("%s: %d renames", name, sent)
		}
		if !test.isOver {
			if isAnswer(err) || kept != (queue.Kept{}) {
				t.Errorf("%s: %+v, %v", name, kept, err)
			}
			if err := late(); err != nil {
				t.Error(err)
			}
			kept, err = s.replace(t, nil)
		}
		s.wantReplaced(t, kept, err)
	}
}

// The name was free, so Commit has sent a rename, and has got no answer. Then somebody has made a file.
func TestReplaceAfterCommit(t *testing.T) {
	t.Parallel()
	var renames atomic.Int32
	late := make(chan func() error, 1)
	to := ftpServer(t, ftpConfig{onRename: func(do func() error) string {
		switch n := renames.Add(1); {
		case n == 1:
			late <- do
			return ""
		case n == 3:
			return "553 not allowed"
		case do() != nil:
			return "550 failed"
		}
		return "250 done"
	}})
	s := newScene(t, to)
	if err := os.Remove(s.onDisk("a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := s.files.Commit(t.Context(), s.u, s.r); err == nil {
		t.Error("Commit does not know that")
	}
	s.write("a.txt", theirText)
	wantExists(t, s.files.Commit(t.Context(), s.u, s.r))
	s.old.Seen = nil
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	if err := (<-late)(); err != nil {
		t.Error(err)
	}
	if kept, err := s.replace(t, nil); err != nil || kept.Old == nil {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theirText})
}

// The engine has ended between the renames. The next one gives the new file its name at once. Where the way back can have
// been the last request, and would replace the new file, it does not say so before that cannot happen any more.
func TestReplaceAfterARestart(t *testing.T) {
	onEachServer(t, func(t *testing.T, kind string, f *faults, s *scene) {
		if err := os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())); err != nil {
			t.Fatal(err)
		}
		s.restart()
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if canReplaceOne(kind) {
			if !errors.Is(err, queue.ErrAtWork) || kept != (queue.Kept{}) {
				t.Errorf("%+v, %v", kept, err)
			}
			s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld})
			s.later(late{}.limit() - time.Second)
			if _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !errors.Is(err, queue.ErrAtWork) {
				t.Errorf("too soon: %v", err)
			}
			s.later(time.Second)
			kept, err = s.files.Replace(t.Context(), s.u, s.r, s.old)
		}
		s.wantReplaced(t, kept, err)
	})
	onEachServer(t, func(t *testing.T, kind string, f *faults, s *scene) {
		f.refuse, f.renames = []int{2}, map[int]fate{3: tardy} // the way back
		f.arm(t, nil)
		// Where a rename in one moment certainly replaces nothing, the new file can have the name right after that.
		first, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if isDone := kind == "smb"; isAnswer(err) != isDone || !isDone && first != (queue.Kept{}) {
			t.Errorf("%+v, %v", first, err)
		}
		s.restart()
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		f.release()
		if replaces(kind) {
			if !errors.Is(err, queue.ErrAtWork) || kept != (queue.Kept{}) {
				t.Errorf("%+v, %v", kept, err)
			}
			// The old file has replaced the new one, so the copy is made again.
			if kept, err := s.replace(t, nil); !errors.Is(err, queue.ErrDamaged) || kept != (queue.Kept{}) {
				t.Errorf("%+v, %v", kept, err)
			}
			s.wantFiles(t, map[string]string{"a.txt": theOld})
			return
		}
		if err != nil {
			kept, err = s.replace(t, nil)
		}
		s.wantReplaced(t, kept, err)
	})
}

// The second rename is refused, and the old file gets its name back, but nobody hears that. It is there, so nothing hides at its
// place in the trash, and the next call says what has happened.
func TestReplaceWayBackWithoutAnswer(t *testing.T) {
	for _, is := range []fate{mute, tardy} {
		onEachServer(t, func(t *testing.T, kind string, f *faults, s *scene) {
			f.refuse, f.renames = []int{2}, map[int]fate{3: is}
			f.arm(t, nil)
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			switch {
			case is == tardy && kind == "smb": // the new file has its name since, and the old one cannot take it
				f.release()
				s.wantReplaced(t, kept, err)
				return
			case is == tardy:
				if isAnswer(err) || kept != (queue.Kept{}) {
					t.Errorf("%+v, %v", kept, err)
				}
				f.release()
			case !errors.As(err, new(*queue.Refused)) && !errors.Is(err, queue.ErrCannotMove) || kept != (queue.Kept{}):
				t.Errorf("%+v, %v", kept, err)
			}
			s.old.Ask = true
			kept, err = s.replace(t, nil)
			switch want := map[string]string{"a.txt": theOld}; {
			case is == tardy && kind == "openssh": // which refuses that too
				s.wantReplaced(t, kept, err)
			case is == tardy && replaces(kind):
				if !errors.Is(err, queue.ErrDamaged) || kept != (queue.Kept{}) {
					t.Errorf("%+v, %v", kept, err)
				}
				s.wantFiles(t, want)
			default:
				if err != queue.ErrNotMoved || kept != (queue.Kept{}) {
					t.Errorf("%+v, %v", kept, err)
				}
				want[s.temp()] = theNew
				s.wantFiles(t, want)
			}
		})
	}
}

// The network goes away with the first rename, and the engine is started again. The system of this computer sends the rename for
// some time still, and some servers put the new file over the old one then, if the next engine has done both renames.
func TestReplaceAfterAnOutage(t *testing.T) {
	t.Parallel()
	for at, answersAgain := range []time.Duration{0, time.Second, 119 * time.Second, 0, 119 * time.Second} { // before the rename comes
		f := &faults{renames: map[int]fate{1: tardy}}
		s := newFaultyScene(t, faultyServers[[]string{"ftp", "sftp"}[at/3]](t, f), f)
		f.arm(t, nil)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.restart()
		for _, passed := range []time.Duration{0, answersAgain} {
			s.later(passed)
			if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !errors.Is(err, queue.ErrAtWork) || kept != (queue.Kept{}) {
				t.Errorf("%+v, %v", kept, err)
			}
		}
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
		f.release()
		// Now this engine knows which one was on its way, and nobody has to wait any more.
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		s.wantReplaced(t, kept, err)
		if n := f.renamed(); n != 2 {
			t.Errorf("%d renames", n)
		}
	}
}

// WebDAV servers can go on for minutes without their connection. After half a minute the same is sent again, but if
// that is refused, the first one can still happen. Then the old file would be in the trash, and no list has it.
func TestReplaceRefusedWhileTheServerGoesOn(t *testing.T) {
	t.Parallel()
	for _, isRestarted := range []bool{false, true} {
		f := &faults{renames: map[int]fate{1: tardy}, refuse: []int{2, 3}}
		s := newFaultyScene(t, faultyServers["webdav"](t, f), f)
		f.arm(t, nil)
		for call := range 3 {
			if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
				t.Errorf("call %d: %+v, %v", call, kept, err)
			}
			if call == 0 && isRestarted {
				s.restart()
			}
			if call == 0 {
				s.later(late{}.limit() + time.Second)
			}
		}
		if n := f.renamed(); n != 3 {
			t.Errorf("%d renames", n)
		}
		if isRestarted {
			f.release()
			kept, err := s.replace(t, nil)
			s.wantReplaced(t, kept, err)
			continue
		}
		s.later(goesOnFor)
		f.plan(nil, []int{4})
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !errors.As(err, new(*queue.Refused)) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
	}
}

// After some answers nobody knows what the server has done, for example that the file is locked. Whoever has sent the
// request says so, or the queue would wait for ever, and nobody would know why.
func TestReplaceSaysWhatTheServerSays(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusLocked, http.StatusInternalServerError} {
		s := newScene(t, webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "MOVE" {
				w.WriteHeader(status)
			}
			return r.Method == "MOVE"
		}))
		for range 2 {
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			if isAnswer(err) || errors.Is(err, queue.ErrAtWork) || kept != (queue.Kept{}) || !strings.Contains(err.Error(), http.StatusText(status)) {
				t.Errorf("%d: %+v, %v", status, kept, err)
			}
			if _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !errors.Is(err, queue.ErrAtWork) {
				t.Errorf("%d, at once: got error %v, want ErrAtWork", status, err)
			}
			s.wait()
		}
	}
}

// Once the old file is away, both renames come to their end, also if the call has ended and an answer is missing.
func TestReplaceGoesOnWithoutItsCall(t *testing.T) {
	onEachServer(t, func(t *testing.T, _ string, f *faults, s *scene) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.renames = map[int]fate{2: lost}
		f.beforeRename = func(n int) {
			if n == 2 {
				cancel()
			}
		}
		f.arm(t, nil)
		if kept, err := s.files.Replace(ctx, s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		eventually(t, "nobody finishes it", func() bool {
			got, _ := os.ReadFile(s.onDisk("a.txt")) // not all files, because another one can get its next name right now
			return string(got) == theNew
		})
		kept, err := s.replace(t, nil)
		s.wantReplaced(t, kept, err)
		if n := f.renamed(); n != 3 {
			t.Errorf("%d renames", n)
		}
	})
}

// Whoever has given up before the first rename does not get his file replaced.
func TestReplaceGivenUp(t *testing.T) {
	t.Parallel()
	f := &faults{}
	s := newScene(t, faultyServers["openssh"](t, f))
	if err := os.Chmod(s.onDisk("a.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.before = func(int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.names[len(f.names)-1] == "FSETSTAT" { // the permissions, right before the rename
			cancel()
		}
	}
	f.arm(t, nil)
	if kept, err := s.files.Replace(ctx, s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.old.Ask = true // waits for the end of the first one
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != queue.ErrNotMoved || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	if n := f.renamed(); n != 0 || ctx.Err() == nil {
		t.Errorf("%d renames; %q", n, f.requests())
	}
	s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
}

// While a large file is read again, the old one has its name. So a cancellation ends that, and nothing is replaced.
func TestReplaceCancelledWhileItReads(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", text(readsSoon+1))
	reading, goOn := make(chan struct{}), make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { // or the server never ends
		select {
		case <-goOn:
		default:
			close(goOn)
		}
	}))
	var isArmed atomic.Bool
	var reads atomic.Int32
	const read = 5
	to := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		if packet[4] == read && isArmed.Load() && reads.Add(1) == 3 {
			close(reading)
			<-goOn
		}
		return testssh.Fate{}
	}})
	to.write("a", theOld)
	files := New(runtime)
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
	old := queue.Old{Place: folder + "/a"}
	if err := os.Rename(filepath.Join(to.root, "a"), filepath.Join(to.root, old.Place)); err != nil {
		t.Fatal(err)
	}
	isArmed.Store(true)
	files = longStarted(to)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { <-reading; cancel() }()
	if kept, err := files.Replace(ctx, u, r, old); isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	close(goOn)
	old.Ask = true
	if kept, err := files.Replace(t.Context(), u, r, old); err != queue.ErrNotMoved || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	to.wantFile(t, "a", theOld)
	if n := reads.Load(); n > readsSoon/(32<<10)/2 { // which is what one request reads
		t.Errorf("after %d requests, it has read the file to its end", n)
	}
}

// A server can need longer for one look than a proof counts. That must not mean to read the file again for ever: it is read before
// the renames, and once more under its name.
func TestReplaceOnASlowServer(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", text(readsSoon+1))
	var reads atomic.Int32
	var isSlow atomic.Bool
	to := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == "GET":
			reads.Add(1)
		case r.Method == "PROPFIND" && reads.Load() > 0 && strings.HasSuffix(r.URL.Path, "/a") && isSlow.CompareAndSwap(true, false):
			time.Sleep(commitSoon + time.Second) // in the look after the file was read
		}
		return false
	})
	to.write("d/a", theOld)
	files := New(runtime)
	folder, err := files.TrashFolder(t.Context(), to.at("d"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, source.at("a"), to.at("d/a"))
	u.Replaces = true
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	files.items[u.Item].proven = time.Time{} // it was a while ago
	isSlow.Store(true)
	kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a"})
	if n := reads.Load(); err != nil || kept.Old == nil || n != 2 || isSlow.Load() {
		t.Errorf("%+v, %v, after the file was read %d times", kept, err, n)
	}
	to.wantFile(t, folder+"/a", theOld)
}

// A large copy that was damaged takes long to find out. Then the old file has its name already.
func TestReplaceWithALargeDamagedFile(t *testing.T) {
	t.Parallel()
	source, to, files := localDisk(t), localDisk(t), New(runtime)
	source.write("a", text(readsSoon+1))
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
	f, err := os.OpenFile(filepath.Join(to.root, partial(u)), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("damaged"), readsSoon/2); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	old := queue.Old{Place: folder + "/a"}
	if err := os.Rename(filepath.Join(to.root, "a"), filepath.Join(to.root, old.Place)); err != nil {
		t.Fatal(err)
	}
	if kept, err := New(runtime).Replace(t.Context(), u, r, old); !errors.Is(err, queue.ErrDamaged) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	to.wantFile(t, "a", theOld)
}

// The disk of the server comes back at any moment of a call. Below its mount point there is a file with the same
// name, perhaps from an earlier copy. The answer has to be about the right disk, or none.
func TestReplaceWhenTheDiskComesBack(t *testing.T) {
	const nothing, between, both = "nothing has happened", "between the renames", "after both"
	for kind, make := range faultyServers {
		for _, state := range []string{nothing, between, both} {
			for _, below := range []string{theNew, theirText} {
				t.Run(fmt.Sprintf("%s, %s, %d", kind, state, len(below)), func(t *testing.T) {
					t.Parallel()
					for at, isOver := 1, false; !isOver; at++ {
						f := &faults{}
						s := newScene(t, make(t, f))
						must := func(err error) {
							if err != nil {
								t.Error(err)
							}
						}
						if state != nothing {
							must(os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())))
						}
						if state == both {
							must(os.Rename(s.onDisk(s.temp()), s.onDisk("a.txt")))
						}
						here := s.onDisk("")
						must(os.Rename(here, here+".away"))
						s.write("a.txt", below)
						back := func() {
							must(os.Rename(here, here+".below"))
							must(os.Rename(here+".away", here))
						}
						isOver = true
						f.before = func(n int) {
							if n == at {
								isOver = false
								back()
							}
						}
						s.restart()
						s.wait()
						f.arm(t, nil)
						kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
						f.disarm()
						if isOver {
							back()
						}
						files := s.inFolder(t)
						_, isThere := files[s.place()]
						switch {
						case isAnswer(err) && isThere != (kept.Old != nil),
							err == nil && files["a.txt"] != theNew,
							isAnswer(err) && err != nil && files["a.txt"] == "",
							errors.Is(err, queue.ErrDamaged) && files[s.temp()] == theNew,
							isOver && isAnswer(err): // it has seen only the other disk
							t.Fatalf("back before request %d: %+v, %v; %q", at, kept, err, files)
						}
					}
				})
			}
		}
	}
}

// A WebDAV server shows a link as the file that it leads to. If it leads nowhere, as in the trash, the server says that there is
// nothing, or, as Apache does, that nobody may see it. Then the old file must not count as still at its name, or as never
// there.
func TestReplaceALinkThatNobodySees(t *testing.T) {
	t.Parallel()
	link := func(s *scene) {
		if err := errors.Join(os.Rename(s.onDisk("a.txt"), s.onDisk("real.txt")), os.Symlink("real.txt", s.onDisk("a.txt"))); err != nil {
			t.Fatal(err)
		}
		s.old.Seen = nil
	}
	replaced := func(s *scene, kept queue.Kept, err error) {
		t.Helper()
		if err != nil || !kept.Unseen || kept.Old != nil || !strings.Contains(kept.Warning, s.old.Place) {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew, "real.txt": theOld, s.place(): "-> real.txt"})
	}
	for at := range 4 {
		isRestarted := at%2 == 0
		f := &faults{renames: map[int]fate{2: lost, 3: lost, 4: lost, 5: lost, 6: lost, 7: lost}, closesDead: at > 1}
		s := newFaultyScene(t, faultyServers["webdav"](t, f), f)
		link(s)
		f.arm(t, nil)
		if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
			t.Errorf("%+v, %v", kept, err)
		}
		if isRestarted {
			s.restart()
		}
		s.wait()
		f.plan(nil, nil)
		s.old.Ask = true // the transfer was cancelled
		kept, err := s.replace(t, nil)
		replaced(s, kept, err)
	}

	// The server refuses to give the new file the name, and nobody can take the old one back. Or something else has got
	// the name.
	for at := range 4 {
		isRefused := at%2 == 0
		f := &faults{closesDead: at > 1}
		s := newFaultyScene(t, faultyServers["webdav"](t, f), f)
		link(s)
		f.beforeRename = func(n int) {
			if n == 2 {
				s.write("a.txt/x", theirText)
			}
		}
		if isRefused {
			f.refuse, f.beforeRename = []int{2, 3, 4, 5, 6, 7, 8}, nil
		}
		f.arm(t, nil)
		for range 2 {
			if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) || !strings.Contains(err.Error(), s.old.Place) {
				t.Errorf("%+v, %v", kept, err)
			}
			if files := s.inFolder(t); files[s.temp()] != theNew || files[s.place()] != "-> real.txt" {
				t.Errorf("%q", files)
			}
		}
		if isRefused {
			f.plan(nil, nil)
			kept, err := s.replace(t, nil)
			replaced(s, kept, err)
		}
	}

	// The server has copied the new file to its name, and has not deleted the temporary one yet.
	s := newScene(t, webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" || !strings.HasSuffix(r.URL.Path, ".partial") {
			return false
		}
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(folderOf(r.URL.Path)), "a.txt"), []byte(theNew), 0o600); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	}))
	link(s)
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	replaced(s, kept, err)

	// If this engine has sent nothing, the old file was there or not, and there is no link to look for.
	s = newScene(t, webDAV(t, nil))
	if err := os.Remove(s.onDisk("a.txt")); err != nil {
		t.Fatal(err)
	}
	s.old.Ask = true
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != queue.ErrNotMoved || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	s.old.Ask = false
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); err != nil || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
}

// Somebody takes the old file out of the trash at once. The server has said that it was there.
func TestReplaceWithoutTheOldFile(t *testing.T) {
	onEachServer(t, func(t *testing.T, kind string, f *faults, s *scene) {
		isGone := false
		f.before = func(int) {
			if !isGone {
				isGone = os.Remove(s.onDisk(s.place())) == nil
			}
		}
		f.arm(t, nil)
		kept, err := s.replace(t, nil)
		// Only SFTP servers show every link, so only there it is certainly gone.
		showsLinks := kind == "openssh" || kind == "sftp"
		if err != nil || kept.Old != nil || kept.Unseen == showsLinks || !strings.Contains(kept.Warning, s.old.Place) || !isGone {
			t.Errorf("%+v, %v", kept, err)
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew})
	})
}

// The disk of an FTP server can have two names that differ only in case. The one that nobody has chosen is not in the
// way of the other, whatever becomes of an answer.
func TestReplaceBesideAnotherSpelling(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		renames   map[int]fate
		refuse    []int
		isStopped bool // the engine, between the renames
	}{
		"without a fault": {}, "first answer": {renames: map[int]fate{1: mute}}, "second answer": {renames: map[int]fate{2: mute}},
		"second rename": {renames: map[int]fate{2: lost}}, "stopped": {isStopped: true}, "refused": {refuse: []int{2}},
	} {
		if system.GOOS == "darwin" {
			break // the disk cannot have both names
		}
		f := &faults{renames: test.renames, refuse: test.refuse}
		s := newFaultyScene(t, faultyServers["ftp"](t, f), f)
		s.write("A.TXT", theirText)
		if test.isStopped {
			if err := os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())); err != nil {
				t.Fatal(err)
			}
			s.restart()
		}
		f.arm(t, nil)
		kept, err := s.replace(t, nil)
		want := map[string]string{"A.TXT": theirText, "a.txt": theNew, s.place(): theOld}
		if test.refuse != nil {
			want = map[string]string{"A.TXT": theirText, "a.txt": theOld, s.temp(): theNew}
			if !errors.As(err, new(*queue.Refused)) && !errors.Is(err, queue.ErrCannotMove) || kept != (queue.Kept{}) {
				t.Errorf("%s: %+v, %v", name, kept, err)
			}
		} else if err != nil || kept.Old == nil {
			t.Errorf("%s: %+v, %v", name, kept, err)
		}
		s.wantFiles(t, want)
	}

	// If the disk takes them for the same, somebody has made the file again.
	s := newScene(t, ftpServer(t, ftpConfig{ignoresCase: true}))
	if err := os.Rename(s.onDisk("a.txt"), s.onDisk(s.place())); err != nil {
		t.Fatal(err)
	}
	s.write("A.TXT", theirText)
	s.restart()
	if kept, err := s.replace(t, nil); err != queue.ErrExists || kept.Old == nil {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"A.TXT": theirText, s.temp(): theNew, s.place(): theOld})
}

// Samba finds the second one as soon as the first one is away. Then nothing can get the name any more, neither the
// new file nor the old one. So nothing is touched.
func TestReplaceATwinOnSMB(t *testing.T) {
	t.Parallel()
	to, source := smbShare(t, "data", nil), localDisk(t)
	source.write("x", theNew)
	to.write("d 2/a.txt", "in a folder that a pattern for the third one would find")
	for _, path := range []string{"a.txt", "d/Übung [1].txt", "d [2]/a.txt", "d/2026-12-25"} {
		to.write(path, theOld)
		files := New(runtime)
		folder, err := files.TrashFolder(t.Context(), to.at(folderOf(path)), "op1")
		if err != nil {
			t.Fatal(err)
		}
		u := newUpload(t, files, source.at("x"), to.at(path))
		u.Replaces = true
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		old := queue.Old{Place: below(folder, nameOf(path))}
		if twin := below(folderOf(path), strings.ToUpper(nameOf(path))); nameOf(twin) != nameOf(path) {
			to.write(strings.TrimPrefix(twin, "/"), theirText)
			before := tree(t, to.root)
			kept, err := files.Replace(t.Context(), u, r, old)
			if refused := (*queue.Refused)(nil); !errors.As(err, &refused) || !refused.Lasting || kept != (queue.Kept{}) {
				t.Errorf("%s: %+v, %v", path, kept, err)
			}
			next := newUpload(t, files, source.at("x"), u.Target)
			next.Replaces = true
			if _, err := files.Upload(t.Context(), next, ignore); err != queue.ErrExists {
				t.Errorf("%s: got error %v, want ErrExists", path, err)
			}
			wantTree(t, to.root, before)
			if err := os.Remove(filepath.Join(to.root, twin)); err != nil {
				t.Fatal(err)
			}
		}
		if kept, err := files.Replace(t.Context(), u, r, old); err != nil || kept.Old == nil {
			t.Errorf("%s: %+v, %v", path, kept, err)
		}
		to.wantFile(t, path, theNew)
		to.wantFile(t, old.Place, theOld)
	}
}

// All old files of one folder go to the same place. If the server listed them for each new one, a folder with many
// files would take hours.
func TestReplaceListsNoTrash(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(t *testing.T, onList func(path string)) *target{
		"WebDAV": func(t *testing.T, onList func(path string)) *target {
			return webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
				if r.Method == "PROPFIND" && r.Header.Get("Depth") != "0" {
					onList(r.URL.Path)
				}
				return false
			})
		},
		"proftpd":   func(t *testing.T, onList func(path string)) *target { return ftpThatTells(t, "proftpd", onList) },
		"pure-ftpd": func(t *testing.T, onList func(path string)) *target { return ftpThatTells(t, "pure-ftpd", onList) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var lists atomic.Int32
			s := newScene(t, start(t, func(path string) {
				if leadsToTheTrash(path) {
					lists.Add(1)
				}
			}))
			lists.Store(0)
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			s.wantReplaced(t, kept, err)
			if n := lists.Load(); n != 0 {
				t.Errorf("the server has listed the trash %d times", n)
			}
		})
	}
}

// leadsToTheTrash reports whether a path leads into a trash. On some FTP servers, its name has no dot.
func leadsToTheTrash(path string) bool {
	return strings.Contains(path, "/"+strings.TrimPrefix(queue.TrashName, ".")) || strings.Contains(path, queue.TrashName)
}

// ftpThatTells starts an FTP server that knows facts about a single file, and tells which folders are listed.
func ftpThatTells(t *testing.T, kind string, onList func(path string)) *target {
	return ftpServer(t, ftpConfig{facts: kind, before: func(command, argument string) string {
		if command == "MLSD" || command == "LIST" {
			onList(argument)
		}
		return ""
	}})
}

// The facts about a file that somebody may start, and about a link, are the same on ProFTPD. So there the list has to tell them apart.
func TestReplaceAFileThatCouldBeALink(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"proftpd", "pure-ftpd"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var lists atomic.Int32
			s := newScene(t, ftpThatTells(t, kind, func(string) { lists.Add(1) }))
			if err := os.Chmod(s.onDisk("a.txt"), 0o700); err != nil {
				t.Fatal(err)
			}
			lists.Store(0)
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			s.wantReplaced(t, kept, err)
			if lists.Load() == 0 {
				t.Error("nobody has looked whether it is a link")
			}
		})
		t.Run(kind+", exchanged by a link", func(t *testing.T) {
			t.Parallel()
			var s *scene
			var isDone atomic.Bool
			s = newScene(t, ftpServer(t, ftpConfig{facts: kind, before: func(command, argument string) string {
				if command == "RNTO" && leadsToTheTrash(argument) && !isDone.Swap(true) {
					// In the last moment, somebody puts a link to a file of the same size and time in the place of the old one.
					if err := errors.Join(os.Rename(s.onDisk("a.txt"), s.onDisk("other")), os.Symlink(s.onDisk("other"), s.onDisk("a.txt"))); err != nil {
						t.Error(err)
					}
				}
				return ""
			}}))
			_, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			if wire.CodeOf(err) != wire.CodeChanged {
				t.Errorf("the link counts as the old file: %v", err)
			}
			if leadsTo, err := os.Readlink(s.onDisk("a.txt")); leadsTo != s.onDisk("other") {
				t.Errorf("the link is not back at its place: %q, %v", leadsTo, err)
			}
		})
	}
}

// A server that copies a file to rename it can give it another time. It is the old file all the same.
func TestReplaceWithAnotherTime(t *testing.T) {
	t.Parallel()
	s := newScene(t, webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" || strings.HasSuffix(r.URL.Path, ".partial") {
			return false
		}
		_, to, _ := strings.Cut(r.Header.Get("Destination"), r.Host)
		from, place := filepath.Join(root, filepath.FromSlash(r.URL.Path)), filepath.Join(root, filepath.FromSlash(to))
		content, err := os.ReadFile(from)
		if err := errors.Join(err, os.WriteFile(place, content, 0o600), os.Remove(from)); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		return true
	}))
	kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
	s.wantReplaced(t, kept, err)
}

// What the queue would take for an answer must not be in an error after which nobody knows.
func TestOpenEnd(t *testing.T) {
	for _, err := range []error{
		wire.Errorf(wire.CodePathNotFound, "x"), wire.Errorf(wire.CodeChanged, "x"), cannotMove("x"), refuse(wire.CodeInUse, "x"),
		wire.Errorf(wire.CodeRemoteError, "%w", queue.ErrExists), &rcl.OpenError{Connection: "c", Err: wire.Errorf(wire.CodeRemoteDenied, "x")},
	} {
		if got := openEnd(err); isAnswer(got) || errors.As(got, new(refusal)) || errors.As(got, new(*rcl.OpenError)) || got.Error() == "" {
			t.Errorf("%v became %v", err, got)
		}
	}
	if !errors.Is(openEnd(errAtWork), queue.ErrAtWork) {
		t.Error("nobody waits")
	}
}

// What an upload has learned is kept as long as somebody can need it, and no longer.
func TestReplaceForgets(t *testing.T) {
	t.Parallel()
	if i := (&item{late: late{what: takeBack, since: time.Now()}}); !i.isNeeded() {
		t.Error("a rename that can still happen is forgotten")
	}
	f := &faults{renames: map[int]fate{1: lost}}
	s := newScene(t, faultyServers["webdav"](t, f))
	f.arm(t, nil)
	if kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old); isAnswer(err) || kept != (queue.Kept{}) {
		t.Errorf("%+v, %v", kept, err)
	}
	if len(s.files.items) != 1 {
		t.Error("the rename is forgotten")
	}
	if err := s.files.Discard(t.Context(), s.u); err != nil {
		t.Error(err)
	}
	if n := len(s.files.items); n != 0 {
		t.Errorf("%d uploads are remembered", n)
	}
}
