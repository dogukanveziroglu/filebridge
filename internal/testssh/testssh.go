// Package testssh is an SSH server with the SFTP subsystem for tests. It listens on
// 127.0.0.1 only, and it can misbehave on purpose: change its host key, freeze, or
// stay silent. It counts connections and login attempts, which is how a test proves
// that no password was sent.
package testssh

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// The login every server accepts.
const (
	User     = "tester"
	Password = "testssh-pass-4711"
)

// Config describes a server. The zero value is useful.
type Config struct {
	// Dir is served from disk; a relative path starts there, as in a home folder.
	// Without it the server keeps its files in memory, below "/", so that names a
	// local file system would merge or refuse can be tested.
	Dir string
	// HostKeys default to one new ed25519 key.
	HostKeys []ssh.Signer
	// AuthorizedKey may log in as User, in addition to Password.
	AuthorizedKey ssh.PublicKey
	// OnLogin runs before the server answers a password, and OnList before it lists a
	// folder in memory. A function that waits makes the server slow at that point.
	OnLogin func()
	OnList  func(path string)
}

// Server is a running server. It is closed when the test ends.
type Server struct {
	t        testing.TB
	cfg      Config
	listener net.Listener
	memory   sftp.Handlers
	wg       sync.WaitGroup

	mu       sync.Mutex
	hostKeys []ssh.Signer
	conns    map[*conn]bool
	thawed   chan struct{} // open while the server is frozen, else nil
	silence  int           // how many new connections to ignore
	accepted int
	logins   int
	closed   bool
}

// Start runs a server until the test ends.
func Start(t testing.TB, cfg Config) *Server {
	t.Helper()
	if len(cfg.HostKeys) == 0 {
		cfg.HostKeys = []ssh.Signer{NewKey(t, ssh.KeyAlgoED25519)}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		t:        t,
		cfg:      cfg,
		listener: l,
		memory:   sftp.InMemHandler(),
		hostKeys: cfg.HostKeys,
		conns:    make(map[*conn]bool),
	}
	if cfg.OnList != nil {
		s.memory.FileList = watchedLister{s.memory.FileList, cfg.OnList}
	}
	s.wg.Go(s.accept)
	t.Cleanup(s.Close)
	return s
}

// NewKey makes a key pair for a host or a user. The type is one of ssh.KeyAlgoED25519,
// ssh.KeyAlgoECDSA256 and ssh.KeyAlgoRSA.
func NewKey(t testing.TB, typ string) ssh.Signer {
	t.Helper()
	var key crypto.Signer
	var err error
	switch typ {
	case ssh.KeyAlgoED25519:
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case ssh.KeyAlgoECDSA256:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case ssh.KeyAlgoRSA:
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("testssh: unknown key type %q", typ)
	}
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// Addr returns the address as host:port.
func (s *Server) Addr() string { return s.listener.Addr().String() }

// Options returns the options of an sftp connection to this server. The password is
// in plain text, as a user would type it.
func (s *Server) Options() map[string]string {
	host, port, _ := net.SplitHostPort(s.Addr())
	return map[string]string{"host": host, "port": port, "user": User, "pass": Password}
}

// SetHostKeys replaces the host keys for new connections. Open connections keep
// working until DropConnections.
func (s *Server) SetHostKeys(keys ...ssh.Signer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostKeys = keys
}

// DropConnections closes all open connections, like a restart of the server.
func (s *Server) DropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// Freeze makes the server stop reading and answering on every connection, also on new
// ones, without closing any.
func (s *Server) Freeze() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.thawed == nil {
		s.thawed = make(chan struct{})
	}
}

// Unfreeze ends Freeze.
func (s *Server) Unfreeze() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.thawed != nil {
		close(s.thawed)
		s.thawed = nil
	}
}

// StallConnections makes the server stop reading and answering for good on the connections
// that are open now, like a connection that the network has lost. New ones work.
func (s *Server) StallConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.stalled = true
	}
}

// SilenceNext makes the server accept the next n connections and never say anything
// on them.
func (s *Server) SilenceNext(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silence = n
}

// Connections returns how many connections the server has accepted so far.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

// OpenConnections returns how many connections are open now.
func (s *Server) OpenConnections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// LoginAttempts returns how many login requests of any kind have arrived so far. Zero
// means that no client has sent as much as a user name.
func (s *Server) LoginAttempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins
}

// Mkdir makes a folder in memory. Its parent must exist.
func (s *Server) Mkdir(path string) {
	s.t.Helper()
	if err := s.memory.FileCmd.Filecmd(sftp.NewRequest("Mkdir", path)); err != nil {
		s.t.Fatalf("testssh: mkdir %q: %v", path, err)
	}
}

