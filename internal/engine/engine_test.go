package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/speed"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeCore stands in for the packages behind the API. Calls that a test does not
// expect hit the nil interface.
type fakeCore struct {
	core
	store    store.Store // that of the engine
	files    func(ctx context.Context) (wire.Listing, error)
	changes  api.Changes // none if it is not set
	close    func()
	opened   chan struct{} // closed by StoreOpened, if a test sets it
	warnings []string
}

func (f *fakeCore) Files(ctx context.Context, _, _ string) (wire.Listing, error) { return f.files(ctx) }

func (f *fakeCore) Warnings() []string { return f.warnings }

func (f *fakeCore) Transfers() api.Transfers { return fakeTransfers{} }

func (f *fakeCore) Volumes() api.Volumes { return fakeVolumes{} }

type fakeChanges struct{ api.Changes }

func (fakeChanges) Subscribe(func(wire.Change), func(string)) {}
func (fakeChanges) SubscribeRoom(func(wire.UnsentRoom))       {}

func (fakeChanges) List(context.Context) ([]wire.Change, error) { return nil, nil }

func (f *fakeCore) Changes() api.Changes {
	if f.changes != nil {
		return f.changes
	}
	return fakeChanges{}
}

func (f *fakeCore) Services() api.Services { return nil }

func (f *fakeCore) Walks() api.Walks { return nil }

func (f *fakeCore) Drops() api.Drops       { return nil }
func (f *fakeCore) Edits() api.Edits       { return noEdits{} }
func (f *fakeCore) Speeds() api.Speeds     { return &speed.Service{} }
func (f *fakeCore) Pauses() api.Pauses     { return noPause{} }
func (f *fakeCore) Notices() api.Notices   { return &notices{} }
func (f *fakeCore) Contacts() api.Contacts { return newContacts() }
func (f *fakeCore) LastShown() api.Shown   { return &lastShown{} }
func (f *fakeCore) Contents() api.Contents { return nil }

type anyJobs = api.Jobs // the field of an api.Jobs would hide its method of that name

type fakeJobs struct{ anyJobs }

func (fakeJobs) Subscribe(func(wire.Job), func(string), func(wire.Run)) {}

func (f *fakeCore) Jobs() api.Jobs { return fakeJobs{} }

func (f *fakeCore) VolumeSupport() wire.VolumeSupport { return wire.VolumeSupport{} }

func (f *fakeCore) StoreOpened() {
	if f.opened != nil {
		close(f.opened)
	}
}

func (f *fakeCore) Close() error {
	if f.close != nil {
		f.close()
	}
	return nil
}

type fakeTransfers struct{ api.Transfers }

func (fakeTransfers) Subscribe(func(wire.Transfer), func(string)) {}

func (fakeTransfers) List(context.Context) ([]wire.Transfer, error) { return nil, nil }

