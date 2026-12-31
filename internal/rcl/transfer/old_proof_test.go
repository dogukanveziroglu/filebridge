package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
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
					if wantCode(t, err, wire.CodeRemoteError); errors.Is(err, queue.ErrDamaged) || isLate && !isUnproven(err) || !isAway {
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

// silence is a server that answers no question any more after the copy has got its name: none about the name, or none at all,
// from the first one on or from a later one. The answer to the rename can be lost too, or be wrong: if a gateway sends the request
// once more, the second one finds nothing to rename.
type silence struct {
	onlyName bool
	answer   string // to the rename: right, none or wrong
	from     int    // the number of the first question without an answer
	asked    int
	isNamed  bool
}

// handle is a handler for webDAV, for the copy that gets a name. onNamed is called when it has that.
func (q *silence) handle(root, name string, onNamed func(), w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.Method == "MOVE" && strings.HasSuffix(r.Header.Get("Destination"), name) && strings.HasSuffix(r.URL.Path, ".partial") && !q.isNamed:
		q.isNamed = true
		onNamed()
		if q.answer == "right" || os.Rename(filepath.Join(root, filepath.FromSlash(r.URL.Path)), filepath.Join(root, filepath.FromSlash(name))) != nil {
			return false
		}
		if q.answer == "none" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNotFound)
		return true
	case !q.isNamed, q.onlyName && r.URL.Path != name:
		return false
	}
	if q.asked++; q.asked < q.from {
		return false
	}
	w.WriteHeader(http.StatusForbidden)
	return true
}

// isUnproven reports whether an error says that the copy can have its name. Its text is for the user, and has no code of the program.
func isUnproven(err error) bool {
	return errors.As(err, new(queue.Unproven)) && !regexp.MustCompile(`[a-z]_[a-z_]+: `).MatchString(textOf(err))
}

// eachSilence calls fn until all questions have got an answer. fn sends them, and returns the error.
func eachSilence(t *testing.T, fn func(t *testing.T, q *silence, isOld bool) error) {
	for _, onlyName := range []bool{true, false} {
		for _, answer := range []string{"right", "none", "wrong"} {
			for _, isOld := range []bool{false, true} { // the last question reads the file then
				t.Run(fmt.Sprintf("only the name %v, answer %s, old %v", onlyName, answer, isOld), func(t *testing.T) {
					t.Parallel()
					for from, isRefused := 1, true; isRefused; from++ {
						q := &silence{onlyName: onlyName, answer: answer, from: from}
						err := fn(t, q, isOld)
						if isRefused = q.asked >= from; !isRefused && err != nil {
							t.Error(err)
						}
						if isRefused && !isUnproven(err) {
							t.Errorf("refused from question %d on, it does not say that the copy can have its name: %v", from, err)
						}
					}
				})
			}
		}
	}
}

// Nobody can look at the copy after its rename, or not at everything that tells where it is. The error says that it can have its name,
// and so does that of the next call, also after a restart of the engine.
func TestCommitThatCannotReadTheName(t *testing.T) {
	eachSilence(t, func(t *testing.T, q *silence, isOld bool) error {
		var files *Files
		var u queue.Upload
		source := localDisk(t)
		source.write("a", theNew)
		to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool { // one after the other
			return q.handle(root, "/a", func() {
				if isOld {
					age(files, u)
				}
			}, w, r)
		})
		files = New(runtime)
		u = newUpload(t, files, source.at("a"), to.at("a"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		err = files.Commit(t.Context(), u, r)
		for _, next := range []*Files{files, New(runtime)} {
			if q.asked < q.from {
				break
			}
			if err := next.Commit(t.Context(), u, r); !isUnproven(err) || wire.CodeOf(err) != wire.CodeRemoteDenied {
				t.Errorf("refused from question %d on, the next call does not say that the copy can have its name: %v", q.from, err)
			}
		}
		to.wantFile(t, "a", theNew)
		return err
	})
}

// The same after the second rename of a replacement.
func TestReplaceThatCannotReadTheName(t *testing.T) {
	eachSilence(t, func(t *testing.T, q *silence, isOld bool) error {
		var s *scene
		s = newScene(t, webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool { // one after the other
			return s != nil && q.handle(root, "/"+s.folder+"/a.txt", func() {
				if isOld {
					age(s.files, s.u)
				}
			}, w, r)
		}))
		_, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		for range 2 {
			if q.asked < q.from {
				break
			}
			if _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !isUnproven(err) || wire.CodeOf(err) != wire.CodeRemoteDenied {
				t.Errorf("refused from question %d on, the next call does not say that the copy can have its name: %v", q.from, err)
			}
			s.restart()
		}
		s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld})
		return err
	})
}

