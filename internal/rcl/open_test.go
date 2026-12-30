package rcl

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
)

func simpleMap(m map[string]string) configmap.Simple { return m }

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// closedPort returns an address where nobody listens. The port stays in use, as the local
// end of a connection, or a server of another test could get it.
func closedPort(t *testing.T) string {
	t.Helper()
	c, err := net.Dial("tcp", listen(t).Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c.LocalAddr().String()
}

// Azure's library tries for so long that only our limit ends it. The port closes after
// the opening, because rclone starts with a request that nothing can cancel.
func TestAzureRetriesEndInTime(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	s.add("c_azure", "azureblob", map[string]string{
		"account": "someone", "key": base64.StdEncoding.EncodeToString([]byte("azure-key-1")),
		"endpoint": server.URL + "/someone",
	})
	if err := openOnly(r, "c_azure"); err != nil {
		t.Fatal(err)
	}
	server.Close()
	limited(r, 2*time.Second, func() {
		_, err := r.List(t.Context(), "c_azure", "")
		wantCode(t, err, wire.CodeRemoteTimeout)
	})
}

func TestIsLocal(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_folder", "local", nil)
	s.add("c_memory", "memory", nil)
	for id, want := range map[string]bool{wire.LocalID: true, "c_folder": true, "c_memory": false, "c_gone": false} {
		if got := r.IsLocal(id); got != want {
			t.Errorf("%s: got %v", id, got)
		}
	}
}

func TestOnlyFirstConnectionIsSilent(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.probe = 100 * time.Millisecond })
	server := testssh.Start(t, testssh.Config{})
	s.addSFTP("c_ssh", server)

	// The probe for the key has the same problem.
	server.SilenceNext(1)
	wantCode(t, openOnly(r, "c_ssh"), wire.CodeRemoteTimeout)
	server.SilenceNext(0) // on a busy computer it can end before it is connected
	r.keys.limits.probe = defaultLimits.probe
	if err := r.Answer(t.Context(), wantChallenge(t, openOnly(r, "c_ssh")).ID, false); err != nil {
		t.Fatal(err)
	}

	server.SilenceNext(1)
	limited(r, 100*time.Millisecond, func() {
		_, err := r.List(t.Context(), "c_ssh", "")
		wantCode(t, err, wire.CodeRemoteTimeout)
	})
	server.SilenceNext(0)
	if _, err := r.List(t.Context(), "c_ssh", ""); err != nil {
		t.Errorf("the next request: %v", err)
	}
	server.DropConnections() // ends the abandoned attempt
}

func TestAbandonedAttemptsAreLimited(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})

	server.SilenceNext(100)
	limited(r, 100*time.Millisecond, func() {
		call := func() { wantCode(t, openOnly(r, "c_ssh"), wire.CodeRemoteTimeout) }
		eventually(t, "all attempts to be connected", func() bool { call(); return server.Connections() >= maxAbandoned })
		for range 3 {
			call()
		}
	})
	if got := server.Connections(); got != maxAbandoned {
		t.Errorf("%d attempts, want %d", got, maxAbandoned)
	}
	server.SilenceNext(0)
	server.DropConnections()
	eventually(t, "the connection to work again", func() bool { return openOnly(r, "c_ssh") == nil })
}

// A connection that the network has lost after the opening must not block the backend
// until rclone notices it after minutes. With one connection allowed, every call would
// wait for it.
func TestLostConnectionIsReplaced(t *testing.T) {
	const limit = 100 * time.Millisecond
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	_ = s.SetOption("c_ssh", "connections", "1")
	list := func() error { _, err := r.List(t.Context(), "c_ssh", ""); return err }
	if err := list(); err != nil {
		t.Fatal(err)
	}

	server.StallConnections()
	limited(r, limit, func() { wantCode(t, list(), wire.CodeRemoteTimeout) })
	if err := list(); err != nil {
		t.Errorf("the next call: %v", err)
	}

	// The same when the caller does not wait until the time limit.
	server.StallConnections()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	limited(r, limit, func() {
		wantCode(t, r.use(ctx, "c_ssh", func(_ context.Context, f fs.Fs) error {
			cancel()
			_, err := f.List(t.Context(), "") // also if the caller has left before that
			return err
		}), wire.CodeRemoteTimeout)
	})
	time.Sleep(limit)
	if err := list(); err != nil {
		t.Errorf("after a caller that has left: %v", err)
	}
}

