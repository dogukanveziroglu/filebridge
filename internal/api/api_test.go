package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	address  = "127.0.0.1:41733"
	token    = "fbk_test-token"
	password = "p@ss/word"
	screen   = "<title>the page</title>"
)

// fake answers the calls a test expects. Any other call hits the nil interface.
type fake struct {
	Backend
	stopped bool
	created wire.NewConnection
	changed wire.ConnectionChange
	copied  wire.NewCopy
	forced  bool // by the last Delete
	folder  wire.NewFolder
	file    wire.NewFile
	delay   time.Duration // the time that Create, Files and Trust need
	files   func(ctx context.Context, id, path string) (wire.Listing, error)
	check   wire.Check
	imports fakeImports
	size    wire.Size
	sized   []string // the arguments of the last Size
	// answered are the arguments of the last AnswerSignIn or EndSignIn.
	answered []string
	support  wire.VolumeSupport
	err      error
}

// wait waits for the delay, but not longer than the request lives.
func (f *fake) wait(ctx context.Context) error {
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
	}
	return ctx.Err()
}

func (f *fake) Engine() wire.Engine {
	return wire.Engine{API: 1, Warnings: []string{"cannot save " + password}, Volumes: f.support}
}
func (f *fake) Stop()                             { f.stopped = true }
func (f *fake) Providers() []wire.ProviderSummary { return nil }
func (f *fake) List() ([]wire.Connection, error)  { return nil, f.err }
func (f *fake) Delete(_ string, force bool) error { f.forced = force; return f.err }
func (f *fake) Create(ctx context.Context, n wire.NewConnection) (wire.Created, error) {
	f.created = n
	if err := f.wait(ctx); err != nil {
		return wire.Created{}, err
	}
	return wire.Created{Connection: wire.Connection{ID: "c_new", Label: n.Label}}, f.err
}
func (f *fake) Update(_ context.Context, id string, c wire.ConnectionChange) (wire.Connection, error) {
	f.changed = c
	return wire.Connection{ID: id}, f.err
}
func (f *fake) Copy(_ context.Context, id string, n wire.NewCopy) (wire.ConnectionCopy, error) {
	f.copied = n
	return wire.ConnectionCopy{Connection: wire.Connection{ID: "copy of " + id, Label: n.Label}, Notes: []wire.ImportNote{}}, f.err
}
func (f *fake) Export(n wire.NewExport) (wire.Export, error) {
	return wire.Export{File: fmt.Sprint(n.Connections, n.Users, n.Notes), Names: []string{}, Added: []string{}, LeftOut: []wire.ExportNote{}, StillNamed: []string{}}, f.err
}
func (f *fake) Address(typed wire.TypedAddress) (wire.Address, error) {
	return wire.Address{Label: fmt.Sprint(typed.Address, typed.Highest)}, f.err
}
func (f *fake) Check(context.Context, string) (wire.Check, error) { return f.check, f.err }
func (f *fake) Files(ctx context.Context, id, path string) (wire.Listing, error) {
	if err := f.wait(ctx); err != nil {
		return wire.Listing{}, err
	}
	return f.files(ctx, id, path)
}
func (f *fake) Size(_ context.Context, id, path string, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	f.sized = []string{id, path, string(kind), string(operation)}
	return f.size, f.err
}
func (f *fake) NewFolder(_ context.Context, id string, n wire.NewFolder) (wire.Entry, error) {
	f.folder = n
	return wire.Entry{Name: "of " + id, Path: n.Path, Kind: wire.Folder}, f.err
}
func (f *fake) NewFile(_ context.Context, id string, n wire.NewFile) (wire.Entry, error) {
	f.file = n
	return wire.Entry{Name: "of " + id, Path: n.Path, Kind: wire.File}, f.err
}
func (f *fake) Distrust(id string) error {
	if id != "c_1" {
		return wire.Errorf(wire.CodeNotFound, "wrong arguments")
	}
	return f.err
}
func (f *fake) Trust(ctx context.Context, challenge, decision string) error {
	if challenge != "ch" || decision != wire.DecisionReplace {
		return wire.Errorf(wire.CodeNotFound, "wrong arguments")
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	return f.err
}

func (f *fake) SignIn(_ context.Context, connection string) (wire.ServerSignIn, error) {
	return wire.ServerSignIn{ID: "s_1", Connection: connection, State: wire.SignInWorking}, f.err
}
func (f *fake) SignInNow(_ context.Context, id string) (wire.ServerSignIn, error) {
	return wire.ServerSignIn{
		ID: id, State: wire.SignInAsks, Step: 3, Title: "for " + password, Text: "not " + password, Said: "sent " + password,
		Questions: []wire.SignInQuestion{{Text: "Code, and not " + password + ":", Echo: true}},
		Error:     &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "refused " + password},
	}, f.err
}
func (f *fake) AnswerSignIn(_ context.Context, id string, a wire.SignInAnswer) (wire.ServerSignIn, error) {
	f.answered = append([]string{id, fmt.Sprint(a.Step)}, a.Answers...)
	return wire.ServerSignIn{ID: id, State: wire.SignInDone}, f.err
}
func (f *fake) EndSignIn(id string) error { f.answered = []string{"end of " + id}; return f.err }

