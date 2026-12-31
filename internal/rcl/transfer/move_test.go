package transfer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/net/webdav"
)

// everyDisk returns one target of each kind that keeps its files in a folder of this computer. Those
// whose program is not installed are left out.
func everyDisk(t *testing.T, test func(t *testing.T, to *target)) {
	for name, make := range map[string]func(t testing.TB) *target{
		"local":          func(t testing.TB) *target { return localDisk(t) },
		"openssh":        func(t testing.TB) *target { return openSSH(t, nil) },
		"openssh-behind": openSSHBehind,
		"webdav":         func(t testing.TB) *target { return webDAV(t, nil) },
		"ftp":            func(t testing.TB) *target { return ftpServer(t, ftpConfig{}) },
		"smb":            func(t testing.TB) *target { return smbShare(t, "data", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, make(t))
		})
	}
}

// newMove describes a move as the queue would.
func newMove(to *target, from, place string, kind wire.EntryKind) queue.Move {
	return queue.Move{Item: fmt.Sprintf("m%d", number.Add(1)), Connection: to.id, From: from, To: place, Kind: kind}
}

// moveAsForetold moves something, and fails unless CanMove has known before what comes of it, without changing anything.
// root is the folder of the disk with everything. The new place has to be one for which CanMove answers: in the trash
// beside the thing, for example, and not on another disk.
func moveAsForetold(t testing.TB, files *Files, root string, m queue.Move) error {
	t.Helper()
	before := tree(t, root)
	said := files.CanMove(t.Context(), wire.Location{Connection: m.Connection, Path: m.From}, m.Kind)
	wantTree(t, root, before)
	err := files.Move(t.Context(), m)
	if isSame := errors.Is(said, queue.ErrCannotMove) == errors.Is(err, queue.ErrCannotMove) && wire.CodeOf(said) == wire.CodeOf(err); !isSame {
		t.Errorf("%s: before, CanMove has said %v, and then Move %v", m.From, said, err)
	}
	return err
}

func wantTree(t testing.TB, root string, want map[string]string) {
	t.Helper()
	if got := tree(t, root); !maps.Equal(got, want) {
		t.Errorf("on the disk:\n%q\nwant\n%q", got, want)
	}
}

func link(t testing.TB, root, name, to string) {
	t.Helper()
	if err := os.Symlink(to, filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
}

func folder(t testing.TB, root, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
		t.Fatal(err)
	}
}

// wantRefused fails unless the error says for certain that nothing has happened, and why.
func wantRefused(t testing.TB, err error, code wire.Code) {
	t.Helper()
	var refused *queue.Refused
	if !errors.As(err, &refused) || wire.CodeOf(err) != code {
		t.Fatalf("got error %v (%T), want that %s has refused it", err, err, code)
	}
	wantCode(t, err, code)
}

// wantUnclear fails unless nobody can take the error for a proof of anything.
func wantUnclear(t testing.TB, err error) {
	t.Helper()
	if err == nil || errors.As(err, new(*queue.Refused)) || errors.Is(err, queue.ErrExists) || errors.Is(err, queue.ErrCannotMove) ||
		errors.Is(err, queue.ErrPartly) || errors.Is(err, queue.ErrNotMoved) || wire.CodeOf(err) == wire.CodePathNotFound {
		t.Fatalf("got error %v (%T), want one that says that nobody knows", err, err)
	}
	if !errors.As(err, new(*wire.Error)) {
		t.Fatalf("%v is no wire.Error", err)
	}
}

func TestMove(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("docs/a.txt", "A")
		to.write("docs/b‛c #1%20.txt", "B")
		to.write("photos/2024/x.jpg", "X")
		to.write("photos/y.jpg", "Y")
		folder(t, to.root, "empty")
		folder(t, to.root, "new")
		for _, m := range []queue.Move{
			newMove(to, "docs/a.txt", "docs/z.txt", wire.File), // another name
			newMove(to, "docs/z.txt", "new/a.txt", wire.File),  // another folder
			newMove(to, "photos", "new/pictures", wire.Folder),
			newMove(to, "empty", "new/pictures/2024/empty", wire.Folder),
			newMove(to, "new/pictures/y.jpg", "y.jpg", wire.File), // to the root
		} {
			if err := files.Move(t.Context(), m); err != nil {
				t.Fatalf("%s to %s: %v", m.From, m.To, err)
			}
		}
		wantTree(t, to.root, map[string]string{
			"docs/": "", "docs/b‛c #1%20.txt": "B", "new/": "", "new/a.txt": "A", "new/pictures/": "",
			"new/pictures/2024/": "", "new/pictures/2024/x.jpg": "X", "new/pictures/2024/empty/": "", "y.jpg": "Y",
		})
	})
}

