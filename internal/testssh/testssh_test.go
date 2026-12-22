package testssh

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func dial(s *Server, auth ssh.AuthMethod, accept ssh.PublicKey) (*ssh.Client, error) {
	return ssh.Dial("tcp", s.Addr(), &ssh.ClientConfig{
		User:    User,
		Auth:    []ssh.AuthMethod{auth},
		Timeout: 5 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), accept.Marshal()) {
				return errors.New("wrong host key")
			}
			return nil
		},
	})
}

func files(t *testing.T, c *ssh.Client, dir string) []string {
	t.Helper()
	client, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	infos, err := client.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, info := range infos {
		names = append(names, info.Name())
	}
	return names
}

func TestDiskAndLogin(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostKey, userKey := NewKey(t, ssh.KeyAlgoRSA), NewKey(t, ssh.KeyAlgoECDSA256)
	s := Start(t, Config{Dir: dir, HostKeys: []ssh.Signer{hostKey}, AuthorizedKey: userKey.PublicKey()})

	for name, auth := range map[string]ssh.AuthMethod{
		"password": ssh.Password(Password),
		"key":      ssh.PublicKeys(userKey),
	} {
		before := s.LoginAttempts()
		c, err := dial(s, auth, hostKey.PublicKey())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := files(t, c, "."); len(got) != 1 || got[0] != "a.txt" {
			t.Errorf("%s: files = %q", name, got)
		}
		if s.LoginAttempts() == before {
			t.Errorf("%s: login was not counted", name)
		}
		_ = c.Close()
	}

	before := s.LoginAttempts()
	if _, err := dial(s, ssh.Password(Password), userKey.PublicKey()); err == nil {
		t.Fatal("a wrong host key was accepted")
	}
	if got := s.LoginAttempts() - before; got != 0 {
		t.Errorf("%d login attempts after a refused host key", got)
	}
	if _, err := dial(s, ssh.Password("wrong"), hostKey.PublicKey()); err == nil {
		t.Error("a wrong password was accepted")
	}
	if got := s.Connections(); got != 4 {
		t.Errorf("Connections() = %d, want 4", got)
	}
	for deadline := time.Now().Add(5 * time.Second); s.OpenConnections() > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("OpenConnections() = %d after all clients have gone", s.OpenConnections())
		}
	}
}

func TestMemory(t *testing.T) {
	key := NewKey(t, ssh.KeyAlgoED25519)
	var asked []string
	s := Start(t, Config{
		HostKeys: []ssh.Signer{key},
		OnLogin:  func() { asked = append(asked, "login") },
		OnList:   func(path string) { asked = append(asked, path) },
	})
	s.Mkdir("/docs")
	s.WriteFile("/docs/bad\xff", "x")
	c, err := dial(s, ssh.Password(Password), key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if got := files(t, c, "/docs"); len(got) != 1 || got[0] != "bad\xff" {
		t.Errorf("files = %q", got)
	}
	if !slices.Equal(asked, []string{"login", "/docs"}) {
		t.Errorf("OnLogin and OnList saw %q", asked)
	}
}

func TestMisbehaviour(t *testing.T) {
	key, other := NewKey(t, ssh.KeyAlgoED25519), NewKey(t, ssh.KeyAlgoED25519)
	s := Start(t, Config{HostKeys: []ssh.Signer{key}})

	dialled := make(chan error, 1)
	start := func(accept ssh.PublicKey) {
		go func() {
			c, err := dial(s, ssh.Password(Password), accept)
			if c != nil {
				_ = c.Close()
			}
			dialled <- err
		}()
	}
	stillWaiting := func(what string) {
		t.Helper()
		select {
		case err := <-dialled:
			t.Fatalf("%s: dial ended with %v", what, err)
		case <-time.After(200 * time.Millisecond):
		}
	}

	s.Freeze()
	start(key.PublicKey())
	stillWaiting("frozen")
	s.Unfreeze()
	if err := <-dialled; err != nil {
		t.Fatalf("after unfreeze: %v", err)
	}

	s.SilenceNext(1)
	start(key.PublicKey())
	stillWaiting("silent")
	s.DropConnections()
	if err := <-dialled; err == nil {
		t.Fatal("a dropped connection logged in")
	}

	s.SetHostKeys(other)
	start(other.PublicKey())
	if err := <-dialled; err != nil {
		t.Fatalf("after the key change: %v", err)
	}
}
