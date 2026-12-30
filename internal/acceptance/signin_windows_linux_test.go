package acceptance

import (
	"net/http"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Two windows sign in to one connection at the same time, the second one with another client id. What the last one has brought
// counts as a whole, or the service would refuse its token at the next renewal.
func TestSignInInTwoWindows(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := testcloud.Start(t)
	e := start(t, cloud.Env()...)
	begin := func(n wire.NewDraft) wire.Draft {
		t.Helper()
		d := e.step(http.MethodPost, "/v1/drafts", n)
		if d.State != wire.DraftSignIn {
			t.Fatalf("%+v", d)
		}
		return d
	}
	end := func(d wire.Draft) string {
		t.Helper()
		if status, page, err := cloud.Visit(d.SignIn.URL); err != nil || status != http.StatusOK {
			t.Fatalf("the browser ends with %d %s, %v", status, page, err)
		}
		d = e.draftUntil(d.ID, func(d wire.Draft) bool { return d.State != wire.DraftWorking && d.State != wire.DraftSignIn })
		if d.State != wire.DraftDone {
			t.Fatalf("%+v, %+v", d, d.Error)
		}
		return *d.Connection
	}
	uses := func(id string) (clientID string, hasSecret bool) {
		t.Helper()
		var c wire.Connection
		if err := e.do(http.MethodGet, "/v1/connections/"+id, nil, &c); err != nil {
			t.Fatal(err)
		}
		return c.Options["client_id"].Value, c.Options["client_secret"].Set
	}

	id := end(begin(wire.NewDraft{Label: "Work", Type: "dropbox", Options: map[string]string{"client_id": "first"}}))
	first := begin(wire.NewDraft{Connection: id})
	second := begin(wire.NewDraft{Connection: id, Options: map[string]string{"client_id": "second", "client_secret": "a secret"}, Where: e.connection(id).Where})
	end(second)
	if client, hasSecret := uses(id); client != "second" || !hasSecret {
		t.Errorf("after the second one: %s, with a secret: %t", client, hasSecret)
	}
	end(first)
	if client, hasSecret := uses(id); client != "first" || hasSecret {
		t.Errorf("after the first one: %s, with a secret: %t", client, hasSecret)
	}
}
