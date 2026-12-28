package transfer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/object"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A server that starts again can lose what it has not written to its disk yet. rclone sends a lost question again by itself, so
// only the time shows that the server can have been away.

// age makes the proof of an upload as old as if the server had been away.
func age(files *Files, u queue.Upload) {
	files.mu.Lock()
	defer files.mu.Unlock()
	files.items[u.Item].proven = wallClock().Add(-time.Minute)
}

// lose writes what is left of a file after the server has started again. Its time stays.
func (s *scene) lose(t testing.TB, name, content string) {
	info, err := os.Stat(s.onDisk(name))
	if err != nil {
		t.Error(err)
		return
	}
	s.write(name, content)
	if err := os.Chtimes(s.onDisk(name), info.ModTime(), info.ModTime()); err != nil {
		t.Error(err)
	}
}

// The server is away at one of the requests of Commit. A damaged copy does not count as done, whenever that was, and a good one
// is read once more under its name.
func TestCommitWhileTheServerIsAway(t *testing.T) {
	for server, make := range faultyServers {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			// commit lets the server be away at a request, or never. Then that gets lost, or only its answer.
			commit := func(at int, is fate, content string) (s *scene, requests []string, err error) {
				f := &faults{}
				s = newScene(t, make(t, f))
				if err := os.Remove(s.onDisk("a.txt")); err != nil {
					t.Fatal(err)
				}
				f.before = func(n int) {
					if n != at {
						return
					}
					age(s.files, s.u)
					for name := range s.inFolder(t) { // it has the one name or the other
						s.lose(t, name, content)
					}
				}
				f.arm(t, map[int]fate{at: is})
				for range 10 { // FTP and SMB say that the connection was lost, and the queue calls again
					if err = s.files.Commit(t.Context(), s.u, s.r); !wire.CodeOf(err).Retryable() || errors.Is(err, queue.ErrDamaged) {
						break
					}
				}
				f.disarm()
				return s, f.requests(), err
			}
			_, requests, err := commit(0, fine, theNew)
			if err != nil {
				t.Fatal(err)
			}
			for at, request := range requests {
				if at++; request == "EPSV" {
					continue // see eachFault
				}
				for _, is := range []fate{fine, lost, mute} {
					s, _, err := commit(at, is, theNew)
					if err != nil {
						t.Errorf("%d %s, %d: %v", at, request, is, err)
					}
					s.wantFiles(t, map[string]string{"a.txt": theNew})

					s, _, err = commit(at, is, damaged)
					_, isNamed := s.inFolder(t)["a.txt"]
					switch {
					case isNamed && wire.CodeOf(err) == wire.CodeChanged:
						for range 2 { // the next call says the same, also after a restart of the engine
							wantCode(t, s.files.Commit(t.Context(), s.u, s.r), wire.CodeChanged)
							s.restart()
						}
						s.wantFiles(t, map[string]string{"a.txt": damaged})
					case !isNamed && errors.Is(err, queue.ErrDamaged):
					default:
						t.Errorf("%d %s, %d: got error %v, and the copy has its name: %v", at, request, is, err, isNamed)
					}
				}
			}
		})
	}
}

// The server says that the copy has its name, but does not show it yet, or has lost the rename in a restart. The copy is good, so
// nobody makes another one: the next call finds it, whatever the age of its proof is.
func TestCommitThatIsNotSeenAtOnce(t *testing.T) {
	for server, make := range faultyServers {
		for _, isLate := range []bool{true, false} {
			for _, isOld := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, late %v, old %v", server, isLate, isOld), func(t *testing.T) {
					t.Parallel()
					f := &faults{}
					s := newScene(t, make(t, f))
					if err := os.Remove(s.onDisk("a.txt")); err != nil {
						t.Fatal(err)
					}
					aside := s.onDisk(s.temp())
					if isLate {
						aside = filepath.Join(t.TempDir(), "a.txt")
					}
					isAway, rename := false, func(from, to string) {
						if err := os.Rename(from, to); err != nil {
							t.Error(err)
						}
					}
					f.before = func(int) {
						if _, err := os.Stat(s.onDisk("a.txt")); err != nil || isAway {
							return
						}
						if isAway = true; isOld {
							age(s.files, s.u)
						}
						rename(s.onDisk("a.txt"), aside)
					}
					f.arm(t, nil)
					err := s.files.Commit(t.Context(), s.u, s.r)
					if wantCode(t, err, wire.CodeRemoteError); errors.Is(err, queue.ErrDamaged) || !isAway {
						t.Fatalf("got error %v", err)
					}
					f.disarm()
					if isLate {
						rename(aside, s.onDisk("a.txt"))
					}
					if err := s.files.Commit(t.Context(), s.u, s.r); err != nil {
						t.Errorf("the next call: %v", err)
					}
					s.wantFiles(t, map[string]string{"a.txt": theNew})
				})
			}
		}
	}
}

