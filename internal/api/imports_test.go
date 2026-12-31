package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The fake keeps what it was asked for in these fields.
type fakeImports struct {
	sources []wire.ImportSource
	preview wire.Import
	sent    wire.NewImport
	id      string // of the last preview that was used
	choice  wire.ImportChoice
}

func (f *fake) ImportSources(context.Context) ([]wire.ImportSource, error) {
	return f.imports.sources, f.err
}
func (f *fake) NewImport(_ context.Context, n wire.NewImport) (wire.Import, error) {
	f.imports.sent = n
	return f.imports.preview, f.err
}
func (f *fake) Import(id string) (wire.Import, error) {
	f.imports.id = id
	return f.imports.preview, f.err
}
func (f *fake) TakeOver(_ context.Context, id string, c wire.ImportChoice) (wire.Imported, error) {
	f.imports.id, f.imports.choice = id, c
	return wire.Imported{}, f.err
}
func (f *fake) DeleteImport(id string) error { f.imports.id = id; return f.err }

func TestImportRoutes(t *testing.T) {
	f := newFixture()
	f.imports.preview = wire.Import{
		ID: "i_1", Source: wire.ImportSSH, Warnings: []string{"line 3 has " + password},
		Entries: []wire.ImportEntry{{Key: "nas", Notes: []wire.ImportNote{{Code: "x", Message: "it said " + password}}}, {Key: "b"}},
	}
	const preview = `{"id":"i_1","source":"ssh","path":"","expires_at":"0001-01-01T00:00:00Z","agent":false,"warnings":["line 3 has [redacted]"],"entries":[` +
		`{"key":"nas","label":"","type":"","root":"","options":{},"note":"","groups":[],"start":"","download_to":"","state":"","suggested":false,"needs":[],"same_as":"","leads_to":[],"way":"","server_key":null,"builds_on":[],"notes":[{"code":"x","field":"","message":"it said [redacted]"}]},` +
		`{"key":"b","label":"","type":"","root":"","options":{},"note":"","groups":[],"start":"","download_to":"","state":"","suggested":false,"needs":[],"same_as":"","leads_to":[],"way":"","server_key":null,"builds_on":[],"notes":[]}]}`
	for _, test := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{http.MethodGet, "/v1/imports/sources", "", http.StatusOK, "[]"},
		{http.MethodPost, "/v1/imports", `{"source":"rclone","data":"W2FdCg==","password":"p"}`, http.StatusCreated, preview},
		{http.MethodGet, "/v1/imports/i_1", "", http.StatusOK, preview},
		{http.MethodPost, "/v1/imports/i_2/connections", `{"entries":[{"key":"nas","secrets":{"pass":"p"},"trust":true}]}`, http.StatusCreated, `{"connections":[]}`},
		{http.MethodDelete, "/v1/imports/i_3", "", http.StatusNoContent, ""},
	} {
		w := f.do(test.method, test.path, test.body, nil)
		if w.Code != test.status || w.Body.String() != test.want {
			t.Errorf("%s %s:\ngot  %d %s\nwant %d %s", test.method, test.path, w.Code, w.Body, test.status, test.want)
		}
		if parts := strings.Split(test.path, "/"); len(parts) > 3 && parts[3] != "sources" && f.imports.id != parts[3] {
			t.Errorf("%s %s used the preview %q", test.method, test.path, f.imports.id)
		}
	}
	if want := (wire.NewImport{Source: "rclone", Data: new("W2FdCg=="), Password: "p"}); !reflect.DeepEqual(f.imports.sent, want) {
		t.Errorf("sent %+v, want %+v", f.imports.sent, want)
	}
	want := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "nas", Secrets: map[string]string{"pass": "p"}, Trust: true}}}
	if !reflect.DeepEqual(f.imports.choice, want) {
		t.Errorf("chosen %+v, want %+v", f.imports.choice, want)
	}
	if message := f.imports.preview.Entries[0].Notes[0].Message; !strings.Contains(message, password) {
		t.Error("the preview of the backend was changed")
	}
}

func TestImportErrors(t *testing.T) {
	for _, test := range []struct {
		err    wire.Error
		status int
	}{
		{wire.Error{Code: wire.CodePasswordRequired, Details: &wire.Details{Field: "password"}}, http.StatusUnprocessableEntity},
		{wire.Error{Code: wire.CodeFileInvalid, Details: &wire.Details{Line: 7}}, http.StatusUnprocessableEntity},
		{wire.Error{Code: wire.CodeOptionInvalid, Details: &wire.Details{Entry: "nas", Field: "pass"}}, http.StatusUnprocessableEntity},
		{wire.Error{Code: wire.CodeChanged}, http.StatusConflict},
	} {
		f := newFixture()
		f.err = &test.err
		w := f.do(http.MethodPost, "/v1/imports/i_1/connections", `{"entries":[]}`, nil)
		if e := wantError(t, w, test.err.Code); w.Code != test.status || !reflect.DeepEqual(e.Details, test.err.Details) {
			t.Errorf("%s: got %d %+v, want %d %+v", test.err.Code, w.Code, e.Details, test.status, test.err.Details)
		}
	}
}

