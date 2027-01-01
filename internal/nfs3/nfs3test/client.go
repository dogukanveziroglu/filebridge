// Package nfs3test has a client and a handler for the tests of internal/nfs3, and of everything that has to do with it.
//
// The client has its own coding. If it took that of the server, a mistake would be in both, and no test would see it.
package nfs3test

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

const (
	NFS   = 100003
	Mount = 100005
)

// Client is one connection to a server. It is a nfs3.Handler itself: what the server's own handler gets and gives has to come through unchanged.
type Client struct {
	// By is who asks where a call of nfs3.Handler does not say it. Nil is AUTH_NONE.
	By *nfs3.Caller
	// ListSize is how many bytes a list may have, 32 KiB as with macOS if it is 0. NamesSize is the same for names alone, with READDIRPLUS.
	ListSize, NamesSize uint32
	// Again makes the next connection when one has ended. Then everything that has no answer is sent once more over that, with the same number, as the client
	// of a system does it. If it is nil, or says an error, the calls end with one.
	Again func() (net.Conn, error)

	writes chan struct{} // one writer, so a cancelled call can also stop waiting for its turn

	mu      sync.Mutex
	conn    net.Conn
	xid     uint32
	waiting map[uint32]chan []byte
	last    []byte
	gone    chan struct{}
	why     error
}

var _ nfs3.Handler = (*Client)(nil)

// Dial connects to a server on this computer, for example with the address of its listener, or the path of its socket. The connection ends with the test.
func Dial(t testing.TB, addr string) *Client {
	t.Helper()
	network := "tcp"
	if strings.HasPrefix(addr, "/") {
		network = "unix"
	}
	conn, err := net.DialTimeout(network, addr, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := New(conn)
	t.Cleanup(c.Close)
	return c
}

// New is a client over a connection, which belongs to it afterwards.
func New(conn net.Conn) *Client {
	c := &Client{conn: conn, writes: make(chan struct{}, 1), xid: rand.Uint32(), waiting: map[uint32]chan []byte{}, gone: make(chan struct{})}
	go c.read(conn, c.gone)
	return c
}

// Close ends the connection.
func (c *Client) Close() { _ = c.now().Close() }

func (c *Client) now() net.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn
}

// Gone is closed when the connection has ended, whoever has done that.
func (c *Client) Gone() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gone
}

// connects goes on over the next connection when this one has ended, and says whether there is one.
func (c *Client) connects(ended <-chan struct{}) bool {
	if c.Again == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone != ended { // another call was faster
		return true
	}
	conn, err := c.Again()
	if err != nil {
		c.why = err
		return false
	}
	c.conn, c.gone = conn, make(chan struct{})
	go c.read(conn, c.gone)
	return true
}

func (c *Client) read(conn net.Conn, gone chan struct{}) {
	r := bufio.NewReader(conn)
	for {
		record, err := readRecord(r)
		if err == nil && len(record) < 4 {
			err = fmt.Errorf("an answer has only %d bytes", len(record))
		}
		if err != nil {
			c.mu.Lock()
			c.why = err
			c.mu.Unlock()
			close(gone)
			_ = conn.Close()
			return
		}
		xid := binary.BigEndian.Uint32(record)
		c.mu.Lock()
		waiting := c.waiting[xid]
		delete(c.waiting, xid)
		c.mu.Unlock()
		if waiting != nil {
			waiting <- record
		}
	}
}

func readRecord(r io.Reader) (record []byte, err error) {
	for {
		var mark uint32
		if err := binary.Read(r, binary.BigEndian, &mark); err != nil {
			return nil, err
		}
		part := make([]byte, mark&0x7fffffff)
		if _, err := io.ReadFull(r, part); err != nil {
			return nil, err
		}
		record = append(record, part...)
		if mark>>31 == 1 {
			return record, nil
		}
	}
}