// What a server refuses, it refuses again. But if it does not even show the thing, nothing was sent, and that can be bad luck.
func TestMoveThatWasNotSent(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"PROPFIND", "MOVE"} {
		to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			isBad := r.Method == method && r.URL.Path == "/a"
			if isBad {
				w.WriteHeader(http.StatusTeapot)
			}
			return isBad
		})
		to.write("a", "A")
		err := New(runtime).Move(t.Context(), newMove(to, "a", "b", wire.File))
		wantRefused(t, err, wire.CodeRemoteError)
		if refused, _ := errors.AsType[*queue.Refused](err); refused.Lasting || refused.Unsent != (method == "PROPFIND") {
			t.Errorf("%s: got %+v", method, refused)
		}
		wantTree(t, to.root, map[string]string{"a": "A"})
	}
}

func TestMoveReplacesNothing(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("file", "file")
		to.write("folder/x", "X")
		to.write("taken/file", "other")
		to.write("taken/full/y", "Y")
		folder(t, to.root, "taken/empty")
		before := tree(t, to.root)
		for from, kind := range map[string]wire.EntryKind{"file": wire.File, "folder": wire.Folder} {
			for _, name := range []string{"file", "full", "empty"} {
				if err := files.Move(t.Context(), newMove(to, from, "taken/"+name, kind)); err != queue.ErrExists {
					t.Errorf("%s to %s: got error %v, want ErrExists", from, name, err)
				}
			}
		}
		wantTree(t, to.root, before)
	})
}

func TestMoveNothing(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("a", "A")
		to.write("folder/x", "X")
		before := tree(t, to.root)
		isFTP := strings.Contains(t.Name(), "/ftp")
		for _, m := range []queue.Move{
			newMove(to, "gone", "new", wire.File),
			newMove(to, "gone", "folder/new", wire.Folder),
			newMove(to, "gone/deeper", "new", wire.File),
			newMove(to, "a", "gone/a", wire.File), // rclone would make the folder
			newMove(to, "folder", "gone/deeper/folder", wire.Folder),
		} {
			err := files.Move(t.Context(), m)
			if isFTP {
				// Such a server cannot say that something is not there.
				if err == nil || !errors.Is(err, queue.ErrCannotMove) && !errors.As(err, new(*queue.Refused)) {
					t.Errorf("%s to %s: %v", m.From, m.To, err)
				}
				continue
			}
			if wire.CodeOf(err) != wire.CodePathNotFound || errors.As(err, new(*queue.Refused)) {
				t.Errorf("%s to %s: got error %v, want path_not_found", m.From, m.To, err)
			}
		}
		wantRefused(t, files.Move(t.Context(), newMove(to, "folder", "folder/x/y", wire.Folder)), wire.CodeBadRequest)
		wantRefused(t, files.Move(t.Context(), newMove(to, "", "b", wire.Folder)), wire.CodeBadRequest)
		wantRefused(t, files.Move(t.Context(), newMove(to, "a", "../b", wire.File)), wire.CodeBadRequest)
		if err := files.Move(t.Context(), newMove(to, "a", "a", wire.File)); err != nil {
			t.Errorf("to its own place: %v", err)
		}
		wantTree(t, to.root, before)
	})
}