// Nobody waits any more when a slow rename ends well, and then the server loses the content. The next call still knows that the copy
// had its name, and does not take what is there for a file of somebody else.
func TestCommitThatEndsWhenNobodyWaits(t *testing.T) {
	t.Parallel()
	f := &faults{}
	s := newScene(t, faultyServers["openssh"](t, f))
	if err := os.Remove(s.onDisk("a.txt")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	f.beforeRename = func(int) {
		cancel()
		<-release
	}
	f.arm(t, nil)
	if err := s.files.Commit(ctx, s.u, s.r); err == nil {
		t.Fatal("somebody has waited")
	}
	close(release)
	for s.files.isBusy(s.u.Item) {
		time.Sleep(time.Millisecond)
	}
	s.wantFiles(t, map[string]string{"a.txt": theNew})
	s.lose(t, "a.txt", damaged)
	wantCode(t, s.files.Commit(t.Context(), s.u, s.r), wire.CodeChanged)
	if err := s.files.Discard(t.Context(), s.u); err != nil || len(s.files.items) != 0 {
		t.Errorf("%v, and %d uploads are remembered", err, len(s.files.items))
	}
}

// After the rename, the server answers none of the questions about the final name any more, from the first one on or from a later one.
// The error says that the copy can have its name. If its proof is old, the last question reads it.
func TestCommitThatCannotReadTheName(t *testing.T) {
	for _, isOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("old %v", isOld), func(t *testing.T) {
			t.Parallel()
			for from, isRefused := 1, true; isRefused; from++ {
				var files *Files
				var u queue.Upload
				isNamed, asked := false, 0
				source := localDisk(t)
				source.write("a", theNew)
				to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool { // one after the other
					switch {
					case r.Method == "MOVE":
						if isNamed = true; isOld {
							age(files, u)
						}
						return false
					case !isNamed || r.URL.Path != "/a":
						return false
					}
					if asked++; asked < from {
						return false
					}
					w.WriteHeader(http.StatusForbidden)
					return true
				})
				files = New(runtime)
				u = newUpload(t, files, source.at("a"), to.at("a"))
				r, err := files.Upload(t.Context(), u, ignore)
				if err != nil {
					t.Fatal(err)
				}
				err = files.Commit(t.Context(), u, r)
				if isRefused = asked >= from; !isRefused && err != nil {
					t.Error(err)
				}
				if isRefused && (wire.CodeOf(err) != wire.CodeRemoteDenied || !errors.As(err, new(queue.Unproven))) {
					t.Errorf("refused from question %d on, it does not say that the copy can have its name: %v", from, err)
				}
				to.wantFile(t, "a", theNew)
			}
		})
	}
}

