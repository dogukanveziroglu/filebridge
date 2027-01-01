package api

import (
	"net/http"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The file goes to the client as it is, because the client writes it. Nobody can leave out by mistake which connections go in.
func TestExportRoute(t *testing.T) {
	f := newFixture()
	w := f.do(http.MethodPost, "/v1/exports", `{"connections":["c_1","c_2"],"users":true}`, nil)
	if want := `{"file":"[c_1 c_2] true false","names":[],"added":[],"left_out":[],"still_named":[]}`; w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	wantError(t, f.do(http.MethodPost, "/v1/exports", `{"connection":"c_1"}`, nil), wire.CodeBadRequest)
}
