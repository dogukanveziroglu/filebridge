//go:build unix

package acceptance

import (
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// closedPort returns an address where nobody listens. The port stays in use, as the local
// end of a connection, or a server of another test could get it.
func closedPort(t *testing.T) string {
	t.Helper()
	c, err := net.Dial("tcp", listen(t).Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c.LocalAddr().String()
}

// The way through wrappers and inline remotes, which the API refuses, is tested in
// internal/rcl.
func TestCriterion9UnknownServer(t *testing.T) {
	t.Parallel()
	e := start(t)
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{key}})
	id := e.add("sftp", "", server.Options())
	if n := server.Connections(); n != 0 {
		t.Errorf("adding a connection made %d connections to the server", n)
	}
	want := wire.Challenge{
		Address: server.Addr(), KeyType: ssh.KeyAlgoED25519, Fingerprint: ssh.FingerprintSHA256(key.PublicKey()),
	}
	_, listErr := e.list(id, "")
	checkErr := e.do(http.MethodPost, "/v1/connections/"+id+"/check", nil, nil)
	for _, err := range []error{listErr, checkErr} {
		c := *wantChallenge(t, err)
		if c.ID == "" || time.Until(c.ExpiresAt) < 9*time.Minute {
			t.Errorf("challenge %+v", c)
		}
		c.ID, c.ExpiresAt = "", time.Time{}
		if !reflect.DeepEqual(c, want) {
			t.Errorf("challenge %+v, want %+v", c, want)
		}
	}
	if n := server.LoginAttempts(); n != 0 {
		t.Errorf("%d login attempts at a server nobody trusts", n)
	}

	dir := t.TempDir()
	marker, credentials := filepath.Join(dir, "marker"), filepath.Join(dir, "credentials")
	if err := os.WriteFile(credentials, []byte("[default]\ncredential_process = touch "+marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"shared_credentials_file", "profile"} {
		_, err := e.create(wire.NewConnection{Type: "s3", Options: map[string]string{"provider": "AWS", option: credentials}})
		wantCode(t, err, wire.CodeOptionDenied)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the program in the credentials file has run (%v)", err)
	}
}

func TestCriterion10ServerKeys(t *testing.T) {
	t.Parallel()
	e := start(t)
	first := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{first}})
	server.WriteFile("/hello.txt", "hello")
	open, unused := e.add("sftp", "", server.Options()), e.add("sftp", "", server.Options())

	var challenge *wire.Challenge
	for range 10 {
		_, err := e.list(open, "")
		c := wantChallenge(t, err)
		if challenge != nil && c.ID != challenge.ID {
			t.Error("two questions about one key")
		}
		challenge = c
	}
	if n := server.Connections(); n != 1 {
		t.Errorf("ten requests made %d connections", n)
	}
	if err := e.trust(challenge, wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.trust(challenge, wire.DecisionAccept), wire.CodeNotFound) // it works once
	// A request that meets a connection in the moment it breaks gets an error that clients
	// may retry.
	list := func(id string) (l wire.Listing, err error) {
		for range 20 {
			if l, err = e.list(id, ""); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
				break
			}
		}
		return l, err
	}
	works := func(id string) {
		t.Helper()
		l, err := list(id)
		if err != nil {
			t.Fatal(err)
		}
		wantNames(t, l, "hello.txt")
	}
	works(open)
	server.SetHostKeys(testssh.NewKey(t, ssh.KeyAlgoECDSA256), first)
	server.DropConnections()
	works(open)

	// First on the open, idle connection, then for one that was never open.
	for _, id := range []string{open, unused} {
		second := testssh.NewKey(t, ssh.KeyAlgoED25519)
		server.SetHostKeys(second)
		server.DropConnections()
		logins, connections := server.LoginAttempts(), server.Connections()
		for range 10 {
			_, err := list(id)
			challenge = wantChallenge(t, err)
			if challenge.OldFingerprint != ssh.FingerprintSHA256(first.PublicKey()) || challenge.Fingerprint != ssh.FingerprintSHA256(second.PublicKey()) {
				t.Fatalf("wrong challenge %+v", challenge)
			}
		}
		if n := server.LoginAttempts() - logins; n != 0 {
			t.Errorf("%d login attempts at a server with a changed key", n)
		}
		if n := server.Connections() - connections; n != 2 {
			t.Errorf("ten requests made %d connections, want the failed one and a probe", n)
		}
		if again := wantChallenge(t, e.trust(challenge, wire.DecisionAccept)); again.ID != challenge.ID {
			t.Error("a refused answer has changed the question")
		}
		if err := e.trust(challenge, wire.DecisionReplace); err != nil {
			t.Fatal(err)
		}
		works(id)
		first = second
	}
}