// The same after the second rename of a replacement: the temporary file is gone then, so the new version can have the name.
func TestReplaceThatCannotReadTheName(t *testing.T) {
	for _, isOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("old %v", isOld), func(t *testing.T) {
			t.Parallel()
			for from, isRefused := 1, true; isRefused; from++ {
				var s *scene
				isNamed, asked := false, 0
				s = newScene(t, webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool { // one after the other
					switch {
					case s == nil:
						return false
					case r.Method == "MOVE" && strings.HasSuffix(r.Header.Get("Destination"), "/"+s.folder+"/a.txt"):
						if isNamed = true; isOld {
							age(s.files, s.u)
						}
						return false
					case !isNamed || r.URL.Path != "/"+s.folder+"/a.txt":
						return false
					}
					if asked++; asked < from {
						return false
					}
					w.WriteHeader(http.StatusForbidden)
					return true
				}))
				_, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
				if isRefused = asked >= from; !isRefused && err != nil {
					t.Error(err)
				}
				if isRefused && (wire.CodeOf(err) != wire.CodeRemoteDenied || !errors.As(err, new(queue.Unproven))) {
					t.Errorf("refused from question %d on, it does not say that the new version can have its name: %v", from, err)
				}
				s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld})
			}
		})
	}
}

// The same during the second rename of a replacement. The old file stays in the trash, and the answer says so.
func TestReplaceWhileTheServerIsAway(t *testing.T) {
	for server, make := range faultyServers {
		for _, content := range []string{theNew, damaged} {
			t.Run(server+", "+content, func(t *testing.T) {
				t.Parallel()
				f := &faults{}
				s := newScene(t, make(t, f))
				f.beforeRename = func(n int) {
					if n == 2 {
						age(s.files, s.u)
						s.lose(t, s.temp(), content)
					}
				}
				f.arm(t, nil)
				kept, err := s.replace(t, f)
				if content == theNew {
					s.wantReplaced(t, kept, err)
					return
				}
				if wire.CodeOf(err) != wire.CodeChanged || kept.Old == nil || kept.Old.Path != s.old.Place {
					t.Errorf("%+v, %v", kept, err)
				}
				s.wantFiles(t, map[string]string{"a.txt": damaged, s.place(): theOld})
			})
		}
	}
}

// A large file is not read between the two renames, because the name is free meanwhile. So it is read after them.
func TestReplaceWithALargeFileWhileTheServerIsAway(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", text(readsSoon+1))
	var files *Files
	var u queue.Upload
	var isOn, isAway atomic.Bool
	var moves atomic.Int32
	to := webDAV(t, func(root string, _ http.ResponseWriter, r *http.Request) bool {
		switch {
		case !isOn.Load():
		case r.Method == "MOVE":
			moves.Add(1)
		case moves.Load() == 1 && isAway.CompareAndSwap(false, true):
			age(files, u)
			f, err := os.OpenFile(filepath.Join(root, partial(u)), os.O_WRONLY, 0)
			if err == nil {
				_, err = f.WriteAt([]byte("damaged"), readsSoon/2)
				err = errors.Join(err, f.Close())
			}
			if err != nil {
				t.Error(err)
			}
			panic(http.ErrAbortHandler) // rclone sends it again
		}
		return false
	})
	to.write("d/a", theOld)
	files = New(runtime)
	folder, err := files.TrashFolder(t.Context(), to.at("d"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	u = newUpload(t, files, source.at("a"), to.at("d/a"))
	u.Replaces = true
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	isOn.Store(true)
	kept, err := files.Replace(t.Context(), u, r, queue.Old{Place: folder + "/a"})
	if wire.CodeOf(err) != wire.CodeChanged || kept.Old == nil || !isAway.Load() {
		t.Errorf("%+v, %v", kept, err)
	}
	to.wantFile(t, folder+"/a", theOld)
}

// tornFile is a file in memory whose server is away in the middle of the first reading. The second one begins after a pause.
type tornFile struct {
	*object.MemoryObject
	pause     time.Duration
	isDamaged bool // the server has lost something in the pause
	opened    int
}

func (f *tornFile) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	in, err := f.MemoryObject.Open(ctx, options...)
	switch f.opened++; f.opened {
	case 1:
		return io.NopCloser(io.MultiReader(io.LimitReader(in, 2<<20), iotest.ErrReader(io.ErrUnexpectedEOF))), err
	case 2:
		if time.Sleep(f.pause); f.isDamaged {
			copy(f.Content(), "damaged")
		}
	}
	return in, err
}

// While a copy is read back, the connection is lost and rclone goes on where it was. If the server was away for so long that it can
// have started again, the first part is read again too. Only the pause takes any time here, however slow the computer is.
func TestReadBackWhileTheServerIsAway(t *testing.T) {
	whole := text(3 << 20)
	var b *rcl.Backend // only its kind counts here
	err := runtime.Use(t.Context(), []string{localDisk(t).id}, func(_ context.Context, all []*rcl.Backend) error {
		b = all[0]
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		pause     time.Duration
		isDamaged bool
		opened    int
	}{
		"for a moment": {commitSoon, false, 2}, "for long": {commitSoon + time.Millisecond, false, 3}, "for long, with a loss": {commitSoon + time.Millisecond, true, 3},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				file := &tornFile{MemoryObject: object.NewMemoryObject("a", time.Now(), []byte(whole)), pause: test.pause, isDamaged: test.isDamaged}
				got, err := readBack(t.Context(), b, file)
				if err != nil {
					t.Fatal(err)
				}
				if isGood := got.sums[proof] == fmt.Sprintf("%x", sha256.Sum256([]byte(whole))); isGood == test.isDamaged || got.size != int64(len(whole)) {
					t.Errorf("read %d bytes, and they are good: %v", got.size, isGood)
				}
				if file.opened != test.opened {
					t.Errorf("it was opened %d times, want %d", file.opened, test.opened)
				}
			})
		})
	}
}

