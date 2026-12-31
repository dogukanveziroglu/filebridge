//go:build unix

package acceptance

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// diskServer is an SFTP server whose files are in a folder of the disk, so a test can look at them
// without asking the engine. Between the network and the program that has the files there is
// somebody who sees every change before it is done. He can do it later, lose the answer, or lose
// the request.
type diskServer struct {
	t        *testing.T
	root     string          // without links
	program  string          // the sftp-server of OpenSSH, or "" for the one of github.com/pkg/sftp
	wrap     func(*exec.Cmd) // changes how the program is started; for a test to set before the first connection
	listener net.Listener
	config   *ssh.ServerConfig
	wg       sync.WaitGroup

	mu       sync.Mutex
	conns    map[net.Conn]bool
	away     bool
	onChange func(r request, do func()) bool
	refused  func(r request) bool
	keeps    func(second uint32) (uint32, bool)
	seen     []request
}

// request is one change that a client wants. The paths are relative to the root of the server, and tests get them as the user knows them.
type request struct {
	method string // Mkdir, Remove, Rmdir, Rename, or PosixRename, which replaces what has the name
	path   string
	target string // of a rename
}

func (r request) isRename() bool { return r.target != "" }

func startDiskServer(t *testing.T, root, program string) *diskServer {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	s := &diskServer{t: t, root: root, program: program, listener: listen(t), conns: map[net.Conn]bool{}}
	s.config = &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if meta.User() == testssh.User && string(password) == testssh.Password {
				return nil, nil
			}
			return nil, errors.New("login refused")
		},
	}
	s.config.AddHostKey(testssh.NewKey(t, ssh.KeyAlgoED25519))
	s.wg.Go(func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}
			s.wg.Go(func() { s.serve(conn) })
		}
	})
	t.Cleanup(func() {
		s.listener.Close()
		s.setAway(true)
		s.wg.Wait()
	})
	return s
}

// openSSH returns the path of the program that serves the files of most SFTP servers, or "".
func openSSH() string {
	for _, program := range []string{"/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server", "/usr/libexec/sftp-server", "/usr/lib/ssh/sftp-server"} {
		if info, err := os.Stat(program); err == nil && info.Mode().IsRegular() {
			return program
		}
	}
	return ""
}

func (s *diskServer) options() map[string]string {
	host, port, _ := net.SplitHostPort(s.listener.Addr().String())
	return map[string]string{"host": host, "port": port, "user": testssh.User, "pass": testssh.Password}
}

// setAway ends all connections and refuses new ones, until the server is back.
func (s *diskServer) setAway(away bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away = away
	for conn := range s.conns {
		if away {
			conn.Close()
		}
	}
}

// watch sets the function that is asked about every change. It calls do to have the change done,
// and can wait before and after that. If it returns true, the client gets the answer of the
// program, and the change is done if that has not happened yet. If it returns false, the connection
// breaks without an answer. The other requests of the connection go on meanwhile.
func (s *diskServer) watch(onChange func(r request, do func()) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = onChange
}

// refuse sets the function that says which changes nobody has the permission for. They are never done.
func (s *diskServer) refuse(refused func(r request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = refused
}

// keepTimes makes the server give a file another time than the one that a client has asked for, or, if
// the function returns false, none at all. The client gets the usual answer.
func (s *diskServer) keepTimes(keeps func(second uint32) (uint32, bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keeps = keeps
}

// renames returns the renames of one thing that have arrived so far.
func (s *diskServer) renames(from string) (all []request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.seen {
		if r.isRename() && r.path == from {
			all = append(all, r)
		}
	}
	return all
}

func (s *diskServer) serve(conn net.Conn) {
	defer conn.Close()
	s.mu.Lock()
	if s.away {
		s.mu.Unlock()
		return
	}
	s.conns[conn] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.conns, conn)
	}()
	_, channels, requests, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		return
	}
	s.wg.Go(func() { ssh.DiscardRequests(requests) })
	for offered := range channels {
		if offered.ChannelType() != "session" {
			offered.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		channel, requests, err := offered.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() { s.session(conn, channel, requests) })
	}
}