func tempDirs(t *testing.T) home.Dirs {
	t.Helper()
	dirs, err := home.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// withKeyFile returns the folders of an engine whose store has its key in a file.
func withKeyFile(t *testing.T) (dirs home.Dirs, keyFile string) {
	t.Helper()
	dirs, keyFile = tempDirs(t), filepath.Join(t.TempDir(), "key")
	if err := Init(t.Context(), dirs, vault.File{}, keyFile); err != nil {
		t.Fatal(err)
	}
	return dirs, keyFile
}

// theseChanges is a list that somebody has when the engine ends.
type theseChanges struct {
	fakeChanges
	states []wire.ChangeState
}

func (c theseChanges) List(ctx context.Context) (all []wire.Change, err error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for _, state := range c.states {
		all = append(all, wire.Change{State: state})
	}
	return all, nil
}

// The last lines of the log say how many files are only on this computer. What was deleted and what stays here anyway does not count.
func TestUnsentFilesAtTheEnd(t *testing.T) {
	if n, err := unsentFiles(t.Context(), fakeChanges{}); n != 0 || err != nil {
		t.Errorf("%d of none, %v", n, err)
	}
	all := theseChanges{states: []wire.ChangeState{wire.ChangeQueued, wire.ChangeInterrupted, wire.ChangeDeleted, wire.ChangeKept}}
	if n, err := unsentFiles(t.Context(), all); n != 2 || err != nil {
		t.Errorf("%d files are only here, and not 2: %v", n, err)
	}
	late, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := unsentFiles(late, all); err == nil {
		t.Error("without an answer, there are none")
	}
}

// A request that hangs, as on a disk that stands still, takes all the time that requests have at the end. The log says it all the same.
func TestLastLineAfterARequestThatHangs(t *testing.T) {
	limit, stderr := stopLimit, os.Stderr
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	called, goesOn := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { // after the end of the engine
		stopLimit, os.Stderr = limit, stderr
		log.Close()
	})
	stopLimit, os.Stderr = 20*time.Millisecond, log
	dirs := tempDirs(t)
	ctx, stop := context.WithCancel(t.Context())
	_, done := start(t, ctx, Options{Dirs: dirs}, &fakeCore{
		changes: theseChanges{states: []wire.ChangeState{wire.ChangeQueued}},
		files: func(context.Context) (wire.Listing, error) {
			close(called)
			<-goesOn
			return wire.Listing{}, nil
		},
	})
	c := connect(t, dirs)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = c.Raw(t.Context(), http.MethodGet, "/v1/connections/x/files", nil)
	}()
	<-called
	stop()
	wait(t, done)
	close(goesOn)
	<-ended
	text, err := os.ReadFile(log.Name())
	if err != nil || !strings.Contains(string(text), "requests did not end in time") || !strings.Contains(string(text), "only on this computer") || !strings.Contains(string(text), "files=1") {
		t.Errorf("the log has %s, %v", text, err)
	}
}

// start runs an engine until the test ends. The returned channel gets the result of Run.
func start(t *testing.T, ctx context.Context, opts Options, c *fakeCore) (wire.Engine, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	ready, done := make(chan wire.Engine, 1), make(chan error, 1)
	opts.Ready = func(info wire.Engine) { ready <- info }
	go func() {
		done <- run(ctx, opts, func(cfg rcl.Config, _, _ string, _ func() []string) (core, error) {
			c.store = cfg.Store
			return c, nil
		})
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		for range done {
		}
	})
	select {
	case info := <-ready:
		return info, done
	case err := <-done:
		select {
		case info := <-ready: // it has started, and was to stop at once
			ended := make(chan error, 1)
			ended <- err
			close(ended)
			return info, ended
		default:
		}
		t.Fatalf("the engine did not start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the engine did not start in time")
	}
	panic("unreachable")
}

func connect(t *testing.T, dirs home.Dirs) *client.Client {
	t.Helper()
	c, err := client.Connect(t.Context(), dirs)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wait(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the engine did not stop")
	}
}

func TestStopByRequest(t *testing.T) {
	dirs, _ := withKeyFile(t)
	c := &fakeCore{}
	c.close = func() {
		if _, err := dirs.ReadRuntime(); err != nil {
			t.Errorf("the runtime file went before the work had ended: %v", err)
		}
		// A renewed token can arrive until the last backend is closed.
		if err := c.store.SetOption("c_1", "token", "last"); err != nil {
			t.Errorf("the store was closed too early: %v", err)
		}
	}
	_, done := start(t, t.Context(), Options{Dirs: dirs, KeyFiles: vault.File{}}, c)
	if err := c.store.Add(store.Connection{ID: "c_1"}); err != nil {
		t.Fatal(err)
	}

	if _, err := connect(t, dirs).Raw(t.Context(), http.MethodPost, "/v1/engine/stop", nil); err != nil {
		t.Fatal(err)
	}
	wait(t, done)
	if _, err := dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("reading the runtime file: %v, want ErrNoEngine", err)
	}
	// The file belongs to the next engine now.
	if err := c.store.SetOption("c_1", "token", "too late"); wire.CodeOf(err) != wire.CodeEngineStopping {
		t.Errorf("a change after the end: %v", err)
	}

	next := &fakeCore{}
	start(t, t.Context(), Options{Dirs: dirs, KeyFiles: vault.File{}}, next)
	if c, err := next.store.Connection("c_1"); err != nil || c.Options["token"] != "last" {
		t.Errorf("after a restart: %+v, %v", c, err)
	}
}

