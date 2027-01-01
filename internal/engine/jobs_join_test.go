//go:build unix

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The ninth of the questions in internal/jobs/join_test.go: does the engine keep a run out of what it must not touch, and does it say so? The home folder
// goes to an encrypted folder on a server. The key of the engine and a folder that shows a server are in the home folder, and a file of somebody else is
// in the encrypted one. None of them is copied or deleted, and nobody can take the connection away as long as the job has a side there.
func TestJoinHomeFolderIntoAnEncryptedOne(t *testing.T) {
	n := newShownNAS(t, func(n *shownNAS) { // before the engine looks for its key
		if err := errors.Join(os.Mkdir(filepath.Join(n.home, "stick"), 0o700), os.WriteFile(filepath.Join(n.home, "stick", "key"), []byte("the key of the engine"), 0o600)); err != nil {
			t.Fatal(err)
		}
	})
	n.server.Mkdir("/secret")
	if err := n.store.Add(encrypted("c_vault", "first", reference("", "c_nas", "secret"))); err != nil {
		t.Fatal(err)
	}
	// Something in there has to open with the password, or the engine takes it for a wrong one and writes nothing.
	if _, err := n.files.NewFile(t.Context(), wire.Location{Connection: "c_vault", Path: "old.txt"}, []byte("from before")); err != nil {
		t.Fatal(err)
	}
	n.server.WriteFile("/secret/letter.txt", "of somebody else")
	if err := errors.Join(os.Mkdir(filepath.Join(n.home, "docs"), 0o700), os.WriteFile(filepath.Join(n.home, "docs", "a.txt"), []byte("mine"), 0o600)); err != nil {
		t.Fatal(err)
	}
	all := n.Jobs()

	// The server has the files of the encrypted folder as they are not to be written, and the folder of the volume is that of a server.
	for field, asked := range map[string]wire.NewJob{
		"b": {A: n.here("docs"), B: wire.Location{Connection: "c_nas", Path: "secret"}, Mode: wire.ModeMirror},
		"a": {A: n.here("filebridge/NAS"), B: wire.Location{Connection: "c_vault"}, Mode: wire.ModeMirror},
	} {
		_, err := all.Add(t.Context(), asked)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != field {
			t.Errorf("the side %s of %+v: %v", field, asked, err)
		}
	}
	job, err := all.Add(t.Context(), wire.NewJob{Name: "Home", A: n.here(""), B: wire.Location{Connection: "c_vault"}, Mode: wire.ModeMirror})
	if err != nil {
		t.Fatal(err)
	}
	until := func(id string, is func(r wire.Run) bool) wire.Run {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			r, err := all.Run(t.Context(), id)
			if err != nil || time.Now().After(end) {
				t.Fatalf("got %+v, %v", r, err)
			}
			if is(r) {
				return r
			}
		}
	}
	run, err := all.Compare(t.Context(), job.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	run = until(run.ID, func(r wire.Run) bool { return r.State == wire.RunReady })
	if _, err := all.Start(t.Context(), run.ID, wire.StartRun{Seen: run.Seen}); err != nil {
		t.Fatal(err)
	}
	run = until(run.ID, func(r wire.Run) bool { return r.State == wire.RunEnded })

	list, err := n.realCore.Files(t.Context(), "c_vault", "docs")
	if err != nil || len(list.Entries) != 1 || list.Entries[0].Path != "docs/a.txt" || *list.Entries[0].Size != 4 {
		t.Errorf("the encrypted folder has %+v, %v", list.Entries, err)
	}
	if text, isThere := n.server.ReadFile("/secret/letter.txt"); !isThere || text != "of somebody else" {
		t.Errorf("the file of somebody else is %q", text)
	}
	bin, err := n.Transfers().Trash(t.Context(), wire.TrashFilter{Run: &run.ID}, "")
	if err != nil || len(bin.Entries) != 1 || bin.Entries[0].Connection != "c_vault" || bin.Entries[0].Path != "old.txt" {
		t.Errorf("what the run has deleted is %+v, %v", bin.Entries, err)
	}
	if run.Result != wire.ResultDone {
		t.Errorf("the run has ended as %q: %+v", run.Result, run)
	}
	left, err := all.Entries(t.Context(), run.ID, jobs.Filter{Group: "left"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stick/key", "filebridge/NAS", "letter.txt"} {
		if !slices.ContainsFunc(left.Entries, func(e wire.RunEntry) bool { return e.Path == name && e.Error != nil && e.Error.Message != "" }) {
			t.Errorf("nobody says why %s was left out: %+v", name, left.Entries)
		}
	}
	for _, folder := range []string{"stick", "filebridge/NAS"} {
		if l, err := n.realCore.Files(t.Context(), "c_vault", folder); err == nil && len(l.Entries) > 0 {
			t.Errorf("something of %s is in the encrypted folder: %+v", folder, l.Entries)
		}
	}
	for _, force := range []bool{false, true} {
		err := n.realCore.Delete("c_vault", force)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || !slices.Equal(e.Details.Jobs, []string{job.ID}) || !strings.Contains(e.Message, "Home") {
			t.Errorf("force %v: the connection of a job goes: %v", force, err)
		}
	}
}
