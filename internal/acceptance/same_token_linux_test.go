package acceptance

import (
	"net/http"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Some services give the same token at every sign-in. The new sign-in counts all the same, and a copy that waits for it goes on.
func TestSameTokenAgain(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := testcloud.Start(t)
	cloud.Change(func(b *testcloud.Behaviour) { b.SameToken = true })
	e := start(t, cloud.Env()...)
	signIn := func(d wire.Draft) {
		t.Helper()
		if d.State != wire.DraftSignIn {
			t.Fatalf("%+v", d)
		}
		if status, page, err := cloud.Visit(d.SignIn.URL); err != nil || status != http.StatusOK {
			t.Fatalf("the browser ends with %d %s, %v", status, page, err)
		}
	}

	d := e.step(http.MethodPost, "/v1/drafts", wire.NewDraft{Label: "Work", Type: "onedrive"})
	signIn(d)
	for _, answer := range []string{"onedrive", "drive1"} {
		d = e.draftUntil(d.ID, func(d wire.Draft) bool { return d.State == wire.DraftQuestion })
		d = e.step(http.MethodPost, "/v1/drafts/"+d.ID+"/answer", wire.DraftAnswer{Step: d.Step, Answer: answer})
	}
	if d.State != wire.DraftDone {
		t.Fatalf("%+v", d)
	}
	id := *d.Connection

	cloud.Withdraw()
	copied := e.copy("", wire.Location{Connection: e.add("local", t.TempDir(), nil)}, wire.Location{Connection: id, Path: "hello.txt"})
	if waits := e.await(copied, "waiting", isWaiting); waits.Reason == nil || waits.Reason.Code != wire.CodeRemoteAuthFailed {
		t.Fatalf("the reason is %+v", waits.Reason)
	}
	d = e.step(http.MethodPost, "/v1/drafts", wire.NewDraft{Connection: id})
	signIn(d)
	if d = e.draftUntil(d.ID, func(d wire.Draft) bool { return d.State == wire.DraftDone || d.State == wire.DraftFailed }); d.Error != nil {
		t.Fatalf("the new sign-in: %+v", d.Error)
	}
	e.complete(copied)
}
