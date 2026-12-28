package testssh

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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

// Every change passes through the functions of the test, and the hash programs see what is
// stored in the end.
func TestStoredFiles(t *testing.T) {
	key := NewKey(t, ssh.KeyAlgoED25519)
	refuse := errors.New("no space left")
	var commands []string
	s := Start(t, Config{
		HostKeys: []ssh.Signer{key},
		HasSums:  true,
		OnWrite: func(path string, offset int64, data []byte) error {
			if path == "/full" {
				return refuse
			}
			if offset == 0 && len(data) > 0 {
				data[0] = 'X'
			}
			return nil
		},
		OnRead: func(path string, _ int64) error {
			if path == "/secret" {
				return refuse
			}
			return nil
		},
		OnCommand: func(method, path, target string, do func() error) error {
			commands = append(commands, method+" "+path+" "+target)
			if target == "/refused" {
				return refuse
			}
			return do()
		},
	})
	c, err := dial(s, ssh.Password(Password), key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	client, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	write := func(path string) error {
		f, err := client.Create(path)
		if err != nil {
			return err
		}
		_, err = f.Write([]byte("abc"))
		return errors.Join(err, f.Close())
	}
	if err := write("/a b"); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.ReadFile("/a b"); got != "Xbc" || !ok {
		t.Errorf("stored %q, %v", got, ok)
	}
	if err := write("/full"); err == nil {
		t.Error("a refused write has succeeded")
	}
	s.WriteFile("/secret", "x")
	f, err := client.Open("/secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("a refused read ended with %v", err)
	}
	if err := client.Rename("/a b", "/refused"); err == nil {
		t.Error("a refused rename has succeeded")
	}
	if err := client.Rename("/a b", "/secret"); err == nil {
		t.Error("a rename has replaced a file")
	}
	if err := client.PosixRename("/a b", "/secret"); err != nil {
		t.Error(err)
	}
	if want := []string{"Rename /a b /refused", "Rename /a b /secret", "PosixRename /a b /secret"}; !slices.Equal(commands, want) {
		t.Errorf("OnCommand saw %q", commands)
	}

	run := func(command string) (string, error) {
		session, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		out, err := session.Output(command)
		return string(out), err
	}
	for command, want := range map[string]string{
		"md5sum":            "d41d8cd98f00b204e9800998ecf8427e  \n",
		"md5sum /secret":    "15a6eb727bd5df864406ff300e25cb09  /secret\n",
		"sha1sum '/secret'": "f52c9175eaba0436f3ddd88a06bf20ae2440b86a  /secret\n",
	} {
		got, err := run(command)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v", command, got, err)
		}
	}
	for _, command := range []string{"md5sum /gone", "sha256sum /secret"} {
		if out, err := run(command); err == nil {
			t.Errorf("%s: %q", command, out)
		}
	}
	s.Remove("/secret")
	if _, ok := s.ReadFile("/secret"); ok {
		t.Error("a deleted file is still there")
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

// A dead disk of a healthy server: whoever asks for something on it waits, and everybody else gets answers.
func TestFrozenFolder(t *testing.T) {
	s := Start(t, Config{})
	for _, folder := range []string{"/dead", "/dead/deep", "/dead2"} {
		s.Mkdir(folder)
		s.WriteFile(folder+"/a", folder)
	}
	connect := func() *sftp.Client {
		t.Helper()
		c, err := dial(s, ssh.Password(Password), s.cfg.HostKeys[0].PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		client, err := sftp.NewClient(c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return client
	}
	read := func(from io.Reader, want string) error {
		if got, err := io.ReadAll(from); err != nil || string(got) != want {
			return fmt.Errorf("got %q, %w", got, err)
		}
		return nil
	}
	reader := connect()
	open, err := reader.Open("/dead/deep/a")
	if err != nil {
		t.Fatal(err)
	}

	s.FreezeFolder("/dead")
	asks := map[string]func(c *sftp.Client) error{
		"list":     func(c *sftp.Client) error { _, err := c.ReadDir("/dead/deep"); return err },
		"look":     func(c *sftp.Client) error { _, err := c.Lstat("/dead"); return err },
		"open":     func(c *sftp.Client) error { _, err := c.Open("/dead/a"); return err },
		"write":    func(c *sftp.Client) error { _, err := c.Create("/dead/new"); return err },
		"move out": func(c *sftp.Client) error { return c.Rename("/dead/a", "/b") },
		"move in":  func(c *sftp.Client) error { return c.PosixRename("/dead2/b", "/dead/b") },
		"read on":  func(*sftp.Client) error { return read(open, "/dead/deep") },
	}
	s.WriteFile("/dead2/b", "")
	type answer struct {
		what string
		err  error
	}
	answers := make(chan answer, len(asks))
	for what, ask := range asks {
		c := connect()
		go func() { answers <- answer{what, ask(c)} }()
	}
	untilHeld := func(want int) {
		t.Helper()
		for s.Held() < want {
			select {
			case a := <-answers:
				t.Fatalf("%s: the server has answered, %v", a.what, a.err)
			case <-time.After(time.Millisecond):
			}
		}
	}
	untilHeld(len(asks))
	healthy := connect()
	if list, err := healthy.ReadDir("/"); err != nil || len(list) != 2 {
		t.Errorf("the folder above has %d names, %v", len(list), err)
	}
	other, err := healthy.Open("/dead2/a")
	if err == nil {
		err = read(other, "/dead2")
	}
	if err != nil {
		t.Errorf("the folder beside it: %v", err)
	}

	s.UnfreezeFolder("/dead")
	for range asks {
		if a := <-answers; a.err != nil && !errors.Is(a.err, os.ErrNotExist) { // the file was perhaps moved away before it was opened
			t.Errorf("%s: %v", a.what, a.err)
		}
	}

	s.FreezeFolder("/dead")
	go func() { _, _ = healthy.ReadDir("/dead") }()
	untilHeld(1)
	s.Close() // must not wait for that
}

func TestProgram(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	answers := 0
	key := NewKey(t, ssh.KeyAlgoED25519)
	s := Start(t, Config{Dir: dir, Program: OpenSSH(t), HostKeys: []ssh.Signer{key}, OnRename: func() bool {
		answers++
		return answers < 3
	}})
	c, err := dial(s, ssh.Password(Password), key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	client, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Rename("a", "b"); err == nil {
		t.Error("a file was replaced")
	}
	if err := client.PosixRename("a", "b"); err != nil {
		t.Error(err)
	}
	if err := client.Rename("b", "c"); !errors.Is(err, sftp.ErrSSHFxConnectionLost) {
		t.Errorf("got error %v, want a lost connection", err)
	}
	if got := files(t, c, "."); !slices.Equal(got, []string{"c"}) {
		t.Errorf("%q", got)
	}
}

// A client is told nothing about these requests. What the server does with them is another matter.
func TestFate(t *testing.T) {
	const rename = 18
	for name, test := range map[string]struct {
		fate       Fate
		now, later string
	}{
		"lost": {Fate{Lost: true}, "a", "a"}, "mute": {Fate{Mute: true}, "b", "b"}, "late": {Fate{}, "a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			release, done := make(chan struct{}), make(chan struct{})
			if name == "late" {
				test.fate = Fate{Late: release, Done: func() { close(done) }}
			} else {
				close(done)
			}
			key := NewKey(t, ssh.KeyAlgoED25519)
			s := Start(t, Config{Dir: dir, Program: OpenSSH(t), HostKeys: []ssh.Signer{key}, OnRequest: func(packet []byte) Fate {
				if packet[4] != rename {
					return Fate{}
				}
				return test.fate
			}})
			want := func(name string) {
				t.Helper()
				for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
					found, err := filepath.Glob(filepath.Join(dir, "*"))
					if err != nil || len(found) == 1 && filepath.Base(found[0]) == name {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("%q, want %q", found, name)
					}
				}
			}
			c, err := dial(s, ssh.Password(Password), key.PublicKey())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			client, err := sftp.NewClient(c)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Rename("a", "b"); !errors.Is(err, sftp.ErrSSHFxConnectionLost) {
				t.Errorf("got error %v, want a lost connection", err)
			}
			want(test.now)
			close(release)
			<-done
			want(test.later)
		})
	}
}

// Files in memory keep what a client says about them, also under another name, until somebody writes.
func TestTimesInMemory(t *testing.T) {
	then := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, ignores := range []bool{false, true} {
		key := NewKey(t, ssh.KeyAlgoED25519)
		s := Start(t, Config{HostKeys: []ssh.Signer{key}, IgnoresTimes: ignores})
		s.WriteFile("/a", "x")
		c, err := dial(s, ssh.Password(Password), key.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		client, err := sftp.NewClient(c)
		if err != nil {
			t.Fatal(err)
		}
		look := func() os.FileInfo {
			t.Helper()
			info, err := client.Stat("/b")
			if err != nil {
				t.Fatal(err)
			}
			return info
		}
		if err := errors.Join(client.Chtimes("/a", then, then), client.Chmod("/a", 0o640), client.Rename("/a", "/b")); err != nil {
			t.Fatal(err)
		}
		if info := look(); info.ModTime().Equal(then) == ignores || info.Mode() != 0o640 {
			t.Errorf("ignores times %v: %v, %v", ignores, info.ModTime(), info.Mode())
		}
		s.WriteFile("/b", "y")
		if info := look(); time.Since(info.ModTime()) > time.Hour || info.Mode() != 0o640 {
			t.Errorf("ignores times %v: after a write %v, %v", ignores, info.ModTime(), info.Mode())
		}
	}
}
