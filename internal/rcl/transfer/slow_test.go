package transfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These servers need longer than anybody waits, and are healthy.

// slowDAV returns a WebDAV server that begins a MOVE only after release, also if nobody waits for the
// answer any more.
func slowDAV(t *testing.T, answers bool) (to *target, moves *atomic.Int32, release func()) {
	t.Helper()
	moves, wait := &atomic.Int32{}, make(chan bool)
	release = sync.OnceFunc(func() { close(wait) })
	to = webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" {
			return false
		}
		moves.Add(1)
		do := func(w http.ResponseWriter) {
			<-wait
			handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
			handler.ServeHTTP(w, r.Clone(context.WithoutCancel(r.Context())))
		}
		if answers {
			do(w)
			return true
		}
		go do(nowhereToWrite{})
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	})
	t.Cleanup(release)
	return to, moves, release
}

type nowhereToWrite struct{}

func (nowhereToWrite) Header() http.Header            { return http.Header{} }
func (nowhereToWrite) Write(text []byte) (int, error) { return len(text), nil }
func (nowhereToWrite) WriteHeader(int)                {}

// shortly makes a call that gets no answer in time. If it has not even come as far as isEnough wants, because the computer
// is busy, there is another one with more time.
func shortly(t *testing.T, isEnough func(error) bool, call func(ctx context.Context) error) (err error) {
	t.Helper()
	for limit := 300 * time.Millisecond; limit < 30*time.Second; limit *= 3 {
		ctx, stop := context.WithTimeout(t.Context(), limit)
		err = call(ctx)
		if stop(); isEnough(err) {
			break
		}
	}
	return err
}

func isStillAtIt(err error) bool { return errors.Is(err, queue.ErrAtWork) }

// wasSent reports whether the server can have got something.
func wasSent(err error) bool { return !errors.As(err, new(*queue.Refused)) }

// A server moves a large folder file by file. The request goes on when its caller has given up, and
// everybody else waits for its answer. Before that, what is at the old place proves nothing.
func TestMoveOutlivesItsCall(t *testing.T) {
	t.Parallel()
	to, moves, release := slowDAV(t, true)
	to.write("docs/a.txt", "A")
	folder(t, to.root, "new")
	files := New(runtime)
	m := newMove(to, "docs", "new/docs", wire.Folder)
	move := func(ctx context.Context) error { return files.Move(ctx, m) }
	wantUnclear(t, shortly(t, wasSent, move))
	m.Again = true
	for _, ask := range []bool{false, true} {
		m.Ask = ask
		if err := shortly(t, isStillAtIt, move); !isStillAtIt(err) || wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("ask %v: %v", ask, err)
		}
	}
	release()
	if err := files.Move(t.Context(), m); err != nil {
		t.Errorf("after the answer: %v", err)
	}
	if n := moves.Load(); n != 1 {
		t.Errorf("the server was asked %d times", n)
	}
	wantTree(t, to.root, map[string]string{"new/": "", "new/docs/": "", "new/docs/a.txt": "A"})
}

// The server has moved the thing, but the connection has died and nobody notices it for minutes. The next
// call sees that the thing has arrived, and does not wait for the answer.
func TestMoveHasArrivedWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	wait := make(chan bool)
	sftp, server := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		err := do()
		if method == "Rename" {
			<-wait
		}
		return err
	}})
	server.WriteFile("/a", "A")
	dav := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" {
			return false
		}
		handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
		handler.ServeHTTP(nowhereToWrite{}, r.Clone(context.WithoutCancel(r.Context())))
		<-wait
		return true
	})
	dav.write("a", "A")
	t.Cleanup(func() { close(wait) }) // or the servers never end
	for name, to := range map[string]*target{"sftp": sftp, "webdav": dav} {
		files := New(runtime)
		m := newMove(to, "a", "b", wire.File)
		wantUnclear(t, shortly(t, wasSent, func(ctx context.Context) error { return files.Move(ctx, m) }))
		for _, ask := range []bool{true, false} {
			m.Again, m.Ask = true, ask
			if err := files.Move(t.Context(), m); err != nil {
				t.Errorf("%s, ask %v: %v", name, ask, err)
			}
		}
		if !files.isBusy(m.Item) {
			t.Errorf("%s: the first call has ended", name)
		}
		to.wantNone(t, "a")
		to.wantFile(t, "b", "A")
	}
}

func TestIsAtWork(t *testing.T) {
	for _, test := range []struct {
		took    time.Duration
		wasLost bool
		want    bool
	}{
		{time.Minute, false, true},  // a gateway that has given up
		{time.Second, false, false}, // a lock, for example
		{time.Minute, true, false},  // the connection has died, and it took that long to see it
	} {
		if got := isAtWork(test.took, test.wasLost); got != test.want {
			t.Errorf("%+v: %v", test, got)
		}
	}
}

