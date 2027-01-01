//go:build unix

package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// inTree is every file in a folder of this computer, by its path in it.
func inTree(t *testing.T, folder string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		all[strings.TrimPrefix(path, folder+"/")] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func (s *troubled) run(id string, is func(wire.Run) bool) (r wire.Run) {
	s.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if s.wants("the run", s.ask("GET", "/v1/runs/"+id, nil, &r, false), ""); is(r) {
			return r
		}
	}
	s.t.Fatalf("that never comes: %+v, %+v", r, r.Reason)
	return r
}

func isPlanned(r wire.Run) bool { return r.State == wire.RunReady || r.State == wire.RunEnded }

// TestJobWithAVault makes a folder here like one in a vault. What nobody can read there is not taken for deleted, and a run waits for a locked vault.
func TestJobWithAVault(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a/one": "1", "a/two": "22", "b/three": "333", "b/c/four": "4444", "five": "55555"}
	for name, content := range want {
		if err := v.Put("docs/"+name, content); err != nil {
			t.Fatal(err)
		}
	}
	b, err := v.Folder("docs/b")
	if err != nil {
		t.Fatal(err)
	}
	of, err := b.Path()
	if err != nil {
		t.Fatal(err)
	}
	s, here := newTroubled(t, v, "open sesame"), t.TempDir()
	job := wire.NewJob{Name: "Docs", A: wire.Location{Connection: s.id, Path: "docs"}, B: wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(here, "/")}, Mode: wire.ModeMirror}
	var made wire.Job
	s.wants("the job", s.ask("POST", "/v1/jobs", job, &made, false), "")
	compares := func() wire.Run {
		var r wire.Run
		s.wants("a comparison", s.ask("POST", "/v1/jobs/"+made.ID+"/compare", wire.NewRun{}, &r, false), "")
		return r
	}
	starts := func(r wire.Run) {
		t.Helper()
		yes := wire.StartRun{Seen: r.Seen}
		for _, b := range r.Brakes {
			yes.Accept = append(yes.Accept, b.Kind)
		}
		s.wants("the start", s.ask("POST", "/v1/runs/"+r.ID+"/start", yes, nil, false), "")
		if r = s.run(r.ID, func(r wire.Run) bool { return r.State == wire.RunEnded }); r.Steps.Failed > 0 {
			t.Errorf("the run: %+v, %+v", r.Steps, r.Reason)
		}
	}
	starts(s.run(compares().ID, isPlanned))
	if got := inTree(t, here); !maps.Equal(got, want) {
		t.Errorf("after the first run: %v", got)
	}
	if r := s.run(compares().ID, isPlanned); r.Steps.Total != 0 {
		t.Errorf("a second comparison finds %+v, %+v", r.Steps, r.Groups)
	}

	// The server says that the folder with the files of "b" is not there, as if somebody was in the middle of moving it.
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		s.does(func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.Contains(r.URL.Path, of) {
				return false
			}
			w.WriteHeader(status)
			return true
		})
		r := s.run(compares().ID, isPlanned)
		for _, g := range r.Groups {
			if g.Group == "only_there" || g.Group == "gone" {
				t.Errorf("with the answer %d, it deletes: %+v", status, g)
			}
		}
		if r.State == wire.RunReady {
			s.wants("the end", s.ask("POST", "/v1/runs/"+r.ID+"/cancel", nil, nil, false), "")
			s.run(r.ID, func(r wire.Run) bool { return r.State == wire.RunEnded })
		}
	}
	s.does(nil)
	if got := inTree(t, here); !maps.Equal(got, want) {
		t.Errorf("after comparisons with trouble: %v", got)
	}

	s.wants("a lock", s.ask("POST", "/v1/connections/"+s.id+"/lock", wire.Lock{}, nil, false), "")
	r := compares()
	if waiting := s.run(r.ID, func(r wire.Run) bool { return r.Reason != nil || isPlanned(r) }); isPlanned(waiting) || waiting.Reason.Code != wire.CodeLocked {
		t.Errorf("in a locked vault, the comparison is %q, %+v", waiting.State, waiting.Reason)
	}
	s.wants("the unlock", s.ask("POST", "/v1/connections/"+s.id+"/unlock", wire.Unlock{Password: "open sesame"}, nil, false), "")
	if r = s.run(r.ID, isPlanned); r.Result == wire.ResultStopped || r.Steps.Total != 0 {
		t.Errorf("after the unlock: %+v", r)
	}
}

