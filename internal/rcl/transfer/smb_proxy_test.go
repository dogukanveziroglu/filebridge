package transfer

import (
	"encoding/binary"
	"io"
	"net"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// smbProxy stands between an SMB client and its server, and sees every request and every answer.
type smbProxy struct {
	// request can change a request. If it returns false, the connection ends before the server sees it.
	request func(p smbPacket) bool
	// answer can return a channel. The answer waits until that is closed, and others go by.
	answer func(p smbPacket) <-chan struct{}
}

// smbPacket is a request or an answer without encryption: four bytes for the length, a header of 64 bytes,
// and the rest.
type smbPacket []byte

const (
	smbLogoff  = 0x02
	smbCreate  = 0x05
	smbSetInfo = 0x11
)

func (p smbPacket) command() uint16 { return binary.LittleEndian.Uint16(p[4+12:]) }
func (p smbPacket) message() uint64 { return binary.LittleEndian.Uint64(p[4+24:]) }

// asksForLink reports whether a request to open something is about a link itself and not about its target.
func (p smbPacket) asksForLink() bool {
	return p.command() == smbCreate && binary.LittleEndian.Uint32(p[4+64+40:])&smbOpenLink != 0
}

const smbOpenLink = 0x00200000

func readSMB(from io.Reader) (smbPacket, error) {
	p := make([]byte, 4)
	if _, err := io.ReadFull(from, p); err != nil {
		return nil, err
	}
	p = append(p, make([]byte, binary.BigEndian.Uint32(p))...)
	_, err := io.ReadFull(from, p[4:])
	return p, err
}

func (x *smbProxy) listen(t testing.TB, server string) string {
	listener := httptest.NewUnstartedServer(nil).Listener
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go x.serve(client, server)
		}
	}()
	return listener.Addr().String()
}

func (x *smbProxy) serve(client net.Conn, address string) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	go func() {
		defer func() { _ = client.Close() }()
		var mu sync.Mutex
		send := func(p smbPacket) {
			mu.Lock()
			defer mu.Unlock()
			_, _ = client.Write(p) // the end of the connection shows up below
		}
		for {
			p, err := readSMB(server)
			if err != nil {
				return
			}
			var wait <-chan struct{}
			if x.answer != nil {
				wait = x.answer(p)
			}
			if wait == nil {
				send(p)
				continue
			}
			go func() {
				<-wait
				send(p)
			}()
		}
	}()
	for {
		p, err := readSMB(client)
		if err != nil || x.request != nil && !x.request(p) {
			return
		}
		if _, err := server.Write(p); err != nil {
			return
		}
	}
}

// rclone closes the connections that it keeps when nobody has used them for a while. If it closes one that
// waits for an answer, that never comes.
func TestLookWhileConnectionsAreClosed(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	asked := map[uint64]bool{} // the requests about a link itself
	signedOff := make(chan struct{})
	x := &smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			if p.asksForLink() {
				asked[p.message()] = true
			}
			if p.command() == smbLogoff {
				select {
				case <-signedOff:
				default:
					close(signedOff)
				}
			}
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			if p.command() != smbCreate || !asked[p.message()] {
				return nil
			}
			wait := make(chan struct{})
			go func() {
				defer close(wait)
				select {
				case <-signedOff:
					time.Sleep(50 * time.Millisecond) // until the client has closed the connection
				case <-time.After(500 * time.Millisecond):
				}
			}()
			return wait
		},
	}
	address, _ := startSMB(t)
	to := smbShareAt(t, "data", x.listen(t, address), map[string]string{"idle_timeout": "100ms"})
	link(t, to.root, "nowhere", "gone")
	entry, err := New(runtime).Look(t.Context(), to.at("nowhere"))
	if err != nil || entry.Kind != wire.Link {
		t.Errorf("%+v, %v", entry, err)
	}
}