// A gateway answers for a server that goes on. If that has taken long, nobody asks for the same again.
func TestMoveBehindASlowGateway(t *testing.T) {
	t.Parallel()
	to, moves, release := slowDAV(t, false)
	to.write("a.txt", "A")
	folder(t, to.root, "new")
	files := New(runtime)
	m := newMove(to, "a.txt", "new/a.txt", wire.File)
	wantUnclear(t, files.Move(t.Context(), m))
	files.items[m.Item].late.isSlow = true // as after a minute
	m.Again = true
	for _, ask := range []bool{false, true} {
		m.Ask = ask
		if err := files.Move(t.Context(), m); !errors.Is(err, queue.ErrAtWork) {
			t.Errorf("ask %v: %v", ask, err)
		}
	}
	if n := moves.Load(); n != 1 {
		t.Errorf("the server was asked %d times", n)
	}
	release()
	for begin := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		err := files.Move(t.Context(), m)
		if err == nil {
			break
		}
		if !errors.Is(err, queue.ErrAtWork) && !errors.Is(err, queue.ErrPartly) || time.Since(begin) > 20*time.Second {
			t.Fatal(err)
		}
	}
	wantTree(t, to.root, map[string]string{"new/": "", "new/a.txt": "A"})
}

// After a crash, nobody knows whether a server is still at work for the engine before this one.
func TestMoveAskedAfterACrash(t *testing.T) {
	t.Parallel()
	everyDisk(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("a", "A")
		m := newMove(to, "a", "b", wire.File)
		m.Again, m.Ask = true, true
		want := queue.ErrAtWork
		if strings.HasSuffix(t.Name(), "local") {
			want = queue.ErrNotMoved
		}
		if err := files.Move(t.Context(), m); !errors.Is(err, want) {
			t.Errorf("at once: %v", err)
		}
		files.heard[to.id] = time.Now().Add(-goesOnFor)
		if err := files.Move(t.Context(), m); err != queue.ErrNotMoved {
			t.Errorf("later: %v", err)
		}
		m.Ask = false
		if err := files.Move(t.Context(), m); err != nil {
			t.Error(err)
		}
		wantTree(t, to.root, map[string]string{"b": "A"})
	})
}

// A wrapper does not make a server of this computer. Nothing is on its way here.
func TestMoveAgainThroughAWrapperOnThisComputer(t *testing.T) {
	t.Parallel()
	disk := localDisk(t)
	disk.write("a/x", "X")
	to := &target{id: connect(t, "hasher", "", map[string]string{"remote": disk.id + ":" + disk.root})}
	m := newMove(to, "a", "b", wire.Folder)
	m.Again, m.Ask = true, true
	if err := New(runtime).Move(t.Context(), m); err != queue.ErrNotMoved {
		t.Errorf("got error %v, want ErrNotMoved", err)
	}
	m.Ask = false
	if err := New(runtime).Move(t.Context(), m); err != nil {
		t.Error(err)
	}
	wantTree(t, disk.root, map[string]string{"b/": "", "b/x": "X"})
}

// OpenSSH sends the names of a large folder in many answers. Nothing here needs them.
func TestNoFolderIsListedOverSFTP(t *testing.T) {
	t.Parallel()
	to, server := sftpServer(t, testssh.Config{OnList: func(path string) { t.Errorf("%s was listed", path) }})
	server.Mkdir("/big")
	server.WriteFile("/big/a", "A")
	server.WriteFile("/big/b", "B")
	server.Mkdir("/other")
	files := New(runtime)
	if entry, err := files.Look(t.Context(), to.at("big/a")); err != nil || entry.Kind != wire.File {
		t.Errorf("%+v, %v", entry, err)
	}
	_, err := files.Look(t.Context(), to.at("big/none"))
	wantCode(t, err, wire.CodePathNotFound)
	_, err = files.Folder(t.Context(), to.at("big/none"))
	wantCode(t, err, wire.CodePathNotFound)
	if err := files.Move(t.Context(), newMove(to, "big/a", "other/a", wire.File)); err != nil {
		t.Error(err)
	}
	if err := files.Move(t.Context(), newMove(to, "other/a", "big/c", wire.File)); err != nil {
		t.Error(err)
	}
	trash, err := files.TrashFolder(t.Context(), to.at("big"), "op1")
	if err != nil {
		t.Fatal(err)
	}
	if err := files.Move(t.Context(), newMove(to, "big/b", trash+"/b", wire.File)); err != nil {
		t.Error(err)
	}
}

// The way through the network forgets a connection while the first call makes the folder. The others
// have not failed.
func TestTrashFolderWaits(t *testing.T) {
	t.Parallel()
	started, wait := make(chan bool, 9), make(chan bool)
	release := sync.OnceFunc(func() { close(wait) })
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Mkdir" {
			started <- true
			<-wait
		}
		return do()
	}})
	t.Cleanup(release)
	server.Mkdir("/docs")
	files := New(runtime)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	if _, err := files.TrashFolder(ctx, to.at("docs"), "op1"); err == nil || errors.Is(err, queue.ErrAtWork) {
		t.Errorf("the first one: %v", err)
	}
	err := shortly(t, isStillAtIt, func(ctx context.Context) error {
		_, err := files.TrashFolder(ctx, to.at("docs"), "op2")
		return err
	})
	if !isStillAtIt(err) {
		t.Errorf("the second one: %v", err)
	}
	release()
	if _, err := files.TrashFolder(t.Context(), to.at("docs"), "op2"); err != nil {
		t.Errorf("in the end: %v", err)
	}
}

