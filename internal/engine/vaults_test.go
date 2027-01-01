//go:build unix

package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/net/webdav"
)

// theirVault writes the vault that the program of Cryptomator has made into a folder, and returns what is in it, see testvault.Tree.Plain.
func theirVault(t *testing.T, folder string) map[string]string {
	t.Helper()
	tr, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.WriteDisk(folder); err != nil {
		t.Fatal(err)
	}
	plain, err := tr.Plain(testvault.TheirPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

// diskState is everything in a folder that a change would change, also a time.
func diskState(t *testing.T, folder string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		all[path] = fmt.Sprint(info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// vaultServer is a server with the vault in backup/vault, of which everything is written down that it is asked.
type vaultServer struct {
	folder string
	mu     sync.Mutex
	asked  []string
}

func (s *vaultServer) add(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, what)
}

func (s *vaultServer) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// connect adds the connection to such a server and returns its id.
func (s *vaultServer) connect(t *testing.T, c *clientOf, typ string) string {
	t.Helper()
	n := wire.NewConnection{Label: "NAS", Type: typ, Options: map[string]string{}}
	switch typ {
	case "webdav":
		files := &webdav.Handler{FileSystem: webdav.Dir(s.folder), LockSystem: webdav.NewMemLS()}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.add(r.Method + " " + r.URL.Path)
			files.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		n.Options = map[string]string{"url": server.URL, "vendor": "other"}
	case "sftp":
		server := testssh.Start(t, testssh.Config{Dir: s.folder})
		n.Options = map[string]string{}
		for name, value := range server.Options() {
			n.Options[name] = value
		}
	case "local":
		n.Root = s.folder
	}
	var made wire.Created
	c.wants("the server", c.ask("POST", "/v1/connections", n, &made, true), "")
	at := "/v1/connections/" + made.ID
	if typ == "sftp" {
		var failed wire.ErrorBody
		if code := c.askFor("POST", at+"/check", nil, nil, &failed); code == wire.CodeTrustRequired {
			c.wants("its key", c.ask("POST", "/v1/trust/"+failed.Error.Details.Challenge.ID, map[string]string{"decision": "accept"}, nil, false), "")
		}
	}
	c.wants("a check", c.ask("POST", at+"/check", nil, nil, false), "")
	return made.ID
}

// askFor is ask with the whole error.
func (c *clientOf) askFor(method, path string, body, answer any, failed *wire.ErrorBody) wire.Code {
	c.t.Helper()
	before := c.answers.Len()
	code := c.ask(method, path, body, answer, false)
	if code != "" {
		text := c.answers.String()[before:]
		if err := json.Unmarshal([]byte(text), failed); err != nil {
			c.t.Fatal(err)
		}
	}
	return code
}

func (c *clientOf) finished(what string, n wire.NewTransfer) wire.Transfer {
	c.t.Helper()
	var made wire.Transfer
	c.wants(what, c.ask("POST", "/v1/transfers", n, &made, false), "")
	for deadline := time.Now().Add(30 * time.Second); made.State != wire.TransferFinished; time.Sleep(10 * time.Millisecond) {
		if c.ask("GET", "/v1/transfers/"+made.ID, nil, &made, false); time.Now().After(deadline) || made.State == wire.TransferCancelled {
			c.t.Fatalf("%s: %+v, %+v", what, made, made.Reason)
		}
	}
	return made
}

// TestVaultOverServers opens the vault of their program over a disk, SFTP and WebDAV, and does everything with it that changes nothing. What comes out is
// what their program has put in, nothing at the server is another one afterwards, and WebDAV has got no request that could change something.
func TestVaultOverServers(t *testing.T) {
	for _, typ := range []string{"local", "sftp", "webdav"} {
		t.Run(typ, func(t *testing.T) { vaultOver(t, typ) })
	}
}

func vaultOver(t *testing.T, typ string) {
	c, s := newClientOf(t), &vaultServer{folder: t.TempDir()}
	want := theirVault(t, filepath.Join(s.folder, "backup", "vault"))
	if err := os.MkdirAll(filepath.Join(s.folder, "elsewhere"), 0o755); err != nil {
		t.Fatal(err)
	}
	nas := s.connect(t, c, typ)
	vault := filepath.Join(s.folder, "backup")
	before := diskState(t, vault)

	var look wire.Look
	if c.wants("a look", c.ask("POST", "/v1/encryption/look", wire.NewLook{Connection: nas, Path: "backup/vault"}, &look, false), ""); look.State != wire.LookVault || look.Format != 8 {
		t.Errorf("a look finds %+v", look)
	}
	n := wire.NewConnection{Label: "Photos", Type: "cryptomator", BuildsOn: []wire.Reference{{Connection: nas, Path: "backup/vault"}}, Options: map[string]string{"password": "wrong"}}
	c.wants("a wrong passphrase", c.ask("POST", "/v1/connections", n, nil, true), wire.CodeWrongPassword)
	var made wire.Created
	n.Options["password"] = testvault.TheirPassphrase
	if c.wants("the vault", c.ask("POST", "/v1/connections", n, &made, false), ""); made.Vault == nil || made.Vault.Locked || !made.Vault.Remembered || !slices.Equal(made.Servers, []string{nas}) || made.Counts {
		t.Fatalf("got %+v", made)
	}
	at := "/v1/connections/" + made.ID
	c.wants("a check", c.ask("POST", at+"/check", nil, nil, false), "")

	// Everything that can be seen, by lists and one by one.
	got := map[string]string{}
	var list func(path string)
	list = func(path string) {
		var l wire.Listing
		c.wants("the list of "+path, c.ask("GET", at+"/files?path="+url.QueryEscape(path), nil, &l, false), "")
		if !l.Complete || len(l.Warnings) > 0 {
			t.Errorf("the list of %q is %+v", path, l)
		}
		for _, e := range l.Entries {
			got[e.Path] = string(e.Kind)
			if e.Kind == wire.Folder {
				list(e.Path)
				continue
			}
			var info wire.Info
			c.wants("the details of "+e.Path, c.ask("GET", at+"/info?path="+url.QueryEscape(e.Path), nil, &info, false), "")
			if !info.Encrypted || info.Kind != e.Kind || e.Size != nil && *info.Size != *e.Size || len(info.Hashes) > 0 {
				t.Errorf("the details of %q are %+v", e.Path, info)
			}
		}
	}
	list("")
	for path, is := range want {
		if kind, _, _ := strings.Cut(is, " "); got[path] != kind {
			t.Errorf("%q is %q, want %q", path, got[path], kind)
		}
	}
	if len(got) != len(want) {
		t.Errorf("there are %d things, want %d", len(got), len(want))
	}

	// Copies to this computer and beside the vault, with the proof that every copy has.
	here := filepath.Join(t.TempDir(), "copy")
	if err := os.Mkdir(here, 0o755); err != nil {
		t.Fatal(err)
	}
	root := []wire.Source{{Location: wire.Location{Connection: made.ID}, Kind: wire.Folder}}
	for what, target := range map[string]wire.Location{here: {Connection: wire.LocalID, Path: strings.TrimPrefix(here, "/")}, filepath.Join(s.folder, "elsewhere"): {Connection: nas, Path: "elsewhere"}} {
		done := c.finished("a copy to "+what, wire.NewTransfer{Operation: wire.OperationCopy, Sources: root, Target: &target})
		links := 0
		for path, is := range want {
			kind, content, _ := strings.Cut(is, " ")
			copied, err := os.ReadFile(filepath.Join(what, path))
			switch {
			case kind == "link":
				if links++; !os.IsNotExist(err) {
					t.Errorf("the link %q was copied", path)
				}
			case kind == "file" && (err != nil || string(copied) != content):
				t.Errorf("the copy of %q has %d bytes, %v; want %d", path, len(copied), err, len(content))
			}
		}
		if done.Files.Failed+done.Files.Skipped != int64(links) {
			var items wire.TransferItems
			c.ask("GET", "/v1/transfers/"+done.ID+"/items?state=skipped", nil, &items, false)
			t.Errorf("the copy says %+v, %+v", done.Files, items)
		}
	}

	// A search and a sum, and a part of a file from the middle, as a preview asks for it.
	var walk wire.Walk
	c.wants("a search", c.ask("POST", "/v1/walks", wire.NewWalk{At: []wire.Location{{Connection: made.ID}}, Find: &wire.Find{Name: "file"}}, &walk, false), "")
	for deadline := time.Now().Add(20 * time.Second); walk.State != wire.WalkDone && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		c.ask("GET", "/v1/walks/"+walk.ID, nil, &walk, false)
	}
	if len(walk.Hits) == 0 || len(walk.Problems) > 0 {
		t.Errorf("the search has %d hits and the problems %+v", len(walk.Hits), walk.Problems)
	}
	var sum wire.Checksum
	c.wants("a checksum", c.ask("GET", at+"/checksum?path=a+part+and+a+byte", nil, &sum, false), "")
	if len(sum.SHA256) != 64 {
		t.Errorf("the checksum is %+v", sum)
	}
	preview := httptest.NewRecorder()
	r := httptest.NewRequest("GET", at+"/preview?path=one+byte", nil)
	r.Host = "127.0.0.1:1"
	r.Header.Set("Authorization", "Bearer token")
	if c.handler.ServeHTTP(preview, r); preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "x") {
		t.Errorf("the preview is %d %q", preview.Code, preview.Body.String())
	}

	// Whatever changes something past the vault is refused.
	for _, place := range []wire.Location{{Connection: nas, Path: "backup/vault"}, {Connection: nas, Path: "backup/vault/d"}} {
		in := "/v1/connections/" + place.Connection
		target := place
		file := []wire.Source{{Location: wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.Join(here, "empty"), "/")}, Kind: wire.File}}
		inside := []wire.Source{{Location: wire.Location{Connection: place.Connection, Path: place.Path + "/x"}, Kind: wire.File}}
		for what, code := range map[string]wire.Code{
			"a folder":         c.ask("POST", in+"/folders", wire.NewFolder{Path: place.Path + "/new"}, nil, false),
			"a file":           c.ask("POST", in+"/files", wire.NewFile{Path: place.Path + "/new.txt"}, nil, false),
			"a copy into it":   c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationCopy, Sources: file, Target: &target, Unencrypted: true}, nil, false),
			"a move into it":   c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Sources: file, Target: &target, Unencrypted: true}, nil, false),
			"a move out of it": c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Sources: inside, Target: &wire.Location{Connection: nas, Path: "elsewhere"}}, nil, false),
			"a delete":         c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationDelete, Sources: inside}, nil, false),
		} {
			if code != wire.CodeCannotWrite {
				t.Errorf("%s in %+v: %q", what, place, code)
			}
		}
	}
	c.wants("the vault itself goes", c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{{Location: wire.Location{Connection: nas, Path: "backup"}, Kind: wire.Folder}}}, nil, false), wire.CodeInUse)

	if after := diskState(t, vault); !maps.Equal(before, after) {
		t.Errorf("the vault has changed:\n%v\n%v", before, after)
	}
	changes := regexp.MustCompile(`^(OPTIONS|PROPFIND|GET|HEAD) |^[A-Z]+ /elsewhere`)
	for _, asked := range s.all() {
		if !changes.MatchString(asked) {
			t.Errorf("the server was asked for %q", asked)
		}
		if i := slices.IndexFunc(slices.Collect(maps.Keys(want)), func(path string) bool {
			return len(path) > 6 && strings.Contains(asked, path) && !strings.Contains(asked, "elsewhere")
		}); i >= 0 {
			t.Errorf("a plain name has got to the server: %q", asked)
		}
	}
	t.Logf("%d requests", len(s.all()))
	c.keepsSecrets(testvault.TheirPassphrase)
}

