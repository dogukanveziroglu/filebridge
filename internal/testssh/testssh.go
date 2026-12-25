// Package testssh is an SSH server with the SFTP subsystem for tests. It listens on
// 127.0.0.1 only, and it can misbehave on purpose: change its host key, freeze, stay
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
	"math"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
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
	// OnRename runs when Program has renamed something, or refused to, and before the client gets
	// to know. If it returns false, the client gets no answer, and the connection ends.
	OnRename func() bool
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
}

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
	thawed   chan struct{} // open while the server is frozen, else nil
	silence  int           // how many new connections to ignore
	accepted int
	logins   int
	keys     int // how often SetHostKeys was called
	newKeys  int // the logins since then, on connections with these keys
	wrong    int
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
		memory:   steadyMemory(),
		hostKeys: cfg.HostKeys,
		conns:    make(map[*conn]bool),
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

// LoginAttemptsWithNewKeys returns how many of them have arrived on connections that have seen the keys of
// the last SetHostKeys. One with the old keys can still be at its login then.
func (s *Server) LoginAttemptsWithNewKeys() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newKeys
}

// WrongPasswords returns how many of the login requests had a wrong password. Some servers lock an
// account after a few of them.
func (s *Server) WrongPasswords() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wrong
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
	errRefused, keys := errors.New("login refused"), s.keys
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
		AuthLogCallback: func(_ ssh.ConnMetadata, method string, err error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.logins++
			if keys == s.keys {
				s.newKeys++
			}
			if method == "password" && err != nil {
				s.wrong++
			}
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
	renames := make(map[[4]byte]bool) // the ids of those without an answer
	s.wg.Go(func() {
		defer func() { _ = in.Close() }()
		_ = copyPackets(in, channel, func(packet []byte) bool {
			const rename, extended = 18, 200 // SSH_FXP_RENAME, SSH_FXP_EXTENDED
			if kind := packet[4]; len(packet) >= 9 && (kind == rename || kind == extended && bytes.Contains(packet, []byte("posix-rename"))) {
				mu.Lock()
				defer mu.Unlock()
				renames[[4]byte(packet[5:9])] = true
			}
			return true
		})
	})
	_ = copyPackets(channel, out, func(packet []byte) bool {
		if len(packet) < 9 || s.cfg.OnRename == nil {
			return true
		}
		id := [4]byte(packet[5:9])
		mu.Lock()
		isRename := renames[id]
		delete(renames, id)
		mu.Unlock()
		return !isRename || s.cfg.OnRename()
	})
	_ = channel.Close()
	_, _ = io.Copy(io.Discard, out)
	_ = c.Wait()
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

// steadyMemory is sftp.InMemHandler without a flaw: that one reads the names of files for a
// list while a rename may change them.
func steadyMemory() sftp.Handlers {
	h, names := sftp.InMemHandler(), &sync.RWMutex{}
	h.FileCmd, h.FileList = steadyCommander{h.FileCmd, names}, steadyLister{h.FileList, names}
	return h
}

type steadyCommander struct {
	sftp.FileCmder
	names *sync.RWMutex
}

func (c steadyCommander) Filecmd(r *sftp.Request) error {
	c.names.Lock()
	defer c.names.Unlock()
	return c.FileCmder.Filecmd(r)
}

func (c steadyCommander) PosixRename(r *sftp.Request) error {
	c.names.Lock()
	defer c.names.Unlock()
	return c.FileCmder.(sftp.PosixRenameFileCmder).PosixRename(r)
}

type steadyLister struct {
	sftp.FileLister
	names *sync.RWMutex
}

func (l steadyLister) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	l.names.RLock()
	defer l.names.RUnlock()
	return snapshot(l.FileLister.Filelist(r))
}

func (l steadyLister) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	l.names.RLock()
	defer l.names.RUnlock()
	return snapshot(l.FileLister.(sftp.LstatFileLister).Lstat(r))
}

// entries is a list that does not change any more.
type entries []os.FileInfo

type entry struct {
	os.FileInfo
	name string
}

func (e entry) Name() string { return e.name }

func snapshot(list sftp.ListerAt, err error) (sftp.ListerAt, error) {
	if err != nil {
		return nil, err
	}
	var all entries
	for part := make([]os.FileInfo, 100); ; {
		n, err := list.ListAt(part, int64(len(all)))
		for _, info := range part[:n] {
			all = append(all, entry{info, info.Name()})
		}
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
	return readerAt(func(p []byte, offset int64) (int, error) {
		if err := w.onRead(r.Filepath, offset); err != nil {
			return 0, err
		}
		return file.ReadAt(p, offset)
	}), nil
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
	return writerAt(func(p []byte, offset int64) (int, error) {
		if err := w.onWrite(r.Filepath, offset, p); err != nil {
			return 0, err
		}
		return file.WriteAt(p, offset)
	}), nil
}

type (
	readerAt func(p []byte, offset int64) (int, error)
	writerAt func(p []byte, offset int64) (int, error)
)

func (f readerAt) ReadAt(p []byte, offset int64) (int, error)  { return f(p, offset) }
func (f writerAt) WriteAt(p []byte, offset int64) (int, error) { return f(p, offset) }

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