// A link is moved, and never what it leads to. From the trash a relative one leads nowhere, and most
// servers do not show it there.
func TestMoveLinks(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		if name := t.Name(); strings.HasSuffix(name, "/webdav") || strings.HasSuffix(name, "/ftp") {
			t.Skip("this server is made of Go and lists links in its own way")
		}
		files := New(runtime)
		to.write("real/deep/x.txt", "X")
		to.write("real/y.txt", "Y")
		folder(t, to.root, "docs")
		link(t, to.root, "docs/folder", "../real")
		link(t, to.root, "docs/file", "../real/y.txt")
		before := tree(t, to.root)
		trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"folder", "file"} {
			from := "docs/" + name
			entry, err := files.Look(t.Context(), to.at(from))
			if err != nil {
				t.Fatal(err)
			}
			m := newMove(to, from, trash+"/"+name, entry.Kind)
			if err := files.Move(t.Context(), m); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			m.Again = true
			if err := files.Move(t.Context(), m); err != nil {
				t.Errorf("%s, once more: %v", name, err)
			}
		}
		wantTree(t, to.root, map[string]string{
			"real/": "", "real/deep/": "", "real/deep/x.txt": "X", "real/y.txt": "Y", "docs/": "",
			"docs/.filebridge-trash/": "", "docs/.filebridge-trash/op1/": "",
			"docs/.filebridge-trash/op1/folder": "-> ../real", "docs/.filebridge-trash/op1/file": "-> ../real/y.txt",
		})
		for _, name := range []string{"folder", "file"} {
			if err := files.Move(t.Context(), newMove(to, trash+"/"+name, "docs/"+name, wire.Link)); err != nil {
				t.Errorf("%s back: %v", name, err)
			}
		}
		files.Tidy(t.Context(), to.at(trash))
		after := tree(t, to.root)
		delete(after, "docs/.filebridge-trash/") // stays on a server
		if strings.HasSuffix(t.Name(), "/smb") {
			delete(after, "docs/.filebridge-trash/op1/") // see removesOnlyEmpty
		}
		if !maps.Equal(after, before) {
			t.Errorf("%q, want %q", after, before)
		}
	})
}

// A link that leads nowhere has its name too. OpenSSH says that there is nothing, and replaces it if
// another link gets the name. Samba says so too, and what gets the name ends where the link leads to.
func TestMoveKeepsDeadLinks(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil), "smb": smbShare(t, "data", nil)} {
		files := New(runtime)
		to.write("file", "F")
		to.write("folder/x", "X")
		link(t, to.root, "link", "file")
		folder(t, to.root, "new")
		link(t, to.root, "new/dead", "nowhere")
		link(t, to.root, "dead", "nowhere")
		before := tree(t, to.root)
		for from, kind := range map[string]wire.EntryKind{"file": wire.File, "folder": wire.Folder, "link": wire.Link, "dead": wire.Link} {
			if err := files.Move(t.Context(), newMove(to, from, "new/dead", kind)); err != queue.ErrExists {
				t.Errorf("%s, %s: got error %v, want ErrExists", name, from, err)
			}
		}
		wantTree(t, to.root, before)
		if entry, err := files.Look(t.Context(), to.at("dead")); err != nil || entry.Kind != wire.Link {
			t.Errorf("%s: %+v, %v", name, entry, err)
		}
		if err := files.Move(t.Context(), newMove(to, "dead", "new/other", wire.Link)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := tree(t, to.root)["new/other"]; got != "-> nowhere" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// losing returns a target of each kind that can lose the answer to a rename. The server does it before
// or not, as work says.
func losing(t *testing.T, test func(t *testing.T, to *target, renames *atomic.Int32)) {
	for _, works := range []bool{true, false} {
		for name, make := range map[string]func(t testing.TB, renames *atomic.Int32) *target{
			"sftp": func(t testing.TB, renames *atomic.Int32) *target {
				var server *testssh.Server
				var to *target
				to, server = sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
					if method != "Rename" || renames.Add(1) > 1 {
						return do()
					}
					if works {
						_ = do()
					}
					server.DropConnections()
					return nil
				}})
				return to
			},
			"sftp on the way": func(t testing.TB, renames *atomic.Int32) *target {
				var gate *testssh.Server
				to, _ := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
					if method != "Rename" || renames.Add(1) > 1 {
						return do()
					}
					if works {
						_ = do()
					}
					gate.DropConnections()
					return nil
				}})
				gate = putBehind(t, to.id)
				return to
			},
			"openssh": func(t testing.TB, renames *atomic.Int32) *target {
				if !works {
					t.Skip("the program cannot be stopped before")
				}
				return openSSH(t, func() bool { return renames.Add(1) > 1 })
			},
			"webdav": func(t testing.TB, renames *atomic.Int32) *target {
				return webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
					if r.Method != "MOVE" || renames.Add(1) > 1 {
						return false
					}
					if works {
						handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
						handler.ServeHTTP(httptest.NewRecorder(), r)
					}
					panic(http.ErrAbortHandler)
				})
			},
			"ftp": func(t testing.TB, renames *atomic.Int32) *target {
				return ftpServer(t, ftpConfig{onRename: func(do func() error) string {
					if renames.Add(1) > 1 {
						if do() != nil {
							return "550 failed"
						}
						return "250 done"
					}
					if works {
						_ = do()
					}
					return ""
				}})
			},
		} {
			t.Run(fmt.Sprintf("%s works=%t", name, works), func(t *testing.T) {
				t.Parallel()
				renames := &atomic.Int32{}
				test(t, make(t, renames), renames)
			})
		}
	}
}