type fixture struct {
	*fake
	queue    *fakeQueue
	volumes  *fakeVolumes
	changes  *fakeChanges
	links    *fakeServices
	walks    *fakeWalks
	drops    *fakeDrops
	contents *fakeContents
	speeds   *fakeSpeeds
	pauses   *fakePauses
	notices  *fakeNotices
	contacts *fakeContacts
	shown    fakeShown
	jobs     *fakeJobs
	edits    *fakeEdits
	handler  http.Handler
	log      bytes.Buffer
}

func newFixture(change ...func(f *fixture, cfg *Config)) *fixture {
	f := &fixture{fake: &fake{}, queue: &fakeQueue{}, volumes: &fakeVolumes{}, changes: &fakeChanges{}, links: &fakeServices{}, walks: &fakeWalks{}, drops: &fakeDrops{}, contents: &fakeContents{}, speeds: &fakeSpeeds{}, pauses: &fakePauses{}, notices: &fakeNotices{}, contacts: &fakeContacts{}, jobs: &fakeJobs{}, edits: &fakeEdits{}}
	redactor := redact.New()
	redactor.Add(password)
	cfg := Config{
		Backend:     f.fake,
		Transfers:   f.queue,
		Volumes:     f.volumes,
		Changes:     f.changes,
		Services:    f.links,
		Walks:       f.walks,
		Drops:       f.drops,
		Speeds:      f.speeds,
		Pauses:      f.pauses,
		Notices:     f.notices,
		Contacts:    f.contacts,
		Shown:       &f.shown,
		Contents:    f.contents,
		Jobs:        f.jobs,
		Edits:       f.edits,
		Credentials: []Credentials{{Client: "owner", TokenHash: sha256.Sum256([]byte(token)), ProofKey: []byte("key")}},
		Address:     address,
		Logger:      slog.New(redactor.Handler(slog.NewTextHandler(&f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		Redactor:    redactor,
		Screens: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, screen)
		}),
	}
	for _, one := range change {
		one(f, &cfg)
	}
	f.handler = New(cfg)
	f.queue.call = "" // it has asked for the parts of the last engine
	return f
}

// do sends a request that passes all checks, after change has had a go at it.
func (f *fixture) do(method, target, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, reader)
	r.Host = address
	r.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, code wire.Code) wire.ErrorPayload {
	t.Helper()
	var body wire.ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("status %d, no JSON error: %q", w.Code, w.Body)
	}
	if w.Code != code.Status() || body.Error.Code != code {
		t.Errorf("got %d %s (%s), want %d %s", w.Code, body.Error.Code, body.Error.Message, code.Status(), code)
	}
	return body.Error
}

