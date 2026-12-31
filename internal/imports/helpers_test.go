package imports

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"log/slog"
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

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// world is a service with the real rclone, a home folder of its own and readers that give what a
// test wants.
type world struct {
	*Service
	t       *testing.T
	store   *brokenStore
	runtime *rcl.Runtime
	env     map[string]string
	log     *safeBuffer

	// What the readers find. A file with the text "bad" is invalid.
	found    []found.Connection
	warnings []string
	asked    sshconfig.Config // by the last call
}

// brokenStore refuses to save as long as err is set.
type brokenStore struct {
	*store.Memory
	err, readErr error
	saving       func() // is called before a save
}

func (s *brokenStore) AddAll(all []store.Connection, keys []store.TrustedKey) error {
	if s.err != nil {
		return s.err
	}
	if s.saving != nil {
		s.saving()
	}
	return s.Memory.AddAll(all, keys)
}

func (s *brokenStore) Connections() ([]store.Connection, error) {
	if s.readErr != nil {
		return nil, s.readErr
	}
	return s.Memory.Connections()
}

type safeBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

func newWorld(t *testing.T) *world {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Cleanup(func(usual string) func() { return func() { accounts = usual } }(accounts))
	accounts = filepath.Join(home, "etc") // empty, so no group is only for this user
	w := &world{t: t, store: &brokenStore{Memory: store.NewMemory()}, env: map[string]string{}, log: &safeBuffer{}}
	redactor := redact.New()
	var err error
	w.runtime, err = rcl.Start(rcl.Config{
		ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: w.store, Redactor: redactor,
		Logger: slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := w.runtime.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	w.Service = New(Config{
		Store: w.store, Connections: connection.New(w.store, withoutDrafts{w.runtime}, catalog.Catalog{}, nil),
		Runtime: w.runtime, Catalog: catalog.Catalog{}, Redactor: redactor,
	})
	w.computer = computer{
		home: home, user: "me", name: "here", system: runtime.GOOS, systemSSH: filepath.Join(home, "etc"),
		getenv: func(name string) string { return w.env[name] },
		pause:  func(context.Context) error { return nil },
	}
	w.Service.rclone = func(data []byte, _ string) ([]found.Connection, []string, error) { return w.read(data) }
	w.Service.ssh = func(data []byte, c sshconfig.Config) ([]found.Connection, []string, error) {
		w.asked = c
		return w.read(data)
	}
	return w
}

func (w *world) read(data []byte) ([]found.Connection, []string, error) {
	if string(data) == "bad" {
		return nil, nil, errors.New("line 1: TOPSECRETLINE")
	}
	return w.found, slices.Clone(w.warnings), nil
}

// write makes a file below the home folder and returns its path.
func (w *world) write(name, content string) string {
	w.t.Helper()
	path := filepath.Join(w.computer.home, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return path
}

// preview imports what the readers find from the file at the usual place.
func (w *world) preview(source string, all ...found.Connection) wire.Import {
	w.t.Helper()
	w.found = all
	w.write(map[string]string{wire.ImportRclone: ".config/rclone/rclone.conf", wire.ImportSSH: ".ssh/config"}[source], "content")
	i, err := w.NewImport(w.t.Context(), wire.NewImport{Source: source})
	if err != nil {
		w.t.Fatal(err)
	}
	if len(i.Entries) != len(all) {
		w.t.Fatalf("got %d entries, want %d", len(i.Entries), len(all))
	}
	return i
}

// entry is preview for one connection.
func (w *world) entry(source string, c found.Connection) wire.ImportEntry {
	w.t.Helper()
	return w.preview(source, c).Entries[0]
}

// entryOf is entry with a file that a client has sent.
func (w *world) entryOf(c found.Connection) wire.ImportEntry {
	w.t.Helper()
	w.found = []found.Connection{c}
	i, err := w.NewImport(w.t.Context(), wire.NewImport{Source: wire.ImportRclone, Data: new("eA==")})
	if err != nil || len(i.Entries) != 1 {
		w.t.Fatalf("got %+v, %v", i, err)
	}
	return i.Entries[0]
}

func (w *world) stored() []store.Connection {
	w.t.Helper()
	all, err := w.store.Memory.Connections()
	if err != nil {
		w.t.Fatal(err)
	}
	return all
}

// one is a connection in a file of another program.
func one(typ string, options map[string]string, more ...map[string]string) found.Connection {
	all := map[string]string{}
	for _, m := range append([]map[string]string{options}, more...) {
		maps.Copy(all, m)
	}
	return found.Connection{Key: "one", Name: "one", Type: typ, Options: all}
}

// codes returns the codes of the notes, with their fields.
func codes(e wire.ImportEntry) []string {
	var all []string
	for _, n := range e.Notes {
		all = append(all, n.Code+" "+n.Field)
	}
	return all
}

func wantState(t *testing.T, name string, e wire.ImportEntry, state wire.ImportState, needs ...string) {
	t.Helper()
	if e.State != state || !slices.Equal(e.Needs, needs) {
		t.Errorf("%s: state %s, needs %q, want %s and %q; notes %+v", name, e.State, e.Needs, state, needs, e.Notes)
	}
}

func wantNote(t *testing.T, name string, e wire.ImportEntry, want string) {
	t.Helper()
	if !slices.Contains(codes(e), want) {
		t.Errorf("%s: no note %q in %+v", name, want, e.Notes)
	}
}

func wantError(t *testing.T, err error, code wire.Code, details wire.Details) {
	t.Helper()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != code {
		t.Fatalf("got error %v, want code %s", err, code)
	}
	got := wire.Details{}
	if e.Details != nil {
		got = *e.Details
	}
	if !reflect.DeepEqual(got, details) {
		t.Errorf("%v: details %+v, want %+v", err, got, details)
	}
}

// key is a private key in the form in which it stands in a file.
type key struct {
	private, public string
	signer          ssh.Signer
	raw             ed25519.PrivateKey
}

func newKey(t *testing.T, passphrase string) key {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(private, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return key{string(pem.EncodeToMemory(block)), string(ssh.MarshalAuthorizedKey(signer.PublicKey())), signer, private}
}

// newECDSAKey is only good for the key of a server.
func newECDSAKey(t *testing.T) key {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return key{public: string(ssh.MarshalAuthorizedKey(signer.PublicKey())), signer: signer}
}

// lockedKey is a key with the passphrase "open sesame". Making one takes long on purpose, so all tests have the same.
func lockedKey(t *testing.T) key {
	t.Helper()
	lockedOnce.Do(func() { locked = newKey(t, "open sesame") })
	return locked
}

var (
	lockedOnce sync.Once
	locked     key
)

// text is the public half as it stands in a list of known servers.
func (k key) text() string { return strings.TrimSpace(k.public) }

func fingerprintOf(k key) string { return ssh.FingerprintSHA256(k.signer.PublicKey()) }

// hashedHost is a name in a list of known servers as ssh-keygen -H writes it.
func hashedHost(name string) string { return knownhosts.HashHostname(name) }

// withoutDrafts is rclone for an import, which never asks the questions of a provider.
type withoutDrafts struct{ *rcl.Runtime }

func (withoutDrafts) NewSetup(context.Context, store.Connection) (connection.Setup, error) {
	panic("an import does not ask a provider")
}

func (withoutDrafts) SetupAgain(context.Context, store.Connection, map[string]string) (connection.Setup, error) {
	panic("an import does not ask a provider")
}
