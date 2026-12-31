// Package testssh is an SSH server with the SFTP subsystem for tests. It listens on
// 127.0.0.1 only, and it can misbehave on purpose: change its host key, freeze as a whole or in one folder, stay
// silent, or do whatever a test wants with the files it stores. It counts connections and
// login attempts, which is how a test proves that no password was sent.
package testssh

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	// EndsSession is asked when a client wants files. If it returns true, that session ends at once and without a word.
	EndsSession func() bool
	// Program serves the files in Dir in place of this package. It is a real SFTP server that speaks
	// on its standard input and output, such as the one of OpenSSH; see OpenSSH.
	Program string
	// Links lets this package serve Dir with the functions below, which are otherwise for files in memory, and
	// with the habit of a certain server.
	Links Links
	// Garbles makes a server with a habit show names that are not UTF-8 with U+FFFD in place of the wrong bytes, as
	// servers in Java do. It does not know these names in requests.
	Garbles bool
	// NoLink is what READLINK of a server with a habit says of something that is no link, and with NoReadlink of
	// everything. The default is that of OpenSSH, "bad message", and with NoReadlink "unsupported".
	NoLink error
	// Owner returns the number of the account that has a path, for LSTAT of a server with a habit.
	Owner func(path string) uint32
	// AlsoLists has names that a server with a habit adds to every list, as those of folders. They can be any
	// text.
	AlsoLists []string
	// OnDisk returns the number of the disk that has a path, for STATVFS of a server with a habit.
	OnDisk func(path string) uint64
	// OnNames runs before a server with a habit sends more names of a folder, 100 at a time.
	OnNames func(path string, offset int64)
	// Replaces makes Program put a file over another one when it gets its name, as several servers do although the protocol
	// forbids it. It has to be the one of OpenSSH, which has a request of its own for that.
	Replaces bool
	// OnRename runs when Program has renamed something, or refused to, and before the client gets
	// to know. If it returns false, the client gets no answer, and the connection ends.
	OnRename func() bool
	// OnRequest decides what becomes of each packet from a client before Program gets it. After four bytes
	// for the length of the rest there is one for the kind of the request.
	OnRequest func(packet []byte) Fate
	// OnAnswer returns what the client gets in place of an answer of Program to a request of that kind.
	OnAnswer func(request byte, packet []byte) []byte
	// HostKeys default to one new ed25519 key.
	HostKeys []ssh.Signer
	// AuthorizedKey may log in as User, in addition to Password.
	AuthorizedKey ssh.PublicKey
	// OnLogin runs before the server answers a password, OnList before it lists a folder in memory, and
	// OnStat before it describes one file or folder there. A function that waits makes the server slow at
	// that point.
	OnLogin func()
	OnList  func(path string)
	OnStat  func(path string)
	// OnRead and OnWrite run before the server reads or stores a part of a file in memory.
	// They can wait, or return an error for the client. OnWrite may change the data.
	OnRead  func(path string, offset int64) error
	OnWrite func(path string, offset int64, data []byte) error
	// OnCommand runs instead of a change in memory other than writing, and calls do to have
	// it done. The method is Rename, PosixRename, Remove, Rmdir, Mkdir, Setstat or another one of
	// sftp.Request.
	OnCommand func(method, path, target string, do func() error) error
	// HasSums makes the server know the programs md5sum and sha1sum, for files in memory.
	HasSums bool
	// IgnoresTimes makes the server say yes to a client that sets the time of a file in memory, and keep
	// the time of the last write all the same, as some servers do.
	IgnoresTimes bool
	// Forward makes the server lead to others. It gets the address that a client asks for, as host:port, and returns the one to
	// connect to, which a server that lies can choose. With ErrForbidden, the server says that it does not allow the connection,
	// and with any other error that it cannot reach the address.
	Forward func(address string) (string, error)
	// OnlyForwards makes the server refuse sessions, as some that only lead to others do.
	OnlyForwards bool
	// Asks makes the server ask this question, and take the password as the answer to it and in no other way.
	Asks string
	// AsksMore makes the server ask this question after AuthorizedKey, as those that want a one-time code too. It takes the password
	// as the answer.
	AsksMore string
	// Interview asks a client what it wants over keyboard-interactive, in as many rounds as it wants, and lets it in if it returns nil. It
	// comes after the method in After, "publickey" or "password", or is the only one if that is empty. With OffersPassword, the server
	// offers a password alone too, and refuses each of them, as OpenSSH does if PAM wants a code.
	Interview      func(ask Ask) error
	After          string
	OffersPassword bool
	// MaxSessions is how many sessions one connection can have at the same time, as in OpenSSH, or 0 for no limit.
	MaxSessions int
}