// A connection that keeps a file in parts opens each of them by itself, so nobody hears of a second try. Only the time tells that the
// server can have started again.
func TestReadBackOfPartsWhileTheServerIsAway(t *testing.T) {
	const part = 1 << 20
	content := text(3 * part)
	for _, isDamaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged %v", isDamaged), func(t *testing.T) {
			t.Parallel()
			source := localDisk(t)
			source.write("a", content)
			var reads atomic.Int32 // of the last part
			below := webDAV(t, func(root string, _ http.ResponseWriter, r *http.Request) bool {
				first, isLast := strings.CutSuffix(r.URL.Path, "_chunk.003")
				if r.Method != http.MethodGet || !isLast || reads.Add(1) != 1 {
					return false
				}
				if isDamaged {
					f, err := os.OpenFile(filepath.Join(root, filepath.FromSlash(first+"_chunk.001")), os.O_WRONLY, 0)
					if err == nil {
						_, err = f.WriteAt([]byte("damaged"), 0)
						err = errors.Join(err, f.Close())
					}
					if err != nil {
						t.Error(err)
					}
				}
				time.Sleep(commitSoon + time.Second)
				panic(http.ErrAbortHandler) // rclone sends it again
			})
			to := throughRclone(t, connect(t, "chunker", "", map[string]string{"remote": below.id + ":", "chunk_size": "1Mi"}))
			files := New(runtime)
			u := newUpload(t, files, source.at("a"), to.at("a"))
			_, err := files.Upload(t.Context(), u, ignore)
			if isDamaged != errors.Is(err, errDiffers) || !isDamaged && err != nil {
				t.Errorf("got error %v", err)
			}
			if n := reads.Load(); n < 3 { // the first try, the second one, and all of the file once more. A slow computer can need more
				t.Errorf("the last part was read %d times", n)
			}
		})
	}
}

// The proof is as old as the end of the reading, however long the look at the source takes after it.
func TestProofIsNotNewerThanTheReading(t *testing.T) {
	t.Parallel()
	var hasRead atomic.Bool
	var mu sync.Mutex
	var looked time.Time
	source := webDAV(t, func(string, http.ResponseWriter, *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if hasRead.Load() && looked.IsZero() {
			looked = wallClock()
		}
		return false
	})
	source.write("a", theNew)
	to := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet {
			hasRead.Store(true)
		}
		return false
	})
	files := New(runtime)
	u := newUpload(t, files, source.at("a"), to.at("a"))
	if _, err := files.Upload(t.Context(), u, ignore); err != nil {
		t.Fatal(err)
	}
	if proven := files.items[u.Item].proven; looked.IsZero() || proven.After(looked) {
		t.Errorf("the proof is from %v, and the source was looked at from %v on", proven, looked)
	}
}
