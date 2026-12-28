package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const linkAddress = "https://store.example/bucket/a.txt?X-Amz-Expires=60&X-Amz-Signature=5ec7e7"

// fakeServices notes the last call.
type fakeServices struct {
	call string
	err  error
}

func (s *fakeServices) LinksAt(_ context.Context, at wire.Location, kind wire.EntryKind) (wire.LinksAt, error) {
	s.call = fmt.Sprintf("at %s %s %q", at.Connection, at.Path, kind)
	return wire.LinksAt{Offer: wire.LinkOffer{Refused: &wire.ErrorPayload{Code: wire.CodeNotSupported, Message: "no " + password}}, Links: []wire.SharedLink{{ID: "l_1"}}}, s.err
}

func (s *fakeServices) MakeLink(_ context.Context, connection string, n wire.NewLink) (wire.SharedLink, error) {
	s.call = fmt.Sprintf("make %s %s %q %q %v", connection, n.Path, n.Kind, n.Opens, n.Ends)
	return wire.SharedLink{ID: "l_1", Address: linkAddress, Warnings: []string{"warning " + password}}, s.err
}

func (s *fakeServices) Links(_ context.Context, connection, path *string) ([]wire.MadeLink, error) {
	s.call = "list"
	for _, word := range []*string{connection, path} {
		if word != nil {
			s.call += fmt.Sprintf(" %q", *word)
		}
	}
	return nil, s.err
}

func (s *fakeServices) Versions(_ context.Context, at wire.Location) (wire.FileVersions, error) {
	s.call = fmt.Sprintf("versions of %s %s", at.Connection, at.Path)
	return wire.FileVersions{Refused: &wire.ErrorPayload{Code: wire.CodeNotSupported, Message: "no " + password}}, s.err
}

func (s *fakeServices) SaveVersion(_ context.Context, connection string, v wire.SaveVersion) (wire.SavedVersion, error) {
	s.call = fmt.Sprintf("save %s %+v", connection, v)
	return wire.SavedVersion{File: "/in/a"}, s.err
}

func TestServiceRoutes(t *testing.T) {
	for _, test := range []struct {
		request, body string
		status        int
		call, answer  string
	}{
		{"GET /v1/connections/c_1/links?path=docs%2Fa+b.txt&kind=file", "", http.StatusOK, `at c_1 docs/a b.txt "file"`, `"refused":{"code":"not_supported","message":"no [redacted]","retryable":false},"opens":[],`},
		{"GET /v1/connections/c_1/links?path=a", "", http.StatusOK, `at c_1 a ""`, `"links":[{"id":"l_1","address":"","path":"","opens":"","ends":null,"warnings":[]}]`},
		{"POST /v1/connections/c_1/links", `{"path":"a","kind":"file","opens":"anyone","ends":"2027-01-04T10:30:00Z"}`, http.StatusCreated, `make c_1 a "file" "anyone" 2027-01-04 10:30:00 +0000 UTC`,
			`"address":"` + strings.ReplaceAll(linkAddress, "&", `\u0026`) + `"`},
		{"POST /v1/connections/c_1/links", `{"path":"a"}`, http.StatusCreated, `make c_1 a "" "" <nil>`, `"warnings":["warning [redacted]"]`}, // nobody guesses for whom it is
		{"GET /v1/links", "", http.StatusOK, "list", "[]"},
		{"GET /v1/connections/c_1/versions?path=docs%2Fa+b.txt", "", http.StatusOK, "versions of c_1 docs/a b.txt", `{"versions":[],"complete":false,"kept":"","days":null,"refused":{"code":"not_supported","message":"no [redacted]","retryable":false}}`},
		{"POST /v1/connections/c_1/versions/save", `{"path":"a","version":"1"}`, http.StatusCreated, "save c_1 {Path:a Version:1 Folder: Name:}", `{"file":"/in/a"}`},
		{"POST /v1/connections/c_1/versions/save", `{"path":"a","version":"1","folder":"/x","name":"b"}`, http.StatusCreated, "save c_1 {Path:a Version:1 Folder:/x Name:b}", `{"file":"/in/a"}`},
		{"GET /v1/links?connection=c_1&path=docs", "", http.StatusOK, `list "c_1" "docs"`, "[]"},
	} {
		method, path, _ := strings.Cut(test.request, " ")
		f := newFixture()
		w := f.do(method, path, test.body, nil)
		if w.Code != test.status || f.links.call != test.call || !strings.Contains(w.Body.String(), test.answer) {
			t.Errorf("%s: got %d, the call %q and %s, want %d, %q and %s", test.request, w.Code, f.links.call, w.Body, test.status, test.call, test.answer)
		}
		if strings.Contains(f.log.String(), "5ec7e7") {
			t.Errorf("%s: the log has the address: %s", test.request, &f.log)
		}
		f = newFixture()
		f.links.err = wire.Errorf(wire.CodeNotSupported, "no")
		w = f.do(method, path, test.body, nil)
		if wantError(t, w, wire.CodeNotSupported); w.Code != http.StatusUnprocessableEntity || strings.Contains(w.Body.String(), "5ec7e7") {
			t.Errorf("%s: an error gives %d %s", test.request, w.Code, w.Body)
		}
	}
	for request, body := range map[string]string{
		"GET /v1/links?connection=":                      "", // the empty variable of a script
		"GET /v1/links?path=a":                           "",
		"GET /v1/connections/c_1/links?path=a&kind=link": "",
		"POST /v1/connections/c_1/links":                 `{"path":"a","kind":"link"}`,
		"POST /v1/connections/c_2/links":                 `{"path":"a","password":"x","opens":"anyone"}`, // or somebody would believe in it
		"POST /v1/connections/c_3/versions/save":         `{"path":"a","version":"1","replace":true}`,
	} {
		method, path, _ := strings.Cut(request, " ")
		f := newFixture()
		if wantError(t, f.do(method, path, body, nil), wire.CodeBadRequest); f.links.call != "" {
			t.Errorf("%s: the engine was asked: %s", request, f.links.call)
		}
	}
}
