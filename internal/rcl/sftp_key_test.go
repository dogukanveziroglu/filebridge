//go:build unix

package rcl

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// userKey is a new key of a user.
type userKey struct {
	private ed25519.PrivateKey
	signer  ssh.Signer
}

func newUserKey(t *testing.T) userKey {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return userKey{private, signer}
}

// file writes the key and its public half to a new folder.
func (k userKey) file(t *testing.T, passphrase string) string {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(k.private, "")
	if keygen, lookErr := exec.LookPath("ssh-keygen"); lookErr == nil && err == nil && passphrase != "" {
		// The library makes a key that takes a second to open with the race detector, and longer if there are many at the same time.
		path := keyFile(t, pem.EncodeToMemory(block), ssh.MarshalAuthorizedKey(k.signer.PublicKey()))
		if out, err := exec.Command(keygen, "-q", "-p", "-a", "1", "-P", "", "-N", passphrase, "-f", path).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v, %s", err, out)
		}
		return path
	}
	if passphrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(k.private, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return keyFile(t, pem.EncodeToMemory(block), ssh.MarshalAuthorizedKey(k.signer.PublicKey()))
}

func keyFile(t *testing.T, key, public []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "id")
	for name, content := range map[string][]byte{path: key, path + ".pub": public} {
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// certificate returns the key with a certificate of a new authority.
func (k userKey) certificate(t *testing.T, principals ...string) (cert *ssh.Certificate, authority ssh.PublicKey) {
	t.Helper()
	ca := newUserKey(t)
	cert = &ssh.Certificate{Key: k.signer.PublicKey(), CertType: ssh.UserCert, KeyId: "me@company", ValidPrincipals: principals, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca.signer); err != nil {
		t.Fatal(err)
	}
	return cert, ca.signer.PublicKey()
}

// startAgent starts an SSH agent, and lets rclone find it.
func startAgent(t *testing.T, keys ...userKey) agent.Agent {
	t.Helper()
	socket := testssh.Socket(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	t.Setenv("SSH_AUTH_SOCK", socket)
	ring := agent.NewKeyring()
	for _, key := range keys {
		if err := ring.Add(agent.AddedKey{PrivateKey: key.private}); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(ring, c)
			}()
		}
	}()
	return ring
}

// keyServer starts a server that knows one public key, and returns the options of a connection without a password.
func keyServer(t *testing.T, s *fakeStore, known ssh.PublicKey) (*testssh.Server, map[string]string) {
	t.Helper()
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}, AuthorizedKey: known})
	s.trust(server, host)
	options := server.Options()
	delete(options, "pass")
	return server, options
}

// Everything that can be wrong with the key of a connection has words that say what helps. A missing key in the agent comes back
// without the user, so transfers try again. For all else they wait for the user. These are texts of rclone and of its library: if
// a new version changes one, this test has to fail.
func TestKeyThatDoesNotWork(t *testing.T) {
	right, wrong := obscure.MustObscure("open sesame"), obscure.MustObscure("open seasme")
	key := newUserKey(t)
	locked, open := key.file(t, "open sesame"), key.file(t, "")
	damaged := keyFile(t, []byte("no key"), []byte("no key"))
	forbidden := key.file(t, "")
	if err := os.Chmod(forbidden, 0); err != nil {
		t.Fatal(err)
	}
	r, s := testRuntime(t, nil)
	_, options := keyServer(t, s, key.signer.PublicKey())
	const (
		again = wire.CodeRemoteUnreachable
		user  = wire.CodeRemoteAuthFailed
	)
	for _, one := range []struct {
		name    string
		options map[string]string
		agent   []userKey // nil for none
		want    wire.Code
		text    string
	}{
		{"empty-agent", map[string]string{"key_file": locked, "key_use_agent": "true"}, []userKey{}, again, "add it with ssh-add"},
		{"no-agent", map[string]string{"key_file": locked, "key_use_agent": "true"}, nil, again, "start the agent, and add the key with ssh-add"},
		{"no-agent-and-no-key", nil, nil, again, "start the agent, and add the key with ssh-add"},
		{"no-public-half", map[string]string{"key_file": filepath.Join(t.TempDir(), "gone"), "key_use_agent": "true"}, []userKey{key}, user, "is not there or cannot be read"},
		{"damaged-public-half", map[string]string{"key_file": damaged, "key_use_agent": "true"}, []userKey{key}, user, "is missing or damaged"},
		{"wrong-passphrase", map[string]string{"key_file": locked, "key_file_pass": wrong}, nil, user, "the passphrase of this connection does not open its key"},
		{"no-passphrase", map[string]string{"key_file": locked}, nil, user, "has a passphrase; enter it"},
		{"open-key", map[string]string{"key_file": open, "key_file_pass": right}, nil, user, "but the key has none"},
		{"gone", map[string]string{"key_file": filepath.Join(t.TempDir(), "gone")}, nil, user, "is not there or cannot be read"},
		{"forbidden", map[string]string{"key_file": forbidden}, nil, user, "is not there or cannot be read"},
		{"damaged", map[string]string{"key_file": damaged}, nil, user, "is damaged"},
		{"damaged-pem", map[string]string{"key_pem": `a"b`}, nil, user, "is damaged"},
	} {
		t.Run(one.name, func(t *testing.T) {
			t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "nobody"))
			if one.agent != nil {
				startAgent(t, one.agent...)
			}
			if one.name == "forbidden" {
				if _, err := os.ReadFile(forbidden); err == nil {
					t.Skip("this user may read everything")
				}
			}
			all := maps.Clone(options)
			maps.Copy(all, one.options)
			_, err := r.List(t.Context(), s.add("c_"+one.name, "sftp", all), "")
			if e := wantCode(t, err, one.want); !strings.Contains(e.Message, one.text) {
				t.Errorf("the message is %q", e.Message)
			}
		})
	}
	t.Run("agent-without-an-address", func(t *testing.T) {
		t.Setenv("SSH_AUTH_SOCK", "")
		_, err := r.List(t.Context(), s.add("c_none", "sftp", options), "")
		if e := wantCode(t, err, again); !strings.Contains(e.Message, "ssh-add") {
			t.Errorf("the message is %q", e.Message)
		}
	})
}

