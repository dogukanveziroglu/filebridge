//go:build unix

package engine

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

type syncLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// From the files of rclone and SSH to a list of the server. Nothing in the files is started, and no
// secret gets into an answer or the log.
func TestImportFromTheFilesOfRcloneAndSSH(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("SSH_AUTH_SOCK", "")
	log, connections := &syncLog{}, store.NewMemory()
	c, err := startCore(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(),
		Logger: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))}, "", t.TempDir(), "", func() []string { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("open sesame"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}, AuthorizedKey: signer.PublicKey()})
	server.Mkdir("/folder")
	server.Mkdir("/enc")
	address, port, _ := net.SplitHostPort(server.Addr())
	marker := filepath.Join(home, "started")
	write(".ssh/id", string(pem.EncodeToMemory(block)))
	write(".ssh/known_hosts", "["+address+"]:"+port+" "+string(ssh.MarshalAuthorizedKey(host.PublicKey())))
	// ssh passes over a key that it cannot read, and over a hidden file such as one that an editor has open.
	write(".ssh/broken", "no key")
	write(".ssh/conf.d/.nas.swp", "Host nas\n  HostName wrong.example\n\x00")
	write(".ssh/conf.d/nas", "Host nas\n  HostName "+address+"\n  Port "+port+"\n  User "+testssh.User+"\n  IdentityFile ~/.ssh/broken\n  IdentityFile ~/.ssh/id\n")
	write(".ssh/config", "\ufeffInclude conf.d/*\nMatch exec \"touch "+marker+"\"\n  Port 1\nHost hop\n  ProxyCommand touch "+marker+"\n")
	hidden, err := c.(*realCore).runtime.Obscure("sftp", map[string]string{"pass": testssh.Password})
	if err != nil {
		t.Fatal(err)
	}
	write(".config/rclone/rclone.conf", strings.Join([]string{
		"[box]", "type = sftp", "host = " + address, "port = " + port, "user = " + testssh.User, "pass = " + hidden["pass"], "shell_type = unix",
		"[hand]", "type = sftp", "host = " + address, "port = " + port, "user = " + testssh.User, "pass = " + testssh.Password,
		"[start]", "type = sftp", "host = x", "ssh = touch " + marker,
		"[secret]", "type = crypt", "remote = box:enc", "password = " + hidden["pass"], "",
	}, "\n"))

	sources, err := c.ImportSources(t.Context())
	if err != nil || len(sources) < 2 || !sources[0].Found || !sources[1].Found {
		t.Fatalf("got %+v, %v", sources, err)
	}
	fromSSH, err := c.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	if err != nil {
		t.Fatal(err)
	}
	fromRclone, err := c.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone})
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]wire.ImportState{}
	for _, e := range append(fromSSH.Entries, fromRclone.Entries...) {
		state[e.Key] = e.State
		if (e.State != wire.ImportBlocked && len(e.BuildsOn) == 0) != (e.ServerKey != nil) {
			t.Errorf("%s: %s with the key %+v", e.Key, e.State, e.ServerKey)
		}
	}
	for key, want := range map[string]wire.ImportState{
		"nas": wire.ImportNeeds, "hop": wire.ImportBlocked, "box": wire.ImportReady, "hand": wire.ImportNeeds, "start": wire.ImportBlocked, "secret": wire.ImportReady,
	} {
		if state[key] != want {
			t.Errorf("%s: %q, want %s; %+v %+v", key, state[key], want, fromSSH, fromRclone)
		}
	}

	// A transfer that waits for the answer about the server goes on with the key of the import.
	if err := connections.Add(store.Connection{ID: "c_waits", Label: "waits", Type: "sftp", Options: map[string]string{
		"host": address, "port": port, "user": testssh.User, "pass": hidden["pass"]}}); err != nil {
		t.Fatal(err)
	}
	write("file", "content")
	waits, err := c.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationCopy,
		Sources: wire.Sources(wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.Join(home, "file"), "/")}), Target: &wire.Location{Connection: "c_waits", Path: "folder"}})
	if err != nil {
		t.Fatal(err)
	}
	until := func(what string, ok func(wire.Transfer) bool) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			now, err := c.Transfers().Get(t.Context(), waits.ID)
			if err != nil {
				t.Fatal(err)
			}
			if ok(now) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("still waiting: %s; %+v", what, now)
			}
		}
	}
	until("the question about the key", func(now wire.Transfer) bool { return now.Reason != nil && now.Reason.Code == wire.CodeTrustRequired })

	done, err := c.TakeOver(t.Context(), fromSSH.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{
		{Key: "nas", Secrets: map[string]string{"key_file_pass": "open sesame"}, Trust: true}}})
	if err != nil {
		t.Fatal(err)
	}
	until("the end", func(now wire.Transfer) bool { return now.State == wire.TransferFinished })
	// The one that waits leads to the same server and has come since the file was read. The user hears that before a second one is saved.
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{
		{Key: "box", Trust: true}, {Key: "hand", Secrets: map[string]string{"pass": testssh.Password}, Trust: true}, {Key: "secret"}}}
	if _, err := c.TakeOver(t.Context(), fromRclone.ID, choice); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("the second one: %v", err)
	}
	again, err := c.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone})
	if err != nil {
		t.Fatal(err)
	}
	more, err := c.TakeOver(t.Context(), again.ID, choice)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range append(done.Connections, more.Connections...) {
		if list, err := c.Files(t.Context(), one.ID, ""); err != nil || (len(list.Entries) == 0) != (one.Type == "crypt") {
			t.Errorf("%s: %+v, %v", one.Label, list, err)
		}
	}
	// The same files again.
	for _, source := range []string{wire.ImportSSH, wire.ImportRclone} {
		i, err := c.NewImport(t.Context(), wire.NewImport{Source: source})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range i.Entries {
			if e.State != wire.ImportKnown && e.State != wire.ImportBlocked {
				t.Errorf("%s the second time: %+v", e.Key, e)
			}
		}
	}

	if _, err := os.Stat(marker); err == nil {
		t.Error("a program of the files was started")
	}
	answers, err := json.Marshal([]any{fromSSH, fromRclone, again, done, more})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{testssh.Password, hidden["pass"], "open sesame", base64.StdEncoding.EncodeToString([]byte(testssh.User + ":" + testssh.Password))} {
		if strings.Contains(string(answers), secret) || strings.Contains(log.String(), secret) {
			t.Errorf("%q is in an answer or in the log", secret)
		}
	}
}