func (s *diskServer) session(conn net.Conn, channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()
	for r := range requests {
		switch {
		case r.Type == "subsystem" && bytes.HasSuffix(r.Payload, []byte("sftp")):
			r.Reply(true, nil)
			s.wg.Go(func() { ssh.DiscardRequests(requests) })
			s.relay(conn, channel)
			return
		case r.Type == "exec": // there is no shell, as on many servers for files
			r.Reply(true, nil)
			channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{127}))
			return
		default:
			r.Reply(false, nil)
		}
	}
}

// open starts the program that has the files. It ends when its input is closed.
func (s *diskServer) open() (in io.WriteCloser, out io.Reader, err error) {
	if s.program != "" {
		c := exec.Command(s.program, "-e", "-l", "QUIET", "-d", s.root)
		c.Env = []string{}
		testssh.InheritNothing(c)
		if s.wrap != nil {
			s.wrap(c)
		}
		if in, err = c.StdinPipe(); err != nil {
			return nil, nil, err
		}
		read, write := io.Pipe()
		c.Stdout = write
		if err := c.Start(); err != nil {
			return nil, nil, err
		}
		s.wg.Go(func() {
			c.Wait()
			write.Close()
		})
		return in, read, nil
	}
	input, in := io.Pipe()
	out, output := io.Pipe()
	server, err := sftp.NewServer(struct {
		io.Reader
		io.WriteCloser
	}{input, output}, sftp.WithServerWorkingDirectory(s.root))
	if err != nil {
		return nil, nil, err
	}
	s.wg.Go(func() {
		server.Serve()
		input.Close()
		output.Close()
	})
	return in, out, nil
}

// relay carries the packets between a client and the program.
func (s *diskServer) relay(conn net.Conn, client io.ReadWriter) {
	in, out, err := s.open()
	if err != nil {
		s.t.Errorf("the server has no files: %v", err)
		return
	}
	var mu sync.Mutex
	answers, ended := map[uint32]chan []byte{}, make(chan struct{}) // answers is guarded by mu
	// Each direction has a lock of its own, because a client that does not read must not stop the
	// program. An error shows when something is read.
	writer := func(to io.Writer) func(packet []byte) {
		var writing sync.Mutex
		return func(packet []byte) {
			writing.Lock()
			defer writing.Unlock()
			to.Write(packet)
		}
	}
	toProgram, toClient := writer(in), writer(client)
	s.wg.Go(func() {
		defer close(ended)
		for {
			packet, err := readPacket(out)
			if err != nil {
				return
			}
			mu.Lock()
			answer := answers[packetID(packet)]
			delete(answers, packetID(packet))
			mu.Unlock()
			if answer != nil && packet[4] == statusPacket {
				answer <- packet
				continue
			}
			toClient(packet)
		}
	})
	var changes sync.WaitGroup
	for {
		packet, err := readPacket(client)
		if err != nil {
			break
		}
		r, ok := s.change(packet)
		if !ok {
			s.mu.Lock()
			keeps := s.keeps
			s.mu.Unlock()
			if keeps != nil {
				packet = changeTimes(packet, keeps)
			}
			toProgram(packet)
			continue
		}
		known := s.known(r)
		s.mu.Lock()
		s.seen = append(s.seen, known)
		onChange := s.onChange
		refused := s.refused != nil && s.refused(known)
		s.mu.Unlock()
		if refused {
			toClient(permissionDenied(packet))
			continue
		}
		changes.Go(func() {
			var answer []byte
			do := sync.OnceFunc(func() {
				if answer = s.renameFile(packet, r); answer != nil {
					return
				}
				comes := make(chan []byte, 1)
				mu.Lock()
				answers[packetID(packet)] = comes
				mu.Unlock()
				toProgram(packet)
				select {
				case answer = <-comes:
				case <-ended:
				}
			})
			if onChange != nil && !onChange(known, do) {
				conn.Close()
				return
			}
			do()
			toClient(answer)
		})
	}
	// What has arrived is done, also if the client has gone.
	changes.Wait()
	in.Close()
	<-ended
}

