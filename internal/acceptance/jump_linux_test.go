package acceptance

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The tests in this file reach servers through the SSH server of OpenSSH, as people do.

// newKeyFile makes a key pair and returns the file with the private one.
func newKeyFile(t *testing.T, name string) (path string, public ssh.PublicKey) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), name)
	write(t, path, pem.EncodeToMemory(block))
	if public, err = ssh.NewPublicKey(key.Public()); err != nil {
		t.Fatal(err)
	}
	return path, public
}

// sshServer is a server of OpenSSH. It lets the user in who runs the tests, with a key of the test.
type sshServer struct {
	t        *testing.T
	program  string
	port     string
	key      string // the file with the private key of the user
	allowed  string // the file with the keys that may sign in
	settings string // the file
	log      string
	process  *exec.Cmd
}

// bastion is how many companies set a server up that only leads to others: nobody gets a shell, a command or files.
func bastion(target string) string {
	return "ForceCommand /bin/false\nMaxSessions 0\nPermitOpen " + target + "\n"
}

const onlyFiles = "ForceCommand internal-sftp\n"

func startSSH(t *testing.T, settings string) *sshServer {
	t.Helper()
	program, err := exec.LookPath("sshd")
	if err != nil {
		program = "/usr/sbin/sshd" // in no path of a user
		if _, err := os.Stat(program); err != nil {
			t.Skip("sshd is not installed")
		}
	}
	_, port, _ := net.SplitHostPort(testssh.Port(t)) // the server of no other test gets it while this one is off
	host, _ := newKeyFile(t, "host")
	key, public := newKeyFile(t, "key")
	folder := t.TempDir()
	s := &sshServer{t: t, program: program, port: port, key: key,
		allowed: filepath.Join(folder, "allowed"), settings: filepath.Join(folder, "settings"), log: filepath.Join(folder, "log")}
	write(t, s.allowed, ssh.MarshalAuthorizedKey(public))
	write(t, s.settings, []byte("Port "+port+"\nListenAddress 127.0.0.1\nHostKey "+host+"\nAuthorizedKeysFile "+s.allowed+"\n"+
		"PidFile none\nStrictModes no\nPermitUserRC no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nLogLevel VERBOSE\nSubsystem sftp internal-sftp\n"+settings))
	s.start()
	t.Cleanup(s.stop)
	return s
}

func (s *sshServer) address() string { return "127.0.0.1:" + s.port }

func (s *sshServer) start() {
	s.t.Helper()
	s.process = exec.Command(s.program, "-D", "-f", s.settings, "-E", s.log)
	testssh.EndWithTests(s.process)
	if err := s.process.Start(); err != nil {
		s.t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c, err := net.Dial("tcp", s.address()); err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("sshd does not listen: %s", read(s.t, s.log))
		}
	}
}