func header(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

func TestChecks(t *testing.T) {
	host := func(name string) func(*http.Request) { return func(r *http.Request) { r.Host = name } }
	tests := []struct {
		name   string
		target string
		change func(*http.Request)
		want   wire.Code // empty: allowed
	}{
		{"valid", "/v1/engine", nil, ""},
		{"no token", "/v1/engine", func(r *http.Request) { r.Header.Del("Authorization") }, wire.CodeUnauthorized},
		{"wrong token", "/v1/engine", header("Authorization", "Bearer fbk_other"), wire.CodeUnauthorized},
		{"empty token", "/v1/engine", header("Authorization", "Bearer "), wire.CodeUnauthorized},
		{"token without scheme", "/v1/engine", header("Authorization", token), wire.CodeUnauthorized},
		{"token in the URL", "/v1/engine?token=" + token + "&access_token=" + token, func(r *http.Request) { r.Header.Del("Authorization") }, wire.CodeUnauthorized},
		{"token in a cookie", "/v1/engine", func(r *http.Request) {
			r.Header.Del("Authorization")
			r.AddCookie(&http.Cookie{Name: "token", Value: token})
		}, wire.CodeUnauthorized},
		{"unknown route without a token", "/v1/secret", func(r *http.Request) { r.Header.Del("Authorization") }, wire.CodeUnauthorized},

		{"localhost", "/v1/engine", host("localhost:41733"), ""},
		{"another port", "/v1/engine", host("127.0.0.1:8080"), ""},
		{"no port", "/v1/engine", host("127.0.0.1"), ""},
		{"foreign host", "/v1/engine", host("evil.example:41733"), wire.CodeBadHost},
		{"foreign host with our name in it", "/v1/engine", host("127.0.0.1.evil.example"), wire.CodeBadHost},
		{"no host", "/v1/engine", host(""), wire.CodeBadHost},
		{"foreign host for hello", "/v1/hello", host("evil.example"), wire.CodeBadHost},

		{"own origin", "/v1/engine", header("Origin", "http://"+address), ""},
		{"foreign origin", "/v1/engine", header("Origin", "http://evil.example"), wire.CodeBadOrigin},
		{"another port as origin", "/v1/engine", header("Origin", "http://127.0.0.1:8080"), wire.CodeBadOrigin},
		{"https origin", "/v1/engine", header("Origin", "https://"+address), wire.CodeBadOrigin},
		{"null origin", "/v1/engine", header("Origin", "null"), wire.CodeBadOrigin},
		{"empty origin", "/v1/engine", header("Origin", ""), wire.CodeBadOrigin},
		{"second origin", "/v1/engine", func(r *http.Request) {
			r.Header["Origin"] = []string{"http://" + address, "http://evil.example"}
		}, wire.CodeBadOrigin},
		{"foreign origin for hello", "/v1/hello", header("Origin", "http://evil.example"), wire.CodeBadOrigin},
		{"same-origin fetch", "/v1/engine", header("Sec-Fetch-Site", "same-origin"), ""},
		{"typed address", "/v1/engine", header("Sec-Fetch-Site", "none"), ""},
		{"cross-site fetch", "/v1/engine", header("Sec-Fetch-Site", "cross-site"), wire.CodeBadOrigin},
		{"same-site fetch", "/v1/engine", header("Sec-Fetch-Site", "same-site"), wire.CodeBadOrigin},

		// The order: a bad host is reported before a bad origin, that before a bad token.
		{"everything wrong", "/v1/engine", func(r *http.Request) {
			r.Host = "evil.example"
			r.Header.Set("Origin", "http://evil.example:1")
			r.Header.Del("Authorization")
		}, wire.CodeBadHost},
		{"origin and token wrong", "/v1/engine", func(r *http.Request) {
			r.Header.Set("Origin", "http://evil.example")
			r.Header.Del("Authorization")
		}, wire.CodeBadOrigin},

		{"unknown route", "/v1/nothing", nil, wire.CodeBadRequest},
		{"unclean path", "/v1/connections/../engine", nil, wire.CodeBadRequest},
		{"wrong method", "/v1/engine/stop", nil, wire.CodeBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture()
			w := f.do(http.MethodGet, test.target, "", test.change)
			if test.want != "" {
				wantError(t, w, test.want)
			} else if w.Code != http.StatusOK {
				t.Errorf("got %d %s", w.Code, w.Body)
			}
			for name, value := range map[string]string{
				"Cache-Control":               "no-store",
				"X-Content-Type-Options":      "nosniff",
				"Referrer-Policy":             "no-referrer",
				"Content-Type":                "application/json",
				"Access-Control-Allow-Origin": "",
			} {
				if got := w.Header().Get(name); got != value {
					t.Errorf("%s is %q, want %q", name, got, value)
				}
			}
			if strings.Contains(f.log.String(), token) {
				t.Errorf("the token is in the log:\n%s", f.log.String())
			}
		})
	}
}

// TestChecks has every case for one route, and this one a few cases for every route.
func TestStrangersAtEveryRoute(t *testing.T) {
	routes := newFixture().handler.(*server).allRoutes()
	if len(routes) < 43 {
		t.Fatalf("only %d routes", len(routes))
	}
	for _, rt := range routes {
		method, path, _ := strings.Cut(regexp.MustCompile(`{\w+}`).ReplaceAllString(rt.pattern, "x"), " ")
		for name, test := range map[string]struct {
			change func(*http.Request)
			want   wire.Code
		}{
			"no token":         {func(r *http.Request) { r.Header.Del("Authorization") }, wire.CodeUnauthorized},
			"a wrong token":    {header("Authorization", "Bearer fbk_other"), wire.CodeUnauthorized},
			"a foreign origin": {header("Origin", "http://evil.example"), wire.CodeBadOrigin},
			"a cross-site one": {header("Sec-Fetch-Site", "cross-site"), wire.CodeBadOrigin},
			"a foreign host":   {func(r *http.Request) { r.Host = "evil.example" }, wire.CodeBadHost},
		} {
			if test.want == wire.CodeUnauthorized && (path == helloPath || path == sessionPath) {
				continue
			}
			t.Run(name+" "+rt.pattern, func(t *testing.T) {
				// The fake backend panics on most calls that get through, and the events have no end.
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				wantError(t, newFixture().do(method, path, "", func(r *http.Request) {
					*r = *r.WithContext(ctx)
					test.change(r)
				}), test.want)
			})
		}
	}
}

func TestPreflightIsRefused(t *testing.T) {
	w := newFixture().do(http.MethodOptions, "/v1/engine", "", func(r *http.Request) {
		r.Header.Del("Authorization")
		r.Header.Set("Origin", "http://evil.example")
		r.Header.Set("Access-Control-Request-Method", "GET")
	})
	wantError(t, w, wire.CodeBadOrigin)
}