func TestStopByContext(t *testing.T) {
	dirs := tempDirs(t)
	ctx, cancel := context.WithCancel(t.Context())
	_, done := start(t, ctx, Options{Dirs: dirs}, &fakeCore{})
	cancel()
	wait(t, done)

	// The home folder is free again.
	_, done = start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	select {
	case err := <-done:
		t.Fatalf("the next engine ended: %v", err)
	default:
	}
}

// Stopping must not wait for a call to a frozen server, and its client learns why the
// call ended.
func TestStopEndsRunningCalls(t *testing.T) {
	dirs := tempDirs(t)
	called := make(chan struct{})
	_, done := start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{
		files: func(ctx context.Context) (wire.Listing, error) {
			close(called)
			<-ctx.Done()
			return wire.Listing{}, wire.Errorf(wire.CodeRemoteTimeout, "timeout")
		},
	})
	c := connect(t, dirs)
	result := make(chan error, 1)
	go func() {
		_, err := c.Raw(t.Context(), http.MethodGet, "/v1/connections/x/files", nil)
		result <- err
	}()
	<-called
	if _, err := connect(t, dirs).Raw(t.Context(), http.MethodPost, "/v1/engine/stop", nil); err != nil {
		t.Fatal(err)
	}
	if err := <-result; wire.CodeOf(err) != wire.CodeEngineStopping {
		t.Errorf("the running call ended with %v, want %s", err, wire.CodeEngineStopping)
	}
	wait(t, done)
}

