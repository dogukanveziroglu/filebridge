//go:build unix

package acceptance

import (
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about the limits for the speed, "A limit for the speed" in docs/design/engine.md, with the whole program over a line that counts.
// They never ask how long something has taken: with these limits a copy needs minutes, and the test looks at what else happens before its end.

// countedLine is the way to a server. up and down are the bytes that have gone over it.
type countedLine struct {
	net.Listener
	up, down atomic.Int64
}

func newCountedLine(t *testing.T, to string) *countedLine {
	l := &countedLine{Listener: listen(t)}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				server, err := net.Dial("tcp", to)
				if err != nil {
					return
				}
				defer server.Close()
				go func() {
					defer server.Close()
					_, _ = io.Copy(io.MultiWriter(server, counter{&l.up}), client)
				}()
				_, _ = io.Copy(io.MultiWriter(client, counter{&l.down}), server)
			}()
		}
	}()
	return l
}

type counter struct{ n *atomic.Int64 }

func (c counter) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

// overCounted adds a connection to a server over such a line.
func (e *engine) overCounted(server *testssh.Server) (*countedLine, string) {
	l := newCountedLine(e.t, server.Addr())
	options := server.Options()
	_, options["port"], _ = net.SplitHostPort(l.Addr().String())
	return l, e.addTrustedWith(options)
}

func noise(n int) string {
	random := rand.New(rand.NewPCG(3, uint64(n)))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(random.Uint32())
	}
	return string(b)
}

func (e *engine) limit(args ...string) string {
	e.t.Helper()
	out, errOut, code := e.run("", append([]string{"limit"}, args...)...)
	if code != 0 {
		e.t.Fatalf("limit %v: code %d, %s%s", args, code, out, errOut)
	}
	return out
}

// isMoving waits until the content of a transfer is on its way.
func (e *engine) isMoving(id string) {
	e.t.Helper()
	e.await(id, "copying", func(t wire.Transfer) bool {
		items := e.items(id, wire.ItemCopying)
		return len(items) > 0 && items[0].Bytes > 0
	})
}

func TestLimitWithTheWholeProgram(t *testing.T) {
	t.Parallel()
	e := start(t, "RCLONE_BWLIMIT=1", "RCLONE_BWLIMIT_FILE=1", "RCLONE_TPSLIMIT=0.001") // which change nothing, as every variable of rclone
	server := testssh.Start(t, testssh.Config{})
	line, id := e.overCounted(server)
	const size = 6_000_000 // ten minutes with the lowest limit
	content, folder := noise(size), t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "film"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := e.limit("--up", "10k"); out != "Speed: at most 10 kB/s up, no limit down\n" {
		t.Errorf("limit says %q", out)
	}
	before := line.up.Load()
	film := e.copy(wire.KeepBoth, wire.Location{Connection: id}, wire.Location{Connection: wire.LocalID, Path: filepath.ToSlash(folder)[1:] + "/film"})
	e.isMoving(film)
	slow := func(when string) {
		t.Helper()
		if sent := line.up.Load() - before; sent > size/4 { // two and a half minutes, if the computer stands still for that long
			t.Errorf("%s, %d bytes went out", when, sent)
		}
	}
	slow("with a limit")

	// Pause, resume and a restart wait for nobody's turn, and the limit is still there.
	e.transfer(http.MethodPost, film, "/pause")
	if n := len(e.items(film, wire.ItemCopying)); n != 0 {
		t.Errorf("after a pause, %d files are being copied", n)
	}
	e.stop(os.Interrupt)
	e.launch()
	if out := e.limit(); out != "Speed: at most 10 kB/s up, no limit down\n" {
		t.Errorf("after a restart, limit says %q", out)
	}
	e.transfer(http.MethodPost, film, "/resume")
	e.isMoving(film)
	slow("after a restart")

	// The limit of the transfer alone holds as well, also when the other one is off.
	if out, errOut, code := e.run("", "transfers", "limit", film, "20k"); code != 0 || !strings.Contains(out, "limit 20 kB/s") {
		t.Errorf("transfers limit: %d, %s%s", code, out, errOut)
	}
	if out := e.limit("off", "--for", "1h"); !strings.Contains(out, "All limits are off until ") {
		t.Errorf("limit off says %q", out)
	}
	e.isMoving(film)
	slow("with a limit of its own")
	if now := e.transfer(http.MethodGet, film, ""); now.State != wire.TransferActive || now.SpeedLimit != 20_000 {
		t.Errorf("the transfer is %+v", now)
	}

	// None for what is on its way: it is through at once.
	if out, errOut, code := e.run("", "transfers", "limit", film, "none"); code != 0 {
		t.Errorf("transfers limit: %d, %s%s", code, out, errOut)
	}
	e.complete(film)
	if got, _ := server.ReadFile("/film"); got != content {
		t.Errorf("the server has %d other bytes", len(got))
	}
}

// Programs in a folder of a server go on while copies need all of the line: what they open comes, what they save goes, and nothing is an error.
func TestProgramsBesideALimit(t *testing.T) {
	t.Parallel()
	e, _ := startToSave(t)
	server := testssh.Start(t, testssh.Config{})
	small := noise(30_000)
	server.WriteFile("/small", small)
	for _, name := range []string{"a", "b", "c", "d"} {
		server.WriteFile("/films-"+name, noise(1_000_000))
	}
	_, id := e.overCounted(server)
	v := e.mounted(id, "--write")
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "upload"), []byte(noise(4_000_000)), 0o600); err != nil {
		t.Fatal(err)
	}
	here := wire.Location{Connection: wire.LocalID, Path: filepath.ToSlash(folder)[1:]}
	e.limit("--up", "20k", "--down", "50k")
	var films []wire.Location
	for _, name := range []string{"a", "b", "c", "d"} {
		films = append(films, wire.Location{Connection: id, Path: "films-" + name})
	}
	down := e.copy(wire.KeepBoth, here, films...)
	up := e.copy(wire.KeepBoth, wire.Location{Connection: id}, wire.Location{Connection: wire.LocalID, Path: here.Path + "/upload"})
	e.isMoving(down)
	e.isMoving(up)

	if got := sh(t, v, `cat "$M/small"`); got != small {
		t.Errorf("the program has got %d other bytes", len(got))
	}
	if got := sh(t, v, `ls "$M" | wc -l`); strings.TrimSpace(got) != "5" && strings.TrimSpace(got) != "6" { // the upload can have its temporary name there
		t.Errorf("ls shows %s names", got)
	}
	sh(t, v, `echo saved >"$M/new"`)
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if got, _ := server.ReadFile("/new"); got == "saved\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("what the program has saved does not get to the server")
		}
	}
	for what, id := range map[string]string{"down": down, "up": up} {
		if now := e.transfer(http.MethodGet, id, ""); now.State != wire.TransferActive || now.Files.Done > 0 {
			t.Errorf("the copy %s was not in the way of the program: %+v", what, now)
		}
	}
	e.limit("--up", "none", "--down", "none")
	e.complete(down)
	e.complete(up)
}
