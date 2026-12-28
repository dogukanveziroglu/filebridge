//go:build unix

package acceptance

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var discardLog = log.New(io.Discard, "", 0)

func TestCriterion7EveryProviderHasAForm(t *testing.T) {
	t.Parallel()
	kinds := []wire.Kind{
		wire.KindText, wire.KindPassword, wire.KindBool, wire.KindInt, wire.KindFloat, wire.KindSize,
		wire.KindDuration, wire.KindTime, wire.KindTristate, wire.KindList, wire.KindChoice,
		wire.KindMultiChoice, wire.KindEncoding, wire.KindConnectionRef,
	}
	classes := []policy.Class{
		policy.Plain, policy.Secret, policy.URL, policy.Reference, policy.File, policy.Exec,
		policy.Weakens, policy.Managed, policy.Through,
	}
	e := start(t)
	var all []wire.ProviderSummary
	if err := e.do(http.MethodGet, "/v1/providers", nil, &all); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, summary := range all {
		types = append(types, summary.Type)
		var p wire.Provider
		if err := e.do(http.MethodGet, "/v1/providers/"+url.PathEscape(summary.Type), nil, &p); err != nil {
			t.Errorf("%s: %v", summary.Type, err)
			continue
		}
		if p.Type != summary.Type || p.Title == "" || p.Fields == nil {
			t.Errorf("incomplete form: %+v", p)
		}
		for _, f := range p.Fields {
			if f.Name == "" || !slices.Contains(kinds, f.Kind) || !slices.Contains(classes, policy.Class(f.Class)) {
				t.Errorf("%s: unknown kind or class: %+v", p.Type, f)
			}
			if (f.Kind == wire.KindChoice || f.Kind == wire.KindMultiChoice) && len(f.Choices) == 0 {
				t.Errorf("%s: %s has nothing to choose from", p.Type, f.Name)
			}
		}
	}
	// A provider that is lost would not be noticed above.
	for _, typ := range []string{"local", "sftp", "ftp", "smb", "webdav", "http", "s3", "drive", "onedrive", "dropbox", "azureblob", "b2", "google cloud storage", "crypt", "union"} {
		if !slices.Contains(types, typ) {
			t.Errorf("there is no provider %s", typ)
		}
	}
	if len(types) < 70 {
		t.Errorf("only %d providers", len(types))
	}
}

func TestCriterion8RefusedConnections(t *testing.T) {
	t.Parallel()
	e := start(t)
	type opts = map[string]string
	sftp := func(name, value string) opts { return opts{"host": "server.invalid", name: value} }
	const denied, invalid = wire.CodeOptionDenied, wire.CodeOptionInvalid
	for _, test := range []struct {
		name, typ string
		options   opts
		code      wire.Code
		field     string
	}{
		{"unknown type", "nothing", nil, wire.CodeNotFound, "type"},
		{"unknown option", "sftp", sftp("hots", "x"), invalid, "hots"},
		{"badly formatted value", "sftp", sftp("port", "ssh"), invalid, "port"},
		{"missing required option", "sftp", nil, invalid, "host"},
		{"reference", "crypt", opts{"remote": "local:", "password": "some-pass-1"}, denied, "remote"},
		{"references", "union", opts{"upstreams": "/a /b"}, denied, "upstreams"},
		{"inline remote", "alias", opts{"remote": ":sftp,host=server.invalid:"}, denied, "remote"},
		{"exec", "sftp", sftp("ssh", "touch /never"), denied, "ssh"},
		{"exec through a switch", "azureblob", opts{"account": "a", "env_auth": "true"}, denied, "env_auth"},
		{"weakens", "sftp", sftp("use_insecure_cipher", "true"), denied, "use_insecure_cipher"},
		{"managed", "sftp", sftp("known_hosts_file", "none"), denied, "known_hosts_file"},
		{"global", "sftp", sftp("global.no_check_certificate", "true"), denied, "global.no_check_certificate"},
		{"override", "sftp", sftp("override.no_check_certificate", "true"), denied, "override.no_check_certificate"},
		{"FTP without TLS", "ftp", opts{"host": "server.invalid"}, denied, "explicit_tls"},
		{"WebDAV without TLS", "webdav", opts{"url": "http://server.invalid"}, denied, "url"},
		{"S3 without TLS", "s3", opts{"provider": "Other", "endpoint": "http://server.invalid"}, denied, "endpoint"},
		{"two schemes in an address", "qingstor", opts{"endpoint": "https://http://server.invalid"}, invalid, "endpoint"},
		{"Google key with an address without TLS", "google cloud storage",
			opts{"service_account_credentials": `{"type":"service_account","token_uri":"http://server.invalid/token"}`}, denied, "service_account_credentials"},
		{"sign-in needed", "drive", nil, wire.CodeSetupRequired, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := e.create(wire.NewConnection{Type: test.typ, Options: test.options})
			refused := wantCode(t, err, test.code)
			if test.field != "" && (refused.Details == nil || refused.Details.Field != test.field) {
				t.Errorf("details %+v, want the field %s", refused.Details, test.field)
			}
		})
	}
	var left []wire.Connection
	if err := e.do(http.MethodGet, "/v1/connections", nil, &left); err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].ID != wire.LocalID {
		t.Errorf("left behind: %+v", left)
	}

	// The rules do not stop what is harmless.
	e.add("ftp", "", opts{"host": "127.0.0.1", "port": "1"})
	e.add("ftp", "", opts{"host": "server.invalid", "explicit_tls": "true"})
	e.add("webdav", "", opts{"url": "https://server.invalid"})
}