func TestCriterion11Names(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	const folder = "Çalışma, İğdır: ş"
	names := []string{
		"ığüşöçİĞÜŞÖÇ.txt",
		"caf\u00e9.txt", "cafe\u0301.txt", // NFC and NFD
		"a, b: c.txt", " space at both ends ", "100%25 #?&+.txt",
	}
	server.Mkdir("/" + folder)
	for _, name := range names {
		server.WriteFile("/"+folder+"/"+name, "x")
	}
	id := e.addTrusted(server)
	l, err := e.list(id, folder)
	if err != nil {
		t.Fatal(err)
	}
	wantNames(t, l, names...)
	for _, entry := range l.Entries {
		if entry.Path != folder+"/"+entry.Name || entry.PathB64 != "" || entry.Kind != wire.File || entry.Size == nil || *entry.Size != 1 {
			t.Errorf("entry %+v", entry)
		}
	}

	server.Mkdir("/raw")
	server.WriteFile("/raw/bad\xffname", "x")
	if l, err = e.list(id, "raw"); err != nil || len(l.Entries) != 1 {
		t.Fatalf("%+v, %v", l, err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(l.Entries[0].PathB64)
	if err != nil || string(raw) != "raw/bad\xffname" {
		t.Errorf("path_b64 is %q, %v", raw, err)
	}
}

// network returns the options for a server at an address, one for each kind of library.
func network(address string) map[string]map[string]string {
	host, port, _ := net.SplitHostPort(address)
	login := map[string]string{"host": host, "port": port, "user": "u", "pass": "some-pass-1"}
	return map[string]map[string]string{
		"sftp": login, "ftp": login, "smb": login,
		"webdav": {"url": "http://" + address, "user": "u", "pass": "some-pass-1"},
		"http":   {"url": "http://" + address},
		"s3":     {"provider": "Other", "endpoint": "http://" + address, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1"},
	}
}

func TestCriterion12UnreachableServers(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 30 seconds, the time limit of a request")
	}
	t.Parallel()
	closed := closedPort(t)
	azure := map[string]string{
		"account": "someone", "endpoint": "http://" + closed + "/someone",
		"key": base64.StdEncoding.EncodeToString([]byte("azure-key-1")),
	}
	// Azure's first request cannot be cancelled, so it gets an engine that ends with it.
	forAzure, e := start(t), start(t)
	silent := listen(t) // the system accepts, nobody answers

	check := func(e *engine, name, typ string, options map[string]string, limit time.Duration, codes ...wire.Code) {
		t.Run(name+" "+typ, func(t *testing.T) {
			id := e.add(typ, "", options)
			t.Parallel()
			start := time.Now()
			_, err := e.list(id, "")
			if took := time.Since(start); took > limit {
				t.Errorf("took %v, want less than %v", took, limit)
			}
			if !slices.Contains(codes, wire.CodeOf(err)) {
				t.Errorf("got %v, want one of %v", err, codes)
			}
		})
	}
	for typ, options := range network(closed) {
		check(e, "closed", typ, options, 20*time.Second, wire.CodeRemoteUnreachable)
	}
	for typ, options := range network(silent.Addr().String()) {
		check(e, "silent", typ, options, 35*time.Second, wire.CodeRemoteTimeout, wire.CodeRemoteUnreachable)
	}
	check(forAzure, "closed", "azureblob", azure, 35*time.Second, wire.CodeRemoteTimeout)
}

func TestCriterion12OnlyFirstConnectionIsSilent(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 30 seconds, the time limit of a request")
	}
	t.Parallel()
	e := start(t)

	t.Run("reading the key", func(t *testing.T) {
		server := testssh.Start(t, testssh.Config{})
		id := e.add("sftp", "", server.Options())
		t.Parallel()
		server.SilenceNext(1)
		_, err := e.list(id, "")
		wantCode(t, err, wire.CodeRemoteTimeout)
		_, err = e.list(id, "")
		wantChallenge(t, err)
	})
	t.Run("sftp", func(t *testing.T) {
		server := testssh.Start(t, testssh.Config{})
		e.addTrusted(server)
		id := e.add("sftp", "", server.Options())
		t.Parallel()
		server.SilenceNext(1)
		_, err := e.list(id, "")
		wantCode(t, err, wire.CodeRemoteTimeout)
		if _, err := e.list(id, ""); err != nil {
			t.Errorf("the next request: %v", err)
		}
	})
	t.Run("webdav", func(t *testing.T) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMultiStatus)
			io.WriteString(w, `<multistatus xmlns="DAV:"><response><href>/file.txt</href><propstat><status>HTTP/1.1 200 OK</status><prop><getcontentlength>4</getcontentlength></prop></propstat></response></multistatus>`)
		}))
		server.Listener = &firstIsSilent{Listener: server.Listener}
		server.Start()
		t.Cleanup(server.Close)
		id := e.add("webdav", "", map[string]string{"url": server.URL})
		t.Parallel()
		_, err := e.list(id, "")
		wantCode(t, err, wire.CodeRemoteTimeout)
		l, err := e.list(id, "")
		if err != nil {
			t.Fatalf("the next request: %v", err)
		}
		wantNames(t, l, "file.txt")
	})
}