// OpenSSH replaces a link that leads nowhere when another link gets its name. A moment ago the name was
// still free.
func TestLinkMadeMeanwhile(t *testing.T) {
	t.Parallel()
	to := openSSH(t, nil)
	to.write("a", "A")
	folder(t, to.root, "links")
	folder(t, to.root, "second")
	link(t, to.root, "second/current", "v2")
	files := New(runtime)
	if err := files.Move(t.Context(), newMove(to, "a", "links/a", wire.File)); err != nil {
		t.Fatal(err)
	}
	link(t, to.root, "links/current", "releases/v1")
	if err := files.Move(t.Context(), newMove(to, "second/current", "links/current", wire.Link)); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
	got := tree(t, to.root)
	if got["links/current"] != "-> releases/v1" || got["second/current"] != "-> v2" {
		t.Errorf("%q", got)
	}
}

// A server that copies a file to rename it is still at it when a gateway gives up. The half of the file that
// already has the name is no file of somebody else, for which the copy would need another name.
func TestCommitBehindAGateway(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	content := text(1000)
	source.write("a", content)
	for _, isRestarted := range []bool{false, true} {
		var moves atomic.Int32
		var serving sync.RWMutex
		to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet {
				serving.RLock()
				defer serving.RUnlock()
				handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
				handler.ServeHTTP(w, r)
				return true
			}
			if r.Method != "MOVE" {
				return false
			}
			moves.Add(1)
			if err := os.WriteFile(filepath.Join(root, "a"), []byte(content[:300]), 0o600); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusGatewayTimeout)
			return true
		})
		files := New(runtime)
		u := newUpload(t, files, source.at("a"), to.at("a"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		for call := range 3 {
			if err := files.Commit(t.Context(), u, r); !errors.Is(err, queue.ErrAtWork) {
				t.Errorf("call %d: got error %v, want ErrAtWork", call, err)
			}
			if isRestarted {
				files = New(runtime)
			}
		}
		// Commit can have the last byte of a range before WebDAV closes the file. On Windows the server
		// must finish those reads before it can remove the temporary name.
		serving.Lock()
		to.write("a", content)
		err = os.Remove(filepath.Join(to.root, partial(u)))
		serving.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if err := files.Commit(t.Context(), u, r); err != nil {
			t.Error(err)
		}
		if n := moves.Load(); n != 1 {
			t.Errorf("%d requests were sent", n)
		}
		if len(files.items) != 0 {
			t.Errorf("%d uploads are remembered", len(files.items))
		}
	}
}

// Nobody waits for ever, nor for a file that cannot be a part of the copy.
func TestCommitDoesNotWaitForOthers(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", "the copy")
	to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "MOVE" {
			w.WriteHeader(http.StatusGatewayTimeout)
		}
		return r.Method == "MOVE"
	})
	files := New(runtime)
	for name, test := range map[string]struct {
		content string
		ago     time.Duration
	}{
		"larger": {"a file of somebody else", 0}, "long ago": {"theirs", goesOnFor},
	} {
		u := newUpload(t, files, source.at("a"), to.at(name))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		if err := files.Commit(t.Context(), u, r); err == nil || errors.Is(err, queue.ErrAtWork) {
			t.Errorf("%s: got error %v", name, err)
		}
		files.items[u.Item].late.since = time.Now().Add(-test.ago)
		to.write(name, test.content)
		wantExists(t, files.Commit(t.Context(), u, r))
		to.wantFile(t, name, test.content)
	}
}

// The engine before this one can have sent the rename. What has the name since then is the first part of the copy,
// or not: its bytes tell that.
func TestCommitAfterARestart(t *testing.T) {
	t.Parallel()
	source, to := localDisk(t), webDAV(t, nil)
	source.write("a", theNew)
	for content, isPart := range map[string]bool{
		"": true, theNew[:5]: true, theNew[:5] + "\x00\x00": true, strings.Repeat("\x00", len(theNew)): true,
		"theirs": false, theNew[:5] + "X": false, theirText: false,
	} {
		files := New(runtime)
		u := newUpload(t, files, source.at("a"), to.at(fmt.Sprintf("to%d", number.Add(1))))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		to.write(u.Target.Path, content)
		wantExists(t, files.Commit(t.Context(), u, r)) // this one knows that it has sent nothing
		files = New(runtime)
		err = files.Commit(t.Context(), u, r)
		if isPart != errors.Is(err, queue.ErrAtWork) || !isPart && err != queue.ErrExists {
			t.Errorf("%q: got error %v", content, err)
		}
		files.heard[to.id] = time.Now().Add(-goesOnFor)
		wantExists(t, files.Commit(t.Context(), u, r))
		to.wantFile(t, u.Target.Path, content)
	}
}
