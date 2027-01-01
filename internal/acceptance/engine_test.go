//go:build unix

// Package acceptance checks the criteria of docs/design/engine.md, section 13, with the
// real program: every test starts it with temporary folders and talks to it through the
// API or the command line, like any other client. The tests of the first skeleton name their
// criterion; those about copying are in transfers_test.go, faults_test.go, space_linux_test.go,
// unmount_linux_test.go, restart_test.go and commands_test.go; those about moving, deleting and the
// trash are in move_test.go, trash_test.go, refused_test.go, movefaults_test.go and
// movemounts_linux_test.go; those about deleting for good are in erase_test.go, erasemany_test.go,
// erasefaults_test.go and erasemounts_linux_test.go; those about replacing files are in replace_test.go,
// replacefaults_test.go and replace_linux_test.go; those about moves to another connection are in
// between_test.go, betweenfaults_test.go and betweenmounts_linux_test.go; those about servers behind others
// are in jump_linux_test.go; those about object stores are in objects_test.go, objectfaults_test.go and
// objects_linux_test.go; those about folders of this computer that show a server are in volumes_test.go; those about
// links are in links_test.go, and those about old versions in versions_test.go. Those in
// browser_test.go use the web screens in a real browser.
//
// Wrappers and the config adapter cannot be reached through the API yet, so a part of the
// criteria 1, 9, 14 and 17 is tested in internal/rcl. Criterion 18 is a manual one.
package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// program is the path of the built binary.
var program string

func TestMain(m *testing.M) {
	// Many tests spend most of their time waiting. Let a caller running real mounts set a lower limit.
	flag.Set("test.parallel", "32")
	flag.Parse()
	os.Exit(buildAndRun(m))
}

func buildAndRun(m *testing.M) int {
	dir, err := os.MkdirTemp("", "filebridge-acceptance-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	program = filepath.Join(dir, "filebridge")
	overlay, err := writeOverlay(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	build := exec.Command("go", "build", "-overlay", overlay, "-o", program, "github.com/dogukanveziroglu/filebridge/cmd/filebridge")
	build.Env = append(os.Environ(), "CGO_ENABLED=0") // as in a release
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "cannot build the program: %v\n%s", err, out)
		return 1
	}
	if os.Getenv("GITHUB_ACTIONS") != "" {
		// The system puts what the builds have written on the disk half a minute later, and whoever saves something at that moment waits
		// for all of it. There that has taken 14 seconds, in the middle of the tests.
		exec.Command("sync").Run()
	}
	return m.Run()
}