// Somebody has moved the folder of the copy right after its rename, whose answer is lost. The text says that without a code.
func TestCommitIntoAFolderThatHasMoved(t *testing.T) {
	t.Parallel()
	f := &faults{}
	s := newScene(t, faultyServers["webdav"](t, f))
	if err := os.Remove(s.onDisk("a.txt")); err != nil {
		t.Fatal(err)
	}
	isMoved := false
	f.before = func(int) {
		if _, err := os.Stat(s.onDisk("a.txt")); err == nil && !isMoved {
			isMoved = true
			if err := os.Rename(s.onDisk(""), filepath.Join(t.TempDir(), "moved")); err != nil {
				t.Error(err)
			}
		}
	}
	f.arm(t, nil)
	if err := s.files.Commit(t.Context(), s.u, s.r); !isMoved || !isUnproven(err) {
		t.Errorf("got error %v", err)
	}
	f.disarm()
	if err := s.files.Commit(t.Context(), s.u, s.r); !isUnproven(err) || wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("the next call: %v", err)
	}
}

// The last rename has worked, and then the server lets nobody in any more, so that the connection cannot even be opened once more. The
// copy can still have its name, also after a restart of the engine. If no rename was ever sent, it certainly does not.
func TestNameOfACopyBehindAClosedDoor(t *testing.T) {
	for _, replaces := range []bool{false, true} {
		for _, isNamed := range []bool{true, false} {
			t.Run(fmt.Sprintf("replaces %v, named %v", replaces, isNamed), func(t *testing.T) {
				t.Parallel()
				var s *scene
				isClosed, root := false, t.TempDir()
				if err := os.Mkdir(filepath.Join(root, "home"), 0o755); err != nil {
					t.Fatal(err)
				}
				s = newScene(t, webDAVIn(t, root, "home", func(_ string, w http.ResponseWriter, r *http.Request) bool { // one after the other
					if isClosed {
						w.WriteHeader(http.StatusForbidden)
						return true
					}
					isClosed = s != nil && r.Method == "MOVE" && strings.HasSuffix(r.URL.Path, ".partial")
					return false
				}))
				call := func() error { _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); return err }
				if !replaces {
					if err := os.Remove(s.onDisk("a.txt")); err != nil {
						t.Fatal(err)
					}
					call = func() error { return s.files.Commit(t.Context(), s.u, s.r) }
				}
				if isNamed {
					if err := call(); !isUnproven(err) {
						t.Errorf("the first call: %v", err)
					}
				}
				isClosed = true
				for _, isRestarted := range []bool{false, true} {
					if isRestarted {
						s.restart()
					}
					runtime.Invalidate(s.to.id)
					err := call()
					if wantCode(t, err, wire.CodeRemoteDenied); !strings.Contains(err.Error(), "read metadata") || isUnproven(err) != (isNamed || isRestarted) {
						t.Errorf("restarted %v: got error %v", isRestarted, err)
					}
				}
			})
		}
	}
}

