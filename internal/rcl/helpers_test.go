package rcl

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

// fakeStore is the in-memory store with some differences: saves of rclone can fail, and reads too, Add replaces a connection, as an
// edit will do, something can happen between two reads or before Settle, and an edit can take long. Reads go on meanwhile, as with a slow disk.
type fakeStore struct {
	*store.Memory
	mu         sync.Mutex
	saveErr    error
	replaceErr error                         // of Edit
	editing    func(edit func() error) error // what Edit does in place of edit alone, if set
	onSettle   func() error                  // what comes before Settle, if set
	locked     int                           // how many of the next reads of a connection fail
	reads      int                           // of a connection
	at         int                           // the number of the read before which then runs, or 0
	then       func()
}

func (s *fakeStore) Settle(c store.Connection) error {
	if s.onSettle != nil {
		if err := s.onSettle(); err != nil {
			return err
		}
	}
	return s.Memory.Settle(c)
}

func newFakeStore() *fakeStore { return &fakeStore{Memory: store.NewMemory()} }

func (s *fakeStore) failSaves(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveErr = err
}

func (s *fakeStore) save(do func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	return do()
}

func (s *fakeStore) Connection(id string) (store.Connection, error) {
	s.mu.Lock()
	if s.locked > 0 {
		s.locked--
		s.mu.Unlock()
		return store.Connection{}, wire.Errorf(wire.CodeStoreLocked, "locked")
	}
	s.reads++
	do := s.then
	if s.reads != s.at {
		do = nil
	}
	s.mu.Unlock()
	if do != nil {
		do()
	}
	return s.Memory.Connection(id)
}

