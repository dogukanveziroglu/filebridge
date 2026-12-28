//go:build unix

package engine

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// gate is an SSH server that only leads to others, as a bastion does. It has no sessions.
type gate struct {
	address string
	key     ssh.PublicKey
	wrong   atomic.Int32 // sign-ins with a wrong password
	stop    func()
}

func newGate(t *testing.T) *gate {
	t.Helper()
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var isOff bool
	var conns []net.Conn
	g := &gate{address: listener.Addr().String(), key: host.PublicKey(), stop: sync.OnceFunc(func() {
		testssh.CloseForGood(listener)
		mu.Lock()
		defer mu.Unlock()
		isOff = true
		for _, conn := range conns { // before this call returns, or one of them could still answer the next question
			conn.Close()
		}
	})}
	t.Cleanup(g.stop)
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if string(password) != testssh.Password {
			g.wrong.Add(1)
			return nil, errors.New("wrong password")
		}
		return nil, nil
	}}
	config.AddHostKey(host)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if conns = append(conns, conn); isOff {
				conn.Close()
			}
			mu.Unlock()
			go lead(conn, config)
		}
	}()
	return g
}

// lead serves one connection.
func lead(conn net.Conn, config *ssh.ServerConfig) {
	defer conn.Close()
	client, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	defer client.Close()
	go ssh.DiscardRequests(requests)
	for asked := range channels {
		var to struct {
			Host   string
			Port   uint32
			Origin string
			From   uint32
		}
		if asked.ChannelType() != "direct-tcpip" || ssh.Unmarshal(asked.ExtraData(), &to) != nil {
			_ = asked.Reject(ssh.Prohibited, "this server only leads to others")
			continue
		}
		target, err := net.Dial("tcp", net.JoinHostPort(to.Host, strconv.Itoa(int(to.Port))))
		if err != nil {
			_ = asked.Reject(ssh.ConnectionFailed, "it does not answer")
			continue
		}
		channel, more, err := asked.Accept()
		if err != nil {
			target.Close()
			continue
		}
		go ssh.DiscardRequests(more)
		go func() {
			_, _ = io.Copy(channel, target)
			_ = channel.CloseWrite()
		}()
		go func() {
			defer target.Close()
			defer channel.Close()
			_, _ = io.Copy(target, channel)
		}()
	}
}

// trusted is the key of the server, reached over others.
func (g *gate) trusted(via string) store.TrustedKey {
	return store.TrustedKey{Address: g.address + via, Type: g.key.Type(), Key: base64.StdEncoding.EncodeToString(g.key.Marshal())}
}

func (g *gate) options(t *testing.T) map[string]string {
	t.Helper()
	host, port, err := net.SplitHostPort(g.address)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"host": host, "port": port, "user": testssh.User}
}

// The password of a server in between is wrong. Transfers with the servers behind it wait, and say which password it is. With
// the right one they go on by themselves, also those behind a second server. The server does not hear the wrong one from each of
// them: some servers shut a computer out after a few times, and then everybody behind it.
func TestTransfersWaitForTheServerInBetween(t *testing.T) {
	n, first, second := newNAS(t), newGate(t), newGate(t)
	if err := os.WriteFile(filepath.Join(n.served, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	behindOne, behindTwo := n.trusted, n.trusted
	behindOne.Address += " via " + first.address
	behindTwo.Address += " via " + second.address + " via " + first.address
	c := startWith(t, store.Connection{ID: "c_gate", Label: "gate", Type: "ssh", Options: first.options(t)},
		first.trusted(""), second.trusted(" via "+first.address), behindOne, behindTwo)
	enter := func(password string) {
		t.Helper()
		if _, err := c.Update(t.Context(), "c_gate", newSecret(c, "c_gate", map[string]string{"pass": password})); err != nil {
			t.Fatal(err)
		}
	}
	enter(testssh.Password)
	if _, err := c.Check(t.Context(), "c_gate"); err != nil {
		t.Fatal(err)
	}
	add := func(label, typ, jump string, options map[string]string) string {
		t.Helper()
		options["jump"] = jump
		made, err := c.Create(t.Context(), wire.NewConnection{Label: label, Type: typ, Options: options})
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	n.options["key_file_pass"] = "open sesame"
	var behind []string
	for i := range 4 {
		behind = append(behind, add(fmt.Sprint("behind ", i), "sftp", "c_gate", n.options))
	}
	other := second.options(t)
	other["pass"] = testssh.Password
	behind = append(behind, add("behind both", "sftp", add("second gate", "ssh", "c_gate", other), n.options))
	for _, id := range []string{behind[0], behind[4]} { // these two are open already when the password changes
		if _, err := c.Files(t.Context(), id, ""); err != nil {
			t.Fatal(err)
		}
	}

	enter("a wrong one")
	var waiting []wire.Transfer
	for _, id := range behind {
		waiting = append(waiting, copyWaits(t, c, wire.Location{Connection: id, Path: "a.txt"}))
	}
	for _, w := range waiting {
		if r := w.Reason; r.Code != wire.CodeRemoteAuthFailed || r.Retryable || r.Details == nil || r.Details.Connection != "c_gate" || !strings.Contains(r.Message, `"gate"`) {
			t.Errorf("the reason is %+v with %+v", r, r.Details)
		}
	}
	if wrong := int(first.wrong.Load()); wrong == 0 || wrong >= len(behind) {
		t.Errorf("the server in between has heard the wrong password %d times", wrong)
	}
	if check, err := c.Check(t.Context(), "c_gate"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed || check.Complete {
		t.Errorf("a check of the server in between: %+v, %v", check, err)
	}
	enter(testssh.Password)
	for _, w := range waiting {
		transferIn(t, c, w.ID, wire.TransferFinished)
	}

	// Each check asks the server.
	if _, err := c.Check(t.Context(), "c_gate"); err != nil {
		t.Error(err)
	}
	first.stop()
	if _, err := c.Check(t.Context(), "c_gate"); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("a check of a server that is off: %v", err)
	}
}
