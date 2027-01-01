package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakeNotices struct {
	is    wire.Notices
	page  wire.PageInFront
	front bool
}

func (f *fakeNotices) Notices() wire.Notices { return f.is }
func (f *fakeNotices) SetNotices(_ context.Context, n wire.NewNotices) (wire.Notices, error) {
	f.is.Show, f.is.Names = n.Show, n.Names
	return f.is, nil
}
func (f *fakeNotices) SubscribeNotices(func(wire.Notices)) {}
func (f *fakeNotices) SetFront(p wire.PageInFront) error   { f.page = p; return nil }
func (f *fakeNotices) Front() wire.Front                   { return wire.Front{Front: f.front} }

func TestNoticeRoutes(t *testing.T) {
	f := newFixture()
	ask := func(method, path, body string, status int, want string) {
		t.Helper()
		if answer := f.do(method, path, body, nil); answer.Code != status || !strings.Contains(answer.Body.String(), want) {
			t.Errorf("%s %s %s: %d %s", method, path, body, answer.Code, answer.Body)
		}
	}
	ask("PUT", "/v1/notices", `{"show":"needs","names":true}`, http.StatusOK, `{"show":"needs","names":true,"problem":""}`)
	ask("GET", "/v1/notices", "", http.StatusOK, `"show":"needs"`)
	ask("PUT", "/v1/notices", `{"show":null}`, http.StatusBadRequest, "bad_request")
	ask("PUT", "/v1/front", `{"page":"p","front":true}`, http.StatusNoContent, "")
	if f.notices.page != (wire.PageInFront{Page: "p", Front: true}) {
		t.Errorf("the engine has heard %+v", f.notices.page)
	}
	ask("GET", "/v1/front", "", http.StatusOK, `{"front":false}`)
}