func TestHello(t *testing.T) {
	f := newFixture()
	nonce := strings.Repeat("0f", 32)
	noToken := func(r *http.Request) { r.Header.Del("Authorization") }

	w := f.do(http.MethodGet, "/v1/hello?client=owner&nonce="+nonce, "", noToken)
	var hello wire.Hello
	if err := json.Unmarshal(w.Body.Bytes(), &hello); err != nil || w.Code != http.StatusOK {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	// Computed with: printf 'filebridge-hello-v1\n%s\n127.0.0.1:41733' "$nonce" | openssl dgst -sha256 -hmac key
	const want = "6742e7af78e40945cc7abfbeee44e6f81a8a8d6ccecb1f16016998f3ba152be0"
	if hello != (wire.Hello{Product: "filebridge", API: 1, Proof: want}) {
		t.Errorf("got %+v", hello)
	}
	if hello.Proof == Proof([]byte("key"), nonce, "127.0.0.1:41734") {
		t.Error("the proof does not depend on the port")
	}

	// The address in the proof is the real one, whatever the request claims.
	w = f.do(http.MethodGet, "/v1/hello?client=owner&nonce="+nonce, "", func(r *http.Request) { r.Host = "127.0.0.1:41734" })
	if !strings.Contains(w.Body.String(), want) {
		t.Errorf("the Host header changed the proof: %s", w.Body)
	}

	for target, code := range map[string]wire.Code{
		"/v1/hello?client=owner":                                    wire.CodeBadRequest,
		"/v1/hello?client=owner&nonce=0f0f":                         wire.CodeBadRequest,
		"/v1/hello?client=owner&nonce=" + strings.Repeat("zz", 32):  wire.CodeBadRequest,
		"/v1/hello?client=owner&nonce=" + nonce + "&nonce=" + nonce: wire.CodeBadRequest,
		"/v1/hello?client=other&nonce=" + nonce:                     wire.CodeNotFound,
	} {
		wantError(t, f.do(http.MethodGet, target, "", noToken), code)
	}
}

func TestBody(t *testing.T) {
	const good = `{"label":"NAS","type":"sftp","root":"/srv","options":{"host":"h"}}`
	f := newFixture()
	if w := f.do(http.MethodPost, "/v1/connections", good, nil); w.Code != http.StatusCreated {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if n := f.created; n.Label != "NAS" || n.Type != "sftp" || n.Root != "/srv" || n.Options["host"] != "h" {
		t.Errorf("decoded %+v", n)
	}
	if w := f.do(http.MethodPost, "/v1/connections", good, header("Content-Type", "application/json; charset=utf-8")); w.Code != http.StatusCreated {
		t.Errorf("with a charset: got %d %s", w.Code, w.Body)
	}

	for name, body := range map[string]string{
		"empty":             " ",
		"unknown field":     `{"label":"NAS","secret":true}`,
		"other case":        `{"LABEL":"NAS"}`,
		"repeated field":    `{"label":"NAS","label":"other"}`,
		"trailing data":     good + "{}",
		"wrong type":        `{"options":{"port":22}}`,
		"invalid UTF-8":     "{\"options\":{\"pass\":\"\xff\"}}",
		"too large":         `{"label":"` + strings.Repeat("a", 1<<20) + `"}`,
		"not JSON at all":   "label=NAS",
		"a list of objects": "[" + good + "]",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			e := wantError(t, f.do(http.MethodPost, "/v1/connections", body, nil), wire.CodeBadRequest)
			if name == "too large" && e.Message != "the request body is larger than 1048576 bytes" {
				t.Errorf("the message is %q", e.Message)
			}
			if f.created.Label != "" {
				t.Error("the backend was called")
			}
		})
	}
	for _, media := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		wantError(t, newFixture().do(http.MethodPost, "/v1/connections", good, header("Content-Type", media)), wire.CodeBadRequest)
	}
}

