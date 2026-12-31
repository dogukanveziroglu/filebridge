package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/dogukanveziroglu/filebridge/internal/vault"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var _ Store = (*Sealed)(nil)

// fakeSource is a vault or a set of key files, for which a test chooses the errors.
type fakeSource struct {
	kind string

	mu    sync.Mutex
	keys  map[string][]byte
	err   error         // of every call
	hold  chan struct{} // if set, Get waits until it is closed, like a vault that asks the user
	asked int           // how often Get was called

	hurried bool // Get had a time limit
}

func newSource(kind string) *fakeSource { return &fakeSource{kind: kind, keys: map[string][]byte{}} }

func (f *fakeSource) Kind() string { return f.kind }

func (f *fakeSource) Get(ctx context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	f.asked++
	_, f.hurried = ctx.Deadline()
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	key, ok := f.keys[name]
	if !ok {
		return nil, vault.ErrNotFound
	}
	return bytes.Clone(key), nil
}

func (f *fakeSource) Put(_ context.Context, name string, key []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if _, ok := f.keys[name]; ok {
		return errors.New("the name is taken")
	}
	f.keys[name] = bytes.Clone(key)
	return nil
}

func (f *fakeSource) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.keys, name)
	return f.err
}

// set changes what the source does.
func (f *fakeSource) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func (f *fakeSource) stored() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.keys)
}

const (
	keyPath = "/somewhere/key"
	// The percent sign must arrive in the texts as it is.
	initCommand = "filebridge --home /100%d init --key-file PATH"
)

// testStore is a store with a key file.
type testStore struct {
	*Sealed
	t    *testing.T
	cfg  Config
	keys *fakeSource
}

func (s *testStore) path() string { return filepath.Join(s.cfg.Dir, fileName) }

func newStore(t *testing.T) *testStore {
	t.Helper()
	keys := newSource("file")
	dir := filepath.Join(t.TempDir(), "100%d")
	must(t, os.Mkdir(dir, 0o700))
	s := &testStore{t: t, keys: keys, cfg: Config{Dir: dir, KeyFiles: keys, WithoutSecrets: onlyHost}}
	if err := Create(t.Context(), s.cfg.Dir, keys, keyPath); err != nil {
		t.Fatal(err)
	}
	s.reopen()
	return s
}

func onlyHost(c Connection) map[string]string { return map[string]string{"host": c.Options["host"]} }

func open(t *testing.T, cfg Config) *Sealed {
	t.Helper()
	s := openAndWait(cfg)
	t.Cleanup(func() { s.Close() })
	return s
}

// openAndWait is Open for a slow computer: it waits as long as a call does.
func openAndWait(cfg Config) *Sealed {
	s := Open(context.Background(), cfg)
	s.mu.Lock()
	a := s.attempt
	s.mu.Unlock()
	if a != nil {
		a.wait(a.patient)
	}
	return s
}

// reopen is a restart of the engine.
func (s *testStore) reopen() {
	s.t.Helper()
	if s.Sealed != nil {
		s.Close()
	}
	s.Sealed = open(s.t, s.cfg)
}

// copy opens the backup copy as if the user had restored it.
func (s *testStore) copy() *Sealed {
	s.t.Helper()
	cfg := s.cfg
	cfg.Dir = s.t.TempDir()
	write(s.t, filepath.Join(cfg.Dir, fileName), load(s.t, s.path()+backup))
	restored := open(s.t, cfg)
	wantState(s.t, restored, Ready)
	return restored
}

func load(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantState(t *testing.T, s *Sealed, want State) {
	t.Helper()
	if got := s.State(); got != want {
		t.Fatalf("state %s, want %s; warnings %q", got, want, s.Warnings())
	}
}

func wantCode(t *testing.T, what string, err error, want wire.Code) {
	t.Helper()
	if err == nil || wire.CodeOf(err) != want {
		t.Errorf("%s: got %v, want %s", what, err, want)
	}
}

// everyCall runs every method that needs the store.
func everyCall(s Store) map[string]error {
	_, list := s.Connections()
	_, one := s.Connection("c_1")
	_, _, key := s.TrustedKey("192.0.2.1:22")
	return map[string]error{
		"Connections": list, "Connection": one, "TrustedKey": key,
		"Add":          s.Add(Connection{ID: "c_new"}),
		"Delete":       s.Delete("c_1"),
		"Edit":         s.Edit("c_1", nil, func(c *Connection) error { c.Label = "x"; return nil }),
		"SetOption":    s.SetOption("c_1", "token", "x"),
		"DeleteOption": s.DeleteOption("c_1", "token"),
		"Trust":        s.Trust(TrustedKey{Address: "192.0.2.1:22"}),
	}
}

// wantUntouched checks that no use of the store changes a single file.
func wantUntouched(t *testing.T, s *Sealed, dir string, code wire.Code) {
	t.Helper()
	before := content(t, dir)
	for name, err := range everyCall(s) {
		wantCode(t, name, err, code)
	}
	if after := content(t, dir); !reflect.DeepEqual(before, after) {
		t.Errorf("the files have changed: %d before, %d after", len(before), len(after))
	}
}

func content(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	files := map[string]string{}
	for _, entry := range entries {
		files[entry.Name()] = string(load(t, filepath.Join(dir, entry.Name())))
	}
	return files
}

func nas() Connection {
	return Connection{
		ID: "c_1", Label: "My NAS şğü", Type: "sftp", Root: "/srv",
		Options:   map[string]string{"host": "nas.example.com", "pass": "obscured-password"},
		CreatedAt: time.Date(2026, 12, 23, 1, 2, 3, 4, time.UTC),
	}
}

func TestSealedSurvivesARestart(t *testing.T) {
	s := newStore(t)
	key := TrustedKey{Address: "nas.example.com:22", Type: "ssh-ed25519", Key: "AAAA", ApprovedAt: time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)}
	must(t, s.Add(nas()))
	must(t, s.Add(Connection{ID: "c_2", Label: "another"}))
	must(t, s.Trust(key))
	must(t, s.SetOption("c_1", "token", "renewed"))
	must(t, s.SetOption("c_1", "gone", "x"))
	must(t, s.DeleteOption("c_1", "gone"))
	must(t, s.Delete("c_2"))

	s.reopen()
	want := nas()
	want.Options["token"] = "renewed"
	if got, err := s.Connections(); err != nil || !reflect.DeepEqual(got, []Connection{want}) {
		t.Errorf("connections %+v, %v", got, err)
	}
	if got, found, err := s.TrustedKey(key.Address); err != nil || !found || got != key {
		t.Errorf("trusted key %+v, %v, %v", got, found, err)
	}
}