// keepsSecrets looks for a passphrase in everything that the engine has said, logged and written down.
func (c *clientOf) keepsSecrets(passphrase string) {
	c.t.Helper()
	saved, err := c.core.files.own.store.Connections()
	if err != nil {
		c.t.Fatal(err)
	}
	secrets := []string{passphrase}
	for _, one := range saved {
		if one.Options["password"] != "" && one.Type == "cryptomator" {
			secrets = append(secrets, one.Options["password"])
		}
		if len(one.Vault.Key) > 0 {
			secrets = append(secrets, string(one.Vault.Key))
		}
	}
	for what, text := range map[string]string{"an answer": c.answers.String(), "the log": c.log.text.String()} {
		if i := slices.IndexFunc(secrets, func(secret string) bool { return strings.Contains(text, secret) }); i >= 0 {
			c.t.Errorf("%s has secret %d", what, i)
		}
	}
}

// TestLockedVault locks a vault, and what has begun waits for the passphrase and goes on then.
func TestLockedVault(t *testing.T) {
	c, folder := newClientOf(t), t.TempDir()
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := v.Put(fmt.Sprintf("docs/%d.txt", i), strings.Repeat("text ", 1000)); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.WriteDisk(filepath.Join(folder, "vault")); err != nil {
		t.Fatal(err)
	}
	var made wire.Created
	n := wire.NewConnection{Label: "Photos", Type: "cryptomator", Remember: new(false), Options: map[string]string{"password": "open sesame"},
		BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/") + "/vault"}}}
	if c.wants("the vault", c.ask("POST", "/v1/connections", n, &made, false), ""); made.Vault == nil || made.Vault.Remembered || made.Vault.Locked {
		t.Fatalf("got %+v", made.Vault)
	}
	at := "/v1/connections/" + made.ID
	var alias wire.Created
	c.wants("an alias", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Docs", Type: "alias", BuildsOn: []wire.Reference{{Connection: made.ID, Path: "docs"}}}, &alias, false), "")
	c.wants("rclone below", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "x", Type: "chunker", BuildsOn: []wire.Reference{{Connection: alias.ID, Path: ""}}}, nil, false), wire.CodeOptionInvalid)
	var view wire.Connection
	if c.wants("a lock", c.ask("POST", at+"/lock", wire.Lock{}, &view, false), ""); !view.Vault.Locked {
		t.Errorf("got %+v", view.Vault)
	}
	if slices.Contains(view.Can, wire.CanVaultWrite) {
		t.Fatal("offered writes to a locked vault")
	}
	c.wants("a list", c.ask("GET", at+"/files?path=", nil, nil, false), wire.CodeLocked)
	var failed wire.ErrorBody
	if code := c.askFor("GET", "/v1/connections/"+alias.ID+"/files?path=", nil, nil, &failed); code != wire.CodeLocked || failed.Error.Details == nil || failed.Error.Details.Connection != made.ID {
		t.Errorf("through the alias: %q, %+v", code, failed.Error)
	}
	here := t.TempDir()
	copied := func(connection, path string) wire.Transfer {
		var one wire.Transfer
		c.wants("a copy", c.ask("POST", "/v1/transfers", wire.NewTransfer{Operation: wire.OperationCopy, Sources: []wire.Source{{Location: wire.Location{Connection: connection, Path: path}, Kind: wire.Folder}},
			Target: &wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(here, "/")}}, &one, false), "")
		return one
	}
	first, second := copied(made.ID, "docs"), copied(alias.ID, "")
	waits := func(id string) (one wire.Transfer) {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if c.ask("GET", "/v1/transfers/"+id, nil, &one, false); one.State == wire.TransferWaiting && one.Reason != nil {
				return one
			}
		}
		t.Fatalf("it does not wait: %+v", one)
		return one
	}
	for _, id := range []string{first.ID, second.ID} {
		if one := waits(id); one.Reason.Code != wire.CodeLocked {
			t.Errorf("it waits for %+v", one.Reason)
		}
	}
	c.wants("a wrong passphrase", c.ask("POST", at+"/unlock", wire.Unlock{Password: "wrong"}, nil, false), wire.CodeWrongPassword)
	if c.wants("an unlock", c.ask("POST", at+"/unlock", wire.Unlock{Password: "open sesame", Remember: true}, &view, false), ""); view.Vault.Locked || !view.Vault.Remembered {
		t.Errorf("got %+v", view.Vault)
	}
	for _, id := range []string{first.ID, second.ID} {
		var one wire.Transfer
		for deadline := time.Now().Add(20 * time.Second); one.State != wire.TransferFinished; time.Sleep(10 * time.Millisecond) {
			if c.ask("GET", "/v1/transfers/"+id, nil, &one, false); time.Now().After(deadline) {
				t.Fatalf("it does not go on: %+v, %+v", one, one.Reason)
			}
		}
		if one.Files.Failed > 0 {
			t.Errorf("after the unlock: %+v", one)
		}
	}
	for _, name := range []string{"docs/3.txt", "3.txt"} {
		if content, err := os.ReadFile(filepath.Join(here, name)); err != nil || !bytes.HasPrefix(content, []byte("text ")) || len(content) != 5000 {
			t.Errorf("%s has %d bytes, %v", name, len(content), err)
		}
	}
	c.keepsSecrets("open sesame")
}
