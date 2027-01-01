//go:build unix

package acceptance

import (
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about a copy that goes on with half a file, see docs/design/resume.md. They have the times of the real program: a half is written down
// every ten seconds. So a film goes with a limit here, until it has come far enough.

const filmSize, filmSpeed = 160 << 20, 10 << 20

// writeFilm writes a large file and returns its hash.
func writeFilm(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(rand.NewChaCha8([32]byte{7}), filmSize)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sum.Sum(nil))
}

func hashOf(t *testing.T, in io.Reader, err error) string {
	t.Helper()
	sum := sha256.New()
	if err == nil {
		_, err = io.Copy(sum, in)
	}
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sum.Sum(nil))
}

// goesOn copies a film with a limit for the speed. Once most of it is there, cut breaks the line, and mend mends it. Then the engine gets a signal, and the
// next one ends the copy. sent returns how much has gone over the line so far. After a break, only what was not yet known to be on the disk of the target is
// sent, and how much that is depends on the computer.
func (e *engine) goesOn(from, to wire.Location, signal os.Signal, cut, mend func(), sent func() int64) {
	e.t.Helper()
	n := wire.NewTransfer{Sources: wire.Sources(from), Target: &wire.Location{Connection: to.Connection}, SpeedLimit: filmSpeed}
	var tr wire.Transfer
	if err := e.do(http.MethodPost, "/v1/transfers", n, &tr); err != nil {
		e.t.Fatal(err)
	}
	id := tr.ID
	e.await(id, "nearly there", func(tr wire.Transfer) bool { return tr.Bytes.Done > 12*filmSpeed })
	cut()
	// The transfer can report that the server is away while the last upload still has its live byte count.
	// Wait for that attempt to return before comparing the saved offset with the visible progress.
	var item wire.TransferItem
	e.await(id, "waiting with the interrupted copy settled", func(tr wire.Transfer) bool {
		if !isWaiting(tr) {
			return false
		}
		item = e.items(id, "")[0]
		return item.State != wire.ItemCopying || item.ResumedAt != nil && item.Bytes == *item.ResumedAt
	})
	if item.ResumedAt == nil || *item.ResumedAt < filmSpeed || item.Bytes != *item.ResumedAt {
		e.t.Fatalf("without a line, the file is %+v, and goes on at %v", item, item.ResumedAt)
	}
	mend()
	before := *item.ResumedAt
	e.transfer(http.MethodPost, id, "/resume")
	goesOnAt := func(what string) {
		e.await(id, what, func(tr wire.Transfer) bool {
			now := e.items(id, "")[0]
			return tr.State == wire.TransferActive && now.State == wire.ItemCopying && now.ResumedAt != nil && *now.ResumedAt >= before && now.Bytes > before
		})
	}
	goesOnAt("on its way again")
	e.stop(signal)
	soFar := sent()
	e.launch()
	goesOnAt("on its way with another engine")
	rest := filmSize - *e.items(id, "")[0].ResumedAt
	if err := e.do(http.MethodPut, "/v1/transfers/"+id+"/speed", wire.TransferSpeed{}, nil); err != nil {
		e.t.Fatal(err)
	}
	if done := e.complete(id); len(done.Notes)+len(done.Warnings) > 0 {
		e.t.Errorf("%q %q", done.Notes, done.Warnings)
	}
	if n := sent() - soFar; n > rest+filmSize/10 {
		e.t.Errorf("the last engine has sent %d bytes for the last %d of the file", n, rest)
	} else {
		e.t.Logf("%d bytes were sent in all, and %d of %d were there after the first try", sent(), before, filmSize)
	}
}

// cableMeter counts what a cable carries to the server and back.
type cableMeter struct{ up, down atomic.Int64 }

func (m *cableMeter) at(c *cable) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = func(_ net.Conn, sent []byte) { m.up.Add(int64(len(sent))) }
	c.came = func(n int) { m.down.Add(int64(n)) }
}