// As ssh, the engine offers the key itself after its certificate. A server that knows only the key would refuse the sign-in otherwise.
func TestKeyWithoutItsCertificate(t *testing.T) {
	key := newUserKey(t)
	cert, _ := key.certificate(t, testssh.User)
	id := key.file(t, "")
	certFile := id + "-cert.pub"
	if err := os.WriteFile(certFile, ssh.MarshalAuthorizedKey(cert), 0o600); err != nil {
		t.Fatal(err)
	}
	other := newUserKey(t)
	otherCert, _ := other.certificate(t, testssh.User)
	foreign := filepath.Join(t.TempDir(), "other-cert.pub")
	if err := os.WriteFile(foreign, ssh.MarshalAuthorizedKey(otherCert), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	const each = 2 // "none", with which every client begins, and the key or the certificate
	for _, one := range []struct {
		name    string
		known   ssh.PublicKey
		options map[string]string
		logins  int
		works   bool
		text    string
	}{
		{"only-the-key", key.signer.PublicKey(), map[string]string{"key_file": id, "pubkey_file": certFile}, 2 * each, true, ""},
		{"only-the-certificate", cert, map[string]string{"key_file": id, "pubkey_file": certFile}, each, true, ""},
		{"neither", other.signer.PublicKey(), map[string]string{"key_file": id, "pubkey_file": certFile}, 2 * each, false, "the server refused the sign-in"},
		{"no-certificate", other.signer.PublicKey(), map[string]string{"key_file": id}, each, false, "the server refused the sign-in"},
		{"in-the-options", key.signer.PublicKey(), map[string]string{"key_file": id, "pubkey": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert)))}, 2 * each, true, ""},
		{"gone", key.signer.PublicKey(), map[string]string{"key_file": id, "pubkey_file": gone}, each, true, ""},
		{"of-another-key", key.signer.PublicKey(), map[string]string{"key_file": id, "pubkey_file": foreign}, each, true, ""},
		{"no-certificate-in-it", key.signer.PublicKey(), map[string]string{"key_file": id, "pubkey_file": id + ".pub"}, each, true, ""},
		{"gone-and-refused", other.signer.PublicKey(), map[string]string{"key_file": id, "pubkey_file": gone}, each, false, "its certificate cannot be used"},
	} {
		t.Run(one.name, func(t *testing.T) {
			r, s := testRuntime(t, nil)
			server, options := keyServer(t, s, one.known)
			maps.Copy(options, one.options)
			_, err := r.List(t.Context(), s.add("c_nas", "sftp", options), "")
			if one.works && err != nil {
				t.Errorf("refused: %v", err)
			} else if !one.works {
				if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, one.text) {
					t.Errorf("the message is %q", e.Message)
				}
			}
			if n := server.LoginAttempts(); n != one.logins {
				t.Errorf("%d attempts at the server, want %d", n, one.logins)
			}
		})
	}

	// The same address behind another server is another one.
	options := configmap.Simple{"host": "nas.example", "key_file": id, "pubkey_file": certFile}
	direct := usedCertificate(options)
	options[jumpOption] = "c_gate"
	if direct == "" || direct == usedCertificate(options) {
		t.Errorf("what a server takes counts for another one too: %q", direct)
	}

	// Some servers shut a computer out after a few refusals, so the same one does not come again and again.
	t.Run("the next time", func(t *testing.T) {
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, key.signer.PublicKey())
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile})
		s.add("c_nas", "sftp", options)
		list := func(what string, want int) {
			t.Helper()
			before := server.LoginAttempts()
			if _, err := r.List(t.Context(), "c_nas", ""); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if n := server.LoginAttempts() - before; n != want {
				t.Errorf("%s: %d attempts at the server, want %d", what, n, want)
			}
			r.Invalidate("c_nas")
		}
		list("at first", 2*each)
		list("again", each)

		// The administrator has changed the server, which only takes certificates by now.
		before := server
		server, options = keyServer(t, s, cert)
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile})
		s.add("c_nas", "sftp", options)
		r.refusedCertificates.Range(func(known, _ any) bool {
			_, port, _ := net.SplitHostPort(server.Addr())
			_, old, _ := net.SplitHostPort(before.Addr())
			r.refusedCertificates.Store(strings.Replace(known.(string), old, port, 1), true)
			return true
		})
		list("after the change", 2*each)
		list("again after the change", each)
	})

	t.Run("with a wrong password", func(t *testing.T) {
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, other.signer.PublicKey())
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile, "pass": obscure.MustObscure("wrong")})
		_, err := r.List(t.Context(), s.add("c_nas", "sftp", options), "")
		wantCode(t, err, wire.CodeRemoteAuthFailed)
		if n := server.WrongPasswords(); n != 1 {
			t.Errorf("the wrong password was sent %d times", n)
		}
	})
	// Another connection shows the same certificate at that moment, so this one has to wait. Meanwhile somebody enters another server for it.
	t.Run("another server while it waits", func(t *testing.T) {
		r, s := testRuntime(t, nil)
		began, goOn := make(chan struct{}, 9), make(chan struct{})
		server := trustedServer(t, s, "c_first", testssh.Config{OnLogin: func() {
			began <- struct{}{}
			<-goOn
		}})
		c, _ := s.Memory.Connection("c_first")
		maps.Copy(c.Options, map[string]string{"key_file": id, "pubkey_file": certFile})
		s.add("c_first", "sftp", c.Options)
		s.add("c_nas", "sftp", c.Options)
		var lists sync.WaitGroup
		list := func(id string) { lists.Go(func() { _, _ = r.List(context.Background(), id, "") }) }
		list("c_first")
		<-began
		list("c_nas")
		var g *generation
		eventually(t, "the second one to know its server", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			g = r.generations["c_nas"]
			return g != nil && g.opening != nil && g.opening.connectsTo(server.Addr())
		})
		err := r.Edit("c_nas", nil, withOptions(map[string]string{"host": "127.0.0.9", "pass": obscure.MustObscure("only-for-the-new-server")}))
		close(goOn)
		if err != nil {
			t.Fatal(err)
		}
		lists.Wait()
		eventually(t, "the attempt from before the change to end", func() bool { // nobody waits for it, but it goes on
			r.mu.Lock()
			defer r.mu.Unlock()
			return len(g.abandoned) == 0
		})
		if n := server.WrongPasswords(); n != 0 {
			t.Errorf("the old server got the new password %d times", n)
		}
	})
	// As one that a company gives out for a day: it ends while the connection is in use. ssh goes on with the key.
	t.Run("the certificate has ended", func(t *testing.T) {
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, cert)
		file := filepath.Join(t.TempDir(), "cert.pub")
		renew := func() *ssh.Certificate {
			fresh, _ := key.certificate(t, testssh.User)
			if err := os.WriteFile(file, ssh.MarshalAuthorizedKey(fresh), 0o600); err != nil {
				t.Fatal(err)
			}
			return fresh
		}
		server.SetAuthorizedKey(renew())
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": file})
		s.add("c_nas", "sftp", options)
		// until lists the root until there is another answer than that of a connection that was cut.
		until := func(what string, works bool) {
			t.Helper()
			var err error
			eventually(t, what, func() bool {
				_, err = r.List(t.Context(), "c_nas", "")
				return err == nil || wire.CodeOf(err) != wire.CodeRemoteUnreachable
			})
			if works && err != nil || !works && wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
				t.Errorf("%s: %v", what, err)
			}
		}
		until("with the certificate", true)
		knows := func(known ssh.PublicKey) {
			server.SetAuthorizedKey(known)
			server.DropConnections()
		}
		knows(key.signer.PublicKey())
		until("with the key alone", true) // without the user
		knows(other.signer.PublicKey())
		until("with nothing that the server knows", false)
		knows(renew())
		until("with a new certificate in the same file", true)
	})
	t.Run("the certificate has ended, and both are in the options", func(t *testing.T) {
		block, err := ssh.MarshalPrivateKey(key.private, "")
		if err != nil {
			t.Fatal(err)
		}
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, cert)
		maps.Copy(options, map[string]string{
			"key_pem": strings.ReplaceAll(string(pem.EncodeToMemory(block)), "\n", `\n`), "pubkey": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert))),
		})
		s.add("c_nas", "sftp", options)
		list := func() error { _, err := r.List(t.Context(), "c_nas", ""); return err }
		if err := list(); err != nil {
			t.Fatal(err)
		}
		server.SetAuthorizedKey(key.signer.PublicKey())
		server.DropConnections()
		eventually(t, "the key alone works", func() bool { return list() == nil })
		server.SetAuthorizedKey(other.signer.PublicKey())
		server.DropConnections()
		eventually(t, "the user hears that nothing works", func() bool { return wire.CodeOf(list()) == wire.CodeRemoteAuthFailed })
	})
	t.Run("the certificate has ended, and the password is wrong", func(t *testing.T) {
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, cert)
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile, "pass": obscure.MustObscure("wrong")})
		s.add("c_nas", "sftp", options)
		list := func() error { _, err := r.List(t.Context(), "c_nas", ""); return err }
		if err := list(); err != nil {
			t.Fatal(err)
		}
		server.SetAuthorizedKey(other.signer.PublicKey())
		server.DropConnections()
		eventually(t, "the server refuses the password", func() bool { return wire.CodeOf(list()) == wire.CodeRemoteAuthFailed })
		if n := server.WrongPasswords(); n != 1 {
			t.Errorf("the wrong password was sent %d times before the user has heard of it", n)
		}
	})
	t.Run("an opening that hangs", func(t *testing.T) {
		r, s := testRuntime(t, func(l *limits) { l.call, l.certificate = 300*time.Millisecond, 50*time.Millisecond })
		server, options := keyServer(t, s, cert)
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile})
		s.add("c_nas", "sftp", options)
		server.SilenceNext(1)
		_, err := r.List(t.Context(), "c_nas", "")
		wantCode(t, err, wire.CodeRemoteTimeout)
		eventually(t, "the server answers again", func() bool { _, err := r.List(t.Context(), "c_nas", ""); return err == nil })
		r.certificateTries.Range(func(_, turn any) bool {
			if len(turn.(chan struct{})) != 0 {
				t.Error("every opening waits for the one that hangs")
			}
			return true
		})
	})
	t.Run("several folders at once", func(t *testing.T) {
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, key.signer.PublicKey())
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile})
		s.add("c_nas", "sftp", options)
		const folders = 6
		var all []string
		for i := range folders {
			server.Mkdir(fmt.Sprintf("/%d", i))
			all = append(all, fmt.Sprintf("c_nas:/%d", i))
		}
		if _, err := r.List(t.Context(), s.add("c_all", "union", map[string]string{"upstreams": strings.Join(all, " ")}), ""); err != nil {
			t.Fatal(err)
		}
		if n := server.RefusedKeys(); n != 1 { // sshd drops all connections of a computer for a while after a few
			t.Errorf("the server has refused the certificate %d times", n)
		}
	})
	t.Run("with the key from the agent", func(t *testing.T) { // rclone leaves the certificate out then
		startAgent(t, key)
		r, s := testRuntime(t, nil)
		server, options := keyServer(t, s, other.signer.PublicKey())
		maps.Copy(options, map[string]string{"key_file": id, "pubkey_file": certFile, "key_use_agent": "true"})
		_, err := r.List(t.Context(), s.add("c_nas", "sftp", options), "")
		wantCode(t, err, wire.CodeRemoteAuthFailed)
		if n := server.LoginAttempts(); n != each {
			t.Errorf("%d attempts at the server, want %d", n, each)
		}
	})
}

