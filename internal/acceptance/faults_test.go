//go:build unix

package acceptance

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// hooks step in when a server in memory does something for the engine. They can be set while
// the server runs.
type hooks struct {
	mu      sync.Mutex
	read    func(path string, offset int64) error
	write   func(path string, offset int64, data []byte) error
	command func(method, path, target string, do func() error) error
}

func (h *hooks) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

func hookedServer(t *testing.T) (*testssh.Server, *hooks) {
	h := &hooks{}
	return testssh.Start(t, testssh.Config{
		OnRead: func(path string, offset int64) error {
			h.mu.Lock()
			read := h.read
			h.mu.Unlock()
			if read == nil {
				return nil
			}
			return read(path, offset)
		},
		OnWrite: func(path string, offset int64, data []byte) error {
			h.mu.Lock()
			write := h.write
			h.mu.Unlock()
			if write == nil {
				return nil
			}
			return write(path, offset, data)
		},
		OnCommand: func(method, path, target string, do func() error) error {
			h.mu.Lock()
			command := h.command
			h.mu.Unlock()
			if command == nil {
				return do()
			}
			return command(method, path, target, do)
		},
	}), h
}

// slowly makes every write take some time, so that a test can do something meanwhile.
func slowly(string, int64, []byte) error {
	time.Sleep(5 * time.Millisecond)
	return nil
}

// folder writes n files with some hundred kilobytes to a new folder on the disk.
func folder(t *testing.T, n int) (root string, want map[string]string) {
	t.Helper()
	root, want = t.TempDir(), map[string]string{"files/": ""}
	random := rand.NewChaCha8([32]byte{1})
	if err := plain.Mkdir(filepath.Join(root, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		data := make([]byte, 200_000+i)
		random.Read(data)
		name := fmt.Sprintf("files/%03d", i)
		want[name] = string(data)
		if err := plain.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, want
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := plain.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return string(data)
}

// halfWay waits until some files have arrived and others have not.
func (e *engine) halfWay(id string, files int64) {
	e.t.Helper()
	t := e.await(id, "half-way", func(t wire.Transfer) bool { return t.Files.Done >= files || t.State == wire.TransferFinished })
	if t.State == wire.TransferFinished || t.Files.Done == t.Files.Total {
		e.t.Fatalf("not in the middle of a copy: %+v", t)
	}
}

func (e *engine) noAttempts(id string) {
	e.t.Helper()
	for _, item := range e.items(id, "") {
		if item.Attempts != 0 {
			e.t.Errorf("it has cost an attempt: %+v", item)
		}
	}
}

func isWaiting(t wire.Transfer) bool { return t.State == wire.TransferWaiting }

// A server that says nothing any more stops its own transfer only, and a user can still do
// everything with it.
func TestFrozenServerDuringACopy(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 40)
	server, h := hookedServer(t)
	h.set(func() { h.write = slowly })
	from, to := e.add("local", source, nil), e.addTrusted(server)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	e.halfWay(id, 5)
	server.Freeze()

	target := t.TempDir()
	begin := time.Now()
	e.complete(e.copy("", wire.Location{Connection: e.add("local", target, nil)}, wire.Location{Connection: from}))
	if took := time.Since(begin); took > 20*time.Second {
		t.Errorf("the other transfer took %v", took)
	}
	wantTree(t, target, readTree(t, source))
	for _, action := range []struct {
		name  string
		state wire.TransferState
	}{{"/pause", wire.TransferPaused}, {"/resume", wire.TransferActive}} {
		begin := time.Now()
		if got := e.transfer(http.MethodPost, id, action.name); got.State != action.state && got.State != wire.TransferWaiting {
			t.Errorf("after %s: %+v", action.name, got)
		}
		if took := time.Since(begin); took > time.Second {
			t.Errorf("%s took %v", action.name, took)
		}
	}
	server.Unfreeze()
	e.complete(id)
	compareTrees(t, "the server", server.Tree("/"), want)
}

// cable is the network between the engine and a server.
type cable struct {
	net.Listener

	mu     sync.Mutex
	cut    bool
	conns  map[net.Conn]bool
	seen   func(way net.Conn, sent []byte) // is asked by one connection after the other about everything that goes to the server
	came   func(n int)                     // hears how much comes back
	frozen chan struct{}                   // nothing gets to the server until it is closed; nil if everything does
}

func newCable(t *testing.T, server *testssh.Server) *cable {
	c := &cable{Listener: listen(t), conns: map[net.Conn]bool{}}
	c.lead(c.Listener, server.Addr())
	t.Cleanup(func() { c.setCut(true) })
	return c
}

// lead makes the cable carry what arrives at one address to another one.
func (c *cable) lead(from net.Listener, to string) {
	go func() {
		for {
			in, err := from.Accept()
			if err != nil {
				return
			}
			go c.join(in, to)
		}
	}()
}

// toServer gets what goes to the server on one way through the cable.
type toServer struct {
	c   *cable
	way net.Conn
}

func (s toServer) Write(sent []byte) (int, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	for s.c.frozen != nil {
		frozen := s.c.frozen
		s.c.mu.Unlock()
		<-frozen
		s.c.mu.Lock()
	}
	if s.c.seen != nil {
		s.c.seen(s.way, sent)
	}
	return len(sent), nil
}

func (c *cable) join(in net.Conn, to string) {
	defer in.Close()
	out, err := net.Dial("tcp", to)
	if err != nil {
		return
	}
	defer out.Close()
	c.mu.Lock()
	if c.cut {
		c.mu.Unlock()
		return
	}
	c.conns[in], c.conns[out] = true, true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.conns, in)
		delete(c.conns, out)
	}()
	go func() {
		io.Copy(io.MultiWriter(toServer{c, in}, out), in)
		out.Close()
	}()
	io.Copy(io.MultiWriter(in, fromReal{c}), out)
}

