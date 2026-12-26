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
	r, s := testRuntime(t, func(l *limits) { l.call = 2 * time.Second })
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
	_, err := r.List(t.Context(), "c_azure", "")
	wantCode(t, err, wire.CodeRemoteTimeout)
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
	r, s := testRuntime(t, func(l *limits) { l.call, l.probe = 600*time.Millisecond, 300*time.Millisecond })
	server := testssh.Start(t, testssh.Config{})
	s.addSFTP("c_ssh", server)

	// The probe for the key has the same problem.
	server.SilenceNext(1)
	wantCode(t, openOnly(r, "c_ssh"), wire.CodeRemoteTimeout)
	if err := r.Answer(t.Context(), wantChallenge(t, openOnly(r, "c_ssh")).ID, false); err != nil {
		t.Fatal(err)
	}

	server.SilenceNext(1)
	_, err := r.List(t.Context(), "c_ssh", "")
	wantCode(t, err, wire.CodeRemoteTimeout)
	if _, err := r.List(t.Context(), "c_ssh", ""); err != nil {
		t.Errorf("the next request: %v", err)
	}
	server.DropConnections() // ends the abandoned attempt
}

func TestAbandonedAttemptsAreLimited(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 100 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})

	server.SilenceNext(100)
	for range maxAbandoned + 3 {
		wantCode(t, openOnly(r, "c_ssh"), wire.CodeRemoteTimeout)
	}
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
	r, s := testRuntime(t, func(l *limits) { l.call = 300 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	_ = s.SetOption("c_ssh", "connections", "1")
	list := func(ctx context.Context) error { _, err := r.List(ctx, "c_ssh", ""); return err }
	if err := list(t.Context()); err != nil {
		t.Fatal(err)
	}

	server.StallConnections()
	wantCode(t, list(t.Context()), wire.CodeRemoteTimeout)
	if err := list(t.Context()); err != nil {
		t.Errorf("the next call: %v", err)
	}

	// The same when the caller does not wait until the time limit.
	server.StallConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	wantCode(t, list(ctx), wire.CodeRemoteTimeout)
	time.Sleep(r.limits.call)
	if err := list(t.Context()); err != nil {
		t.Errorf("after a caller that has left: %v", err)
	}
}

func TestBackendsThatDoNotAnswerAreLimited(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 200 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	_ = s.SetOption("c_ssh", "connections", "1") // so that all calls wait for the same one
	list := func() error { _, err := r.List(t.Context(), "c_ssh", ""); return err }
	for i := range maxStuck + 3 {
		if err := list(); err != nil && i <= maxStuck {
			t.Fatal(err)
		}
		server.StallConnections()
		var wg sync.WaitGroup
		for range 5 { // calls on one backend count once
			wg.Go(func() { wantCode(t, list(), wire.CodeRemoteTimeout) })
		}
		wg.Wait()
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
	r, s := testRuntime(t, func(l *limits) { l.call = 200 * time.Millisecond })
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
		_, err := r.List(t.Context(), "c_ssh", "dead")
		wantCode(t, err, wire.CodeRemoteTimeout)
		if _, err := r.List(t.Context(), "c_ssh", "good"); err != nil {
			t.Fatalf("another folder: %v", err)
		}
	}
}

// The opening and the listing each take less than the time limit, but not both together. A
// backend that is opened again and again because of that would never work.
// Requests over HTTP end with their time limit, but a lost HTTP/2 connection stays in the
// backend, and all later requests would use it. So the backend has to go.
func TestSilentBackendIsReplaced(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 300 * time.Millisecond })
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
	wantCode(t, list(t.Context()), wire.CodeRemoteTimeout)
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

func TestSlowServerWorksInTheEnd(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 600 * time.Millisecond })
	slow := func() { time.Sleep(350 * time.Millisecond) }
	server := trustedServer(t, s, "c_ssh", testssh.Config{OnLogin: slow, OnList: func(string) { slow() }})
	var err error
	for range 3 {
		if _, err = r.List(t.Context(), "c_ssh", ""); err == nil {
			break
		}
	}
	if err != nil {
		t.Errorf("the third request: %v, after %d connections", err, server.Connections())
	}
}

