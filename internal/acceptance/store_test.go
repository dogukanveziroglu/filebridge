//go:build unix

package acceptance

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (e *engine) sealed() string { return filepath.Join(e.dirs.Config, "connections.sealed") }

func (e *engine) copyOfSealed() string { return e.sealed() + ".bak" }

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// info returns what GET /v1/engine says.
func (e *engine) info() wire.Engine {
	e.t.Helper()
	var info wire.Engine
	if err := e.do(http.MethodGet, "/v1/engine", nil, &info); err != nil {
		e.t.Fatal(err)
	}
	return info
}

// savedConnections are those of connections without what is another one after each start of the engine.
func (e *engine) savedConnections() []wire.Connection {
	all := e.connections()
	for i := range all {
		all[i].Where, all[i].Contact = "", wire.Contact{}
	}
	return all
}

func (e *engine) connections() []wire.Connection {
	e.t.Helper()
	var all []wire.Connection
	if err := e.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
		e.t.Fatal(err)
	}
	return all
}

// needStore uses every route that needs the store and returns the errors.
func (e *engine) needStore() map[string]error {
	_, create := e.create(wire.NewConnection{Type: "webdav", Options: map[string]string{"url": "https://storage.example.com"}})
	_, files := e.list("c_1", "")
	return map[string]error{
		"list":   e.do(http.MethodGet, "/v1/connections", nil, nil),
		"get":    e.do(http.MethodGet, "/v1/connections/c_1", nil, nil),
		"delete": e.do(http.MethodDelete, "/v1/connections/c_1", nil, nil),
		"check":  e.do(http.MethodPost, "/v1/connections/c_1/check", nil, nil),
		"change": e.do(http.MethodPatch, "/v1/connections/c_1", wire.ConnectionChange{Label: new("x")}, nil),
		"copy":   e.do(http.MethodPost, "/v1/connections/c_1/copies", wire.NewCopy{Label: "x"}, nil),
		"create": create, "files": files,
	}
}

// obscured finds texts that rclone has obscured.
var obscured = regexp.MustCompile(`[A-Za-z0-9_-]{22,}`)

// reveal undoes rclone's obscuring, whose key is public (fs/config/obscure/obscure.go). Tests
// must not import rclone.
func reveal(t *testing.T, text string) string {
	t.Helper()
	key, _ := hex.DecodeString("9c935b48730a554d6bfd7c63c886a92bd390198eb8128afbf4de162b8b95f638")
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(data) < aes.BlockSize {
		return ""
	}
	plain := data[aes.BlockSize:]
	cipher.NewCTR(block, data[:aes.BlockSize]).XORKeyStream(plain, plain)
	return string(plain)
}

// shown returns which of the texts can be read in data, also in obscured or base64 form.
func shown(t *testing.T, data string, texts ...string) (found []string) {
	t.Helper()
	readable := []string{data}
	for _, word := range obscured.FindAllString(data, -1) {
		readable = append(readable, reveal(t, word))
	}
	for _, text := range texts {
		plain := func(s string) bool {
			return strings.Contains(s, text) || strings.Contains(s, base64.StdEncoding.EncodeToString([]byte(text)))
		}
		if slices.ContainsFunc(readable, plain) {
			found = append(found, text)
		}
	}
	return found
}

func TestCriterion4ConnectionsSurviveARestart(t *testing.T) {
	t.Parallel()
	// This one comes from rclone itself.
	if got := shown(t, `{"pass":"Zvnt2IRPHl5uN8QaMH_XQC90pFTbLJQGG39ML-rHEfHW"}`, "a sample password"); len(got) != 1 {
		t.Fatal("an obscured password is not found, so this test proves nothing")
	}
	const label, host, user, password = "Storage in the attic", "storage.example.com", "attic-user", "attic-password"
	e := start(t)
	e.secrets = append(e.secrets, password)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/hello.txt", "hello")
	ssh := e.addTrusted(server)
	if _, err := e.create(wire.NewConnection{Label: label, Type: "webdav", Root: "attic-folder",
		Options: map[string]string{"url": "https://" + host, "user": user, "pass": password}}); err != nil {
		t.Fatal(err)
	}
	// rclone finds out the kind of shell with the first listing, and that is stored as well.
	if _, err := e.list(ssh, ""); err != nil {
		t.Fatal(err)
	}
	before := e.savedConnections()
	if len(before) != 3 {
		t.Fatalf("%d connections", len(before))
	}

	private := []string{label, host, user, password, "attic-folder", server.Addr(), testssh.User, testssh.Password}
	check := func(when string) {
		t.Helper()
		files := 0
		err := filepath.WalkDir(filepath.Dir(e.dirs.Config), func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			files++
			if found := shown(t, string(read(t, path)), private...); len(found) > 0 {
				t.Errorf("%s: %s shows %q", when, path, found)
			}
			return nil
		})
		if err != nil || files < 4 { // the store, its copy and the locks
			t.Errorf("%s: looked at %d files, %v", when, files, err)
		}
	}
	for _, end := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		check("while the engine runs")
		e.stop(end)
		check("after " + end.String())
		e.launch()
		if after := e.savedConnections(); !reflect.DeepEqual(before, after) {
			t.Errorf("after %v: %+v, want %+v", end, after, before)
		}
		// The password and the approved key are there too.
		l, err := e.list(ssh, "")
		if err != nil {
			t.Fatalf("after %v: %v", end, err)
		}
		wantNames(t, l, "hello.txt")
		if info := e.info(); info.Store != string(store.Ready) || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], e.keyFile) {
			t.Errorf("after %v: %+v", end, info)
		}
	}
}