// fromReal gets what comes back.
type fromReal struct{ c *cable }

func (s fromReal) Write(got []byte) (int, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.c.came != nil {
		s.c.came(len(got))
	}
	return len(got), nil
}

func (c *cable) setCut(cut bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = cut
	for conn := range c.conns {
		if cut {
			conn.Close()
		}
	}
}

// setFrozen lets every request wait on its way, as if the server stood still. Nobody hears that anything is wrong.
func (c *cable) setFrozen(isFrozen bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case isFrozen && c.frozen == nil:
		c.frozen = make(chan struct{})
	case !isFrozen && c.frozen != nil:
		close(c.frozen)
		c.frozen = nil
	}
}

func TestCutConnectionDuringACopy(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 120)
	server, h := hookedServer(t)
	h.set(func() { h.write = slowly })
	c := newCable(t, server)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	from, to := e.add("local", source, nil), e.addTrustedWith(options)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	for i := range 3 {
		e.halfWay(id, int64(5+10*i))
		c.setCut(true)
		c.setCut(false)
	}
	e.halfWay(id, 40)
	c.setCut(true)
	got := e.await(id, "waiting", isWaiting)
	// rclone opens connections one after the other, with longer pauses after each failure. So on a slow
	// computer, the first step can be out of time before it is its turn.
	if r := got.Reason; r == nil || r.Code != wire.CodeRemoteUnreachable && r.Code != wire.CodeRemoteTimeout || !r.Retryable {
		t.Errorf("the reason is %+v", r)
	}
	done := got.Files.Done
	time.Sleep(time.Second)
	if got := e.transfer(http.MethodGet, id, ""); got.Files.Done != done || got.Files.Failed != 0 {
		t.Errorf("without a connection: %+v", got)
	}
	c.setCut(false)
	h.set(func() { h.write = nil })
	e.complete(id) // by itself
	e.noAttempts(id)
	compareTrees(t, "the server", server.Tree("/"), want)
}