// Some servers refuse a sign-in when a user has too many connections, in the same words as a wrong password. Those that a backend has
// go on working then, so nobody opens the connection again, unless its keys can have changed.
func TestRefusalWhileOthersWork(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := newUserKey(t)
	for id, opens := range map[string]int{"c_password": 0, "c_key": 1} {
		server, options := keyServer(t, s, key.signer.PublicKey())
		if options["key_file"] = key.file(t, ""); opens == 0 {
			options = server.Options()
			options["pass"] = obscure.MustObscure(options["pass"])
		}
		s.add(id, "sftp", options)
		if _, err := r.List(t.Context(), id, ""); err != nil {
			t.Fatal(err)
		}
		before := server.Connections()
		wantCode(t, r.use(t.Context(), id, func(context.Context, fs.Fs) error { return sshLoginError(t) }), wire.CodeRemoteAuthFailed)
		if _, err := r.List(t.Context(), id, ""); err != nil {
			t.Error(err)
		}
		if n := server.Connections() - before; n != opens {
			t.Errorf("%s: %d new connections, want %d", id, n, opens)
		}
	}
}

// The same with the server of OpenSSH, for a connection with files and for the way to another server.
func TestCertificateAtOpenSSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("elsewhere, sshd wants to be started by the system")
	}
	program, err := exec.LookPath("sshd")
	if err != nil {
		program = "/usr/sbin/sshd" // in no path of a user
		if _, err := os.Stat(program); err != nil {
			t.Skip("sshd is not installed")
		}
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	key, host := newUserKey(t), newUserKey(t)
	cert, authority := key.certificate(t, me.Username)
	id := key.file(t, "")
	folder := t.TempDir()
	write := func(name string, content []byte) string {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	certFile := write("cert.pub", ssh.MarshalAuthorizedKey(cert))
	keys := "AuthorizedKeysFile " + write("keys", ssh.MarshalAuthorizedKey(key.signer.PublicKey())) + "\n"
	authorities := "AuthorizedKeysFile none\nTrustedUserCAKeys " + write("authority", ssh.MarshalAuthorizedKey(authority)) + "\n"
	for _, one := range []struct {
		name, settings string
		works          bool
		refused        int
	}{
		{"only-the-key", keys, true, 1},
		{"only-the-certificate", authorities, true, 0},
		{"neither", "AuthorizedKeysFile none\n", false, 2},
		{"one-try-for-each-connection", keys + "MaxAuthTries 1\n", true, 1},
		{"too-many-tries", "AuthorizedKeysFile none\nMaxAuthTries 1\n", false, 2},
	} {
		check := func(t *testing.T, typ string) {
			r, s := testRuntime(t, func(l *limits) { l.ways.Unused = time.Millisecond }) // the log ends with the last connection
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			listener.Close()
			_, port, _ := net.SplitHostPort(address)
			settings := write("settings-"+one.name, []byte("Port "+port+"\nListenAddress 127.0.0.1\nHostKey "+host.file(t, "")+"\nPidFile none\nStrictModes no\n"+
				"PasswordAuthentication no\nKbdInteractiveAuthentication no\nLogLevel VERBOSE\nSubsystem sftp internal-sftp\n"+one.settings))
			log := &strings.Builder{}
			server := exec.Command(program, "-D", "-e", "-f", settings)
			server.Stderr = log // it is complete after Wait
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			stopped := false
			stop := func() {
				if !stopped {
					stopped = true
					_ = server.Process.Kill()
					_ = server.Wait()
				}
			}
			defer stop()
			eventually(t, "sshd listens", func() bool {
				c, err := net.DialTimeout("tcp", address, time.Second)
				if err == nil {
					c.Close()
				}
				return err == nil
			})
			_ = s.Trust(store.TrustedKey{Address: address, Type: host.signer.PublicKey().Type(), Key: base64.StdEncoding.EncodeToString(host.signer.PublicKey().Marshal())})
			err = openOnly(r, s.add("c_nas", typ, map[string]string{"host": "127.0.0.1", "port": port, "user": me.Username, "key_file": id, "pubkey_file": certFile}))
			r.Invalidate("c_nas")
			if one.works && err != nil {
				t.Errorf("refused: %v", err)
			} else if !one.works {
				if e := wantCode(t, err, wire.CodeRemoteAuthFailed); strings.Contains(e.Message, "after too many tries") != (one.name == "too-many-tries") {
					t.Errorf("the message is %q", e.Message)
				}
			}
			stop()
			if n := strings.Count(log.String(), "Failed publickey for "); n != one.refused {
				t.Errorf("the server has refused %d times, want %d:\n%s", n, one.refused, log)
			}
		}
		t.Run(one.name, func(t *testing.T) { check(t, "sftp") })
		t.Run(one.name+"-on-the-way", func(t *testing.T) { check(t, onlyAWay) })
	}
}
