package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestSignInRoutes(t *testing.T) {
	f := newFixture()
	ask := func(method, path, body string, status int) (now wire.ServerSignIn) {
		t.Helper()
		answer := f.do(method, path, body, nil)
		if answer.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, answer.Code, answer.Body)
		}
		if strings.Contains(answer.Body.String(), password) {
			t.Errorf("%s %s shows a secret: %s", method, path, answer.Body)
		}
		if status == http.StatusOK {
			if err := json.Unmarshal(answer.Body.Bytes(), &now); err != nil {
				t.Fatal(err)
			}
		}
		return now
	}
	if now := ask("POST", "/v1/connections/c_1/sign-in", "", http.StatusOK); now.ID != "s_1" || now.Connection != "c_1" || now.Questions == nil {
		t.Errorf("begun: %+v", now)
	}
	if now := ask("GET", "/v1/sign-ins/s_1", "", http.StatusOK); now.Step != 3 || len(now.Questions) != 1 || !now.Questions[0].Echo || now.Error == nil {
		t.Errorf("read: %+v", now)
	}
	ask("POST", "/v1/sign-ins/s_1/answer", `{"step":3,"answers":["123456",""]}`, http.StatusOK)
	if !slices.Equal(f.answered, []string{"s_1", "3", "123456", ""}) {
		t.Errorf("the engine has got %q", f.answered)
	}
	for _, body := range []string{`{"step":3,"answers":"123456"}`, `{"step":3,"answers":["1"],"code":"2"}`, `{"answers":[1]}`} {
		answer := f.do("POST", "/v1/sign-ins/s_1/answer", body, nil)
		if answer.Code != http.StatusBadRequest || strings.Contains(answer.Body.String(), "123456") {
			t.Errorf("%s: %d %s", body, answer.Code, answer.Body)
		}
	}
	ask("DELETE", "/v1/sign-ins/s_1", "", http.StatusNoContent)
	if !slices.Equal(f.answered, []string{"end of s_1"}) {
		t.Errorf("the engine has got %q", f.answered)
	}
	f.err = wire.Errorf(wire.CodeCodeRequired, "sign in")
	if answer := f.do("POST", "/v1/connections/c_1/check", "", nil); answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"code_required"`) {
		t.Errorf("a server that wants a person: %d %s", answer.Code, answer.Body)
	}
}