// When the password is changed at the server, a transfer waits, and goes on as soon as the user has
// entered the new one.
func TestPasswordChangesDuringACopy(t *testing.T) {
	t.Parallel()
	const wrong = "not-the-password-4711"
	e := start(t)
	e.secrets = append(e.secrets, wrong)
	source, want := folder(t, 40)
	server, h := hookedServer(t)
	h.set(func() { h.write = slowly })
	from, to := e.add("local", source, nil), e.addTrusted(server)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	e.halfWay(id, 5)

	// For the engine it is the same whether the server or the connection has another password.
	changed, err := e.change(to, wire.ConnectionChange{Options: map[string]string{"pass": wrong}})
	if err != nil {
		t.Fatal(err)
	}
	if changed.ID != to || changed.Options["pass"] != (wire.OptionValue{Set: true}) {
		t.Errorf("after the change: %+v", changed)
	}
	got := e.await(id, "waiting", isWaiting)
	if got.Reason == nil || got.Reason.Code != wire.CodeRemoteAuthFailed || got.Reason.Retryable {
		t.Fatalf("the reason is %+v", got.Reason)
	}
	time.Sleep(time.Second)
	// Four files were under way. Two can begin in the same moment, before the first is refused.
	if n := server.WrongPasswords(); n < 1 || n > 2 {
		t.Errorf("the wrong password was sent %d times", n)
	}

	h.set(func() { h.write = nil })
	if out, errOut, code := e.run(testssh.Password+"\n", "connections", "change", to, "--secret", "pass"); code != 0 || !strings.Contains(out, "Changed "+to) {
		t.Fatalf("connections change: code %d, %s%s", code, out, errOut)
	}
	e.complete(id) // by itself
	e.noAttempts(id)
	compareTrees(t, "the server", server.Tree("/"), want)

	// Another address would get the password.
	_, err = e.change(to, wire.ConnectionChange{Options: map[string]string{"host": "192.0.2.1"}, SameFiles: true})
	wantCode(t, err, wire.CodeSecretsRequired)
}

func TestServerKeyChangesDuringACopy(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 40)
	server, h := hookedServer(t)
	h.set(func() { h.write = slowly })
	from, to := e.add("local", source, nil), e.addTrusted(server)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	e.halfWay(id, 5)

	server.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoED25519))
	server.DropConnections()
	// The engine may first see a lost connection, and the key only with the next try.
	asks := func(t wire.Transfer) bool { return isWaiting(t) && t.Reason.Code == wire.CodeTrustRequired }
	got := e.await(id, "asking about the key", asks)
	if got.Reason.Details == nil || got.Reason.Details.Challenge == nil || got.Reason.Details.Challenge.OldFingerprint == "" {
		t.Fatalf("no question about a changed key: %+v", got.Reason)
	}
	challenge := got.Reason.Details.Challenge
	wantChallenge(t, e.trust(challenge, wire.DecisionAccept))
	time.Sleep(time.Second)
	if got := e.transfer(http.MethodGet, id, ""); !asks(got) {
		t.Errorf("without an answer: %+v", got)
	}
	if n := server.LoginAttemptsWithNewKeys(); n != 0 {
		t.Errorf("%d login attempts at a server with a changed key", n)
	}
	if err := e.trust(challenge, wire.DecisionReplace); err != nil {
		t.Fatal(err)
	}
	e.complete(id) // by itself
	e.noAttempts(id)
	compareTrees(t, "the server", server.Tree("/"), want)
}