// Fate is what becomes of a request to Program. The zero value lets it through. In all other cases the
// client gets no answer, and the connection ends.
type Fate struct {
	Lost bool // the server never sees it
	Mute bool // the server does what it asks for
	// Late, if it is not nil, is when the server gets it: as soon as this is closed, which can be long after
	// the connection has ended. Done runs afterwards.
	Late <-chan struct{}
	Done func()
}

// ErrForbidden is for Config.Forward.
var ErrForbidden = errors.New("administratively prohibited")

// Anywhere is the usual Config.Forward.
func Anywhere(address string) (string, error) { return address, nil }

// Server is a running server. It is closed when the test ends.
type Server struct {
	t        testing.TB
	cfg      Config
	listener net.Listener
	memory   sftp.Handlers // for the methods of Server
	files    sftp.Handlers // for clients: memory with the functions of Config in front
	wg       sync.WaitGroup

	mu       sync.Mutex
	hostKeys []ssh.Signer
	conns    map[*conn]bool
	sessions map[ssh.Channel]bool     // those with files
	thawed   chan struct{}            // open while the server is frozen, else nil
	frozen   map[string]chan struct{} // the same for each frozen folder
	held     int                      // how many requests wait for one of them
	silence  int                      // how many new connections to ignore
	accepted int
	logins   int
	keys     int // how often SetHostKeys was called
	newKeys  int // the logins since then, on connections with these keys
	wrong    int
	offered  map[string]int // how many times each password has come
	password string         // the right one
	// refusedKeys also counts certificates.
	refusedKeys int
	signIns     int // that have worked
	most, begun int // sessions, see Sessions
	closed      bool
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
		memory:   steadyMemory(cfg.IgnoresTimes),
		hostKeys: cfg.HostKeys,
		password: Password,
		conns:    make(map[*conn]bool),
		sessions: make(map[ssh.Channel]bool),
		frozen:   make(map[string]chan struct{}),
	}
	s.files = s.memory
	if cfg.Links != NoHabit {
		root, err := filepath.EvalSymlinks(cfg.Dir)
		if err != nil {
			t.Fatal(err)
		}
		s.files = disk{root, cfg.Links, &s.cfg, t.Errorf}.handlers()
	}
	if cfg.OnList != nil || cfg.OnStat != nil {
		s.files.FileList = watchedLister{s.files.FileList, cfg.OnList, cfg.OnStat}
	}
	if cfg.OnRead != nil {
		s.files.FileGet = watchedReader{s.files.FileGet, cfg.OnRead}
	}
	if cfg.OnWrite != nil {
		s.files.FilePut = watchedWriter{s.files.FilePut, cfg.OnWrite}
	}
	if cfg.OnCommand != nil {
		s.files.FileCmd = watchedCommander{s.files.FileCmd, cfg.OnCommand}
	}
	s.files = partlyFrozen{s.files, s.waitFor}.handlers()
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
	s.keys++
	s.newKeys = 0
}

// SetAuthorizedKey changes the key that may sign in, as if a certificate had ended. Open connections stay.
func (s *Server) SetAuthorizedKey(key ssh.PublicKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.AuthorizedKey = key
}

// SetPassword makes another password than Password the right one. Open connections stay.
func (s *Server) SetPassword(password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.password = password
}

// DropConnections closes all open connections, like a restart of the server.
func (s *Server) DropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// EndSessions ends all sessions in which clients use files, as if the program that serves them was killed. The connections stay open.
func (s *Server) EndSessions() {
	s.mu.Lock()
	sessions := slices.Collect(maps.Keys(s.sessions))
	s.mu.Unlock()
	for _, channel := range sessions {
		_ = channel.Close() // without the lock, because it writes to the connection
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

// LoginAttemptsWithNewKeys returns how many of them have arrived on connections that have seen the keys of
// the last SetHostKeys. One with the old keys can still be at its login then.
func (s *Server) LoginAttemptsWithNewKeys() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newKeys
}

// RefusedKeys returns how many keys and certificates the server has refused.
func (s *Server) RefusedKeys() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refusedKeys
}