// TestExchangedVault puts another vault with the same passphrase in the place of one, also while it is open. Nothing of it is shown, and everything that
// needs the vault waits. If only the passphrase is another one, the vault goes on as long as it is open, and asks for the new one afterwards.
func TestExchangedVault(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	other, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	for _, each := range []*testvault.Vault{v, other} {
		if err := each.Put("a/file", "x"); err != nil {
			t.Fatal(err)
		}
	}
	s := newTroubled(t, v, "open sesame")
	list := "/v1/connections/" + s.id + "/files?path="
	s.wants("a list", s.ask("GET", list, nil, nil, false), "")
	exchange := func(tr testvault.Tree) {
		t.Helper()
		if err := os.RemoveAll(s.folder); err != nil { // of t.TempDir
			t.Fatal(err)
		}
		if err := tr.WriteDisk(s.folder); err != nil {
			t.Fatal(err)
		}
	}
	exchange(other.Tree)
	var failed wire.ErrorBody
	if code := s.askFor("GET", list, nil, nil, &failed); code != wire.CodeWrongVault {
		t.Fatalf("a list of another vault: %q", code)
	}
	here := t.TempDir()
	one := s.until(s.start("a", here).ID, func(one wire.Transfer) bool {
		return one.State == wire.TransferWaiting && one.Reason != nil || ended(one)
	})
	if ended(one) || one.Reason.Code != wire.CodeWrongVault {
		t.Errorf("a copy of another vault is %+v, %+v", one, one.Reason)
	}
	s.wants("an unlock of another vault", s.ask("POST", "/v1/connections/"+s.id+"/unlock", wire.Unlock{Password: "open sesame"}, nil, false), wire.CodeWrongVault)

	if err := cryptomator.ChangePassphrase(t.Context(), v.Tree, "open sesame", "another one"); err != nil {
		t.Fatal(err)
	}
	exchange(v.Tree)
	s.wants("a list with the first one back", s.ask("GET", list, nil, nil, false), "")
	s.wants("a check", s.ask("POST", "/v1/connections/"+s.id+"/check", nil, nil, false), "")
	s.until(one.ID, ended)
	if got := inTree(t, here); got["a/file"] != "x" {
		t.Errorf("the copy is %v", got)
	}
	s.wants("a lock", s.ask("POST", "/v1/connections/"+s.id+"/lock", wire.Lock{}, nil, false), "")
	s.wants("the old passphrase", s.ask("POST", "/v1/connections/"+s.id+"/unlock", wire.Unlock{Password: "open sesame"}, nil, false), wire.CodeWrongPassword)
	s.wants("the new one", s.ask("POST", "/v1/connections/"+s.id+"/unlock", wire.Unlock{Password: "another one", Remember: true}, nil, false), "")
	s.wants("a list with the new one", s.ask("GET", list, nil, nil, false), "")
	s.keepsSecrets("another one")
}