// Nor for a client that listens to the events, which would never end by themselves.
func TestStopEndsEvents(t *testing.T) {
	dirs := tempDirs(t)
	_, done := start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	c := connect(t, dirs)
	events := make(chan error, 1)
	go func() {
		_, err := c.Raw(t.Context(), http.MethodGet, "/v1/events", nil) // reads to the end
		events <- err
	}()
	select {
	case err := <-events:
		t.Fatalf("the events have ended before the engine: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	begin := time.Now()
	if _, err := connect(t, dirs).Raw(t.Context(), http.MethodPost, "/v1/engine/stop", nil); err != nil {
		t.Fatal(err)
	}
	if err := <-events; err != nil {
		t.Errorf("the stream was cut off: %v", err)
	}
	wait(t, done)
	if took := time.Since(begin); took > stopLimit/2 {
		t.Errorf("the stop took %v", took)
	}
}

// The session of a browser is only in the memory of the engine that has opened it.
func TestWebSessionsEndWithTheEngine(t *testing.T) {
	dirs := tempDirs(t)
	send := func(method, path, token, body string, answer any) int {
		t.Helper()
		f, err := dirs.ReadRuntime()
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, f.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if answer != nil {
			if err := json.NewDecoder(resp.Body).Decode(answer); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode
	}

	ctx, cancel := context.WithCancel(t.Context())
	_, done := start(t, ctx, Options{Dirs: dirs}, &fakeCore{})
	first, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	var used, open wire.Ticket
	var session wire.Session
	send(http.MethodPost, "/v1/ui/tickets", first.Token, "", &used)
	send(http.MethodPost, "/v1/ui/tickets", first.Token, "", &open)
	send(http.MethodPost, "/v1/ui/session", "", `{"ticket":"`+used.Ticket+`"}`, &session)
	if got := send(http.MethodGet, "/v1/engine", session.Token, "", nil); got != http.StatusOK {
		t.Fatalf("the session does not work: %d", got)
	}
	cancel()
	wait(t, done)

	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	if got := send(http.MethodGet, "/v1/engine", session.Token, "", nil); got != http.StatusUnauthorized {
		t.Errorf("the next engine knows the session: %d", got)
	}
	if got := send(http.MethodPost, "/v1/ui/session", "", `{"ticket":"`+open.Ticket+`"}`, nil); got != http.StatusUnauthorized {
		t.Errorf("the next engine knows the ticket: %d", got)
	}
}

func TestSecondEngine(t *testing.T) {
	dirs := tempDirs(t)
	info, _ := start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	before, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}

	err = run(t.Context(), Options{Dirs: dirs}, func(rcl.Config, string, string, func() []string) (core, error) {
		t.Error("the second engine started rclone")
		return &fakeCore{}, nil
	})
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("got %v, want ErrAlreadyRunning", err)
	}
	if want := "(process " + strconv.Itoa(info.PID) + ")"; !strings.Contains(err.Error(), want) {
		t.Errorf("%q does not contain %q", err, want)
	}
	if after, err := dirs.ReadRuntime(); err != nil || after != before {
		t.Errorf("the second engine changed the runtime file: %v, %v", after, err)
	}
}

// Two home folders can share one runtime folder, for example with different values of
// XDG_CONFIG_HOME. The second engine must not take the runtime file of the first away.
func TestSecondEngineWithTheSameRuntimeFolder(t *testing.T) {
	first, second := tempDirs(t), tempDirs(t)
	second.Runtime = first.Runtime
	info, _ := start(t, t.Context(), Options{Dirs: first}, &fakeCore{})
	before, err := first.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	err = run(t.Context(), Options{Dirs: second}, func(rcl.Config, string, string, func() []string) (core, error) {
		t.Error("the second engine started rclone")
		return &fakeCore{}, nil
	})
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), strconv.Itoa(info.PID)) {
		t.Fatalf("got %v, want ErrAlreadyRunning with the process id", err)
	}
	if after, err := first.ReadRuntime(); err != nil || after != before {
		t.Errorf("the second engine changed the runtime file: %v, %v", after, err)
	}
	// Its own home folder is free again.
	second.Runtime = tempDirs(t).Runtime
	start(t, t.Context(), Options{Dirs: second}, &fakeCore{})
}

// Clients that use another runtime folder do not find the first engine, so the second one
// has to say why it does not start.
func TestSecondEngineWithAnotherRuntimeFolder(t *testing.T) {
	first := tempDirs(t)
	second := first
	second.Runtime = tempDirs(t).Runtime
	start(t, t.Context(), Options{Dirs: first}, &fakeCore{})
	// Left over from a crash.
	if err := errors.Join(second.Create(), second.WriteRuntime(wire.RuntimeFile{API: 1, PID: 4711})); err != nil {
		t.Fatal(err)
	}
	err := run(t.Context(), Options{Dirs: second}, func(rcl.Config, string, string, func() []string) (core, error) {
		t.Error("the second engine started rclone")
		return &fakeCore{}, nil
	})
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), second.Runtime+"; check XDG_RUNTIME_DIR") || strings.Contains(err.Error(), "process") {
		t.Errorf("got %v, want ErrAlreadyRunning with the reason", err)
	}
	// The runtime folder is free again.
	free := tempDirs(t)
	free.Runtime = second.Runtime
	start(t, t.Context(), Options{Dirs: free}, &fakeCore{})
}