// WriteFile writes a file in memory. Its parent must exist.
func (s *Server) WriteFile(path, content string) {
	s.t.Helper()
	req := sftp.NewRequest("Put", path)
	req.Flags = 0x02 | 0x08 | 0x10 // SSH_FXF_WRITE, SSH_FXF_CREAT, SSH_FXF_TRUNC
	w, err := s.memory.FilePut.Filewrite(req)
	if err == nil {
		_, err = w.WriteAt([]byte(content), 0)
	}
	if err != nil {
		s.t.Fatalf("testssh: write %q: %v", path, err)
	}
}

// Close stops the server and closes all connections. It can be called more than once.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	_ = s.listener.Close()
	s.DropConnections()
	s.wg.Wait()
}

func (s *Server) accept() {
	for {
		nc, err := s.listener.Accept()
		if err != nil {
			return
		}
		c := &conn{Conn: nc, server: s, done: make(chan struct{})}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = nc.Close()
			return
		}
		s.accepted++
		s.conns[c] = true
		silent := s.silence > 0
		if silent {
			s.silence--
		}
		config := s.sshConfig()
		s.mu.Unlock()
		if !silent {
			s.wg.Go(func() { s.serve(c, config) })
		}
	}
}

// sshConfig is called with the lock held.
func (s *Server) sshConfig() *ssh.ServerConfig {
	errRefused := errors.New("login refused")
	config := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if s.cfg.OnLogin != nil {
				s.cfg.OnLogin()
			}
			if meta.User() == User && string(password) == Password {
				return nil, nil
			}
			return nil, errRefused
		},
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			allowed := s.cfg.AuthorizedKey
			if meta.User() == User && allowed != nil && bytes.Equal(key.Marshal(), allowed.Marshal()) {
				return nil, nil
			}
			return nil, errRefused
		},
		AuthLogCallback: func(ssh.ConnMetadata, string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.logins++
		},
	}
	for _, key := range s.hostKeys {
		config.AddHostKey(key)
	}
	return config
}

func (s *Server) serve(c *conn, config *ssh.ServerConfig) {
	defer func() {
		_ = c.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.conns, c)
	}()
	_, channels, requests, err := ssh.NewServerConn(c, config)
	if err != nil {
		return
	}
	s.wg.Go(func() { ssh.DiscardRequests(requests) })
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() { s.session(channel, requests) })
	}
}

func (s *Server) session(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer func() { _ = channel.Close() }()
	for req := range requests {
		switch {
		case req.Type == "subsystem" && bytes.HasSuffix(req.Payload, []byte("sftp")):
			_ = req.Reply(true, nil)
			s.wg.Go(func() { ssh.DiscardRequests(requests) })
			s.serveSFTP(channel)
			return
		case req.Type == "exec":
			// rclone runs one harmless command to find out the type of the shell. The
			// answer is the one of a Unix shell; everything else is an unknown command.
			_ = req.Reply(true, nil)
			status := struct{ Status uint32 }{127}
			if bytes.Contains(req.Payload, []byte("%ComSpec%")) {
				_, _ = channel.Write([]byte("%ComSpec%\n"))
				status.Status = 0
			}
			_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(status))
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func (s *Server) serveSFTP(channel ssh.Channel) {
	if s.cfg.Dir == "" {
		_ = sftp.NewRequestServer(channel, s.memory).Serve()
		return
	}
	server, err := sftp.NewServer(channel, sftp.WithServerWorkingDirectory(s.cfg.Dir))
	if err == nil {
		_ = server.Serve()
	}
}

// watchedLister runs a function before it lists a folder.
type watchedLister struct {
	sftp.FileLister
	onList func(path string)
}

func (l watchedLister) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	if r.Method == "List" {
		l.onList(r.Filepath)
	}
	return l.FileLister.Filelist(r)
}

// conn is a connection that stops moving data while the server is frozen.
type conn struct {
	net.Conn
	server  *Server
	stalled bool // guarded by server.mu
	once    sync.Once
	done    chan struct{}
}

func (c *conn) wait() error {
	c.server.mu.Lock()
	thawed := c.server.thawed
	if c.stalled {
		thawed = make(chan struct{}) // never closed
	}
	c.server.mu.Unlock()
	if thawed == nil {
		return nil
	}
	select {
	case <-thawed:
		return nil
	case <-c.done:
		return net.ErrClosed
	}
}

func (c *conn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	// Waiting after the read also holds back a request that arrives while frozen.
	if waitErr := c.wait(); waitErr != nil {
		return 0, waitErr
	}
	return n, err
}

func (c *conn) Write(p []byte) (int, error) {
	if err := c.wait(); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// Close is called by DropConnections with the lock of the server held, so it must not
// take it.
func (c *conn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}
