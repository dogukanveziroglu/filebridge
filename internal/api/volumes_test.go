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

// fakeVolumes notes the last call and answers with the same volume every time.
type fakeVolumes struct {
	call    string
	volume  wire.Volume
	err     error
	changed func(wire.Volume)
	removed func(string)
}

func (v *fakeVolumes) note(args ...any) (wire.Volume, error) {
	v.call = strings.TrimSpace(fmt.Sprintln(args...))
	return v.volume, v.err
}

func (v *fakeVolumes) List(context.Context) ([]wire.Volume, error) {
	one, err := v.note("list")
	if one.ID == "" {
		return nil, err
	}
	return []wire.Volume{one}, err
}
func (v *fakeVolumes) Get(_ context.Context, id string) (wire.Volume, error) {
	return v.note("get", id)
}
func (v *fakeVolumes) Create(_ context.Context, n wire.NewVolume) (wire.Volume, error) {
	return v.note("create", n)
}
func (v *fakeVolumes) Change(_ context.Context, id string, c wire.VolumeChange) (wire.Volume, error) {
	return v.note("change", id, c.Name != nil, c.Place == nil, c.AtStart == nil)
}
func (v *fakeVolumes) Remove(_ context.Context, id string) error {
	_, err := v.note("remove", id)
	return err
}
func (v *fakeVolumes) Mount(_ context.Context, id string) (wire.Volume, error) {
	return v.note("mount", id)
}
func (v *fakeVolumes) Unmount(_ context.Context, id string, force bool) (wire.Volume, error) {
	return v.note("unmount", id, force)
}
func (v *fakeVolumes) Subscribe(changed func(wire.Volume), removed func(string)) {
	v.changed, v.removed = changed, removed
}

func TestVolumeRoutes(t *testing.T) {
	for _, test := range []struct {
		request, body string
		status        int
		call          string
	}{
		{"GET /v1/volumes", "", http.StatusOK, "list"},
		{"POST /v1/volumes", `{"connection":"c_1","path":"docs","name":"NAS","read_only":true}`, http.StatusCreated, "create {c_1 docs NAS  true false}"},
		{"GET /v1/volumes/v_1", "", http.StatusOK, "get v_1"},
		{"PATCH /v1/volumes/v_1", `{"name":"b","at_start":null}`, http.StatusOK, "change v_1 true true true"}, // null and nothing are the same
		{"DELETE /v1/volumes/v_1", "", http.StatusNoContent, "remove v_1"},
		{"POST /v1/volumes/v_1/mount", "", http.StatusOK, "mount v_1"},
		{"POST /v1/volumes/v_1/unmount", `{}`, http.StatusOK, "unmount v_1 false"},
		{"POST /v1/volumes/v_1/unmount", `{"force":true}`, http.StatusOK, "unmount v_1 true"},
	} {
		t.Run(test.request, func(t *testing.T) {
			method, path, _ := strings.Cut(test.request, " ")
			f := newFixture()
			f.volumes.volume = wire.Volume{ID: "v_1", State: wire.VolumeWaiting, Warnings: []string{"warning " + password},
				Reason: &wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "reason " + password}}
			w := f.do(method, path, test.body, nil)
			if w.Code != test.status || f.volumes.call != test.call {
				t.Errorf("got %d and the call %q, want %d and %q; %s", w.Code, f.volumes.call, test.status, test.call, w.Body)
			}
			if body := w.Body.String(); test.status != http.StatusNoContent && (strings.Contains(body, password) ||
				!strings.Contains(body, `"warnings":["warning [redacted]"]`) || !strings.Contains(body, `"message":"reason [redacted]"`)) {
				t.Errorf("the answer is %s", body)
			}

			f = newFixture()
			f.volumes.err = &wire.Error{Code: wire.CodeInUse, Message: "in use", Details: &wire.Details{Programs: []wire.Program{{PID: 7, Name: "cat"}}}}
			w = f.do(method, path, test.body, nil)
			if wantError(t, w, wire.CodeInUse); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"programs":[{"pid":7,"name":"cat"}]`) {
				t.Errorf("an error gives %d %s", w.Code, w.Body)
			}
		})
	}
	f := newFixture()
	if w := f.do(http.MethodGet, "/v1/volumes", "", nil); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("no volumes are %s", w.Body)
	}
	// An empty variable of a script must not remove anything, and a field that means something must not be ignored.
	f = newFixture()
	wantError(t, f.do(http.MethodDelete, "/v1/volumes/", "", nil), wire.CodeBadRequest)
	wantError(t, f.do(http.MethodPost, "/v1/volumes/v_1/unmount", `{"lazy":true}`, nil), wire.CodeBadRequest)
	if f.volumes.call != "" {
		t.Errorf("the volumes were called: %s", f.volumes.call)
	}
}

func TestVolumeEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		r, _ := f.listen(t, "")
		r.next(t)
		f.volumes.changed(wire.Volume{ID: "v_1", State: wire.VolumeOff, Reason: &wire.ErrorPayload{Message: "reason " + password}})
		if m := r.next(t); m.event != wire.EventVolume || !strings.Contains(m.data, `"id":"v_1"`) || !strings.Contains(m.data, "reason [redacted]") || !strings.Contains(m.data, `"warnings":[]`) {
			t.Errorf("got %+v", m)
		}
		f.volumes.removed("v_1")
		if m := r.next(t); m.event != wire.EventVolumeRemoved || m.data != `{"id":"v_1"}` {
			t.Errorf("got %+v", m)
		}
	})
}

func TestVolumesInTheEngine(t *testing.T) {
	f := newFixture()
	f.support = wire.VolumeSupport{Folder: "/home/ada/filebridge", Problem: &wire.ErrorPayload{Code: wire.CodeMountUnavailable, Message: "no " + password}}
	want := `"volumes":{"problem":{"code":"mount_unavailable","message":"no [redacted]","retryable":false},"folder":"/home/ada/filebridge","only_read":"","closes_files":false,"makes_folders":false,"drives":null}`
	if w := f.do(http.MethodGet, "/v1/engine", "", nil); !strings.Contains(w.Body.String(), want) {
		t.Errorf("got %s, want %s in it", w.Body, want)
	}
}