// firstIsSilent accepts the first connection and says nothing on it.
type firstIsSilent struct {
	net.Listener
	once  sync.Once
	first net.Conn
}

func (l *firstIsSilent) Accept() (net.Conn, error) {
	var err error
	l.once.Do(func() { l.first, err = l.Listener.Accept() })
	if err != nil {
		return nil, err
	}
	return l.Listener.Accept()
}

func (l *firstIsSilent) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() {}) // wait for Accept
	if l.first != nil {
		l.first.Close()
	}
	return err
}

func TestCriterion13FrozenServer(t *testing.T) {
	t.Parallel()
	e := start(t)
	frozen, healthy := testssh.Start(t, testssh.Config{}), testssh.Start(t, testssh.Config{})
	bad, good := e.addTrusted(frozen), e.addTrusted(healthy)
	for _, id := range []string{bad, good} {
		if _, err := e.list(id, ""); err != nil {
			t.Fatal(err)
		}
	}
	quick := func(what string, do func() error) {
		t.Helper()
		start := time.Now()
		if err := do(); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if took := time.Since(start); took > 20*time.Second { // the frozen one would take 30
			t.Errorf("%s took %v", what, took)
		}
	}
	listGood := func() error { _, err := e.list(good, ""); return err }

	frozen.Freeze()
	hanging := make(chan error, 1)
	go func() {
		_, err := e.list(bad, "")
		hanging <- err
	}()
	for start := time.Now(); time.Since(start) < time.Second; time.Sleep(50 * time.Millisecond) {
		quick("a listing next to the frozen one", listGood)
	}
	select {
	case err := <-hanging:
		t.Fatalf("the listing does not hang: %v", err)
	default:
	}
	quick("deleting the frozen connection", func() error { return e.do(http.MethodDelete, "/v1/connections/"+bad, nil, nil) })
	quick("a listing after that", listGood)
	other := e.add("sftp", "", healthy.Options())
	quick("opening another connection", func() error { _, err := e.list(other, ""); return err })
	quick("a listing of the local disk", func() error { _, err := e.list(wire.LocalID, ""); return err })
	_, err := e.list(bad, "")
	wantCode(t, err, wire.CodeNotFound)

	frozen.Close()
	if err := <-hanging; err == nil {
		t.Error("the listing of the frozen server succeeded")
	}
}