// TestVaultsOfOtherFormats opens one of format 7, and says of each that this program cannot open why that is so, before anybody types a passphrase.
func TestVaultsOfOtherFormats(t *testing.T) {
	c := newClientOf(t)
	looks := func(folder string, look *wire.Look, failed *wire.ErrorBody) wire.Code {
		return c.askFor("POST", "/v1/encryption/look", wire.NewLook{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}, look, failed)
	}
	older, err := testvault.Unzip("../cryptomator/testdata/older.zip")
	if err != nil {
		t.Fatal(err)
	}
	want, err := older.Plain(testvault.TheirPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []int{8, 7} {
		if format == 7 {
			if err := older.Older(testvault.TheirPassphrase); err != nil {
				t.Fatal(err)
			}
		}
		folder, here := t.TempDir(), t.TempDir()
		if err := older.WriteDisk(folder); err != nil {
			t.Fatal(err)
		}
		var look wire.Look
		if code := looks(folder, &look, nil); code != "" || look.State != wire.LookVault || look.Format != format {
			t.Errorf("format %d: a look says %q, %+v", format, code, look)
		}
		var made wire.Created
		n := wire.NewConnection{Label: "Old", Type: "cryptomator", Remember: new(false), Options: map[string]string{"password": testvault.TheirPassphrase}, BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}}}
		c.wants("the vault", c.ask("POST", "/v1/connections", n, &made, false), "")
		if made.Recovery != nil {
			t.Errorf("format %d: opening an existing vault returned its key files", format)
		}
		c.finished("a copy", wire.NewTransfer{Operation: wire.OperationCopy, Sources: []wire.Source{{Location: wire.Location{Connection: made.ID}, Kind: wire.Folder}}, Target: &wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(here, "/")}})
		got := inTree(t, here)
		for name, is := range want {
			if content, isFile := strings.CutPrefix(is, "file "); isFile && got[name] != content {
				t.Errorf("format %d: %q has %d bytes, want %d", format, name, len(got[name]), len(content))
			}
		}
		// Its server can go away: the two key files are here too.
		c.wants("a lock", c.ask("POST", "/v1/connections/"+made.ID+"/lock", wire.Lock{}, nil, false), "")
		if err := os.Rename(folder, folder+" away"); err != nil {
			t.Fatal(err)
		}
		var backup wire.Recovery
		c.wants("a backup while locked", c.ask("POST", "/v1/connections/"+made.ID+"/recovery", nil, &backup, true), "")
		if len(backup.VaultBackup) == 0 || backup.Password != "" || backup.Password2 != "" || backup.Sheet != "" {
			t.Errorf("format %d: expected just the backup", format)
		}
		var view wire.Connection
		c.wants("the connection after the backup", c.ask("GET", "/v1/connections/"+made.ID, nil, &view, false), "")
		if view.Vault == nil || !view.Vault.Locked || view.Vault.Remembered {
			t.Errorf("format %d: the vault should still be locked, without a saved passphrase", format)
		}
		c.wants("an unlock", c.ask("POST", "/v1/connections/"+made.ID+"/unlock", wire.Unlock{Password: testvault.TheirPassphrase}, nil, false), wire.CodeWrongVault)
	}

	for name, change := range map[string]struct {
		do   func(tr testvault.Tree)
		code wire.Code
		says string
	}{
		"a key at a hub": {func(tr testvault.Tree) {
			// {"kid":"hub+https://example.com/api/vaults/1","typ":"JWT","alg":"HS256"}
			tr[cryptomator.ConfigFile] = []byte("eyJraWQiOiJodWIraHR0cHM6Ly9leGFtcGxlLmNvbS9hcGkvdmF1bHRzLzEiLCJ0eXAiOiJKV1QiLCJhbGciOiJIUzI1NiJ9.eyJmb3JtYXQiOjgsInNob3J0ZW5pbmdUaHJlc2hvbGQiOjIyMCwianRpIjoiMSIsImNpcGhlckNvbWJvIjoiU0lWX0dDTSJ9.AAAA")
			delete(tr, cryptomator.KeyFile)
		}, wire.CodeNotSupported, "Hub"},
		"half of a key file": {func(tr testvault.Tree) { tr[cryptomator.KeyFile] = tr[cryptomator.KeyFile][:50] }, "", cryptomator.KeyFile},
	} {
		v, err := testvault.New("open sesame")
		if err != nil {
			t.Fatal(err)
		}
		change.do(v.Tree)
		folder := t.TempDir()
		if err := v.WriteDisk(folder); err != nil {
			t.Fatal(err)
		}
		var look wire.Look
		var failed wire.ErrorBody
		if code := looks(folder, &look, &failed); code == "" || change.code != "" && code != change.code || !strings.Contains(failed.Error.Message, change.says) {
			t.Errorf("%s: a look says %q, %+v, %+v", name, code, look, failed.Error)
		}
	}
}