// All connections of an import are in one save, so a failure leaves nothing behind.
func TestSealedAddsAllOrNone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a mode closes no folder there, so the save would not fail")
	}
	s := newStore(t)
	must(t, s.Add(Connection{ID: "c_0"}))
	all := []Connection{{ID: "c_1"}, {ID: "c_2"}, {ID: "c_3"}}
	keys := []TrustedKey{{Address: "a:22", Key: "k"}}
	before, err := os.ReadFile(s.path())
	must(t, err)

	must(t, os.Chmod(s.cfg.Dir, 0o500))
	err = s.AddAll(all, keys)
	must(t, os.Chmod(s.cfg.Dir, 0o700))
	if os.Geteuid() != 0 { // root can write everywhere
		if wire.CodeOf(err) != wire.CodeStoreSaveFailed {
			t.Errorf("got %v", err)
		}
		if after, err := os.ReadFile(s.path()); err != nil || !bytes.Equal(before, after) {
			t.Errorf("the file has changed (%v)", err)
		}
		if list, err := s.Connections(); err != nil || len(list) != 1 {
			t.Errorf("got %v, %v", list, err)
		}
		must(t, s.AddAll(all, keys))
	}

	s.reopen()
	if list, err := s.Connections(); err != nil || len(list) != 4 {
		t.Errorf("after a restart: %v, %v", list, err)
	}
	if _, found, err := s.TrustedKey("a:22"); err != nil || !found {
		t.Errorf("the key is missing (%v)", err)
	}
	// The copy has the state before all of them.
	if list, err := s.copy().Connections(); err != nil || len(list) != 1 {
		t.Errorf("the copy: %v, %v", list, err)
	}
}

func TestSealedFileShowsNothing(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	must(t, s.Trust(TrustedKey{Address: "nas.example.com:22", Key: "AAAA"}))
	for name, data := range content(t, s.cfg.Dir) {
		line, sealed, _ := strings.Cut(data, "\n")
		var h map[string]any
		must(t, json.Unmarshal([]byte(line), &h))
		if len(h) != 4 || h["format"] != formatName || h["version"] != 1.0 || h["nonce"] == nil || h["slots"] == nil {
			t.Errorf("%s: header %s", name, line)
		}
		for _, secret := range []string{"NAS", "sftp", "/srv", "nas.example.com", "obscured", "host", "AAAA", string(s.keys.keys[keyPath])} {
			if strings.Contains(data, secret) {
				t.Errorf("%s shows %q", name, secret)
			}
		}
		if len(sealed) == 0 {
			t.Errorf("%s has no content", name)
		}
		if info, err := os.Stat(filepath.Join(s.cfg.Dir, name)); err != nil || os.PathSeparator == '/' && info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, %v", name, info.Mode(), err)
		}
	}
	if warnings := s.Warnings(); len(warnings) != 1 || !strings.Contains(warnings[0], keyPath) {
		t.Errorf("warnings %q, want one about the key file", warnings)
	}
}

// The same content must never give the same bytes, or a nonce would have been used twice.
func TestSealedNeverRepeatsANonce(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	seen := map[string]bool{}
	for range 50 {
		must(t, s.SetOption("c_1", "token", "x"))
		f, err := parse(load(t, s.path()))
		must(t, err)
		seen[string(f.Nonce)] = true
	}
	if len(seen) != 50 {
		t.Errorf("%d different nonces in 50 saves", len(seen))
	}
}

func TestFirstStart(t *testing.T) {
	system := newSource("secret-service")
	cfg := Config{Dir: t.TempDir(), KeyFiles: newSource("file"), Vault: system}
	s := open(t, cfg)
	wantState(t, s, Ready)
	if len(system.keys) != 1 || len(s.Warnings()) != 0 {
		t.Errorf("%d keys, warnings %q", len(system.keys), s.Warnings())
	}
	must(t, s.Add(nas()))
	s.Close()

	s = open(t, cfg)
	if _, err := s.Connection("c_1"); err != nil {
		t.Error(err)
	}
	if len(system.keys) != 1 {
		t.Errorf("the second start made another key")
	}
}

