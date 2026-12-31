package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeChanges notes the last call and answers with the same change every time.
type fakeChanges struct {
	call    string
	change  wire.Change
	err     error
	changed func(wire.Change)
	removed func(string)
	room    wire.UnsentRoom
	isLow   func(wire.UnsentRoom)
}

func (c *fakeChanges) Room(context.Context) (wire.UnsentRoom, error) { return c.room, c.err }
func (c *fakeChanges) SubscribeRoom(changed func(wire.UnsentRoom))   { c.isLow = changed }

func (c *fakeChanges) note(args ...any) (wire.Change, error) {
	c.call = strings.TrimSpace(fmt.Sprintln(args...))
	return c.change, c.err
}

func (c *fakeChanges) List(context.Context) ([]wire.Change, error) {
	one, err := c.note("list")
	if one.ID == "" {
		return nil, err
	}
	return []wire.Change{one}, err
}
func (c *fakeChanges) Get(_ context.Context, id string) (wire.Change, error) {
	return c.note("get", id)
}
func (c *fakeChanges) Retry(_ context.Context, id string, how wire.RetryChange) (wire.Change, error) {
	return c.note("retry", id, how)
}
func (c *fakeChanges) Send(_ context.Context, id string) (wire.Change, error) {
	return c.note("send", id)
}
func (c *fakeChanges) Save(_ context.Context, id string, folder wire.Location) (wire.Entry, error) {
	_, err := c.note("save", id, folder)
	return wire.Entry{Name: "a (2)"}, err
}
func (c *fakeChanges) GiveUp(_ context.Context, id string, version int64) error {
	_, err := c.note("give up", id, version)
	return err
}
func (c *fakeChanges) Subscribe(changed func(wire.Change), removed func(string)) {
	c.changed, c.removed = changed, removed
}

func TestChangeRoutes(t *testing.T) {
	for _, test := range []struct {
		request, body string
		status        int
		call, answer  string
	}{
		{"GET /v1/changes", "", http.StatusOK, "list", `[{"id":"w_1"`},
		{"GET /v1/changes/w_1", "", http.StatusOK, "get w_1", `{"id":"w_1"`},
		{"POST /v1/changes/w_1/retry", `{}`, http.StatusOK, "retry w_1 { false}", `{"id":"w_1"`},
		{"POST /v1/changes/w_1/retry", `{"path":"b","force":true}`, http.StatusOK, "retry w_1 {b true}", `{"id":"w_1"`},
		{"POST /v1/changes/w_1/send", "", http.StatusOK, "send w_1", `{"id":"w_1"`},
		{"POST /v1/changes/w_1/save", `{"connection":"local","path":"home/ada"}`, http.StatusCreated, "save w_1 {local home/ada}", `{"name":"a (2)"`},
		{"DELETE /v1/changes/w_1?version=7", "", http.StatusNoContent, "give up w_1 7", ""},
	} {
		t.Run(test.request, func(t *testing.T) {
			method, path, _ := strings.Cut(test.request, " ")
			f := newFixture()
			f.changes.change = wire.Change{ID: "w_1", State: wire.ChangeFailed, Reason: &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "reason " + password}}
			w := f.do(method, path, test.body, nil)
			if w.Code != test.status || f.changes.call != test.call || !strings.HasPrefix(w.Body.String(), test.answer) || strings.Contains(w.Body.String(), password) {
				t.Errorf("got %d, the call %q and the answer %s", w.Code, f.changes.call, w.Body)
			}
			f.changes.err = wire.Errorf(wire.CodeChanged, "it was saved again")
			wantError(t, f.do(method, path, test.body, nil), wire.CodeChanged)
		})
	}
	f := newFixture()
	if w := f.do(http.MethodGet, "/v1/changes", "", nil); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("no changes are %s", w.Body)
	}
	// Nobody gives up something that they have not seen.
	f = newFixture()
	for _, query := range []string{"", "?version=", "?version=-1", "?version=x", "?force=true"} {
		wantError(t, f.do(http.MethodDelete, "/v1/changes/w_1"+query, "", nil), wire.CodeBadRequest)
	}
	if f.changes.call != "" {
		t.Errorf("the changes were called: %s", f.changes.call)
	}
}

func TestChangeEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		r, _ := f.listen(t, "")
		r.next(t)
		f.changes.changed(wire.Change{ID: "w_1", State: wire.ChangeFailed, Reason: &wire.ErrorPayload{Message: "reason " + password}})
		if m := r.next(t); m.event != wire.EventChange || !strings.Contains(m.data, `"id":"w_1"`) || !strings.Contains(m.data, "reason [redacted]") {
			t.Errorf("got %+v", m)
		}
		f.changes.removed("w_1")
		if m := r.next(t); m.event != wire.EventChangeRemoved || m.data != `{"id":"w_1"}` {
			t.Errorf("got %+v", m)
		}
	})
}