// stop kills the server together with the processes that serve its clients, as when the computer goes off.
func (s *sshServer) stop() {
	if s.process == nil {
		return
	}
	served := processesOf(s.process.Process.Pid)
	_ = s.process.Process.Kill()
	_ = s.process.Wait()
	s.process = nil
	for _, pid := range served {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// signIns returns how often somebody has signed in, and how often that was refused.
func (s *sshServer) signIns() (accepted, refused int) {
	s.t.Helper()
	log := string(read(s.t, s.log))
	return strings.Count(log, "Accepted publickey"), strings.Count(log, "Failed ") + strings.Count(log, "Connection closed by authenticating user")
}

// wantRun runs a command and returns everything that it prints.
func (e *engine) wantRun(code int, args ...string) string {
	e.t.Helper()
	out, errOut, got := e.run("", args...)
	if got != code {
		e.t.Fatalf("%q: exit code %d, want %d\n%s%s", args, got, code, out, errOut)
	}
	return out + errOut
}

// addOver adds a connection with the command line. through is the id of the server on the way, or "".
func (e *engine) addOver(typ, label string, s *sshServer, through string, args ...string) (id string) {
	e.t.Helper()
	me, err := user.Current()
	if err != nil {
		e.t.Fatal(err)
	}
	args = append([]string{"connections", "add", typ, "--label", label, "-o", "host=127.0.0.1", "-o", "port=" + s.port, "-o", "user=" + me.Username, "-o", "key_file=" + s.key}, args...)
	if through != "" {
		args = append(args, "-o", "jump="+through)
	}
	return e.added(e.wantRun(0, args...))
}

// added returns the id of the connection that a command has added.
func (e *engine) added(out string) string {
	e.t.Helper()
	found := regexp.MustCompile(`(?m)^Added (c_\w+) `).FindStringSubmatch(out)
	if found == nil {
		e.t.Fatalf("nothing was added: %s", out)
	}
	return found[1]
}

// trustNext checks a connection, which has to end with the question about the key of a server, and trusts that key as the text
// says. It returns the question.
func (e *engine) trustNext(id string) (question string) {
	e.t.Helper()
	question = e.wantRun(1, "connections", "check", id)
	command := regexp.MustCompile(`(?m)trust the server with: filebridge (trust \S+)$`).FindStringSubmatch(question)
	if command == nil {
		e.t.Fatalf("no question: %s", question)
	}
	e.wantRun(0, strings.Fields(command[1])...)
	return question
}

func wantTexts(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(got, text) {
			t.Errorf("%s: %q is missing in\n%s", what, text, got)
		}
	}
}

// A server that only leads to others, and one behind it: everything that people do there.
func TestServerBehindABastion(t *testing.T) {
	t.Parallel()
	e := start(t)
	inner := startSSH(t, onlyFiles)
	gate := startSSH(t, bastion(inner.address()))
	source, want := folder(t, 3)
	remote := t.TempDir()

	toGate := e.addOver("ssh", "gate", gate, "")
	toInner := e.addOver("sftp", "inner", inner, toGate, "--root", remote)
	wantTexts(t, "the list", e.wantRun(0, "connections"), "THROUGH")
	wantTexts(t, "a bastion with a folder", e.wantRun(1, "connections", "add", "ssh", "--label", "other", "-o", "host=127.0.0.1", "--root", "/srv"), "no folders", "(bad_request)\n")
	wantTexts(t, "a name in place of the ID", e.wantRun(1, "connections", "add", "sftp", "--label", "other", "-o", "host=127.0.0.1", "-o", "jump=gate"),
		`no connection has the id "gate"`, "from the list of connections (option_invalid)\n")
	for _, typ := range []string{"ssh", "sftp"} {
		if help := e.wantRun(0, "providers", typ); !strings.Contains(help, "The passphrase to decrypt") || strings.Contains(help, "OpenSSH format") {
			t.Errorf("%s: the help of the passphrase is wrong:\n%s", typ, help)
		}
	}

	question := e.trustNext(toInner)
	wantTexts(t, "the first question", question, "The server "+gate.address()+" is not known yet.\n", `It is "gate"`)
	if ok, refused := gate.signIns(); ok+refused != 0 {
		t.Errorf("before the first answer, somebody has signed in to the bastion: %d and %d times", ok, refused)
	}
	question = e.trustNext(toInner)
	wantTexts(t, "the second question", question, "The server "+inner.address()+" via "+gate.address()+" is not known yet.\n", `This key came through "gate"`)
	if ok, refused := inner.signIns(); ok+refused != 0 {
		t.Errorf("before the second answer, somebody has signed in to the server behind it: %d and %d times", ok, refused)
	}
	for _, id := range []string{toInner, toGate} {
		wantTexts(t, "check", e.wantRun(0, "connections", "check", id), "The connection works.\n")
	}
	wantTexts(t, "ls of the bastion", e.wantRun(1, "ls", toGate+":"), "(bad_request)\n")

	e.wantRun(0, "cp", filepath.Join(source, "files"), toInner+":")
	compareTrees(t, "the server", readFiles(t, remote), want)
	wantTexts(t, "ls", e.wantRun(0, "ls", toInner+":files"), "  000\n", "  001\n", "  002\n")
	back := t.TempDir()
	e.wantRun(0, "cp", toInner+":files", back)
	compareTrees(t, "this computer", readFiles(t, back), want)

	e.wantRun(0, "mkdir", toInner+":moved")
	e.wantRun(0, "mv", toInner+":files/000", toInner+":moved")
	e.wantRun(0, "rm", toInner+":moved/000")
	if got := readFiles(t, remote); got["moved/000"] != "" || got["files/000"] != "" {
		t.Errorf("the file is still there: %d entries", len(got))
	}
	entry := regexp.MustCompile(`(?m)^(\S+) .*moved/000`).FindStringSubmatch(e.wantRun(0, "trash", toInner))
	if entry == nil {
		t.Fatal("the file is not in the trash")
	}
	e.wantRun(0, "trash", "restore", entry[1])
	want["moved/"], want["moved/000"] = "", want["files/000"]
	delete(want, "files/000")
	compareTrees(t, "after the trash", readFiles(t, remote), want)

	if ok, refused := gate.signIns(); refused != 0 || ok == 0 {
		t.Errorf("the bastion has let us in %d times, and refused %d times", ok, refused)
	}
	for _, args := range [][]string{{toGate}, {"--force", toGate}} {
		refused := e.wantRun(1, append([]string{"connections", "rm"}, args...)...)
		wantTexts(t, "rm", refused, "(in_use)\n", "  inner: filebridge connections rm "+toInner+"\n")
	}
	e.wantRun(0, "connections", "rm", toInner)
	e.wantRun(0, "connections", "rm", toGate)
}

// A server on the way that does not lead to the wanted one. Only its owner can change that.
func TestBastionThatLeadsSomewhereElse(t *testing.T) {
	t.Parallel()
	e := start(t)
	inner := startSSH(t, onlyFiles)
	gate := startSSH(t, bastion("127.0.0.1:1"))
	toInner := e.addOver("sftp", "inner", inner, e.addOver("ssh", "gate", gate, ""))
	e.trustNext(toInner)
	wantTexts(t, "check", e.wantRun(1, "connections", "check", toInner), `"gate"`, inner.address(), "(remote_denied)\n")
}

// readFiles returns the content of all files in a folder, and "" for each folder.
func readFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for path := range readTree(t, root) {
		if all[path] = ""; !strings.HasSuffix(path, "/") {
			all[path] = readFile(t, filepath.Join(root, path))
		}
	}
	return all
}

