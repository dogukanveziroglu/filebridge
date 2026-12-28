package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// keeper is a backend with an encrypted folder.
type keeper struct {
	*fake
	looked wire.NewLook
	found  wire.Look
}

func (k *keeper) Create(_ context.Context, n wire.NewConnection) (wire.Created, error) {
	k.created = n
	return wire.Created{Connection: wire.Connection{ID: "c_new"}, Recovery: &wire.Recovery{Password: password, Sheet: "a sheet with " + password}}, k.err
}

func (k *keeper) Recovery(id string) (wire.Recovery, error) {
	return wire.Recovery{Password: password, Password2: "of " + id, Sheet: "a sheet with " + password}, k.err
}

func (k *keeper) Look(_ context.Context, n wire.NewLook) (wire.Look, error) {
	k.looked = n
	return k.found, k.err
}

func newKeeper() (*fixture, *keeper) {
	f := newFixture()
	k := &keeper{fake: f.fake}
	f.handler.(*server).Backend = k
	return f, k
}

// A password of an encrypted folder leaves the engine in two answers, and in no log. A page gets only that of a folder that it makes: with
// the one that it has got hold of, somebody else could ask for all.
func TestWhoGetsThePasswordOfAFolder(t *testing.T) {
	f, k := newKeeper()
	session := f.session(t)
	const body = `{"label":"Vault","type":"crypt","make_password":true,"builds_on":[{"connection":"c_1","path":"a"}]}`
	for name, who := range map[string]string{"a program": token, "a page": session} {
		made := answer[wire.Created](t, f.do(http.MethodPost, "/v1/connections", body, as(who)), http.StatusCreated)
		if made.Recovery == nil || made.Recovery.Password != password || !strings.Contains(made.Recovery.Sheet, password) || made.ID != "c_new" {
			t.Errorf("%s: got %+v", name, made)
		}
		if want := []wire.Reference{{Connection: "c_1", Path: "a"}}; !k.created.MakePassword || !reflect.DeepEqual(k.created.BuildsOn, want) {
			t.Errorf("%s: asked for %+v", name, k.created)
		}
	}
	got := answer[wire.Recovery](t, f.do(http.MethodPost, "/v1/connections/c_1/recovery", "", nil), http.StatusOK)
	if got.Password != password || got.Password2 != "of c_1" || got.Sheet == "" {
		t.Errorf("got %+v", got)
	}
	refused := f.do(http.MethodPost, "/v1/connections/c_1/recovery", "", as(session))
	wantError(t, refused, wire.CodeBadRequest)
	all := map[string]*httptest.ResponseRecorder{"the refusal": refused}
	k.err = wire.Errorf(wire.CodeWrongPassword, "nothing opens with %s", password)
	all["an error of a look"] = f.do(http.MethodPost, "/v1/encryption/look", `{"connection":"c_1","path":"","password":"`+password+`"}`, nil)
	all["an error of a new connection"] = f.do(http.MethodPost, "/v1/connections", body, nil)
	all["an error of a sheet"] = f.do(http.MethodPost, "/v1/connections/c_1/recovery", "", nil)
	k.err = nil
	all["a view"] = f.do(http.MethodPatch, "/v1/connections/c_1", `{"options":{"password":"`+password+`"},"where":"x"}`, nil)
	for name, w := range all {
		if strings.Contains(w.Body.String(), password) {
			t.Errorf("%s has the password: %s", name, w.Body)
		}
	}
	if log := f.log.String(); strings.Contains(log, password) || !strings.Contains(log, "/recovery") && !strings.Contains(log, "level=DEBUG") {
		t.Errorf("the log has the password, or is not there: %s", log)
	}
}

func TestLookRoute(t *testing.T) {
	f, k := newKeeper()
	k.found = wire.Look{State: wire.LookEmpty}
	sent := wire.NewLook{Connection: "c_1", Path: "a/b", Password: "one", Password2: "two", Options: map[string]string{"suffix": ".x"}}
	body, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	w := f.do(http.MethodPost, "/v1/encryption/look", string(body), nil)
	if want := `{"state":"empty","options":{},"names":[],"entries":0,"foreign":0,"first":"","unsure":[],"ours":false}`; w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if !reflect.DeepEqual(k.looked, sent) {
		t.Errorf("looked for %+v", k.looked)
	}
}