// The packets of version 3 of the protocol: the length of the rest, the type and the id, 4, 1 and 4
// bytes, and then what belongs to the type.
const (
	removePacket   = 13
	mkdirPacket    = 14
	rmdirPacket    = 15
	renamePacket   = 18
	statusPacket   = 101
	extendedPacket = 200
)

func readPacket(r io.Reader) ([]byte, error) {
	packet := make([]byte, 4, 64)
	if _, err := io.ReadFull(r, packet); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(packet)
	if n < 5 || n > 1<<20 {
		return nil, errors.New("not a packet")
	}
	packet = append(packet, make([]byte, n)...)
	_, err := io.ReadFull(r, packet[4:])
	return packet, err
}

func packetID(packet []byte) uint32 { return binary.BigEndian.Uint32(packet[5:]) }

// renameFile does what OpenSSH does with a file (process_rename in sftp-server.c): it gets the new name first, and then
// loses the old one. The other program looks whether the new name is free and then renames, so what gets the name in
// between is lost. The answer is nil if the program has to do it.
func (s *diskServer) renameFile(packet []byte, r request) (answer []byte) {
	if s.program != "" || r.method != "Rename" {
		return nil
	}
	disk := func(at string) string {
		if filepath.IsAbs(at) {
			return at
		}
		return filepath.Join(s.root, at)
	}
	from, to := disk(r.path), disk(r.target)
	if info, err := os.Lstat(from); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	switch err := os.Link(from, to); {
	case errors.Is(err, os.ErrExist):
		return status(packet, 4, "failure")
	case err != nil:
		return nil
	}
	if os.Remove(from) != nil {
		os.Remove(to)
		return nil
	}
	return status(packet, 0, "")
}

// known returns a request with the names that the user knows, if they are encrypted here.
func (s *diskServer) known(r request) request {
	isFolder := r.method == "Mkdir" || r.method == "Rmdir"
	if r.isRename() {
		for _, at := range []string{r.path, r.target} { // the first one is not there any more if somebody asks again
			info, err := os.Lstat(filepath.Join(s.root, at))
			isFolder = isFolder || err == nil && info.IsDir()
		}
		r.target = shownOnServer(s.root, r.target, isFolder)
	}
	r.path = shownOnServer(s.root, r.path, isFolder)
	return r
}

// permissionDenied is the answer to a request that is refused.
func permissionDenied(request []byte) []byte { return status(request, 3, "permission denied") }

func status(request []byte, code uint32, text string) []byte {
	rest := append([]byte{statusPacket}, request[5:9]...)
	rest = binary.BigEndian.AppendUint32(rest, code)
	rest = append(binary.BigEndian.AppendUint32(rest, uint32(len(text))), text...)
	rest = binary.BigEndian.AppendUint32(rest, 0) // no language
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(rest))), rest...)
}

// change reads a request that changes something, other than writing to a file.
func (s *diskServer) change(packet []byte) (request, bool) {
	rest := packet[9:]
	text := func() string {
		if len(rest) < 4 {
			return ""
		}
		n := min(int(binary.BigEndian.Uint32(rest)), len(rest)-4)
		part := string(rest[4 : 4+n])
		rest = rest[4+n:]
		return part
	}
	place := func() string {
		at := path.Clean(text())
		if below, ok := strings.CutPrefix(at, s.root+"/"); ok {
			return below
		}
		return at
	}
	switch packet[4] {
	case removePacket:
		return request{method: "Remove", path: place()}, true
	case mkdirPacket:
		return request{method: "Mkdir", path: place()}, true
	case rmdirPacket:
		return request{method: "Rmdir", path: place()}, true
	case renamePacket:
		return request{method: "Rename", path: place(), target: place()}, true
	case extendedPacket:
		if text() == "posix-rename@openssh.com" {
			return request{method: "PosixRename", path: place(), target: place()}, true
		}
	}
	return request{}, false
}

