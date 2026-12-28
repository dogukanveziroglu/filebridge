//go:build linux

package acceptance

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func init() { testcloud.ReservePort() }

// step sends a request about a draft, and waits until the provider has answered.
func (e *engine) step(method, path string, body any) wire.Draft {
	e.t.Helper()
	var d wire.Draft
	if err := e.do(method, path, body, &d); err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	return e.draftUntil(d.ID, func(d wire.Draft) bool { return d.State != wire.DraftWorking })
}

// draftUntil waits until a draft is as the caller wants it.
func (e *engine) draftUntil(id string, is func(wire.Draft) bool) wire.Draft {
	e.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var d wire.Draft
		if err := e.do(http.MethodGet, "/v1/drafts/"+id, nil, &d); err != nil {
			e.t.Fatal(err)
		}
		if is(d) {
			return d
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("still waiting: %+v", d)
		}
	}
}

// A sign-in at OneDrive from the first request to the first listing, one that has ended, and a new one with the same id, for
// which a copy waits. The service is a fake one. Only on Linux does the program take its certificate from the environment.
func TestSignIn(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := testcloud.Start(t)
	e := start(t, cloud.Env()...)

	d := e.step(http.MethodPost, "/v1/drafts", wire.NewDraft{Label: "Work", Type: "onedrive"})
	if d.State != wire.DraftSignIn || d.SignIn.Host != "login.microsoftonline.com" {
		t.Fatalf("%+v", d)
	}
	path := "/v1/drafts/" + d.ID
	last, err := cloud.VisitElsewhere(d.SignIn.URL)
	if err != nil {
		t.Fatal(err)
	}
	err = e.do(http.MethodPost, path+"/address", wire.DraftAddress{Step: d.Step, Address: d.SignIn.URL}, nil)
	wantCode(t, err, wire.CodeBadRequest) // it goes on waiting
	d = e.step(http.MethodPost, path+"/address", wire.DraftAddress{Step: d.Step, Address: last})
	for _, answer := range []string{"onedrive", "drive1"} {
		if d.State != wire.DraftQuestion {
			t.Fatalf("%+v", d)
		}
		d = e.step(http.MethodPost, path+"/answer", wire.DraftAnswer{Step: d.Step, Answer: answer})
	}
	if d.State != wire.DraftDone || d.Connection == nil {
		t.Fatalf("%+v", d)
	}
	id := *d.Connection
	first := func() error {
		t.Helper()
		l, err := e.list(id, "")
		if err == nil && (len(l.Entries) != 1 || l.Entries[0].Name != "hello.txt") {
			t.Errorf("the listing is %+v", l)
		}
		return err
	}
	if err := first(); err != nil {
		t.Fatal(err)
	}

	// The user withdraws the sign-in at the service.
	cloud.Withdraw()
	wantCode(t, first(), wire.CodeRemoteAuthFailed)
	target := t.TempDir()
	copied := e.copy("", wire.Location{Connection: e.add("local", target, nil)}, wire.Location{Connection: id, Path: "hello.txt"})
	if waits := e.await(copied, "waiting", isWaiting); waits.Reason == nil || waits.Reason.Code != wire.CodeRemoteAuthFailed || waits.Reason.Retryable {
		t.Fatalf("the reason is %+v", waits.Reason)
	}
	d = e.step(http.MethodPost, "/v1/drafts", wire.NewDraft{Connection: id})
	if status, page, err := cloud.Visit(d.SignIn.URL); err != nil || status != http.StatusOK || !strings.Contains(page, "close this page") {
		t.Fatalf("the browser ends with %d %s, %v", status, page, err)
	}
	e.draftUntil(d.ID, func(d wire.Draft) bool { return d.State == wire.DraftDone })
	e.complete(copied) // by itself
	if content, err := os.ReadFile(filepath.Join(target, "hello.txt")); err != nil || string(content) != "hello" {
		t.Errorf("the copy is %q, %v", content, err)
	}
	if err := first(); err != nil {
		t.Errorf("after the new sign-in: %v", err)
	}

	// It is saved, and the engine stops while another one waits for the browser.
	d = e.step(http.MethodPost, "/v1/drafts", wire.NewDraft{Label: "Other", Type: "dropbox"})
	if d.State != wire.DraftSignIn {
		t.Fatalf("%+v", d)
	}
	e.stop(os.Interrupt)
	e.launch()
	if err := first(); err != nil {
		t.Errorf("after a restart: %v", err)
	}
	wantCode(t, e.do(http.MethodGet, "/v1/drafts/"+d.ID, nil, nil), wire.CodeNotFound)
}