func TestNoVault(t *testing.T) {
	for name, system := range map[string]vault.Source{
		"none":        nil,
		"unavailable": &fakeSource{kind: "secret-service", err: vault.ErrUnavailable},
		"broken":      &fakeSource{kind: "secret-service", err: errors.New("no answer")},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Dir: t.TempDir(), KeyFiles: newSource("file"), Vault: system, InitCommand: initCommand}
			s := open(t, cfg)
			wantState(t, s, Uninitialised)
			wantUntouched(t, s, cfg.Dir, wire.CodeStoreUninitialised)
			if _, err := s.Connections(); !strings.Contains(err.Error(), initCommand) {
				t.Errorf("%v does not name the command that helps", err)
			}
			if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], initCommand) {
				t.Errorf("warnings %q", w)
			}
		})
	}
}

// A vault that comes up or is unlocked later is found without a restart.
func TestVaultIsTriedAgain(t *testing.T) {
	system := newSource("secret-service")
	system.err = vault.ErrLocked
	cfg := Config{Dir: t.TempDir(), Vault: system, InitCommand: initCommand}
	s := open(t, cfg)
	wantState(t, s, Locked)
	if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], initCommand) {
		t.Errorf("warnings %q", w)
	}
	wantUntouched(t, s, cfg.Dir, wire.CodeStoreLocked)
	system.set(func() { system.err = nil })
	must(t, s.Add(nas()))
	wantState(t, s, Ready)
	s.Close()

	for _, problem := range []error{vault.ErrLocked, vault.ErrUnavailable, vault.ErrNotFound, errors.New("no answer")} {
		system.set(func() { system.err = problem })
		s := open(t, cfg)
		wantState(t, s, Locked)
		wantUntouched(t, s, cfg.Dir, wire.CodeStoreLocked)
		system.set(func() { system.err = nil })
		if _, err := s.Connection("c_1"); err != nil {
			t.Errorf("after %v: %v", problem, err)
		}
		wantState(t, s, Ready)
	}
}