// TestTwoWaysToAVault opens one vault twice, and a second vault at the same server. Each has its own lock.
func TestTwoWaysToAVault(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put("a/file", "x"); err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	second, err := testvault.New("another one")
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Put("a/file", "y"); err != nil {
		t.Fatal(err)
	}
	if err := second.WriteDisk(filepath.Join(filepath.Dir(s.folder), "second")); err != nil {
		t.Fatal(err)
	}
	add := func(folder, passphrase string) string {
		var made wire.Created
		s.wants(folder, s.ask("POST", "/v1/connections", wire.NewConnection{Label: folder, Type: "cryptomator", Options: map[string]string{"password": passphrase}, BuildsOn: []wire.Reference{{Connection: s.nas, Path: folder}}}, &made, false), "")
		return made.ID
	}
	again, other := add("vault", "open sesame"), add("second", "another one")
	is := func(when, id string, want wire.Code) {
		t.Helper()
		s.wants(when, s.ask("GET", "/v1/connections/"+id+"/files?path=a", nil, nil, false), want)
	}
	s.wants("a lock", s.ask("POST", "/v1/connections/"+s.id+"/lock", wire.Lock{}, nil, false), "")
	is("the first one", s.id, wire.CodeLocked)
	is("the same vault", again, "")
	is("the other vault", other, "")
	// Nothing at the server around the vaults is only to read.
	s.wants("a folder beside them", s.ask("POST", "/v1/connections/"+s.nas+"/folders", map[string]string{"path": "beside"}, nil, false), "")
	s.wants("a connection that is needed", s.ask("DELETE", "/v1/connections/"+s.nas, nil, nil, false), wire.CodeInUse)
	s.wants("the end of one", s.ask("DELETE", "/v1/connections/"+s.id, nil, nil, false), "")
	is("the same vault afterwards", again, "")
	var n atomic.Int64
	s.does(func(http.ResponseWriter, *http.Request) bool { n.Add(1); return false })
	s.wants("the end of another", s.ask("DELETE", "/v1/connections/"+other, nil, nil, false), "")
	if n.Load() > 0 {
		t.Errorf("the end of a connection asks the server %d times", n.Load())
	}
}

