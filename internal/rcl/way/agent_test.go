//go:build unix

package way

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// person is an SSH agent that asks somebody before it answers.
type person struct {
	agent.Agent
	asked, open atomic.Int32  // questions, and connections
	list, agree chan struct{} // closed when they do
}

func (p *person) List() ([]*agent.Key, error) {
	<-p.list
	return p.Agent.List()
}

func (p *person) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	p.asked.Add(1)
	<-p.agree
	return p.Agent.Sign(key, data)
}

// startPerson starts the agent with a new key, and returns it with a server that takes the key and no password.
func startPerson(t *testing.T) (p *person, server *testssh.Server, over Server) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromSigner(private)
	if err != nil {
		t.Fatal(err)
	}
	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: &private}); err != nil {
		t.Fatal(err)
	}
	p = &person{Agent: ring, list: make(chan struct{}), agree: make(chan struct{})}
	socket := testssh.Socket(t)
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv("SSH_AUTH_SOCK", socket)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			p.open.Add(1)
			go func() {
				defer p.open.Add(-1)
				defer c.Close()
				_ = agent.ServeAgent(p, c)
			}()
		}
	}()
	server, over = start(t, "gate", nil, testssh.Config{AuthorizedKey: key.PublicKey()})
	delete(over.Options, "pass")
	return p, server, over
}

// Somebody has to confirm the use of the key, and that takes longer than a server may take, than whoever wants to connect waits, and
// than an unused way stays open. It is one question all the same, and the answer counts.
func TestPersonWhoTakesTime(t *testing.T) {
	const signIn = 2 * time.Second
	ws := newWays(t, func(l *Limits) { l.SignIn, l.Unused = signIn, signIn/4 })
	p, server, over := startPerson(t)
	close(p.list)
	w := get(t, ws, over)
	ctx, cancel := context.WithCancel(t.Context())
	begin := time.Now()
	go func() { _ = w.Open(ctx) }()
	waitFor(t, "the question", func() bool { return p.asked.Load() > 0 })
	cancel()
	var e *Error
	if err := w.Open(ctx); !errors.As(err, &e) || !errors.Is(err, ErrAgent) || e.About != "gate" {
		t.Errorf("whoever cannot wait any longer gets %v", err)
	}
	w.Release()
	time.Sleep(time.Until(begin.Add(signIn * 5 / 4)))
	w = get(t, ws, over)
	opened := make(chan error, 1)
	go func() { opened <- w.Open(t.Context()) }()
	close(p.agree)
	if err := <-opened; err != nil {
		t.Errorf("after the answer: %v", err)
	}
	if n := p.asked.Load(); n != 1 || server.Connections() != 1 {
		t.Errorf("%d questions and %d connections", n, server.Connections())
	}
	if w.WaitsForAgent() != nil {
		t.Error("it still waits for the agent")
	}
}

// The answer comes when nobody needs the way any more. It opens, and closes after its time as always.
func TestAnswerForNobody(t *testing.T) {
	ws := newWays(t, func(l *Limits) { l.Unused = 20 * time.Millisecond })
	p, server, over := startPerson(t)
	close(p.list)
	w := get(t, ws, over)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { _ = w.Open(ctx) }()
	waitFor(t, "the question", func() bool { return p.asked.Load() > 0 })
	cancel()
	w.Release()
	time.Sleep(5 * ws.limits.Unused)
	if server.OpenConnections() != 1 {
		t.Error("the sign-in has ended without an answer")
	}
	close(p.agree)
	waitFor(t, "the way to close", func() bool { return server.OpenConnections() == 0 })
}

// Nobody is there. The agent is blamed and not the server, whatever it was asked for, and the way is free for the next try.
func TestAgentThatDoesNotAnswer(t *testing.T) {
	for _, one := range []string{"list", "agree"} {
		t.Run(one, func(t *testing.T) {
			ws := newWays(t, func(l *Limits) { l.Agent = 300 * time.Millisecond })
			p, _, over := startPerson(t)
			if one == "agree" {
				close(p.list)
			}
			w := get(t, ws, over)
			if err := w.Open(t.Context()); !errors.Is(err, ErrAgent) {
				t.Errorf("the reason is %v", err)
			}
			ws.limits.Agent = DefaultLimits.Agent // for a slow computer
			if one == "list" {
				close(p.list)
			}
			close(p.agree)
			if err := w.Open(t.Context()); err != nil {
				t.Errorf("when somebody is there again: %v", err)
			}
			waitFor(t, "the connections to the agent to close", func() bool { return p.open.Load() == 0 })
		})
	}
}

// The time for the agent is not the one of the server: one that says nothing is found out as fast as with a password.
func TestSilentServerWithAnAgent(t *testing.T) {
	ws := newWays(t, func(l *Limits) { l.SignIn, l.Agent = 300*time.Millisecond, time.Hour })
	p, server, over := startPerson(t)
	close(p.list)
	server.SilenceNext(1)
	if err := get(t, ws, over).Open(t.Context()); !errors.Is(err, errSilent) {
		t.Errorf("the reason is %v", err)
	}
}

// Close ends the wait for the agent.
func TestCloseWithoutAnAnswer(t *testing.T) {
	ws := newWays(t, nil)
	p, _, over := startPerson(t)
	close(p.list)
	w := get(t, ws, over)
	go func() { _ = w.Open(context.Background()) }()
	waitFor(t, "the question", func() bool { return p.asked.Load() > 0 })
	closeAll(t, ws)
}