func TestMoveWithoutAnswer(t *testing.T) {
	t.Parallel()
	losing(t, func(t *testing.T, to *target, renames *atomic.Int32) {
		works := strings.HasSuffix(t.Name(), "true")
		files := New(runtime)
		if err := files.MakeFolder(t.Context(), to.at("docs")); err != nil {
			t.Fatal(err)
		}
		to.write("docs/a.txt", "A")
		trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil {
			t.Fatal(err)
		}
		m := newMove(to, "docs/a.txt", trash+"/a.txt", wire.File)
		err = files.Move(t.Context(), m)
		wantUnclear(t, err)
		wantCode(t, err, wire.CodeRemoteUnreachable) // so the queue waits for the server
		if n := renames.Load(); n != 1 {
			t.Errorf("%d renames were sent", n)
		}
		m.Again, m.Ask = true, true
		if err = files.Move(t.Context(), m); !works {
			if !errors.Is(err, queue.ErrAtWork) { // it can still be on its way
				t.Errorf("asked at once: %v", err)
			}
			files.items[m.Item].late.since = time.Now().Add(-goesOnFor)
			files.heard[to.id] = time.Now().Add(-goesOnFor) // which is never later
			err = files.Move(t.Context(), m)
		}
		if works && err != nil || !works && err != queue.ErrNotMoved {
			t.Errorf("asked: %v", err)
		}
		if n := renames.Load(); n != 1 {
			t.Errorf("the question has sent %d renames", n-1)
		}
		m.Ask = false
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("again: %v", err)
		}
		to.wantNone(t, "docs/a.txt")
		to.wantFile(t, trash+"/a.txt", "A")
	})
}

func TestMoveOnSMBWithoutAnswer(t *testing.T) {
	t.Parallel()
	var to *target
	through := &cutter{}
	through.lose = func() bool { return through.lost.Load() == 0 }
	through.isDone = func() bool {
		_, err := os.Stat(filepath.Join(to.root, "new/a.txt"))
		return err == nil
	}
	to = smbShare(t, "data", through)
	to.write("a.txt", "A")
	folder(t, to.root, "new")
	files := New(runtime)
	m := newMove(to, "a.txt", "new/a.txt", wire.File)
	err := files.Move(t.Context(), m)
	wantUnclear(t, err)
	wantCode(t, err, wire.CodeRemoteUnreachable)
	if through.lost.Load() != 1 {
		t.Fatal("no answer was lost")
	}
	m.Again = true
	if err := files.Move(t.Context(), m); err != nil {
		t.Error(err)
	}
	wantTree(t, to.root, map[string]string{"new/": "", "new/a.txt": "A"})
}

// Something of somebody else can have the new name when a call comes again. The first one may have
// moved a part, so nobody knows whose it is.
func TestMoveAgainWithBothPlaces(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := longStarted(to) // no server is still at work for the engine before this one
		to.write("a", "A")
		to.write("b", "B")
		for _, ask := range []bool{false, true} {
			m := newMove(to, "a", "b", wire.File)
			m.Again, m.Ask = true, ask
			if err := files.Move(t.Context(), m); err != queue.ErrPartly {
				t.Errorf("got error %v, want ErrPartly", err)
			}
		}
		wantTree(t, to.root, map[string]string{"a": "A", "b": "B"})
	})
}

