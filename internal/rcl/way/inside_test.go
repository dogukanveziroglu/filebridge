package way

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"github.com/pkg/sftp"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/proxy"
	"golang.org/x/crypto/ssh"
)

// inWay connects to a server through the connection of a way, as rclone does.
func inWay(w *Way) (*ssh.Client, error) {
	access, err := w.Inside()
	if err != nil {
		return nil, err
	}
	return inWayWith(w, access)
}

func inWayWith(w *Way, access Access) (*ssh.Client, error) {
	conn, err := proxy.SOCKS5Dial("tcp", w.Address, access.Proxy, nil)
	if err != nil {
		return nil, err
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(access.HostKey))
	if err != nil {
		return nil, err
	}
	c, channels, requests, err := ssh.NewClientConn(conn, w.Address, &ssh.ClientConfig{
		User: "anybody", Auth: []ssh.AuthMethod{ssh.Password(access.Password)}, HostKeyCallback: ssh.FixedHostKey(key),
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, channels, requests), nil
}

func filesInWay(t *testing.T, w *Way) *sftp.Client {
	t.Helper()
	c, err := inWay(w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	files, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// signedInWay returns a way for which somebody has given a code, to a server that allows only so many sessions at the same time.
func signedInWay(t *testing.T, sessions int, change func(*Limits)) (*Way, *testssh.Server) {
	t.Helper()
	codes := &testssh.Codes{}
	ws := newWays(t, change)
	server, over := start(t, "gate", nil, testssh.Config{Interview: codes.Interview, MaxSessions: sessions, HasSums: true})
	w := get(t, ws, over)
	signsInWith(t, w, codes)
	return w, server
}

// Many more users than the server allows sessions, each with files and commands. One that has nothing open gives its place away, and gets
// another one with its next request. Nobody notices, and the server sees one sign-in.
func TestMoreUsersThanSessions(t *testing.T) {
	for _, sessions := range []int{1, 3} {
		w, server := signedInWay(t, sessions, nil)
		server.WriteFile("/there", "content")
		var work sync.WaitGroup
		for n := range 8 {
			c, err := inWay(w)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			work.Go(func() {
				files, err := sftp.NewClient(c)
				if err != nil {
					t.Error(err)
					return
				}
				for round := range 6 {
					name := fmt.Sprintf("/of-%d-%d", n, round)
					f, err := files.Create(name)
					if err == nil {
						_, err = io.WriteString(f, name)
						err = errors.Join(err, f.Close())
					}
					if err == nil {
						err = files.Rename(name, name+"-done")
					}
					if _, statErr := files.Stat("/there"); err != nil || statErr != nil {
						t.Errorf("user %d, round %d: %v, %v", n, round, err, statErr)
						return
					}
				}
				session, err := c.NewSession()
				if err != nil {
					t.Errorf("a command of user %d: %v", n, err)
					return
				}
				if out, err := session.Output("md5sum /there"); err != nil || !strings.HasPrefix(string(out), "9a0364b9e99bb480dd25e1f0284c8555") {
					t.Errorf("a command of user %d: %q, %v", n, out, err)
				}
			})
		}
		work.Wait()
		for n := range 8 {
			for round := range 6 {
				name := fmt.Sprintf("/of-%d-%d", n, round)
				if content, _ := server.ReadFile(name + "-done"); content != name {
					t.Errorf("%s has %q", name, content)
				}
			}
		}
		if _, most, all := server.Sessions(); most > sessions || server.SignIns() != 1 || server.Connections() != 1 {
			t.Errorf("%d sessions at the same time, %d in all, %d sign-ins, %d connections", most, all, server.SignIns(), server.Connections())
		}
	}
}

// A command can be done before anybody has heard that it has begun. Its output counts all the same.
func TestQuickCommands(t *testing.T) {
	w, server := signedInWay(t, 0, nil)
	server.WriteFile("/there", "content")
	var work sync.WaitGroup
	for range 4 {
		c, err := inWay(w)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		work.Go(func() {
			for n := range 500 {
				session, err := c.NewSession()
				if err != nil {
					t.Error(err)
					return
				}
				if out, err := session.Output("md5sum /there"); err != nil || !strings.HasPrefix(string(out), "9a0364b9e99bb480dd25e1f0284c8555") {
					t.Errorf("command %d: %q, %v", n, out, err)
					return
				}
			}
		})
	}
	work.Wait()
}

// An open file and a folder that somebody reads keep their place. Whoever comes then waits until one of them is done, or hears that the server
// has no room.
func TestOpenFilesKeepTheirPlace(t *testing.T) {
	w, server := signedInWay(t, 1, func(l *Limits) { l.Channel = 300 * time.Millisecond })
	content := strings.Repeat("0123456789", 100_000)
	server.WriteFile("/long", content)
	first := filesInWay(t, w)
	f, err := first.Open("/long")
	if err != nil {
		t.Fatal(err)
	}
	half := make([]byte, len(content)/2)
	if _, err := io.ReadFull(f, half); err != nil {
		t.Fatal(err)
	}
	c, err := inWay(w)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = sftp.NewClient(c)
	if refused := (*ssh.OpenChannelError)(nil); !errors.As(err, &refused) || refused.Reason != ssh.ResourceShortage {
		t.Errorf("without room: %v", err)
	}
	rest, err := io.ReadAll(f)
	if err != nil || string(half)+string(rest) != content {
		t.Errorf("the file has %d bytes, want %d, %v", len(half)+len(rest), len(content), err)
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
	second, err := sftp.NewClient(c)
	if err != nil {
		t.Fatalf("with room again: %v", err)
	}
	if _, err := second.Stat("/long"); err != nil {
		t.Error(err)
	}
	if _, err := first.Stat("/long"); err != nil { // it has given its place away, and gets it back
		t.Error(err)
	}
}

// Many users over one session, and all of them get their turn: the one who has waited for the longest time is the next. Copies that open one file
// after the other do not keep everybody else out, and nobody loses the channel that has just been opened for a request.
func TestEverybodyGetsATurn(t *testing.T) {
	const limit = 5 * time.Second // for a turn, and each of them takes 20 ms here
	w, server := signedInWay(t, 1, func(l *Limits) { l.Channel = limit })
	server.WriteFile("/there", "content")
	isOver := make(chan bool)
	var copies, others sync.WaitGroup
	users := make([]*ssh.Client, 24)
	for n := range users {
		c, err := inWay(w)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		users[n] = c
	}
	for n, c := range users[:4] {
		copies.Go(func() {
			files, err := sftp.NewClient(c)
			for round := 0; err == nil; round++ {
				select {
				case <-isOver:
					return
				default:
				}
				var f *sftp.File
				if f, err = files.Create(fmt.Sprintf("/copy-%d", n)); err == nil {
					time.Sleep(20 * time.Millisecond)
					err = f.Close()
				}
			}
			t.Errorf("copy %d: %v", n, err)
		})
	}
	for n, c := range users[4:] {
		others.Go(func() {
			files, err := sftp.NewClient(c)
			for round := 0; err == nil && round < 10; round++ {
				_, err = files.Stat("/there")
			}
			if err != nil {
				t.Errorf("user %d beside the copies: %v", n, err)
			}
		})
	}
	stop := make(chan bool)
	go func() { // as if there were many more who need room
		defer close(stop)
		for {
			select {
			case <-isOver:
				return
			default:
				w.signedIn().makeRoom()
				time.Sleep(50 * time.Microsecond)
			}
		}
	}()
	others.Wait()
	close(isOver)
	copies.Wait()
	<-stop
	if _, most, _ := server.Sessions(); most != 1 || server.SignIns() != 1 {
		t.Errorf("%d sessions at the same time, %d sign-ins", most, server.SignIns())
	}
}

// rclone uses the connections of its pool in turn. With more of them than the server allows sessions, each request goes to one that has lost its
// place, and takes over a channel in which nothing is open. Otherwise the server would start a program for each request, and the line would be used
// four times as often. An open file keeps its channel, and each user gets the answers to its own requests.
func TestConnectionsInTurn(t *testing.T) {
	const sessions = 4
	w, server := signedInWay(t, sessions, nil)
	pool := make([]*sftp.Client, 9)
	for n := range pool {
		pool[n] = filesInWay(t, w)
		server.WriteFile(fmt.Sprint("/", n), strings.Repeat("x", n))
	}
	f, err := pool[0].Open("/8")
	if err != nil {
		t.Fatal(err)
	}
	_, _, before := server.Sessions()
	for n := range 20 * len(pool) {
		n %= len(pool)
		if info, err := pool[n].Stat(fmt.Sprint("/", n)); err != nil || info.Size() != int64(n) {
			t.Fatalf("user %d: %v, %v", n, info, err)
		}
	}
	if _, _, all := server.Sessions(); all > before+1 {
		t.Errorf("%d new sessions for %d requests one after the other", all-before, 20*len(pool))
	}
	if content, err := io.ReadAll(f); err != nil || len(content) != 8 {
		t.Errorf("the open file has %d bytes, %v", len(content), err)
	}
	var work sync.WaitGroup
	for n, files := range pool {
		work.Go(func() {
			for range 50 {
				if info, err := files.Stat(fmt.Sprint("/", n)); err != nil || info.Size() != int64(n) {
					t.Errorf("user %d beside the others: %v, %v", n, info, err)
					return
				}
			}
		})
	}
	work.Wait()
	for _, files := range pool {
		go func() { _ = files.Close() }()
	}
	waitFor(t, "the end of all that", func() bool {
		all := &w.signedIn().channels
		all.mu.Lock()
		defer all.mu.Unlock()
		open, _, _ := server.Sessions()
		return open == 0 && all.open == 0 && len(all.relays) == 0
	})
}

// Whoever closes a client of SFTP waits until the server has ended the channel. rclone does that after a minute without use, with the lock of its
// pool, so without an end nothing would work any more. One that has given its place away has no server that could end it.
func TestEndWithoutAPlace(t *testing.T) {
	w, server := signedInWay(t, 1, nil)
	server.WriteFile("/there", "content")
	first, second := filesInWay(t, w), filesInWay(t, w)
	if _, err := second.Stat("/there"); err != nil { // the first one has no place now
		t.Fatal(err)
	}
	closed := make(chan string, 2)
	for name, files := range map[string]*sftp.Client{"without": first, "with": second} {
		go func() { _ = files.Close(); closed <- name }()
	}
	for range 2 {
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			t.Fatal("a client waits for the end of its channel")
		}
	}
	waitFor(t, "the end of the sessions", func() bool { open, _, _ := server.Sessions(); return open == 0 })
}

// slowPipe gives an answer of the server in two parts, and says when the first one is there.
type slowPipe struct {
	io.Reader
	begun chan bool
	rest  chan bool
	n     int
}

func (p *slowPipe) Read(b []byte) (int, error) {
	if p.n++; p.n == 3 { // after the head of a packet
		p.begun <- true
		<-p.rest
	}
	return p.Reader.Read(b)
}

// An answer counts when all of it is there. Before that, the channel is not idle: the server sends nothing more when it is closed, and the rest
// of the answer would be missing for ever.
func TestAnswerInTwoParts(t *testing.T) {
	packet := []byte{0, 0, 0, 5, packetVersion, 0, 0, 0, 3}
	from := &slowPipe{Reader: bytes.NewReader(packet), begun: make(chan bool), rest: make(chan bool)}
	var to bytes.Buffer
	var passed atomic.Int32
	end := make(chan error, 1)
	go func() {
		end <- copyPackets(from, func(byte) io.Writer { return &to }, func(byte) { passed.Add(1) })
	}()
	<-from.begun
	if passed.Load() != 0 {
		t.Error("an answer counts before its end")
	}
	close(from.rest)
	if err := <-end; err != nil || passed.Load() != 1 || !bytes.Equal(to.Bytes(), packet) {
		t.Errorf("%v, %d packets, %v", err, passed.Load(), to.Bytes())
	}
	if err := copyPackets(bytes.NewReader(packet[:7]), func(byte) io.Writer { return io.Discard }, func(byte) { t.Error("half a packet counts") }); err == nil {
		t.Error("half a packet is no error")
	}
}

// serverOf is an SSH server with files that a test makes itself, for what no server should do. files gets each channel for them.
func serverOf(t *testing.T, files func(ssh.Channel)) Server {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(key)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	session := func(channel ssh.Channel, requests <-chan *ssh.Request) {
		for request := range requests {
			_ = request.Reply(true, nil)
			if request.Type == "subsystem" {
				go files(channel)
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, asked, requests, err := ssh.NewServerConn(c, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for one := range asked {
					if channel, requests, err := one.Accept(); err == nil {
						go session(channel, requests)
					}
				}
			}()
		}
	}()
	return after(nil, Server{
		ID: "odd", Label: func() string { return "odd" }, Address: l.Addr().String(), Version: "SSH-2.0-test",
		Options: map[string]string{"user": "ada", "pass": obscure.MustObscure("x")},
		Key: func(context.Context) (ssh.PublicKey, []string, error) {
			return key.PublicKey(), []string{ssh.KeyAlgoED25519}, nil
		},
		SignIn:  func(try func(map[string]string) error) error { return try(nil) },
		Changed: func(context.Context, error) error { return nil },
	})
}

// What comes from a server is no SFTP any more. rclone hears that at once, as without us, and does not wait for an answer for ever.
func TestBrokenAnswer(t *testing.T) {
	over := serverOf(t, func(channel ssh.Channel) {
		request := make([]byte, 1024)
		_, _ = channel.Read(request)
		_, _ = channel.Write([]byte{0, 0, 0, 5, packetVersion, 0, 0, 0, 3})
		_, _ = channel.Read(request)
		_, _ = channel.Write([]byte{0, 0, 0, 0}) // a packet without anything in it, and the channel stays open
	})
	files := filesInWay(t, get(t, newWays(t, nil), over))
	end := make(chan error, 1)
	go func() { _, err := files.Stat("/there"); end <- err }()
	select {
	case err := <-end:
		if err == nil {
			t.Error("there is an answer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("somebody waits for an answer that never comes")
	}
}

// Nobody gets into the connection without the password of the way, and with that of another way only into that one. The server hears nothing
// of it. What the server ends has ended, and with the connection all channels in it.
func TestIntoTheConnection(t *testing.T) {
	w, server := signedInWay(t, 0, nil)
	access, err := w.Inside()
	if err != nil {
		t.Fatal(err)
	}
	proxyOnly := access
	proxyOnly.Password = "wrong"
	if _, err := inWayWith(w, proxyOnly); err == nil {
		t.Error("a client with a wrong password gets in")
	}
	if err := talk(strings.Replace(access.Proxy, ":", ":x", 1), w.Address); err == nil {
		t.Error("a program with a wrong password gets to the SSH server")
	}
	files := filesInWay(t, w)
	if n := server.Connections(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
	server.EndSessions()
	waitFor(t, "the end of the session", func() bool { _, err := files.Getwd(); return err != nil })
	if _, err := filesInWay(t, w).Getwd(); err != nil {
		t.Errorf("after the end of a session: %v", err)
	}
	files = filesInWay(t, w)
	server.DropConnections()
	waitFor(t, "the end of the connection", func() bool { _, err := files.Getwd(); return err != nil && w.signedIn() == nil })
	if _, err := inWay(w); err == nil {
		t.Error("there is a new connection without a person")
	}
	wantKind(t, "after the loss", w.Failure(w.Address, time.Now().Add(-time.Minute)), Asks)
}
