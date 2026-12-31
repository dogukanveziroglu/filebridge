//go:build unix

package acceptance

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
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

func (e *engine) connection(id string) (c wire.Connection) {
	e.t.Helper()
	if err := e.do(http.MethodGet, "/v1/connections/"+id, nil, &c); err != nil {
		e.t.Fatal(err)
	}
	return c
}

// change changes a connection as somebody does who has just looked at it.
func (e *engine) change(id string, change wire.ConnectionChange) (c wire.Connection, err error) {
	e.t.Helper()
	change.Where = e.connection(id).Where
	return c, e.do(http.MethodPatch, "/v1/connections/"+id, change, &c)
}

// relay is an address at which a server can be reached until it is closed.
type relay struct {
	net.Listener
	mu   sync.Mutex
	open []net.Conn
}

func startRelay(t *testing.T, to string) *relay {
	t.Helper()
	r := &relay{Listener: listen(t)}
	t.Cleanup(r.stop)
	go func() {
		for {
			in, err := r.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				in.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, in, out)
			r.mu.Unlock()
			go func() { io.Copy(in, out); in.Close() }()
			go func() { io.Copy(out, in); out.Close() }()
		}
	}()
	return r
}

func (r *relay) port() string {
	_, port, _ := net.SplitHostPort(r.Addr().String())
	return port
}

func (r *relay) stop() {
	r.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.open {
		c.Close()
	}
}

// Somebody enters another server. It hears nothing of the password of the old one, and gets the new one only after the question about its
// key. A window that still shows the old server cannot send its password there.
func TestAnotherServerForAConnection(t *testing.T) {
	t.Parallel()
	e := start(t)
	old := testssh.Start(t, testssh.Config{})
	other := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}})
	old.WriteFile("/old.txt", "x")
	other.WriteFile("/new.txt", "x")
	id := e.addTrusted(old)
	shown := e.connection(id)
	_, port, _ := net.SplitHostPort(other.Addr())

	out, errOut, code := e.run("", "connections", "change", id, "-o", "port="+port)
	if code != 1 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	wantTexts(t, "without the password", errOut, "(secrets_required)", "Add: --secret pass\n")
	if list, err := e.list(id, ""); err != nil {
		t.Fatal(err)
	} else {
		wantNames(t, list, "old.txt")
	}
	if n := other.LoginAttempts(); n != 0 {
		t.Fatalf("%d sign-ins at the other server", n)
	}
	if out, errOut, code := e.run(testssh.Password+"\n", "connections", "change", id, "-o", "port="+port, "--secret", "pass"); code != 0 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	_, err := e.list(id, "")
	challenge := wantChallenge(t, err)
	late := wire.ConnectionChange{Options: map[string]string{"pass": "typed for the old one"}, Where: shown.Where}
	wantCode(t, e.do(http.MethodPatch, "/v1/connections/"+id, late, nil), wire.CodeChanged)
	if n := other.LoginAttempts(); n != 0 {
		t.Fatalf("%d sign-ins at the other server", n)
	}
	if err := e.trust(challenge, wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	list, err := e.list(id, "")
	if err != nil {
		t.Fatal(err)
	}
	wantNames(t, list, "new.txt")
	if n := old.WrongPasswords() + other.WrongPasswords(); n != 0 {
		t.Errorf("%d wrong passwords", n)
	}
	if now := e.connection(id); now.ID != shown.ID || now.Where == shown.Where || now.Options["port"].Value != port {
		t.Errorf("the connection is %+v", now)
	}
}

