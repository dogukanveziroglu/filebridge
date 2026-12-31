//go:build unix

package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (n *shownNAS) compared() compared {
	return compared{through: n.files, connections: n.Service}
}

// A folder that shows a server is on this computer only by its path. A job has to name the connection, and a run that finds such a folder leaves it alone,
// also if nothing is mounted there now.
func TestSidesInVolumes(t *testing.T) {
	n := newShownNAS(t)
	place, incoming := n.here("filebridge/NAS"), n.here("filebridge/.incoming")
	if err := errors.Join(os.MkdirAll(filepath.Join(n.home, "filebridge", ".incoming"), 0o700), os.Symlink(filepath.Join(n.home, "filebridge"), filepath.Join(n.home, "link to all"))); err != nil {
		t.Fatal(err)
	}
	if err := n.store.Add(store.Connection{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(n.home))}}); err != nil {
		t.Fatal(err)
	}
	c := n.compared()
	const shows = "This folder shows “NAS”. Choose a folder of the connection “Cellar” in its place"
	for _, test := range []asSide{
		{place, shows, shows},
		{n.here("filebridge/NAS/more"), shows, shows},
		{n.here("link to all/NAS"), shows, shows},
		{n.here("filebridge"), "", ""},
		{incoming, "a page hands over", "a page hands over"},
		{n.here("filebridge/.incoming/d_1"), "a page hands over", "a page hands over"},
		{wire.Location{Connection: "c_nas", Path: "docs"}, "", ""},
		{wire.Location{Connection: "c_me", Path: "filebridge/NAS/more"}, shows, shows},
	} {
		test.check(t, c)
	}
	keepsOut := func(when string) {
		t.Helper()
		for _, at := range []wire.Location{n.here("filebridge"), n.here("link to all"), {Connection: "c_me", Path: "filebridge"}} {
			if got := kept(t, c, at, ".incoming", "NAS", "NAS2", "own"); !slices.Equal(got, []string{".incoming", "NAS"}) {
				t.Errorf("%s, in %+v are kept out %q", when, at, got)
			}
		}
	}
	keepsOut("mounted")
	if got := kept(t, c, place, "a.txt", "more"); !slices.Equal(got, []string{"a.txt", "more"}) {
		t.Errorf("in the volume itself are kept out %q", got)
	}
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	keepsOut("not mounted")
	asSide{place, "which is not mounted", "which is not mounted"}.check(t, c)
	if text := n.log.text.String(); strings.Contains(text, "trap") {
		t.Errorf("somebody has looked into the volume: %s", text)
	}
}

// disksOf are files that have some disks at each place.
type disksOf struct {
	servers
	all []queue.Disk
}

func (d disksOf) Disks(context.Context, wire.Location) ([]queue.Disk, error) {
	return slices.Clone(d.all), nil
}

// Outside of Linux, a volume looks like a disk. If it counted as one, a job would take its unmount for a disk that is missing.
func TestVolumesAreNoDisks(t *testing.T) {
	n := newShownNAS(t)
	c := n.compared()
	n.files.own.files = disksOf{n.files.own.files, []queue.Disk{{ID: "home"}, {Inside: "filebridge/NAS", ID: "nfs localhost:/NAS"}, {Inside: "stick", ID: "stick"}}}
	want := []queue.Disk{{ID: "home"}, {Inside: "stick", ID: "stick"}}
	if got, err := c.Disks(t.Context(), n.here("")); err != nil || !slices.Equal(got, want) {
		t.Errorf("mounted: %+v, %v", got, err)
	}
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Disks(t.Context(), n.here("")); err != nil || !slices.Equal(got, want) { // the table of mounts is a moment older
		t.Errorf("not mounted: %+v, %v", got, err)
	}
}

// ready waits until a plan can be looked at, or until the run has ended.
func ready(t *testing.T, all interface {
	Run(ctx context.Context, id string) (wire.Run, error)
}, id string) wire.Run {
	t.Helper()
	for end := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		r, err := all.Run(t.Context(), id)
		if err != nil || time.Now().After(end) {
			t.Fatalf("got %+v, %v", r, err)
		}
		if r.State == wire.RunReady || r.State == wire.RunEnded {
			return r
		}
	}
}

