package nfsfront

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// servers is what an engine has to reach servers. A process can have only one of it, so all tests share it, and it begins with the first one that needs it.
var servers struct {
	sync.Once
	connections *store.Memory
	runtime     *rcl.Runtime
	home        string
	number      int
	mu          sync.Mutex

	// For volumes in which programs can write: there is one spool, so there is one database for its files.
	saving sync.Once
	db     *state.DB
	queue  *queue.Service
	files  *transfer.Files
	core   *volume.Common
	spool  spool.Spool
}

func TestMain(m *testing.M) {
	if isGuard() {
		return
	}
	code := m.Run()
	if servers.core != nil {
		servers.core.Close()
		if err := errors.Join(servers.queue.Close(context.Background()), servers.db.Close()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	if servers.runtime != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := errors.Join(servers.runtime.Close(ctx), os.RemoveAll(servers.home)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	os.Exit(code)
}

func startServers() {
	home, err := os.MkdirTemp("", "filebridge-nfsfront-")
	for _, name := range []string{"HOME", "USERPROFILE"} { // rclone looks there for its own settings
		err = errors.Join(err, os.Setenv(name, home))
	}
	config, cache := filepath.Join(home, "config"), filepath.Join(home, "cache")
	if err = errors.Join(err, os.Mkdir(config, 0o700), os.Mkdir(cache, 0o700)); err != nil {
		panic(err)
	}
	servers.home, servers.connections = home, store.NewMemory()
	servers.runtime, err = rcl.Start(rcl.Config{ConfigDir: config, CacheDir: cache, Spool: filepath.Join(home, "spool"), Store: servers.connections, Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
	if err != nil {
		panic(err)
	}
}

// reach is what an engine has in front of a server: rclone and the gates of the queue.
type reach struct {
	server *testssh.Server
	id     string // of the connection
	files  *transfer.Files
	gates  *queue.Service
}

// overSFTP starts a server with a folder.
func overSFTP(t *testing.T, config testssh.Config) *reach {
	t.Helper()
	servers.Do(startServers)
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config.HostKeys = []ssh.Signer{key}
	server := testssh.Start(t, config)
	servers.mu.Lock()
	servers.number++
	id := fmt.Sprintf("c_%d", servers.number)
	servers.mu.Unlock()
	options := server.Options()
	hidden, err := servers.runtime.Obscure("sftp", map[string]string{"pass": options["pass"]})
	if err != nil {
		t.Fatal(err)
	}
	options["pass"] = hidden["pass"]
	files := transfer.New(servers.runtime)
	db, err := teststate.Open(t.TempDir())
	if err = errors.Join(err, servers.connections.Trust(store.TrustedKey{
		Address: server.Addr(), Type: key.PublicKey().Type(), Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	}), servers.connections.Add(store.Connection{ID: id, Label: id, Type: "sftp", Root: config.Dir, Options: options})); err != nil {
		t.Fatal(err)
	}
	gates, err := queue.Open(db, files, queue.OnePlace{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(errors.Join(err, db.Close()))
	}
	t.Cleanup(func() {
		if err := errors.Join(gates.Close(context.Background()), db.Close()); err != nil {
			t.Error(err)
		}
	})
	return &reach{server, id, files, gates}
}

func shownOnAMac(name string) string { return Shown(rcl.PathToDisk(name)) }

// views returns what makes a new volume, as each mount gets its own. They share the core.
func (r *reach) views(t *testing.T) func() volume.View {
	common := volume.NewCommon(r.files, r.gates)
	t.Cleanup(common.Close)
	return func() volume.View {
		return volume.NewView(common, wire.Location{Connection: r.id}, shownOnAMac, func(string) {})
	}
}

// writes makes a volume in which programs can write.
func (r *reach) writes(t *testing.T, path string) volume.Writable {
	t.Helper()
	servers.saving.Do(func() {
		dir := filepath.Join(servers.home, "state")
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			servers.db, err = teststate.Open(dir)
		}
		var id string
		if err == nil {
			err = servers.db.WriteTogether(func(tx *sql.Tx) (err error) { id, err = changes.Database(tx); return err })
		}
		if err == nil {
			servers.spool, _, err = spool.Open(spool.Config{Folder: filepath.Join(servers.home, "spool"), Database: id, Most: spool.Most})
		}
		servers.files = transfer.New(servers.runtime)
		if err == nil {
			servers.queue, err = queue.Open(servers.db, servers.files, queue.OnePlace{}, slog.New(slog.DiscardHandler))
		}
		if err != nil {
			panic(err)
		}
		servers.spool = &brokenSpool{Spool: servers.spool}
		servers.core = volume.NewCommon(servers.files, servers.queue)
	})
	return r.volume(t, "v_"+r.id, path)
}

// writesBeside makes one more volume of the same server.
func (r *reach) writesBeside(t *testing.T, _ volume.Writable, path string) volume.Writable {
	t.Helper()
	return r.volume(t, "v_"+r.id+"_beside", path)
}

func (r *reach) volume(t *testing.T, id, path string) volume.Writable {
	t.Helper()
	err := servers.db.WriteTogether(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, created_at) VALUES (?, ?, ?, ?, ?, ?, 1, 0, 1, 1)",
			id, r.id, path, id, id, "/"+id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return volume.NewWritable(servers.core, &volume.Writing{DB: servers.db, Spool: servers.spool, Steps: servers.queue.Steps(), MayWrite: servers.files.MayWrite,
		KnowsModes: servers.files.KnowsModes, IsKept: IsKept, Listed: rcl.PathFromDisk}, id, wire.Location{Connection: r.id, Path: path}, shownOnAMac, func(string) {})
}

// unsent returns what the server of a volume does not have yet.
func (r *reach) unsent(t *testing.T) (some []changes.Change) {
	t.Helper()
	var all []changes.Change
	if err := servers.db.Read(context.Background(), func(tx *sql.Tx) (err error) { all, err = changes.All(tx); return err }); err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		if c.At.Connection == r.id && c.State.IsUnsent() && c.Newest() != 0 {
			some = append(some, c)
		}
	}
	return some
}

// sent waits until nothing is on its way, and returns what needs somebody.
func (r *reach) sent(t *testing.T) (left []changes.Change) {
	t.Helper()
	for end := time.Now().Add(2 * time.Minute); ; time.Sleep(50 * time.Millisecond) {
		left = nil
		isOnItsWay := false
		for _, c := range r.unsent(t) {
			switch c.State {
			case wire.ChangeFailed, wire.ChangeIncomplete, wire.ChangeInterrupted:
				left = append(left, c)
			default:
				isOnItsWay = true
			}
		}
		if !isOnItsWay {
			return left
		}
		if time.Now().After(end) {
			t.Fatalf("something is never sent: %+v", r.unsent(t))
		}
	}
}

// brokenSpool is on a disk that refuses what a test wants.
type brokenSpool struct {
	spool.Spool
	mu    sync.Mutex
	fails func(what, content string) error // "write" with what somebody writes, "sync" with the size, or "room"
	waits func(what string)
}

type brokenFile struct {
	spool.File
	s *brokenSpool
}

// refuses lets the disk refuse something until the end of the test.
func refuses(t *testing.T, fails func(what, content string) error) {
	s := servers.spool.(*brokenSpool)
	set := func(fails func(what, content string) error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.fails = fails
	}
	set(fails)
	t.Cleanup(func() { set(nil) })
}

// slowly lets the disk wait before it does something, until the end of the test.
func slowly(t *testing.T, waits func(what string)) {
	s := servers.spool.(*brokenSpool)
	set := func(waits func(what string)) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.waits = waits
	}
	set(waits)
	t.Cleanup(func() { set(nil) })
}

func (s *brokenSpool) asks(what, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails == nil {
		return nil
	}
	return s.fails(what, content)
}

func (s *brokenSpool) with(f spool.File, err error) (spool.File, error) {
	if err != nil {
		return nil, err
	}
	return &brokenFile{f, s}, nil
}

func (s *brokenSpool) Room() int64 {
	if s.asks("room", "") != nil {
		return 0
	}
	return s.Spool.Room()
}

func (s *brokenSpool) Make(n int64) (spool.File, error) { return s.with(s.Spool.Make(n)) }
func (s *brokenSpool) Open(n int64) (spool.File, error) { return s.with(s.Spool.Open(n)) }
func (s *brokenSpool) Copy(ctx context.Context, n, from int64) (spool.File, error) {
	return s.with(s.Spool.Copy(ctx, n, from))
}

func (f *brokenFile) WriteAt(p []byte, off int64) (int, error) {
	if err := f.s.asks("write", string(p)); err != nil {
		return 0, err
	}
	return f.File.WriteAt(p, off)
}

func (f *brokenFile) SetTime(at time.Time) error {
	if err := f.s.asks("time", ""); err != nil {
		return err
	}
	return f.File.SetTime(at)
}

func (f *brokenFile) Sync() error {
	f.s.mu.Lock()
	waits := f.s.waits
	f.s.mu.Unlock()
	if waits != nil {
		waits("sync")
	}
	if err := f.s.asks("sync", fmt.Sprint(f.Size())); err != nil {
		return err
	}
	return f.File.Sync()
}