// A server gets another address in the middle of a copy. filebridge knows it by its key, asks whether the same files are there, and then
// the copy goes on with every byte, also if the engine is killed right after the answer. Nobody enters a password or looks at a key.
func TestServerMovesDuringACopy(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 40)
	server, h := hookedServer(t)
	h.set(func() { h.write = slowly })
	first, before, after := startRelay(t, server.Addr()), startRelay(t, server.Addr()), startRelay(t, server.Addr())
	options := server.Options()
	options["port"] = first.port()
	from, to := e.add("local", source, nil), e.addTrustedWith(options)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	e.halfWay(id, 5)
	// While files are on their way over the old address.
	if out, errOut, code := e.run("", "connections", "change", to, "-o", "port="+before.port(), "--same-files"); code != 0 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	first.stop()
	e.halfWay(id, 12)
	before.stop()
	e.await(id, "waiting", isWaiting)

	out, errOut, code := e.run("", "connections", "change", to, "-o", "port="+after.port())
	if code != 1 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	wantTexts(t, "without an answer", errOut, "1 transfer,", "add: --same-files\n", "connections copy "+to+" --label NAME\n")
	h.set(func() { h.write = nil })
	if out, errOut, code := e.run("", "connections", "change", to, "-o", "port="+after.port(), "--same-files"); code != 0 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	e.stop(syscall.SIGKILL)
	e.launch()
	e.complete(id)
	compareTrees(t, "the server", server.Tree("/"), want)
	if n := server.WrongPasswords(); n != 0 {
		t.Errorf("%d wrong passwords", n)
	}
}

// Whenever the engine is killed, the connection has the old address or the new one, always with its password, and the key is trusted.
func TestKilledWhileAServerMoves(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/a.txt", "x")
	ports := []string{startRelay(t, server.Addr()).port(), startRelay(t, server.Addr()).port(), startRelay(t, server.Addr()).port()}
	options := server.Options()
	options["port"] = ports[0]
	id := e.addTrustedWith(options)
	moved := 0
	for round := range 9 {
		was := e.connection(id).Options["port"].Value
		next := ports[(round+1)%len(ports)]
		client, answered := e.Client, make(chan struct{}) // on a busy computer, the request can begin when this engine is gone
		go func() {
			defer close(answered)
			_, _ = client.Raw(t.Context(), http.MethodPatch, "/v1/connections/"+id, wire.ConnectionChange{Options: map[string]string{"port": next}})
		}()
		select {
		case <-answered: // right after the save
		case <-time.After(time.Duration(rand.IntN(30)) * time.Millisecond):
		}
		e.stop(syscall.SIGKILL)
		<-answered // or it could get to the next engine
		e.launch()
		now := e.connection(id).Options["port"].Value
		if now != was && now != next {
			t.Fatalf("the port is %s, want %s or %s", now, was, next)
		}
		if now == next && was != next {
			moved++
		}
		if _, err := e.list(id, ""); err != nil {
			t.Fatalf("round %d, with the port %s: %v", round, now, err)
		}
	}
	if server.WrongPasswords() != 0 {
		t.Error("a wrong password was sent")
	}
	t.Logf("%d of 9 changes were saved", moved)
}

// Nothing becomes public without a clear question: not in a new connection, not in a change, and not with the settings of another program.
func TestNothingBecomesPublicWithoutAQuestion(t *testing.T) {
	t.Parallel()
	e := start(t)
	add := []string{"connections", "add", "s3", "--label", "Bucket", "-o", "provider=AWS", "-o", "region=eu-central-1"}
	refused := func(args ...string) {
		t.Helper()
		out, errOut, code := e.run("", args...)
		if code != 1 {
			t.Errorf("%q: code %d, %s%s", args, code, out, errOut)
		}
		wantTexts(t, strings.Join(args, " "), errOut, "everybody on the internet can read what you upload", "add: --make-public\n")
	}
	refused(append(add, "-o", "acl=public-read")...)
	if out, errOut, code := e.run("", add...); code != 0 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	change := []string{"connections", "change", "Bucket", "-o", "acl=public-read"}
	refused(change...)
	id := func(label string) string {
		for _, c := range e.connections() {
			if c.Label == label {
				return c.ID
			}
		}
		t.Fatalf("there is no %s", label)
		return ""
	}
	if c := e.connection(id("Bucket")); c.Options["acl"].Value != "" {
		t.Errorf("saved %+v", c.Options)
	}
	if out, errOut, code := e.run("", append(change, "--make-public")...); code != 0 || e.connection(id("Bucket")).Options["acl"].Value != "public-read" {
		t.Errorf("code %d: %s%s", code, out, errOut)
	}
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[theirs]\ntype = s3\nprovider = AWS\nregion = eu-central-1\nacl = public-read\nstorage_class = STANDARD\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := e.run("", "import", "rclone", conf, "--all")
	if code != 0 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	wantTexts(t, "the import", out+errOut, "acl is left out", "everybody on the internet could read")
	if c := e.connection(id("theirs")); c.Options["acl"].Value != "" || c.Options["storage_class"].Value != "STANDARD" {
		t.Errorf("imported %+v", c.Options)
	}
}

