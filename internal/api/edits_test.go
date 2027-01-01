package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/desktop"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakeEdits struct {
	call    string
	err     error
	on      desktop.Session
	changed func(wire.Edit)
	removed func(string)
}

func (e *fakeEdits) note(args ...any) error {
	e.call = strings.TrimSpace(fmt.Sprintln(args...))
	return e.err
}

var anEdit = wire.Edit{ID: "e_1", State: wire.EditWaiting, Choices: []wire.EditChoice{}, Reason: &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "no answer with " + password}}

func (e *fakeEdits) List(context.Context) (wire.Edits, error) {
	return wire.Edits{Edits: []wire.Edit{anEdit}, Strays: []string{}, Left: []string{}}, e.note("list")
}
func (e *fakeEdits) Get(_ context.Context, id string) (wire.Edit, error) {
	return anEdit, e.note("get", id)
}
func (e *fakeEdits) Create(_ context.Context, n wire.NewEdit, on desktop.Session) (wire.Edit, bool, error) {
	e.on = on
	text, _ := json.Marshal(n)
	return anEdit, true, e.note("create", string(text))
}
func (e *fakeEdits) Open(_ context.Context, id string, how wire.OpenEdit, on desktop.Session) error {
	e.on = on
	if how.Here {
		return e.note("open", id, how.Folder, "here")
	}
	return e.note("open", id, how.Folder)
}
func (e *fakeEdits) Show(_ context.Context, file string, on desktop.Session) error {
	e.on = on
	return e.note("show", file)
}
func (e *fakeEdits) Answer(_ context.Context, id string, a wire.EditAnswer, on desktop.Session) (wire.Edit, error) {
	e.on = on
	return anEdit, e.note("answer", id, a.Question, a.Choice, a.Seen != nil)
}
func (e *fakeEdits) End(_ context.Context, id string, keep *wire.Location) (wire.EndedEdit, error) {
	if keep != nil {
		return wire.EndedEdit{File: "/f", Stays: []string{}}, e.note("end", id, keep.Connection, keep.Path)
	}
	return wire.EndedEdit{Stays: []string{}}, e.note("end", id)
}
func (e *fakeEdits) Subscribe(changed func(wire.Edit), removed func(string)) {
	e.changed, e.removed = changed, removed
}

func TestEdits(t *testing.T) {
	for _, test := range []struct{ method, target, body, call string }{
		{"GET", "/v1/edits", "", "list"},
		{"GET", "/v1/edits/e_1", "", "get e_1"},
		{"POST", "/v1/edits", `{"connection": "c_1", "path": "docs/a.txt", "start": true}`, `create {"connection":"c_1","path":"docs/a.txt","start":true}`},
		{"POST", "/v1/edits/show", `{"file": "/home/ada/a.bak"}`, "show /home/ada/a.bak"},
		{"POST", "/v1/edits/e_1/open", `{}`, "open e_1 false"},
		{"POST", "/v1/edits/e_1/open", `{"folder": true}`, "open e_1 true"},
		{"POST", "/v1/edits/e_1/open", `{"here": true}`, "open e_1 false here"},
		{"POST", "/v1/edits/e_1/answer", `{"question": "changed", "choice": "mine", "seen": {"name": "a", "path": "a", "kind": "file", "size": 3, "mtime": null}}`, "answer e_1 changed mine true"},
		{"DELETE", "/v1/edits/e_1", "", "end e_1"},
		{"DELETE", "/v1/edits/e_1?connection=local&keep=home/ada", "", "end e_1 local home/ada"},
		{"DELETE", "/v1/edits/e_1?connection=local&keep=", "", "end e_1 local"},
	} {
		f := newFixture()
		w := f.do(test.method, test.target, test.body, nil)
		if w.Code >= 300 || f.edits.call != test.call {
			t.Errorf("%s %s: %d %s, the call %q, want %q", test.method, test.target, w.Code, w.Body, f.edits.call, test.call)
		}
		if strings.Contains(w.Body.String(), password) {
			t.Errorf("%s %s shows a secret: %s", test.method, test.target, w.Body)
		}
		if f.edits.on != nil {
			t.Errorf("%s %s: a program without a session sits in front of a desktop: %v", test.method, test.target, f.edits.on)
		}
		f.edits.err = wire.Errorf(wire.CodeCannotOpen, "a program")
		wantError(t, f.do(test.method, test.target, test.body, nil), wire.CodeCannotOpen)
	}
}

// A page can open programs only on the desktop of the one who has made its ticket. A session over SSH has none.
func TestEditsOnADesktop(t *testing.T) {
	for body, isThere := range map[string]bool{
		"": false, `{}`: false, `{"desktop": {"PATH": "/evil", "LD_PRELOAD": "/evil.so"}}`: false,
		`{"desktop": {"DISPLAY": ":0", "FILEBRIDGE_DESKTOP": "1", "LD_PRELOAD": "/evil.so"}}`: true,
	} {
		f := newFixture()
		ticket := answer[wire.Ticket](t, f.do("POST", "/v1/ui/tickets", body, nil), 201)
		session := answer[wire.Session](t, f.exchange(ticket.Ticket), 201).Token
		f.do("POST", "/v1/edits", `{"connection": "c_1", "path": "a.txt", "start": true}`, as(session))
		if is := f.edits.on != nil; is != isThere || f.edits.on["LD_PRELOAD"] != "" || f.edits.call == "" {
			t.Errorf("with %q: the desktop %v", body, f.edits.on)
		}
		if all := answer[wire.Edits](t, f.do("GET", "/v1/edits", "", as(session)), 200); all.HasDesktop != isThere {
			t.Errorf("with %q: the page hears of a desktop: %v", body, all.HasDesktop)
		}
	}
}
