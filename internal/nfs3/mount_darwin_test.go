package nfs3_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// noter is a listener that writes down what the system sends, and can cut its connections.
type noter struct {
	net.Listener
	mu    sync.Mutex
	conns []*noted
	calls [][]byte
}

type noted struct {
	net.Conn
	n    *noter
	left []byte
}

func (n *noter) Accept() (net.Conn, error) {
	conn, err := n.Listener.Accept()
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	c := &noted{Conn: conn, n: n}
	n.conns = append(n.conns, c)
	return c, nil
}

func (c *noted) Read(b []byte) (int, error) {
	size, err := c.Conn.Read(b)
	c.n.mu.Lock()
	defer c.n.mu.Unlock()
	for c.left = append(c.left, b[:size]...); len(c.left) >= 4; {
		end := 4 + int(binary.BigEndian.Uint32(c.left)&^(1<<31))
		if len(c.left) < end {
			break
		}
		c.n.calls = append(c.n.calls, bytes.Clone(c.left[4:end]))
		c.left = c.left[end:]
	}
	return size, err
}

// cut ends all connections, as a computer that sleeps for a while can.
func (n *noter) cut() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.conns {
		_ = c.Conn.Close()
	}
	n.conns = nil
}

// all returns the calls so far, with their program and procedure as a name.
func (n *noter) all() (names []string, calls [][]byte) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, call := range n.calls {
		if len(call) >= 24 {
			number := func(i int) uint32 { return binary.BigEndian.Uint32(call[i:]) }
			names, calls = append(names, fmt.Sprintf("%d.%d.%d", number(12), number(16), number(20))), append(calls, call)
		}
	}
	return names, calls
}

// The client of macOS, with all that it does: the only test that knows how that speaks. The log has one call of each kind, for a file like
// testdata/libnfs.txt, and what macOS does where no text says it.
func TestClientOfMacOS(t *testing.T) {
	testssh.NeedMounts(t)
	t.Run("over TCP", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		tryMacOS(t, l, "127.0.0.1:/some-word", fmt.Sprintf("tcp,port=%d,mountport=%d", port, port), t.Fatalf)
	})
	// The manual says nothing of this, but the source does. With a socket in a folder of the user, no other user of the computer could even
	// connect.
	t.Run("over a socket in a folder", func(t *testing.T) {
		folder, err := os.MkdirTemp("/tmp", "fb-") // short, because the path of a socket has 103 bytes at most
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(folder)
		path := filepath.Join(folder, "nfs")
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		tryMacOS(t, l, "<>:/some-word", fmt.Sprintf("proto=ticotsord,port=%s,mountport=%s", path, path), t.Skipf)
	})
}