// If the disk with both places is gone, a call that comes again must not say that somebody has deleted
// the thing, or that it has arrived.
func TestMoveAgainWithoutTheDisk(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		m := newMove(to, "usb/a", "usb/.filebridge-trash/op1/a", wire.File)
		m.Again = true
		wantUnclear(t, files.Move(t.Context(), m))
		folder(t, to.root, "usb") // the empty place of the disk
		wantUnclear(t, files.Move(t.Context(), m))
		m = newMove(to, "usb/docs/a", "usb/a", wire.File)
		m.Again = true
		if err := files.Move(t.Context(), m); err != queue.ErrNotShown {
			t.Errorf("got error %v, want ErrNotShown", err)
		}
	})
}

// Somebody has emptied the trash meanwhile, or the server does not show the thing at its new place.
// Nobody knows whether it was moved, so it is neither done nor certain that nothing has happened.
func TestMoveAgainOfNothing(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		folder(t, to.root, "new")
		for from, place := range map[string]string{"a": "new/a", "b": "B"} {
			for _, ask := range []bool{false, true} {
				m := newMove(to, from, place, wire.File)
				m.Again, m.Ask = true, ask
				if err := files.Move(t.Context(), m); err != queue.ErrNotShown {
					t.Errorf("%s to %s: got error %v, want ErrNotShown", from, place, err)
				}
			}
		}
	})
}

// The rename was done, and then somebody has removed the empty folder that the thing came from. So there
// is nothing to flush any more.
func TestMoveAgainWithoutTheOldFolder(t *testing.T) {
	t.Parallel()
	to := localDisk(t)
	files := New(runtime)
	to.write("new/a", "A")
	to.write("file", "F")
	for _, from := range []string{"gone/a", "file/a"} {
		m := newMove(to, from, "new/a", wire.File)
		m.Again = true
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s: %v", from, err)
		}
	}
}

// The caller has given up, but rclone still waits for the server. The next call must not begin before
// that has ended, or the first rename would come after it.
func TestMoveWaitsForTheLastCall(t *testing.T) {
	t.Parallel()
	started, wait := make(chan bool), make(chan bool)
	release := sync.OnceFunc(func() { close(wait) })
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Rename" {
			started <- true
			<-wait
		}
		return do()
	}})
	t.Cleanup(release) // or the server never ends
	server.WriteFile("/a", "A")
	files := New(runtime)
	m := newMove(to, "a", "b", wire.File)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	wantUnclear(t, files.Move(ctx, m))
	// The server answers others, so it is not the reason that the next call waits.
	if _, err := files.Look(t.Context(), to.at("a")); err != nil {
		t.Fatal(err)
	}
	m.Again, m.Ask = true, true
	err := shortly(t, isStillAtIt, func(ctx context.Context) error { return files.Move(ctx, m) })
	if wantUnclear(t, err); !isStillAtIt(err) {
		t.Errorf("the queue cannot know that the server is still at it: %v", err)
	}
	answer := make(chan error)
	go func() { answer <- files.Move(t.Context(), m) }()
	release()
	if err := <-answer; err != nil {
		t.Errorf("after the first call: %v", err)
	}
	if got := server.Tree("/"); !maps.Equal(got, map[string]string{"b": "A"}) {
		t.Errorf("%q", got)
	}
}

// Before anything was sent, a call that ends says that nothing has happened, and that stays true.
func TestMoveGivenUpBefore(t *testing.T) {
	t.Parallel()
	started, wait := make(chan bool, 1), make(chan bool)
	release := sync.OnceFunc(func() { close(wait) })
	var slow atomic.Bool
	to, server := sftpServer(t, testssh.Config{OnStat: func(string) {
		if slow.CompareAndSwap(true, false) {
			started <- true
			<-wait
		}
	}})
	t.Cleanup(release)
	server.WriteFile("/a", "A")
	files := longStarted(to)
	if _, err := files.Look(t.Context(), to.at("a")); err != nil {
		t.Fatal(err)
	}
	slow.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	m := newMove(to, "a", "b", wire.File)
	wantRefused(t, files.Move(ctx, m), wire.CodeRemoteTimeout)
	release()
	m.Ask = true // it waits for the end of the first call
	if err := files.Move(t.Context(), m); err != queue.ErrNotMoved {
		t.Errorf("got error %v, want ErrNotMoved", err)
	}
	if got := server.Tree("/"); !maps.Equal(got, map[string]string{"a": "A"}) {
		t.Errorf("%q", got)
	}
}