// The server has to do what the tests about lost and late answers believe.
func TestDiskServer(t *testing.T) {
	t.Parallel()
	for _, program := range slices.Compact([]string{"", openSSH()}) {
		t.Run("program "+path.Base(program), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			s := startDiskServer(t, root, program)
			var hangUp func() error // ends the last connection
			dial := func() *sftp.Client {
				t.Helper()
				conn, err := ssh.Dial("tcp", s.listener.Addr().String(), &ssh.ClientConfig{
					User: testssh.User, Auth: []ssh.AuthMethod{ssh.Password(testssh.Password)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
				})
				if err != nil {
					t.Fatal(err)
				}
				client, err := sftp.NewClient(conn)
				if err != nil {
					t.Fatal(err)
				}
				hangUp = conn.Close
				t.Cleanup(func() { conn.Close() })
				return client
			}
			write := func(name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			has := func(name, content string) {
				t.Helper()
				if got := readFile(t, filepath.Join(root, name)); got != content {
					t.Errorf("%s has %q, want %q", name, got, content)
				}
			}
			client := dial()
			write("a", "one")
			write("b", "two")
			if err := client.Rename("a", "b"); err == nil {
				t.Error("a rename has replaced a file")
			}
			if err := errors.Join(client.Mkdir("sub"), client.Rename("a", "sub/a"), client.Mkdir("empty"), client.RemoveDirectory("empty")); err != nil {
				t.Error(err)
			}
			has("sub/a", "one")
			has("b", "two")
			want := []request{{"Rename", "a", "b"}, {"Mkdir", "sub", ""}, {"Rename", "a", "sub/a"}, {"Mkdir", "empty", ""}, {"Rmdir", "empty", ""}}
			if !slices.Equal(s.seen, want) {
				t.Errorf("the server has seen %q, want %q", s.seen, want)
			}

			// The answer is lost, but the change is done.
			s.watch(func(_ request, do func()) bool { do(); return false })
			if err := client.Rename("b", "c"); err == nil {
				t.Error("an answer that was lost has arrived")
			}
			has("c", "two")

			// Nobody has the permission. Everything else goes on.
			client = dial()
			s.watch(nil)
			s.refuse(func(r request) bool { return r.path == "c" })
			if err := client.Remove("c"); !errors.Is(err, os.ErrPermission) {
				t.Errorf("a request that was refused: %v", err)
			}
			if err := client.Remove("sub/a"); err != nil {
				t.Error(err)
			}
			has("c", "two")
			s.refuse(nil)

			// The request is lost.
			client = dial()
			s.watch(func(request, func()) bool { return false })
			if err := client.Rename("c", "d"); err == nil {
				t.Error("a request that was lost has an answer")
			}
			has("c", "two")

			// The change is done late, when the client has gone. Everything else goes on.
			client = dial()
			arrived, later, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			s.watch(func(_ request, do func()) bool {
				close(arrived)
				<-later
				do()
				close(done)
				return true
			})
			go client.Rename("c", "d")
			<-arrived
			if _, err := client.Stat("c"); err != nil {
				t.Errorf("while a rename waits: %v", err)
			}
			hangUp()
			close(later)
			<-done
			has("d", "two")

			s.watch(nil)
			s.setAway(true)
			if _, err := ssh.Dial("tcp", s.listener.Addr().String(), &ssh.ClientConfig{HostKeyCallback: ssh.InsecureIgnoreHostKey()}); err == nil {
				t.Error("a server that is away has answered")
			}
			s.setAway(false)
			if _, err := dial().Stat("d"); err != nil {
				t.Errorf("when the server is back: %v", err)
			}
		})
	}
}
