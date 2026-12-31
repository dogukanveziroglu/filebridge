package transfer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rclone/rclone/fs/accounting"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests look at the line to a server, and not at the clock: a computer of the CI can stand still for seconds. Whether a limit holds is
// tested in internal/pace, with a clock of its own. Here all bytes that go over the line are compared with those that have waited for their
// turn. If somebody adds another way for content, or one counts twice, the two are not the same.

// line is a server behind something that counts the bytes.
type line struct {
	up, down atomic.Int64
	// left is how many bytes it still takes, both ways together, if it isBrittle. Then all of its connections end.
	left      atomic.Int64
	isBrittle atomic.Bool
	isDown    atomic.Bool
	isNarrow  atomic.Bool // little is on its way at a time, as on a slow line
	mu        sync.Mutex
	open      map[net.Conn]bool
}

// breakAfter mends the line, and lets it break after so many bytes, if that is not 0. Then nobody comes through any more.
func (l *line) breakAfter(bytes int64) {
	l.left.Store(bytes)
	l.isBrittle.Store(bytes > 0)
	l.isDown.Store(false)
}

func (l *line) takes(n int) {
	if !l.isBrittle.Load() || l.left.Add(-int64(n)) > 0 || !l.isBrittle.CompareAndSwap(true, false) {
		return
	}
	l.isDown.Store(true)
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.open {
		_ = c.(*net.TCPConn).SetLinger(0)
		_ = c.Close()
	}
	clear(l.open)
}

func (l *line) keep(all ...net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open == nil {
		l.open = map[net.Conn]bool{}
	}
	for _, c := range all {
		l.open[c] = true
	}
}

// to returns another address for a server, which goes over the line. With isFTP, the connections for content do that as well.
func (l *line) to(t testing.TB, address string, isFTP bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testssh.CloseForGood(listener) })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				if l.isDown.Load() {
					return
				}
				server, err := net.Dial("tcp", address)
				if err != nil {
					return
				}
				defer server.Close()
				l.keep(client, server)
				if l.isNarrow.Load() {
					_ = client.(*net.TCPConn).SetWriteBuffer(64 << 10)
					_ = server.(*net.TCPConn).SetReadBuffer(64 << 10)
				}
				go func() {
					_, _ = io.Copy(counts{server, &l.up, l}, client)
					_ = server.(*net.TCPConn).CloseWrite()
				}()
				if isFTP {
					l.passesFTP(t, client, server)
					return
				}
				_, _ = io.Copy(counts{client, &l.down, l}, server)
			}()
		}
	}()
	return listener.Addr().String()
}

var passive = regexp.MustCompile(`^229 .*\(\|\|\|(\d+)\|\)`)

// passesFTP gives the client another port for each connection with content.
func (l *line) passesFTP(t testing.TB, client io.Writer, server io.Reader) {
	for lines := bufio.NewReader(server); ; {
		said, err := lines.ReadString('\n')
		if found := passive.FindStringSubmatch(said); found != nil {
			_, port, _ := net.SplitHostPort(l.to(t, "127.0.0.1:"+found[1], false))
			said = fmt.Sprintf("229 come here (|||%s|)\r\n", port)
		}
		if _, writeErr := io.WriteString(client, said); err != nil || writeErr != nil {
			return
		}
	}
}

type counts struct {
	io.Writer
	n *atomic.Int64
	l *line
}

func (c counts) Write(p []byte) (int, error) {
	n, err := c.Writer.Write(p)
	c.n.Add(int64(n))
	c.l.takes(n)
	return n, err
}

