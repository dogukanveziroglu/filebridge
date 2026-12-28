package transfer

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
)

// sftpOn serves config.Dir, or a new folder of the disk, over SFTP.
func sftpOn(t testing.TB, config testssh.Config) (*target, *testssh.Server) {
	t.Helper()
	if config.Dir == "" {
		config.Dir = t.TempDir()
	}
	root, err := filepath.EvalSymlinks(config.Dir)
	if err != nil {
		t.Fatal(err)
	}
	config.Dir = root
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config.HostKeys = []ssh.Signer{key}
	server := testssh.Start(t, config)
	if err := connections.Trust(store.TrustedKey{
		Address: server.Addr(), Type: key.PublicKey().Type(),
		Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	}); err != nil {
		t.Fatal(err)
	}
	options := server.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	return onDisk(t, connect(t, "sftp", root, options), root), server
}

// ProFTPD renames what a link leads to. Somebody who deletes the link would put the folder behind it into the
// trash, and nobody would see it before the trash is emptied.
func TestMoveOfALinkThatTheServerFollows(t *testing.T) {
	t.Parallel()
	for _, habit := range []testssh.Links{testssh.Honest, testssh.LikeProFTPD, testssh.NoLstat} {
		to, _ := sftpOn(t, testssh.Config{Links: habit})
		to.write("films/a", "precious")
		to.write("film", "precious")
		folder(t, to.root, "new")
		link(t, to.root, "to films", "films")
		link(t, to.root, "to film", to.root+"/film")
		files := New(runtime)
		want := tree(t, to.root)
		for name, kind := range map[string]wire.EntryKind{"to films": wire.Folder, "to film": wire.File} {
			m := newMove(to, name, "new/"+name, kind)
			err := moveAsForetold(t, files, to.root, m)
			if habit == testssh.Honest {
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
				want["new/"+name] = want[name]
				delete(want, name)
				continue
			}
			if !errors.Is(err, queue.ErrCannotMove) || !strings.Contains(err.Error(), "is a link") {
				t.Errorf("habit %d, %s: got error %v, want ErrCannotMove with the reason", habit, name, err)
			}
			m.To = strings.ToUpper(name) // which takes another way
			if err := files.Move(t.Context(), m); !errors.Is(err, queue.ErrCannotMove) {
				t.Errorf("habit %d, %s: got error %v, want ErrCannotMove", habit, m.To, err)
			}
		}
		for name, kind := range map[string]wire.EntryKind{"films": wire.Folder, "film": wire.File} {
			if err := moveAsForetold(t, files, to.root, newMove(to, name, "new/"+name, kind)); err != nil {
				t.Errorf("habit %d, %s is no link: %v", habit, name, err)
			}
			for path, content := range want {
				if path == name || strings.HasPrefix(path, name+"/") {
					want["new/"+path] = content
					delete(want, path)
				}
			}
		}
		wantTree(t, to.root, want)
	}
}

// rclone closes the connections that nobody uses. Somebody who asks past rclone, and has to wait for the
// answer, would lose his.
func TestLookKeepsItsConnection(t *testing.T) {
	t.Parallel()
	var server *testssh.Server
	var asked, before atomic.Int32
	_, server = sftpServer(t, testssh.Config{OnStat: func(path string) {
		if path != "/gone" || asked.Add(1) != 2 { // the first request comes from rclone
			return
		}
		before.Store(int32(server.Connections()))
		// Without a connection there is nothing to wait for any more.
		for start := time.Now(); server.OpenConnections() > 0 && time.Since(start) < 500*time.Millisecond; {
			time.Sleep(time.Millisecond)
		}
	}})
	options := server.Options()
	options["pass"], options["idle_timeout"] = obscure.MustObscure(options["pass"]), "50ms"
	to := &target{id: connect(t, "sftp", "/", options)}
	_, err := New(runtime).Look(t.Context(), to.at("gone"))
	wantCode(t, err, wire.CodePathNotFound)
	if asked.Load() < 2 {
		t.Fatal("nobody has asked past rclone")
	}
	if n := int32(server.Connections()); n != before.Load() {
		t.Errorf("%d connections, and %d before the answer", n, before.Load())
	}
}