func TestUpdateConnection(t *testing.T) {
	f := newFixture()
	w := f.do(http.MethodPatch, "/v1/connections/c_1", `{"options":{"pass":"new"}}`, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"c_1"`) || f.changed.Options["pass"] != "new" {
		t.Errorf("got %d %s, changed %+v", w.Code, w.Body, f.changed)
	}
	w = f.do(http.MethodPatch, "/v1/connections/c_1", `{"label":"NAS","note":"","groups":[],"start":"a/b","download_to":"/x"}`, nil)
	want := wire.ConnectionChange{Label: new("NAS"), Note: new(""), Groups: &[]string{}, Start: new("a/b"), DownloadTo: new("/x")}
	if w.Code != http.StatusOK || !reflect.DeepEqual(f.changed, want) {
		t.Errorf("got %d %s, changed %+v", w.Code, w.Body, f.changed)
	}
	// Another address would otherwise seem to be saved, and a script that sends null for a variable has not set it.
	for _, body := range []string{`{"label":"x","host":"other.example"}`, `{"label":"x","note":null}`, `{"options":null}`} {
		f.changed = wire.ConnectionChange{}
		wantError(t, f.do(http.MethodPatch, "/v1/connections/c_1", body, nil), wire.CodeBadRequest)
		if !reflect.DeepEqual(f.changed, wire.ConnectionChange{}) {
			t.Errorf("%s was passed on", body)
		}
	}
}

func TestCopyConnection(t *testing.T) {
	f := newFixture()
	w := f.do(http.MethodPost, "/v1/connections/c_1/copies", `{"label":"b","root":""}`, nil)
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"id":"copy of c_1"`) || !strings.HasSuffix(w.Body.String(), `"notes":[]}`) ||
		f.copied.Label != "b" || f.copied.Root == nil || *f.copied.Root != "" {
		t.Errorf("got %d %s, copied %+v", w.Code, w.Body, f.copied)
	}
	// Without a root the copy has the one of the first connection, and that is not what an empty variable means.
	for _, body := range []string{`{"label":"b","root":null}`, `{"label":"b","host":"x"}`, `[]`} {
		wantError(t, f.do(http.MethodPost, "/v1/connections/c_1/copies", body, nil), wire.CodeBadRequest)
	}
}

func TestAddressRoute(t *testing.T) {
	f := newFixture()
	for body, want := range map[string]string{
		`{"address":"sftp://nas.example"}`:                `"label":"sftp://nas.examplefalse"`,
		`{"address":"sftp://nas.example","highest":true}`: `"label":"sftp://nas.exampletrue"`,
	} {
		if w := f.do(http.MethodPost, "/v1/addresses", body, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: got %d %s", body, w.Code, w.Body)
		}
	}
	for _, body := range []string{`{"address":null}`, `{"address":"a","open":true}`, `[]`} {
		wantError(t, f.do(http.MethodPost, "/v1/addresses", body, nil), wire.CodeBadRequest)
	}
	f.err = wire.Errorf(wire.CodeOptionInvalid, "the address is empty").WithField("address")
	const typed = "sftp://anna:geheim@nas.example/x@y"
	w := f.do(http.MethodPost, "/v1/addresses", `{"address":"`+typed+`"}`, nil)
	wantError(t, w, wire.CodeOptionInvalid)
	if strings.Contains(w.Body.String()+f.log.String(), "geheim") {
		t.Errorf("the password is in the answer or in the log: %s\n%s", w.Body, f.log.String())
	}
}

// What a route does not know is refused before anything happens.
func TestSurplusInput(t *testing.T) {
	for _, target := range []string{
		"GET /v1/engine?x=1", "POST /v1/engine/stop?x=1", "GET /v1/providers?x=1", "GET /v1/providers/sftp?x=1",
		"GET /v1/connections?cursor=x&type=sftp", "POST /v1/connections?x=1", "GET /v1/connections/c_1?x=1", "PATCH /v1/connections/c_1?x=1",
		"DELETE /v1/connections/c_1?dry_run=true", "POST /v1/connections/c_1/copies?label=x",
		"DELETE /v1/connections/c_1?force=1", "DELETE /v1/connections/c_1?force=false", "POST /v1/connections/c_1/check?x=1", "POST /v1/trust/ch?x=1",
		"POST /v1/ui/tickets?x=1", "GET /v1/ui/tickets/x?x=1", "POST /v1/ui/session?ticket=x",
		"GET /v1/transfers?state=done", "POST /v1/transfers?x=1", "GET /v1/transfers/t_1?x=1", "DELETE /v1/transfers/t_1?files=true",
		"GET /v1/transfers/t_1/items?limit=1", "POST /v1/transfers/t_1/pause?x=1", "POST /v1/transfers/t_1/resume?x=1",
		"POST /v1/transfers/clear?x=1", "POST /v1/transfers/t_1/cancel?x=1", "POST /v1/transfers/t_1/retry?x=1", "GET /v1/events?Last-Event-ID=1",
		"POST /v1/transfers/t_1/restore?x=1", "GET /v1/trash?state=x", "GET /v1/trash?connection=a&connection=b", "POST /v1/trash/restore?x=1",
		"POST /v1/connections/c_1/folders?path=a", "POST /v1/connections/c_1/files?path=a",
		"POST /v1/addresses?x=1", "POST /v1/walks?x=1", "GET /v1/walks/w_1?limit=1", "POST /v1/walks/w_1/go_on?x=1", "DELETE /v1/walks/w_1?x=1",
		"GET /v1/connections/c_1/preview?path=a&from=1", "GET /v1/connections/c_1/content?path=a&from=0&to=1&version=x", "GET /v1/connections/c_1/info?size=1", "GET /v1/connections/c_1/checksum?kind=file",
	} {
		// The fake backend panics on most calls that get through.
		method, path, _ := strings.Cut(target, " ")
		wantError(t, newFixture().do(method, path, "", nil), wire.CodeBadRequest)
	}
	for _, target := range []string{
		"GET /v1/engine", "POST /v1/engine/stop", "DELETE /v1/connections/c_1", "POST /v1/connections/c_1/check",
		"GET /v1/connections/c_1/files", "GET /v1/hello?client=owner&nonce=" + strings.Repeat("0f", 32),
		"GET /v1/ui/tickets/x", "GET /", "GET /assets/index.js",
		"DELETE /v1/transfers/t_1", "POST /v1/transfers/t_1/pause", "POST /v1/transfers/t_1/cancel", "POST /v1/transfers/clear", "GET /v1/events",
		"POST /v1/transfers/t_1/restore", "GET /v1/trash", "GET /v1/walks/w_1", "POST /v1/walks/w_1/go_on", "DELETE /v1/walks/w_1",
	} {
		method, path, _ := strings.Cut(target, " ")
		f := newFixture()
		wantError(t, f.do(method, path, "{}", nil), wire.CodeBadRequest)
		if f.stopped {
			t.Error("the engine was stopped")
		}
	}
}