// A disk or a network that changes data is noticed. One bad copy is made again; a file that
// never arrives as it was sent is not called done, and nothing of it stays.
func TestCorruptedUploads(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 6)
	server, h := hookedServer(t)
	var once sync.Once
	h.set(func() {
		h.write = func(_ string, offset int64, data []byte) error {
			// A temporary name does not tell which file it is, but the content does.
			switch {
			case offset == 0 && string(data[:100]) == want["files/002"][:100]:
				once.Do(func() { data[50] ^= 1 })
			case offset == 0 && string(data[:100]) == want["files/004"][:100]:
				data[50] ^= 1
			}
			return nil
		}
	})
	from, to := e.add("local", source, nil), e.addTrusted(server)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	got := e.finished(id)
	if got.Files != (wire.FileCounts{Total: 6, Done: 5, Failed: 1}) {
		t.Errorf("got %+v", got)
	}
	failed := e.items(id, wire.ItemFailed)
	if len(failed) != 1 || failed[0].Source.Path != "files/004" || failed[0].Error == nil || failed[0].Verified != "" {
		t.Errorf("failed: %+v", failed)
	}
	all := maps.Clone(want)
	delete(want, "files/004")
	compareTrees(t, "the server", server.Tree("/"), want)

	h.set(func() { h.write = nil })
	e.transfer(http.MethodPost, id, "/retry")
	e.complete(id)
	compareTrees(t, "the server after the retry", server.Tree("/"), all)
}

// A copy is one version of the file, never a mix of two.
func TestSourceChangesDuringTheCopy(t *testing.T) {
	t.Parallel()
	e := start(t)
	older, newer := strings.Repeat("old content ", 50_000), strings.Repeat("new content ", 50_000)

	t.Run("on a server", func(t *testing.T) {
		e.t = t
		server, h := hookedServer(t)
		server.WriteFile("/a.txt", older)
		target := t.TempDir()
		from, to := e.addTrusted(server), e.add("local", target, nil)
		var once sync.Once
		h.set(func() {
			h.read = func(_ string, offset int64) error {
				if offset > int64(len(older)/2) {
					once.Do(func() {
						time.Sleep(1100 * time.Millisecond) // a server tells the time in seconds
						server.Remove("/a.txt")             // this one gives only a new file a new time
						server.WriteFile("/a.txt", newer)
					})
				}
				return nil
			}
		})
		e.complete(e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from, Path: "a.txt"}))
		if got := readFile(t, filepath.Join(target, "a.txt")); got != newer {
			t.Errorf("%d bytes, a mix of both: %t", len(got), strings.Contains(got, "old") && strings.Contains(got, "new"))
		}
	})
	t.Run("on the disk", func(t *testing.T) {
		e.t = t
		server, h := hookedServer(t)
		source := t.TempDir()
		file := filepath.Join(source, "a.txt")
		if err := plain.WriteFile(file, []byte(older), 0o600); err != nil {
			t.Fatal(err)
		}
		from, to := e.add("local", source, nil), e.addTrusted(server)
		var once sync.Once
		h.set(func() {
			h.write = func(string, int64, []byte) error {
				once.Do(func() {
					if err := plain.WriteFile(file, []byte(newer), 0o600); err != nil {
						t.Error(err)
					}
				})
				return nil
			}
		})
		e.complete(e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from, Path: "a.txt"}))
		compareTrees(t, "the server", server.Tree("/"), map[string]string{"a.txt": newer})
	})
}

// A server has room for some of the files, and later for all of them.
func TestNoSpaceOnTheServer(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 10)
	server, h := hookedServer(t)
	room, used := int64(1_000_000), map[string]int64{} // guarded by mu
	var mu sync.Mutex
	h.set(func() {
		h.write = func(path string, offset int64, data []byte) error {
			mu.Lock()
			defer mu.Unlock()
			more := max(0, offset+int64(len(data))-used[path])
			if more > room {
				return errors.New("no space left on device")
			}
			used[path], room = used[path]+more, room-more
			return nil
		}
		h.command = func(method, path, _ string, do func() error) error {
			err := do()
			if method == "Remove" && err == nil {
				mu.Lock()
				defer mu.Unlock()
				room += used[path]
			}
			return err
		}
	})
	from, to := e.add("local", source, nil), e.addTrusted(server)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	got := e.finished(id)
	if got.Files.Done == 0 || got.Files.Failed == 0 || got.Files.Done+got.Files.Failed != 10 {
		t.Errorf("got %+v", got)
	}
	arrived := map[string]string{"files/": ""}
	for _, item := range e.items(id, wire.ItemDone) {
		arrived[item.Target.Path] = want[item.Source.Path]
	}
	compareTrees(t, "the full server", server.Tree("/"), arrived)
	mu.Lock()
	room = 1 << 40
	mu.Unlock()
	e.transfer(http.MethodPost, id, "/retry")
	e.complete(id)
	compareTrees(t, "the server after the retry", server.Tree("/"), want)
}