// The user may need minutes to type a password. Nobody else has to wait for that.
func TestWaitingForTheUser(t *testing.T) {
	system := newSource("secret-service")
	cfg := Config{Dir: t.TempDir(), Vault: system}
	s := open(t, cfg)
	must(t, s.Add(nas()))
	s.Close()

	defer func(p time.Duration) { patience = p }(patience)
	patience = 50 * time.Millisecond
	hold := make(chan struct{})
	system.hold, system.asked = hold, 0
	s = open(t, cfg)
	wantState(t, s, Locked)

	start := time.Now()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for name, err := range everyCall(s) {
				wantCode(t, name, err, wire.CodeStoreLocked)
			}
			s.Warnings()
		})
	}
	// The user's own disk needs nothing from the store.
	for _, id := range []string{wire.LocalID, "/", "/srv", `C:\`} {
		if _, err := s.Connection(id); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s: %v", id, err)
		}
	}
	wg.Wait()
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("160 calls took %v", took)
	}
	if n := system.count(); n != 1 {
		t.Errorf("the user was asked %d times", n)
	}
	if system.hurried {
		t.Error("the question has a time limit, so a second one would follow")
	}

	select {
	case <-s.Opened():
		t.Error("the locked store is said to be open")
	default:
	}
	close(hold)
	select {
	case <-s.Opened():
	case <-time.After(10 * time.Second):
		t.Fatal("the answer of the user had no effect")
	}
	wantState(t, s, Ready)
	if _, err := s.Connection("c_1"); err != nil {
		t.Error(err)
	}
}

// The engine can only tell the user why a window asks for a password when it has started.
func TestOpenDoesNotWaitForTheUser(t *testing.T) {
	defer func(m, p time.Duration) { moment, patience = m, p }(moment, patience)
	patience = time.Minute
	system := newSource("secret-service")
	system.hold = make(chan struct{})
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for _, test := range []struct {
		name   string
		ctx    context.Context
		moment time.Duration
	}{
		{"after a moment", t.Context(), 10 * time.Millisecond},
		{"while the engine stops", stopped, time.Minute},
	} {
		moment = test.moment
		start := time.Now()
		s := Open(test.ctx, Config{Dir: t.TempDir(), Vault: system})
		wantState(t, s, Locked)
		if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], "If a window asks") {
			t.Errorf("%s: warnings %q", test.name, w)
		}
		must(t, s.Close())
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s: %v", test.name, took)
		}
	}
}

// An answer that came just in time counts.
func TestAttemptThatHasEnded(t *testing.T) {
	a := &attempt{done: make(chan struct{})}
	close(a.done)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		if !a.wait(over) {
			t.Fatal("the result was not seen")
		}
	}
}

// A user can restore a store while the vault still asks for its password.
func TestStoreAppearsWhileTheVaultAsks(t *testing.T) {
	existing := newStore(t)
	must(t, existing.Add(nas()))
	file := load(t, existing.path())

	defer func(p time.Duration) { patience = p }(patience)
	patience = 10 * time.Millisecond
	system := newSource("secret-service")
	system.hold = make(chan struct{})
	cfg := Config{Dir: t.TempDir(), KeyFiles: existing.keys, Vault: system}
	s := open(t, cfg)
	write(t, filepath.Join(cfg.Dir, fileName), file)
	close(system.hold)
	patience = 10 * time.Second
	for deadline := time.Now().Add(10 * time.Second); s.State() != Ready; {
		s.Connections()
		if time.Now().After(deadline) {
			t.Fatalf("state %s, %q", s.State(), s.Warnings())
		}
	}
	if _, err := s.Connection("c_1"); err != nil {
		t.Error(err)
	}
	if !bytes.Equal(file, load(t, filepath.Join(cfg.Dir, fileName))) {
		t.Error("the restored store was replaced")
	}
}

func TestClose(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	before := content(t, s.cfg.Dir)
	must(t, s.Close())
	wantCode(t, "SetOption", s.SetOption("c_1", "token", "late"), wire.CodeEngineStopping)
	if !reflect.DeepEqual(before, content(t, s.cfg.Dir)) {
		t.Error("something was written after Close")
	}

	// It does not wait for the user either, and creates nothing any more.
	system := newSource("secret-service")
	system.hold = make(chan struct{})
	defer func(p time.Duration) { patience = p }(patience)
	patience = 10 * time.Millisecond
	cfg := Config{Dir: t.TempDir(), Vault: system}
	waiting := openAndWait(cfg)
	must(t, waiting.Close())
	if files := content(t, cfg.Dir); len(files) != 0 {
		t.Errorf("created %d files", len(files))
	}

	// Nor does a key stay that was made for a store which does not come any more.
	system.hold = nil
	waiting = openAndWait(Config{Dir: cfg.Dir, Vault: asksAgain{system}})
	for deadline := time.Now().Add(10 * time.Second); system.stored() != 1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no key was made, so this proves nothing")
		}
	}
	must(t, waiting.Close())
	if files := content(t, cfg.Dir); len(files) != 0 || system.stored() != 0 {
		t.Errorf("%d files and %d keys were left behind", len(files), system.stored())
	}
}

// asksAgain is a vault that asks the user before it gives a new key back.
type asksAgain struct{ *fakeSource }

func (a asksAgain) Put(ctx context.Context, name string, key []byte) error {
	defer a.set(func() { a.hold = make(chan struct{}) })
	return a.fakeSource.Put(ctx, name, key)
}

func TestWrongKey(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	right := s.keys.keys[keyPath]
	for _, wrong := range [][]byte{random(32), random(16), {}} {
		s.keys.set(func() { s.keys.keys[keyPath] = wrong })
		s.reopen()
		wantState(t, s.Sealed, WrongKey)
		wantUntouched(t, s.Sealed, s.cfg.Dir, wire.CodeStoreWrongKey)
	}
	// The right key helps without a restart.
	s.keys.set(func() { s.keys.keys[keyPath] = right })
	if _, err := s.Connection("c_1"); err != nil {
		t.Error(err)
	}
}

// Every single byte counts. Only the place of the key cannot be checked without the key, so
// there the store says that it does not find the key. It is never changed in any case.
func TestDamage(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	s.Close()
	good := load(t, s.path())
	source := bytes.Index(good, []byte(`"source":"file"`)) + len(`"source":"`)
	name := bytes.Index(good, []byte(keyPath))
	isPlace := func(i int) bool {
		return i >= source && i < source+len("file") || i >= name && i < name+len(keyPath)
	}

	must(t, os.Remove(s.path()+backup))
	check := func(what string, file []byte, want State) {
		t.Helper()
		write(t, s.path(), file)
		damaged := openAndWait(s.cfg)
		defer damaged.Close()
		if got := damaged.State(); got != want {
			t.Errorf("%s: state %s, want %s", what, got, want)
		}
		wantCode(t, what, damaged.SetOption("c_1", "token", "x"), damaged.problem.Code)
		if !bytes.Equal(file, load(t, s.path())) {
			t.Errorf("%s: the file was changed", what)
		}
	}
	for i := range good {
		file := bytes.Clone(good)
		file[i] ^= 1
		want := Damaged
		if isPlace(i) {
			want = Locked
		}
		check(fmt.Sprintf("byte %d (%q) changed", i, good[i]), file, want)
	}
	for n := range good {
		check(fmt.Sprintf("only %d bytes left", n), good[:n], Damaged)
	}
	check("one byte more", append(bytes.Clone(good), 0), Damaged)
	check("other files", []byte("{}\nhello"), Damaged)
	if left := content(t, s.cfg.Dir); len(left) != 1 {
		t.Errorf("%d files, want the store only", len(left))
	}
}

// Only a damaged store offers the copy, because taking it loses the last change.
func TestCopyIsOffered(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	must(t, s.Trust(TrustedKey{Address: "192.0.2.1:22"}))
	good := load(t, s.path())
	offers := func() bool {
		s.reopen()
		_, err := s.Connections()
		return err != nil && strings.Contains(err.Error(), s.path()+backup)
	}
	write(t, s.path(), good[:len(good)-1])
	if !offers() {
		t.Errorf("no copy is offered: %q", s.Warnings())
	}
	wantUntouched(t, s.Sealed, s.cfg.Dir, wire.CodeStoreDamaged)

	// The store is gone, but not its copy: this is no first start.
	must(t, os.Remove(s.path()))
	s.cfg.Vault = newSource("secret-service")
	if !offers() {
		t.Errorf("no copy is offered: %q", s.Warnings())
	}
	wantState(t, s.Sealed, Damaged)
	wantUntouched(t, s.Sealed, s.cfg.Dir, wire.CodeStoreDamaged)
	wantCode(t, "Create", Create(t.Context(), s.cfg.Dir, s.keys, "/new"), wire.CodeStoreDamaged)

	// Doing what the text says, without a restart.
	write(t, s.path(), load(t, s.path()+backup))
	if _, err := s.Connection("c_1"); err != nil {
		t.Error(err)
	}
}

