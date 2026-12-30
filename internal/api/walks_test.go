package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeWalks notes the last call and answers with the same walk every time.
type fakeWalks struct {
	call string
	walk wire.Walk
	err  error
}

func (w *fakeWalks) note(args ...any) error {
	w.call = strings.TrimSpace(fmt.Sprintln(args...))
	return w.err
}

func (w *fakeWalks) Start(_ context.Context, n wire.NewWalk) (wire.Walk, error) {
	text, _ := json.Marshal(n)
	return w.walk, w.note("start", string(text))
}
func (w *fakeWalks) Get(id, cursor string) (wire.Walk, error) {
	return w.walk, w.note("get", id, cursor)
}
func (w *fakeWalks) GoOn(id string) error { return w.note("go on", id) }
func (w *fakeWalks) Stop(id string)       { _ = w.note("stop", id) }

func TestWalkRoutes(t *testing.T) {
	all := `{"at":[{"connection":"c_1","path":"docs"}],"find":{"name":"*.pdf","kind":"file","hidden":true,"larger":10,"smaller":20,"after":"2026-12-01T00:00:00Z","before":"2026-12-02T00:00:00Z"}}`
	for _, test := range []struct {
		request, body string
		status        int
		call          string
	}{
		{"POST /v1/walks", all, http.StatusCreated, "start " + all},
		{"POST /v1/walks", `{"at":[{"connection":"local","path":""}],"count":true}`, http.StatusCreated, `start {"at":[{"connection":"local","path":""}],"count":true}`},
		{"GET /v1/walks/w_1", "", http.StatusOK, "get w_1"},
		{"GET /v1/walks/w_1?cursor=500", "", http.StatusOK, "get w_1 500"},
		{"POST /v1/walks/w_1/go_on", "", http.StatusNoContent, "go on w_1"},
		{"DELETE /v1/walks/w_1", "", http.StatusNoContent, "stop w_1"},
	} {
		method, path, _ := strings.Cut(test.request, " ")
		f := newFixture()
		f.walks.walk = wire.Walk{ID: "w_1", State: wire.WalkStopped, Reason: &wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "reason " + password},
			Problems: []wire.Problem{{Location: wire.Location{Connection: "c_1", Path: "docs"}, Error: wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "problem " + password,
				Details: &wire.Details{Asked: "asks " + password}}}}}
		w := f.do(method, path, test.body, nil)
		if w.Code != test.status || f.walks.call != test.call {
			t.Errorf("%s: got %d and the call %q, want %d and %q; %s", test.request, w.Code, f.walks.call, test.status, test.call, w.Body)
		}
		if body := w.Body.String(); test.status != http.StatusNoContent && (strings.Contains(body, password) || !strings.Contains(body, `"message":"reason [redacted]"`) ||
			!strings.Contains(body, `"problems":[{"connection":"c_1","path":"docs","error":{"code":"remote_auth_failed","message":"problem [redacted]","retryable":false,"details":{"asked":"asks [redacted]"}}}]`) ||
			!strings.Contains(body, `"hits":[]`) || !strings.Contains(body, `"next":null`)) {
			t.Errorf("%s: the answer is %s", test.request, body)
		}
		if method == http.MethodDelete {
			continue
		}
		f = newFixture()
		f.walks.err = wire.Errorf(wire.CodeNotFound, "over")
		if w = f.do(method, path, test.body, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s: an error gives %d %s", test.request, w.Code, w.Body)
		}
	}

	f := newFixture()
	f.walks.walk = wire.Walk{Hits: []wire.Hit{{Entry: wire.Entry{Name: "a", Path: "docs/a", Kind: wire.Folder}, Connection: "c_1"}}, Next: new("1")}
	if w := f.do(http.MethodGet, "/v1/walks/w_1", "", nil); !strings.Contains(w.Body.String(), `"hits":[{"name":"a","path":"docs/a","kind":"folder","size":null,"mtime":null,"connection":"c_1"}],"next":"1"`) ||
		!strings.Contains(w.Body.String(), `"problems":[]`) {
		t.Errorf("a hit is %s", w.Body)
	}
	// A filter that the engine does not know must not be ignored: the client would show things that nobody has looked for.
	for _, body := range []string{`{"at":[{"connection":"c_1","path":""}],"find":{"owner":"ada"}}`, `{"at":[{"connection":"c_1","path":""}],"digest":true}`, `{"at":["c_1"],"count":true}`} {
		f = newFixture()
		if wantError(t, f.do(http.MethodPost, "/v1/walks", body, nil), wire.CodeBadRequest); f.walks.call != "" {
			t.Errorf("%s: the walks were called: %s", body, f.walks.call)
		}
	}
}