// WrongPasswords returns how many of the login requests had a wrong password. Some servers lock an
// account after a few of them.
func (s *Server) WrongPasswords() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wrong
}

// Offered returns how many times this password has come, right or wrong. Whatever began before a new password ends with the old one, so
// WrongPasswords can count that too.
func (s *Server) Offered(password string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.offered[password]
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

// ReadFile returns the content of a file in memory, and false if there is no such file.
func (s *Server) ReadFile(path string) (string, bool) {
	s.t.Helper()
	req := sftp.NewRequest("Get", path)
	req.Flags = 0x01 // SSH_FXF_READ
	r, err := s.memory.FileGet.Fileread(req)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	var content []byte
	if err == nil {
		content, err = io.ReadAll(io.NewSectionReader(r, 0, math.MaxInt64))
	}
	if err != nil {
		s.t.Errorf("testssh: read %q: %v", path, err) // also from other goroutines
	}
	return string(content), true
}

// Tree returns everything below a folder in memory by its path from there: the content of
// each file, and "" for each folder, whose path ends with /.
func (s *Server) Tree(folder string) map[string]string {
	s.t.Helper()
	tree := map[string]string{}
	list, err := s.memory.FileList.Filelist(sftp.NewRequest("List", folder))
	if err != nil {
		s.t.Errorf("testssh: list %q: %v", folder, err)
		return tree
	}
	for _, info := range list.(entries) {
		at := path.Join(folder, info.Name())
		if !info.IsDir() {
			tree[info.Name()], _ = s.ReadFile(at)
			continue
		}
		tree[info.Name()+"/"] = ""
		for below, content := range s.Tree(at) {
			tree[info.Name()+"/"+below] = content
		}
	}
	return tree
}

// Remove deletes a file in memory.
func (s *Server) Remove(path string) {
	s.t.Helper()
	if err := s.memory.FileCmd.Filecmd(sftp.NewRequest("Remove", path)); err != nil {
		s.t.Errorf("testssh: remove %q: %v", path, err)
	}
}

// Close stops the server and closes all connections. It can be called more than once.
func (s *Server) Close() {
	s.mu.Lock()
	isFirst := !s.closed
	s.closed = true
	for path, thawed := range s.frozen {
		close(thawed)
		delete(s.frozen, path)
	}
	s.mu.Unlock()
	if isFirst { // each call keeps a socket open, see CloseForGood
		CloseForGood(s.listener)
	}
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

var errRefused = errors.New("login refused")

// takesPassword asks a question, and takes the password as the answer.
func takesPassword(question, password string) func(ssh.ConnMetadata, ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
	return func(meta ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		answers, err := ask("", "", []string{question}, []bool{false})
		if err == nil && (meta.User() != User || len(answers) != 1 || answers[0] != password) {
			err = errRefused
		}
		return nil, err
	}
}

// sshConfig is called with the lock held.
func (s *Server) sshConfig() *ssh.ServerConfig {
	keys, allowed, right := s.keys, s.cfg.AuthorizedKey, s.password
	config := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if s.cfg.OnLogin != nil {
				s.cfg.OnLogin()
			}
			s.mu.Lock()
			if s.offered == nil {
				s.offered = map[string]int{}
			}
			s.offered[string(password)]++
			s.mu.Unlock()
			if meta.User() == User && string(password) == right {
				return nil, nil
			}
			return nil, errRefused
		},
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if meta.User() == User && allowed != nil && bytes.Equal(key.Marshal(), allowed.Marshal()) {
				if s.cfg.AsksMore != "" {
					return nil, &ssh.PartialSuccessError{Next: ssh.ServerAuthCallbacks{KeyboardInteractiveCallback: takesPassword(s.cfg.AsksMore, right)}}
				}
				return nil, nil
			}
			return nil, errRefused
		},
		AuthLogCallback: func(_ ssh.ConnMetadata, method string, err error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.logins++
			if keys == s.keys {
				s.newKeys++
			}
			switch {
			case err == nil, errors.As(err, new(*ssh.PartialSuccessError)):
			case method == "password":
				s.wrong++
			case method == "publickey":
				s.refusedKeys++
			}
		},
	}
	if s.cfg.Asks != "" {
		config.PasswordCallback = nil
		config.KeyboardInteractiveCallback = takesPassword(s.cfg.Asks, right)
	}
	if s.cfg.Interview != nil {
		s.setInterview(config)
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
	s.mu.Lock()
	s.signIns++
	s.mu.Unlock()
	s.wg.Go(func() { ssh.DiscardRequests(requests) })
	for newChannel := range channels {
		if newChannel.ChannelType() == "direct-tcpip" && s.cfg.Forward != nil {
			s.wg.Go(func() { s.forward(c, newChannel) })
			continue
		}
		if newChannel.ChannelType() != "session" || s.cfg.OnlyForwards {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		if !s.mayBegin(c) {
			_ = newChannel.Reject(ssh.ConnectionFailed, "open failed")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() {
			defer s.ends(c)
			s.session(channel, requests)
		})
	}
}

// forward connects a client to another server.
func (s *Server) forward(c *conn, asked ssh.NewChannel) {
	var to struct { // RFC 4254, section 7.2
		Host       string
		Port       uint32
		Origin     string
		OriginPort uint32
	}
	err := ssh.Unmarshal(asked.ExtraData(), &to)
	address := net.JoinHostPort(to.Host, strconv.Itoa(int(to.Port)))
	if err == nil {
		address, err = s.cfg.Forward(address)
	}
	if errors.Is(err, ErrForbidden) {
		_ = asked.Reject(ssh.Prohibited, err.Error())
		return
	}
	var far net.Conn
	if err == nil {
		far, err = net.Dial("tcp", address)
	}
	if err != nil {
		_ = asked.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer func() { _ = far.Close() }()
	channel, requests, err := asked.Accept()
	if err != nil {
		return
	}
	defer func() { _ = channel.Close() }()
	s.wg.Go(func() { ssh.DiscardRequests(requests) })
	s.wg.Go(func() {
		_, _ = io.Copy(far, channel)
		_ = far.(*net.TCPConn).CloseWrite()
	})
	ended := make(chan struct{})
	defer close(ended)
	s.wg.Go(func() {
		select {
		case <-c.done:
			_ = far.Close()
		case <-ended:
		}
	})
	_, _ = io.Copy(channel, far)
}

func (s *Server) session(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer func() { _ = channel.Close() }()
	for req := range requests {
		switch {
		case req.Type == "subsystem" && bytes.HasSuffix(req.Payload, []byte("sftp")):
			if s.cfg.EndsSession != nil && s.cfg.EndsSession() {
				return
			}
			_ = req.Reply(true, nil)
			s.wg.Go(func() { ssh.DiscardRequests(requests) })
			s.mu.Lock()
			s.sessions[channel] = true
			s.mu.Unlock()
			s.serveSFTP(channel)
			s.mu.Lock()
			delete(s.sessions, channel)
			s.mu.Unlock()
			return
		case req.Type == "exec":
			_ = req.Reply(true, nil)
			status := struct{ Status uint32 }{127} // an unknown command
			var command struct{ Text string }
			if ssh.Unmarshal(req.Payload, &command) == nil {
				if answer, ok := s.run(command.Text); ok {
					_, _ = io.WriteString(channel, answer+"\n")
					status.Status = 0
				}
			}
			_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(status))
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

// run answers a command as a Unix shell would. rclone runs a harmless one to find out the
// type of the shell, and the others to see whether they work and to use them.
func (s *Server) run(command string) (answer string, ok bool) {
	if strings.Contains(command, "%ComSpec%") {
		return "%ComSpec%", true
	}
	program, path, _ := strings.Cut(command, " ")
	sums := map[string]hash.Hash{"md5sum": md5.New(), "sha1sum": sha1.New()}
	sum := sums[program]
	if !s.cfg.HasSums || sum == nil {
		return "", false
	}
	if path != "" { // else the input, which is empty
		path = strings.NewReplacer("\\", "", "'", "").Replace(path)
		content, ok := s.ReadFile(path)
		if !ok {
			return "", false
		}
		_, _ = io.WriteString(sum, content)
	}
	return hex.EncodeToString(sum.Sum(nil)) + "  " + path, true
}

// OpenSSH returns the SFTP server of OpenSSH, or skips the test if this computer has none.
func OpenSSH(t testing.TB) string {
	t.Helper()
	for _, path := range []string{
		"/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server",
		"/usr/lib/ssh/sftp-server", "/usr/libexec/sftp-server",
	} {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	t.Skip("OpenSSH is not installed")
	return ""
}

// runProgram lets Program serve one client. It ends with the connection.
func (s *Server) runProgram(channel ssh.Channel) {
	c := exec.Command(s.cfg.Program)
	c.Dir = s.cfg.Dir
	InheritNothing(c)
	in, err := c.StdinPipe()
	if err != nil {
		s.t.Errorf("testssh: %v", err)
		return
	}
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		s.t.Errorf("testssh: %v", err)
		return
	}
	var mu sync.Mutex
	// The ids of requests without an answer: of renames, and of those whose answer gets lost.
	renames, mute := make(map[[4]byte]bool), make(map[[4]byte]bool)
	kinds := make(map[[4]byte]byte)
	var fate Fate
	var last []byte // the request that has met its fate
	var to io.Writer = in
	if s.cfg.Replaces {
		to = replacing{in}
	}
	read := make(chan struct{})
	s.wg.Go(func() {
		defer close(read)
		_ = copyPackets(to, channel, func(packet []byte) bool {
			if len(packet) < 9 {
				return true
			}
			if s.cfg.OnRequest != nil {
				fate = s.cfg.OnRequest(packet)
			}
			if fate.Late != nil || fate.Lost {
				last = packet
				_ = channel.Close()
				return false
			}
			mu.Lock()
			defer mu.Unlock()
			id := [4]byte(packet[5:9])
			mute[id] = fate.Mute
			const rename, extended = 18, 200 // SSH_FXP_RENAME, SSH_FXP_EXTENDED
			kind := packet[4]
			kinds[id] = kind
			renames[id] = kind == rename || kind == extended && bytes.Contains(packet, []byte("posix-rename"))
			return true
		})
	})
	var back io.Writer = channel
	if s.cfg.OnAnswer != nil {
		back = changing{channel, func(packet []byte) []byte {
			if len(packet) < 9 {
				return packet
			}
			mu.Lock()
			kind := kinds[[4]byte(packet[5:9])]
			mu.Unlock()
			return s.cfg.OnAnswer(kind, packet)
		}}
	}
	answers := make(chan struct{})
	s.wg.Go(func() {
		defer close(answers)
		_ = copyPackets(back, out, func(packet []byte) bool {
			if len(packet) < 9 {
				return true
			}
			id := [4]byte(packet[5:9])
			mu.Lock()
			isRename, isMute := renames[id], mute[id]
			mu.Unlock()
			return !isMute && (!isRename || s.cfg.OnRename == nil || s.cfg.OnRename())
		})
		_ = channel.Close()
	})
	<-read
	if fate.Late != nil {
		<-fate.Late
		_, _ = to.Write(last)
	}
	_ = in.Close()
	<-answers
	_, _ = io.Copy(io.Discard, out)
	_ = c.Wait()
	if fate.Late != nil {
		fate.Done()
	}
}

// replacing makes the other kind of rename out of a plain one.
type replacing struct{ io.Writer }

func (r replacing) Write(packet []byte) (int, error) {
	const rename, extended, name = 18, 200, "posix-rename@openssh.com"
	if len(packet) < 9 || packet[4] != rename {
		return r.Writer.Write(packet)
	}
	other := binary.BigEndian.AppendUint32(nil, uint32(len(packet)-4+4+len(name)))
	other = append(append(other, extended), packet[5:9]...)
	other = append(binary.BigEndian.AppendUint32(other, uint32(len(name))), name...)
	if _, err := r.Writer.Write(append(other, packet[9:]...)); err != nil {
		return 0, err
	}
	return len(packet), nil
}

// changing hands on what change makes of each packet.
type changing struct {
	io.Writer
	change func(packet []byte) []byte
}

func (c changing) Write(packet []byte) (int, error) {
	if _, err := c.Writer.Write(c.change(packet)); err != nil {
		return 0, err
	}
	return len(packet), nil
}

// copyPackets hands SFTP packets on until one side ends or pass says no. Each begins with four bytes
// for the length of the rest, one for the kind, and mostly four for an id.
func copyPackets(to io.Writer, from io.Reader, pass func(packet []byte) bool) error {
	for {
		packet := make([]byte, 4)
		if _, err := io.ReadFull(from, packet); err != nil {
			return err
		}
		packet = append(packet, make([]byte, binary.BigEndian.Uint32(packet))...)
		if _, err := io.ReadFull(from, packet[4:]); err != nil {
			return err
		}
		if len(packet) > 4 && !pass(packet) {
			return nil
		}
		if _, err := to.Write(packet); err != nil {
			return err
		}
	}
}

func (s *Server) serveSFTP(channel ssh.Channel) {
	if s.cfg.Program != "" {
		s.runProgram(channel)
		return
	}
	if s.cfg.Dir == "" || s.cfg.Links != NoHabit {
		_ = sftp.NewRequestServer(channel, s.files).Serve()
		return
	}
	server, err := sftp.NewServer(channel, sftp.WithServerWorkingDirectory(s.cfg.Dir))
	if err == nil {
		_ = server.Serve()
	}
}

// steadyMemory is sftp.InMemHandler without two flaws: that one reads the names of files for a list while a
// rename may change them, and forgets the times and the permissions that a client gives to a file.
func steadyMemory(ignoresTimes bool) sftp.Handlers {
	h := sftp.InMemHandler()
	m := &memory{Handlers: h, ignoresTimes: ignoresTimes, given: map[os.FileInfo]attributes{}}
	return sftp.Handlers{FileGet: h.FileGet, FilePut: m, FileCmd: m, FileList: m}
}

type memory struct {
	sftp.Handlers
	ignoresTimes bool
	names        sync.RWMutex

	mu sync.Mutex
	// given has what the files show in place of what the handler says. A file keeps its FileInfo when it
	// gets another name.
	given map[os.FileInfo]attributes
}

type attributes struct {
	time time.Time   // zero if nobody has set one
	mode os.FileMode // the same
}

func (m *memory) Filecmd(r *sftp.Request) error {
	m.names.Lock()
	defer m.names.Unlock()
	if err := m.FileCmd.Filecmd(r); err != nil || r.Method != "Setstat" {
		return err
	}
	file, flags, set := m.find(r.Filepath), r.AttrFlags(), r.Attributes()
	m.change(file, func(a *attributes) {
		if flags.Acmodtime && !m.ignoresTimes {
			a.time = set.ModTime()
		}
		if flags.Permissions {
			a.mode = file.Mode().Type() | set.FileMode().Perm()
		}
	})
	return nil
}

// PosixRename replaces the target, other than the Rename of Filecmd.
func (m *memory) PosixRename(r *sftp.Request) error {
	m.names.Lock()
	defer m.names.Unlock()
	return m.FileCmd.(sftp.PosixRenameFileCmder).PosixRename(r)
}

// find returns the file or folder that a path leads to, or nil.
func (m *memory) find(path string) os.FileInfo {
	list, err := m.FileList.Filelist(sftp.NewRequest("Stat", path))
	found := make([]os.FileInfo, 1)
	if err != nil {
		return nil
	}
	_, _ = list.ListAt(found, 0)
	return found[0]
}

func (m *memory) change(file os.FileInfo, fn func(a *attributes)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.given[file]
	fn(&a)
	m.given[file] = a
}

// Filewrite gives a file the time of each write, as a disk does.
func (m *memory) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	m.names.Lock()
	defer m.names.Unlock()
	to, err := m.FilePut.Filewrite(r)
	if err != nil {
		return nil, err
	}
	file := m.find(r.Filepath)
	touch := func() { m.change(file, func(a *attributes) { a.time = time.Now() }) }
	touch()
	return writerAt{nil, func(p []byte, offset int64) (int, error) {
		defer touch()
		return to.WriteAt(p, offset)
	}}, nil
}

func (m *memory) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	m.names.RLock()
	defer m.names.RUnlock()
	return m.snapshot(m.FileList.Filelist(r))
}

func (m *memory) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	m.names.RLock()
	defer m.names.RUnlock()
	return m.snapshot(m.FileList.(sftp.LstatFileLister).Lstat(r))
}

// entries is a list that does not change any more.
type entries []os.FileInfo

type entry struct {
	os.FileInfo
	name string
}

func (e entry) Name() string { return e.name }

// changed is a file with the attributes that a client has given to it.
type changed struct {
	os.FileInfo
	given attributes
}

func (c changed) ModTime() time.Time {
	if c.given.time.IsZero() {
		return c.FileInfo.ModTime()
	}
	return c.given.time
}

func (c changed) Mode() os.FileMode {
	if c.given.mode == 0 {
		return c.FileInfo.Mode()
	}
	return c.given.mode
}

func (m *memory) snapshot(list sftp.ListerAt, err error) (sftp.ListerAt, error) {
	if err != nil {
		return nil, err
	}
	var all entries
	for part := make([]os.FileInfo, 100); ; {
		n, err := list.ListAt(part, int64(len(all)))
		m.mu.Lock()
		for _, info := range part[:n] {
			all = append(all, entry{changed{info, m.given[info]}, info.Name()})
		}
		m.mu.Unlock()
		if errors.Is(err, io.EOF) {
			return all, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (e entries) ListAt(to []os.FileInfo, offset int64) (int, error) {
	n := copy(to, e[min(offset, int64(len(e))):])
	if n < len(to) {
		return n, io.EOF
	}
	return n, nil
}

// watchedLister runs a function before it lists a folder or describes something.
type watchedLister struct {
	sftp.FileLister
	onList, onStat func(path string)
}

func (l watchedLister) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	if r.Method == "List" && l.onList != nil {
		l.onList(r.Filepath)
	}
	if r.Method == "Stat" && l.onStat != nil {
		l.onStat(r.Filepath)
	}
	return l.FileLister.Filelist(r)
}

func (l watchedLister) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	if l.onStat != nil {
		l.onStat(r.Filepath)
	}
	return l.FileLister.(sftp.LstatFileLister).Lstat(r)
}

type watchedReader struct {
	sftp.FileReader
	onRead func(path string, offset int64) error
}

func (w watchedReader) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	file, err := w.FileReader.Fileread(r)
	if err != nil {
		return nil, err
	}
	return readerAt{file, func(p []byte, offset int64) (int, error) {
		if err := w.onRead(r.Filepath, offset); err != nil {
			return 0, err
		}
		return file.ReadAt(p, offset)
	}}, nil
}

type watchedWriter struct {
	sftp.FileWriter
	onWrite func(path string, offset int64, data []byte) error
}

func (w watchedWriter) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	file, err := w.FileWriter.Filewrite(r)
	if err != nil {
		return nil, err
	}
	return writerAt{file, func(p []byte, offset int64) (int, error) {
		if err := w.onWrite(r.Filepath, offset, p); err != nil {
			return 0, err
		}
		return file.WriteAt(p, offset)
	}}, nil
}