// A server that leads to three others gets a new address. Its key says that it is the same one, so nobody is asked about any of the four
// again, and no server gets a wrong password.
func TestServerOnTheWayMoves(t *testing.T) {
	t.Parallel()
	e := start(t)
	gate := testssh.Start(t, testssh.Config{Forward: testssh.Anywhere})
	before, after := startRelay(t, gate.Addr()), startRelay(t, gate.Addr())
	options := gate.Options()
	options["port"] = before.port()
	toGate := e.addTrustedWith(options)
	var behind []string
	for range 3 {
		server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}})
		server.WriteFile("/a.txt", "x")
		options := server.Options()
		options["jump"] = toGate
		behind = append(behind, e.addTrustedWith(options))
	}
	change := []string{"connections", "change", toGate, "-o", "port=" + after.port()}
	out, errOut, code := e.run("", change...)
	if code != 1 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	wantTexts(t, "without an answer", errOut, "3 connections that need it,", "add: --same-files\n")
	if out, errOut, code := e.run("", append(change, "--same-files")...); code != 0 {
		t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	before.stop()
	for _, id := range append(behind, toGate) {
		list, err := e.list(id, "")
		if err != nil {
			t.Fatal(err)
		}
		if id != toGate {
			wantNames(t, list, "a.txt")
		}
	}
	if n := gate.WrongPasswords(); n != 0 {
		t.Errorf("%d wrong passwords", n)
	}
}

// The folder of this computer that shows a server goes on when that gets a new address or the files get another place there, also for a
// program that writes.
func TestVolumeOfAServerThatMoves(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	server := testssh.Start(t, testssh.Config{})
	for _, folder := range []string{"/srv", "/volume1"} {
		server.Mkdir(folder)
		server.WriteFile(folder+"/a", "in "+folder)
	}
	before, after := startRelay(t, server.Addr()), startRelay(t, server.Addr())
	options := server.Options()
	options["port"] = before.port()
	id := e.addTrustedWith(options)
	if _, err := e.change(id, wire.ConnectionChange{Root: new("/srv")}); err != nil { // nothing depends on it yet
		t.Fatal(err)
	}
	v := e.mounted(id, "--name", "NAS", "--write")
	for i, change := range []wire.ConnectionChange{{}, {Options: map[string]string{"port": after.port()}}, {Root: new("/volume1")}} {
		if i > 0 {
			_, err := e.change(id, change)
			if refused := wantCode(t, err, wire.CodeInUse); !refused.Details.SameFiles || len(refused.Details.Volumes) != 1 || refused.Details.Volumes[0] != v.ID {
				t.Fatalf("got %+v", refused.Details)
			}
			change.SameFiles = true
			if _, err := e.change(id, change); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			before.stop()
		}
		folder := []string{"/srv", "/srv", "/volume1"}[i]
		looks := here("", `cat "$M/a" >/dev/null 2>&1; `) // the first one who reads another version there can hear that the file is stale
		if got := sh(t, v, looks+fmt.Sprintf(`cat "$M/a" && echo x >"$M/new%d"`, i)); got != "in "+folder {
			t.Errorf("%d: %q", i, got)
		}
		name := fmt.Sprintf("new%d", i)
		for deadline := time.Now().Add(wholeIn); server.Tree(folder)[name] != "x\n"; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d: %s has %q", i, folder, server.Tree(folder))
			}
		}
	}
}
