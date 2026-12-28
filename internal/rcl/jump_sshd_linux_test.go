package rcl

import (
	"context"
	"encoding/base64"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/object"
	"golang.org/x/crypto/ssh"
)

// This file has the tests with the server of OpenSSH, which is what nearly everybody has on the way. It runs as the user of the
// tests, and lets only that user in, with a key.

type sshd struct {
	address string
	options map[string]string // of a connection to it
	key     ssh.PublicKey
	process *os.Process
}

// startSSHD starts a server with more lines in its configuration. path is the way to it, from the outside in, and jump the
// connection that leads there.
func startSSHD(t *testing.T, s *fakeStore, id, typ, jump string, path []*sshd, lines ...string) *sshd {
	t.Helper()
	program := "/usr/sbin/sshd"
	if _, err := os.Stat(program); err != nil {
		t.Skip("the server of OpenSSH is not installed")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	host, client := newUserKey(t), newUserKey(t)
	hostKey, clientKey := host.file(t, ""), client.file(t, "")
	server := &sshd{address: testssh.Port(t), key: host.signer.PublicKey()}
	_, port, _ := net.SplitHostPort(server.address)
	server.options = map[string]string{"host": "127.0.0.1", "port": port, "user": me.Username, "key_file": clientKey}
	config := filepath.Join(dir, "config")
	lines = append(lines, // the first value counts
		"ListenAddress "+server.address, "HostKey "+hostKey, "AuthorizedKeysFile "+clientKey+".pub", "StrictModes no", "UsePAM no", "PidFile none",
		"PasswordAuthentication no", "KbdInteractiveAuthentication no", "PermitUserRC no", "Subsystem sftp internal-sftp")
	if err := os.WriteFile(config, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(program, "-D", "-e", "-f", config)
	testssh.EndWithTests(c)
	c.Stderr = t.Output()
	c.WaitDelay = time.Second // its children have the output too
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	server.process = c.Process
	t.Cleanup(func() {
		server.signal(syscall.SIGKILL)
		_ = c.Process.Kill()
		_ = c.Wait()
	})
	eventually(t, "the server to listen", func() bool {
		conn, err := net.Dial("tcp", server.address)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	address := server.address
	for i := len(path) - 1; i >= 0; i-- {
		address += " via " + path[i].address
	}
	_ = s.Trust(store.TrustedKey{Address: address, Type: server.key.Type(), Key: base64.StdEncoding.EncodeToString(server.key.Marshal())})
	options := maps.Clone(server.options)
	if jump != "" {
		options[jumpOption] = jump
	}
	s.add(id, typ, options)
	return server
}

// signal sends a signal to all programs that serve a client of the server, and returns how many there are.
func (s *sshd) signal(signal syscall.Signal) (n int) {
	parents := map[int]int{}
	files, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, file := range files {
		stat, _ := os.ReadFile(file)
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(file)))
		_, rest, _ := strings.Cut(string(stat), ") ")
		if fields := strings.Fields(rest); len(fields) > 1 {
			parents[pid], _ = strconv.Atoi(fields[1])
		}
	}
	for pid := range parents {
		for at := parents[pid]; at > 1; at = parents[at] {
			if at == s.process.Pid {
				_ = syscall.Kill(pid, signal)
				n++
				break
			}
		}
	}
	return n
}

// One and two servers of OpenSSH on the way, the first one as companies set them up: without files, without a shell and without
// sessions.
func TestOpenSSHOnTheWay(t *testing.T) {
	r, s := testRuntime(t, nil)
	first := startSSHD(t, s, "c_first", onlyAWay, "", nil, "ForceCommand /bin/false", "MaxSessions 0")
	second := startSSHD(t, s, "c_second", "sftp", "c_first", []*sshd{first})
	target := startSSHD(t, s, "c_target", "sftp", "c_second", []*sshd{first, second})
	_ = target
	if err := openOnly(r, "c_first"); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	content := strings.Repeat("0123456789abcdef", 1<<16)
	if err := os.WriteFile(filepath.Join(folder, "there"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c_second", "c_target"} {
		c, _ := s.Connection(id)
		c.Root = folder
		_ = s.Add(c)
		if names, err := listNames(t, r, id); err != nil || names != "there" {
			t.Errorf("%s: names %q, error %v", id, names, err)
		}
		if got, err := readAll(r, id, "there", nil); err != nil || got != content {
			t.Errorf("%s: read %d bytes, error %v", id, len(got), err)
		}
	}
	// This one has to be found out from what the server says.
	startSSHD(t, s, "c_closed", onlyAWay, "", nil, "AllowTcpForwarding no")
	c, _ := s.Connection("c_target")
	c.ID, c.Options[jumpOption] = "c_behind", "c_closed"
	_ = s.Add(c)
	_, err := listNames(t, r, "c_behind")
	if e := wantCode(t, err, wire.CodeRemoteDenied); e.Details == nil || e.Details.Connection != "c_closed" {
		t.Errorf("%v names no server: %+v", err, e.Details)
	}
	startSSHD(t, s, "c_locked", onlyAWay, "", nil, "AllowUsers nobody-of-that-name")
	c.Options[jumpOption] = "c_locked"
	c.ID = "c_behind_locked"
	_ = s.Add(c)
	_, err = listNames(t, r, "c_behind_locked")
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); e.Details == nil || e.Details.Connection != "c_locked" {
		t.Errorf("%v names no server: %+v", err, e.Details)
	}
}

// Those who only want to lead to others switch files off in several ways, and each ends the session otherwise. The error says that
// the sign-in has worked, and what is behind the server can be reached.
func TestOpenSSHWithoutFiles(t *testing.T) {
	for name, lines := range map[string][]string{
		"no-sessions": {"ForceCommand /bin/false", "MaxSessions 0"},
		"no-command":  {"ForceCommand /bin/false"},
		"a-sentence":  {"ForceCommand /bin/echo This account can only be used for ProxyJump"},
	} {
		t.Run(name, func(t *testing.T) {
			r, s := testRuntime(t, nil)
			first := startSSHD(t, s, "c_first", "sftp", "", nil, lines...)
			startSSHD(t, s, "c_target", "sftp", "c_first", []*sshd{first}, "ForceCommand internal-sftp -d "+t.TempDir())
			_, err := listNames(t, r, "c_first")
			if e := wantCode(t, err, wire.CodeRemoteError); !strings.HasPrefix(e.Message, "the sign-in has worked, but this server gives no files over SFTP; if it only leads to other servers, that still works") {
				t.Errorf("the message is %q", e.Message)
			}
			if _, err := listNames(t, r, "c_target"); err != nil {
				t.Errorf("behind it: %v", err)
			}
		})
	}
}

// untilRcloneEnds is a time limit for copies over a server that freezes. If nobody finds that out, it ends them, and that has another code
// than a lost connection. rclone ends them after 5 minutes, and that has the same one.
const untilRcloneEnds = 4 * time.Minute

// The end of a server on the way is a lost connection for a copy. The next one works, also if the server has only frozen.
func TestOpenSSHEndsOnTheWay(t *testing.T) {
	for _, one := range []struct {
		name   string
		signal syscall.Signal
	}{{"killed", syscall.SIGKILL}, {"frozen", syscall.SIGSTOP}} {
		t.Run(one.name, func(t *testing.T) {
			isFrozen, list := one.signal == syscall.SIGSTOP, listNames
			r, s := testRuntime(t, func(l *limits) {
				l.transfer = untilRcloneEnds
				if isFrozen { // a killed one ends its connections
					l.ways.Alive, list = 500*time.Millisecond, listAgain
				}
			})
			first := startSSHD(t, s, "c_first", onlyAWay, "", nil)
			startSSHD(t, s, "c_target", "sftp", "c_first", []*sshd{first})
			folder := t.TempDir()
			// More than the buffers on the way can hold.
			if err := os.WriteFile(filepath.Join(folder, "big"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(filepath.Join(folder, "big"), 256<<20); err != nil {
				t.Fatal(err)
			}
			c, _ := s.Connection("c_target")
			c.Root = folder
			_ = s.Add(c)
			var err error
			for hasEnded := false; !hasEnded; {
				_, err = readAll(r, "c_target", "big", func() { hasEnded = first.signal(one.signal) > 0 })
				if !hasEnded && (!isFrozen || wire.CodeOf(err) != wire.CodeRemoteUnreachable) { // or the computer is slow, see listAgain
					t.Fatalf("nobody has ended the way, and the copy says %v", err)
				}
			}
			if wire.CodeOf(err) != wire.CodeRemoteUnreachable {
				t.Errorf("the end of the way is %v", err)
			}
			if names, err := list(t, r, "c_target"); err != nil || names != "big" {
				t.Errorf("the next use: names %q, error %v", names, err)
			}
		})
	}
}

// narrowLine leads to an address, and holds little of what goes there: on one computer, the usual buffers would take all that a server
// on the way can still have for a frozen one. After freeze, nothing goes over the connections of that moment any more, and none ends.
func narrowLine(t *testing.T, to string) (address string, freeze func()) {
	t.Helper()
	config := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) (err error) {
		_ = c.Control(func(fd uintptr) { err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 16<<10) })
		return err
	}}
	l, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var count, frozen atomic.Int32
	pass := func(number int32, to, from net.Conn) {
		defer to.Close()
		part := make([]byte, 4<<10)
		for {
			n, err := from.Read(part)
			if number <= frozen.Load() {
				<-t.Context().Done()
				return
			}
			if _, writeErr := to.Write(part[:n]); err != nil || writeErr != nil {
				return
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", to)
			if err != nil {
				_ = c.Close()
				continue
			}
			number := count.Add(1)
			go pass(number, far, c)
			go pass(number, c, far)
		}
	}()
	return l.Addr().String(), func() { frozen.Store(count.Load()) }
}

// The second of two servers on the way freezes in the middle of uploads. The first one still holds data for it, and OpenSSH does
// not end a connection before it has got rid of that. The uploads end all the same, and not with the time limit of the engine.
func TestOpenSSHFreezesBehindAnother(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.transfer, l.ways.Alive = untilRcloneEnds, 500*time.Millisecond })
	first := startSSHD(t, s, "c_first", onlyAWay, "", nil)
	second := startSSHD(t, s, "c_second", onlyAWay, "c_first", []*sshd{first})
	line, freeze := narrowLine(t, second.address)
	key, _, _ := s.TrustedKey(second.address + " via " + first.address)
	key.Address = line + " via " + first.address
	_ = s.Trust(key)
	_, port, _ := net.SplitHostPort(line)
	_ = s.SetOption("c_second", "port", port)
	second.address = line
	startSSHD(t, s, "c_target", "sftp", "c_second", []*sshd{first, second}, "ForceCommand internal-sftp -d "+t.TempDir())
	// Together, the uploads have more on their way than the first server can give to the system.
	const uploads, size = 6, 32 << 20
	ended := make(chan error, uploads)
	var halfway sync.WaitGroup
	halfway.Add(uploads)
	once := sync.OnceFunc(freeze)
	upload := func(name string) (err error) {
		var isHalfway atomic.Bool
		middle := readerFunc(func([]byte) (int, error) {
			isHalfway.Store(true)
			halfway.Done()
			halfway.Wait()
			once()
			return 0, io.EOF
		})
		for !isHalfway.Load() {
			err = r.Use(context.Background(), []string{"c_target"}, func(ctx context.Context, b []*Backend) error {
				content := io.MultiReader(io.LimitReader(zeros{}, size/2), middle, io.LimitReader(zeros{}, size/2))
				_, err := b[0].Fs.Put(ctx, content, object.NewStaticObjectInfo(name, time.Now(), size, true, nil, nil))
				return err
			})
			if wire.CodeOf(err) != wire.CodeRemoteUnreachable { // or the computer is slow, see listAgain
				break
			}
		}
		return err
	}
	for n := range uploads {
		go func() { ended <- upload("big" + strconv.Itoa(n)) }()
	}
	for range uploads {
		if err := <-ended; wire.CodeOf(err) != wire.CodeRemoteUnreachable {
			t.Errorf("the end of an upload is %v", err)
		}
	}
	if names, err := listAgain(t, r, "c_target"); err != nil {
		t.Errorf("the next use: names %q, error %v", names, err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
