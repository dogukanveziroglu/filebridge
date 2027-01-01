package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	token    = "fbk_test-token"
	proofKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
)

type fakeBackend struct{ api.Backend }

func (fakeBackend) Engine() wire.Engine { return wire.Engine{API: 1, EngineVersion: "test"} }
func (fakeBackend) Get(id string) (wire.Connection, error) {
	return wire.Connection{}, wire.Errorf(wire.CodeNotFound, "no connection has the id %q", id)
}
func (fakeBackend) Check(context.Context, string) (wire.Check, error) {
	return wire.Check{}, &wire.Error{Code: wire.CodeTrustRequired, Message: "new key",
		Details: &wire.Details{Challenge: &wire.Challenge{ID: "ch"}}}
}

type fakeTransfers struct{ api.Transfers }

func (fakeTransfers) Subscribe(func(wire.Transfer), func(string)) {}

func (fakeTransfers) List(context.Context) ([]wire.Transfer, error) { return nil, nil }

type anyJobs = api.Jobs // the field of an api.Jobs would hide its method of that name

type fakeJobs struct{ anyJobs }

func (fakeJobs) Subscribe(func(wire.Job), func(string), func(wire.Run)) {}

type fakeEdits struct{ api.Edits }

func (fakeEdits) Subscribe(func(wire.Edit), func(string)) {}

type fakeVolumes struct{ api.Volumes }

func (fakeVolumes) Subscribe(func(wire.Volume), func(string)) {}

type fakeChanges struct{ api.Changes }

func (fakeChanges) Subscribe(func(wire.Change), func(string)) {}
func (fakeChanges) SubscribeRoom(func(wire.UnsentRoom))       {}

type fakePauses struct{ api.Pauses }

func (fakePauses) SubscribePause(func(wire.Pause)) {}

type anyNotices = api.Notices // as anyJobs

type fakeNotices struct{ anyNotices }

func (fakeNotices) SubscribeNotices(func(wire.Notices)) {}

type fakeSpeeds struct{ api.Speeds }

type fakeContacts struct{}

func (fakeContacts) Subscribe(func(wire.Contact)) {}

func (fakeSpeeds) Subscribe(func(wire.Speed)) {}

// startEngine serves the real API with a fake backend.
func startEngine(t *testing.T) *httptest.Server { return startWith(t, http.NotFoundHandler()) }

func startWith(t *testing.T, screens http.Handler) *httptest.Server {
	server := httptest.NewUnstartedServer(nil)
	key, _ := hex.DecodeString(proofKey)
	server.Config.Handler = api.New(api.Config{
		Backend:     fakeBackend{},
		Transfers:   fakeTransfers{},
		Volumes:     fakeVolumes{},
		Changes:     fakeChanges{},
		Speeds:      fakeSpeeds{},
		Pauses:      fakePauses{},
		Notices:     fakeNotices{},
		Contacts:    fakeContacts{},
		Jobs:        fakeJobs{},
		Edits:       fakeEdits{},
		Credentials: []api.Credentials{{Client: "owner", TokenHash: sha256.Sum256([]byte(token)), ProofKey: key}},
		Address:     server.Listener.Addr().String(),
		Logger:      slog.New(slog.DiscardHandler),
		Redactor:    redact.New(),
		Screens:     screens,
	})
	server.Start()
	t.Cleanup(server.Close)
	return server
}

// runtimeFile returns folders whose runtime file points to the address.
func runtimeFile(t *testing.T, address string, change func(*wire.RuntimeFile)) home.Dirs {
	t.Helper()
	dirs, err := home.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := wire.RuntimeFile{API: wire.APIVersion, URL: address, Client: "owner", Token: token, ProofKey: proofKey, PID: os.Getpid()}
	if change != nil {
		change(&f)
	}
	if err := errors.Join(dirs.Create(), dirs.WriteRuntime(f)); err != nil {
		t.Fatal(err)
	}
	return dirs
}

// The engine of the desktop runs, and a command from cron looks for it. If the two do not fit, "no engine is running" would send people the wrong way.
func TestFindSaysWhatIsWrongElsewhere(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has two places")
	}
	for name, test := range map[string]struct {
		change func(*wire.RuntimeFile)
		want   string
	}{
		"it fits":             {func(*wire.RuntimeFile) {}, ""},
		"another version":     {func(f *wire.RuntimeFile) { f.API = 99 }, "speaks version 99 of the API"},
		"a crash has left it": {func(f *wire.RuntimeFile) { f.URL = "http://127.0.0.1:1" }, home.ErrNoEngine.Error()},
	} {
		dirs := runtimeFile(t, startEngine(t).URL, nil)
		dirs.Root = ""
		there := dirs
		there.Runtime = filepath.Join(dirs.Config, "run")
		f := wire.RuntimeFile{API: wire.APIVersion, URL: startEngine(t).URL, Client: "owner", Token: token, ProofKey: proofKey, PID: os.Getpid(), Config: dirs.Config}
		test.change(&f)
		if err := errors.Join(os.MkdirAll(there.Runtime, 0o700), dirs.RemoveRuntime(), there.WriteRuntime(f)); err != nil {
			t.Fatal(err)
		}
		dirs.Runtime = filepath.Join(t.TempDir(), "session")
		_, at, err := Find(t.Context(), dirs)
		if test.want == "" && (err != nil || at != there) || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: got %+v, %v", name, at, err)
		}
	}
}