func TestCriterion5WrongKeyAndDamage(t *testing.T) {
	t.Parallel()
	other := prepare(t)
	other.init()

	e := start(t)
	id := e.add("webdav", "", map[string]string{"url": "https://storage.example.com", "pass": "password-4711"})
	e.add("webdav", "", map[string]string{"url": "https://second.example.com"})
	e.secrets = append(e.secrets, "password-4711")
	e.stop(syscall.SIGTERM)
	good, key := read(t, e.sealed()), read(t, e.keyFile)
	changed := func(i int) []byte {
		file := bytes.Clone(good)
		file[i] ^= 1
		return file
	}
	header := bytes.IndexByte(good, '\n')
	reset := func() {
		write(t, e.sealed(), good)
		write(t, e.keyFile, key)
	}

	for _, test := range []struct {
		name    string
		prepare func()
		state   store.State
		code    wire.Code
		text    string // part of the message
	}{
		{"wrong key file", func() { write(t, e.keyFile, read(t, other.keyFile)) }, store.WrongKey, wire.CodeStoreWrongKey, "Put the right key back"},
		{"a key file with something else in it", func() { write(t, e.keyFile, []byte("hello")) }, store.Locked, wire.CodeStoreLocked, "not a key of filebridge"},
		{"no key file", func() {
			if err := os.Remove(e.keyFile); err != nil {
				t.Fatal(err)
			}
		}, store.Locked, wire.CodeStoreLocked, e.keyFile + " does not exist"},
		{"first byte", func() { write(t, e.sealed(), changed(0)) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"a byte of the header", func() { write(t, e.sealed(), changed(bytes.Index(good, []byte(`"nonce":"`))+12)) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"a byte of the content", func() { write(t, e.sealed(), changed((header+len(good))/2)) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"last byte", func() { write(t, e.sealed(), changed(len(good)-1)) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"truncated content", func() { write(t, e.sealed(), good[:len(good)-20]) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"truncated header", func() { write(t, e.sealed(), good[:header/2]) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"empty", func() { write(t, e.sealed(), nil) }, store.Damaged, wire.CodeStoreDamaged, e.copyOfSealed()},
		{"newer version", func() {
			write(t, e.sealed(), bytes.Replace(good, []byte(`"version":1`), []byte(`"version":99`), 1))
		}, store.Damaged, wire.CodeStoreDamaged, "a newer version of filebridge"},
	} {
		reset()
		test.prepare()
		file, copied := read(t, e.sealed()), read(t, e.copyOfSealed())
		e.launch()
		info := e.info()
		if info.Store != string(test.state) || !strings.Contains(strings.Join(info.Warnings, "\n"), test.text) {
			t.Errorf("%s: state %s, warnings %q", test.name, info.Store, info.Warnings)
		}
		for route, err := range e.needStore() {
			if wire.CodeOf(err) != test.code || !strings.Contains(err.Error(), test.text) {
				t.Errorf("%s: %s: %v", test.name, route, err)
			}
		}
		if _, err := e.list(wire.LocalID, ""); err != nil {
			t.Errorf("%s: this computer: %v", test.name, err)
		}
		if out, errOut, code := e.run("", "ls", "file:///"); code != 0 {
			t.Errorf("%s: the address of this computer: code %d, %s%s", test.name, code, out, errOut)
		}
		if out, _, code := e.run("", "status"); code != 0 || !strings.Contains(out, string(test.state)) {
			t.Errorf("%s: status with code %d: %s", test.name, code, out)
		}
		if test.state != store.Damaged {
			// Doing what the message says helps without a restart.
			write(t, e.keyFile, key)
			if n := len(e.connections()); n != 3 {
				t.Errorf("%s: %d connections with the right key", test.name, n)
			}
		}
		if code := e.stop(syscall.SIGTERM); code != 0 {
			t.Errorf("%s: code %d", test.name, code)
		}
		if !bytes.Equal(file, read(t, e.sealed())) || !bytes.Equal(copied, read(t, e.copyOfSealed())) {
			t.Errorf("%s: the engine has changed the file or its copy", test.name)
		}
	}

	// The user follows the text about the copy while the engine runs. The copy stays.
	reset()
	write(t, e.sealed(), good[:header])
	e.launch()
	_, err := e.create(wire.NewConnection{Type: "webdav", Options: map[string]string{"url": "https://third.example.com"}})
	wantCode(t, err, wire.CodeStoreDamaged)
	if hint := fmt.Sprintf("copy %s to %s", e.copyOfSealed(), e.sealed()); !strings.Contains(err.Error(), hint) {
		t.Errorf("%v does not say %q", err, hint)
	}
	restore := func() { write(t, e.sealed(), read(t, e.copyOfSealed())) }
	restore()
	if n := len(e.connections()); n != 2 {
		t.Errorf("%d connections in the version before the last change, want 2", n)
	}
	e.stop(syscall.SIGTERM)

	// The copy after a delete, as the user gets it back.
	reset()
	e.launch()
	if err := e.do(http.MethodDelete, "/v1/connections/"+id, nil, nil); err != nil {
		t.Fatal(err)
	}
	e.stop(syscall.SIGTERM)
	restore()
	e.launch()
	var restored wire.Connection
	if err := e.do(http.MethodGet, "/v1/connections/"+id, nil, &restored); err != nil {
		t.Fatal(err)
	}
	if want := map[string]wire.OptionValue{"url": {Value: "https://storage.example.com"}}; !reflect.DeepEqual(restored.Options, want) {
		t.Errorf("the copy has kept %+v, want %+v", restored.Options, want)
	}
}

func TestCriterion6FailedSave(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	t.Parallel()
	e := start(t)
	e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
	mode := func(m os.FileMode) {
		t.Helper()
		if err := os.Chmod(e.dirs.Config, m); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(e.dirs.Config, 0o700) })
	e.checkFailedSave(func() { mode(0o500) }, func() { mode(0o700) })
}

// checkFailedSave checks that a change does not exist when it cannot be saved, neither now nor
// after a restart, and that changes work again once repair was called.
func (e *engine) checkFailedSave(damage, repair func()) {
	e.t.Helper()
	server := testssh.Start(e.t, testssh.Config{})
	ssh := e.add("sftp", "", server.Options())
	_, err := e.list(ssh, "")
	challenge := wantChallenge(e.t, err)
	before, file := e.savedConnections(), read(e.t, e.sealed())
	damage()
	unchanged := func(when string) {
		e.t.Helper()
		if after := e.savedConnections(); !reflect.DeepEqual(before, after) {
			e.t.Errorf("%s: %+v, want %+v", when, after, before)
		}
	}
	_, err = e.create(wire.NewConnection{Type: "webdav", Options: map[string]string{"url": "https://second.example.com"}})
	wantCode(e.t, err, wire.CodeStoreSaveFailed)
	wantCode(e.t, e.do(http.MethodDelete, "/v1/connections/"+before[1].ID, nil, nil), wire.CodeStoreSaveFailed)
	wantCode(e.t, e.trust(challenge, wire.DecisionAccept), wire.CodeStoreSaveFailed)
	wantCode(e.t, e.do(http.MethodPatch, "/v1/connections/"+before[1].ID, wire.ConnectionChange{Label: new("x"), Note: new("x")}, nil), wire.CodeStoreSaveFailed)
	wantCode(e.t, e.do(http.MethodPost, "/v1/connections/"+before[1].ID+"/copies", wire.NewCopy{Label: "x"}, nil), wire.CodeStoreSaveFailed)
	unchanged("after the failure")
	_, err = e.list(ssh, "")
	wantChallenge(e.t, err)
	repair()
	if !bytes.Equal(file, read(e.t, e.sealed())) {
		e.t.Error("the file has changed")
	}
	e.stop(syscall.SIGTERM)
	e.launch()
	unchanged("after a restart")
	e.add("webdav", "", map[string]string{"url": "https://second.example.com"})
	_, err = e.list(ssh, "")
	challenge = wantChallenge(e.t, err)
	if n := server.LoginAttempts(); n != 0 {
		e.t.Errorf("%d login attempts at a server whose approval was not saved", n)
	}
	if err := e.trust(challenge, wire.DecisionAccept); err != nil {
		e.t.Error(err)
	}
	if _, err := e.list(ssh, ""); err != nil {
		e.t.Error(err)
	}
}

// Several clients add connections at once, and the engine is killed in the middle. Whatever a
// client was told is true afterwards.
func TestKilledDuringSaves(t *testing.T) {
	t.Parallel()
	e := start(t)
	confirmed := map[string]bool{}
	// A slow computer saves less between two kills, and gets more of them.
	const enough = 8
	for round := 0; round < 8 || len(confirmed) < enough && round < 100; round++ {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for client := range 4 {
			wg.Go(func() {
				for i := range 1000 {
					label := fmt.Sprintf("%d-%d-%d", round, client, i)
					c, err := e.create(wire.NewConnection{Label: label, Type: "webdav", Options: map[string]string{"url": "https://storage.example.com"}})
					if err != nil {
						return
					}
					mu.Lock()
					confirmed[c.ID] = true
					mu.Unlock()
				}
			})
		}
		time.Sleep(20*time.Millisecond + time.Duration(rand.IntN(50_000))*time.Microsecond)
		e.stop(syscall.SIGKILL)
		wg.Wait()

		e.launch()
		if info := e.info(); info.Store != string(store.Ready) {
			t.Fatalf("round %d: %+v", round, info)
		}
		all := e.connections()
		found := 0
		for _, c := range all {
			if confirmed[c.ID] {
				found++
			}
		}
		if found != len(confirmed) {
			t.Fatalf("round %d: %d of %d confirmed connections are there", round, found, len(confirmed))
		}
		// Each client can have one more, whose confirmation was lost.
		if extra := len(all) - 1 - found; extra > 4*(round+1) {
			t.Errorf("round %d: %d connections that nobody has added", round, extra)
		}
	}
	if len(confirmed) < enough {
		t.Errorf("only %d connections were added, so this test proves little", len(confirmed))
	}
}

// Without a vault, the user has to decide about the key first.
func TestNoStoreYet(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only on Linux can a test take the vault of the user away")
	}
	t.Parallel()
	e := prepare(t)
	e.launch()
	const command = "filebridge init --key-file PATH"
	if info := e.info(); info.Store != string(store.Uninitialised) || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], command) {
		t.Errorf("got %+v", info)
	}
	for route, err := range e.needStore() {
		if wire.CodeOf(err) != wire.CodeStoreUninitialised || !strings.Contains(err.Error(), command) {
			t.Errorf("%s: %v", route, err)
		}
	}
	if _, err := e.list(wire.LocalID, ""); err != nil {
		t.Errorf("this computer: %v", err)
	}
	if _, errOut, code := e.run("", "init", "--key-file", e.keyFile); code != 3 || !strings.Contains(errOut, "while no engine runs") {
		t.Errorf("init while the engine runs: code %d, %s", code, errOut)
	}
	if _, err := os.Stat(e.keyFile); !os.IsNotExist(err) {
		t.Errorf("the refused command has made a key file: %v", err)
	}
	e.stop(syscall.SIGTERM)
	if _, err := os.Stat(e.sealed()); !os.IsNotExist(err) {
		t.Errorf("there is a store: %v", err)
	}

	e.init()
	if _, errOut, code := e.run("", "init", "--key-file", e.keyFile+"2"); code != 1 || !strings.Contains(errOut, "already") {
		t.Errorf("a second init: code %d, %s", code, errOut)
	}
	e.launch() // needs no option
	e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
}

func TestKeyFileRules(t *testing.T) {
	t.Parallel()
	e := prepare(t)
	inside := filepath.Join(e.dirs.State, "key")
	if _, errOut, code := e.run("", "init", "--key-file", inside); code != 1 || !strings.Contains(errOut, "belongs to the engine") {
		t.Errorf("a key in a folder of the engine: code %d, %s", code, errOut)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Errorf("the refused key file exists: %v", err)
	}

	e.init()
	if info, err := os.Stat(e.keyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key file: %v, %v", info, err)
	}
	if err := os.Chmod(e.keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	e.launch()
	if info := e.info(); info.Store != string(store.Locked) || !strings.Contains(strings.Join(info.Warnings, "\n"), "other users") {
		t.Errorf("a key file that everybody can read: %+v", info)
	}
	if err := os.Chmod(e.keyFile, 0o600); err != nil {
		t.Fatal(err)
	}
	e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
}