func TestMoveWithoutServer(t *testing.T) {
	t.Parallel()
	nobody := connect(t, "ftp", "", map[string]string{"host": "127.0.0.1", "port": "1", "user": "u", "pass": obscure.MustObscure("ftp-pass-1")})
	files := New(runtime)
	m := newMove(&target{id: nobody}, "a", "b", wire.File)
	wantRefused(t, files.Move(t.Context(), m), wire.CodeRemoteUnreachable)
	m.Again = true
	err := files.Move(t.Context(), m)
	wantUnclear(t, err)
	wantCode(t, err, wire.CodeRemoteUnreachable)
	err = files.Move(t.Context(), queue.Move{Item: "m", Connection: "c_unknown", From: "a", To: "b"})
	wantRefused(t, err, wire.CodeNotFound)
}

// What nobody expects can happen at any moment after the caller has gone, so nothing may begin then.
func TestStepBegins(t *testing.T) {
	ended, end := context.WithCancel(t.Context())
	end()
	gone := wire.Errorf(wire.CodePathNotFound, "gone")
	s := &step{}
	if err := s.begin(ended); err == nil {
		t.Error("it begins although the time is over")
	}
	wantRefused(t, s.answer(wire.Errorf(wire.CodeRemoteTimeout, "too late")), wire.CodeRemoteTimeout)
	if err := s.begin(t.Context()); err == nil {
		t.Error("it begins although the caller has got an answer")
	}

	s = &step{}
	if err := s.begin(t.Context()); err != nil {
		t.Error(err)
	}
	wantUnclear(t, s.answer(wire.Errorf(wire.CodeRemoteTimeout, "too late")))
	// "Not found" would be a proof for the queue.
	wantUnclear(t, s.answer(gone))
	wantUnclear(t, (&step{Move: queue.Move{Again: true}}).answer(gone))
	wantCode(t, (&step{}).answer(gone), wire.CodePathNotFound)
	wantCode(t, s.answer(certain(gone)), wire.CodePathNotFound)
}

// A rename can happen long after its connection was lost. If the same was sent again and has worked, the late one takes what has
// the old name by then to the new place: the thing itself, if somebody has put it back, or something new, and then some servers
// put that over the thing. And whoever has cancelled must not hear that nothing has happened.
func TestMoveAgainWhileTheFirstOneCanHappen(t *testing.T) {
	for server, make := range faultyServers {
		for _, isRestarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restarted %t", server, isRestarted), func(t *testing.T) {
				t.Parallel()
				moveWhileTheFirstOneCanHappen(t, make, isRestarted)
			})
		}
	}
}

func moveWhileTheFirstOneCanHappen(t *testing.T, make func(t testing.TB, f *faults) *target, isRestarted bool) {
	for _, kind := range []string{"delete", "move", "restore"} {
		f := &faults{renames: map[int]fate{1: tardy}}
		to, files := make(t, f), New(runtime)
		if err := files.MakeFolder(t.Context(), to.at("docs/sub")); err != nil {
			t.Fatal(err)
		}
		trash, err := files.TrashFolder(t.Context(), to.at("docs"), "op1")
		if err != nil {
			t.Fatal(err)
		}
		from, place := "docs/a", trash+"/a"
		switch kind {
		case "move":
			place = "docs/sub/a"
		case "restore":
			from, place = place, from
		}
		to.write(from, theOld)
		f.arm(t, nil)
		m := newMove(to, from, place, wire.File)
		wantUnclear(t, files.Move(t.Context(), m))
		if isRestarted {
			files = New(runtime)
		}
		m.Again = true
		for _, ask := range []bool{false, true, false} {
			m.Ask = ask
			if err := files.Move(t.Context(), m); !errors.Is(err, queue.ErrAtWork) {
				t.Errorf("%s, ask %v: got error %v, want ErrAtWork", kind, ask, err)
			}
		}
		if n := f.renamed(); n != 1 {
			t.Errorf("%s: %d renames", kind, n)
		}
		f.release()
		m.Ask = false
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
		to.write(from, theirText)
		to.wantFile(t, place, theOld)
	}

	// If it does not happen, the same is sent after two minutes.
	f := &faults{renames: map[int]fate{1: lost}}
	to, files := make(t, f), New(runtime)
	to.write("a", theOld)
	f.arm(t, nil)
	m := newMove(to, "a", "b", wire.File)
	wantUnclear(t, files.Move(t.Context(), m))
	m.Again = true
	if isRestarted {
		files = New(runtime)
	}
	for _, ago := range []time.Duration{0, 2*time.Minute - 10*time.Second, 2 * time.Minute} {
		files.heard[to.id] = time.Now().Add(-ago)
		if i := files.items[m.Item]; i != nil {
			i.late.since = time.Now().Add(-ago)
		}
		if err := files.Move(t.Context(), m); errors.Is(err, queue.ErrAtWork) != (ago < 2*time.Minute) || err != nil && ago == 2*time.Minute {
			t.Errorf("after %v: %v", ago, err)
		}
	}
	wantTree(t, to.root, map[string]string{"b": theOld})
}