func TestRequests(t *testing.T) {
	c, err := Connect(t.Context(), runtimeFile(t, startEngine(t).URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, err := c.Raw(t.Context(), http.MethodGet, "/v1/engine", nil)
	if err != nil || !strings.HasPrefix(string(body), `{"api":1,"engine_version":"test"`) {
		t.Errorf("got %s, %v", body, err)
	}

	_, err = c.Raw(t.Context(), http.MethodGet, "/v1/connections/c_1", nil)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeNotFound || e.Message != `no connection has the id "c_1"` {
		t.Errorf("got %v", err)
	}
	_, err = c.Raw(t.Context(), http.MethodPost, "/v1/connections/c_1/check", nil)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Details == nil || e.Details.Challenge == nil || e.Details.Challenge.ID != "ch" {
		t.Errorf("the challenge is missing: %v", err)
	}
	// Sending a changed password would be worse than an error.
	n := wire.NewConnection{Options: map[string]string{"pass": "\xff"}}
	if _, err = c.Raw(t.Context(), http.MethodPost, "/v1/connections", n); err == nil {
		t.Error("text that is not valid UTF-8 was sent")
	}
}

func TestScreens(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusFound} {
		server := startWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://evil.example/")
			w.WriteHeader(status)
		}))
		c, err := Connect(t.Context(), runtimeFile(t, server.URL, nil))
		if err != nil {
			t.Fatal(err)
		}
		address, err := c.Screens(t.Context())
		if status == http.StatusOK && (err != nil || address != server.URL+"/") {
			t.Errorf("got %q, %v", address, err)
		}
		if status != http.StatusOK && (address != "" || err == nil || !strings.Contains(err.Error(), server.URL)) {
			t.Errorf("status %d: got %q, %v", status, address, err)
		}
	}
}

func TestNoEngine(t *testing.T) {
	empty, err := home.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A port that was free a moment ago.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()
	for name, dirs := range map[string]home.Dirs{
		"no runtime file":    empty,
		"stale runtime file": runtimeFile(t, "http://"+listener.Addr().String(), nil),
	} {
		if _, err := Connect(t.Context(), dirs); !errors.Is(err, home.ErrNoEngine) {
			t.Errorf("%s: got %v, want ErrNoEngine", name, err)
		}
	}
}