// What was copied before a cancellation stays, and nothing half-copied does. That is also so if
// the server does not answer at that moment, and if the engine is killed right afterwards.
func TestCancelledCopy(t *testing.T) {
	t.Parallel()
	for _, trouble := range []string{"none", "a frozen server", "a killed engine"} {
		t.Run(trouble, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			source, want := folder(t, 40)
			server, h := hookedServer(t)
			h.set(func() { h.write = slowly })
			from, to := e.add("local", source, nil), e.addTrusted(server)
			id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
			e.halfWay(id, 5)
			if trouble == "a frozen server" {
				server.Freeze()
			}
			begin := time.Now()
			got := e.transfer(http.MethodPost, id, "/cancel")
			if took := time.Since(begin); got.State != wire.TransferCancelled || took > time.Second {
				t.Errorf("after %v: %+v", took, got)
			}
			switch trouble {
			case "a frozen server":
				time.Sleep(time.Second)
				server.Unfreeze()
			case "a killed engine":
				e.stop(syscall.SIGKILL)
				e.launch()
			}
			// A file that is complete may still get its name.
			unsettled := func() bool {
				for _, state := range []wire.ItemState{wire.ItemCopying, wire.ItemVerifying, wire.ItemCommitting} {
					if len(e.items(id, state)) > 0 {
						return true
					}
				}
				for name := range server.Tree("/") {
					if strings.Contains(name, "fb-") {
						return true
					}
				}
				return false
			}
			for deadline := time.Now().Add(60 * time.Second); unsettled(); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("something half-copied stays: %+v", e.items(id, ""))
				}
			}
			got = e.transfer(http.MethodGet, id, "")
			if got.State != wire.TransferCancelled || len(got.Warnings) != 0 || got.Files.Done == got.Files.Total {
				t.Errorf("in the end: %+v", got)
			}
			arrived := map[string]string{"files/": ""}
			for _, item := range e.items(id, wire.ItemDone) {
				arrived[item.Target.Path] = want[item.Source.Path]
			}
			if int64(len(arrived)-1) != got.Files.Done {
				t.Errorf("%d files are done, but the transfer has %+v", len(arrived)-1, got.Files)
			}
			compareTrees(t, "the server", server.Tree("/"), arrived)
		})
	}
}