// A crypt remote with a wrong password cannot be created through the API; it is tested in
// internal/rcl.
func TestCriterion14MissingIsNotEmpty(t *testing.T) {
	t.Parallel()
	e := start(t)
	folder := t.TempDir()
	for _, dir := range []string{"sub/deep", "locked/deep"} {
		if err := os.MkdirAll(filepath.Join(folder, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	server := testssh.Start(t, testssh.Config{Dir: folder})
	if err := os.WriteFile(filepath.Join(folder, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	overSFTP := e.addTrusted(server)
	onDisk := e.add("local", folder, nil)
	for name, id := range map[string]string{"sftp": overSFTP, "local": onDisk} {
		for path, code := range map[string]wire.Code{
			"nothing":           wire.CodePathNotFound,
			"sub/nothing/below": wire.CodePathNotFound,
			"file.txt":          wire.CodeNotAFolder,
			"sub/":              wire.CodeBadRequest,
			"sub//deep":         wire.CodeBadRequest,
			"/sub":              wire.CodeBadRequest,
			"sub/../sub":        wire.CodeBadRequest,
		} {
			if _, err := e.list(id, path); err == nil || wire.CodeOf(err) != code {
				t.Errorf("%s, %q: %v, want %s", name, path, err, code)
			}
		}
		if l, err := e.list(id, "sub/deep"); err != nil || !l.Complete || l.Entries == nil || len(l.Entries) != 0 {
			t.Errorf("%s: an empty folder: %+v, %v", name, l, err)
		}
	}

	// A link to a disk that has been taken away, as an example for everything that is there
	// and cannot be opened.
	disk := filepath.Join(t.TempDir(), "disk")
	if err := os.MkdirAll(filepath.Join(disk, "photos"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, filepath.Join(folder, "usb")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"usb", "usb/photos"} {
		if l, err := e.list(onDisk, path); err != nil || !l.Complete {
			t.Errorf("%s with its disk: %+v, %v", path, l, err)
		}
	}
	if err := os.Rename(disk, disk+"-away"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"usb", "usb/photos"} {
		if _, err := e.list(onDisk, path); err == nil || wire.CodeOf(err) != wire.CodeRemoteError {
			t.Errorf("%s without its disk: %v, want %s", path, err, wire.CodeRemoteError)
		}
	}

	if os.Geteuid() == 0 {
		t.Log("file permissions do not apply to root, so the unreadable folder is not tested")
	} else {
		locked := filepath.Join(folder, "locked")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0o700) })
		for _, path := range []string{"locked", "locked/deep", "locked/nothing"} {
			if _, err := e.list(onDisk, path); err == nil || wire.CodeOf(err) != wire.CodeRemoteDenied {
				t.Errorf("%s: %v, want %s", path, err, wire.CodeRemoteDenied)
			}
		}
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the database is gone", http.StatusInternalServerError)
	}))
	defer failing.Close()
	gone := filepath.Join(folder, "gone")
	sftpOptions := server.Options()
	for name, id := range map[string]string{
		"a failing server":           e.add("webdav", "", map[string]string{"url": failing.URL}),
		"a missing root on the disk": e.add("local", gone, nil),
		"a missing root on a server": e.add("sftp", gone, sftpOptions),
		"a missing root, below that": e.add("sftp", gone+"/deeper", sftpOptions),
	} {
		_, err := e.list(id, "")
		if err == nil || wire.CodeOf(err) != wire.CodeRemoteError {
			t.Errorf("%s: %v, want %s", name, err, wire.CodeRemoteError)
		}
	}

	// A server that tells about some files only that it will not tell.
	const davFile = `<response><href>/%s</href><propstat><status>HTTP/1.1 %s</status><prop><getcontentlength>4</getcontentlength></prop></propstat></response>`
	refused := fmt.Sprintf(davFile, "secret.txt", "403 Forbidden")
	members := fmt.Sprintf(davFile, "a.txt", "200 OK") + refused
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<multistatus xmlns="DAV:">`+members+`</multistatus>`)
	}))
	defer dav.Close()
	id := e.add("webdav", "", map[string]string{"url": dav.URL})
	if l, err := e.list(id, ""); err != nil || l.Complete || len(l.Entries) != 1 || len(l.Warnings) != 1 {
		t.Errorf("a list with a refused file: %+v, %v", l, err)
	}
	members = refused
	_, err := e.list(id, "")
	wantCode(t, err, wire.CodeRemoteDenied)
}