// TestCopiesOfAVaultConnection gives a connection to a vault away as a file, takes it over again, and makes a second one like it. A file has no passphrase
// and nothing with which somebody could try some. Whoever takes it over types the passphrase.
func TestCopiesOfAVaultConnection(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put("a/file", "x"); err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	list := func(id string) wire.Code {
		return s.ask("GET", "/v1/connections/"+id+"/files?path=a", nil, nil, false)
	}
	var second wire.ConnectionCopy
	s.wants("a copy", s.ask("POST", "/v1/connections/"+s.id+"/copies", wire.NewCopy{Label: "Second"}, &second, false), "")
	s.wants("a list of the copy", list(second.Connection.ID), "")
	s.wants("another passphrase for a copy", s.ask("POST", "/v1/connections/"+s.id+"/copies", wire.NewCopy{Label: "Third", ConnectionChange: wire.ConnectionChange{Options: map[string]string{"password": "x"}}}, nil, false), wire.CodeOptionDenied)
	s.wants("another passphrase", s.ask("PATCH", "/v1/connections/"+s.id, wire.ConnectionChange{Options: map[string]string{"password": "x"}}, nil, false), wire.CodeOptionDenied)
	s.wants("another label", s.ask("PATCH", "/v1/connections/"+s.id, wire.ConnectionChange{Label: new("Pictures")}, nil, false), "")
	s.wants("a list afterwards", list(s.id), "")
	var backup wire.Recovery
	var requests atomic.Int64
	s.does(func(http.ResponseWriter, *http.Request) bool { requests.Add(1); return false })
	s.wants("the key files", s.ask("POST", "/v1/connections/"+s.id+"/recovery", nil, &backup, true), "")
	s.does(nil)
	if requests.Load() != 0 || len(backup.VaultBackup) == 0 || backup.Password != "" || backup.Password2 != "" || backup.Sheet != "" {
		t.Error("expected just the saved key files, without asking the server")
	}

	var file wire.Export
	s.wants("an export", s.ask("POST", "/v1/exports", wire.NewExport{Connections: []string{s.id}, Users: true, Notes: true}, &file, false), "")
	saved, err := s.core.files.own.store.Connection(s.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{second.Connection.ID, s.id, s.nas} {
		s.wants("the end of a connection", s.ask("DELETE", "/v1/connections/"+id, nil, nil, false), "")
	}
	var read wire.Import
	s.wants("an import", s.ask("POST", "/v1/imports", wire.NewImport{Data: new(base64.StdEncoding.EncodeToString([]byte(file.File)))}, &read, false), "")
	var choice wire.ImportChoice
	for _, e := range read.Entries {
		if e.State == wire.ImportBlocked {
			t.Fatalf("%q cannot be taken over: %+v", e.Label, e.Notes)
		}
		choice.Entries = append(choice.Entries, wire.ChosenEntry{Key: e.Key})
		if e.Type == "cryptomator" {
			choice.Entries[len(choice.Entries)-1].Secrets = map[string]string{"password": "open sesame"}
		}
		t.Logf("%s: %s needs %q, %+v", e.Label, e.State, e.Needs, e.Notes)
	}
	var taken wire.Imported
	s.wants("what is taken over", s.ask("POST", "/v1/imports/"+read.ID+"/connections", choice, &taken, false), "")
	s.log.mu.Lock()
	log := s.log.text.String()
	s.log.mu.Unlock()
	for what, secret := range map[string]string{
		"the passphrase": "open sesame", "the hidden passphrase": saved.Options["password"], "the mark": saved.Vault.Mark,
		"the key file": base64.StdEncoding.EncodeToString(saved.Vault.Key), "the configuration": base64.StdEncoding.EncodeToString(saved.Vault.Config),
		"the backup": base64.StdEncoding.EncodeToString(backup.VaultBackup), "the backup field": "vault_backup",
	} {
		if secret == "" || strings.Contains(file.File, secret) || strings.Contains(s.answers.String(), secret) || strings.Contains(log, secret) {
			t.Errorf("an export, import, other answer or log has %s, or there is none", what)
		}
	}
	for _, c := range taken.Connections {
		if c.Type == "cryptomator" {
			s.wants("a list of what was taken over", list(c.ID), "")
			s.wants("a lock", s.ask("POST", "/v1/connections/"+c.ID+"/lock", wire.Lock{}, nil, false), "")
			s.wants("an unlock", s.ask("POST", "/v1/connections/"+c.ID+"/unlock", wire.Unlock{Password: "open sesame"}, nil, false), "")
			return
		}
	}
	t.Error("the vault was not taken over")
}

// TestVaultAtAnObjectStore opens the vault of their program where folders are only the first part of a name.
func TestVaultAtAnObjectStore(t *testing.T) {
	tr, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
	if err != nil {
		t.Fatal(err)
	}
	want, err := tr.Plain(testvault.TheirPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	c, server := newClientOf(t), s3test.Start(t)
	for path, content := range tr {
		if content != nil {
			server.Put("vault/"+path, string(content))
		}
	}
	var made wire.Created
	c.wants("the server", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()}, &made, true), "")
	server.Requests() // from now on, they count
	c.wants("new vault in an object store", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "New vault", Type: "cryptomator", NewVault: true,
		Options: map[string]string{"password": "the passphrase"}, BuildsOn: []wire.Reference{{Connection: made.ID, Path: "new"}}}, nil, true), wire.CodeCannotWrite)
	c.wants("the vault", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Photos", Type: "cryptomator", Options: map[string]string{"password": testvault.TheirPassphrase},
		BuildsOn: []wire.Reference{{Connection: made.ID, Path: "vault"}}}, &made, false), "")
	if slices.Contains(made.Can, wire.CanVaultWrite) {
		t.Fatal("offered writes to a vault in an object store")
	}
	here := t.TempDir()
	done := c.finished("a copy", wire.NewTransfer{Operation: wire.OperationCopy, Sources: []wire.Source{{Location: wire.Location{Connection: made.ID}, Kind: wire.Folder}}, Target: &wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(here, "/")}})
	got, files := inTree(t, here), 0
	for name, is := range want {
		if content, isFile := strings.CutPrefix(is, "file "); isFile {
			if files++; got[name] != content {
				t.Errorf("%q has %d bytes, want %d", name, len(got[name]), len(content))
			}
		} else if is == "folder" {
			if info, err := os.Stat(filepath.Join(here, name)); err != nil || !info.IsDir() {
				t.Errorf("the folder %q: %v", name, err)
			}
		}
	}
	if len(got) != files {
		t.Errorf("%d files, want %d: %+v", len(got), files, done.Files)
	}
	asked := server.Requests()
	for what, n := range asked {
		if !strings.HasPrefix(what, "Get") && !strings.HasPrefix(what, "Head") && !strings.HasPrefix(what, "List") {
			t.Errorf("the server was asked %d times for %s", n, what)
		}
	}
	t.Logf("%v", asked)

	// Nothing can be changed there, and the error says why.
	source := []wire.Source{{Location: wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.Join(here, "empty"), "/")}, Kind: wire.File}}
	in := []wire.Source{{Location: wire.Location{Connection: made.ID, Path: "empty"}, Kind: wire.File}}
	for what, ask := range map[string][2]any{
		"a folder": {"/v1/connections/" + made.ID + "/folders", wire.NewFolder{Path: "new"}},
		"a file":   {"/v1/connections/" + made.ID + "/files", wire.NewFile{Path: "new.txt"}},
		"a copy":   {"/v1/transfers", wire.NewTransfer{Operation: wire.OperationCopy, Sources: source, Target: &wire.Location{Connection: made.ID}}},
		"a name":   {"/v1/transfers", wire.NewTransfer{Operation: wire.OperationMove, Sources: in, Target: &wire.Location{Connection: made.ID}, Name: "other"}},
		"a delete": {"/v1/transfers", wire.NewTransfer{Operation: wire.OperationDelete, Sources: in}},
	} {
		var failed wire.ErrorBody
		if code := c.askFor("POST", ask[0].(string), ask[1], nil, &failed); code != wire.CodeCannotWrite || !strings.Contains(failed.Error.Message, "object store") {
			t.Errorf("%s: %q, %+v", what, code, failed.Error)
		}
	}
	for what := range server.Requests() {
		if !strings.HasPrefix(what, "Get") && !strings.HasPrefix(what, "Head") && !strings.HasPrefix(what, "List") {
			t.Errorf("the server was asked for %s", what)
		}
	}
}