// Somebody else saves a file with the same name while the copy is on its way, at the latest
// when it is about to get its final name.
func TestNameThatAppearsDuringTheCopy(t *testing.T) {
	t.Parallel()
	e := start(t)
	content := strings.Repeat("copied ", 50_000)
	const theirs = "of somebody else"
	source := t.TempDir()
	if err := plain.WriteFile(filepath.Join(source, "a.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	from := e.add("local", source, nil)
	for _, moment := range []string{"while it is copied", "before it is renamed"} {
		for _, onConflict := range []string{wire.KeepBoth, wire.Skip} {
			t.Run("on a server "+moment+" "+onConflict, func(t *testing.T) {
				e.t = t
				server, h := hookedServer(t)
				var once sync.Once
				appear := func() { once.Do(func() { server.WriteFile("/a.txt", theirs) }) }
				h.set(func() {
					if moment == "while it is copied" {
						h.write = func(string, int64, []byte) error { appear(); return nil }
						return
					}
					h.command = func(method, _, _ string, do func() error) error {
						if strings.Contains(method, "Rename") {
							appear()
						}
						return do()
					}
				})
				got := e.finished(e.copy(onConflict, wire.Location{Connection: e.addTrusted(server)}, wire.Location{Connection: from, Path: "a.txt"}))
				want := map[string]string{"a.txt": theirs}
				if onConflict == wire.KeepBoth {
					want["a (2).txt"] = content
				}
				if got.Files.Done != int64(len(want)-1) || got.Files.Skipped != int64(2-len(want)) {
					t.Errorf("got %+v", got)
				}
				compareTrees(t, "the server", server.Tree("/"), want)
			})
		}
	}
	t.Run("on the disk", func(t *testing.T) {
		e.t = t
		server, h := hookedServer(t)
		server.WriteFile("/a.txt", content)
		target := t.TempDir()
		var once sync.Once
		h.set(func() {
			h.read = func(string, int64) error {
				once.Do(func() {
					if err := plain.WriteFile(filepath.Join(target, "a.txt"), []byte(theirs), 0o600); err != nil {
						t.Error(err)
					}
				})
				return nil
			}
		})
		from := e.addTrusted(server)
		got := e.finished(e.copy("", wire.Location{Connection: e.add("local", target, nil)}, wire.Location{Connection: from, Path: "a.txt"}))
		if got.Files.Done != 1 || len(got.Warnings) != 0 || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], `"a (2).txt"`) {
			t.Errorf("got %+v", got)
		}
		if entries, err := plain.ReadDir(target); err != nil || len(entries) != 2 {
			t.Errorf("%v, %v", entries, err)
		}
		if got := readFile(t, filepath.Join(target, "a.txt")); got != theirs {
			t.Errorf("the file of somebody else has %.40q", got)
		}
		if got := readFile(t, filepath.Join(target, "a (2).txt")); got != content {
			t.Errorf("the copy has %d bytes", len(got))
		}
	})
}

// What cannot be copied is named, and the command line tells it to a script.
func TestLinksAndPipesAreNotForgotten(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, target := t.TempDir(), t.TempDir()
	err := errors.Join(
		plain.Mkdir(filepath.Join(source, "docs"), 0o700),
		plain.WriteFile(filepath.Join(source, "docs", "a.txt"), []byte("content"), 0o600),
		plain.Symlink("a.txt", filepath.Join(source, "docs", "link")),
		plain.Symlink("nowhere", filepath.Join(source, "docs", "dead link")),
		plain.Mkfifo(filepath.Join(source, "docs", "pipe"), 0o600),
		plain.Symlink("docs", filepath.Join(source, "to docs")),
	)
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	out, _, code := e.run("", "cp", filepath.Join(source, "docs"), filepath.Join(source, "to docs"), target)
	if took := time.Since(begin); code != 4 || took > 5*time.Second {
		t.Errorf("code %d after %v", code, took)
	}
	for _, text := range []string{"docs/link: ", "docs/dead link: ", "docs/pipe: ", "to docs: ", "1 of 5 files copied", "4 skipped"} {
		if !strings.Contains(out, text) {
			t.Errorf("the output has no %q:\n%s", text, out)
		}
	}
	if left, err := filepath.Glob(filepath.Join(target, "docs", "*")); err != nil || len(left) != 1 {
		t.Errorf("the target has %q, %v", left, err)
	}
	if !bytes.Equal([]byte(readFile(t, filepath.Join(target, "docs", "a.txt"))), []byte("content")) {
		t.Error("a.txt was not copied")
	}
}

// gate returns a channel and the function that opens it, at the latest when the test ends.
func gate(t *testing.T) (<-chan struct{}, func()) {
	wait := make(chan struct{})
	open := sync.OnceFunc(func() { close(wait) })
	t.Cleanup(open)
	return wait, open
}
