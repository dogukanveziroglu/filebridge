//go:build unix

package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// clientOf talks to a whole core through the API, and keeps every answer.
type clientOf struct {
	t       *testing.T
	core    *realCore
	handler http.Handler
	log     *syncLog
	answers strings.Builder
}

func newClientOf(t *testing.T) *clientOf {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "disabled:")
	c := &clientOf{t: t, log: &syncLog{}}
	c.starts(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: store.NewMemory()}, t.TempDir())
	t.Cleanup(func() {
		if err := c.core.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

// starts starts an engine with what another one can have left in these folders and the store.
func (c *clientOf) starts(config rcl.Config, state string) {
	c.t.Helper()
	redactor := redact.New()
	logger := slog.New(redactor.Handler(slog.NewTextHandler(c.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	config.Redactor, config.Logger = redactor, logger
	started, err := startCore(config, "", state, "", func() []string { return nil })
	if err != nil {
		c.t.Fatal(err)
	}
	c.core = started.(*realCore)
	c.handler = api.New(api.Config{
		Edits:   c.core.Edits(),
		Backend: &backend{core: c.core}, Transfers: c.core.Transfers(), Volumes: c.core.Volumes(), Changes: c.core.Changes(), Services: c.core.Services(), Walks: c.core.Walks(), Drops: c.core.Drops(), Contents: c.core.Contents(), Speeds: c.core.Speeds(), Pauses: c.core.Pauses(), Notices: c.core.Notices(), Contacts: c.core.Contacts(), Shown: c.core.LastShown(), Jobs: c.core.Jobs(),
		Credentials: []api.Credentials{{Client: "owner", TokenHash: sha256.Sum256([]byte("token")), ProofKey: []byte("key")}},
		Address:     "127.0.0.1:1", Logger: logger, Redactor: redactor, Screens: http.NotFoundHandler(),
	})
}

// ask sends a request and returns the code of the error, or "". Only one answer is not kept: the one that may have a password.
func (c *clientOf) ask(method, path string, body, answer any, hasPassword bool) wire.Code {
	c.t.Helper()
	var sent io.Reader
	if body != nil {
		text, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		sent = bytes.NewReader(text)
	}
	r, w := httptest.NewRequest(method, path, sent), httptest.NewRecorder()
	r.Host = "127.0.0.1:1"
	r.Header.Set("Authorization", "Bearer token")
	r.Header.Set("Content-Type", "application/json")
	c.handler.ServeHTTP(w, r)
	if !hasPassword || w.Code >= 400 {
		c.answers.WriteString(w.Body.String() + "\n")
	}
	if w.Code >= 400 {
		var failed wire.ErrorBody
		if err := json.Unmarshal(w.Body.Bytes(), &failed); err != nil {
			c.t.Fatal(err)
		}
		return failed.Error.Code
	}
	if answer != nil {
		if err := json.Unmarshal(w.Body.Bytes(), answer); err != nil {
			c.t.Fatal(err)
		}
	}
	return ""
}

func (c *clientOf) wants(what string, got, want wire.Code) {
	c.t.Helper()
	if got != want {
		c.t.Errorf("%s: got %q, want %q; the last answers:\n%s", what, got, want, c.answers.String()[max(0, c.answers.Len()-600):])
	}
}

// put writes a file into an encrypted folder, as a copy does it.
func (c *clientOf) put(id, path, content string) {
	c.t.Helper()
	p, err := c.core.files.Below(c.t.Context(), wire.Location{Connection: id, Path: path}, wire.File)
	if err != nil {
		c.t.Fatal(err)
	}
	seal, err := p.NewSeal(nil)
	if err != nil {
		c.t.Fatal(err)
	}
	sealed, err := io.ReadAll(seal(strings.NewReader(content)))
	if err := errors.Join(err, os.MkdirAll(filepath.Dir("/"+p.Path), 0o700), os.WriteFile("/"+p.Path, sealed, 0o600)); err != nil {
		c.t.Fatal(err)
	}
}

// Somebody makes an encrypted folder, loses the connection, opens the folder again with a mistake in the password, and corrects it. Whatever
// the engine says and logs meanwhile, only two answers have a password in them.
func TestLifeOfAnEncryptedFolder(t *testing.T) {
	c, folder := newClientOf(t), filepath.Join(t.TempDir(), "vault")
	on := []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}}
	n := wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, BuildsOn: on}
	c.wants("no folder", c.ask("POST", "/v1/connections", n, nil, true), wire.CodePathNotFound)
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	var made wire.Created
	if c.wants("a new one", c.ask("POST", "/v1/connections", n, &made, true), ""); made.Recovery == nil {
		t.Fatalf("got %+v", made)
	}
	at := "/v1/connections/" + made.ID
	c.wants("a second one there", c.ask("POST", "/v1/connections", n, nil, true), wire.CodeExists)
	var check wire.Check
	if c.wants("a check", c.ask("POST", at+"/check", nil, &check, false), ""); check.Encryption != wire.LookEmpty {
		t.Errorf("a new folder is %q", check.Encryption)
	}
	c.put(made.ID, "docs/letter.txt", strings.Repeat("Dear reader. ", 10))
	var list wire.Listing
	if c.wants("a list", c.ask("GET", at+"/files?path=docs", nil, &list, false), ""); len(list.Entries) != 1 || list.Entries[0].Path != "docs/letter.txt" {
		t.Errorf("got %+v", list)
	}
	var view wire.Connection
	c.wants("a view", c.ask("GET", at, nil, &view, false), "")
	c.wants("another password", c.ask("PATCH", at, wire.ConnectionChange{Options: map[string]string{"password": "that nobody has"}, Where: view.Where}, nil, false), wire.CodeOptionDenied)
	var again wire.Recovery
	if c.wants("the password again", c.ask("POST", at+"/recovery", nil, &again, true), ""); !reflect.DeepEqual(again, *made.Recovery) {
		t.Error("the recovery information changed")
	}
	c.wants("it goes", c.ask("DELETE", at, nil, nil, false), "")

	// Without a password, the look says only that there is something.
	password, look := made.Recovery.Password, wire.NewLook{Connection: wire.LocalID, Path: on[0].Path}
	for typed, want := range map[string]wire.LookState{"": wire.LookEncrypted, password + "x": wire.LookWrong, password: wire.LookFits} {
		var found wire.Look
		look.Password = typed
		if c.wants("a look", c.ask("POST", "/v1/encryption/look", look, &found, false), ""); found.State != want {
			t.Errorf("a look with %d characters: got %+v, want %s", len(typed), found, want)
		}
		if want == wire.LookFits && (len(found.Names) == 0 || found.Names[0].Shown != "docs") {
			t.Errorf("the names are %+v", found.Names)
		}
	}
	n.MakePassword, n.Options = false, map[string]string{"password": password + "x"}
	c.wants("the wrong password", c.ask("POST", "/v1/connections", n, nil, true), wire.CodeWrongPassword)
	n.Options["password"] = password
	c.wants("the right one", c.ask("POST", "/v1/connections", n, &made, true), "")

	// A connection that has come with a wrong password, as with an import.
	hidden, err := c.core.runtime.Obscure("crypt", map[string]string{"password": password + "y"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.core.AddAll([]store.Connection{{ID: "c_imported", Label: "Imported", Type: "crypt", Options: hidden, BuildsOn: on}}, nil); err != nil {
		t.Fatal(err)
	}
	at = "/v1/connections/c_imported"
	c.wants("a list with a wrong password", c.ask("GET", at+"/files?path=", nil, nil, false), wire.CodeWrongPassword)
	c.wants("a check with a wrong password", c.ask("POST", at+"/check", nil, nil, false), wire.CodeWrongPassword)
	c.wants("a view", c.ask("GET", at, nil, &view, false), "")
	change := wire.ConnectionChange{Options: map[string]string{"password": password + "z"}, Where: view.Where}
	c.wants("another wrong one", c.ask("PATCH", at, change, nil, false), wire.CodeWrongPassword)
	change.Options["password"] = password
	c.wants("the right one", c.ask("PATCH", at, change, nil, false), "")
	if c.wants("a list", c.ask("GET", at+"/files?path=docs", nil, &list, false), ""); len(list.Entries) != 1 {
		t.Errorf("got %+v", list)
	}
	if c.wants("a check", c.ask("POST", at+"/check", nil, &check, false), ""); check.Encryption != wire.LookFits {
		t.Errorf("it is %q", check.Encryption)
	}
	change.Options["password"] = password + "z"
	c.wants("a wrong one again", c.ask("PATCH", at, change, nil, false), wire.CodeOptionDenied) // the right one stays from now on

	saved, err := c.core.files.own.store.Connections()
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{password, hidden["password"]}
	for _, one := range saved {
		if one.Type == "crypt" {
			secrets = append(secrets, one.Options["password"])
		}
	}
	for what, text := range map[string]string{"an answer": c.answers.String(), "the log": c.log.String()} {
		if i := slices.IndexFunc(secrets, func(secret string) bool { return strings.Contains(text, secret) }); i >= 0 {
			t.Errorf("%s has secret %d", what, i)
		}
	}
	if !strings.Contains(c.log.String(), "level=DEBUG") {
		t.Error("the test does not look at the debug log")
	}
}

// What rclone keeps in several places can be read, and nobody can change anything through it.
func TestUnionThatSomebodyAdds(t *testing.T) {
	c, folder := newClientOf(t), t.TempDir()
	var on []wire.Reference
	for _, name := range []string{"one", "two:ro"} {
		file := filepath.Join(folder, name, "docs", name[:3]+".txt")
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(name), 0o600)); err != nil {
			t.Fatal(err)
		}
		on = append(on, wire.Reference{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.Join(folder, name), "/")})
	}
	var made wire.Created
	c.wants("a union", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Both", Type: "union", BuildsOn: on}, &made, false), "")
	var list wire.Listing
	at := "/v1/connections/" + made.ID
	c.wants("a list", c.ask("GET", at+"/files?path=docs", nil, &list, false), "")
	var names []string
	for _, e := range list.Entries {
		names = append(names, e.Path)
	}
	if !slices.Equal(names, []string{"docs/one.txt", "docs/two.txt"}) || !list.Complete {
		t.Errorf("got %q in %+v", names, list)
	}
	in, here := wire.Location{Connection: made.ID, Path: "docs"}, wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}
	inside := wire.Location{Connection: made.ID, Path: "docs/one.txt"}
	c.wants("a new folder", c.ask("POST", at+"/folders", wire.NewFolder{Path: "docs/new"}, nil, false), wire.CodeCannotWrite)
	for what, n := range map[string]wire.NewTransfer{
		"a copy into it":   {Operation: wire.OperationCopy, Sources: wire.Sources(here), Target: &in, OnConflict: wire.KeepBoth},
		"a move out of it": {Operation: wire.OperationMove, Sources: wire.Sources(inside), Target: &here, OnConflict: wire.KeepBoth},
		"a delete":         {Operation: wire.OperationDelete, Sources: wire.Sources(inside)},
	} {
		c.wants(what, c.ask("POST", "/v1/transfers", n, nil, false), wire.CodeCannotWrite)
	}
}

// An rclone.conf has brought an old password for an encrypted folder that a union uses. A copy out of the union waits and says why, and so does
// a volume. The right password lets both go on, and so does the right folder in the place of the wrong one, once a check of the encrypted folder
// works: that is the connection which the reason names.
func TestUnionOverAWrongPassword(t *testing.T) {
	for _, isFolder := range []bool{false, true} {
		t.Run(fmt.Sprintf("folder %v", isFolder), func(t *testing.T) { unionOverAWrongPassword(t, isFolder) })
	}
}

func unionOverAWrongPassword(t *testing.T, isFolder bool) {
	c, folder := newClientOf(t), t.TempDir()
	vault, target := filepath.Join(folder, "vault"), filepath.Join(folder, "target")
	for _, name := range []string{"vault", "other", "empty", "target"} {
		if err := os.Mkdir(filepath.Join(folder, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	on := func(name string) []wire.Reference {
		return []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.Join(folder, name), "/")}}
	}
	const password, old = "the right password", "the old password"
	for name, password := range map[string]string{"vault": password, "other": old} {
		var made wire.Created
		c.wants("an encrypted folder", c.ask("POST", "/v1/connections", wire.NewConnection{Label: name, Type: "crypt", Options: map[string]string{"password": password}, BuildsOn: on(name)}, &made, true), "")
		for _, name := range []string{"a", "b", "c"} {
			c.put(made.ID, "docs/"+name, name)
		}
		c.wants("it goes", c.ask("DELETE", "/v1/connections/"+made.ID, nil, nil, false), "")
	}
	hidden, err := c.core.runtime.Obscure("crypt", map[string]string{"password": old})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.core.AddAll([]store.Connection{
		{ID: "c_imported", Label: "Imported", Type: "crypt", Options: hidden, BuildsOn: on("vault")},
		{ID: "c_union", Label: "Both", Type: "union", BuildsOn: append(on("empty"), wire.Reference{Connection: "c_imported"})},
	}, nil); err != nil {
		t.Fatal(err)
	}

	var tr wire.Transfer
	to := on("target")[0]
	c.wants("a copy", c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationCopy, Sources: wire.Sources(wire.Location{Connection: "c_union", Path: "docs"}),
		Target: &wire.Location{Connection: to.Connection, Path: to.Path}, OnConflict: wire.KeepBoth}, &tr, false), "")
	until := func(state wire.TransferState) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); tr.State != state; time.Sleep(10 * time.Millisecond) {
			if c.wants("the transfer", c.ask("GET", "/v1/transfers/"+tr.ID, nil, &tr, false), ""); time.Now().After(deadline) {
				t.Fatalf("it is never %s: %+v, %+v", state, tr, tr.Reason)
			}
		}
	}
	isAbout := func(what string, reason *wire.ErrorPayload) {
		t.Helper()
		if reason == nil || reason.Code != wire.CodeWrongPassword || reason.Details == nil || reason.Details.Connection != "c_imported" {
			t.Errorf("%s: the reason is %+v", what, reason)
		}
	}
	until(wire.TransferWaiting)
	isAbout("the copy", tr.Reason)
	isAbout("a volume", c.core.queue.Shut(wire.Location{Connection: "c_union", Path: "docs"}))
	c.wants("a check", c.ask("POST", "/v1/connections/c_union/check", nil, nil, false), wire.CodeWrongPassword)

	at := "/v1/connections/c_imported"
	if isFolder {
		if err := errors.Join(os.Rename(vault, filepath.Join(folder, "wrong")), os.Rename(filepath.Join(folder, "other"), vault)); err != nil {
			t.Fatal(err)
		}
		c.wants("a check with the right folder", c.ask("POST", at+"/check", nil, nil, false), "")
	} else {
		var view wire.Connection
		c.wants("a view", c.ask("GET", at, nil, &view, false), "")
		c.wants("the right password", c.ask("PATCH", at, wire.ConnectionChange{Options: map[string]string{"password": password}, Where: view.Where}, nil, false), "")
	}
	if until(wire.TransferFinished); tr.Files.Done != 3 {
		t.Errorf("got %+v", tr.Files)
	}
	if got, err := os.ReadFile(filepath.Join(target, "docs", "b")); err != nil || string(got) != "b" {
		t.Errorf("the copy has %q, %v", got, err)
	}
}