// If a side is a link itself, it is the folder to which that leads. Otherwise a mirror into a folder of its own original would delete that.
func TestSidesBehindTheirOwnLinks(t *testing.T) {
	n := newShownNAS(t)
	if err := errors.Join(os.MkdirAll(filepath.Join(n.home, "docs", "old"), 0o700), os.Mkdir(filepath.Join(n.home, "other"), 0o700), os.Symlink(filepath.Join(n.home, "docs", "old"), filepath.Join(n.home, "link to old")),
		os.Symlink(filepath.Join(n.home, "docs"), filepath.Join(n.home, "link to docs"))); err != nil {
		t.Fatal(err)
	}
	all := n.Jobs()
	for _, sides := range [][2]string{{"docs", "link to old"}, {"link to old", "docs"}, {"docs", "link to docs"}, {"link to docs/old", "docs"}, {"docs", "docs"}} {
		_, err := all.Add(t.Context(), wire.NewJob{A: n.here(sides[0]), B: n.here(sides[1]), Mode: wire.ModeMirror})
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != "b" || !strings.Contains(e.Message, "are the same folder, or one is inside of the other") {
			t.Errorf("%q: %v", sides, err)
		}
	}
	if _, err := all.Add(t.Context(), wire.NewJob{A: n.here("link to docs"), B: n.here("other"), Mode: wire.ModeMirror}); err != nil {
		t.Errorf("two folders that are apart: %v", err)
	}
}

