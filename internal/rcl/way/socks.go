package way

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file is a SOCKS 5 server (RFC 1928 and 1929) for the backends of rclone in this process. Every program on this computer
// can reach its port, so it leads nowhere without the password of a way, which nobody else has.

const (
	// maxPending is how many connections may be there that have not signed in. Another one ends the oldest: ours sign in at once.
	maxPending = 64
	// lingerLimit is how long one direction of a connection may stay open after the end of the other.
	lingerLimit = time.Minute
)

const (
	socksVersion    = 5
	withPassword    = 2
	passwordVersion = 1
	connectCommand  = 1

	replyOK        = 0
	replyForbidden = 2
	replyFailed    = 4
	replyNoCommand = 7
)

var errGreeting = errors.New("this is not our backend")

// Proxy returns the address of the SOCKS server that leads through this way, for the option socks_proxy.
func (w *Way) Proxy() (string, error) {
	ws := w.ways
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.closed {
		return "", errClosed
	}
	// One for the whole life of the engine: after its end, another program could take the port and would get what a backend
	// sends there.
	if ws.listener == nil {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		ws.listener = l
		ws.work.Go(func() { ws.accept(l) })
	}
	return w.name + ":" + w.password + "@" + ws.listener.Addr().String(), nil
}

func (ws *Ways) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil { // too many open files
			select {
			case <-ws.ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		var oldest net.Conn
		ws.mu.Lock()
		if len(ws.pending) >= maxPending {
			oldest, ws.pending = ws.pending[0], ws.pending[1:]
		}
		ws.pending = append(ws.pending, c)
		ws.mu.Unlock()
		if oldest != nil {
			_ = oldest.Close()
		}
		if !ws.goOn(func() { ws.serve(c) }) {
			_ = c.Close()
		}
	}
}

func (ws *Ways) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(ws.limits.Greeting))
	w, isInside, err := ws.greet(c)
	ws.mu.Lock()
	ws.pending = slices.DeleteFunc(ws.pending, func(other net.Conn) bool { return other == c })
	ws.mu.Unlock()
	if err != nil {
		return
	}
	end := context.AfterFunc(w.ctx, func() { _ = c.Close() })
	defer end()
	target, err := readTarget(c)
	if err != nil {
		reply(c, replyNoCommand)
		return
	}
	_ = c.SetDeadline(time.Time{}) // the way has limits of its own
	if isInside {
		into, _, err := w.open(w.ctx)
		w.note(target, err)
		if err != nil {
			reply(c, replyFailed)
		} else if reply(c, replyOK) == nil {
			w.serveInside(c, into)
		}
		return
	}
	far, err := w.dial(w.ctx, target)
	w.note(target, err)
	if err != nil {
		code := byte(replyFailed)
		if e := (*Error)(nil); errors.As(err, &e) && e.Kind == Forbidden {
			code = replyForbidden
		}
		reply(c, code)
		return
	}
	defer func() { _ = far.Close() }()
	if reply(c, replyOK) != nil {
		return
	}
	join(c, far, ws.limits.Still)
}

// join copies in both directions until both have ended, the server on the way is lost, or nothing has moved for the time in still. It
// does not wait for a copy that is stuck: one that writes to a target which takes nothing ends only with the way.
func join(ours net.Conn, far lostConn, still time.Duration) {
	defer func() { _ = ours.Close() }() // before the other one, which can wait for a way that is stuck
	quiet := time.NewTimer(still)
	defer quiet.Stop()
	done := make(chan struct{}, 2)
	pipe := func(to, from net.Conn) {
		_, _ = io.Copy(to, movingReader{from, func() { quiet.Reset(still) }})
		if half, ok := to.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(ours, far)
	go pipe(far, ours)
	var late <-chan time.Time // after the first of the two
	for range 2 {
		select {
		case <-done:
			late = time.After(lingerLimit)
		case <-late:
			return
		case <-far.lost.Done():
			return
		case <-quiet.C:
			return
		}
	}
}

// movingReader says each time that something has come. The copy reads again only after it has passed that on.
type movingReader struct {
	io.Reader
	moved func()
}

func (r movingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.moved()
	}
	return n, err
}

// greet reads the name and the password, and returns the way that they stand for. isInside says that somebody wants a channel in it.
func (ws *Ways) greet(c net.Conn) (w *Way, isInside bool, err error) {
	head, err := read(c, 2)
	if err != nil || head[0] != socksVersion {
		return nil, false, errGreeting
	}
	methods, err := read(c, int(head[1]))
	if err != nil {
		return nil, false, err
	}
	if !slices.Contains(methods, withPassword) {
		_, _ = c.Write([]byte{socksVersion, 0xff})
		return nil, false, errGreeting
	}
	if _, err := c.Write([]byte{socksVersion, withPassword}); err != nil {
		return nil, false, err
	}
	if version, err := read(c, 1); err != nil || version[0] != passwordVersion {
		return nil, false, errGreeting
	}
	name, err := readText(c)
	if err != nil {
		return nil, false, err
	}
	password, err := readText(c)
	if err != nil {
		return nil, false, err
	}
	name, isInside = strings.CutPrefix(name, insidePrefix)
	ws.mu.Lock()
	w = ws.byName[name]
	ws.mu.Unlock()
	if w == nil || subtle.ConstantTimeCompare([]byte(password), []byte(w.password)) != 1 {
		_, _ = c.Write([]byte{passwordVersion, 1})
		return nil, false, errGreeting
	}
	_, err = c.Write([]byte{passwordVersion, replyOK})
	return w, isInside, err
}

// readTarget reads the request for a connection, and returns the address as host:port. The name of a server stays a name: the
// server in between has to look it up.
func readTarget(c net.Conn) (string, error) {
	head, err := read(c, 4)
	if err != nil || head[0] != socksVersion || head[1] != connectCommand {
		return "", errGreeting
	}
	var host string
	switch head[3] {
	case 1, 4:
		ip, err := read(c, map[byte]int{1: net.IPv4len, 4: net.IPv6len}[head[3]])
		if err != nil {
			return "", err
		}
		host = net.IP(ip).String()
	case 3:
		if host, err = readText(c); err != nil {
			return "", err
		}
	}
	port, err := read(c, 2)
	if err != nil || host == "" {
		return "", errGreeting
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port)))), nil
}

func reply(c net.Conn, code byte) error {
	_, err := c.Write([]byte{socksVersion, code, 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}

func read(c net.Conn, n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(c, b)
	return b, err
}

// readText reads a text of at most 255 bytes, after its length.
func readText(c net.Conn) (string, error) {
	length, err := read(c, 1)
	if err != nil {
		return "", err
	}
	text, err := read(c, int(length[0]))
	return string(text), err
}