// newShownVault is an engine as newShownNAS makes it, with a connection to a vault in the folder "box" of its server. folders are in it beside a file.
func newShownVault(t *testing.T, server testssh.Config, folders ...string) (n *shownNAS, vault string) {
	t.Helper()
	n = newShownServer(t, server)
	v, err := testvault.New("open sesame")
	if err := errors.Join(err, v.Put("letter.txt", "dear")); err != nil {
		t.Fatal(err)
	}
	for _, name := range folders {
		if _, err := v.Folder(name); err != nil {
			t.Fatal(err)
		}
	}
	isMade := map[string]bool{"/": true}
	var makes func(folder string)
	makes = func(folder string) {
		if !isMade[folder] {
			makes(filepath.Dir(folder))
			n.server.Mkdir(folder)
			isMade[folder] = true
		}
	}
	for path, content := range v.Tree {
		if at := "/box/" + path; content == nil {
			makes(at)
		} else {
			makes(filepath.Dir(at))
			n.server.WriteFile(at, string(content))
		}
	}
	made, err := n.Create(t.Context(), wire.NewConnection{Label: "Letters", Type: "cryptomator", Options: map[string]string{"password": "open sesame"}, BuildsOn: []wire.Reference{{Connection: "c_nas", Path: "box"}}})
	if err != nil {
		t.Fatal(err)
	}
	return n, made.ID
}

// TestVaultOverABrokenLine breaks the connection to the server while small files of a vault come. Nobody calls the vault damaged then, and no list lacks a
// folder.
func TestVaultOverABrokenLine(t *testing.T) {
	var n *shownNAS
	var breaksAt atomic.Value // the end of a path
	breaksAt.Store("nothing")
	n, vault := newShownVault(t, testssh.Config{OnRead: func(path string, _ int64) error {
		if !strings.HasSuffix(path, breaksAt.Load().(string)) {
			return nil
		}
		n.server.DropConnections()
		return errors.New("nobody hears this")
	}}, "one", "two", "three", "four", "five")
	breaksAt.Store("/dir.c9r")
	if l, err := n.Files(t.Context(), vault, ""); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("the list is %+v, %v", l, err)
	}
	breaksAt.Store("/masterkey.cryptomator")
	again := wire.NewConnection{Label: "Again", Type: "cryptomator", Options: map[string]string{"password": "open sesame"}, BuildsOn: []wire.Reference{{Connection: "c_nas", Path: "box"}}}
	if _, err := n.Create(t.Context(), again); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("opened over a broken line: %v", err)
	}
	breaksAt.Store("nothing")
	if l, err := n.Files(t.Context(), vault, ""); err != nil || !l.Complete || len(l.Entries) != 6 {
		t.Errorf("afterwards, the list is %+v, %v", l, err)
	}
}