// To prove a copy once more, the engine reads it through its lens. The same file is renamed after that, and the backend below knows it still.
func TestCommitWithAnOldProofBehindALens(t *testing.T) {
	below := map[string]*target{"webdav": webDAV(t, nil), "ftp": ftpServer(t, ftpConfig{}), "smb": smbShare(t, "data", nil)}
	place := func(g *target) string {
		saved, err := connections.Connection(g.id)
		if err != nil {
			t.Fatal(err)
		}
		return g.id + ":" + saved.Root
	}
	password := obscure.MustObscure("crypt-pass-1")
	dav := place(below["webdav"])
	for _, name := range []string{"one", "two", "three", "four"} {
		folder(t, below["webdav"].root, name)
	}
	for name, options := range map[string]map[string]string{
		"crypt over webdav":       {"type": "crypt", "remote": dav + "/one", "password": password},
		"crypt over ftp":          {"type": "crypt", "remote": place(below["ftp"]), "password": password},
		"crypt over smb":          {"type": "crypt", "remote": place(below["smb"]), "password": password},
		"crypt over crypt":        {"type": "crypt", "remote": connect(t, "crypt", "", map[string]string{"remote": dav + "/two", "password": password}) + ":", "password": password},
		"chunker over webdav":     {"type": "chunker", "remote": dav + "/three", "chunk_size": "4"},
		"compress over webdav":    {"type": "compress", "remote": dav + "/four"},
		"union of webdav and ftp": {"type": "union", "upstreams": dav + " " + place(below["ftp"])},
	} {
		t.Run(name, func(t *testing.T) {
			typ := options["type"]
			delete(options, "type")
			lens := throughRclone(t, connect(t, typ, "", options))
			disk, files := localDisk(t), New(runtime)
			disk.write("a.txt", "the content")
			u := newUpload(t, files, disk.at("a.txt"), lens.at("a.txt"))
			r, err := files.Upload(t.Context(), u, ignore)
			if err != nil {
				t.Fatal(err)
			}
			age(files, u)
			if err := files.Commit(t.Context(), u, r); err != nil {
				t.Error(err)
			}
			lens.wantFile(t, "a.txt", "the content")
		})
	}
}

// The server has renamed the copy at the last try, but has only a part of it, or a gateway does not know how the rename has ended and
// the copy still has its old name. So it can have its final name without its content, and the error says so.
func TestCommitWithoutAProofAtTheEnd(t *testing.T) {
	for _, isLate := range []bool{false, true} {
		t.Run(fmt.Sprintf("late %v", isLate), func(t *testing.T) {
			t.Parallel()
			var s *scene
			s = newScene(t, webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
				if s == nil || r.Method != "MOVE" {
					return false
				}
				if isLate {
					w.WriteHeader(http.StatusGatewayTimeout)
					return true
				}
				if err := errors.Join(os.Rename(s.onDisk(s.temp()), s.onDisk("a.txt")), os.Truncate(s.onDisk("a.txt"), 3)); err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusCreated)
				return true
			}))
			if err := os.Remove(s.onDisk("a.txt")); err != nil {
				t.Fatal(err)
			}
			if err := s.files.Commit(t.Context(), s.u, s.r); !isUnproven(err) {
				t.Errorf("got error %v", err)
			}
		})
	}
}

// The server has certainly refused to give the copy its name. So it does not have that, also if nobody can look at anything afterwards.
func TestRefusedRenameIsNoDoubt(t *testing.T) {
	for _, replaces := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaces %v", replaces), func(t *testing.T) {
			t.Parallel()
			var s *scene
			refused, isSilent := 0, false
			s = newScene(t, webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool { // one after the other
				isNew := s != nil && r.Method == "MOVE" && strings.HasSuffix(r.URL.Path, ".partial")
				if isNew {
					refused++
				}
				if isNew || isSilent {
					w.WriteHeader(http.StatusForbidden)
				}
				return isNew || isSilent
			}))
			call := func() error { _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); return err }
			if !replaces {
				if err := os.Remove(s.onDisk("a.txt")); err != nil {
					t.Fatal(err)
				}
				call = func() error { return s.files.Commit(t.Context(), s.u, s.r) }
			}
			for range 2 {
				if err := call(); wire.CodeOf(err) != wire.CodeRemoteDenied || errors.As(err, new(queue.Unproven)) || refused == 0 {
					t.Errorf("silent %v: got error %v", isSilent, err)
				}
				isSilent = true
			}
		})
	}
}