func TestNewerVersion(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	newer := fmt.Appendf(nil, `{"format":"filebridge-store","version":%d,"cipher":"something else"}`+"\nsealed", newest+1)
	write(t, s.path(), newer)
	s.reopen()
	wantState(t, s.Sealed, Damaged)
	wantUntouched(t, s.Sealed, s.cfg.Dir, wire.CodeStoreDamaged)
	_, err := s.Connections()
	if err == nil || !strings.Contains(err.Error(), "newer version") || strings.Contains(err.Error(), backup) {
		t.Errorf("got %v, want the reason and no offer to go back", err)
	}
}

// Content that this version does not know would be lost with the next save.
func TestUnknownContent(t *testing.T) {
	s := newStore(t)
	f, err := parse(load(t, s.path()))
	must(t, err)
	dataKey := s.box.dataKey
	for what, plain := range map[string]string{
		"a new field": `{"connections":[],"trusted_keys":[],"clients":["secret-client"]}`,
		"no JSON":     `secret-client`,
	} {
		aead, err := chacha20poly1305.NewX(dataKey)
		must(t, err)
		write(t, s.path(), append(append(bytes.Clone(f.line), '\n'), aead.Seal(nil, f.Nonce, []byte(plain), f.line)...))
		s.reopen()
		wantState(t, s.Sealed, Damaged)
		wantUntouched(t, s.Sealed, s.cfg.Dir, wire.CodeStoreDamaged)
		if _, err := s.Connections(); strings.Contains(err.Error(), "secret-client") {
			t.Errorf("%s: the error repeats the content: %v", what, err)
		}
	}
}

// Every text names the place of the key and says what to do, because the user reads nothing else.
func TestWhereTheKeyIs(t *testing.T) {
	system := newSource("secret-service")
	desktop := Config{Dir: t.TempDir(), KeyFiles: newSource("file"), Vault: system}
	openAndWait(desktop).Close()
	server := newStore(t)
	server.Close()
	for _, test := range []struct {
		name string
		cfg  Config
		err  error
		want []string
	}{
		{"locked", desktop, vault.ErrLocked, []string{"the keyring of the desktop (Secret Service)", "Unlock it"}},
		{"unavailable", desktop, vault.ErrUnavailable, []string{"the keyring of the desktop (Secret Service)", "or start it", "asks again by itself"}},
		{"no entry", desktop, vault.ErrNotFound, []string{"the keyring of the desktop (Secret Service)", slices.Collect(maps.Keys(system.keys))[0], "Put it back", "If the key is lost"}},
		{"something else", desktop, errors.New("no answer"), []string{"no answer"}},
		// The folder was copied from another computer.
		{"another system", Config{Dir: desktop.Dir, Vault: newSource("keychain")}, nil, []string{"the keyring of the desktop (Secret Service)", "does not have"}},
		{"no vault", Config{Dir: desktop.Dir}, nil, []string{"the keyring of the desktop (Secret Service)", "does not have"}},
		{"no key file", server.cfg, vault.ErrNotFound, []string{"the key file " + keyPath + " does not exist", "Put it back", "If the key is lost"}},
	} {
		system.set(func() { system.err = test.err })
		server.keys.set(func() { server.keys.err = test.err })
		s := open(t, test.cfg)
		wantState(t, s, Locked)
		_, err := s.Connections()
		for _, want := range test.want {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want a text with %q", test.name, err, want)
			}
		}
	}
}

// fileVault is a vault that has its keys in files, as that of Windows.
type fileVault struct{ *fakeSource }

func (fileVault) Path(name string) string { return "/folder/" + name }

// The vault of Windows has a file, and the answers of the system have reasons of their own.
func TestWhereTheKeyIsOnWindows(t *testing.T) {
	system := fileVault{newSource("windows")}
	cfg := Config{Dir: t.TempDir(), KeyFiles: newSource("file"), Vault: system, InitCommand: "filebridge init"}
	system.err = vault.ErrLocked
	s := open(t, cfg)
	wantState(t, s, Locked)
	_, err := s.Connections()
	wantTexts := func(name string, err error, texts ...string) {
		t.Helper()
		for _, want := range texts {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want a text with %q", name, err, want)
			}
		}
	}
	wantTexts("first start", err, "there is no store for connections yet", "without your Windows password", "filebridge init")
	if files := content(t, cfg.Dir); len(files) != 0 {
		t.Errorf("%d files without a key", len(files))
	}
	must(t, s.Close())

	system.err = nil
	openAndWait(cfg).Close()
	path := system.Path(slices.Collect(maps.Keys(system.keys))[0])
	before := load(t, filepath.Join(cfg.Dir, fileName))
	for _, test := range []struct {
		name string
		cfg  Config
		err  error
		want []string
	}{
		{"locked", cfg, vault.ErrLocked, []string{path, "without your Windows password"}},
		{"lost", cfg, vault.ErrLost, []string{path, "an administrator has reset", "give it back its old value", "If the key is lost"}},
		{"no file", cfg, vault.ErrNotFound, []string{path + " does not exist", "Put it back", "If the key is lost"}},
		{"damaged", cfg, errors.New("it is damaged"), []string{"it is damaged", "a copy of that file", "If the key is lost"}},
		{"another system", Config{Dir: cfg.Dir, Vault: newSource("keychain")}, nil, []string{"a file that only Windows can open", "does not have"}},
	} {
		system.set(func() { system.err = test.err })
		s := open(t, test.cfg)
		wantState(t, s, Locked)
		_, err := s.Connections()
		wantTexts(test.name, err, test.want...)
		must(t, s.Close())
	}
	for name := range system.keys { // of another store
		system.set(func() { system.err, system.keys[name] = nil, bytes.Repeat([]byte{7}, 32) })
	}
	s = open(t, cfg)
	wantState(t, s, WrongKey)
	_, err = s.Connections()
	wantTexts("another key", err, "the key in the file "+path+" does not fit")
	if len(system.keys) != 1 || !bytes.Equal(before, load(t, filepath.Join(cfg.Dir, fileName))) {
		t.Errorf("the store was changed, or there are %d keys", len(system.keys))
	}
}

