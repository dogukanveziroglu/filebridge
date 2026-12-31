//go:build unix

package acceptance

import (
	"net/http"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Whoever looks at the connections sees which servers answer, without a check: from any work with them.
func TestContactOfTheLastUse(t *testing.T) {
	t.Parallel()
	server := startDiskServer(t, t.TempDir(), "")
	put(t, server.root, map[string]string{"a.txt": "one"})
	e := start(t)
	id := e.addTrustedWith(server.options())
	other := e.add("webdav", "", map[string]string{"url": "https://storage.example.com"})
	contact := func(id string) wire.Contact {
		t.Helper()
		var all []wire.Connection
		if err := e.do(http.MethodGet, "/v1/connections", nil, &all); err != nil {
			t.Fatal(err)
		}
		for _, c := range all {
			if c.ID == id {
				return c.Contact
			}
		}
		t.Fatalf("no connection %s", id)
		return wire.Contact{}
	}
	is := func(when string, answered bool, code wire.Code) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			now, got := contact(id), wire.Code("")
			if now.Failure != nil {
				got = now.Failure.Code
			}
			if (now.AnsweredAt != nil) == answered && got == code {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: got %+v", when, now)
			}
		}
	}
	is("before anybody has said yes to its key", false, wire.CodeTrustRequired)
	if _, err := e.list(id, ""); err != nil {
		t.Fatal(err)
	}
	is("after a list", true, "")
	if c := contact(other); c.AnsweredAt != nil || c.Failure != nil {
		t.Errorf("one that nobody has used: %+v", c)
	}
	server.setAway(true)
	if _, err := e.list(id, ""); err == nil {
		t.Error("a server that is away has a list")
	}
	is("while it is away", true, wire.CodeRemoteUnreachable)

	// A transfer that waits for it finds out first that it is back.
	copied := e.copy("", wire.Location{Connection: wire.LocalID, Path: t.TempDir()[1:]}, wire.Location{Connection: id, Path: "a.txt"})
	server.setAway(false)
	e.complete(copied)
	is("after a transfer", true, "")

	password := "another one"
	if err := e.do(http.MethodPatch, "/v1/connections/"+id, map[string]any{"options": map[string]string{"pass": password}, "where": e.connection(id).Where}, nil); err != nil {
		t.Fatal(err)
	}
	is("with another password, nothing is known", false, "")
	if _, err := e.list(id, ""); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
		t.Errorf("a wrong password: %v", err)
	}
	is("a refusal", false, wire.CodeRemoteAuthFailed)
}