// beforeRead lets something happen before the nth read of a connection from now on, or for a moment beside it, if it waits for the end of
// the read. The function that it returns says whether that has happened, and waits for its end.
func (s *fakeStore) beforeRead(n int, do func()) (hasHappened func() bool) {
	done := make(chan struct{})
	then := func() {
		go func() {
			defer close(done)
			do()
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Millisecond):
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads, s.at, s.then = 0, n, then
	return func() bool {
		s.mu.Lock()
		has := s.reads >= n
		s.at = 0
		s.mu.Unlock()
		if has {
			<-done
		}
		return has
	}
}

func (s *fakeStore) Add(c store.Connection) error {
	_ = s.Delete(c.ID)
	return s.Memory.Add(c)
}

func (s *fakeStore) Edit(id string, keys []store.TrustedKey, change func(*store.Connection) error) error {
	if s.replaceErr != nil {
		return s.replaceErr
	}
	edit := func() error { return s.Memory.Edit(id, keys, change) }
	if s.editing != nil {
		return s.editing(edit)
	}
	return edit()
}

// withOptions gives a connection new options, for Runtime.Edit.
func withOptions(values map[string]string) func(*store.Connection) error {
	return func(c *store.Connection) error {
		maps.Copy(c.Options, values)
		return nil
	}
}

func (s *fakeStore) SetOption(id, name, value string) error {
	return s.save(func() error { return s.Memory.SetOption(id, name, value) })
}

func (s *fakeStore) DeleteOption(id, name string) error {
	return s.save(func() error { return s.Memory.DeleteOption(id, name) })
}

func (s *fakeStore) AddAll(connections []store.Connection, keys []store.TrustedKey) error {
	return s.save(func() error { return s.Memory.AddAll(connections, keys) })
}

func (s *fakeStore) Trust(key store.TrustedKey) error {
	return s.save(func() error { return s.Memory.Trust(key) })
}

// trust approves the key of a server without asking.
func (s *fakeStore) trust(server *testssh.Server, key ssh.Signer) {
	_ = s.Trust(store.TrustedKey{
		Address: server.Addr(),
		Type:    key.PublicKey().Type(),
		Key:     base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	})
}

// testRuntime starts a Runtime on an empty fake store. The home folder is a temporary
// one, so that no library finds the real one. Create servers after it: they are then
// closed first, and nothing is left for Close to wait for.
func testRuntime(t *testing.T, change func(*limits)) (*Runtime, *fakeStore) {
	t.Helper()
	return runtimeWithLog(t, t.Output(), change)
}

// runtimeWithLog is for tests that read the log. It gets that at the start: what a backend of an earlier test has left can write to the log at any
// time, so nobody may exchange it later.
func runtimeWithLog(t *testing.T, log io.Writer, change func(*limits)) (*Runtime, *fakeStore) {
	t.Helper()
	return runtimeWithSpool(t, "", log, change)
}

// runtimeWithSpool starts every Runtime of these tests that runs in this process. The level of the log is always the same: it is a variable of
// rclone for the whole process, and what a backend of an earlier test has left reads it at any time.
func runtimeWithSpool(t *testing.T, spool string, log io.Writer, change func(*limits)) (*Runtime, *fakeStore) {
	t.Helper()
	for _, name := range []string{"HOME", "USERPROFILE"} {
		old := os.Getenv(name)
		_ = os.Setenv(name, t.TempDir()) // t.Setenv would forbid parallel subtests
		t.Cleanup(func() { _ = os.Setenv(name, old) })
	}
	l := defaultLimits
	if change != nil {
		change(&l)
	}
	s := newFakeStore()
	r, err := start(Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
		Store:     s,
		Logger:    slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Redactor:  redact.New(),
		Spool:     spool,
	}, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return r, s
}

// addSFTP stores a connection to a test server and returns its id.
func (s *fakeStore) addSFTP(id string, server *testssh.Server) string {
	options := server.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	return s.add(id, "sftp", options)
}

// trustedServer starts a server whose key is approved, with a connection to it.
func trustedServer(t *testing.T, s *fakeStore, id string, config testssh.Config) *testssh.Server {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config.HostKeys = []ssh.Signer{key}
	server := testssh.Start(t, config)
	s.trust(server, key)
	s.addSFTP(id, server)
	return server
}

func (s *fakeStore) add(id, typ string, options map[string]string) string {
	_ = s.Add(store.Connection{ID: id, Label: id, Type: typ, Options: options})
	return id
}

// limited runs calls that get no answer, with a time limit for which a test can wait. All other calls keep the usual one,
// because nobody knows how long a busy computer needs for an answer. Nothing else may call r meanwhile. An attempt to open
// a connection that is still running has had its time, by the usual limit too.
func limited(r *Runtime, limit time.Duration, calls func()) {
	r.mu.Lock() // the end of an earlier call can still be on its way, see leave
	usual := r.limits.call
	r.limits.call = limit
	r.mu.Unlock()
	calls()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limits.call = usual
	for _, g := range r.generations {
		if g.opening != nil {
			g.opening.started = time.Time{}
		}
	}
}

// withMoreTime runs a test with a short time limit, and with longer ones as long as it returns an error: what a slow computer needs does not
// grow with the limit, and a fault is there with each of them.
func withMoreTime(t *testing.T, limit time.Duration, test func(t *testing.T, limit time.Duration) error) {
	t.Helper()
	var err error
	for range 3 {
		if t.Run(limit.String(), func(t *testing.T) { err = test(t, limit) }); err == nil || t.Failed() {
			return
		}
		t.Logf("with a limit of %v: %v", limit, err)
		limit *= 4
	}
	t.Error(err)
}

// openOnly opens a connection and does nothing with it.
func openOnly(r *Runtime, id string) error {
	return r.use(context.Background(), id, func(context.Context, fs.Fs) error { return nil })
}

// wantCode fails the test unless err is a wire.Error with the code.
func wantCode(t *testing.T, err error, code wire.Code) *wire.Error {
	t.Helper()
	var e *wire.Error
	if !errors.As(err, &e) {
		t.Fatalf("got error %v, want code %s", err, code)
	}
	if e.Code != code {
		t.Fatalf("got error %v, want code %s", err, code)
	}
	return e
}

// wantChallenge returns the challenge of a trust_required error.
func wantChallenge(t *testing.T, err error) *wire.Challenge {
	t.Helper()
	e := wantCode(t, err, wire.CodeTrustRequired)
	if e.Details == nil || e.Details.Challenge == nil {
		t.Fatalf("%v has no challenge", err)
	}
	return e.Details.Challenge
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting: %s", what)
		}
	}
}

// inBuiltIn is a full path of this computer as the built-in connection has it.
func inBuiltIn(full string) string { return strings.TrimPrefix(filepath.ToSlash(full), "/") }