// Without its connection, a job could never run again, and a plan could not be begun. And if a connection leads to other files, what the job remembers is
// about the wrong ones.
func TestConnectionOfAJob(t *testing.T) {
	n := newShownNAS(t)
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := n.volumes.Remove(t.Context(), n.volume.ID); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(filepath.Join(n.home, "backup"), 0o700), os.WriteFile(filepath.Join(n.home, "backup", "x"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	all, asked := n.Jobs(), wire.NewJob{A: wire.Location{Connection: "c_nas", Path: "docs"}, B: n.here("backup"), Mode: wire.ModeMirror}
	details := func(what string, err error) *wire.Details {
		t.Helper()
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeInUse || e.Details == nil {
			t.Fatalf("%s: %v", what, err)
		}
		return e.Details
	}
	leads := func(sameFiles bool) error {
		_, err := n.Update(t.Context(), "c_nas", wire.ConnectionChange{Root: new("more"), SameFiles: sameFiles})
		return err
	}

	// A comparison that nobody has saved is in the way of a deletion as long as it has not ended. Its plan waits here for an answer.
	compared, err := all.Add(t.Context(), asked)
	if err != nil {
		t.Fatal(err)
	}
	n.uses.mu.Lock()
	delete(n.uses.last, "c_nas") // the mount has used it
	n.uses.mu.Unlock()
	run, err := all.Compare(t.Context(), compared.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if n.LastUsed("c_nas") == nil {
		t.Error("nobody has noted that the connection was used")
	}
	if run = ready(t, all, run.ID); run.State != wire.RunReady {
		t.Fatalf("the plan is %+v", run)
	}
	for _, force := range []bool{false, true} {
		err := n.realCore.Delete("c_nas", force)
		if d := details("a plan that waits", err); d.Run != run.ID || len(d.Jobs) != 0 || !strings.Contains(err.Error(), "are being compared, or a comparison of them waits") {
			t.Errorf("force %v: %v, %+v", force, err, d)
		}
	}
	err = leads(false)
	if d := details("another place", err); !d.SameFiles || d.Uses == nil || d.Uses.Jobs != 1 || !slices.Equal(d.Jobs, []string{compared.ID}) || d.Run != run.ID ||
		!strings.Contains(err.Error(), "1 comparison of folders that remembers its files") {
		t.Errorf("another place: %v, %+v", err, d)
	}
	if _, err := all.Cancel(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	if d := details("another place after the end", leads(false)); d.Uses.Jobs != 1 || d.Run != "" {
		t.Errorf("another place after the end: %+v", d)
	}
	if err := leads(true); err != nil {
		t.Errorf("the same files at another place: %v", err)
	}
	if _, err := n.Update(t.Context(), "c_nas", wire.ConnectionChange{Root: new(""), SameFiles: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Update(t.Context(), "c_nas", wire.ConnectionChange{Label: new("Attic")}); err != nil {
		t.Errorf("another name: %v", err)
	}

	// A saved one is in the way until it is deleted.
	asked.Name = "Pictures\x07"
	if _, err := all.Add(t.Context(), asked); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a bell in a name: %v", err)
	}
	var ids []string
	for _, name := range []string{"Pictures", "Album"} {
		asked.Name = name
		job, err := all.Add(t.Context(), asked)
		if err != nil {
			t.Fatal(err)
		}
		ids = append([]string{job.ID}, ids...) // by their names
	}
	for _, force := range []bool{false, true} {
		err := n.realCore.Delete("c_nas", force)
		if d := details("a saved job", err); d.Run != "" || !slices.Equal(d.Jobs, ids) || !strings.Contains(err.Error(), "the jobs “Album”, “Pictures”; delete them first") {
			t.Errorf("force %v: %v, %+v", force, err, d)
		}
	}
	if d := details("another place", leads(false)); d.Uses.Jobs != 3 || len(d.Jobs) != 3 {
		t.Errorf("another place: %+v", d)
	}
	for _, id := range ids {
		if err := all.Remove(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.realCore.Delete("c_nas", false); err != nil {
		t.Errorf("only a comparison is left that has ended: %v", err)
	}
	if _, err := all.Compare(t.Context(), compared.ID, false); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a comparison without its connection: %v", err)
	}
	asked.Name = ""
	if _, err := all.Add(t.Context(), asked); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a new one without its connection: %v", err)
	}
}

// A connection cannot go while a job begins to use it: whoever comes second sees the other one.
func TestConnectionGoesWhileAJobBegins(t *testing.T) {
	n := newShownNAS(t)
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(n.home, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	adds := make(chan error, 1)
	n.store.deleting = func() { // the connection was nobody's a moment ago
		go func() {
			_, err := n.Jobs().Add(t.Context(), wire.NewJob{Name: "Late", A: wire.Location{Connection: "c_nas", Path: "docs"}, B: n.here("backup"), Mode: wire.ModeCopy})
			adds <- err
		}()
		time.Sleep(100 * time.Millisecond)
	}
	if err := n.realCore.Delete("c_nas", true); err != nil {
		t.Fatal(err)
	}
	if err := <-adds; wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a job got a connection that is gone: %v", err)
	}
	if left, err := n.Jobs().Jobs(t.Context()); err != nil || len(left) != 0 {
		t.Errorf("the jobs are %+v, %v", left, err)
	}
}

// part makes a part of a run that is in no table.
func (n *shownNAS) part(t *testing.T, run string) string {
	t.Helper()
	var id string
	err := n.db.Write(t.Context(), func(tx *sql.Tx) (err error) {
		id, err = n.queue.AddPart(tx, queue.Part{Run: run, Operation: wire.OperationDelete, Target: wire.Location{Connection: "c_nas", Path: "docs"}, Other: n.here(""),
			Things: []queue.Thing{{Key: 1, Kind: wire.File, Source: wire.Location{Connection: "c_nas", Path: "docs/a.txt"}, Seen: wire.Entry{Path: "docs/a.txt", Name: "a.txt", Kind: wire.File, Size: new(int64(15))}}}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Only the run says what happens with its parts. If somebody could retry or remove one, its results would be missing, and what it has done would be done
// again or be forgotten.
func TestPartsBelongToTheirRun(t *testing.T) {
	n := newShownNAS(t)
	n.server.FreezeFolder("/docs") // or the part is done before the last question, if something wakes the queue
	id := n.part(t, "r_1")
	of := n.Transfers()
	for name, call := range map[string]func() error{
		"pause":   func() error { _, err := of.Pause(t.Context(), id); return err },
		"resume":  func() error { _, err := of.Resume(t.Context(), id); return err },
		"cancel":  func() error { _, err := of.Cancel(t.Context(), id); return err },
		"retry":   func() error { _, err := of.Retry(t.Context(), id); return err },
		"restore": func() error { _, err := of.Restore(t.Context(), id); return err },
		"remove":  func() error { return of.Remove(t.Context(), id) },
		"a limit": func() error { _, err := of.SetSpeed(t.Context(), id, 500_000); return err },
	} {
		err := call()
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Run != "r_1" || !strings.Contains(e.Message, "a part of the run r_1") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The part is in no list, so whoever is stopped by it hears of the run.
	_, err := of.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{{Location: wire.Location{Connection: "c_nas", Path: "docs/a.txt"}}}})
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Run != "r_1" || e.Details.Transfer != "" ||
		!strings.Contains(e.Message, "docs/a.txt") || !strings.Contains(e.Message, "a part of the run r_1") || strings.Contains(e.Message, "cancel it. If") {
		t.Errorf("a deletion of the same file: %v", err)
	}
	if removed, err := of.Clear(t.Context()); err != nil || removed != 0 {
		t.Errorf("removed %d, %v", removed, err)
	}
	all, err := of.Parts(t.Context(), "r_1")
	if err != nil || len(all) != 1 || all[0].ID != id || all[0].State == wire.TransferCancelled {
		t.Errorf("the parts are %+v, %v", all, err)
	}
	if one, err := of.Get(t.Context(), id); err != nil || one.ID != id {
		t.Errorf("a look at it: %+v, %v", one, err)
	}
	if others, err := of.Parts(t.Context(), "r_2"); err != nil || len(others) != 0 {
		t.Errorf("the parts of another run are %+v, %v", others, err)
	}
	for _, call := range []func() error{
		func() error { _, err := of.Pause(t.Context(), "t_none"); return err },
		func() error { return of.Remove(t.Context(), "t_none") },
	} {
		if err := call(); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("an unknown id: %v", err)
		}
	}
}

// An engine ends in good order beside a look that waits for a server, and the next one goes on with it. The volumes are there before, so the run sees them.
func TestRunGoesOnWithTheNextEngine(t *testing.T) {
	n := newShownNAS(t)
	if err := os.MkdirAll(filepath.Join(n.home, "backup", "more"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.server.FreezeFolder("/docs/more")
	job, err := n.Jobs().Add(t.Context(), wire.NewJob{Name: "Docs", A: wire.Location{Connection: "c_nas", Path: "docs"}, B: n.here("backup"), Mode: wire.ModeCopy})
	if err != nil {
		t.Fatal(err)
	}
	run, err := n.Jobs().Compare(t.Context(), job.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); n.server.Held() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody asks for the folder")
		}
	}
	if err := n.realCore.Close(); err != nil {
		t.Errorf("the end beside a look: %v", err)
	}
	n.server.UnfreezeFolder("/docs/more")
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	if run = ready(t, n.Jobs(), run.ID); run.State != wire.RunReady || run.Look.FilesA != 2 {
		t.Errorf("the run is %+v", run)
	}
	n.sleep(true)
	n.sleep(false) // with a plan that waits, nothing happens
	if again, err := n.Jobs().Run(t.Context(), run.ID); err != nil || again.State != wire.RunReady {
		t.Errorf("after the sleep it is %+v, %v", again, err)
	}
}

// An encrypted folder can be anywhere in the target. What is copied there as it is, everybody can read who can read that folder, and nobody would notice:
// the name of the folder is a usual one. A copy by hand is refused, too.
func TestNoRunCopiesPlainFilesIntoAnEncryptedFolder(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/work")
	n.server.Mkdir("/work/vault")
	for _, c := range []store.Connection{encrypted("c_vault", "first", reference("", "c_nas", "work/vault")), encrypted("c_later", "second", reference("", "c_nas", "work/later")), encrypted("c_file", "third", reference("", "c_nas", "work/deep/name"))} {
		if err := n.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{"open.txt": "for everybody", "vault/secret.txt": "a secret", "vault/deep/er/secret.txt": "one more", "later/secret.txt": "the folder is only a name", "deep/name": "a file", "deep/fine.txt": "fine"} {
		whole := filepath.Join(n.home, "mine", filepath.FromSlash(path))
		if err := errors.Join(os.MkdirAll(filepath.Dir(whole), 0o700), os.WriteFile(whole, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	all := n.Jobs()
	job, err := all.Add(t.Context(), wire.NewJob{A: n.here("mine"), B: wire.Location{Connection: "c_nas", Path: "work"}, Mode: wire.ModeMirror})
	if err != nil {
		t.Fatal(err)
	}
	run, err := all.Compare(t.Context(), job.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if run = ready(t, all, run.ID); run.State != wire.RunReady {
		t.Fatalf("the plan is %+v", run)
	}
	got, err := all.Entries(t.Context(), run.ID, jobs.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range got.Entries {
		isSecret := strings.Contains(e.Path, "secret.txt") || e.Path == "deep/name"
		if isLeft := e.Group == "left" && e.Step == "none" && len(e.Choices) == 0 && e.Error != nil && strings.Contains(e.Error.Message, "This folder is encrypted. Use “c_"); isSecret != isLeft {
			t.Errorf("%s has the group %s and the step %s: %+v", e.Path, e.Group, e.Step, e.Error)
		}
		if e.Path == "vault" && e.Step != "none" {
			t.Errorf("the encrypted folder is %+v", e)
		}
	}
	if len(got.Entries) < 6 {
		t.Errorf("the plan has %+v", got.Entries)
	}
}

// All that is in an encrypted folder looks as if only the target had it, whether the original has a folder with that name or not. A mirror must not empty it.
func TestNoMirrorEmptiesAnEncryptedFolder(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/work")
	n.server.Mkdir("/work/old")
	n.server.WriteFile("/work/old/x.txt", "really only there")
	for _, name := range []string{"vault", "other"} {
		n.server.Mkdir("/work/" + name)
		if err := n.store.Add(encrypted("c_"+name, "first", reference("", "c_nas", "work/"+name))); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"a.txt", "deep/b.txt"} {
			at := wire.Location{Connection: "c_" + name, Path: path}
			if folder := folderAbove(at); folder.Path != "" {
				if err := n.files.MakeFolder(t.Context(), folder); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := n.files.NewFile(t.Context(), at, []byte("a secret")); err != nil {
				t.Fatal(err)
			}
		}
	}
	mine := filepath.Join(n.home, "mine")
	if err := errors.Join(os.MkdirAll(filepath.Join(mine, "vault"), 0o700), os.WriteFile(filepath.Join(mine, "vault", "c.txt"), []byte("mine"), 0o600), os.WriteFile(filepath.Join(mine, "open.txt"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	all := n.Jobs()
	job, err := all.Add(t.Context(), wire.NewJob{A: n.here("mine"), B: wire.Location{Connection: "c_nas", Path: "work"}, Mode: wire.ModeMirror})
	if err != nil {
		t.Fatal(err)
	}
	run, err := all.Compare(t.Context(), job.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if run = ready(t, all, run.ID); run.State != wire.RunReady {
		t.Fatalf("the plan is %+v", run)
	}
	got, err := all.Entries(t.Context(), run.ID, jobs.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, e := range got.Entries {
		if e.Step == "delete" || slices.Contains(e.Choices, "do") && strings.Contains(e.Path, "/") {
			deleted = append(deleted, e.Path)
		}
	}
	if !slices.Equal(deleted, []string{"old", "old/x.txt"}) {
		t.Errorf("the plan deletes %q", deleted)
	}
}

// Two folders of this computer need no store of the connections, but only that says which of them is encrypted. So the plan waits for it.
func TestPlanWaitsForTheStore(t *testing.T) {
	n := newShownNAS(t)
	if err := errors.Join(os.Mkdir(filepath.Join(n.home, "mine"), 0o700), os.MkdirAll(filepath.Join(n.home, "copy", "vault"), 0o700), os.WriteFile(filepath.Join(n.home, "mine", "a.txt"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := n.store.Add(encrypted("c_vault", "first", reference("", wire.LocalID, n.here("copy/vault").Path))); err != nil {
		t.Fatal(err)
	}
	if _, err := n.files.NewFile(t.Context(), wire.Location{Connection: "c_vault", Path: "a.txt"}, []byte("a secret")); err != nil {
		t.Fatal(err)
	}
	all := n.Jobs()
	job, err := all.Add(t.Context(), wire.NewJob{A: n.here("mine"), B: n.here("copy"), Mode: wire.ModeMirror})
	if err != nil {
		t.Fatal(err)
	}
	n.store.isLocked.Store(true)
	run, err := all.Compare(t.Context(), job.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); run.Reason == nil; time.Sleep(5 * time.Millisecond) {
		if run, err = all.Run(t.Context(), run.ID); err != nil || run.State != wire.RunLooking || time.Now().After(end) {
			t.Fatalf("with a locked store the run is %+v, %v", run, err)
		}
	}
	if run.Reason.Code != wire.CodeStoreLocked {
		t.Errorf("it waits for %+v", run.Reason)
	}
	n.store.isLocked.Store(false)
	n.StoreOpened()
	run = ready(t, all, run.ID)
	got, err := all.Entries(t.Context(), run.ID, jobs.Filter{Group: "only_there"})
	if err != nil || run.State != wire.RunReady || len(got.Entries) != 0 {
		t.Errorf("the run is %+v and would delete %+v, %v", run, got.Entries, err)
	}
}