// The state folder has the list of transfers, and files for a moment, which the second engine would delete at its start.
func TestSecondEngineWithTheSameStateFolder(t *testing.T) {
	first, second := tempDirs(t), tempDirs(t)
	second.State = first.State
	start(t, t.Context(), Options{Dirs: first}, &fakeCore{})
	spool := filepath.Join(first.Temp(), "rclone-spool1")
	if err := os.WriteFile(spool, []byte("half of a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // or an engine that starts would run for ever
	defer cancel()
	err := run(ctx, Options{Dirs: second}, func(rcl.Config, string, string, func() []string) (core, error) {
		t.Error("the second engine started rclone")
		return &fakeCore{}, nil
	})
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), "check XDG_STATE_HOME") {
		t.Errorf("got %v, want ErrAlreadyRunning with the reason", err)
	}
	if _, err := os.Stat(spool); err != nil {
		t.Error(err)
	}
	// Its own folders are free again.
	second.State = tempDirs(t).State
	start(t, t.Context(), Options{Dirs: second}, &fakeCore{})
}

// XDG_CONFIG_HOME and XDG_RUNTIME_DIR can have the same value.
func TestOneFolderForEverything(t *testing.T) {
	dirs := tempDirs(t)
	dirs.Runtime = dirs.Config
	info, _ := start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	err := run(t.Context(), Options{Dirs: dirs}, func(rcl.Config, string, string, func() []string) (core, error) {
		t.Error("the second engine started rclone")
		return &fakeCore{}, nil
	})
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), strconv.Itoa(info.PID)) {
		t.Errorf("got %v, want ErrAlreadyRunning with the process id", err)
	}
}

// A program that connects and does not finish its request must not hold a connection.
func TestHeadersThatNeverEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 5 seconds, the time limit for headers")
	}
	t.Parallel()
	dirs := tempDirs(t)
	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	f, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", strings.TrimPrefix(f.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /v1/engine HTTP/1.1\r\nHost: 127.0.0.1\r\nX: "); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Errorf("the connection is still open: %v", err)
	}
}

// Nor must one that never reads the answers, whether they come from the API or from Go's
// HTTP server itself.
func TestAnswersThatNobodyReads(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 30 seconds, the time limit for taking an answer")
	}
	t.Parallel()
	dirs := tempDirs(t)
	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	f, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []string{"GET /v1/hello", "OPTIONS *"} {
		t.Run(request, func(t *testing.T) {
			t.Parallel()
			conn, err := net.Dial("tcp", strings.TrimPrefix(f.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			// The 30 seconds begin when the answers have filled all buffers, which takes a slow
			// computer a while.
			conn.SetWriteDeadline(time.Now().Add(5 * time.Minute))
			requests := strings.Repeat(request+" HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", 100)
			for err == nil {
				_, err = io.WriteString(conn, requests)
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				t.Error("the connection is still open")
			}
		})
	}
}

func TestFailedStartLeavesNothingBehind(t *testing.T) {
	dirs := tempDirs(t)
	if err := dirs.Create(); err != nil {
		t.Fatal(err)
	}
	// Left over from a crash.
	if err := dirs.WriteRuntime(wire.RuntimeFile{API: 1, PID: 1}); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("broken")
	err := run(t.Context(), Options{Dirs: dirs}, func(rcl.Config, string, string, func() []string) (core, error) { return nil, failure })
	if !errors.Is(err, failure) {
		t.Errorf("got %v, want %v", err, failure)
	}
	if _, err := dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("reading the runtime file: %v, want ErrNoEngine", err)
	}
	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{}) // the lock is free
}

func TestWarnings(t *testing.T) {
	dirs, keyFile := withKeyFile(t)
	info, _ := start(t, t.Context(), Options{Dirs: dirs, KeyFiles: vault.File{}}, &fakeCore{warnings: []string{"from rclone"}})
	if want := []string{store.KeyFileWarning(keyFile), "from rclone"}; !slices.Equal(info.Warnings, want) {
		t.Errorf("warnings are %q, want %q", info.Warnings, want)
	}
	if info.Store != string(store.Ready) || info.PID != os.Getpid() || info.StartedAt.IsZero() {
		t.Errorf("incomplete answer: %+v", info)
	}

	info, _ = start(t, t.Context(), Options{Dirs: tempDirs(t), InitCommand: "filebridge init"}, &fakeCore{})
	if info.Store != string(store.Uninitialised) || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "filebridge init") {
		t.Errorf("without a store: %+v", info)
	}
}

