//go:build unix

package engine

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/pem"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// startWith starts the core with one connection.
func startWith(t *testing.T, connection store.Connection, trusted ...store.TrustedKey) core {
	t.Helper()
	connections := store.NewMemory()
	if err := connections.Add(connection); err != nil {
		t.Fatal(err)
	}
	for _, key := range trusted {
		if err := connections.Trust(key); err != nil {
			t.Fatal(err)
		}
	}
	c, err := startCore(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(),
		Logger: slog.New(slog.NewTextHandler(t.Output(), nil))}, "", t.TempDir(), "", func() []string { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

// nas is an SSH server that knows one key, which lies in a file with a passphrase.
type nas struct {
	private ed25519.PrivateKey
	keyFile string
	served  string
	options map[string]string
	trusted store.TrustedKey
}

func newNAS(t *testing.T) *nas {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	n := &nas{private: private, keyFile: filepath.Join(home, "id"), served: t.TempDir()}
	n.lock(t, "open sesame")
	if err := os.WriteFile(n.keyFile+".pub", ssh.MarshalAuthorizedKey(signer.PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{Dir: n.served, HostKeys: []ssh.Signer{host}, AuthorizedKey: signer.PublicKey()})
	address, port, _ := net.SplitHostPort(server.Addr())
	n.options = map[string]string{"host": address, "port": port, "user": testssh.User, "key_file": n.keyFile}
	n.trusted = store.TrustedKey{Address: server.Addr(), Type: host.PublicKey().Type(), Key: base64.StdEncoding.EncodeToString(host.PublicKey().Marshal())}
	return n
}

// lock writes the key file with a passphrase, as ssh-keygen -p.
func (n *nas) lock(t *testing.T, passphrase string) {
	t.Helper()
	block, err := ssh.MarshalPrivateKeyWithPassphrase(n.private, "", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
}

// unlock writes the key file without a passphrase.
func (n *nas) unlock(t *testing.T) {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(n.private, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (n *nas) start(t *testing.T) core {
	t.Helper()
	return startWith(t, store.Connection{ID: "c_nas", Label: "nas", Type: "sftp", Options: n.options}, n.trusted)
}

// copyWaits copies a file from the connection to this computer, and returns the transfer when it waits for the user or tries again.
func copyWaits(t *testing.T, c core, from wire.Location) wire.Transfer {
	t.Helper()
	made, err := c.Transfers().Create(t.Context(), wire.NewTransfer{
		Sources: []wire.Source{{Location: from}},
		Target:  &wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(t.TempDir(), "/")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return transferIn(t, c, made.ID, wire.TransferWaiting)
}

// transferIn returns a transfer once it is in a state. No file of it may have failed.
func transferIn(t *testing.T, c core, id string, state wire.TransferState) (now wire.Transfer) {
	t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		var err error
		if now, err = c.Transfers().Get(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if now.Files.Failed > 0 || now.State == wire.TransferFinished && state != wire.TransferFinished {
			break
		}
		if now.State == state && (state != wire.TransferWaiting || now.Reason != nil) {
			return now
		}
	}
	failed, err := c.Transfers().Items(t.Context(), id, wire.ItemFailed, "")
	for _, item := range failed.Items {
		t.Logf("%s has failed after %d attempts: %+v", item.Source.Path, item.Attempts, item.Error)
	}
	t.Fatalf("the transfer is %s with %d failed files, want %s; the reason is %+v, %v", now.State, now.Files.Failed, state, now.Reason, err)
	return now
}

// An imported connection takes its key from the SSH agent, which does not have it any more. With the passphrase it works.
func TestPassphraseInPlaceOfTheAgent(t *testing.T) {
	n := newNAS(t)
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "nobody"))
	n.options["key_use_agent"] = "true"
	c := n.start(t)
	if _, err := c.Check(t.Context(), "c_nas"); err == nil {
		t.Fatal("it works without the agent")
	}
	if _, err := c.Update(t.Context(), "c_nas", newSecret(c, "c_nas", map[string]string{"key_file_pass": "open sesame"})); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Check(t.Context(), "c_nas"); err != nil {
		t.Errorf("with the passphrase: %v", err)
	}
}

// After a restart of the computer the agent has no key, and the queue goes on before anybody has run ssh-add. The transfer waits, and
// goes on by itself.
func TestTransferWaitsForTheAgent(t *testing.T) {
	n := newNAS(t)
	socket := testssh.Socket(t)
	t.Setenv("SSH_AUTH_SOCK", socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ring := agent.NewKeyring()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = agent.ServeAgent(ring, conn)
			}()
		}
	}()
	if err := os.WriteFile(filepath.Join(n.served, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.options["key_use_agent"] = "true"
	c := n.start(t)
	waits := copyWaits(t, c, wire.Location{Connection: "c_nas", Path: "a.txt"})
	if waits.Reason.Code != wire.CodeRemoteUnreachable || !waits.Reason.Retryable || !strings.Contains(waits.Reason.Message, "ssh-add") {
		t.Errorf("the reason is %+v", waits.Reason)
	}
	if err := ring.Add(agent.AddedKey{PrivateKey: n.private}); err != nil {
		t.Fatal(err)
	}
	transferIn(t, c, waits.ID, wire.TransferFinished)
}

// The key file gets another passphrase after the connection was saved. The transfer waits until the user has entered it.
func TestTransferWaitsForThePassphrase(t *testing.T) {
	n := newNAS(t)
	if err := os.WriteFile(filepath.Join(n.served, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := n.start(t)
	enter := func(passphrase string) {
		t.Helper()
		if _, err := c.Update(t.Context(), "c_nas", newSecret(c, "c_nas", map[string]string{"key_file_pass": passphrase})); err != nil {
			t.Fatal(err)
		}
	}
	enter("open sesame")
	n.lock(t, "open barley")
	waits := copyWaits(t, c, wire.Location{Connection: "c_nas", Path: "a.txt"})
	if waits.Reason.Code != wire.CodeRemoteAuthFailed || waits.Reason.Retryable || !strings.Contains(waits.Reason.Message, "the passphrase of this connection does not open its key") {
		t.Errorf("the reason is %+v", waits.Reason)
	}
	enter("open barley")
	transferIn(t, c, waits.ID, wire.TransferFinished)
}

// Each new key works with what belongs to it: its own passphrase, the same one, or none. A connection with a passphrase for a key
// that needs none does not open, and nobody could repair it.
func TestNewKeyOfAConnection(t *testing.T) {
	n := newNAS(t)
	inOneLine := func() string {
		t.Helper()
		key, err := os.ReadFile(n.keyFile)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(key), "\n", `\n`)
	}
	locked := inOneLine()
	n.unlock(t)
	open := inOneLine()
	delete(n.options, "key_file")
	n.options["key_pem"] = open
	c := n.start(t)
	for _, step := range []map[string]string{
		{"key_pem": locked, "key_file_pass": "open sesame"}, {"key_pem": locked}, {"key_pem": open}, {"key_pem": locked, "key_file_pass": "open sesame"}, {"key_pem": open, "key_file_pass": "x"},
	} {
		if _, err := c.Update(t.Context(), "c_nas", newSecret(c, "c_nas", step)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Check(t.Context(), "c_nas"); err != nil {
			t.Errorf("after a new %s: %v", slices.Sorted(maps.Keys(step)), err)
		}
	}
}

// Somebody has taken the passphrase off the key file. The transfer waits, and any new passphrase takes the old one away.
func TestPassphraseIsTakenOff(t *testing.T) {
	n := newNAS(t)
	if err := os.WriteFile(filepath.Join(n.served, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := n.start(t)
	enter := func(passphrase string) {
		t.Helper()
		if _, err := c.Update(t.Context(), "c_nas", newSecret(c, "c_nas", map[string]string{"key_file_pass": passphrase})); err != nil {
			t.Fatal(err)
		}
	}
	for _, typed := range []string{"", "open sesame"} {
		n.lock(t, "open sesame")
		enter("open sesame")
		n.unlock(t)
		waits := copyWaits(t, c, wire.Location{Connection: "c_nas", Path: "a.txt"})
		if waits.Reason.Code != wire.CodeRemoteAuthFailed || waits.Reason.Retryable {
			t.Errorf("the reason is %+v", waits.Reason)
		}
		enter(typed)
		transferIn(t, c, waits.ID, wire.TransferFinished)
	}
}