// overLine leads a connection over a line that counts.
func overLine(t testing.TB, g *target) *line {
	t.Helper()
	l := &line{}
	if err := connections.Edit(g.id, nil, func(c *store.Connection) error {
		for _, name := range []string{"url", "endpoint"} {
			if at, err := url.Parse(c.Options[name]); err == nil && at.Host != "" {
				at.Host = l.to(t, at.Host, false)
				c.Options[name] = at.String()
				return nil
			}
		}
		was := net.JoinHostPort(c.Options["host"], c.Options["port"])
		address := l.to(t, was, c.Type == "ftp")
		_, c.Options["port"], _ = net.SplitHostPort(address)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return l
}

// limited sets a limit that no test has to wait for, and returns what has kept it since.
func limited(t testing.TB, up, down int64) (passed func(way pace.Way) int64) {
	p := runtime.Pacer()
	before := [2]int64{p.Passed(pace.Up), p.Passed(pace.Down)}
	p.Set(up, down)
	t.Cleanup(func() { p.Set(0, 0) })
	return func(way pace.Way) int64 { return p.Passed(way) - before[way] }
}

func bytesOf(n int) string {
	random := rand.New(rand.NewPCG(1, uint64(n)))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(random.Uint32())
	}
	return string(b)
}

// server is a way to reach a server, and how much its protocol needs beside the content.
type server struct {
	start    func(t testing.TB) *target
	overhead float64
	size     int   // of the file
	vain     int64 // what can be on its way when a connection for content is closed in the middle
}

// theLine leads a target over a line. For SSH, the key of the server has to be known at the new address too.
func theLine(t testing.TB, g *target) *line {
	t.Helper()
	addressOf := func() string {
		c, err := connections.Connection(g.id)
		if err != nil {
			t.Fatal(err)
		}
		return net.JoinHostPort(c.Options["host"], c.Options["port"])
	}
	key, isSSH, _ := connections.TrustedKey(addressOf())
	l := overLine(t, g)
	if key.Address = addressOf(); isSSH {
		if err := connections.Trust(key); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

var limitedServers = map[string]server{
	"sftp":   {func(t testing.TB) *target { g, _ := sftpServer(t, testssh.Config{}); return g }, 0.03, 1_000_000, 0},
	"ftp":    {func(t testing.TB) *target { return ftpServer(t, ftpConfig{}) }, 0.01, 3_000_000, 4_000_000},
	"webdav": {func(t testing.TB) *target { return webDAV(t, nil) }, 0.01, 3_000_000, 0},
	"smb":    {func(t testing.TB) *target { return smbShare(t, "data", nil) }, 0.02, 3_000_000, 0},
	"s3":     {func(t testing.TB) *target { g, _ := objectStore(t, nil); return g }, 0.01, 3_000_000, 0},
	"s3 in parts": {func(t testing.TB) *target {
		g, _ := objectStore(t, map[string]string{"chunk_size": "5Mi", "upload_cutoff": "5Mi"})
		return g
	}, 0.01, 12_000_000, 0},
}

// wantCounted compares the line with what has kept the limits. least is how much content has to be among it.
func wantCounted(t *testing.T, what string, l *line, passed func(pace.Way) int64, on server, leastUp, leastDown int64) {
	t.Helper()
	const talk = 60_000 // sign-ins, lists, headers
	for _, way := range []struct {
		name        string
		on, by      int64
		leastPassed int64
	}{{"up", l.up.Load(), passed(pace.Up), leastUp}, {"down", l.down.Load(), passed(pace.Down), leastDown}} {
		if way.by < way.leastPassed {
			t.Errorf("%s: only %d bytes have kept the limit %s, and there were %d of content", what, way.by, way.name, way.leastPassed)
		}
		if other := way.on - way.by; float64(other) > talk+float64(on.vain)+on.overhead*float64(way.on) || float64(-other) > on.overhead*float64(way.on)+1000 {
			t.Errorf("%s: %d bytes went %s over the line, and %d have kept the limit", what, way.on, way.name, way.by)
		}
	}
}

func TestEveryWayKeepsTheLimits(t *testing.T) {
	for name, server := range limitedServers {
		t.Run(name, func(t *testing.T) {
			size := int64(server.size)
			content := bytesOf(server.size)
			files, disk := New(runtime), localDisk(t)
			disk.write("film", content)
			ways := map[string]func(t *testing.T, g *target) (up, down int64){
				"an upload with its proof": func(t *testing.T, g *target) (int64, int64) {
					r := copyTo(t, files, disk.at("film"), g.at("copy"))
					g.wantFile(t, "copy", content)
					if r.Verified == "readback" {
						return size, size
					}
					return size, 0
				},
				"a download": func(t *testing.T, g *target) (int64, int64) {
					g.write("film", content)
					copyTo(t, files, g.at("film"), disk.at("from "+g.id))
					disk.wantFile(t, "from "+g.id, content)
					return 0, size
				},
				"a program reads": func(t *testing.T, g *target) (int64, int64) {
					g.write("film", content)
					seen, err := files.Stat(t.Context(), g.at("film"))
					if err != nil {
						t.Fatal(err)
					}
					s, _, err := files.Open(t.Context(), g.at("film"), seen, 0)
					if err != nil {
						t.Fatal(err)
					}
					defer s.Close()
					if got, err := readAll(s); err != nil || got != content {
						t.Error("the program has got other bytes")
					}
					return 0, size
				},
				"a program reads the end": func(t *testing.T, g *target) (int64, int64) {
					g.write("film", content)
					seen, err := files.Stat(t.Context(), g.at("film"))
					if err != nil {
						t.Fatal(err)
					}
					s, _, err := files.Open(t.Context(), g.at("film"), seen, size-400_000)
					if err != nil {
						t.Fatal(err)
					}
					defer s.Close()
					if got, err := readAll(s); err != nil || got != content[size-400_000:] {
						t.Error("the program has got other bytes")
					}
					return 0, 400_000
				},
				"a file is read at once": func(t *testing.T, g *target) (int64, int64) {
					g.write("film", content)
					if got, _, err := files.Whole(t.Context(), g.at("film"), size+1); err != nil || string(got) != content {
						t.Errorf("%d bytes, %v", len(got), err)
					}
					return 0, size
				},
				"a comparison": func(t *testing.T, g *target) (int64, int64) {
					g.write("film", content)
					seen, err := files.Stat(t.Context(), g.at("film"))
					if err != nil {
						t.Fatal(err)
					}
					if _, err := files.SHA256(t.Context(), g.at("film"), seen); err != nil {
						t.Error(err)
					}
					return 0, size
				},
			}
			for what, do := range ways {
				t.Run(what, func(t *testing.T) {
					g := server.start(t)
					l := theLine(t, g)
					passed := limited(t, 1<<30, 1<<30)
					up, down := do(t, g)
					wantCounted(t, what, l, passed, server, up, down)
				})
			}
		})
	}
}

// Through an encrypted folder, and from one server to another: each byte counts once in each direction.
func TestBetweenServersKeepsTheLimits(t *testing.T) {
	const size = 2_000_000
	content := bytesOf(size)
	files := New(runtime)
	from, to := limitedServers["sftp"].start(t), limitedServers["webdav"].start(t)
	from.write("film", content)
	first, second := theLine(t, from), theLine(t, to)
	sealed := encrypted(t, to)
	sealed.write("before", "")
	passed := limited(t, 1<<30, 1<<30)
	r := copyTo(t, files, from.at("film"), sealed.at("film"))
	both := &line{}
	both.up.Store(first.up.Load() + second.up.Load())
	both.down.Store(first.down.Load() + second.down.Load())
	down := int64(size)
	if r.Verified == "readback" {
		down *= 2
	}
	wantCounted(t, "from one server to another", both, passed, limitedServers["sftp"], size, down)
	if passed(pace.Up) > size*101/100 {
		t.Errorf("%d bytes count as sent", passed(pace.Up))
	}
}

func TestOldVersionsKeepTheLimits(t *testing.T) {
	const size = 6_000_000
	content := bytesOf(size)
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("film", content)
	server.Put("film", "new")
	files, folder, l := New(runtime), filepath.ToSlash(t.TempDir()), theLine(t, g)
	found, err := files.Versions(t.Context(), g.at("film"))
	if err != nil || len(found.Versions) != 2 {
		t.Fatalf("%+v, %v", found, err)
	}
	passed := limited(t, 1<<30, 1<<30)
	if _, err := files.SaveVersion(t.Context(), Saving{At: g.at("film"), Version: found.Versions[1].ID, Folder: inBuiltIn(folder), Name: "film"}); err != nil {
		t.Fatal(err)
	}
	wantCounted(t, "an old version", l, passed, limitedServers["s3"], 0, size)
}

// What stays on this computer has no limit.
func TestNoLimitOnThisComputer(t *testing.T) {
	files, disk := New(runtime), localDisk(t)
	disk.write("film", bytesOf(200_000))
	sealed := encrypted(t, disk)
	sealed.write("before", "")
	passed := limited(t, wire.LeastUp, wire.LeastDown)
	copyTo(t, files, disk.at("film"), disk.at("copy"))
	copyTo(t, files, disk.at("film"), sealed.at("sealed"))
	if up, down := passed(pace.Up), passed(pace.Down); up != 0 || down != 0 {
		t.Errorf("%d and %d bytes count", up, down)
	}
}

// Lists, looks and sign-ins do not wait, whatever is in the line.
func TestQuestionsDoNotWait(t *testing.T) {
	for name, server := range limitedServers {
		t.Run(name, func(t *testing.T) {
			g := server.start(t)
			for i := range 200 {
				g.write(fmt.Sprintf("a file with a long name, number %d", i), "x")
			}
			files := New(runtime)
			ask := func() {
				t.Helper()
				if l, err := runtime.List(t.Context(), g.id, ""); err != nil || len(l.Entries) != 200 {
					t.Errorf("%d entries, %v", len(l.Entries), err)
				}
				if _, err := files.Stat(t.Context(), g.at("a file with a long name, number 7")); err != nil {
					t.Error(err)
				}
			}
			passed := limited(t, wire.LeastUp, wire.LeastDown)
			ask()
			if up, down := passed(pace.Up), passed(pace.Down); up != 0 || down != 0 {
				t.Errorf("questions count: %d bytes up and %d down", up, down)
			}
			owe := runtime.Pacer().Flow(pace.Who{IsAwaited: true})
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			for range 5 {
				go func() { _ = owe.Take(ctx, pace.Down, 1<<30, nil) }() // for hours
				go func() { _ = owe.Take(ctx, pace.Up, 1<<30, nil) }()
			}
			eventually(t, "nobody is in the line", func() bool { return passed(pace.Up) > 0 && passed(pace.Down) > 0 })
			ask()
		})
	}
}

// The end of a call ends its wait, and nothing of an upload stays at work.
func TestPauseDoesNotWaitForItsTurn(t *testing.T) {
	for name, server := range limitedServers {
		for _, way := range []string{"up", "down"} {
			t.Run(name+" "+way, func(t *testing.T) {
				files, disk, g := New(runtime), localDisk(t), server.start(t)
				from, to := disk, g
				if way == "down" {
					from, to = g, disk
				}
				from.write("film", bytesOf(server.size))
				limited(t, wire.LeastUp, wire.LeastDown)
				ctx, pause := context.WithCancelCause(t.Context())
				u, done, why := newUpload(t, files, from.at("film"), to.at("copy")), make(chan error, 1), errors.New("paused")
				go func() { _, err := files.Upload(ctx, u, ignore); done <- err }()
				eventually(t, "nothing waits for its turn", func() bool {
					flow := runtime.Pacer().Flow(pace.Who{})
					way := map[string]pace.Way{"up": pace.Up, "down": pace.Down}[way]
					return flow.Likely(way) < runtime.Pacer().Rate(way) // somebody else wants something
				})
				pause(why)
				awaited := make(chan struct{})
				go func() { <-done; close(awaited) }()
				awaits(t, "the pause", awaited)
				if err := files.Discard(t.Context(), u); err != nil && !errors.As(err, new(*queue.Refused)) {
					t.Errorf("Discard: %v", err)
				}
				givesAllBack(t, files)
			})
		}
	}
}

// A pause is the end, and no broken connection after which somebody asks once more. Over FTP, rclone does not even close the connection for that content,
// so a server with a few of them would have lost one with each pause, and on Windows nobody could delete the file.
func TestPauseAsksForNothingMore(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	g := ftpServer(t, ftpConfig{before: func(command, _ string) string {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, command)
		return ""
	}})
	files, disk := New(runtime), localDisk(t)
	g.write("film", bytesOf(3_000_000))
	limited(t, 0, wire.LeastDown)
	ctx, pause := context.WithCancelCause(t.Context())
	u, moves, done := newUpload(t, files, g.at("film"), disk.at("copy")), make(chan struct{}), make(chan struct{})
	begins := sync.OnceFunc(func() { close(moves) })
	go func() {
		defer close(done)
		_, _ = files.Upload(ctx, u, func(p queue.Progress) {
			if p.Bytes > 0 {
				begins()
			}
		})
	}()
	awaits(t, "the copy", moves)
	pause(errors.New("paused"))
	awaits(t, "the pause", done)
	if err := files.Discard(t.Context(), u); err != nil && !errors.As(err, new(*queue.Refused)) { // it waits for all that the upload still does
		t.Errorf("Discard: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	reads := slices.DeleteFunc(slices.Clone(asked), func(command string) bool { return command != "RETR" })
	if len(reads) != 1 {
		t.Errorf("the server was asked for the file %d times: %v", len(reads), asked)
	}
}

// A server hears something all the time, and so does whoever looks at the copy: nothing on the way collects a large part first. Without a limit
// the whole file would be there before anybody looks.
func TestSlowCopyShowsHowFarItIs(t *testing.T) {
	for name, server := range limitedServers {
		for _, way := range []string{"up", "down"} {
			t.Run(name+" "+way, func(t *testing.T) {
				files, disk, g := New(runtime), localDisk(t), server.start(t)
				from, to := disk, g
				if way == "down" {
					from, to = g, disk
				}
				from.write("film", bytesOf(server.size))
				limited(t, wire.LeastDown, wire.LeastDown)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				l := theLine(t, g)
				u, shown, done := newUpload(t, files, from.at("film"), to.at("copy")), make(chan int64, 1000), make(chan struct{})
				go func() {
					defer close(done)
					_, _ = files.Upload(ctx, u, func(p queue.Progress) {
						if p.Bytes > 0 {
							select {
							case shown <- p.Bytes:
							default:
							}
						}
					})
				}()
				next := func() int64 {
					select {
					case n := <-shown:
						return n
					case <-time.After(30 * time.Second):
						t.Fatal("the copy does not say how far it is")
						return 0
					}
				}
				for last := range 3 {
					n := next()
					if most := int64(last+1) * 150_000; n > most { // the most that comes in three seconds
						t.Errorf("look %d shows %d bytes", last, n)
					}
				}
				// What is shown as sent is on the line. A large part that is collected first would not be.
				if way == "up" {
					for {
						n := next()
						if n < 100_000 {
							continue
						}
						if sent := l.up.Load(); sent < n-40_000 { // SFTP sends 32 KiB at a time
							t.Errorf("%d bytes are shown as sent, and %d were on the line", n, sent)
						}
						break
					}
				}
				stop()
				<-done
				_ = files.Discard(t.Context(), u)
			})
		}
	}
}

// Over SMB, each part of a file is a request, and the next one waits for the answer. If they are small, a server far away is slow, without a limit and
// with a high one.
func TestRequestsOverSMBAreLarge(t *testing.T) {
	const size, read, write = 8_000_000, 0x08, 0x09
	content := bytesOf(size)
	for _, limit := range []int64{0, 1 << 30} {
		var reads, writes atomic.Int32
		address, _ := startSMB(t)
		proxy := &smbProxy{request: func(p smbPacket) bool {
			switch p.command() {
			case read:
				reads.Add(1)
			case write:
				writes.Add(1)
			}
			return true
		}}
		g, disk, files := smbShareAt(t, "data", proxy.listen(t, address), nil), localDisk(t), New(runtime)
		limited(t, limit, limit)
		disk.write("film", content)
		copyTo(t, files, disk.at("film"), g.at("film"))
		g.wantFile(t, "film", content)
		if n := writes.Swap(0); n > size>>18 { // half of that would do, but a slow computer is slow in the middle too
			t.Errorf("limit %d: %d requests to write %d bytes", limit, n, size)
		}
		reads.Store(0)
		copyTo(t, files, g.at("film"), disk.at("copy"))
		disk.wantFile(t, "copy", content)
		if n := reads.Load(); n > size>>18 {
			t.Errorf("limit %d: %d requests to read %d bytes", limit, n, size)
		}
		if limit > 0 {
			continue
		}
		limited(t, wire.LeastUp, 0) // a limit for the other way changes nothing
		reads.Store(0)
		copyTo(t, files, g.at("film"), disk.at("copy beside a limit up"))
		if n := reads.Load(); n > size>>18 {
			t.Errorf("a limit for what goes out: %d requests to read %d bytes", n, size)
		}
		limited(t, 0, 400_000)
		disk.write("small", content[:1_000_000])
		writes.Store(0)
		copyTo(t, files, disk.at("small"), g.at("small")) // and then it comes back for the proof
		if n := writes.Load(); n > 4 {
			t.Errorf("a limit for what comes: %d requests to write a megabyte", n)
		}
	}
}

// Some services get 48 MiB at once, and some take the hash of a whole file before they send any of it. While the source is read for that, the time limit
// of the copy begins anew, and it ends when nothing happens any more.
func TestCollectingIsNoSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := rcl.WithLimit(accounting.WithStatsGroup(t.Context(), "collecting"), time.Minute)
		defer cancel()
		var last queue.Progress
		stop := follow(ctx, 1_000_000, (*resumed)(nil).there, func(int64) int64 { return 0 }, func(p queue.Progress) { last = p })
		for range 300 {
			accounting.Stats(ctx).Bytes(1000)
			time.Sleep(time.Second)
		}
		if ctx.Err() != nil {
			t.Errorf("the copy has ended while its source was read: %v", context.Cause(ctx))
		}
		time.Sleep(time.Minute)
		if ctx.Err() == nil {
			t.Error("a copy that hangs goes on")
		}
		if stop(); last.Bytes != 0 || last.Read != 300_000 {
			t.Errorf("the queue has heard %+v", last)
		}
	})
}

// Whoever opens a large file while others need all of a slow line has its first bytes soon, and not after a part that takes minutes.
func TestOpenBesideALimit(t *testing.T) {
	for name, server := range limitedServers {
		t.Run(name, func(t *testing.T) {
			files, g := New(runtime), server.start(t)
			content := bytesOf(server.size)
			g.write("film", content)
			seen, err := files.Stat(t.Context(), g.at("film"))
			if err != nil {
				t.Fatal(err)
			}
			passed := limited(t, 0, wire.LeastDown)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			for range 8 { // copies and programs, for hours
				go func() { _ = runtime.Pacer().Flow(pace.Who{}).Take(ctx, pace.Down, 1<<30, nil) }()
				go func() { _ = runtime.Pacer().Flow(pace.Who{IsAwaited: true}).Take(ctx, pace.Down, 1<<30, nil) }()
			}
			eventually(t, "nobody is in the line", func() bool { return passed(pace.Down) > 0 })
			s, _, err := files.Open(t.Context(), g.at("film"), seen, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			part := make([]byte, 128<<10)
			if n, err := s.Read(part); err != nil || n == 0 || n > 64<<10 || string(part[:n]) != content[:n] {
				t.Errorf("the first read brings %d bytes, %v", n, err)
			}
		})
	}
}

// A file whose size nobody knows is read at once, and the program waits for all of it. It does not wait for a limit longer than it can.
func TestWholeFileBesideALimit(t *testing.T) {
	was := opensWithin
	opensWithin = 200 * time.Millisecond
	t.Cleanup(func() { opensWithin = was })
	files, g := New(runtime), webDAV(t, nil)
	content := bytesOf(3_000_000) // a minute with the lowest limit, and hours behind the others
	g.write("film", content)
	limited(t, 0, wire.LeastDown)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	for range 8 {
		go func() { _ = runtime.Pacer().Flow(pace.Who{IsAwaited: true}).Take(ctx, pace.Down, 1<<30, nil) }()
	}
	asking, enough := context.WithTimeout(t.Context(), 20*time.Second)
	defer enough()
	if got, _, err := files.Whole(asking, g.at("film"), 10_000_000); err != nil || string(got) != content {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

// The time in the line does not make a proof old. Through a lens, each part of a file that takes longer than ten seconds counts as a time without the
// server, and after three such readings the proof of a good copy failed.
func TestLimitMakesNoProofOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := pace.New()
		p.Set(0, 2_000)
		flow := p.Flow(pace.Who{})
		ctx := pace.WithFlow(t.Context(), flow)
		content := strings.NewReader(bytesOf(200_000))
		file := &watched{hasParts: true, flow: flow, Reader: readerFunc(func(b []byte) (int, error) { // as a lens fills a block
			n, err := io.ReadFull(content, b)
			return n, errors.Join(flow.Take(ctx, pace.Down, n, nil), err)
		})}
		begun := time.Now()
		for range 3 {
			if _, err := file.Read(make([]byte, 64<<10)); err != nil {
				t.Fatal(err)
			}
		}
		if took := time.Since(begun); file.wasAway || took < time.Minute {
			t.Errorf("after %v, it was away: %v", took, file.wasAway)
		}
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// A compress gives far more than it reads from the server. If that counted, a copy would have a small part of the speed that somebody has set.
func TestLensCountsWhatItReads(t *testing.T) {
	const size = 5_000_000
	below := webDAV(t, nil)
	packed := throughRclone(t, connect(t, "compress", "", map[string]string{"remote": below.id + ":"}))
	content := strings.Repeat("0123456789abcdef", size/16)
	packed.write("film", content)
	l := theLine(t, below)
	runtime.Invalidate(packed.id)
	runtime.Invalidate(below.id)
	files, disk := New(runtime), localDisk(t)
	passed := limited(t, 1<<30, 1<<30)
	copyTo(t, files, packed.at("film"), disk.at("film"))
	disk.wantFile(t, "film", content)
	if came, counted := l.down.Load(), passed(pace.Down); came > size/5 || counted > came || counted < came/2 {
		t.Errorf("%d bytes have come, and %d count", came, counted)
	}
}
