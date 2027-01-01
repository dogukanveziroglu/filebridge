package rcl

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/lib/env"
	"golang.org/x/crypto/ssh"
)

// wrappers returns the options of every backend that builds on another one.
func wrappers(remote string) map[string]map[string]string {
	return map[string]map[string]string{
		"alias":    {"remote": remote},
		"archive":  {"remote": remote},
		"cache":    {"remote": remote},
		"chunker":  {"remote": remote},
		"combine":  {"upstreams": `"part=` + remote + `"`},
		"compress": {"remote": remote},
		"crypt":    {"remote": remote, "password": obscure.MustObscure("crypt-pass-1")},
		"hasher":   {"remote": remote},
		"union":    {"upstreams": `"` + remote + `" "` + remote + `folder"`},
	}
}

func inlineSFTP(server *testssh.Server, extra string) string {
	o := server.Options()
	return ":sftp,host=" + o["host"] + ",port=" + o["port"] + ",user=" + o["user"] +
		",pass=" + obscure.MustObscure(o["pass"]) + extra + ":"
}

func TestUnknownServerGetsNoLogin(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{key}})
	server.Mkdir("/folder")

	ids := []string{
		s.addSFTP("c_direct", server),
		s.add("c_inline", "alias", map[string]string{"remote": inlineSFTP(server, "")}),
	}
	for typ, options := range wrappers("c_direct:") {
		if typ == "cache" && runtime.GOOS == "windows" {
			continue // it leaves a file open, which Windows does not delete at the end
		}
		ids = append(ids, s.add("c_"+typ, typ, options))
	}
	for _, id := range ids {
		c := wantChallenge(t, openOnly(r, id))
		if c.Fingerprint != ssh.FingerprintSHA256(key.PublicKey()) || c.Address != server.Addr() ||
			c.KeyType != ssh.KeyAlgoED25519 || c.OldFingerprint != "" {
			t.Errorf("%s: wrong challenge %+v", id, c)
		}
	}
	disabled := s.add("c_disabled", "alias", map[string]string{"remote": inlineSFTP(server, ",known_hosts_file=none")})
	wantCode(t, openOnly(r, disabled), wire.CodeOptionDenied)

	if got := server.LoginAttempts(); got != 0 {
		t.Errorf("%d login attempts at a server nobody trusts", got)
	}
	if got := server.Connections(); got != 1 {
		t.Errorf("%d connections, want one probe", got)
	}

	// The same connections work after the approval, and leave nothing open.
	if err := r.Answer(t.Context(), wantChallenge(t, openOnly(r, "c_direct")).ID, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := openOnly(r, id); err != nil {
			t.Errorf("%s after the approval: %v", id, err)
		}
	}
	r.Invalidate("c_direct")
	r.Invalidate("c_inline")
	r.mu.Lock()
	for id, g := range r.generations {
		if g.current != nil {
			t.Errorf("%s did not notice that the connection below it has changed", id)
		}
	}
	r.mu.Unlock()
	eventually(t, "all connections to be closed", func() bool { return server.OpenConnections() == 0 })
}

// Wrappers first open a path as a file. The connection for that must not stay open.
// rclone would open the two for ever and fill the memory.
func TestCircleOfReferencesEnds(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_one", "alias", map[string]string{"remote": "c_two:x"})
	s.add("c_two", "alias", map[string]string{"remote": "c_one:x"})
	s.add("c_left", "union", map[string]string{"upstreams": "c_right:x c_right:y"})
	s.add("c_right", "combine", map[string]string{"upstreams": "x=c_left:x y=c_left:y"})
	for _, id := range []string{"c_one", "c_left"} {
		wantCode(t, openOnly(r, id), wire.CodeOptionInvalid)
	}
	// A long chain that ends is fine.
	s.add("c_0", "local", nil)
	for n := range maxNested - 1 {
		s.add(fmt.Sprintf("c_%d", n+1), "alias", map[string]string{"remote": fmt.Sprintf("c_%d:%s", n, t.TempDir())})
	}
	if err := openOnly(r, fmt.Sprintf("c_%d", maxNested-1)); err != nil {
		t.Error(err)
	}
}