// The same for the short questions of a transfer and of a volume. Only the copy of a file can wait for longer.
func TestLostConnectionIsReplacedForATransfer(t *testing.T) {
	withMoreTime(t, 300*time.Millisecond, func(t *testing.T, limit time.Duration) error { // the healthy server needs a part of it
		r, s := testRuntime(t, func(l *limits) { l.call, l.transfer = limit, time.Minute })
		server := trustedServer(t, s, "c_ssh", testssh.Config{})
		_ = s.SetOption("c_ssh", "connections", "1")
		server.WriteFile("/a", "A")
		ask := func() error {
			return r.UseSoon(t.Context(), "c_ssh", func(ctx context.Context, b *Backend) error { _, err := b.Has(ctx, "a"); return err })
		}
		if err := ask(); err != nil {
			return err
		}
		server.StallConnections()
		wantCode(t, ask(), wire.CodeRemoteTimeout)
		if err := ask(); err != nil {
			return fmt.Errorf("the next call: %w", err)
		}

		// A call that waits for something else than the server does not make the connection a lost one, and has no limit.
		connections := server.Connections()
		paused, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			ended <- r.UseSoon(t.Context(), "c_ssh", func(ctx context.Context, b *Backend) error {
				done := Pause(ctx)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				close(paused)
				<-goOn
				done()
				return ctx.Err()
			})
		}()
		select {
		case <-paused:
		case err := <-ended:
			return fmt.Errorf("before the pause: %w", err)
		}
		time.Sleep(2 * limit)
		err := ask()
		close(goOn)
		if err != nil {
			return fmt.Errorf("during the pause: %w", err)
		}
		if err := <-ended; err != nil {
			return fmt.Errorf("after the pause: %w", err)
		}
		if n := server.Connections() - connections; n != 0 {
			return fmt.Errorf("%d new connections", n)
		}
		return nil
	})
}

func TestBackendsThatDoNotAnswerAreLimited(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	_ = s.SetOption("c_ssh", "connections", "1") // so that all calls wait for the same one
	list := func() error { _, err := r.List(t.Context(), "c_ssh", ""); return err }
	for i := range maxStuck + 3 {
		if i <= maxStuck { // the last backend stays
			if err := list(); err != nil {
				t.Fatal(err)
			}
		}
		server.StallConnections()
		limited(r, 100*time.Millisecond, func() {
			var wg sync.WaitGroup
			for range 5 { // calls on one backend count once
				wg.Go(func() { wantCode(t, list(), wire.CodeRemoteTimeout) })
			}
			wg.Wait()
		})
	}
	if got, want := server.Connections(), maxStuck+1; got != want {
		t.Errorf("%d connections to a server that does not answer, want %d", got, want)
	}
	server.DropConnections()
	eventually(t, "the connection to work again", func() bool { return list() == nil })
}

// One folder of a healthy server can hang, for example because a network mount there is
// dead. The rest of the connection must keep working, however often somebody opens it.
func TestHangingFolderDoesNotBlockTheConnection(t *testing.T) {
	r, s := testRuntime(t, nil)
	mount := make(chan struct{})
	server := trustedServer(t, s, "c_ssh", testssh.Config{OnList: func(path string) {
		if path == "/dead" {
			<-mount
		}
	}})
	defer close(mount)
	server.Mkdir("/dead")
	server.Mkdir("/good")
	for range maxStuck + 3 {
		limited(r, 100*time.Millisecond, func() {
			_, err := r.List(t.Context(), "c_ssh", "dead")
			wantCode(t, err, wire.CodeRemoteTimeout)
		})
		if _, err := r.List(t.Context(), "c_ssh", "good"); err != nil {
			t.Fatalf("another folder: %v", err)
		}
	}
}