// tryMacOS mounts a tree and lets programs work in it. refused is for when mount_nfs does not take it. No call of this process goes to the
// mount: a program can be ended if nobody answers it.
func tryMacOS(t *testing.T, raw net.Listener, from, options string, refused func(string, ...any)) {
	large := strings.Repeat("0123456789abcdef", 400_000)
	files := map[string]string{"hello.txt": "hello\n", "large": large, "slow": "slow\n", "NFC \u00e9": "c", "NFD e\u0301": "d", "folder/in it": "x", "empty/": ""}
	for i := range 3000 {
		files[fmt.Sprintf("many/a name that is not short %04d", i)] = "x"
	}
	tree := nfs3test.NewTree(files)
	tree.Path = "/some-word"
	var mu sync.Mutex
	counts := map[string]int{}
	var hook func(call, name string) error
	unmounted := make(chan string, 10)
	tree.Before = func(_ context.Context, call, name string) error {
		if call == "Unmounted" {
			unmounted <- name
		}
		mu.Lock()
		counts[call]++
		run := hook
		mu.Unlock()
		if run != nil {
			return run(call, name)
		}
		return nil
	}
	during := func(run func(call, name string) error) {
		mu.Lock()
		defer mu.Unlock()
		hook = run
	}

	l := &noter{Listener: raw}
	log := &faults{}
	s := nfs3.Serve(l, tree, slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer s.Close()

	at := filepath.Join(t.TempDir(), "mount")
	if err := os.Mkdir(at, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(limit time.Duration, program string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		c := exec.CommandContext(ctx, program, args...)
		c.WaitDelay = time.Second
		out, err := c.CombinedOutput()
		if ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
		return string(out), err
	}
	options = "vers=3,soft,intr,dumbtimer,timeo=50,retrans=3,deadtimeout=30,nobrowse,rsize=1048576,wsize=1048576," + options
	if out, err := run(30*time.Second, "/sbin/mount_nfs", "-o", options, from, at); err != nil {
		refused("mount_nfs -o %s %s: %v: %s", options, from, err, out)
	}
	if out, err := run(10*time.Second, "/sbin/mount"); err == nil {
		for line := range strings.Lines(out) {
			if strings.Contains(line, "some-word") {
				t.Logf("the table of mounts has %s", line)
			}
		}
	}
	isMounted := true
	defer func() {
		if isMounted {
			out, err := run(30*time.Second, "/sbin/umount", "-f", at)
			t.Logf("umount -f: %v %s", err, out)
		}
	}()

	// sh runs a line of a shell in the mount.
	sh := func(line string) string {
		t.Helper()
		begin := time.Now()
		out, err := run(40*time.Second, "/bin/sh", "-c", "cd \"$0\" && "+line, at)
		if err != nil {
			t.Errorf("%s: %v after %v: %.500s", line, err, time.Since(begin), out)
		}
		return out
	}
	is := func(line, want string) {
		t.Helper()
		if got := sh(line); got != want {
			t.Errorf("%s: got %.300q, want %.300q", line, got, want)
		}
	}
	is("cat hello.txt", "hello\n")
	is("LC_ALL=C ls", "NFC \u00e9\nNFD e\u0301\nempty\nfolder\nhello.txt\nlarge\nmany\nslow\n")
	is("shasum -a 256 < large", fmt.Sprintf("%x  -\n", sha256.Sum256([]byte(large))))
	is("ls many | wc -l | tr -d ' '", "3000\n")
	is("ls -l many | tail -1 | cut -c1-10", "-rw-r--r--\n")
	is("cat 'folder/in it' 'folder/../hello.txt'", "xhello\n")
	is("cat nothing 2>&1 || true", "cat: nothing: No such file or directory\n")
	for _, line := range []string{"cat 'NFC \u00e9'", "cat 'NFC e\u0301'", "cat 'NFD \u00e9'", "cat 'NFD e\u0301'"} {
		out, err := run(20*time.Second, "/bin/sh", "-c", "cd \"$0\" && "+line, at)
		t.Logf("%+q: %q, %v", line, out, err)
	}

	is("cp large copy && cmp large copy && echo same", "same\n")
	is("echo new > new.txt && echo more >> new.txt && cat new.txt", "new\nmore\n")
	is("mkdir made && mv new.txt made/other.txt && ls made", "other.txt\n")
	is("ln -s made/other.txt link && cat link && readlink link", "new\nmore\nmade/other.txt\n")
	is("ln made/other.txt hard && chmod 600 hard && stat -f '%Lp %l' hard", "600 2\n")
	is("touch -t 202001020304.05 hard && stat -f %Sm -t %Y%m%d%H%M%S hard", "20200102030405\n")
	is("rm hard link made/other.txt && rmdir made && ls -d made 2>&1 || true", "ls: made: No such file or directory\n")
	sh("df . && ls -la . && touch -c hello.txt")

	// "Ask again": how long does it wait, and does the program get the right bytes in the end?
	var times []time.Time
	during(func(call, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		if call == "Read" {
			if times = append(times, time.Now()); len(times) <= 3 {
				return nfs3.ErrJukebox
			}
		}
		return nil
	})
	is("cat slow", "slow\n")
	during(nil)
	mu.Lock()
	for i := range len(times) - 1 {
		t.Logf("asked again after %v", times[i+1].Sub(times[i]).Round(time.Millisecond))
	}
	mu.Unlock()

	// The connection breaks while the server removes a file, and it has done that already. The program must not hear that the file does not exist.
	mu.Lock()
	before := counts["Remove"]
	mu.Unlock()
	var once sync.Once
	during(func(call, _ string) error {
		if call == "Remove" {
			once.Do(func() {
				l.cut()
				time.Sleep(time.Second)
			})
		}
		return nil
	})
	is("rm copy && echo removed", "removed\n")
	during(nil)
	mu.Lock()
	t.Logf("the handler was asked %d times to remove the file", counts["Remove"]-before)
	mu.Unlock()
	is("shasum -a 256 < large", fmt.Sprintf("%x  -\n", sha256.Sum256([]byte(large))))

	if out, err := run(30*time.Second, "/sbin/umount", at); err != nil {
		t.Errorf("umount: %v: %s", err, out)
	} else {
		isMounted = false
		select {
		case path := <-unmounted:
			// Over a socket, the client looks for the path behind the first slash, and that is in the name of the socket: "/tmp/fb-1/nfs>:/some-word".
			if path != tree.Path && !strings.HasSuffix(path, ">:"+tree.Path) {
				t.Errorf("the client gives %q back", path)
			}
		case <-time.After(5 * time.Second):
			t.Error("the client has not said that it is gone")
		}
	}
	if text := log.taken(); text != "" {
		t.Errorf("the server has said: %s", text)
	}

	names, calls := l.all()
	seen, twice := map[string]int{}, map[string]string{}
	for i, name := range names {
		if seen[name]++; seen[name] == 1 && len(calls[i]) < 1024 {
			t.Logf("%s %s", name, hex.EncodeToString(calls[i]))
		}
		xid := string(calls[i][:4])
		if twice[xid] == name {
			t.Logf("%s has come twice with the same number", name)
		}
		twice[xid] = name
	}
	for _, name := range slices.Sorted(maps.Keys(seen)) {
		t.Logf("%s: %d times", name, seen[name])
	}
}