// On a desktop, the first start needs nothing from the user.
func TestFirstStartWithAVault(t *testing.T) {
	dirs, system := tempDirs(t), &fakeVault{}
	for range 2 {
		c := &fakeCore{}
		ctx, stop := context.WithCancel(t.Context())
		info, done := start(t, ctx, Options{Dirs: dirs, KeyFiles: vault.File{}, Vault: system}, c)
		if info.Store != string(store.Ready) || len(info.Warnings) != 0 {
			t.Errorf("got %+v", info)
		}
		if _, err := c.store.Connections(); err != nil {
			t.Error(err)
		}
		stop()
		wait(t, done)
	}
	if system.stored != 1 {
		t.Errorf("%d keys were stored", system.stored)
	}
}

// While the vault waits for the password of the user, clients can already ask the engine why,
// and it can be stopped.
func TestVaultThatWaitsForTheUser(t *testing.T) {
	const limit = 3 * time.Second // as long as a request waits for the vault
	dirs := tempDirs(t)
	begin := time.Now()
	ctx, stop := context.WithCancel(t.Context())
	info, done := start(t, ctx, Options{Dirs: dirs, Vault: lockedVault{}}, &fakeCore{})
	connect(t, dirs)
	if took := time.Since(begin); took >= limit {
		t.Errorf("the engine was reachable after %v", took)
	}
	if info.Store != string(store.Locked) || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "If a window asks") {
		t.Errorf("got %+v", info)
	}
	stop()
	wait(t, done)

	begin = time.Now()
	_, done = start(t, ctx, Options{Dirs: dirs, Vault: lockedVault{}}, &fakeCore{})
	wait(t, done)
	if took := time.Since(begin); took >= limit {
		t.Errorf("a start that was stopped at once took %v", took)
	}
}

// Transfers that wait for the store go on when the user has unlocked the vault, without a
// request of a client.
func TestVaultThatOpensLater(t *testing.T) {
	system := &slowVault{answer: make(chan struct{})}
	c := &fakeCore{opened: make(chan struct{})}
	info, _ := start(t, t.Context(), Options{Dirs: tempDirs(t), Vault: system}, c)
	if info.Store != string(store.Locked) {
		t.Errorf("got %+v", info)
	}
	select {
	case <-c.opened:
		t.Error("the store is locked, and was said to be open")
	case <-time.After(50 * time.Millisecond):
	}
	close(system.answer)
	select {
	case <-c.opened:
	case <-time.After(10 * time.Second):
		t.Error("nobody was told that the store is open")
	}
}

// slowVault waits for a user who takes a while.
type slowVault struct {
	fakeVault
	answer chan struct{}
}

func (s *slowVault) Get(ctx context.Context, name string) ([]byte, error) {
	<-s.answer
	return s.fakeVault.Get(ctx, name)
}

// lockedVault waits for a user who never answers.
type lockedVault struct{ vault.Source }

func (lockedVault) Kind() string { return "fake" }