// Each server on a longer way has a question and a sign-in of its own, and an error names the right one.
func TestServerBehindTwoOthers(t *testing.T) {
	t.Parallel()
	e := start(t)
	inner, second, first := startSSH(t, onlyFiles), startSSH(t, onlyFiles), startSSH(t, "")
	remote := t.TempDir()
	write(t, filepath.Join(remote, "a.txt"), []byte("content"))
	toFirst := e.addOver("ssh", "first", first, "")
	toSecond := e.addOver("sftp", "second", second, toFirst, "--root", remote)
	toInner := e.addOver("sftp", "inner", inner, toSecond, "--root", remote)

	wantTexts(t, "question 1", e.trustNext(toInner), "The server "+first.address()+" is not known yet.\n", `It is "first"`)
	wantTexts(t, "question 2", e.trustNext(toInner), "The server "+second.address()+" via "+first.address()+" is not known yet.\n", `It is "second"`, `This key came through "first"`)
	wantTexts(t, "question 3", e.trustNext(toInner), "The server "+inner.address()+" via "+second.address()+" via "+first.address()+" is not known yet.\n", `This key came through "second"`)
	wantTexts(t, "ls", e.wantRun(0, "ls", toInner+":"), "  a.txt\n")
	wantTexts(t, "ls on the way", e.wantRun(0, "ls", toSecond+":"), "  a.txt\n")

	// The owner of the second server takes the key away, and nobody is signed in there any more.
	allowed := read(t, second.allowed)
	write(t, second.allowed, nil)
	second.stop()
	second.start()
	_, before := inner.signIns()
	refused := e.wantRun(1, "connections", "check", toInner)
	wantTexts(t, "a refused sign-in", refused, `"second"`, "(remote_auth_failed)\n", "filebridge connections change "+toSecond+" --secret ")
	if _, after := inner.signIns(); after != before {
		t.Errorf("the server at the end was asked %d times", after-before)
	}
	write(t, second.allowed, allowed)
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	e.wantRun(0, "connections", "change", toSecond, "-o", "user="+me.Username)
	e.wantRun(0, "connections", "check", toInner)

	first.stop()
	wantTexts(t, "a server that is off", e.wantRun(1, "connections", "check", toInner), `"first"`, "(remote_unreachable)\n", "filebridge connections check "+toFirst+"\n")
}