// Whoever took the port over after a crash must not see the token.
func TestStrangerGetsNoToken(t *testing.T) {
	engine := startEngine(t)
	engineURL, err := url.Parse(engine.URL)
	if err != nil {
		t.Fatal(err)
	}
	for name, handler := range map[string]http.Handler{
		"unrelated server": http.NotFoundHandler(),
		"invented proof": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"product":"filebridge","api":1,"proof":"`+strings.Repeat("00", 32)+`"}`)
		}),
		"relay to the real engine": &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(engineURL) }},
		"redirect to the engine":   http.RedirectHandler(engine.URL+"/v1/hello", http.StatusTemporaryRedirect),
	} {
		t.Run(name, func(t *testing.T) {
			var requests, tokens atomic.Int32
			stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("Authorization") != "" {
					tokens.Add(1)
				}
				handler.ServeHTTP(w, r)
			}))
			defer stranger.Close()
			if _, err := Connect(t.Context(), runtimeFile(t, stranger.URL, nil)); !errors.Is(err, home.ErrNoEngine) {
				t.Errorf("got %v, want ErrNoEngine", err)
			}
			if requests.Load() == 0 || tokens.Load() != 0 {
				t.Errorf("%d requests, %d with a token", requests.Load(), tokens.Load())
			}
		})
	}
}

// The port can also change hands between two requests of one client.
func TestStrangerAfterConnect(t *testing.T) {
	engine := startEngine(t)
	address := engine.Listener.Addr().String()
	c, err := Connect(t.Context(), runtimeFile(t, engine.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Raw(t.Context(), http.MethodGet, "/v1/engine", nil); err != nil {
		t.Fatal(err)
	}
	engine.Close()

	listener, err := net.Listen("tcp4", address)
	if err != nil {
		t.Skipf("the port is taken: %v", err)
	}
	var tokens atomic.Int32
	stranger := &httptest.Server{Listener: listener, Config: &http.Server{
		Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				tokens.Add(1)
			}
		}),
	}}
	stranger.Start()
	defer stranger.Close()
	if _, err := c.Raw(t.Context(), http.MethodGet, "/v1/engine", nil); !errors.Is(err, home.ErrNoEngine) {
		t.Errorf("got %v, want ErrNoEngine", err)
	}
	if tokens.Load() != 0 {
		t.Error("the token went to another program")
	}
}

// A stranger must not be able to fill the memory either.
func TestEndlessAnswer(t *testing.T) {
	for name, line := range map[string]string{
		"headers":    "X-Header: " + strings.Repeat("x", 1000) + "\r\n",
		"one header": strings.Repeat("x", 1000),
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			sent := make(chan int, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				total, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\nX: ")
				for err == nil {
					var n int
					n, err = io.WriteString(conn, line)
					total += n
				}
				sent <- total
			}()
			start := time.Now()
			if _, err := Connect(t.Context(), runtimeFile(t, "http://"+listener.Addr().String(), nil)); !errors.Is(err, home.ErrNoEngine) {
				t.Errorf("got %v, want ErrNoEngine", err)
			}
			if took := time.Since(start); took > helloLimit/2 {
				t.Errorf("the client read for %v", took)
			}
			// What was sent but not read is in the buffers of the system.
			if n := <-sent; n > 32<<20 {
				t.Errorf("the client took %d bytes", n)
			}
		})
	}
}

func TestSilentStranger(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0") // accepts, but never answers
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = Connect(ctx, runtimeFile(t, "http://"+listener.Addr().String(), nil))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want a timeout", err)
	}
}

func TestBadRuntimeFile(t *testing.T) {
	engine := startEngine(t)
	for name, test := range map[string]struct {
		change func(*wire.RuntimeFile)
		want   string
	}{
		"another API version": {func(f *wire.RuntimeFile) { f.API = 2 }, "version 2"},
		"empty proof key":     {func(f *wire.RuntimeFile) { f.ProofKey = "" }, "no valid proof key"},
		"another computer":    {func(f *wire.RuntimeFile) { f.URL = "http://192.0.2.1:80" }, "not an address on this computer"},
		"host name":           {func(f *wire.RuntimeFile) { f.URL = "http://engine.example:80" }, "not an address on this computer"},
	} {
		_, err := Connect(t.Context(), runtimeFile(t, engine.URL, test.change))
		if err == nil || errors.Is(err, home.ErrNoEngine) || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, test.want)
		}
	}
}

// eventServer proves that it is the engine, and then sends what the test wants as events.
func eventServer(t *testing.T, send func(w http.ResponseWriter, r *http.Request)) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", send)
	front := httptest.NewUnstartedServer(mux)
	mux.HandleFunc("GET /v1/hello", func(w http.ResponseWriter, r *http.Request) { // for its own address
		key, _ := hex.DecodeString(proofKey)
		io.WriteString(w, `{"product":"filebridge","api":1,"proof":"`+api.Proof(key, r.URL.Query().Get("nonce"), r.Host)+`"}`)
	})
	front.Start()
	t.Cleanup(func() { front.CloseClientConnections(); front.Close() })
	c, err := Connect(t.Context(), runtimeFile(t, front.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEvents(t *testing.T) {
	large := strings.Repeat("x", 3<<20)
	sends := "id: a-1\n\n:\n\nid: a-2\nevent: transfer\ndata: {\"id\":\"t: 1\"}\n\nid: a-3\nevent: resync\ndata:\n\nid: a-4\nevent: run\ndata: " + large + "\n\nevent: cut"
	c := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("the stream has no token")
		}
		io.WriteString(w, sends)
	})
	var got []string
	began := 0
	err := c.Events(t.Context(), func() error { began++; return nil }, func(e Event) error {
		if began != 1 {
			t.Error("an event has come before the stream has begun")
		}
		got = append(got, e.Name+" "+string(e.Data))
		return nil
	})
	if want := []string{"transfer {\"id\":\"t: 1\"}", "resync ", "run " + large}; err == nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %d events, %.200q, %v", len(got), got, err)
	}
	stop := errors.New("enough")
	if err := c.Events(t.Context(), func() error { return nil }, func(Event) error { return stop }); err != stop {
		t.Errorf("got %v", err)
	}
	if err := c.Events(t.Context(), func() error { return stop }, nil); err != stop {
		t.Errorf("got %v", err)
	}
}

// An engine that stands still keeps its connections open, and says nothing.
func TestSilentEvents(t *testing.T) {
	const limit = 200 * time.Millisecond
	old := silentFor
	silentFor = limit
	defer func() { silentFor = old }()
	c := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		for range 5 {
			io.WriteString(w, ":\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(limit / 2)
		}
		<-r.Context().Done()
	})
	begin := time.Now()
	if err := c.Events(t.Context(), func() error { return nil }, func(Event) error { return nil }); err == nil {
		t.Error("the stream has ended without an error")
	}
	if lasted := time.Since(begin); lasted < 2*limit || lasted > 20*time.Second {
		t.Errorf("it lasted %s", lasted)
	}

	// It can also stand still before the stream has begun.
	c = eventServer(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := c.Events(ctx, func() error { t.Error("it has begun"); return nil }, nil); err == nil || ctx.Err() != nil {
		t.Errorf("an engine that never answers: %v", err)
	}
}

func TestOtherVersion(t *testing.T) {
	dirs := runtimeFile(t, startEngine(t).URL, func(f *wire.RuntimeFile) { f.API = 7 })
	_, err := Connect(t.Context(), dirs)
	if e, ok := errors.AsType[OtherVersionError](err); !ok || e != 7 || !strings.Contains(err.Error(), "version 7 of the API, this program speaks version 1") {
		t.Errorf("got %v", err)
	}
}