// A key can be gone for ever, for example when the keyring was reset. Then the text says how to
// begin again.
func TestLostKey(t *testing.T) {
	system := newSource("secret-service")
	cfg := Config{Dir: t.TempDir(), Vault: system}
	path, aside := filepath.Join(cfg.Dir, fileName), t.TempDir()
	lose := func(files string) {
		t.Helper()
		clear(system.keys)
		s := openAndWait(cfg)
		wantState(t, s, Locked)
		if want := "stop the engine and move " + files + " to another folder"; !strings.Contains(s.Warnings()[0], want) {
			t.Errorf("warnings %q, want %q", s.Warnings(), want)
		}
		must(t, s.Close())
	}
	s := open(t, cfg)
	must(t, s.Close())
	lose(path)

	must(t, os.Remove(path))
	s = open(t, cfg)
	must(t, s.Add(nas()))
	must(t, s.Close())
	lose(path + " and " + path + backup)

	// Doing what the text says.
	for _, name := range []string{fileName, fileName + backup} {
		must(t, os.Rename(filepath.Join(cfg.Dir, name), filepath.Join(aside, name)))
	}
	s = open(t, cfg)
	must(t, s.Add(nas()))
	if len(system.keys) != 1 {
		t.Errorf("%d keys", len(system.keys))
	}
}

// What cannot be read is not a missing store.
func TestUnreadableStore(t *testing.T) {
	system := newSource("secret-service")
	cfg := Config{Dir: t.TempDir(), Vault: system}
	path := filepath.Join(cfg.Dir, fileName)
	must(t, os.Mkdir(path, 0o700))
	s := open(t, cfg)
	wantState(t, s, Damaged)
	must(t, os.Remove(path))

	if err := os.Symlink(filepath.Join(t.TempDir(), "not mounted"), path); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	s = open(t, cfg)
	wantState(t, s, Damaged)
	for name, err := range everyCall(s) {
		wantCode(t, name, err, wire.CodeStoreDamaged)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v, %v", info, err)
	}
	if len(system.keys) != 0 {
		t.Error("a key was made")
	}
}

func TestCopy(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	must(t, s.Add(Connection{ID: "c_2", Label: "second", Options: map[string]string{"host": "a", "pass": "p2"}}))
	ids := func(s *Sealed) (ids []string) {
		list, err := s.Connections()
		must(t, err)
		for _, c := range list {
			ids = append(ids, c.ID)
		}
		return ids
	}
	if got := ids(s.copy()); !slices.Equal(got, []string{"c_1"}) {
		t.Errorf("the copy has %v, want the version before the last change", got)
	}

	// Renewed tokens must not push the useful version out.
	before := load(t, s.path()+backup)
	must(t, s.SetOption("c_1", "token", "renewed-token"))
	must(t, s.DeleteOption("c_2", "nothing"))
	if !bytes.Equal(before, load(t, s.path()+backup)) {
		t.Error("a renewed token replaced the copy")
	}
	// A new password does, because the user may have mistyped it.
	must(t, s.Edit("c_2", nil, func(c *Connection) error { c.Options["pass"] = "p3"; return nil }))
	if now, err := s.Connection("c_2"); err != nil || !reflect.DeepEqual(now.Options, map[string]string{"host": "a", "pass": "p3"}) {
		t.Errorf("after the change: %+v, %v", now, err)
	}
	if old, err := s.copy().Connection("c_2"); err != nil || old.Options["pass"] != "p2" {
		t.Errorf("the copy after the change: %+v, %v", old, err)
	}

	must(t, s.Delete("c_1"))
	restored := s.copy()
	got, err := restored.Connection("c_1")
	want := nas()
	want.Options = map[string]string{"host": "nas.example.com"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the copy has %+v, %v; want it without secrets", got, err)
	}
	if other, err := restored.Connection("c_2"); err != nil || other.Options["pass"] != "p3" {
		t.Errorf("the other connection in the copy: %+v, %v", other, err)
	}

	// After the next change nothing is left of it at all.
	must(t, s.Trust(TrustedKey{Address: "192.0.2.1:22"}))
	if got := ids(s.copy()); !slices.Equal(got, []string{"c_2"}) {
		t.Errorf("the copy has %v", got)
	}
}

// A temporary file that a crash has left behind can hold secrets as well.
func TestDeleteRemovesLeftovers(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	for _, name := range []string{s.path() + ".tmp", s.path() + backup + ".tmp"} {
		write(t, name, load(t, s.path()))
	}
	must(t, s.Delete("c_1"))
	if files := content(t, s.cfg.Dir); len(files) != 2 {
		t.Errorf("%d files, want the store and its copy", len(files))
	}
}