// Every other test checks its answers and its log for secrets as well, in engine.do and
// engine.finish.
func TestCriterion16SecretsStayInside(t *testing.T) {
	t.Parallel()
	const typed, inURL = `S3cret/päss+wörd "x"`, "url&pass/4711"
	e := start(t)
	e.secrets = append(e.secrets, typed, inURL)

	// A server that tells everybody what it has got, in several spellings.
	var repeated atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		if password == typed || password == inURL {
			repeated.Add(1)
		}
		quoted, _ := json.Marshal(password)
		http.Error(w, fmt.Sprintf("wrong password: %s, %s, %s, %s", password, quoted, url.QueryEscape(password), url.PathEscape(password)), http.StatusBadRequest)
	}))
	defer server.Close()

	c, err := e.create(wire.NewConnection{Type: "webdav", Options: map[string]string{"url": server.URL, "user": "me", "pass": typed}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Options["pass"]; got != (wire.OptionValue{Set: true}) {
		t.Errorf("the password is shown as %+v", got)
	}
	_, err = e.list(c.ID, "")
	if err == nil || !strings.Contains(err.Error(), "wrong password: [redacted]") {
		t.Errorf("the error of the server: %v", err)
	}

	address := strings.Replace(server.URL, "http://", "http://me:"+url.QueryEscape(inURL)+"@", 1)
	c, err = e.create(wire.NewConnection{Type: "http", Options: map[string]string{"url": address}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Options["url"]; !got.Set || got.Value != strings.Replace(server.URL, "http://", "http://me@", 1) {
		t.Errorf("the address is shown as %+v", got)
	}
	if _, err := e.list(c.ID, ""); err == nil {
		t.Error("a refused request gave a listing")
	}
	if err := e.do(http.MethodGet, "/v1/connections", nil, nil); err != nil {
		t.Error(err)
	}
	if repeated.Load() < 2 {
		t.Errorf("the server saw the passwords %d times, so this test proves nothing", repeated.Load())
	}
}

// Some secrets are only a part of an option, or are sent in another form.
func TestCriterion16PartsOfSecretsStayInside(t *testing.T) {
	t.Parallel()
	const inHeader, inCookie, signature, password = "key-4711-abc", "cookie-4711", "c2lnNDcxMWFiYw==", "hunter2-hunter2"
	login := base64.StdEncoding.EncodeToString([]byte("me:" + password))
	e := start(t)
	e.secrets = append(e.secrets, inHeader, inCookie, signature, password, login)

	// It tells everybody the whole request.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, fmt.Sprintf("bad request: %s, key %s, cookie %s, login %s",
			r.URL, r.Header.Get("X-Api-Key"), r.Header.Get("Cookie"), r.Header.Get("Authorization")), http.StatusBadRequest)
	}))
	defer server.Close()
	sas := server.URL + "/container?sv=2020-08-04&se=2099-01-01&sr=c&sp=rl&sig=" + url.QueryEscape(signature)
	for name, test := range map[string]struct {
		typ     string
		options map[string]string
		want    string
	}{
		"headers":   {"webdav", map[string]string{"url": server.URL, "headers": "X-Api-Key," + inHeader + ",Cookie,sess=" + inCookie}, "key [redacted], cookie [redacted]"},
		"signature": {"azureblob", map[string]string{"sas_url": sas}, "sig=[redacted]"},
		"in a connection string": {"azureblob", map[string]string{
			"connection_string": "BlobEndpoint=" + server.URL + "/;SharedAccessSignature=" + strings.SplitN(sas, "?", 2)[1],
		}, "sig=[redacted]"},
		"login": {"webdav", map[string]string{"url": server.URL, "user": "me", "pass": password}, "login Basic [redacted]"},
	} {
		_, err := e.list(e.add(test.typ, "", test.options), "container")
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, test.want)
		}
	}
}