// A union opens all its folders at once.
func TestLimitOfBackendsThatOpenAtOnce(t *testing.T) {
	var o opening
	var opened atomic.Int32
	var all sync.WaitGroup
	for range 2 * maxNested {
		all.Go(func() {
			if _, ok := o.saw("c_one", "local"); ok {
				opened.Add(1)
			}
		})
	}
	all.Wait()
	if opened.Load() != maxNested || len(o.connections) != maxNested {
		t.Errorf("%d may open, %d are noted", opened.Load(), len(o.connections))
	}
}

func TestLeftoverBackendsAreClosed(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_ssh", testssh.Config{})
	server.Mkdir("/folder")
	s.add("c_top", "compress", map[string]string{"remote": "c_ssh:/folder"})
	if err := openOnly(r, "c_top"); err != nil {
		t.Fatal(err)
	}
	if got := server.Connections(); got < 2 {
		t.Fatalf("%d connections: this test no longer tests anything", got)
	}
	eventually(t, "the extra connection to be closed", func() bool { return server.OpenConnections() == 1 })
}

func TestOverrideIsRefused(t *testing.T) {
	r, s := testRuntime(t, nil)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	webdav := ":webdav,url='" + server.URL + "',user=u,pass=" + obscure.MustObscure("dav-pass-1")
	for _, option := range []string{"override.no_check_certificate", "global.no_check_certificate"} {
		id := s.add("c_dav", "alias", map[string]string{"remote": webdav + "," + option + "=true:"})
		e := wantCode(t, openOnly(r, id), wire.CodeOptionDenied)
		if e.Details == nil || e.Details.Field != option {
			t.Errorf("%s: the error does not name the option: %+v", option, e)
		}
		r.Invalidate(id)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

// The rules of internal/connection hold for imported data only because the guard repeats
// them.
func TestUnencryptedConnectionIsRefused(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(key, []byte(`{"type":"service_account","token_uri":"http://server.invalid/token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		typ, field string
		options    map[string]string
	}{
		{"ftp", "explicit_tls", map[string]string{"host": "server.invalid"}},
		{"webdav", "url", map[string]string{"url": "http://server.invalid"}},
		{"google cloud storage", "service_account_file", map[string]string{"service_account_file": key}},
	} {
		e := wantCode(t, openOnly(r, s.add("c_"+test.typ, test.typ, test.options)), wire.CodeOptionDenied)
		if e.Details == nil || e.Details.Field != test.field {
			t.Errorf("%s: the error does not name the option: %+v", test.typ, e)
		}
	}
}

// The file can change between the guard and NewFs. A private endpoint must get exactly the credentials that passed the guard.
func TestGoogleKeyReadAtOpening(t *testing.T) {
	r, _ := testRuntime(t, nil)
	const provider = "google cloud storage"
	ri, err := fs.Find(provider)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key.json")
	options := configmap.Simple{"endpoint": "https://example.com", "env_auth": "true", "service_account_file": path}
	check := func() (configmap.Simple, error) {
		return r.check(t.Context(), &opening{}, provider, ri.Options, options)
	}
	_, err = check()
	wantCode(t, err, wire.CodeOptionInvalid)
	const key = `{"type":"service_account","token_uri":"https://oauth2.googleapis.com/token"}`
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	managed, err := check()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if file, ok := managed.Get("service_account_file"); !ok || file != "" || managed["service_account_credentials"] != key || managed["env_auth"] != "false" {
		t.Error("the backend could read a different file or use the account of this computer")
	}
	if options["service_account_credentials"] != "" || options["env_auth"] != "true" {
		t.Error("checking the key changed the saved connection")
	}
	_, err = check()
	wantCode(t, err, wire.CodeOptionInvalid)
}

// An empty token at the first read would make the Google backend try the sign-in of this computer at another server.
func TestGoogleSignInAtOpening(t *testing.T) {
	r, s := testRuntime(t, nil)
	const provider = "google cloud storage"
	ri, err := fs.Find(provider)
	if err != nil {
		t.Fatal(err)
	}
	const first = `{"access_token":"first"}`
	const next = `{"access_token":"next"}`
	s.add("c_1", provider, map[string]string{"endpoint": "https://example.com", "token": first})
	var called bool
	backend := func(_ context.Context, _, _ string, m configmap.Mapper) (fs.Fs, error) {
		called = true
		if err := r.Edit("c_1", nil, withOptions(map[string]string{"token": next})); err != nil {
			return nil, err
		}
		if token, found := m.Get("token"); !found || token != first {
			t.Error("the first read lost the checked sign-in")
		}
		if _, found := m.Get("token"); found {
			t.Error("the old backend could read a sign-in again after a change")
		}
		m.Set("token", first)
		return object.MemoryFs, nil
	}
	_, err = r.guard(t.Context(), provider, ri.Options, backend, "c_1", "", fs.ConfigMap(ri.Prefix, ri.Options, "c_1", nil))
	if err != nil || !called || s.token(t, "c_1") != next {
		t.Errorf("called %t, error %v, or the new sign-in was overwritten", called, err)
	}
}

func TestCredentialProcessDoesNotRun(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := t.TempDir()
	marker, credentials := filepath.Join(dir, "marker"), filepath.Join(dir, "credentials")
	content := "[default]\ncredential_process = touch " + marker + "\n"
	if err := os.WriteFile(credentials, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	options := map[string]string{
		"provider": "Other", "endpoint": server.URL, "env_auth": "true", "shared_credentials_file": credentials,
	}
	s.add("c_s3", "s3", options)
	s.add("c_inline", "alias", map[string]string{
		"remote": ":s3,provider=Other,env_auth=true,shared_credentials_file='" + credentials + "',endpoint='" + server.URL + "':bucket",
	})
	for _, id := range []string{"c_s3", "c_inline"} {
		wantCode(t, openOnly(r, id), wire.CodeOptionDenied)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the program in the credentials file has run (%v)", err)
	}
}

// FTP, Swift, Azure and Proton Drive share one transport.
func TestSharedTransportIsStrict(t *testing.T) {
	testRuntime(t, nil)
	ctx, ci := fs.AddConfig(t.Context())
	ci.InsecureSkipVerify = true
	if fshttp.NewTransport(ctx).TLSClientConfig.InsecureSkipVerify {
		t.Error("one connection can switch off certificate checks for others")
	}
}

// The sign-in of one Proton Drive account must not end in the connection of another. Nothing is
// asked here, because the refusal comes before the first request.
func TestOnlyOneProtonAccount(t *testing.T) {
	r, s := testRuntime(t, nil)
	setProtonAccount("first@example.com")
	defer setProtonAccount("")
	s.add("c_proton", "protondrive", map[string]string{"username": "second@example.com", "password": obscure.MustObscure("secret-4711")})
	err := openOnly(r, "c_proton")
	wantCode(t, err, wire.CodeOptionDenied)
	if !strings.Contains(err.Error(), "only one Proton Drive account") {
		t.Errorf("got %v", err)
	}
}

// What the guard notes or decides has to be about the options that the backend gets, whenever somebody changes them.
func TestGuardSeesWhatTheBackendGets(t *testing.T) {
	r, s := testRuntime(t, nil)
	defer setProtonAccount("")
	for _, test := range []struct {
		typ, option, old, new string
		// sees returns the value from which the guard has gone out. tries is the number of tries that it has set for the backend.
		sees func(tries int) string
	}{
		{"protondrive", "username", "anna@example.com", "bert@example.com", func(int) string {
			protonAccount.mu.Lock()
			defer protonAccount.mu.Unlock()
			return protonAccount.name
		}},
		{"ftp", "explicit_tls", "true", "false", func(tries int) string { return strconv.FormatBool(tries == 1) }},
	} {
		ri, err := fs.Find(test.typ)
		if err != nil {
			t.Fatal(err)
		}
		for n, opened := 1, 0; ; n++ {
			setProtonAccount("")
			s.add("c_1", test.typ, map[string]string{test.option: test.old})
			hasHappened := s.beforeRead(n, func() { _ = r.Edit("c_1", nil, withOptions(map[string]string{test.option: test.new})) })
			got, tries := "", 0
			backend := func(ctx context.Context, _, _ string, m configmap.Mapper) (fs.Fs, error) {
				got, _ = m.Get(test.option)
				tries = fs.GetConfig(ctx).LowLevelRetries
				return object.MemoryFs, nil
			}
			_, err := r.guard(t.Context(), test.typ, ri.Options, backend, "c_1", "", fs.ConfigMap(ri.Prefix, ri.Options, "c_1", nil))
			if hasChanged := hasHappened(); err == nil {
				opened++
				if seen := test.sees(tries); seen != got {
					t.Errorf("%s with a change before read %d: the guard has seen %q, and the backend %q", test.typ, n, seen, got)
				}
				if !hasChanged {
					if opened == 1 {
						t.Errorf("%s was never opened during a change", test.typ)
					}
					break
				}
			} else if !hasChanged {
				t.Fatal(err)
			}
		}
	}
}

// The guard looks up the server, and the backend its password. Somebody enters both anew meanwhile, and what is in the store by then counts
// only a moment later.
func TestServerAndPasswordAreOfOneTime(t *testing.T) {
	r, s := testRuntime(t, nil)
	for _, host := range []string{"first.example", "second.example"} {
		key := testssh.NewKey(t, ssh.KeyAlgoED25519).PublicKey()
		_ = s.Trust(store.TrustedKey{Address: host + ":22", Type: key.Type(), Key: base64.StdEncoding.EncodeToString(key.Marshal())})
	}
	ri, err := fs.Find("sftp")
	if err != nil {
		t.Fatal(err)
	}
	options := func(host, password string) map[string]string {
		return map[string]string{"host": host, "user": "me", "pass": password}
	}
	change := func(host, password string) {
		if err := r.Edit("c_1", nil, withOptions(options(host, password))); err != nil {
			t.Error(err)
		}
	}
	check := func(what string, n int, m configmap.Getter) {
		host, _ := m.Get("host")
		password, _ := m.Get("pass")
		if pair := host + " " + password; pair != "first.example one" && pair != "second.example two" {
			t.Errorf("%s with a change before read %d: %s", what, n, pair)
		}
	}
	s.editing = func(edit func() error) error {
		err := edit()
		time.Sleep(5 * time.Millisecond) // longer than beforeRead waits
		return err
	}
	for n, opened := 1, 0; ; n++ {
		s.add("c_1", "sftp", options("first.example", "one"))
		hasHappened := s.beforeRead(n, func() { change("second.example", "two") })
		backend := func(_ context.Context, _, _ string, m configmap.Mapper) (fs.Fs, error) {
			opened++
			check("opened", n, m)
			return nil, fs.ErrorPermissionDenied
		}
		_, _ = r.guard(t.Context(), "sftp", ri.Options, backend, "c_1", "", fs.ConfigMap(ri.Prefix, ri.Options, "c_1", nil))
		if !hasHappened() {
			if opened < 2 {
				t.Error("it was never opened during a change")
			}
			break
		}
	}
	// What a backend remembers for the time after a change.
	for n := 1; ; n++ {
		s.add("c_1", "sftp", options("first.example", "one"))
		hasHappened := s.beforeRead(n, func() { change("second.example", "two") })
		m := optionsOf(t, r, "sftp", "c_1")
		if !hasHappened() {
			break
		}
		change("third.example", "three")
		check("remembered", n, m)
	}
}

func setProtonAccount(name string) {
	protonAccount.mu.Lock()
	defer protonAccount.mu.Unlock()
	protonAccount.name = name
}

// Some libraries of providers use http.DefaultTransport, and rclone copies it for every client.
func TestHTTP2AfterUseOfTheDefaultTransport(t *testing.T) {
	testRuntime(t, nil)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	ctx, ci := fs.AddConfig(t.Context())
	ci.InsecureSkipVerify = true // the server has made its own certificate
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		if resp, err := http.Get("http://" + server.Listener.Addr().String()); err == nil { // it answers without TLS that it wants TLS
			_ = resp.Body.Close()
		}
	})
	for range 3 {
		resp, err := fshttp.NewClient(ctx).Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.ProtoMajor != 2 {
			t.Errorf("the client speaks HTTP/%d", resp.ProtoMajor)
		}
	}
}

func TestSecretsReachTheRedactor(t *testing.T) {
	r, s := testRuntime(t, nil)
	trustedServer(t, s, "c_ssh", testssh.Config{})
	if err := openOnly(r, "c_ssh"); err != nil {
		t.Fatal(err)
	}
	c, _ := s.Connection("c_ssh")
	for _, secret := range []string{testssh.Password, c.Options["pass"]} {
		if got := r.redactor.String("x " + secret); strings.Contains(got, secret) {
			t.Errorf("not redacted: %q", got)
		}
	}
	r.config.SetValue(s.add("c_drive", "drive", nil), "token", `{"access_token":"access-4711","refresh_token":"refresh-4711"}`)
	if got := r.redactor.String("access-4711 refresh-4711"); strings.Contains(got, "4711") {
		t.Errorf("token not redacted: %q", got)
	}
}

// Servers repeat what they got, which is not always the whole option.
func TestPartsOfSecretsReachTheRedactor(t *testing.T) {
	r, _ := testRuntime(t, nil)
	basic := func(login string) string { return base64.StdEncoding.EncodeToString([]byte(login)) }
	r.learnAll("webdav", map[string]string{
		"user": "me", "pass": obscure.MustObscure("hunter2-hunter2"),
		"headers": `X-Api-Key,key-4711-abc,Cookie,"a=x; sess=cookie-4711",Authorization,Bearer bearer-4711,OCS-APIRequest,true`,
	})
	// Go sends a header without the spaces around it, and servers take it apart.
	r.learnAll("webdav", map[string]string{"headers": `X-Api-Key, key-4712-abc, X-Other ,"key-4713-abc "`})
	r.learnAll("webdav", map[string]string{
		"headers": `X-Access-Token,Bearer bearer-4714,X-Other,Basic ` + basic("name-4718:") + `,Authorization, Basic ` + basic("me:basic-4715") + `, Cookie,"flag; sess=cookie-4716; other=""cookie-4717"""`,
	})
	r.learnAll("azureblob", map[string]string{"connection_string": "BlobEndpoint=http://127.0.0.1:1/;SharedAccessSignature=sig=Zmlyc3Qtc2ln%3D&sv=1"})
	r.learnAll("azureblob", map[string]string{"sas_url": "https://a.example/c?sv=2020-01-01&sig=c2lnNDcxMWFi%2BYw%3D%3D&se=x"})
	r.learnAll("azurefiles", map[string]string{"connection_string": "AccountName=me;AccountKey=YWNjb3VudC1rZXk=;SharedAccessSignature=sv=1&sig=c2Vjb25kLXNpZw%3D%3D"})
	r.learnAll("http", map[string]string{"url": "https://you:in-the-url@server.example/"})
	r.learnAll("pixeldrain", map[string]string{"api_key": "drain-4711"})
	r.learnAll("google cloud storage", map[string]string{"token": `{"AccessToken":"old-access-4711","RefreshToken":"old-refresh-4711"}`})
	r.learnAll("google cloud storage", map[string]string{"token": `{"access_token":"new-access-4711","AccessToken":5}`})
	r.learnAll("imagekit", map[string]string{"private_key": "private-4711"})
	for _, text := range []string{
		"key-4711-abc", "cookie-4711", "bearer-4711",
		"old-access-4711", "old-refresh-4711", "new-access-4711",
		"key-4712-abc", "key-4713-abc", "bearer-4714", "basic-4715", "cookie-4716", "cookie-4717", "name-4718", "Zmlyc3Qtc2ln=",
		"c2lnNDcxMWFi+Yw==", "c2lnNDcxMWFi%2BYw%3D%3D", "YWNjb3VudC1rZXk=", "c2Vjb25kLXNpZw==",
		basic("me:hunter2-hunter2"), basic("you:in-the-url"), basic(":drain-4711"), basic("private-4711:"),
	} {
		if got := r.redactor.String("x " + text + " y"); got != "x [redacted] y" {
			t.Errorf("%s became %q", text, got)
		}
	}
	if got := r.redactor.String("complete=true"); got != "complete=true" {
		t.Errorf("ordinary text became %q", got)
	}
}

// With this option the backend shows a file, and reads it back, before it is on the server.
func TestCacheMustNotUploadLater(t *testing.T) {
	r, s := testRuntime(t, nil)
	dir := filepath.Join(t.TempDir(), "uploads")
	s.add("c_disk", "local", nil)
	s.add("c_cache", "cache", map[string]string{"remote": "c_disk:" + t.TempDir(), "tmp_upload_path": dir})
	s.add("c_top", "alias", map[string]string{"remote": "c_cache:"})
	for _, id := range []string{"c_cache", "c_top"} {
		e := wantCode(t, openOnly(r, id), wire.CodeOptionDenied)
		if e.Details == nil || e.Details.Field != "tmp_upload_path" {
			t.Errorf("%s: the error does not name the option: %+v", id, e)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the folder for later uploads was made: %v", err)
	}
}

// With these options, rclone makes up what a server would have to say.
func TestTheServerIsAlwaysAsked(t *testing.T) {
	r, s := testRuntime(t, nil)
	key := map[string]string{"provider": "Minio", "endpoint": "http://127.0.0.1:1", "access_key_id": "key-id-1", "secret_access_key": "key-secret-1"}
	account := map[string]string{"account": "a", "key": "a2V5LTQ3MTE="}
	for i, test := range []struct {
		provider, option string
		options          map[string]string
	}{{"s3", "no_head", key}, {"s3", "no_head_object", key}, {"azureblob", "no_head_object", account}} {
		ri, err := fs.Find(test.provider)
		if err != nil {
			t.Fatal(err)
		}
		managed, err := r.check(t.Context(), &opening{}, test.provider, ri.Options, configmap.Simple(test.options))
		if err != nil || managed[test.option] != "false" {
			t.Errorf("%s: %s is %q, %v", test.provider, test.option, managed[test.option], err)
		}
		options := maps.Clone(test.options)
		options[test.option] = "true"
		id := s.add(fmt.Sprintf("c_%d", i), test.provider, options)
		if e := wantCode(t, openOnly(r, id), wire.CodeOptionDenied); e.Details == nil || e.Details.Field != test.option {
			t.Errorf("%s: %+v", test.provider, e)
		}
	}
}

// Over an object store, compress deletes what somebody else has stored under the name of an
// upload that fails.
func TestCompressNeedsRealFolders(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_sftp", testssh.Config{})
	server.Mkdir("/dir")
	s.add("c_memory", "memory", nil)
	s.add("c_good", "compress", map[string]string{"remote": "c_sftp:/dir"})
	s.add("c_bad", "compress", map[string]string{"remote": "c_memory:bucket"})
	s.add("c_hidden", "crypt", map[string]string{"remote": "c_bad:", "password": obscure.MustObscure("crypt-pass-1")})
	if err := openOnly(r, "c_good"); err != nil {
		t.Error(err)
	}
	for _, id := range []string{"c_bad", "c_hidden"} {
		if e := wantCode(t, openOnly(r, id), wire.CodeOptionDenied); !strings.Contains(e.Message, "compress") {
			t.Error(e)
		}
	}
}

// The engine must never open a folder or a file that it shows itself. It is asked before anything looks there, with the path as the
// system knows it, also for what a wrapper is built on.
func TestGuardAsksForPathsOfThisComputer(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("no volume is shown here")
	}
	r, s := testRuntime(t, nil)
	folder := filepath.Join(t.TempDir(), "a\nb")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	refused := folder
	r.mayOpen = func(path string) error {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, path)
		if path == refused || strings.HasPrefix(path, refused+"/") {
			return wire.Errorf(wire.CodeBadRequest, "not there")
		}
		return nil
	}
	_ = s.Add(store.Connection{ID: "c_local", Type: "local", Root: folder})
	_ = s.Add(store.Connection{ID: "c_none", Type: "local", Root: filepath.Dir(folder) + "／a\nb", Options: map[string]string{"encoding": "None"}}) // for rclone a slash
	ids := []string{"c_local", "c_none"}
	for typ, options := range wrappers(strings.ReplaceAll(folder, "\n", "␊")) {
		ids = append(ids, s.add("c_"+typ, typ, options))
	}
	for _, id := range ids {
		if err := openOnly(r, id); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "not there") {
			t.Errorf("%s: %v; asked for %q", id, err, asked)
		}
	}
	server := trustedServer(t, s, "c_server", testssh.Config{})
	options := server.Options()
	key := filepath.Join(folder, "key")
	wrong := s.add("c_key", "sftp", map[string]string{"host": options["host"], "port": options["port"], "user": options["user"], "key_file": "${FOLDER}/key"})
	t.Setenv("FOLDER", folder)
	e := wantCode(t, openOnly(r, wrong), wire.CodeBadRequest)
	if e.Details == nil || e.Details.Field != "key_file" || server.LoginAttempts() != 0 || !strings.Contains(strings.Join(asked, "\n"), key) {
		t.Errorf("a key file: %+v, asked for %q, with %d logins", e, asked, server.LoginAttempts())
	}
	for _, ticket := range []string{key, "FILE:" + key, "DIR:" + folder} {
		id := s.add("c_ticket", "smb", map[string]string{"host": "127.0.0.1", "port": "1", "use_kerberos": "true", "kerberos_ccache": ticket})
		if e := wantCode(t, openOnly(r, id), wire.CodeBadRequest); e.Details == nil || e.Details.Field != "kerberos_ccache" {
			t.Errorf("%s: %+v", ticket, e)
		}
		if err := s.Delete(id); err != nil {
			t.Fatal(err)
		}
	}
	refused = "nothing"
	if err := openOnly(r, "c_local"); err != nil {
		t.Errorf("a folder that is allowed: %v", err)
	}
	if err := openOnly(r, wire.LocalID); err != nil || asked[len(asked)-1] != "/" {
		t.Errorf("this computer: %v; asked for %q", err, asked)
	}
}

//go:linkname expandForOracle github.com/rclone/rclone/backend/oracleobjectstorage.expandPath
func expandForOracle(path string) string

// rclone can send what is in a file to a server. So each option that names one is asked about with the path that the backend opens, at each opening and
// before it, and so is a new one with the next version of rclone.
func TestGuardAsksForEachFileOfAnOption(t *testing.T) {
	r, s := testRuntime(t, nil)
	t.Setenv("FOLDER", "/of a variable")
	inHome := env.ShellExpand("~/key") // which remembers the home folder of the first time
	if !filepath.IsAbs(inHome) {
		t.Fatalf("got %s", inHome)
	}
	var asked []string
	r.MayName = func(file string) error {
		asked = append(asked, file)
		return wire.Errorf(wire.CodeBadRequest, "not that one")
	}
	seen := 0
	for _, provider := range fs.Registry {
		for _, option := range provider.Options {
			if policy.Classify(describe(provider.Name, option)) != policy.File {
				continue
			}
			seen++
			for value, want := range map[string]string{"/a/key": "/a/key", "~/key": inHome, "$FOLDER/key": "/of a variable/key"} {
				if value != "/a/key" && slices.Contains([]string{"config_file", "sse_customer_key_file", "kerberos_ccache", "unix_socket"}, option.Name) {
					continue // see TestFilesAsBackendsReadThem
				}
				id := s.add("c_file", provider.Name, map[string]string{option.Name: value})
				asked = nil
				e := wantCode(t, openOnly(r, id), wire.CodeOptionDenied)
				if e.Details == nil || e.Details.Field != option.Name || !strings.Contains(e.Message, option.Name) || !strings.HasSuffix(e.Message, "not that one") {
					t.Errorf("%s of %s: %+v", option.Name, provider.Name, e)
				}
				if len(asked) != 1 || filepath.ToSlash(asked[0]) != filepath.ToSlash(want) {
					t.Errorf("%s of %s is %q: asked for %q, want %q", option.Name, provider.Name, value, asked, want)
				}
				if _, err := r.Prepare(t.Context(), store.Connection{Type: provider.Name, Options: map[string]string{option.Name: value}}); wire.CodeOf(err) != wire.CodeOptionDenied {
					t.Errorf("%s of %s in a setup: %v", option.Name, provider.Name, err)
				}
				if err := s.Delete(id); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if seen < 14 {
		t.Errorf("only %d options name a file", seen)
	}
}

func TestFilesAsBackendsReadThem(t *testing.T) {
	t.Setenv("FOLDER", "/of a variable")
	for _, value := range []string{"/a/key", "/a/../b/key", "~/key", "~//key", "~x/a/key", "~/../key", "$FOLDER/key", "/a/$FOLDER/../key", "key", "./key"} {
		if got, want := fileOf("oracleobjectstorage", "sse_customer_key_file", value), expandForOracle(value); got != want {
			t.Errorf("%s: got %q, and the backend opens %q", value, got, want)
		}
	}
	if got, err := os.UserHomeDir(); err != nil || fileOf("oracleobjectstorage", "config_file", "~") != filepath.ToSlash(got) && fileOf("oracleobjectstorage", "config_file", "~") != got {
		t.Errorf("the home folder alone: %v", err)
	}
	for value, want := range map[string]string{"/a/key": "/a/key", "FILE:/a/key": "/a/key", "DIR:/a": "/a", "$FOLDER/key": "$FOLDER/key", "KCM:0": "KCM:0"} {
		if got := fileOf("smb", "kerberos_ccache", value); got != want {
			t.Errorf("the ticket %s: got %q", value, got)
		}
	}
}