// Whoever asks for a folder on a dead disk again and again does not leave one connection after the other at the server.
func TestHangingFolderKeepsNoConnections(t *testing.T) {
	r, s := testRuntime(t, nil)
	var lists atomic.Int32
	server := trustedServer(t, s, "c_ssh", testssh.Config{OnList: func(string) { lists.Add(1) }})
	server.Mkdir("/dead")
	server.Mkdir("/good")
	server.FreezeFolder("/dead")
	for range 10 {
		limited(r, 100*time.Millisecond, func() {
			_, err := r.List(t.Context(), "c_ssh", "dead")
			wantCode(t, err, wire.CodeRemoteTimeout)
		})
		if l, err := r.List(t.Context(), "c_ssh", "good"); err != nil || !l.Complete {
			t.Fatalf("another folder: %+v, %v", l, err)
		}
	}
	// The first ones wait until the folder is back, and there can be one for the good folder.
	eventually(t, "the others do not wait any more", func() bool { return server.OpenConnections() <= 4 })
	server.UnfreezeFolder("/dead")
	eventually(t, "the folder is back", func() bool { _, err := r.List(t.Context(), "c_ssh", "dead"); return err == nil })
	eventually(t, "each folder is read only once again", func() bool {
		before := lists.Load()
		_, err := r.List(t.Context(), "c_ssh", "good")
		return err == nil && lists.Load() == before+1
	})
}

// A slow server gets no less time than others because one of its disks is dead.
func TestSlowServerWithADeadDisk(t *testing.T) {
	withMoreTime(t, 3*time.Second, func(t *testing.T, limit time.Duration) error { // what the server needs grows with it
		r, s := testRuntime(t, func(l *limits) { l.call = limit })
		server := trustedServer(t, s, "c_ssh", testssh.Config{OnList: func(path string) {
			switch path {
			case "/slow":
				time.Sleep(limit * 6 / 10)
			case "/large":
				time.Sleep(limit * 12 / 10)
			}
		}})
		server.Mkdir("/dead")
		server.Mkdir("/slow")
		server.Mkdir("/large")
		server.FreezeFolder("/dead")
		defer server.UnfreezeFolder("/dead")
		_, err := r.List(t.Context(), "c_ssh", "dead")
		wantCode(t, err, wire.CodeRemoteTimeout)
		time.Sleep(limit)
		if _, err := r.List(t.Context(), "c_ssh", "slow"); err != nil {
			return fmt.Errorf("for the user: %w", err)
		}
		if _, err := r.List(Unhurried(t.Context()), "c_ssh", "large"); err != nil {
			return fmt.Errorf("in the background: %w", err)
		}
		return nil
	})
}