// readerAt and writerAt are files with something in front of each request. Whoever closes one closes the file: as long as that is open, Windows
// does not let the test delete it.
type (
	readerAt struct {
		file io.ReaderAt
		read func(p []byte, offset int64) (int, error)
	}
	writerAt struct {
		file  io.WriterAt
		write func(p []byte, offset int64) (int, error)
	}
)

func (f readerAt) ReadAt(p []byte, offset int64) (int, error)  { return f.read(p, offset) }
func (f writerAt) WriteAt(p []byte, offset int64) (int, error) { return f.write(p, offset) }
func (f readerAt) Close() error                                { return closeFile(f.file) }
func (f writerAt) Close() error                                { return closeFile(f.file) }

func closeFile(file any) error {
	if c, ok := file.(io.Closer); ok { // those in memory have nothing to close
		return c.Close()
	}
	return nil
}

type watchedCommander struct {
	sftp.FileCmder
	onCommand func(method, path, target string, do func() error) error
}

func (w watchedCommander) Filecmd(r *sftp.Request) error {
	return w.onCommand(r.Method, r.Filepath, r.Target, func() error { return w.FileCmder.Filecmd(r) })
}

// PosixRename replaces the target, other than the Rename of Filecmd.
func (w watchedCommander) PosixRename(r *sftp.Request) error {
	return w.onCommand(r.Method, r.Filepath, r.Target, func() error {
		return w.FileCmder.(sftp.PosixRenameFileCmder).PosixRename(r)
	})
}

// StatVFS asks the files for their disk, if they have one.
func (w watchedCommander) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	if files, ok := w.FileCmder.(sftp.StatVFSFileCmder); ok {
		return files.StatVFS(r)
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

// conn is a connection that stops moving data while the server is frozen.
type conn struct {
	net.Conn
	server   *Server
	stalled  bool // guarded by server.mu
	once     sync.Once
	done     chan struct{}
	sessions int // that are open; guarded by Server.mu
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
