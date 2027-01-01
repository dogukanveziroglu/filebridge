package nfsfront

import (
	"context"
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

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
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
}

func TestMain(m *testing.M) {
	code := m.Run()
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
	servers.runtime, err = rcl.Start(rcl.Config{ConfigDir: config, CacheDir: cache, Store: servers.connections, Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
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