// pipes is a listener for testing/synctest, where time jumps ahead as soon as everything
// waits. That does not work with real connections.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	if conn, ok := <-p; ok {
		return conn, nil
	}
	return nil, net.ErrClosed
}
func (p pipes) Close() error   { close(p); return nil }
func (p pipes) Addr() net.Addr { return &net.TCPAddr{} }

// send starts a server and sends it the text as the beginning of a connection.
func (f *fixture) send(t *testing.T, text string) net.Conn {
	t.Helper()
	listener := make(pipes)
	web := &http.Server{Handler: f.handler, WriteTimeout: WriteLimit}
	go web.Serve(listener)
	conn, end := net.Pipe()
	listener <- end
	t.Cleanup(func() {
		conn.Close()
		web.Close()
		time.Sleep(time.Second) // Go waits a moment after it has refused a body
	})
	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatal(err)
	}
	return conn
}

const (
	headers = " HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\n"
	login   = "Authorization: Bearer " + token + "\r\n"
)

// A body that is announced and never sent must not hold a connection, whoever asks. The
// time limit for it does not count for the rest of a request, however long that takes.
func TestTimeForTheRequest(t *testing.T) {
	const limit = 5 * time.Second
	for _, test := range []struct {
		name, request string
		delay         time.Duration
		status        int
		after         time.Duration
	}{
		{"with a token", "POST /v1/connections" + headers + login + "Content-Length: 100\r\n\r\n", 0, 400, limit},
		{"chunked", "POST /v1/connections" + headers + login + "Transfer-Encoding: chunked\r\n\r\n", 0, 400, limit},
		{"without a token", "POST /v1/engine" + headers + "Content-Length: 100\r\n\r\n", 0, 401, limit},
		{"hello", "GET /v1/hello" + headers + "Content-Length: 100\r\n\r\n", 0, 400, limit},
		{"a long listing", "GET /v1/connections/c_1/files" + headers + login + "\r\n", time.Hour, 200, time.Hour},
		{"a long answer to a body", "POST /v1/connections" + headers + login + "Content-Length: 2\r\n\r\n{}", time.Hour, 201, time.Hour},
		{"a long answer without text", "POST /v1/trust/ch" + headers + login + "Content-Length: 22\r\n\r\n" + `{"decision":"replace"}`, time.Hour, 204, time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture()
				f.delay = test.delay
				f.files = func(context.Context, string, string) (wire.Listing, error) { return wire.Listing{Complete: true}, nil }
				start := time.Now()
				conn := f.send(t, test.request)
				conn.SetReadDeadline(start.Add(24 * time.Hour))
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatal(err)
				}
				if took := time.Since(start); resp.StatusCode != test.status || took != test.after {
					t.Errorf("got %s after %v, want %d after %v", resp.Status, took, test.status, test.after)
				}
			})
		})
	}
}

// A client that does not read must not hold a connection, but it may be slow.
func TestTimeForTheAnswer(t *testing.T) {
	name := strings.Repeat("x", 1<<20)
	start := func(t *testing.T) net.Conn {
		f := newFixture()
		f.delay = time.Hour
		f.files = func(context.Context, string, string) (wire.Listing, error) {
			return wire.Listing{Entries: []wire.Entry{{Name: name}}, Complete: true}, nil
		}
		conn := f.send(t, "GET /v1/connections/c_1/files"+headers+login+"\r\n")
		conn.SetReadDeadline(time.Now().Add(24 * time.Hour))
		return conn
	}
	t.Run("not read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			conn := start(t)
			time.Sleep(time.Hour + 31*time.Second)
			if n, err := io.Copy(io.Discard, conn); n != 0 || err != nil {
				t.Errorf("the connection was still open: %d bytes, %v", n, err)
			}
		})
	})
	t.Run("read slowly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			resp, err := http.ReadResponse(bufio.NewReader(start(t)), nil)
			if err != nil {
				t.Fatal(err)
			}
			for err == nil {
				time.Sleep(10 * time.Second)
				_, err = io.CopyN(io.Discard, resp.Body, 64<<10)
			}
			if err != io.EOF { // and not io.ErrUnexpectedEOF
				t.Error(err)
			}
		})
	})
}