// slowServer returns a server with a password that takes its time to store something, behind a bastion that is its only way.
func (e *engine) slowServer() (server *testssh.Server, gate *sshServer, toInner, toGate string) {
	e.t.Helper()
	server, h := hookedServer(e.t)
	h.set(func() { h.write = slowly })
	gate = startSSH(e.t, bastion(server.Addr()))
	toGate = e.addOver("ssh", "gate", gate, "")
	host, port, _ := net.SplitHostPort(server.Addr())
	out, errOut, code := e.run(testssh.Password+"\n", "connections", "add", "sftp", "--label", "inner", "-o", "host="+host, "-o", "port="+port,
		"-o", "user="+testssh.User, "--secret", "pass", "-o", "jump="+toGate)
	if code != 0 {
		e.t.Fatalf("code %d: %s%s", code, out, errOut)
	}
	toInner = e.added(out)
	e.trustNext(toInner)
	e.trustNext(toInner)
	return server, gate, toInner, toGate
}

// The server on the way has files too. It was off, and then it refuses the key, which a transfer with itself finds out first. The one
// behind it says so too, and names it. When the server takes the key again, one word of the user is enough for both.
func TestServerOnTheWayWithATransferOfItsOwn(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, remote, behind := t.TempDir(), t.TempDir(), t.TempDir()
	write(t, filepath.Join(source, "a"), []byte("a"))
	gate := startSSH(t, "ForceCommand internal-sftp -d "+remote+"\n")
	inner := startSSH(t, "ForceCommand internal-sftp -d "+behind+"\n")
	toGate := e.addOver("sftp", "gate", gate, "", "--root", remote)
	toInner := e.addOver("sftp", "inner", inner, toGate, "--root", behind)
	e.trustNext(toInner)
	e.trustNext(toInner)
	allowed := read(t, gate.allowed)
	copyTo := func(id string) string {
		return e.copy("", wire.Location{Connection: id}, wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(source, "/") + "/a"})
	}
	refused := func(t wire.Transfer) bool { return t.Reason != nil && t.Reason.Code == wire.CodeRemoteAuthFailed }

	gate.stop()
	waiting := copyTo(toInner)
	e.await(waiting, "waiting", isWaiting)
	write(t, gate.allowed, nil)
	gate.start()
	first := copyTo(toGate)
	e.await(first, "refused", refused)
	if got := e.await(waiting, "refused too", refused).Reason; got.Details == nil || got.Details.Connection != toGate {
		t.Errorf("the transfer behind it does not name the server on the way: %+v with %+v", got, got.Details)
	}
	wantTexts(t, "what helps", e.wantRun(0, "transfers", waiting), `for "gate", use: filebridge connections change `+toGate+" ")
	write(t, gate.allowed, allowed)
	e.transfer(http.MethodPost, first, "/resume")
	e.complete(first)
	e.complete(waiting)
}