// Requests that arrive a little apart must not end each other's attempts. Here a login takes
// longer than the time between two requests, and only the first connection is silent.
func TestRequestsThatKeepComing(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 500 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{OnLogin: func() { time.Sleep(90 * time.Millisecond) }})
	server.SilenceNext(1)
	var wg sync.WaitGroup
	defer wg.Wait()
	var worked atomic.Bool
	for range 30 {
		wg.Go(func() {
			if openOnly(r, "c_ssh") == nil {
				worked.Store(true)
			}
		})
		time.Sleep(60 * time.Millisecond)
	}
	if !worked.Load() {
		t.Errorf("no request got an answer, with %d connections", server.Connections())
	}
	server.DropConnections() // ends the silent one
}

// A dead network mount is only one folder of the local disk.
func TestDeadMountDoesNotBlockTheDisk(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 100 * time.Millisecond })
	id := s.add("c_disk", "local", nil)
	mount := make(chan struct{})
	defer close(mount)
	var wg sync.WaitGroup
	for range maxUsers - 1 {
		wg.Go(func() {
			err := r.use(t.Context(), id, func(context.Context, fs.Fs) error { <-mount; return nil })
			wantCode(t, err, wire.CodeRemoteTimeout)
		})
	}
	wg.Wait()
	if _, err := r.List(t.Context(), id, ""); err != nil {
		t.Errorf("another folder: %v", err)
	}
	// But the number of such calls has a limit.
	_ = r.use(t.Context(), id, func(context.Context, fs.Fs) error { <-mount; return nil })
	start := time.Now()
	_, err := r.List(t.Context(), id, "")
	if wantCode(t, err, wire.CodeRemoteTimeout); time.Since(start) > 80*time.Millisecond {
		t.Errorf("refused after %v", time.Since(start))
	}
}

// The reason of a failed handshake is looked up at the server, which can take longer than
// the caller wants to wait.
func TestCallEndsDuringAProbe(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Fatal(err)
	}
	server.SilenceNext(1) // the probe
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := r.use(ctx, "c_ssh", func(context.Context, fs.Fs) error { return errors.New("ssh: handshake failed: x") })
	wantCode(t, err, wire.CodeRemoteTimeout)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("returned after %v", took)
	}
	if got := server.Connections(); got != 2 {
		t.Fatalf("%d connections: there was no probe, so this test proves nothing", got)
	}
	// The end of the runtime does not wait for the probe either.
	start = time.Now()
	if err := r.Close(t.Context()); err != nil {
		t.Error(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("closed after %v", took)
	}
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
	r, s := testRuntime(t, func(l *limits) { l.call = 100 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	s.add("c_top", "alias", map[string]string{"remote": "c_ssh:"})
	server.SilenceNext(100)
	for _, id := range []string{"c_ssh", "c_top"} {
		for range maxAbandoned + 1 {
			wantCode(t, openOnly(r, id), wire.CodeRemoteTimeout)
		}
	}
	server.SilenceNext(0)
	r.Invalidate("c_ssh")
	r.limits.call = 10 * time.Second // nothing reads it now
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
	r, s := testRuntime(t, func(l *limits) { l.call = 200 * time.Millisecond })
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	s.add("c_top", "alias", map[string]string{"remote": "c_ssh:"})
	server.SilenceNext(100)
	goOn := make(chan struct{})
	var isSlow atomic.Bool
	r.store = &slowStore{s, func() {
		if isSlow.Load() {
			<-goOn
		}
	}}
	wantCode(t, openOnly(r, "c_top"), wire.CodeRemoteTimeout)
	eventually(t, "the first attempt to come to the server", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.generations["c_top"].last.refersTo("c_ssh")
	})
	isSlow.Store(true)
	wantCode(t, openOnly(r, "c_top"), wire.CodeRemoteTimeout)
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
	r, s := testRuntime(t, nil)
	frozen := trustedServer(t, s, "c_frozen", testssh.Config{})
	trustedServer(t, s, "c_healthy", testssh.Config{})
	s.addSFTP("c_idle", frozen)
	for _, id := range []string{"c_frozen", "c_idle", "c_healthy"} {
		if _, err := r.List(t.Context(), id, ""); err != nil {
			t.Fatal(err)
		}
	}

	frozen.Freeze()
	defer time.AfterFunc(10*time.Second, frozen.Close).Stop() // if something does wait for it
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
		start := time.Now()
		do()
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s took %v", what, took)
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
	if _, err := r.List(t.Context(), wire.LocalID, filepath.ToSlash(home)[1:]); err != nil {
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