func TestSavesAtOnce(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(Connection{ID: "c_all"}))
	const n = 16
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			id := fmt.Sprintf("c_%02d", i)
			if err := s.Add(Connection{ID: id, Label: id}); err != nil {
				t.Error(err)
			}
			if err := s.SetOption(id, "token", id); err != nil {
				t.Error(err)
			}
			if err := s.Trust(TrustedKey{Address: id}); err != nil {
				t.Error(err)
			}
			if err := s.Edit("c_all", nil, func(c *Connection) error { c.Groups = append(c.Groups, id); return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s.reopen()
	if c, err := s.Connection("c_all"); err != nil || len(c.Groups) != n {
		t.Errorf("%d of %d edits of one connection are there, %v", len(c.Groups), n, err)
	}
	must(t, s.Delete("c_all"))
	list, err := s.Connections()
	must(t, err)
	if len(list) != n {
		t.Errorf("%d connections, want %d", len(list), n)
	}
	for _, c := range list {
		_, found, _ := s.TrustedKey(c.ID)
		if c.Options["token"] != c.ID || !found {
			t.Errorf("%s has lost something: %v, %v", c.ID, c.Options, found)
		}
	}
}

// wantFailedSaves checks that a change which cannot be saved does not exist, neither now nor
// after a restart, and that the next one works again once repair was called.
func wantFailedSaves(t *testing.T, s *testStore, repair func()) {
	t.Helper()
	before := load(t, s.path())
	for what, err := range map[string]error{
		"Add":       s.Add(Connection{ID: "c_new"}),
		"Delete":    s.Delete("c_1"),
		"Edit":      s.Edit("c_1", []TrustedKey{{Address: "192.0.2.1:22"}}, func(c *Connection) error { c.Note = "x"; return nil }),
		"SetOption": s.SetOption("c_1", "token", "x"),
		"Trust":     s.Trust(TrustedKey{Address: "192.0.2.1:22"}),
	} {
		wantCode(t, what, err, wire.CodeStoreSaveFailed)
	}
	check := func(when string) {
		t.Helper()
		wantState(t, s.Sealed, Ready)
		if list, err := s.Connections(); err != nil || !reflect.DeepEqual(list, []Connection{nas()}) {
			t.Errorf("%s: %+v, %v", when, list, err)
		}
		if _, found, err := s.TrustedKey("192.0.2.1:22"); found || err != nil {
			t.Errorf("%s: the key is trusted, %v", when, err)
		}
	}
	check("after the failure")
	repair()
	if !bytes.Equal(before, load(t, s.path())) {
		t.Error("the file has changed")
	}
	must(t, s.SetOption("c_1", "token", "x"))
	must(t, s.DeleteOption("c_1", "token"))
	s.reopen()
	check("after a restart")
	for name := range content(t, s.cfg.Dir) {
		if strings.HasSuffix(name, ".tmp") {
			t.Errorf("%s was left behind", name)
		}
	}
}

// If only the sync of the folder fails, the new file is in place already and has to go again.
func TestFailedFolderSync(t *testing.T) {
	real := syncFolder
	defer func() { syncFolder = real }()
	fail := func(string) error { return errors.New("broken disk") }

	for _, good := range []int{0, 1} { // the first sync is that of the copy
		s := newStore(t)
		must(t, s.Add(nas()))
		before := load(t, s.path())
		syncFolder = func(path string) error {
			if good--; good < 0 {
				return fail(path)
			}
			return nil
		}
		wantCode(t, "Add", s.Add(Connection{ID: "c_new"}), wire.CodeStoreSaveFailed)
		if !bytes.Equal(before, load(t, s.path())) {
			t.Error("the file has the change that has failed")
		}
		syncFolder = real
		must(t, s.SetOption("c_1", "token", "x")) // it goes on from the old file
	}

	// Nor may a new store stay, because nobody would know about it.
	syncFolder = fail
	dir, keys := t.TempDir(), newSource("file")
	if err := Create(t.Context(), dir, keys, keyPath); err == nil {
		t.Error("Create succeeded")
	}
	if files := content(t, dir); len(files) != 0 || len(keys.keys) != 0 {
		t.Errorf("%d files and %d keys were left behind", len(files), len(keys.keys))
	}
}

func TestAnotherProgramHasChangedTheFile(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	mine := load(t, s.path())
	write(t, s.path(), []byte("something else"))
	before := content(t, s.cfg.Dir)
	wantCode(t, "Add", s.Add(Connection{ID: "c_new"}), wire.CodeStoreSaveFailed)
	if !reflect.DeepEqual(before, content(t, s.cfg.Dir)) {
		t.Error("the file of the other program was changed")
	}
	write(t, s.path(), mine)
	must(t, s.Add(Connection{ID: "c_new"}))

	// A file that is gone can only be written again.
	must(t, os.Remove(s.path()))
	must(t, s.SetOption("c_1", "token", "x"))
	s.reopen()
	if list, err := s.Connections(); err != nil || len(list) != 2 {
		t.Errorf("%+v, %v", list, err)
	}
}

// The same while the new version is being written, which takes several syncs.
func TestAnotherProgramChangesTheFileDuringASave(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	real := syncFolder
	defer func() { syncFolder = real }()
	theirs := []byte("something else")
	syncFolder = func(path string) error { // the first one is that of the copy
		write(t, s.path(), theirs)
		return real(path)
	}
	wantCode(t, "Add", s.Add(Connection{ID: "c_new"}), wire.CodeStoreSaveFailed)
	if !bytes.Equal(theirs, load(t, s.path())) {
		t.Error("the file of the other program was replaced")
	}
	if _, err := s.Connection("c_new"); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("the change that was not saved: %v", err)
	}
}

