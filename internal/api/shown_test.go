package api

import (
	"net/http"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakeShown struct{ now wire.Shown }

func (f *fakeShown) Shown() wire.Shown           { return f.now }
func (f *fakeShown) SetShown(s wire.Shown) error { f.now = s; return nil }

func TestShownRoutes(t *testing.T) {
	f := newFixture()
	if w := f.do(http.MethodPut, "/v1/shown", `{"left":{"connection":"local","path":"home/ada"},"right":null,"active":"left"}`, nil); w.Code != http.StatusNoContent {
		t.Fatalf("got %d, %s", w.Code, w.Body)
	}
	got := answer[wire.Shown](t, f.do(http.MethodGet, "/v1/shown", "", nil), http.StatusOK)
	if got.Left == nil || got.Left.Path != "home/ada" || got.Right != nil || got.Active != "left" {
		t.Errorf("got %+v", got)
	}
	wantError(t, f.do(http.MethodPut, "/v1/shown", `{"left":7}`, nil), wire.CodeBadRequest)
}
