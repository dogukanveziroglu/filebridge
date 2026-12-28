package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeDrafts notes what it is asked for, and answers with the same draft each time.
type fakeDrafts struct {
	asked  []any
	answer wire.Draft
	err    error
}

func (f *fakeDrafts) note(asked ...any) (wire.Draft, error) {
	f.asked = asked
	return f.answer, f.err
}

func (f *fakeDrafts) CreateDraft(_ context.Context, n wire.NewDraft) (wire.Draft, error) {
	return f.note("create", n)
}
func (f *fakeDrafts) Draft(id string) (wire.Draft, error) { return f.note("look", id) }
func (f *fakeDrafts) AnswerDraft(_ context.Context, id string, a wire.DraftAnswer) (wire.Draft, error) {
	return f.note("answer", id, a)
}
func (f *fakeDrafts) PasteAddress(_ context.Context, id string, a wire.DraftAddress) (wire.Draft, error) {
	return f.note("address", id, a)
}
func (f *fakeDrafts) RetryDraft(_ context.Context, id string, a wire.DraftStep) (wire.Draft, error) {
	return f.note("retry", id, a)
}
func (f *fakeDrafts) DeleteDraft(id string) error {
	_, err := f.note("delete", id)
	return err
}

// nothing keeps the methods of a nil Backend one level below those of fakeDrafts, which would be ambiguous otherwise.
type nothing struct{ Backend }

func newDraftFixture() (*fixture, *fakeDrafts) {
	f, drafts := newFixture(), &fakeDrafts{answer: wire.Draft{ID: "d_1", State: wire.DraftWorking}}
	f.Backend = struct {
		nothing
		*fakeDrafts
	}{fakeDrafts: drafts}
	return f, drafts
}

func TestDraftRoutes(t *testing.T) {
	for _, test := range []struct {
		method, path, body string
		status             int
		asked              []any
	}{
		{"POST", "", `{"label":"Work","type":"onedrive","root":"/a","options":{"region":"de"}}`, http.StatusCreated,
			[]any{"create", wire.NewDraft{Label: "Work", Type: "onedrive", Root: "/a", Options: map[string]string{"region": "de"}}}},
		{"POST", "", `{"connection":"c_1"}`, http.StatusCreated, []any{"create", wire.NewDraft{Connection: "c_1"}}},
		{"GET", "/d_1", "", http.StatusOK, []any{"look", "d_1"}},
		{"POST", "/d_1/answer", `{"step":3,"answer":"a, b"}`, http.StatusOK, []any{"answer", "d_1", wire.DraftAnswer{Step: 3, Answer: "a, b"}}},
		{"POST", "/d_1/address", `{"step":2,"address":"http://localhost:53682/?code=x&state=y"}`, http.StatusOK,
			[]any{"address", "d_1", wire.DraftAddress{Step: 2, Address: "http://localhost:53682/?code=x&state=y"}}},
		{"POST", "/d_1/retry", `{"step":2}`, http.StatusOK, []any{"retry", "d_1", wire.DraftStep{Step: 2}}},
		{"DELETE", "/d_1", "", http.StatusNoContent, []any{"delete", "d_1"}},
	} {
		name := test.method + " " + test.path
		f, drafts := newDraftFixture()
		w := f.do(test.method, "/v1/drafts"+test.path, test.body, nil)
		if w.Code != test.status || !reflect.DeepEqual(drafts.asked, test.asked) {
			t.Errorf("%s: status %d, the engine was asked for %+v, want %d and %+v", name, w.Code, drafts.asked, test.status, test.asked)
		}
		var got wire.Draft
		if test.status == http.StatusNoContent {
			if w.Body.Len() != 0 {
				t.Errorf("%s: got %q", name, w.Body)
			}
		} else if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.ID != "d_1" || got.State != wire.DraftWorking {
			t.Errorf("%s: got %s, %v", name, w.Body, err)
		}

		drafts.err = wire.Errorf(wire.CodeChanged, "the step is over")
		wantError(t, f.do(test.method, "/v1/drafts"+test.path, test.body, nil), wire.CodeChanged)

		// A client that sends the state of rclone, or anything else that is not known, has to learn that it is not used.
		if test.body != "" {
			drafts.asked = nil
			wantError(t, f.do(test.method, "/v1/drafts"+test.path, `{"state":"x",`+test.body[1:], nil), wire.CodeBadRequest)
			if drafts.asked != nil {
				t.Errorf("%s: the engine got a damaged request: %+v", name, drafts.asked)
			}
		}
	}
}

// A provider can repeat what it was given. The page of the sign-in only works with its secret.
func TestSecretsOfDrafts(t *testing.T) {
	f, drafts := newDraftFixture()
	drafts.answer = wire.Draft{
		State: wire.DraftFailed, Note: "no " + password,
		Error:    &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "wrong " + password},
		Question: &wire.Question{Name: "a", Title: "Is it " + password, Help: "or " + password},
	}
	for _, path := range []string{"", "/d_1/answer", "/d_1/address", "/d_1/retry"} {
		w := f.do(http.MethodPost, "/v1/drafts"+path, `{}`, nil)
		if text := w.Body.String(); w.Code/100 != 2 || strings.Contains(text, password) {
			t.Errorf("%s: %d %s", path, w.Code, text)
		}
	}
	w := f.do(http.MethodGet, "/v1/drafts/d_1", "", nil)
	if text := w.Body.String(); strings.Contains(text, password) || !strings.Contains(text, `"choices":[]`) {
		t.Errorf("got %s", text)
	}
	if drafts.answer.Question.Title != "Is it "+password || drafts.answer.Error.Message != "wrong "+password {
		t.Error("the draft of the engine was changed")
	}

	drafts.answer = wire.Draft{State: wire.DraftSignIn, SignIn: &wire.SignIn{URL: "https://login.example/?state=" + password}}
	var got wire.Draft
	if err := json.Unmarshal(f.do(http.MethodGet, "/v1/drafts/d_1", "", nil).Body.Bytes(), &got); err != nil || got.SignIn.URL != drafts.answer.SignIn.URL {
		t.Errorf("the address is %+v, %v", got.SignIn, err)
	}
	if strings.Contains(f.log.String(), password) {
		t.Errorf("the log has it: %s", f.log.String())
	}
}