func (lockedVault) Get(ctx context.Context, _ string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// fakeVault keeps one key in memory.
type fakeVault struct {
	name   string
	key    []byte
	stored int
}

func (f *fakeVault) Kind() string { return "fake" }

func (f *fakeVault) Get(_ context.Context, name string) ([]byte, error) {
	if f.key == nil || name != f.name {
		return nil, vault.ErrNotFound
	}
	return f.key, nil
}

func (f *fakeVault) Put(_ context.Context, name string, key []byte) error {
	f.name, f.key = name, key
	f.stored++
	return nil
}

func (f *fakeVault) Delete(context.Context, string) error { return errors.New("not expected") }

// Only this computer reaches the API. An engine that listens at every address would also answer at these two, which need no network.
func TestListensOnlyAtItsAddress(t *testing.T) {
	dirs := tempDirs(t)
	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	f, err := dirs.ReadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(f.URL, "http://"))
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("it says that it is at %s: %v", f.URL, err)
	}
	for _, other := range []string{"127.0.0.2", "::1"} {
		if conn, err := net.DialTimeout("tcp", net.JoinHostPort(other, port), time.Second); err == nil {
			conn.Close()
			t.Errorf("somebody answers at %s too", other)
		}
	}
}

func TestLockFilesArePrivate(t *testing.T) {
	dirs := tempDirs(t)
	start(t, t.Context(), Options{Dirs: dirs}, &fakeCore{})
	for _, path := range []string{
		filepath.Join(dirs.Config, "engine.lock"), filepath.Join(dirs.Runtime, "runtime.lock"), filepath.Join(dirs.State, "state.lock"),
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode&0o077 != 0 && os.PathSeparator == '/' {
			t.Errorf("%s has mode %v", path, mode)
		}
	}
}

// An engine that was killed can be unable to end. The next one frees it, and only then.
func TestLockAfterAnEngineThatCannotEnd(t *testing.T) {
	dirs := tempDirs(t)
	if err := dirs.Create(); err != nil {
		t.Fatal(err)
	}
	last, err := lock(dirs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockSoon(t.Context(), dirs, func() bool { return false }); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("next to an engine that lives: %v", err)
	}
	unlock, err := lockSoon(t.Context(), dirs, func() bool {
		time.AfterFunc(100*time.Millisecond, last)
		return true
	})
	if err != nil {
		t.Fatalf("after the end of the last one: %v", err)
	}
	defer unlock()
	start := time.Now()
	if _, err := lockSoon(t.Context(), dirs, func() bool { return true }); !errors.Is(err, ErrAlreadyRunning) || time.Since(start) < freeLimit {
		t.Errorf("one that still does not end: %v after %v", err, time.Since(start))
	}
}

// The system can hold the locks of an engine that was killed for a moment longer than its process.
func TestLockRightAfterAnEngineWasKilled(t *testing.T) {
	dirs := tempDirs(t)
	if err := dirs.Create(); err != nil {
		t.Fatal(err)
	}
	last, err := lock(dirs)
	if err != nil {
		t.Fatal(err)
	}
	was := exec.Command(os.Args[0], "-test.run", "^$")
	if err := errors.Join(was.Run(), dirs.WriteRuntime(wire.RuntimeFile{API: 1, PID: was.Process.Pid})); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, last)
	unlock, err := lockSoon(t.Context(), dirs, func() bool { return false })
	if err != nil {
		t.Fatalf("after one that has gone: %v", err)
	}
	defer unlock()
	if err := dirs.WriteRuntime(wire.RuntimeFile{API: 1, PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := lockSoon(t.Context(), dirs, func() bool { return false }); !errors.Is(err, ErrAlreadyRunning) || time.Since(start) > freeLimit/2 {
		t.Errorf("next to one that lives: %v after %v", err, time.Since(start))
	}
}

// noPause is what the fake core says about the pause for everything.
type noPause struct{}

func (noPause) Paused() wire.Pause                                          { return wire.Pause{} }
func (noPause) PauseAll(context.Context, wire.NewPause) (wire.Pause, error) { return wire.Pause{}, nil }
func (noPause) ResumeAll(context.Context) (wire.Pause, error)               { return wire.Pause{}, nil }
func (noPause) SubscribePause(func(wire.Pause))                             {}

// noEdits is for tests in which no file is open.
type noEdits struct{ api.Edits }

func (noEdits) Subscribe(func(wire.Edit), func(string)) {}