func TestFiles(t *testing.T) {
	f := newFixture()
	size := int64(3)
	f.files = func(_ context.Context, id, path string) (wire.Listing, error) {
		if id != "c_1" || path != "a b/ü+&%" {
			return wire.Listing{}, wire.Errorf(wire.CodeNotFound, "wrong arguments: %q %q", id, path)
		}
		return wire.Listing{
			Entries:  []wire.Entry{{Name: "bad\xff", PathB64: "YmFk_w", Kind: wire.File, Size: &size}},
			Complete: false,
			Warnings: []string{"cannot read " + password},
		}, nil
	}
	w := f.do(http.MethodGet, "/v1/connections/c_1/files?path=a+b%2F%C3%BC%2B%26%25", "", nil)
	want := `{"entries":[{"name":"bad�","path":"","path_b64":"YmFk_w","kind":"file","size":3,"mtime":null}],` +
		`"complete":false,"warnings":["cannot read [redacted]"],"next":null}`
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("got  %d %s\nwant %s", w.Code, w.Body, want)
	}

	// None of these may quietly become a listing of the root.
	for _, query := range []string{"path=%zz", "path=a;b", "path_b64=YQ", "Path=a", "path=a&path=b", "cursor=1"} {
		wantError(t, f.do(http.MethodGet, "/v1/connections/c_1/files?"+query, "", nil), wire.CodeBadRequest)
	}
}

func TestSize(t *testing.T) {
	f := newFixture()
	f.size = wire.Size{Way: wire.WayCopy, Objects: 34000, Bytes: 5, Requests: 34200, Refused: &wire.ErrorPayload{Code: wire.CodeCannotMove, Message: "cannot read " + password}}
	want := `{"way":"copy","objects":34000,"bytes":5,"complete":false,"requests":34200,"refused":{"code":"cannot_move","message":"cannot read [redacted]","retryable":false}}`
	for query, asked := range map[string][]string{
		"path=a+b%2F%C3%BC&kind=folder&for=delete": {"c_1", "a b/ü", "folder", "delete"},
		"path=a&kind=file&for=move":                {"c_1", "a", "file", "move"},
		"path=a&for=move":                          {"c_1", "a", "", "move"},
	} {
		w := f.do(http.MethodGet, "/v1/connections/c_1/size?"+query, "", nil)
		if w.Code != http.StatusOK || w.Body.String() != want || !slices.Equal(f.sized, asked) {
			t.Errorf("%s: got %d %s for %q", query, w.Code, w.Body, f.sized)
		}
	}
	f.sized = nil
	for _, query := range []string{"path=a", "path=a&for=copy", "path=a&for=", "path=a&for=move&kind=link", "path=a&for=move&way=copy"} {
		wantError(t, f.do(http.MethodGet, "/v1/connections/c_1/size?"+query, "", nil), wire.CodeBadRequest)
	}
	if f.sized != nil {
		t.Errorf("the engine was asked for %q", f.sized)
	}
}

func TestEmptyListsAreNotNull(t *testing.T) {
	f := newFixture()
	f.files = func(context.Context, string, string) (wire.Listing, error) { return wire.Listing{Complete: true}, nil }
	f.check = wire.Check{Complete: true}
	for target, want := range map[string]string{
		"GET /v1/providers":              `[]`,
		"GET /v1/connections":            `[]`,
		"GET /v1/connections/c/files":    `{"entries":[],"complete":true,"warnings":[],"next":null}`,
		"POST /v1/connections/c_1/check": `{"complete":true,"warnings":[],"trash":"","days":null,"conditions":null,"encryption":""}`,
		"GET /v1/transfers":              `[]`,
		"GET /v1/transfers/t_1/items":    `{"items":[],"next":null}`,
		"GET /v1/trash":                  `{"entries":[],"next":null,"totals":null}`,
	} {
		method, path, _ := strings.Cut(target, " ")
		if w := f.do(method, path, "", nil); w.Body.String() != want {
			t.Errorf("%s: got %s, want %s", target, w.Body, want)
		}
	}
	if w := f.do(http.MethodGet, "/v1/transfers/t_1", "", nil); !strings.Contains(w.Body.String(), `"sources":[]`) || !strings.Contains(w.Body.String(), `"folders":[]`) {
		t.Errorf("a transfer without folders: %s", w.Body)
	}
}