// Requests over HTTP end with their time limit, but a lost HTTP/2 connection stays in the
// backend, and all later requests would use it. So the backend has to go.
func TestSilentBackendIsReplaced(t *testing.T) {
	r, s := testRuntime(t, nil)
	var silent atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // or the server does not notice that the client has gone
		if silent.Load() {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<multistatus xmlns="DAV:">`+davFolder+`</multistatus>`, "")
	}))
	defer server.Close()
	s.add("c_dav", "webdav", map[string]string{"url": server.URL + "/dav", "vendor": "other"})
	list := func(ctx context.Context) error { _, err := r.List(ctx, "c_dav", ""); return err }
	current := func() *backend {
		if err := list(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.generations["c_dav"].current
	}
	first := current()

	// A caller that leaves early proves nothing about the server.
	silent.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	wantCode(t, list(ctx), wire.CodeRemoteTimeout)
	silent.Store(false)
	if current() != first {
		t.Error("the backend was replaced because a caller has left")
	}

	silent.Store(true)
	limited(r, 100*time.Millisecond, func() { wantCode(t, list(t.Context()), wire.CodeRemoteTimeout) })
	silent.Store(false)
	for calls := 1; calls > 0; time.Sleep(time.Millisecond) { // the call itself must be over
		r.mu.Lock()
		calls = len(first.calls)
		r.mu.Unlock()
	}
	if current() == first {
		t.Error("the backend is still in use although the server has not answered")
	}
}

// The opening and the listing each take less than the time limit, but not both together. A
// backend that is opened again and again because of that would never work.
func TestSlowServerWorksInTheEnd(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	// This call has begun long before the backend was open, and waits for an answer since then.
	c, err := r.acquire(t.Context(), "c_ssh", time.Now().Add(-2*r.limits.call), r.limits.call)
	if err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"meanwhile", "after that"} {
		if err := openOnly(r, "c_ssh"); err != nil {
			t.Errorf("a request %s: %v", when, err)
		}
		if when == "meanwhile" {
			r.release(c, false)
		}
	}
	if n := server.Connections(); n != 1 {
		t.Errorf("the backend was opened %d times", n)
	}
}

// Requests that arrive a little apart must not end each other's attempts. The time of each of these is over when the
// attempt has only begun.
func TestRequestsThatKeepComing(t *testing.T) {
	r, s := testRuntime(t, nil)
	login := make(chan struct{})
	server := trustedServer(t, s, "c_ssh", testssh.Config{OnLogin: func() { <-login }})
	for range 30 {
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(errNoProgress)
		_, err := r.acquire(ctx, "c_ssh", time.Now(), r.limits.call)
		wantCode(t, err, wire.CodeRemoteTimeout)
	}
	close(login)
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Errorf("no request gets an answer: %v", err)
	}
	if n := server.Connections(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
}

// A dead network mount is only one folder of the local disk.
func TestDeadMountDoesNotBlockTheDisk(t *testing.T) {
	r, s := testRuntime(t, nil)
	id := s.add("c_disk", "local", nil)
	if err := openOnly(r, id); err != nil { // on a slow computer, the time of a call can be over before that, and then it does not hang
		t.Fatal(err)
	}
	mount := make(chan struct{})
	defer close(mount)
	hang := func(calls int) {
		limited(r, 100*time.Millisecond, func() {
			var wg sync.WaitGroup
			for range calls {
				wg.Go(func() {
					err := r.use(t.Context(), id, func(context.Context, fs.Fs) error { <-mount; return nil })
					wantCode(t, err, wire.CodeRemoteTimeout)
				})
			}
			wg.Wait()
		})
	}
	hang(maxUsers - 1)
	if _, err := r.List(t.Context(), id, ""); err != nil {
		t.Errorf("another folder: %v", err)
	}
	// But the number of such calls has a limit.
	hang(1)
	_, err := r.List(t.Context(), id, "")
	if e := wantCode(t, err, wire.CodeRemoteTimeout); !strings.Contains(e.Message, "are waiting for an answer already") {
		t.Errorf("not refused at once: %v", err)
	}
}

// The reason of a failed handshake is looked up at the server, which can take longer than
// the caller wants to wait.
func TestCallEndsDuringAProbe(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.probe = time.Hour })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Fatal(err)
	}
	hasWaited := endsLater(t, server.DropConnections)
	server.SilenceNext(1) // the probe
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call := make(chan error, 1)
	go func() {
		call <- r.use(ctx, "c_ssh", func(context.Context, fs.Fs) error { return errors.New("ssh: handshake failed: x") })
	}()
	eventually(t, "the probe", func() bool { return server.Connections() == 2 })
	cancel()
	if wantCode(t, <-call, wire.CodeRemoteTimeout); hasWaited() {
		t.Error("the call has waited for the probe")
	}
	// The end of the runtime does not wait for the probe either.
	if err := r.Close(t.Context()); err != nil {
		t.Error(err)
	}
	if hasWaited() {
		t.Error("the end has waited for the probe")
	}
}

// endsLater calls end after a time in which everything is over that does not wait for it, and tells whether that has
// happened. So a test that finds something waiting fails, and does not stand still.
func endsLater(t *testing.T, end func()) (hasEnded func() bool) {
	t.Helper()
	var ended atomic.Bool
	timer := time.AfterFunc(30*time.Second, func() { ended.Store(true); end() })
	t.Cleanup(func() { timer.Stop() })
	return ended.Load
}

// An alias is not a backend of its own: rclone gives back the one that it leads to. So a hasher below it is recorded
// twice, and still has to be shut down once.
func TestCloseAnAliasOfAHasher(t *testing.T) {
	r, s := testRuntime(t, nil)
	trustedServer(t, s, "c_ssh", testssh.Config{}) // a hasher of the local disk has nothing to shut down
	s.add("c_hasher", "hasher", map[string]string{"remote": "c_ssh:"})
	s.add("c_top", "alias", map[string]string{"remote": "c_hasher:"})
	s.add("c_other", "alias", map[string]string{"remote": "c_hasher:"})
	for _, id := range []string{"c_top", "c_other", "c_hasher"} {
		if err := openOnly(r, id); err != nil {
			t.Fatal(err)
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- r.Close(t.Context()) }()
	select {
	case err := <-closed:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it is never closed")
	}
	if !hashers.TryLock() {
		t.Fatal("no other hasher can be closed any more")
	}
	hashers.Unlock()
}

// After an edit nothing may be left of the old connection, also not the attempts to open
// it, and also not for a connection that refers to it.
func TestEditEndsAbandonedAttempts(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	s.add("c_top", "alias", map[string]string{"remote": "c_ssh:"})
	server.SilenceNext(100)
	limited(r, 100*time.Millisecond, func() {
		for _, id := range []string{"c_ssh", "c_top"} {
			for range maxAbandoned + 1 {
				wantCode(t, openOnly(r, id), wire.CodeRemoteTimeout)
			}
		}
	})
	server.SilenceNext(0)
	r.Invalidate("c_ssh")
	for _, id := range []string{"c_ssh", "c_top"} {
		if err := openOnly(r, id); err != nil {
			t.Errorf("%s after the edit: %v", id, err)
		}
	}
	server.DropConnections()

	r.Invalidate("c_ssh")
	eventually(t, "the table to be empty", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.generations) == 0
	})
}

// The latest attempt has not found out yet what the connection refers to, but the one before has.
func TestEditWhileAnAttemptBegins(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	s.add("c_top", "alias", map[string]string{"remote": "c_ssh:"})
	attempt := func() {
		limited(r, 100*time.Millisecond, func() { wantCode(t, openOnly(r, "c_top"), wire.CodeRemoteTimeout) })
	}
	server.SilenceNext(100)
	goOn := make(chan struct{})
	var isSlow atomic.Bool
	r.store = &slowStore{s, func() {
		if isSlow.Load() {
			<-goOn
		}
	}}
	attempt()
	eventually(t, "the first attempt to come to the server", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.generations["c_top"].last.refersTo("c_ssh")
	})
	isSlow.Store(true)
	attempt()
	r.Invalidate("c_ssh")
	r.mu.Lock()
	if len(r.generations) != 0 {
		t.Error("an attempt with the old connection still counts")
	}
	r.mu.Unlock()
	server.SilenceNext(0)
	close(goOn)
	server.DropConnections()
}

// slowStore calls read after it has read a connection and before it returns it.
type slowStore struct {
	*fakeStore
	read func()
}

func (s *slowStore) Connection(id string) (store.Connection, error) {
	c, err := s.fakeStore.Connection(id)
	s.read()
	return c, err
}

// An edit during an opening must not leave a backend for the old root in the table.
func TestEditDuringAnOpening(t *testing.T) {
	r, s := testRuntime(t, nil)
	old, edited := t.TempDir(), t.TempDir()
	write(t, old, "old.txt")
	write(t, edited, "new.txt")
	setRoot := func(root string) { _ = s.Add(store.Connection{ID: "c_disk", Type: "local", Root: root}) }
	setRoot(old)

	var once sync.Once
	r.store = &slowStore{s, func() {
		once.Do(func() {
			setRoot(edited)
			r.Invalidate("c_disk")
		})
	}}
	for range 2 { // the request during the edit, and one after it
		l, err := r.List(t.Context(), "c_disk", "")
		if err != nil || !slices.Equal(names(l), []string{"new.txt"}) {
			t.Errorf("%+v, %v", l, err)
		}
	}
}

// The opening can end when a change is saved, and Invalidate has not come yet. Nobody hears of a server without an answer then.
func TestOpeningThatAChangeOvertakes(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := gate(t, s, "c_first", testssh.Config{})
	behind(t, s, "c_target", "c_first", first)
	for _, changed := range []string{"c_target", "c_first"} {
		overtaken := 0
		for n := 1; ; n += 40 { // each of them has more than 100 reads in a row at which it matters
			r.Invalidate("c_first")
			hasHappened := s.beforeRead(n, func() {
				_ = r.config.edit(changed, nil, withOptions(map[string]string{"concurrency": strconv.Itoa(n)}))
			})
			_, err := listNames(t, r, "c_target")
			if err != nil {
				t.Errorf("a change of %s before read %d: %v", changed, n, err)
			}
			if !hasHappened() {
				break
			}
			overtaken++
		}
		if overtaken < 3 {
			t.Errorf("%s was changed only %d times during an opening", changed, overtaken)
		}
	}
}

func TestRequestsShareOneOpening(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})

	// The first client leaves before there is an answer. That does not disturb the rest.
	server.Freeze()
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() { left <- r.use(ctx, "c_ssh", func(context.Context, fs.Fs) error { return nil }) }()
	eventually(t, "the first connection", func() bool { return server.Connections() == 1 })
	cancel()
	wantCode(t, <-left, wire.CodeRemoteTimeout)

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := openOnly(r, "c_ssh"); err != nil {
				t.Error(err)
			}
		})
	}
	time.Sleep(50 * time.Millisecond) // let them arrive; too few would only test less
	server.Unfreeze()
	wg.Wait()
	if got := server.Connections(); got != 1 {
		t.Errorf("%d connections, want 1", got)
	}
}

func TestFrozenServerDoesNotDelayOthers(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = time.Hour })
	frozen := trustedServer(t, s, "c_frozen", testssh.Config{})
	trustedServer(t, s, "c_healthy", testssh.Config{})
	s.addSFTP("c_idle", frozen)
	for _, id := range []string{"c_frozen", "c_idle", "c_healthy"} {
		if _, err := r.List(t.Context(), id, ""); err != nil {
			t.Fatal(err)
		}
	}

	frozen.Freeze()
	hasWaited := endsLater(t, frozen.Close)
	hanging := make(chan error, 1)
	go func() {
		_, err := r.List(context.Background(), "c_frozen", "")
		hanging <- err
	}()
	eventually(t, "the listing to hang", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.generations["c_frozen"].current.calls) == 1
	})

	quick := func(what string, do func()) {
		t.Helper()
		if do(); hasWaited() {
			t.Fatalf("%s has waited for the frozen server", what)
		}
	}
	list := func() {
		if _, err := r.List(t.Context(), "c_healthy", ""); err != nil {
			t.Error(err)
		}
	}
	quick("changing the frozen connection", func() { r.Invalidate("c_frozen") })
	quick("listing another connection", list)
	// This one can be shut down at once, because no call uses it.
	quick("changing an idle connection to the frozen server", func() { r.Invalidate("c_idle") })
	quick("listing another connection meanwhile", list)
	quick("deleting the frozen connection", func() {
		_ = s.Delete("c_frozen")
		r.Invalidate("c_frozen")
	})
	r.Invalidate("c_healthy")
	quick("opening another connection", list)
	_, err := r.List(t.Context(), "c_frozen", "")
	wantCode(t, err, wire.CodeNotFound)

	frozen.Close()
	if err := <-hanging; err == nil {
		t.Error("the listing of the frozen server succeeded")
	}
}

func TestUnusedBackendIsClosed(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.unused = 100 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	err := r.use(t.Context(), "c_ssh", func(ctx context.Context, f fs.Fs) error {
		time.Sleep(300 * time.Millisecond)
		if server.OpenConnections() != 1 {
			t.Error("closed while in use")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the connection to be closed", func() bool { return server.OpenConnections() == 0 })
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Errorf("after the pause: %v", err)
	}
}

func TestRootIsAFile(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	server.WriteFile("/file", "x")
	c, _ := s.Connection("c_ssh")
	c.Root = "/file"
	_ = s.Add(c)
	wantCode(t, openOnly(r, "c_ssh"), wire.CodeNotAFolder)
	eventually(t, "the connection to be closed", func() bool { return server.OpenConnections() == 0 })
}

// An empty root must not mean the folder the engine was started in.
func TestLocalRoots(t *testing.T) {
	r, s := testRuntime(t, nil)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "in-home"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.add("c_disk", "local", nil)
	l, err := r.List(t.Context(), "c_disk", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 1 || l.Entries[0].Name != "in-home" {
		t.Errorf("entries = %+v", l.Entries)
	}
	if _, err := r.List(t.Context(), wire.LocalID, strings.TrimPrefix(filepath.ToSlash(home), "/")); err != nil {
		t.Errorf("built-in connection: %v", err)
	}
}

func init() {
	fs.Register(&fs.RegInfo{
		Name:     "fbtestfatal",
		Overview: new(overview.BackendConfig),
		NewFs: func(context.Context, string, string, configmap.Mapper) (fs.Fs, error) {
			fs.Fatalf(nil, "cannot go on")
			return nil, nil
		},
	})
}

func TestFatalErrorsDoNotEndTheProcess(t *testing.T) {
	r, s := testRuntime(t, nil)
	err := r.Do(t.Context(), func(context.Context) error {
		fs.Fatalf(nil, "cannot go on")
		return nil
	})
	if err == nil {
		t.Error("a fatal error was lost")
	}
	s.add("c_disk", "local", nil)
	s.add("c_fatal", "fbtestfatal", nil)
	s.add("c_union", "union", map[string]string{"upstreams": "c_disk: c_fatal:"})
	s.add("c_combine", "combine", map[string]string{"upstreams": "a=c_disk: b=c_fatal:"})
	for _, id := range []string{"c_fatal", "c_union", "c_combine"} {
		if err := openOnly(r, id); err == nil {
			t.Errorf("%s: a fatal error was lost", id)
		}
	}
}

func TestClose(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})

	started, blocked := make(chan struct{}), make(chan error, 1)
	go func() {
		blocked <- r.use(context.Background(), "c_ssh", func(ctx context.Context, f fs.Fs) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-started
	if err := r.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantCode(t, <-blocked, wire.CodeEngineStopping)
	wantCode(t, openOnly(r, "c_ssh"), wire.CodeEngineStopping)
	wantCode(t, r.Do(t.Context(), func(context.Context) error { return nil }), wire.CodeEngineStopping)
	eventually(t, "the connection to be closed", func() bool { return server.OpenConnections() == 0 })
}