// refusing is a server that does a rename at once or never, and refuses to give a new file its name as long as isOn says so.
func refusing(t testing.TB, isOn *atomic.Bool) *target {
	const rename, extended = 18, 200
	return trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
		from := packet[9:]
		if packet[4] == extended && bytes.Contains(packet, []byte("posix-rename@")) {
			from = from[4+binary.BigEndian.Uint32(from):]
		} else if packet[4] != rename {
			return testssh.Fate{}
		}
		if name := from[4 : 4+binary.BigEndian.Uint32(from)]; isOn.Load() && bytes.HasSuffix(name, []byte(".partial")) {
			packet[4] = extended
			copy(packet[13:], "none")
		}
		return testssh.Fate{}
	}})
}

// The same after a restart. As soon as nothing of the engine before this one can be on its way any more, the refusal counts.
func TestRefusedRenameAfterARestartIsNoDoubt(t *testing.T) {
	for _, replaces := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaces %v", replaces), func(t *testing.T) {
			t.Parallel()
			var isRefusing atomic.Bool
			isRefusing.Store(true)
			s := newScene(t, refusing(t, &isRefusing))
			call := func() error { _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); return err }
			if !replaces {
				if err := os.Remove(s.onDisk("a.txt")); err != nil {
					t.Fatal(err)
				}
				call = func() error { return s.files.Commit(t.Context(), s.u, s.r) }
			}
			isPlain := func(when string, err error) {
				t.Helper()
				if err == nil || errors.Is(err, queue.ErrAtWork) || errors.As(err, new(queue.Unproven)) {
					t.Errorf("%s: got error %v", when, err)
				}
			}
			before := call()
			isPlain("before the restart", before)
			s.restart()
			if err := call(); !errors.Is(err, queue.ErrAtWork) || !replaces && (wire.CodeOf(err) != wire.CodeOf(before) || err.Error() != before.Error()) {
				t.Errorf("right after it: got error %v, and before it %v", err, before)
			}
			s.wait()
			isPlain("later", call())
			isPlain("once more", call())
			isRefusing.Store(false)
			if err := call(); err != nil || s.inFolder(t)["a.txt"] != theNew {
				t.Errorf("%v, and there is %q", err, s.inFolder(t))
			}
		})
	}
}

// Such a rename happens after the first look of the new engine, and the server has lost a part of the copy.
func TestRenameOfTheEngineBefore(t *testing.T) {
	t.Parallel()
	var isRefusing atomic.Bool
	isRefusing.Store(true)
	s := newScene(t, refusing(t, &isRefusing))
	if err := os.Remove(s.onDisk("a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := s.files.Commit(t.Context(), s.u, s.r); err == nil { // which gives it the permissions of a new file
		t.Error("nothing was refused")
	}
	s.restart()
	if err := s.files.Commit(t.Context(), s.u, s.r); !errors.Is(err, queue.ErrAtWork) {
		t.Errorf("got error %v", err)
	}
	if err := errors.Join(os.Rename(s.onDisk(s.temp()), s.onDisk("a.txt")), os.WriteFile(s.onDisk("a.txt"), []byte(damaged), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := s.files.Commit(t.Context(), s.u, s.r); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("a damaged copy is %v", err)
	}
}

// The old file is a link that the server does not show in the trash, and the copy is damaged when it has its name. So neither of the
// two is seen, and what has the name can be the copy.
func TestReplaceALinkWhileTheServerIsAway(t *testing.T) {
	t.Parallel()
	f := &faults{}
	s := newScene(t, faultyServers["webdav"](t, f))
	if err := errors.Join(os.Rename(s.onDisk("a.txt"), s.onDisk("real.txt")), os.Symlink("real.txt", s.onDisk("a.txt"))); err != nil {
		t.Fatal(err)
	}
	s.old.Seen = nil
	f.beforeRename = func(n int) {
		if n == 2 {
			age(s.files, s.u)
			s.lose(t, s.temp(), damaged)
		}
	}
	f.arm(t, nil)
	if _, err := s.files.Replace(t.Context(), s.u, s.r, s.old); !errors.As(err, new(queue.Unproven)) {
		t.Errorf("got error %v", err)
	}
	s.wantFiles(t, map[string]string{"a.txt": damaged, "real.txt": theOld, s.place(): "-> real.txt"})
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
				got, err := readBack(t.Context(), b, file, nil)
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