// Without a content, the engine reads the user's own file. A script that has forgotten the content must not get that.
func TestImportWithoutAnythingIn(t *testing.T) {
	f := newFixture()
	if w := f.do(http.MethodPost, "/v1/imports", `{"source":"rclone","data":""}`, nil); w.Code != http.StatusCreated || f.imports.sent.Data == nil {
		t.Errorf("got %d; the backend cannot tell an empty file from none: %+v", w.Code, f.imports.sent)
	}
	f = newFixture()
	e := wantError(t, f.do(http.MethodPost, "/v1/imports", `{"source":"rclone","data":null}`, nil), wire.CodeBadRequest)
	if e.Details == nil || e.Details.Field != "data" || f.imports.sent.Source != "" {
		t.Errorf("got %+v, and the backend was asked for %+v", e, f.imports.sent)
	}
}

// A path would let every client of the API ask about each file of the user.
func TestNoImportFromAPath(t *testing.T) {
	f := newFixture()
	wantError(t, f.do(http.MethodPost, "/v1/imports", `{"source":"rclone","path":"/etc/passwd"}`, nil), wire.CodeBadRequest)
	wantError(t, f.do(http.MethodPost, "/v1/imports?path=/etc/passwd", `{"source":"rclone"}`, nil), wire.CodeBadRequest)
	if f.imports.sent.Source != "" {
		t.Error("the backend was called")
	}
}

// In base64, the largest file is larger than the bodies of other requests.
func TestLargeImport(t *testing.T) {
	body, err := json.Marshal(wire.NewImport{Source: "rclone", Data: new(base64.StdEncoding.EncodeToString(make([]byte, MaxImport))), Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture()
	if w := f.do(http.MethodPost, "/v1/imports", string(body), nil); w.Code != http.StatusCreated || f.imports.sent.Password != "p" {
		t.Errorf("got %d %.200s", w.Code, w.Body)
	}
	// Of the bookmarks of Cyberduck, there can be many.
	several := wire.NewImport{}
	for range 4 {
		several.Files = append(several.Files, wire.ImportFile{Name: strings.Repeat("a", 200), Data: base64.StdEncoding.EncodeToString(make([]byte, MaxImport))})
	}
	if body, err = json.Marshal(several); err != nil {
		t.Fatal(err)
	}
	if w := f.do(http.MethodPost, "/v1/imports", string(body), nil); w.Code != http.StatusCreated || len(f.imports.sent.Files) != 4 {
		t.Errorf("several files: got %d %.200s", w.Code, w.Body)
	}
	wantError(t, f.do(http.MethodPost, "/v1/imports", `{"data":"`+strings.Repeat("a", MaxBody("/v1/imports"))+`"}`, nil), wire.CodeBadRequest)
	// Only this route needs so much.
	e := wantError(t, f.do(http.MethodPost, "/v1/imports/i_1/connections", string(body), nil), wire.CodeBadRequest)
	if !strings.Contains(e.Message, "larger than 1048576 bytes") {
		t.Errorf("another route takes as much: %s", e.Message)
	}
	if f.imports.choice.Entries != nil || f.imports.id != "" {
		t.Error("the backend was called")
	}
}

// Somebody can send a password of digits as a number. It must not come back, or get into the log.
func TestWrongTypeIsNotRepeated(t *testing.T) {
	f := newFixture()
	for path, body := range map[string]string{
		"/v1/imports":                 `{"source":"rclone","password":8675309}`,
		"/v1/imports/i_1/connections": `{"entries":[{"key":"nas","secrets":{"pass":8675309}}]}`,
		"/v1/connections":             `{"options":{"pass":8675309}}`,
	} {
		w := f.do(http.MethodPost, path, body, nil)
		e := wantError(t, w, wire.CodeBadRequest)
		if strings.Contains(w.Body.String()+f.log.String(), "8675309") {
			t.Errorf("%s: the value is in the answer or the log: %q", path, e.Message)
		}
		if !strings.Contains(e.Message, "pass") {
			t.Errorf("%s: the message does not name the field: %q", path, e.Message)
		}
	}
}
