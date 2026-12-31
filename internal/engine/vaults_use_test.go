//go:build unix

package engine

import (
	"encoding/base64"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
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
	var failed wire.ErrorBody
	other := job
	other.A, other.B = other.B, other.A
	if code := s.askFor("POST", "/v1/jobs", other, nil, &failed); code != wire.CodeCannotWrite || !strings.Contains(failed.Error.Message, "only reads") {
		t.Errorf("a job that writes in the vault: %q, %+v", code, failed.Error)
	}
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
		n := wire.NewConnection{Label: "Old", Type: "cryptomator", Options: map[string]string{"password": testvault.TheirPassphrase}, BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(folder, "/")}}}
		c.wants("the vault", c.ask("POST", "/v1/connections", n, &made, false), "")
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
	s.wants("the recovery sheet", s.ask("POST", "/v1/connections/"+s.id+"/recovery", nil, nil, false), wire.CodeBadRequest)

	var file wire.Export
	s.wants("an export", s.ask("POST", "/v1/exports", wire.NewExport{Connections: []string{s.id}, Users: true, Notes: true}, &file, false), "")
	saved, err := s.core.files.own.store.Connection(s.id)
	if err != nil {
		t.Fatal(err)
	}
	for what, secret := range map[string]string{"the passphrase": "open sesame", "the hidden passphrase": saved.Options["password"], "the mark": saved.Vault.Mark, "the key file": base64.StdEncoding.EncodeToString(saved.Vault.Key)} {
		if secret == "" || strings.Contains(file.File, secret) {
			t.Errorf("the file has %s, or there is none", what)
		}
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
	c.wants("the vault", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Photos", Type: "cryptomator", Options: map[string]string{"password": testvault.TheirPassphrase},
		BuildsOn: []wire.Reference{{Connection: made.ID, Path: "vault"}}}, &made, false), "")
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
}