// writeOverlay returns a file that tells "go build" what is different in the program for the tests. If the web screens are
// not built, it has a page in their place, so that signing in can always be tested. And after a lost connection it waits
// for seconds and not for minutes until a request cannot happen any more. With the real times, twenty tests would wait for
// two minutes each. These are tested in internal/rcl/transfer.
func writeOverlay(dir string) (overlay string, err error) {
	index, err := filepath.Abs(filepath.Join(root, "internal", "webui", "dist", "index.html"))
	if err != nil {
		return "", err
	}
	internal := filepath.Dir(filepath.Dir(filepath.Dir(index)))
	waits := filepath.Join(internal, "rcl", "transfer", "waits.go")
	source, err := os.ReadFile(waits)
	if err != nil {
		return "", err
	}
	short := strings.NewReplacer("2 * time.Minute", "10 * time.Second", "30 * time.Second", "3 * time.Second").Replace(string(source))
	if strings.Count(short, " time.Second") != 2 || strings.Contains(short, "time.Minute") {
		return "", errors.New("waits.go has other times now")
	}
	replace := map[string]string{waits: filepath.Join(dir, "waits.go")}
	if err := os.WriteFile(replace[waits], []byte(short), 0o600); err != nil {
		return "", err
	}
	// The Mac uses an absolute path, so a test PATH would still open files on the user's desktop.
	// Only TestOpenCommand supplies the program in its place.
	if isMac {
		opener := filepath.Join(internal, "desktop", "open_darwin.go")
		src, err := os.ReadFile(opener)
		if err != nil {
			return "", err
		}
		const system = `"/usr/bin/open"`
		if strings.Count(string(src), system) != 1 {
			return "", errors.New("open_darwin.go has another way of opening files now")
		}
		fake := strings.Replace(string(src), system, fmt.Sprintf("%q", filepath.Join(dir, "open")), 1)
		replace[opener] = filepath.Join(dir, "open_darwin.go")
		if err := os.WriteFile(replace[opener], []byte(fake), 0o600); err != nil {
			return "", err
		}
	}
	if _, err := os.Stat(index); errors.Is(err, fs.ErrNotExist) {
		replace[index] = filepath.Join(dir, "index.html")
		if err := os.WriteFile(replace[index], []byte("<!doctype html><title>stand-in</title>"), 0o600); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	overlay = filepath.Join(dir, "overlay.json")
	return overlay, os.WriteFile(overlay, data, 0o600)
}

// engine is a running "filebridge engine run --debug" and a verified client for it.
type engine struct {
	*client.Client
	t    *testing.T
	dirs home.Dirs
	// outside is the user's home folder, the folder for temporary files and the current
	// folder of the engine. It has to stay empty.
	outside string
	env     []string
	keyFile string          // holds the key of the store
	wrap    func(*exec.Cmd) // changes how the engine is started
	options []string        // of "engine run"
	process *exec.Cmd
	done    chan struct{} // closed when the process has ended
	log     string        // the path of the log
	secrets []string
	// accepts says yes to the certificate that a real server shows, see startBehind.
	accepts bool
}

// start runs an engine until the test ends. Servers that are started after it are closed
// first, so that it has nothing to wait for.
func start(t *testing.T, env ...string) *engine {
	t.Helper()
	e := prepare(t, env...)
	e.init()
	e.launch()
	return e
}

// untouched is the time of the folder outside, as long as nothing has got a name in it.
var untouched = time.Unix(1000000000, 0)

// prepare makes the folders for an engine that has no store yet.
func prepare(t *testing.T, env ...string) *engine {
	t.Helper()
	folder, outside := t.TempDir(), t.TempDir()
	dirs, err := home.Resolve(folder)
	if err := errors.Join(err, os.Chtimes(outside, untouched, untouched)); err != nil {
		t.Fatal(err)
	}
	return &engine{
		t: t, dirs: dirs, outside: outside,
		// Nothing of the real user gets in, such as the address of an SSH agent, and above all
		// not the vault with the user's passwords. And with a volume, the engine would hold up the
		// sleep of this computer.
		env: append([]string{"FILEBRIDGE_HOME=" + folder, "HOME=" + outside, "TMPDIR=" + outside, "PATH=" + os.Getenv("PATH"),
			"DBUS_SESSION_BUS_ADDRESS=unix:path=" + filepath.Join(outside, "no-bus"), "DBUS_SYSTEM_BUS_ADDRESS=disabled:"}, env...),
		keyFile: filepath.Join(t.TempDir(), "key"),
		log:     filepath.Join(t.TempDir(), "log"),
		secrets: []string{testssh.Password},
	}
}

// init creates the store with "filebridge init".
func (e *engine) init() {
	e.t.Helper()
	if _, errOut, code := e.run("", "init", "--key-file", e.keyFile); code != 0 {
		e.t.Fatalf("init ended with code %d: %s", code, errOut)
	}
	key, err := os.ReadFile(e.keyFile)
	if err != nil {
		e.t.Fatal(err)
	}
	e.secrets = append(e.secrets, strings.TrimSpace(string(key)))
}

// launch starts the process and waits until it answers. After a crash, it starts the next
// one with the same folders and the same log.
func (e *engine) launch() {
	e.t.Helper()
	log, err := os.OpenFile(e.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		e.t.Fatal(err)
	}
	defer log.Close()
	process, done := e.command(append([]string{"engine", "run", "--debug"}, e.options...)...), make(chan struct{})
	if e.wrap != nil {
		e.wrap(process)
		testssh.EndWithTests(process)
	}
	process.Stdout, process.Stderr = log, log
	if err := process.Start(); err != nil {
		e.t.Fatal(err)
	}
	go func() {
		process.Wait()
		close(done)
	}()
	if e.process == nil {
		e.t.Cleanup(e.finish)
	}
	e.process, e.done = process, done

	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if e.Client, err = client.Connect(e.t.Context(), e.dirs); err == nil {
			break
		}
		select {
		case <-done:
			e.t.Fatalf("the engine has ended: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("no engine: %v", err)
		}
	}
	f := e.runtimeFile()
	e.secrets = append(e.secrets, f.Token, f.ProofKey)
}

func (e *engine) command(args ...string) *exec.Cmd {
	c := exec.Command(program, args...)
	c.Env, c.Dir = e.env, e.outside
	testssh.InheritNothing(c)
	testssh.EndWithTests(c)
	return c
}

func (e *engine) runtimeFile() wire.RuntimeFile {
	e.t.Helper()
	f, err := e.dirs.ReadRuntime()
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

// stop sends a signal and returns the exit code.
func (e *engine) stop(signal os.Signal) int {
	e.t.Helper()
	e.process.Process.Signal(signal)
	select {
	case <-e.done:
	case <-time.After(30 * time.Second):
		_ = e.process.Process.Kill()
		select {
		case <-e.done:
		case <-time.After(10 * time.Second):
			e.t.Errorf("engine %d did not end even after SIGKILL", e.process.Process.Pid)
			return -1
		}
		e.t.Error("the engine did not stop")
	}
	return e.process.ProcessState.ExitCode()
}

// finish ends the engine and checks what has to be true after every test.
func (e *engine) finish() {
	// A test may have stopped it already; the exit code stays the same.
	if code := e.stop(syscall.SIGTERM); code != 0 {
		e.t.Errorf("the engine ended with code %d", code)
	}
	log, err := os.ReadFile(e.log)
	if err != nil {
		e.t.Error(err)
	}
	e.noSecret("the log", string(log))
	if !bytes.Contains(log, []byte("level=DEBUG")) {
		e.t.Error("the engine wrote no debug log")
	}
	if left, err := os.ReadDir(e.outside); err != nil || len(left) != 0 {
		e.t.Errorf("the engine wrote outside of its home folder: %v, %v", left, err)
	}
	if info, err := os.Stat(e.outside); err != nil || !info.ModTime().Equal(untouched) {
		e.t.Errorf("the engine made something outside of its home folder, which is gone again: %v", err)
	}
	if _, err := e.dirs.ReadRuntime(); !errors.Is(err, home.ErrNoEngine) {
		e.t.Errorf("reading the runtime file after the end: %v", err)
	}
	err = filepath.WalkDir(filepath.Dir(e.dirs.Config), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		e.noSecret(path, string(data))
		return err
	})
	if err != nil {
		e.t.Error(err)
	}
	if e.t.Failed() {
		e.t.Logf("the log of the engine:\n%s", log)
	}
}

// noSecret looks for all secrets of the test, also in the forms in which rclone, HTTP and
// addresses have them.
func (e *engine) noSecret(where, text string) {
	e.t.Helper()
	var forms []string
	for _, secret := range e.secrets {
		forms = append(forms, secret)
		if other := url.QueryEscape(secret); other != secret {
			forms = append(forms, other, url.PathEscape(secret))
		}
	}
	if found := shown(e.t, text, forms...); len(found) > 0 {
		e.t.Errorf("%s contains the secrets %q", where, found)
	}
}

// do sends a request and decodes the answer, if one is wanted.
func (e *engine) do(method, path string, body, answer any) error {
	data, err := e.Raw(e.t.Context(), method, path, body)
	if err != nil {
		e.noSecret(method+" "+path, err.Error())
		return err
	}
	e.noSecret(method+" "+path, string(data))
	if answer == nil {
		return nil
	}
	return json.Unmarshal(data, answer)
}

func (e *engine) create(n wire.NewConnection) (wire.Connection, error) {
	if n.Label == "" {
		n.Label = n.Type
	}
	var c wire.Connection
	err := e.do(http.MethodPost, "/v1/connections", n, &c)
	return c, err
}

// add creates a connection that has to be accepted and returns its id.
func (e *engine) add(typ, root string, options map[string]string) string {
	e.t.Helper()
	c, err := e.create(wire.NewConnection{Type: typ, Root: root, Options: options})
	if err != nil {
		e.t.Fatalf("adding %s: %v", typ, err)
	}
	return c.ID
}

func (e *engine) list(id, path string) (wire.Listing, error) {
	var l wire.Listing
	err := e.do(http.MethodGet, "/v1/connections/"+id+"/files?path="+url.QueryEscape(path), nil, &l)
	return l, err
}

func (e *engine) trust(c *wire.Challenge, decision string) error {
	return e.do(http.MethodPost, "/v1/trust/"+c.ID, wire.TrustDecision{Decision: decision}, nil)
}

// addTrusted adds a connection to a test server and approves the key of the server.
func (e *engine) addTrusted(server *testssh.Server) string {
	e.t.Helper()
	return e.addTrustedWith(server.Options())
}

func (e *engine) addTrustedWith(options map[string]string) string {
	e.t.Helper()
	id := e.add("sftp", "", options)
	_, err := e.list(id, "")
	if err := e.trust(wantChallenge(e.t, err), wire.DecisionAccept); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// run runs a command without a terminal, as a script does.
func (e *engine) run(input string, args ...string) (out, errOut string, code int) {
	e.t.Helper()
	c := e.command(args...)
	var o, eo bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = strings.NewReader(input), &o, &eo
	if err := c.Run(); err != nil && c.ProcessState == nil {
		e.t.Fatal(err)
	}
	e.noSecret("the output of "+strings.Join(args, " "), o.String()+eo.String())
	return o.String(), eo.String(), c.ProcessState.ExitCode()
}

// wantCode fails the test unless err is a wire.Error with the code.
func wantCode(t *testing.T, err error, code wire.Code) *wire.Error {
	t.Helper()
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != code {
		t.Fatalf("got error %v, want code %s", err, code)
	}
	return e
}

func wantChallenge(t *testing.T, err error) *wire.Challenge {
	t.Helper()
	e := wantCode(t, err, wire.CodeTrustRequired)
	if e.Details == nil || e.Details.Challenge == nil {
		t.Fatalf("%v has no challenge", err)
	}
	return e.Details.Challenge
}

func wantNames(t *testing.T, l wire.Listing, names ...string) {
	t.Helper()
	got := map[string]bool{}
	for _, entry := range l.Entries {
		got[entry.Name] = true
	}
	for _, name := range names {
		if !got[name] {
			t.Errorf("%q is missing", name)
		}
	}
	if len(l.Entries) != len(names) || !l.Complete {
		t.Errorf("got %+v, want %q", l, names)
	}
}

func wantTexts(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(got, text) {
			t.Errorf("%s: %q is missing in\n%s", what, text, got)
		}
	}
}