// The server on the way goes off in the middle of a copy. When it is back, the copy goes on, and nothing is broken or left over.
func TestKilledServerOnTheWay(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 40)
	server, gate, toInner, toGate := e.slowServer()

	output := &strings.Builder{}
	copying := e.command("cp", filepath.Join(source, "files"), toInner+":")
	copying.Stdout, copying.Stderr = output, output
	if err := copying.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- copying.Wait() }()
	var all []wire.Transfer
	for deadline := time.Now().Add(time.Minute); len(all) == 0; time.Sleep(5 * time.Millisecond) {
		if err := e.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("no transfer")
		}
	}
	id := all[0].ID
	e.halfWay(id, 5)
	gate.stop()
	// At first it only knows that the connection is lost. The next try finds out where.
	waiting := e.await(id, "waiting for the server on the way", func(t wire.Transfer) bool {
		return isWaiting(t) && t.Reason != nil && t.Reason.Details != nil && t.Reason.Details.Connection == toGate
	})
	if !waiting.Reason.Retryable {
		t.Errorf("it waits for the user: %+v", waiting.Reason)
	}
	wantTexts(t, "the transfer", e.wantRun(0, "transfers", id), `"gate"`, "filebridge connections check "+toGate+"\n")
	e.noAttempts(id)
	gate.start()
	e.wantRun(0, "transfers", "resume", id) // now, and not after a pause that has become long
	if err := <-ended; err != nil {
		t.Errorf("cp: %v\n%s", err, output)
	}
	e.complete(id)
	compareTrees(t, "the server", server.Tree("/"), want)
	if server.WrongPasswords() != 0 {
		t.Errorf("%d wrong passwords", server.WrongPasswords())
	}
}

// The connection to the server on the way says nothing any more, as when the network has lost it. The copy does not wait for the
// five minutes after which rclone gives up.
func TestFrozenServerOnTheWay(t *testing.T) {
	t.Parallel()
	e := start(t)
	source, want := folder(t, 40)
	server, gate, toInner, _ := e.slowServer()
	id := e.copy("", wire.Location{Connection: toInner}, wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(source, "/") + "/files"})
	e.halfWay(id, 5)
	begin, frozen := time.Now(), processesOf(gate.process.Process.Pid)
	if len(frozen) == 0 {
		t.Fatal("nobody is signed in to the bastion, so this test proves nothing")
	}
	for _, pid := range frozen {
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
	}
	e.complete(id)
	if took := time.Since(begin); took > 4*time.Minute {
		t.Errorf("it has taken %v", took)
	}
	e.noAttempts(id)
	compareTrees(t, "the server", server.Tree("/"), want)
}

// The server on the way goes off when a server behind it has just been told to give something another name. The engine does not
// know then whether that was done, and finds it out. It asks for it a second time only if it was not.
func TestKilledServerOnTheWayDuringARename(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("it is done %t", done), func(t *testing.T) {
			t.Parallel()
			e := start(t)
			gate := startSSH(t, "")
			toGate := e.addOver("ssh", "gate", gate, "")
			e.trustNext(toGate)
			all := attempts(e, func(root string) *place {
				server := startDiskServer(t, root, "")
				options := server.options()
				options["jump"] = toGate
				return &place{engine: e, root: root, connection: e.addTrustedWith(options), remote: true, server: server}
			})
			arrived, killed := make(chan string, len(all)), make(chan struct{})
			for _, a := range all {
				var first sync.Once
				a.server.watch(func(r request, do func()) (answers bool) {
					answers = true
					if !r.isRename() || r.path != a.thing {
						return answers
					}
					first.Do(func() {
						if done {
							do()
						}
						arrived <- a.name
						select {
						case <-killed:
						case <-t.Context().Done():
						}
						answers = false
					})
					return answers
				})
			}
			ids := map[*attempt]string{}
			for _, a := range all {
				ids[a] = a.begin()
			}
			for range all {
				select {
				case <-arrived:
				case <-time.After(time.Minute):
					t.Fatal("not every rename has arrived at its server")
				}
			}
			gate.stop()
			close(killed)
			gate.start()
			for _, a := range all {
				a.check(ids[a])
				if n, want := len(a.server.renames(a.thing)), map[bool]int{true: 1, false: 2}[done]; n != want {
					t.Errorf("%s: the engine has sent %d renames, want %d", a.name, n, want)
				}
			}
		})
	}
}