// TestVolumesOfALockedVault locks a vault that somebody has mounted, ends the engine, and unlocks it in the next one. The folder is there again, as after
// an unlock in the same engine.
func TestVolumesOfALockedVault(t *testing.T) {
	n, vault := newShownVault(t, testssh.Config{})
	mount := func(name string) string {
		one, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: vault, Name: name, ReadOnly: true})
		if err == nil {
			_, err = n.Volumes().Mount(t.Context(), one.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		return one.ID
	}
	wants := func(when, id string, want ...wire.VolumeState) {
		t.Helper()
		var now wire.Volume
		var err error
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if now, err = n.Volumes().Get(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(want, now.State) {
				return
			}
		}
		t.Errorf("%s, the folder is %s, %+v", when, now.State, now.Reason)
	}
	locks := func(anyway bool) {
		if _, err := n.Lock(t.Context(), vault, anyway); err != nil {
			t.Fatal(err)
		}
	}
	first, second := mount("First"), mount("Second")
	wants("at first", first, wire.VolumeOn)
	locks(false)
	locks(false) // from another page
	wants("after the lock", first, wire.VolumeOff)
	if err := n.realCore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Unlock(t.Context(), vault, wire.Unlock{Password: "open sesame", Remember: true}); err != nil {
		t.Fatal(err)
	}
	wants("after the unlock in the next engine", first, wire.VolumeOn)
	wants("after the unlock in the next engine", second, wire.VolumeOn)
	// What somebody has taken away himself stays away.
	if _, err := n.Volumes().Unmount(t.Context(), first, false); err != nil {
		t.Fatal(err)
	}
	locks(false)
	if _, err := n.Unlock(t.Context(), vault, wire.Unlock{Password: "open sesame"}); err != nil {
		t.Fatal(err)
	}
	wants("after the next unlock", second, wire.VolumeOn)
	if now, err := n.Volumes().Get(t.Context(), first); err != nil || now.State != wire.VolumeOff {
		t.Errorf("a folder that somebody has unmounted is %+v, %v", now, err)
	}
}

// TestLockAndUnlockOfAPageThatGoes closes the page in the middle of a lock that is refused, and of an unlock. All volumes are there again afterwards.
func TestLockAndUnlockOfAPageThatGoes(t *testing.T) {
	n, vault := newShownVault(t, testssh.Config{})
	var ids []string
	for _, name := range []string{"First", "Second", "Third"} {
		one, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: vault, Name: name, ReadOnly: true})
		if err == nil {
			_, err = n.Volumes().Mount(t.Context(), one.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, one.ID)
	}
	areOn := func(when string) {
		t.Helper()
		for _, id := range ids {
			if now, err := n.Volumes().Get(t.Context(), id); err != nil || now.State == wire.VolumeOff {
				t.Errorf("%s: %+v, %v", when, now, err)
			}
		}
	}
	page, goes := context.WithCancel(t.Context())
	n.front.unmounted = func() { // a program opens a file in the other ones, and somebody closes the page
		n.front.isInUse = true
		goes()
	}
	if _, err := n.Lock(page, vault, false); err == nil {
		t.Error("it was locked although a program reads there")
	}
	n.front.unmounted, n.front.isInUse = nil, false
	areOn("after a lock that was refused")
	if _, err := n.Lock(t.Context(), vault, false); err != nil {
		t.Fatal(err)
	}
	page, goes = context.WithCancel(t.Context())
	n.front.mounting = goes
	_, _ = n.Unlock(page, vault, wire.Unlock{Password: "open sesame", Remember: true})
	n.front.mounting = nil
	areOn("after the unlock")
}

// TestVolumeOfAPartThatIsLocked mounts a connection that has a vault beside something else. No program sees a name of the vault after the lock.
func TestVolumeOfAPartThatIsLocked(t *testing.T) {
	n, vault := newShownVault(t, testssh.Config{})
	both, err := n.Create(t.Context(), wire.NewConnection{Label: "Both", Type: "combine", BuildsOn: []wire.Reference{{Name: "letters", Connection: vault}, {Name: "docs", Connection: "c_nas", Path: "docs"}}})
	if err != nil {
		t.Fatal(err)
	}
	one, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: both.ID, Name: "Both", ReadOnly: true})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), one.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	view := n.front.view
	inside := func() ([]volume.Named, error) {
		letters, err := view.Look(t.Context(), view.Root(), "letters")
		if err != nil {
			return nil, err
		}
		return view.List(t.Context(), letters)
	}
	if all, err := inside(); err != nil || len(all) != 1 {
		t.Fatalf("before the lock: %+v, %v", all, err)
	}
	n.front.isInUse = true
	if _, err := n.Lock(t.Context(), vault, false); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("a lock while a program reads there: %v", err)
	}
	n.front.isInUse = false
	if _, err := n.Lock(t.Context(), vault, false); err != nil {
		t.Fatal(err)
	}
	if now, err := n.Volumes().Get(t.Context(), one.ID); err != nil || now.State != wire.VolumeOff {
		t.Errorf("after the lock, the folder is %+v, %v", now, err)
	}
	if all, err := inside(); wire.CodeOf(err) != wire.CodeLocked {
		t.Errorf("after the lock, the names are still known: %+v, %v", all, err)
	}
	if _, err := n.Volumes().Mount(t.Context(), one.ID); err != nil { // somebody can do that all the same
		t.Fatal(err)
	}
	view = n.front.view
	if all, err := inside(); wire.CodeOf(err) != wire.CodeLocked {
		t.Errorf("after the lock, a program sees %+v, %v", all, err)
	}
	if now, err := n.Volumes().Get(t.Context(), n.volume.ID); err != nil || now.State != wire.VolumeOn {
		t.Errorf("the folder of the server is %+v, %v", now, err)
	}
}

