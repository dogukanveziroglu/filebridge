package transfer

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"reflect"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// smbProxy stands between an SMB client and its server, and sees every request and every answer.
type smbProxy struct {
	// request can change a request. If it returns false, the connection ends before the server sees it.
	request func(p smbPacket) bool
	// last ends the connection right after a request, if it returns true. Nobody hears the answer.
	last func(p smbPacket) bool
	// notices, if there is one, is closed when the server shall notice the end of its connections. A server does not
	// hear of it when the network goes away.
	notices <-chan struct{}
	// answer can return a channel. The answer waits until that is closed, and others go by.
	answer func(p smbPacket) <-chan struct{}
}

// smbPacket is a request or an answer without encryption: four bytes for the length, a header of 64 bytes,
// and the rest.
type smbPacket []byte

const (
	smbCreate  = 0x05
	smbClose   = 0x06
	smbList    = 0x0e
	smbSetInfo = 0x11
)

func (p smbPacket) command() uint16 { return binary.LittleEndian.Uint16(p[4+12:]) }
func (p smbPacket) status() uint32  { return binary.LittleEndian.Uint32(p[4+8:]) } // of an answer
func (p smbPacket) message() uint64 { return binary.LittleEndian.Uint64(p[4+24:]) }

// asksForLink reports whether a request to open something is about a link itself and not about its target.
func (p smbPacket) asksForLink() bool {
	return p.command() == smbCreate && binary.LittleEndian.Uint32(p[4+64+40:])&smbOpenLink != 0
}

const smbOpenLink = 0x00200000

// isRename reports whether a request gives something another name.
func (p smbPacket) isRename() bool {
	const renameInfo = 10
	return p.command() == smbSetInfo && p[4+64+3] == renameInfo
}

// isDeletion reports whether a request deletes something.
func (p smbPacket) isDeletion() bool {
	return p.command() == smbSetInfo && p[4+64+3] == smbDeleteInfo && p[4+64+32] != 0
}

const smbDeleteInfo = 13

// makes reports whether a request can make a file or a folder.
func (p smbPacket) makes() bool {
	const onlyOpens = 1
	return p.command() == smbCreate && binary.LittleEndian.Uint32(p[4+64+36:]) != onlyOpens
}

// deny makes a request to rename or delete something one to delete it, or not to, if its only byte is 0. The
// server says yes and does nothing.
func (p smbPacket) deny() {
	p[4+64+3], p[4+64+32] = smbDeleteInfo, 0
	binary.LittleEndian.PutUint32(p[4+64+4:], 1)
}

// deletes returns the path of what somebody opens only to delete it, or to give it another name.
func (p smbPacket) deletes() string {
	const deleteAccess = 0x00010000
	if p.command() != smbCreate || binary.LittleEndian.Uint32(p[4+64+24:]) != deleteAccess {
		return ""
	}
	return p.opens()
}

// opens returns the path in a request to open something.
func (p smbPacket) opens() string {
	if p.command() != smbCreate {
		return ""
	}
	return p.text(4+int(binary.LittleEndian.Uint16(p[4+64+44:])), int(binary.LittleEndian.Uint16(p[4+64+46:])))
}

// newName returns the path in a request to give something another name.
func (p smbPacket) newName() string {
	if !p.isRename() {
		return ""
	}
	return p.text(4+64+32+20, int(binary.LittleEndian.Uint32(p[4+64+32+16:])))
}

func (p smbPacket) text(from, length int) string {
	text := make([]uint16, length/2)
	for i := range text {
		text[i] = binary.LittleEndian.Uint16(p[from+2*i:])
	}
	return string(utf16.Decode(text))
}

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
	t.Helper()
	listener, err := listenSMB()
	if err != nil {
		t.Fatal(err)
	}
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
	defer func() {
		if x.notices != nil {
			_ = client.Close()
			<-x.notices
		}
		_ = server.Close()
	}()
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
		if _, err := server.Write(p); err != nil || x.last != nil && x.last(p) {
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
	isAsked, areClosed, once := make(chan struct{}), make(chan struct{}), sync.Once{}
	x := &smbProxy{
		request: func(p smbPacket) bool {
			mu.Lock()
			defer mu.Unlock()
			if p.asksForLink() {
				asked[p.message()] = true
			}
			return true
		},
		answer: func(p smbPacket) <-chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			if p.command() != smbCreate || !asked[p.message()] {
				return nil
			}
			once.Do(func() { close(isAsked) })
			return areClosed
		},
	}
	address, _ := startSMB(t)
	to := smbShareAt(t, "data", x.listen(t, address), map[string]string{"idle_timeout": "100ms"})
	link(t, to.root, "nowhere", "gone")
	var look sync.WaitGroup
	look.Go(func() {
		entry, err := New(runtime).Look(t.Context(), to.at("nowhere"))
		if err != nil || entry.Kind != wire.Link {
			t.Errorf("%+v, %v", entry, err)
		}
	})
	defer look.Wait()
	defer close(areClosed)
	awaits(t, "the server is asked", isAsked)
	// After this list there is at least one connection that rclone keeps, and it closes all of these at once.
	if _, err := New(runtime).List(t.Context(), to.at("")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "rclone closes its connections", func() bool { return keptOnSMB(t, to) == 0 })
}

// keptOnSMB returns how many connections rclone keeps for the next request. While it closes them, this waits.
func keptOnSMB(t testing.TB, to *target) (number int) {
	t.Helper()
	err := runtime.UseSoon(t.Context(), to.id, func(_ context.Context, b *rcl.Backend) error {
		value := reflect.ValueOf(b.Fs).Elem()
		mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
		mu.Lock()
		defer mu.Unlock()
		number = value.FieldByName("pool").Len()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return number
}