func TestCriterion16ControlCodesAreEscaped(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "\x1b[31mred\u202etxt.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := start(t)
	// rclone has put a visible symbol in the place of the first code already.
	out, errOut, code := e.run("", "ls", e.add("local", folder, nil))
	if code != 0 || !strings.HasSuffix(out, `[31mred\u202etxt.exe`+"\n") || strings.ContainsAny(out+errOut, "\x1b\u202e") {
		t.Errorf("code %d, output %q, errors %q", code, out, errOut)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "\x1b[2Jcleared", http.StatusBadRequest)
	}))
	defer server.Close()
	_, errOut, code = e.run("", "ls", e.add("webdav", "", map[string]string{"url": server.URL}))
	if code != 1 || !strings.Contains(errOut, `\x1b[2Jcleared`) || strings.Contains(errOut, "\x1b") {
		t.Errorf("code %d, errors %q", code, errOut)
	}
}

// Everything section 13 lists for the command line, on a real server.
func TestCommandLine(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := testssh.Start(t, testssh.Config{})
	server.WriteFile("/hello.txt", "hello")
	options := server.Options()

	run := func(want int, input string, args ...string) (string, string) {
		t.Helper()
		out, errOut, code := e.run(input, args...)
		if code != want {
			t.Fatalf("%q ended with code %d, want %d:\n%s%s", args, code, want, out, errOut)
		}
		return out, errOut
	}
	wantText := func(text string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(text, part) {
				t.Errorf("%q is missing in:\n%s", part, text)
			}
		}
	}

	out, _ := run(0, "", "status")
	wantText(out, "ready", "Warning: The key of the store is in the file "+e.keyFile)
	out, _ = run(0, "", "providers")
	wantText(out, "sftp", "s3")
	out, _ = run(0, "", "providers", "sftp")
	wantText(out, "host (text, required)", "ssh (list, exec)")

	add := []string{"connections", "add", "sftp", "--label", "NAS", "-o", "host=" + options["host"], "-o", "port=" + options["port"], "-o", "user=" + options["user"]}
	run(2, "", append(add, "-o", "pass=not-here")...)
	out, _ = run(0, options["pass"]+"\n", append(add, "--secret", "pass", "--json")...)
	var added wire.Connection
	if err := json.Unmarshal([]byte(out), &added); err != nil {
		t.Fatal(err)
	}
	out, _ = run(0, "", "connections")
	wantText(out, added.ID, "NAS", "This computer")

	// The screens begin in the home folder of the user, but a path without a folder is the root.
	if got := e.connections()[0]; got.ID != wire.LocalID || got.Home != e.outside[1:] {
		t.Errorf("the built-in connection is %+v, want the home folder %s", got, e.outside)
	}
	top, _, _ := strings.Cut(e.outside[1:], "/")
	out, _ = run(0, "", "ls", "local:")
	wantText(out, "  "+top) // on macOS it is a link

	out, errOut := run(1, "", "ls", added.ID, "--json")
	var refused wire.ErrorBody
	if err := json.Unmarshal([]byte(out), &refused); err != nil {
		t.Fatal(err)
	}
	challenge := refused.Error.Details.Challenge
	wantText(errOut, server.Addr(), challenge.Fingerprint, "trust "+challenge.ID)
	if n := server.LoginAttempts(); n != 0 {
		t.Errorf("%d login attempts before the approval", n)
	}
	run(0, "", "trust", challenge.ID)
	out, _ = run(0, "", "connections", "check", added.ID)
	wantText(out, "The connection works.", "Deleted things go to the trash")
	out, _ = run(0, "", "ls", added.ID)
	wantText(out, "hello.txt")

	// --json prints the answer as it is.
	out, _ = run(0, "", "ls", added.ID, "--json")
	answer, err := e.Raw(t.Context(), http.MethodGet, "/v1/connections/"+added.ID+"/files", nil)
	if err != nil || out != string(answer)+"\n" {
		t.Errorf("--json printed %q, the answer is %q, %v", out, answer, err)
	}

	run(0, "", "connections", "rm", added.ID)
	run(1, "", "ls", added.ID)
	run(0, "", "engine", "stop")
	run(1, "", "status")
	// The user sees this where the engine runs.
	log, err := os.ReadFile(e.log)
	if err != nil {
		t.Fatal(err)
	}
	wantText(string(log), "NOTICE: The key of the store is in the file "+e.keyFile)
}