// TestSearchAndLock searches in a vault, also through a connection that joins it with something else, and locks it. Nobody gets a name out of that then, and
// other searches stay.
func TestSearchAndLock(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err := errors.Join(err, v.Put("docs/plan.txt", "x")); err != nil {
		t.Fatal(err)
	}
	s := newTroubled(t, v, "open sesame")
	var both wire.Created
	s.wants("both", s.ask("POST", "/v1/connections", wire.NewConnection{Label: "Both", Type: "combine", BuildsOn: []wire.Reference{{Name: "box", Connection: s.id}, {Name: "server", Connection: s.nas}}}, &both, false), "")
	walks := map[string]wire.Walk{}
	for _, id := range []string{s.id, both.ID, s.nas} {
		var w wire.Walk
		s.wants("a search", s.ask("POST", "/v1/walks", wire.NewWalk{At: []wire.Location{{Connection: id}}, Find: &wire.Find{}}, &w, false), "")
		for deadline := time.Now().Add(20 * time.Second); w.State != wire.WalkDone; time.Sleep(5 * time.Millisecond) {
			if s.ask("GET", "/v1/walks/"+w.ID, nil, &w, false); time.Now().After(deadline) {
				t.Fatalf("it does not end: %+v", w)
			}
		}
		if walks[id] = w; len(w.Hits) == 0 {
			t.Errorf("nothing was found in %s", id)
		}
	}
	s.wants("a lock", s.ask("POST", "/v1/connections/"+s.id+"/lock", wire.Lock{}, nil, false), "")
	s.wants("the search in the vault", s.ask("GET", "/v1/walks/"+walks[s.id].ID, nil, nil, false), wire.CodeNotFound)
	s.wants("the search in both", s.ask("GET", "/v1/walks/"+walks[both.ID].ID, nil, nil, false), wire.CodeNotFound)
	s.wants("the search at the server", s.ask("GET", "/v1/walks/"+walks[s.nas].ID, nil, nil, false), "")
}

// TestOtherVersionsInAVault copies a folder in which a sync program has left a second version of a file, and a folder that leads nowhere. What is left out is
// named with the reason. Both are encrypted with the passphrase of the vault, so nobody says that they are not.
func TestOtherVersionsInAVault(t *testing.T) {
	v, err := testvault.New("open sesame")
	if err := errors.Join(err, v.Put("docs/report.txt", "x")); err != nil {
		t.Fatal(err)
	}
	docs, err := v.Folder("docs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Folder("docs/lost"); err != nil {
		t.Fatal(err)
	}
	report, err := testvault.Entry(docs, "report.txt")
	if err != nil {
		t.Fatal(err)
	}
	lost, err := testvault.Entry(docs, "lost")
	if err != nil {
		t.Fatal(err)
	}
	v.Tree[strings.TrimSuffix(report, ".c9r")+" (Created by Alice).c9r"] = v.Tree[report]
	delete(v.Tree, lost+"/dir.c9r")
	s, here := newTroubled(t, v, "open sesame"), t.TempDir()
	done := s.until(s.start("docs", here).ID, ended)
	var items wire.TransferItems
	s.wants("what was left out", s.ask("GET", "/v1/transfers/"+done.ID+"/items?state=skipped", nil, &items, false), "")
	var said []string
	for _, it := range items.Items {
		said = append(said, it.Error.Message)
	}
	slices.Sort(said)
	want := []string{"\"lost\" is damaged: its folder is missing on the server, so it was left out",
		"\"report.txt\" is another version of a file, to whose name on the server another program has added “ (Created by Alice)”, so it was left out"}
	if !slices.Equal(said, want) {
		t.Errorf("got %q", said)
	}
	if got := inTree(t, here); !maps.Equal(got, map[string]string{"docs/report.txt": "x"}) {
		t.Errorf("there is %v", got)
	}
}
