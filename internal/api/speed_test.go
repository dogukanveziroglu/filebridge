package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakeSpeeds struct {
	speed   wire.Speed
	off     wire.SpeedOff
	changed func(wire.Speed)
}

func (f *fakeSpeeds) Speed() wire.Speed { return f.speed }
func (f *fakeSpeeds) SetSpeed(_ context.Context, limits wire.SpeedLimits) (wire.Speed, error) {
	f.speed = wire.Speed{SpeedLimits: limits, Now: wire.SpeedNow{Up: limits.Up, Down: limits.Down}}
	f.changed(f.speed)
	return f.speed, nil
}
func (f *fakeSpeeds) SpeedOff(_ context.Context, off wire.SpeedOff) (wire.Speed, error) {
	f.off, f.speed.Off = off, true
	return f.speed, nil
}
func (f *fakeSpeeds) SpeedOn(context.Context) (wire.Speed, error) {
	f.speed.Off = false
	return f.speed, nil
}
func (f *fakeSpeeds) Subscribe(changed func(wire.Speed)) { f.changed = changed }

func TestSpeedRoutes(t *testing.T) {
	f := newFixture()
	ask := func(method, path, body string, status int) (is wire.Speed) {
		t.Helper()
		answer := f.do(method, path, body, nil)
		if answer.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, answer.Code, answer.Body)
		}
		if status == http.StatusOK {
			if err := json.Unmarshal(answer.Body.Bytes(), &is); err != nil {
				t.Fatal(err)
			}
		}
		return is
	}
	if is := ask("PUT", "/v1/speed", `{"up":2000000,"down":0,"times":[{"days":[],"from":"08:00","to":"23:00","up":0,"down":0}]}`, http.StatusOK); is.Now.Up != 2000000 || len(is.Times) != 1 {
		t.Errorf("set: %+v", is)
	}
	if is := ask("GET", "/v1/speed", "", http.StatusOK); is.Up != 2000000 {
		t.Errorf("read: %+v", is)
	}
	if is := ask("POST", "/v1/speed/off", `{"seconds":3600}`, http.StatusOK); !is.Off || f.speeds.off.Seconds != 3600 {
		t.Errorf("off: %+v", is)
	}
	if is := ask("POST", "/v1/speed/on", "", http.StatusOK); is.Off {
		t.Errorf("on: %+v", is)
	}
	ask("PUT", "/v1/speed", `{"up":null}`, http.StatusBadRequest)
	ask("PUT", "/v1/transfers/t_1/speed", `{"limit":100}`, http.StatusBadRequest)
	ask("POST", "/v1/transfers", `{"sources":[{"connection":"a","path":"b"}],"target":{"connection":"a","path":"c"},"speed_limit":-1}`, http.StatusBadRequest)
	ask("PUT", "/v1/transfers/t_1/speed", `{"limit":100000}`, http.StatusOK)
	if f.queue.limit != 100000 {
		t.Errorf("the queue has heard of %d", f.queue.limit)
	}
}
