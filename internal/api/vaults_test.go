package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// withVault is a backend with a vault of Cryptomator.
type withVault struct {
	*fake
	id     string
	with   wire.Unlock
	anyway bool
}

func (v *withVault) Unlock(_ context.Context, id string, with wire.Unlock) (wire.Connection, error) {
	v.id, v.with = id, with
	return wire.Connection{ID: id, Vault: &wire.Vault{Remembered: with.Remember}}, v.err
}

func (v *withVault) Lock(_ context.Context, id string, anyway bool) (wire.Connection, error) {
	v.id, v.anyway = id, anyway
	return wire.Connection{ID: id, Vault: &wire.Vault{Locked: true}}, v.err
}

// The passphrase of a vault goes into the engine, and comes out of it in no answer and no log. A page may unlock a vault too, or nobody could with one.
func TestLockAndUnlock(t *testing.T) {
	f := newFixture()
	v := &withVault{fake: f.fake}
	f.handler.(*server).Backend = v
	session := f.session(t)
	for name, who := range map[string]string{"a program": token, "a page": session} {
		w := f.do(http.MethodPost, "/v1/connections/c_1/unlock", `{"password":"`+password+`","remember":true}`, as(who))
		if got := answer[wire.Connection](t, w, http.StatusOK); got.Vault == nil || got.Vault.Locked || !got.Vault.Remembered || v.id != "c_1" || v.with != (wire.Unlock{Password: password, Remember: true}) {
			t.Errorf("%s: got %+v, asked for %+v", name, got, v.with)
		}
		if strings.Contains(w.Body.String(), password) {
			t.Errorf("%s: the answer has the passphrase", name)
		}
		if got := answer[wire.Connection](t, f.do(http.MethodPost, "/v1/connections/c_2/lock", `{"anyway":true}`, as(who)), http.StatusOK); !got.Vault.Locked || v.id != "c_2" || !v.anyway {
			t.Errorf("%s: got %+v", name, got)
		}
	}
	for code, status := range map[wire.Code]int{wire.CodeLocked: http.StatusUnprocessableEntity, wire.CodeWrongVault: http.StatusUnprocessableEntity, wire.CodeWrongPassword: http.StatusUnprocessableEntity} {
		v.err = wire.Errorf(code, "nothing opens with %s", password)
		w := f.do(http.MethodPost, "/v1/connections/c_1/unlock", `{"password":"`+password+`"}`, nil)
		if wantError(t, w, code); w.Code != status || strings.Contains(w.Body.String(), password) {
			t.Errorf("%s: the status is %d: %s", code, w.Code, w.Body)
		}
	}
	if log := f.log.String(); strings.Contains(log, password) {
		t.Errorf("the log has the passphrase: %s", log)
	}
}