func TestAnswersWithoutBody(t *testing.T) {
	f := newFixture()
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/v1/engine/stop", "", http.StatusAccepted},
		{http.MethodDelete, "/v1/connections/c_1", "", http.StatusNoContent},
		{http.MethodPost, "/v1/trust/ch", `{"decision":"replace"}`, http.StatusNoContent},
		{http.MethodDelete, "/v1/connections/c_1/certificates", "", http.StatusNoContent},
	} {
		if w := f.do(test.method, test.path, test.body, nil); w.Code != test.status || w.Body.Len() != 0 {
			t.Errorf("%s %s: got %d %q, want %d", test.method, test.path, w.Code, w.Body, test.status)
		}
	}
	if !f.stopped {
		t.Error("the backend was not asked to stop")
	}
	if f.forced {
		t.Error("the connection was deleted with force")
	}
	if w := f.do(http.MethodDelete, "/v1/connections/c_1?force=true", "", nil); w.Code != http.StatusNoContent || !f.forced {
		t.Errorf("with force: got %d %s, forced %t", w.Code, w.Body, f.forced)
	}
}

// An error can be about a server on the way, and name those that are behind it.
func TestErrorsNameOtherConnections(t *testing.T) {
	for _, test := range []struct {
		method, path string
		err          *wire.Error
		status       int
		want         string
	}{
		{http.MethodDelete, "/v1/connections/c_1?force=true", &wire.Error{Code: wire.CodeInUse, Details: &wire.Details{Connections: []string{"c_2", "c_3"}}},
			http.StatusConflict, `"details":{"connections":["c_2","c_3"]}`},
		{http.MethodPost, "/v1/connections/c_2/check", &wire.Error{Code: wire.CodeRemoteAuthFailed, Details: &wire.Details{Connection: "c_1"}},
			http.StatusBadGateway, `"details":{"connection":"c_1"}`},
	} {
		f := newFixture()
		f.err = test.err
		if w := f.do(test.method, test.path, "", nil); w.Code != test.status || !strings.Contains(w.Body.String(), test.want) {
			t.Errorf("%s %s: got %d %s, want %d with %s", test.method, test.path, w.Code, w.Body, test.status, test.want)
		}
	}
}

// No answer and no log line holds a stored password, in whatever form the text of a
// server repeats it.
func TestSecretsStayInside(t *testing.T) {
	for name, err := range map[string]error{
		"plain":          wire.Errorf(wire.CodeRemoteError, "530 login failed for %s", password),
		"in a URL":       wire.Errorf(wire.CodeRemoteError, "PROPFIND https://me:p%%40ss%%2Fword@host/: 401"),
		"wrapped":        errors.Join(errors.New("outside "+password), wire.Errorf(wire.CodeRemoteAuthFailed, "x %w", errors.New(password))),
		"unexpected":     errors.New("panic near " + password),
		"with challenge": &wire.Error{Code: wire.CodeTrustRequired, Message: password, Details: &wire.Details{Challenge: &wire.Challenge{ID: "ch"}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			f.err = err
			w := f.do(http.MethodPost, "/v1/connections/c_1/check", "", nil)
			e := wantError(t, w, wire.CodeOf(err))
			if name == "with challenge" && (e.Details == nil || e.Details.Challenge == nil || e.Details.Challenge.ID != "ch") {
				t.Errorf("the challenge is missing: %s", w.Body)
			}
			for what, text := range map[string]string{"answer": w.Body.String(), "log": f.log.String()} {
				if strings.Contains(text, password) || strings.Contains(text, "p%40ss%2Fword") {
					t.Errorf("the password is in the %s: %s", what, text)
				}
			}
			if !strings.Contains(f.log.String(), "level=DEBUG") {
				t.Error("the test does not look at the debug log")
			}
		})
	}
	if w := newFixture().do(http.MethodGet, "/v1/engine", "", nil); strings.Contains(w.Body.String(), password) {
		t.Errorf("the password is in an engine warning: %s", w.Body)
	}
}

func TestInternalErrorsAreNotShown(t *testing.T) {
	f := newFixture()
	f.err = errors.New("open /home/me/.secret: broken")
	e := wantError(t, f.do(http.MethodGet, "/v1/connections", "", nil), wire.CodeInternal)
	if strings.Contains(e.Message, "broken") {
		t.Errorf("the answer shows %q", e.Message)
	}
	if !strings.Contains(f.log.String(), "broken") {
		t.Error("the log does not have the reason")
	}
}

func TestStoppingEngine(t *testing.T) {
	f := newFixture()
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(wire.Errorf(wire.CodeEngineStopping, "the engine is stopping"))
	stopping := func(r *http.Request) { *r = *r.WithContext(ctx) }
	wantError(t, f.do(http.MethodDelete, "/v1/connections/c_1", "", stopping), wire.CodeEngineStopping)
	if w := f.do(http.MethodGet, "/v1/hello?client=owner&nonce="+strings.Repeat("0f", 32), "", stopping); w.Code != http.StatusOK {
		t.Errorf("hello: got %d", w.Code)
	}
}
