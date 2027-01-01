package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakePauses struct {
	is      wire.Pause
	asked   wire.NewPause
	err     error
	changed func(wire.Pause)
}

func (f *fakePauses) Paused() wire.Pause { return f.is }
func (f *fakePauses) PauseAll(_ context.Context, n wire.NewPause) (wire.Pause, error) {
	if f.asked = n; f.err == nil {
		f.is = wire.Pause{Paused: true, Since: new(time.Unix(1, 0).UTC())}
	}
	return f.is, f.err
}
func (f *fakePauses) ResumeAll(context.Context) (wire.Pause, error) {
	f.is = wire.Pause{}
	return f.is, f.err
}
func (f *fakePauses) SubscribePause(changed func(wire.Pause)) { f.changed = changed }

func TestPauseRoutes(t *testing.T) {
	f := newFixture()
	ask := func(method, path, body string, status int, want string) {
		t.Helper()
		if answer := f.do(method, path, body, nil); answer.Code != status || !strings.Contains(answer.Body.String(), want) {
			t.Errorf("%s %s %s: %d %s", method, path, body, answer.Code, answer.Body)
		}
	}
	ask("GET", "/v1/pause", "", http.StatusOK, `{"paused":false,"since":null,"until":null}`)
	ask("POST", "/v1/pause", `{"until":"08:00"}`, http.StatusOK, `{"paused":true,"since":"1970-01-01T00:00:01Z","until":null}`)
	if f.pauses.asked.Until != "08:00" {
		t.Errorf("the queue has heard %+v", f.pauses.asked)
	}
	ask("GET", "/v1/pause", "", http.StatusOK, `"paused":true`)
	ask("DELETE", "/v1/pause", "", http.StatusOK, `"paused":false`)
	ask("POST", "/v1/pause", `{"seconds":null}`, http.StatusBadRequest, "bad_request")
	ask("POST", "/v1/pause", `{"second":5}`, http.StatusBadRequest, "bad_request")
	f.pauses.err = wire.Errorf(wire.CodeNoRoom, "the disk is full")
	ask("POST", "/v1/pause", `{}`, http.StatusInsufficientStorage, "no_room")

	f.changes.room = wire.UnsentRoom{Used: 9, Most: 10, IsLow: true}
	ask("GET", "/v1/changes/room", "", http.StatusOK, `{"used":9,"most":10,"is_low":true}`)
}