// Last is the record of the last call. With Send, it comes once more, also over another connection.
func (c *Client) Last() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// Send sends a record that begins with a number, and returns the answer with the same one.
func (c *Client) Send(ctx context.Context, record []byte) ([]byte, error) {
	if len(record) < 4 {
		return nil, fmt.Errorf("a call has only %d bytes", len(record))
	}
	answer := make(chan []byte, 1)
	xid := binary.BigEndian.Uint32(record)
	c.mu.Lock()
	if c.waiting[xid] != nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("a call with number %d is still waiting", xid)
	}
	c.waiting[xid], c.last = answer, record
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.waiting[xid] == answer { // read may have given the number to another call already
			delete(c.waiting, xid)
		}
	}()
	message := append(binary.BigEndian.AppendUint32(nil, 1<<31|uint32(len(record))), record...)
	for {
		c.mu.Lock()
		conn, gone := c.conn, c.gone
		c.mu.Unlock()
		if err := c.write(ctx, conn, message); err != nil {
			if c.Again == nil || ctx.Err() != nil {
				return nil, err
			}
			_ = conn.Close() // wake the reader and reconnect only this generation
		}
		select {
		case record := <-answer:
			return record, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-gone:
			select { // it has come before the end
			case record := <-answer:
				return record, nil
			default:
			}
			if c.connects(gone) {
				continue
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			return nil, fmt.Errorf("the connection has ended: %w", c.why)
		}
	}
}

// WriteRaw sends bytes as they are.
func (c *Client) WriteRaw(b []byte) error { return c.write(context.Background(), c.now(), b) }

func (c *Client) write(ctx context.Context, conn net.Conn, b []byte) error {
	select {
	case c.writes <- struct{}{}:
		defer func() { <-c.writes }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		if conn.SetWriteDeadline(time.Unix(1, 0)) != nil {
			_ = conn.Close()
		}
		close(done)
	})
	n, err := conn.Write(b)
	if !stop() {
		<-done // the deadline must be gone before the next writer gets its turn
		_ = conn.SetWriteDeadline(time.Time{})
	}
	if n != 0 && n < len(b) {
		_ = conn.Close() // the next record would be read as the rest of this one
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

// Refused is an answer to a call that has not come to its procedure.
type Refused struct {
	IsDenied bool   // the call as such, or who asks
	Why      uint32 // accept_stat, or reject_stat with IsDenied
	More     []byte // what comes after that
}

func (r *Refused) Error() string {
	return fmt.Sprintf("the server has refused the call: denied %v, reason %d, %x", r.IsDenied, r.Why, r.More)
}

// Record makes a call out of its parts. The arguments are bytes already.
func (c *Client) Record(program, version, procedure uint32, by *nfs3.Caller, args []byte) []byte {
	c.mu.Lock()
	c.xid++
	xid := c.xid
	c.mu.Unlock()
	var out values
	out.add(xid, uint32(0), uint32(2), program, version, procedure)
	if by == nil {
		out.add(uint32(0), uint32(0))
	} else {
		var body values
		body.add(uint32(time.Now().Unix()), "a computer", by.UID, by.GID, uint32(len(by.Groups)))
		for _, g := range by.Groups {
			body.add(g)
		}
		out.add(uint32(1), string(body))
	}
	out.add(uint32(0), uint32(0))
	return append(out, args...)
}

// Call makes a call and returns what its procedure says.
func (c *Client) Call(ctx context.Context, program, version, procedure uint32, by *nfs3.Caller, args []byte) ([]byte, error) {
	answer, err := c.Send(ctx, c.Record(program, version, procedure, by, args))
	if err != nil {
		return nil, err
	}
	return Results(answer)
}

// Results takes from an answer what the procedure says.
func Results(answer []byte) ([]byte, error) {
	in := &source{left: answer}
	in.number()
	if kind := in.number(); kind != 1 {
		return nil, fmt.Errorf("it is no answer: %x", answer)
	}
	isDenied := in.yes()
	if !isDenied {
		if flavor, body := in.number(), in.text(); flavor != 0 || body != "" {
			return nil, fmt.Errorf("the server says who it is: %d %x", flavor, body)
		}
	}
	why := in.number()
	if in.err != nil {
		return nil, in.err
	}
	if isDenied || why != 0 {
		return nil, &Refused{isDenied, why, in.left}
	}
	return in.left, nil
}

// ask makes a call of NFS. read takes what follows after the status, which is its error.
func (c *Client) ask(ctx context.Context, procedure uint32, by *nfs3.Caller, args values, read func(in *source, isDone bool)) error {
	if by == nil {
		by = c.By
	}
	b, err := c.Call(ctx, NFS, 3, procedure, by, args)
	if err != nil {
		return err
	}
	in := &source{left: b}
	status := nfs3.Status(in.number())
	read(in, status == nfs3.OK)
	if err := in.end(); err != nil {
		return fmt.Errorf("the answer %x to procedure %d is not right: %w", b, procedure, err)
	}
	if status != nfs3.OK {
		return status
	}
	return nil
}