func TestGoesOnAtRealServers(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits until a half is written down")
	}
	t.Parallel()
	servers := map[string]func(e *engine, c *cable) (root, connection string){
		"OpenSSH": func(e *engine, c *cable) (string, string) {
			root := e.t.TempDir()
			server := testssh.Start(e.t, testssh.Config{Dir: root, Program: testssh.OpenSSH(e.t)})
			c.lead(c.Listener, server.Addr())
			options := server.Options()
			options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
			return root, e.addTrustedWith(options)
		},
	}
	for name, s := range realServers {
		if name == "Samba with wide links" {
			continue
		}
		if s.typ == "ftp" { // the connections for content have to go through the cable too
			s.ports = 20
			passive := func(port string) (first, last string) {
				n, _ := strconv.Atoi(port)
				return strconv.Itoa(n + 1), strconv.Itoa(n + s.ports)
			}
			s.command = func(root, own, port string, write func(name, content string) string) []string {
				if first, last := passive(port); name == "vsftpd" {
					return vsftpd("pasv_min_port="+first, "pasv_max_port="+last)(root, own, port, write)
				} else {
					return proftpd("PassivePorts "+first+" "+last)(root, own, port, write)
				}
			}
		}
		servers[name] = func(e *engine, c *cable) (string, string) {
			p, _ := s.startBehind(e, c)
			return p.root, p.connection
		}
	}
	for name, begin := range servers {
		for _, way := range []string{"from", "to"} {
			if way == "to" && (name == "vsftpd" || name == "ProFTPD") {
				continue
			}
			t.Run(way+" "+name, func(t *testing.T) {
				t.Parallel()
				e := start(t)
				c := &cable{Listener: listen(t), conns: map[net.Conn]bool{}}
				t.Cleanup(func() { c.setCut(true) })
				root, server := begin(e, c)
				m := &cableMeter{}
				m.at(c)
				here := t.TempDir()
				disk := e.add("local", here, nil)
				from, to, sent := disk, server, m.up.Load
				source, target := here, root
				if way == "from" {
					from, to, sent, source, target = server, disk, m.down.Load, root, here
				}
				sum := writeFilm(t, filepath.Join(source, "film.mkv"))
				e.goesOn(wire.Location{Connection: from, Path: "film.mkv"}, wire.Location{Connection: to}, syscall.SIGKILL,
					func() { c.setCut(true) }, func() { c.setCut(false) }, sent)
				f, err := os.Open(filepath.Join(target, "film.mkv"))
				if got := hashOf(t, f, err); got != sum {
					t.Error("the copy has other bytes")
				}
				_ = f.Close()
				all, _ := os.ReadDir(target)
				if len(all) != 1 {
					t.Errorf("the target has %v", all)
				}
			})
		}
	}
}

// Into an encrypted folder at a server and out of it again. The first way does not survive a kill, because nobody knows then how much was encrypted already, but
// an engine that stops says it.
func TestGoesOnInAnEncryptedFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits until a half is written down")
	}
	t.Parallel()
	e, root, here := start(t), t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t)})
	c := newCable(t, server)
	m := &cableMeter{}
	m.at(c)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	outside := &place{engine: e, root: root, connection: e.addTrustedWith(options), remote: true}
	vault, disk := outside.newVault("vault"), e.add("local", here, nil)
	cut, mend := func() { c.setCut(true) }, func() { c.setCut(false) }

	sum := writeFilm(t, filepath.Join(here, "film.mkv"))
	e.goesOn(wire.Location{Connection: disk, Path: "film.mkv"}, vault.at(""), os.Interrupt, cut, mend, m.up.Load)
	if err := os.Remove(filepath.Join(here, "film.mkv")); err != nil {
		t.Fatal(err)
	}
	m.down.Store(0)
	e.goesOn(vault.at("film.mkv"), wire.Location{Connection: disk}, syscall.SIGKILL, cut, mend, m.down.Load)
	f, err := os.Open(filepath.Join(here, "film.mkv"))
	if got := hashOf(t, f, err); got != sum {
		t.Error("the film has other bytes")
	}
	_ = f.Close()
}