// Whatever has worked with a server is an answer. So the time in which a request of the engine before this one can happen
// does not begin with the first question about one, hours later.
func TestTheFirstAnswerCounts(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("x", theNew)
	calls := map[string]func(to *target, files *Files) error{
		"Stat":       func(to *target, files *Files) error { _, err := files.Stat(t.Context(), to.at("d")); return err },
		"List":       func(to *target, files *Files) error { _, err := files.List(t.Context(), to.at("d")); return err },
		"Look":       func(to *target, files *Files) error { _, err := files.Look(t.Context(), to.at("d")); return err },
		"Folder":     func(to *target, files *Files) error { _, err := files.Folder(t.Context(), to.at("d")); return err },
		"MakeFolder": func(to *target, files *Files) error { return files.MakeFolder(t.Context(), to.at("d/new")) },
		"TrashFolder": func(to *target, files *Files) error {
			_, err := files.TrashFolder(t.Context(), to.at("d"), "op1")
			return err
		},
		"Move": func(to *target, files *Files) error {
			return files.Move(t.Context(), newMove(to, "d/a", "d/b", wire.File))
		},
		"Upload": func(to *target, files *Files) error {
			_, err := files.Upload(t.Context(), newUpload(t, files, source.at("x"), to.at("d/x")), ignore)
			return err
		},
	}
	everyDisk(t, func(t *testing.T, to *target) {
		for name, call := range calls {
			to.write("d/a", theOld)
			files := New(runtime)
			if err := call(to, files); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			first := files.heard[to.id]
			if first.IsZero() {
				t.Errorf("%s: nobody has noted the answer", name)
			}
			if _, err := files.Look(t.Context(), to.at("d")); err != nil || files.heard[to.id] != first {
				t.Errorf("%s: the second answer counts, %v", name, err)
			}
		}
	})
	nobody, files := connect(t, "webdav", "", map[string]string{"url": "http://127.0.0.1:1", "vendor": "other"}), New(runtime)
	_, err := files.Names(t.Context(), wire.Location{Connection: nobody}) // asks nobody
	if _, lookErr := files.Look(t.Context(), wire.Location{Connection: nobody, Path: "a"}); err != nil || lookErr == nil || len(files.heard) != 0 {
		t.Errorf("%v, %v; %v", err, lookErr, files.heard)
	}
}

// The time in which a late request can happen begins when the server answers again, and not when the engine has started or
// the request was sent: until then, nobody knows whether it lies before the server.
func TestWaitingBeginsWithAnAnswer(t *testing.T) {
	t.Parallel()
	files, sent, before := New(runtime), &item{late: late{what: putAway}}, &item{}
	if sent.late.isOver(0) || !sent.isNeeded() {
		t.Error("the server has not answered yet")
	}
	if last := files.hear("c", before); last.isOpen() || last.isOver(time.Minute) || files.heard["c"].IsZero() {
		t.Errorf("%+v", last)
	}
	files.heard["c"] = time.Now().Add(-time.Hour) // the first answer after the start
	if last := files.hear("c", before); !last.isOver(time.Minute) {
		t.Errorf("%+v", last)
	}
	if last := files.hear("c", sent); !last.isOpen() || last.isOver(time.Minute) {
		t.Errorf("%+v", last)
	}
	since := sent.late.since
	if last := files.hear("c", sent); last.since != since || !sent.isNeeded() {
		t.Errorf("another look begins it again: %+v", last)
	}
	if sent.late.since = time.Now().Add(-goesOnFor); sent.isNeeded() {
		t.Error("it is over, and still remembered")
	}
}