// A disk that goes away takes the way back with it. When it is there again, the next save
// must not take the version of the failed one for that of another program.
func TestFailedWayBack(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	real := syncFolder
	defer func() { syncFolder = real }()
	obstacle := filepath.Join(s.path()+".tmp", "obstacle")
	var left []byte
	for _, token := range []string{"renewed-1", "renewed-2"} {
		syncFolder = func(string) error {
			must(t, os.MkdirAll(obstacle, 0o700)) // nothing can be written any more
			return errors.New("broken disk")
		}
		wantCode(t, "SetOption", s.SetOption("c_1", "token", token), wire.CodeStoreSaveFailed)
		if got, err := s.Connection("c_1"); err != nil || got.Options["token"] != "" {
			t.Errorf("the change that was not saved: %+v, %v", got, err)
		}
		must(t, os.RemoveAll(filepath.Dir(obstacle)))
		syncFolder = real
		if left == nil {
			left = load(t, s.path())
		}
	}

	write(t, s.path(), []byte("something else"))
	wantCode(t, "with the file of another program", s.SetOption("c_1", "token", "x"), wire.CodeStoreSaveFailed)
	// After a new mount, even the version of the first failure can be there.
	write(t, s.path(), left)
	must(t, s.SetOption("c_1", "token", "renewed-3"))
	s.reopen()
	if got, err := s.Connection("c_1"); err != nil || got.Options["token"] != "renewed-3" {
		t.Errorf("after a restart: %+v, %v", got, err)
	}
}

// The older JSON encoder would change such text without a word.
func TestTextThatIsNotUTF8(t *testing.T) {
	s := newStore(t)
	wantCode(t, "Add", s.Add(Connection{ID: "c_1", Options: map[string]string{"pass": "a\xffb"}}), wire.CodeStoreSaveFailed)
	if list, err := s.Connections(); err != nil || len(list) != 0 {
		t.Errorf("%+v, %v", list, err)
	}
}

func TestCreate(t *testing.T) {
	s := newStore(t)
	must(t, s.Add(nas()))
	before := content(t, s.cfg.Dir)
	if err := Create(t.Context(), s.cfg.Dir, s.keys, "/another"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a second store: %v", err)
	}
	if !reflect.DeepEqual(before, content(t, s.cfg.Dir)) || len(s.keys.keys) != 1 {
		t.Error("the existing store or its keys were changed")
	}

	// A key that is there already is used, and it stays when something goes wrong.
	dir := t.TempDir()
	must(t, Create(t.Context(), dir, s.keys, keyPath))
	if len(s.keys.keys) != 1 {
		t.Error("another key was made")
	}
	if err := Create(t.Context(), filepath.Join(dir, "missing"), s.keys, keyPath); err == nil || len(s.keys.keys) != 1 {
		t.Errorf("a folder that is missing: %v, %d keys", err, len(s.keys.keys))
	}
	// One that was made for nothing does not stay.
	if err := Create(t.Context(), filepath.Join(dir, "missing"), s.keys, "/new"); err == nil || len(s.keys.keys) != 1 {
		t.Errorf("a folder that is missing: %v, %d keys", err, len(s.keys.keys))
	}

	short := newSource("file")
	short.keys[keyPath] = []byte("too short")
	if err := Create(t.Context(), t.TempDir(), short, keyPath); err == nil {
		t.Error("a key of 9 bytes was used")
	}
}

// A store that appears while the new one is being written, for example from a backup.
func TestAnotherStoreAppearsDuringCreate(t *testing.T) {
	existing := newStore(t)
	must(t, existing.Add(nas()))
	theirs := load(t, existing.path())
	real := syncFile
	defer func() { syncFile = real }()
	for _, name := range []string{fileName, fileName + backup} {
		dir := t.TempDir()
		path := filepath.Join(dir, name)
		syncFile = func(f *os.File) error {
			write(t, path, theirs)
			return real(f)
		}
		if err := Create(t.Context(), dir, newSource("file"), keyPath); err == nil {
			t.Errorf("%s: Create succeeded", name)
		}
		if files := content(t, dir); !maps.Equal(files, map[string]string{name: string(theirs)}) {
			t.Errorf("%s: there are %d files, or it was replaced", name, len(files))
		}
	}

	// Even at the last moment.
	dir := t.TempDir()
	path, tmp := filepath.Join(dir, fileName), filepath.Join(dir, "new")
	write(t, path, theirs)
	write(t, tmp, []byte("new"))
	if err := placeNew(tmp, path); !errors.Is(err, fs.ErrExist) || !bytes.Equal(theirs, load(t, path)) {
		t.Errorf("got %v, or the file was replaced", err)
	}
}

// A vault that forgets or changes what it was given would lock the store for ever.
func TestVaultThatDoesNotKeepTheKey(t *testing.T) {
	for name, get := range map[string]func([]byte) ([]byte, error){
		"forgets": func([]byte) ([]byte, error) { return nil, vault.ErrNotFound },
		"changes": func(key []byte) ([]byte, error) { return key[1:], nil },
	} {
		t.Run(name, func(t *testing.T) {
			system := &badVault{fakeSource: newSource("secret-service"), get: get}
			cfg := Config{Dir: t.TempDir(), Vault: system}
			s := open(t, cfg)
			wantState(t, s, Uninitialised)
			if files := content(t, cfg.Dir); len(files) != 0 || len(system.keys) != 0 {
				t.Errorf("%d files and %d keys were left behind", len(files), len(system.keys))
			}
		})
	}
}

type badVault struct {
	*fakeSource
	get func(key []byte) ([]byte, error)
}

func (b *badVault) Get(ctx context.Context, name string) ([]byte, error) {
	key, err := b.fakeSource.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return b.get(key)
}
