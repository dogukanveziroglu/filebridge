//go:build unix

package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// workFiles are the files of the engine as a run sees them, but for what a job may have as a side: here it may have everything.
type workFiles struct{ compared }

func (workFiles) MayBeSide(context.Context, wire.Location, bool) error { return nil }
func (workFiles) User(wire.Location) (string, error)                   { return "", nil }
func (workFiles) KeepsOut(context.Context, wire.Location, []string) (map[string]string, error) {
	return nil, nil
}

// workNAS is an engine with runs between folders of all kinds of connections.
type workNAS struct {
	*shownNAS
	t    *testing.T
	jobs *jobs.Service
	at   time.Time                           // of the last file
	had  map[wire.Location]map[string]string // every content that a target has ever had, by its hash, with its path
}

func newWorkNAS(t *testing.T) *workNAS {
	t.Helper()
	n := &workNAS{shownNAS: newShownNAS(t), t: t, at: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)}
	var err error
	n.jobs, err = jobs.Open(t.Context(), jobs.Config{DB: n.db, Files: workFiles{compared{through: n.files, table: &mountTable{}}}, Queue: n.queue, Logger: slog.New(slog.DiscardHandler), Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.jobs.Close(context.Background()) })
	return n
}

// writes makes a file of this computer, each time with another content.
func (n *workNAS) writes(path, text string) {
	n.t.Helper()
	full := filepath.Join(n.home, filepath.FromSlash(path))
	n.at = n.at.Add(61 * time.Second)
	if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o700), os.WriteFile(full, []byte(text), 0o600), os.Chtimes(full, n.at, n.at)); err != nil {
		n.t.Fatal(err)
	}
}

// tree reads a folder of any connection as people see it: the hashes of its files by their paths, and those of what is in its trash.
func (n *workNAS) tree(root wire.Location) (files map[string]string, trash map[string]bool) {
	n.t.Helper()
	files, trash = map[string]string{}, map[string]bool{}
	for folders := []string{root.Path}; len(folders) > 0; folders = folders[1:] {
		l, err := n.files.List(n.t.Context(), wire.Location{Connection: root.Connection, Path: folders[0]})
		if wire.CodeOf(err) == wire.CodePathNotFound {
			continue // an object store has no folder without files
		}
		if err != nil {
			n.t.Fatalf("%s:%s: %v", root.Connection, folders[0], err)
		}
		for _, e := range l.Entries {
			if e.Kind == wire.Folder {
				folders = append(folders, e.Path)
				continue
			}
			sum, err := n.files.SHA256(n.t.Context(), wire.Location{Connection: root.Connection, Path: e.Path}, e)
			if err != nil {
				n.t.Fatalf("%s:%s: %v", root.Connection, e.Path, err)
			}
			if path := strings.TrimPrefix(strings.TrimPrefix(e.Path, root.Path), "/"); slices.ContainsFunc(strings.Split(path, "/"), names.IsTrash) {
				trash[sum] = true
			} else {
				files[names.WriteSlash(path, "／")] = sum // which each side writes in its own way
			}
		}
	}
	return files, trash
}

// has returns the files of a target, and asks whether each content that it has ever had is still there or in its trash.
func (n *workNAS) has(when string, root wire.Location) map[string]string {
	n.t.Helper()
	files, trash := n.tree(root)
	is := maps.Clone(trash)
	if n.had[root] == nil {
		n.had[root] = map[string]string{}
	}
	for path, sum := range files {
		is[sum], n.had[root][sum] = true, path
	}
	for sum, path := range n.had[root] {
		if !is[sum] {
			n.t.Errorf("%s: what %s:%s had as %q is nowhere any more", when, root.Connection, root.Path, path)
		}
	}
	return files
}

func (n *workNAS) until(id string, is func(r wire.Run) bool) wire.Run {
	n.t.Helper()
	for end := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Millisecond) {
		r, err := n.jobs.Run(n.t.Context(), id)
		if err != nil || time.Now().After(end) || r.State == wire.RunEnded && r.Result == wire.ResultStopped {
			n.t.Fatalf("the run is %+v, %+v, %v", r, r.Reason, err)
		}
		if is(r) {
			return r
		}
	}
}

// plans compares the two sides of a job.
func (n *workNAS) plans(job string) wire.Run {
	n.t.Helper()
	r, err := n.jobs.Compare(n.t.Context(), job, false)
	if err != nil {
		n.t.Fatal(err)
	}
	return n.until(r.ID, func(r wire.Run) bool { return r.State == wire.RunReady || r.State == wire.RunEnded })
}

// works does a plan, with yes to all that it asks.
func (n *workNAS) works(r wire.Run) wire.Run {
	n.t.Helper()
	if r.State == wire.RunEnded {
		return r
	}
	var yes []string
	for _, b := range r.Brakes {
		if !slices.Contains(yes, b.Kind) {
			yes = append(yes, b.Kind)
		}
	}
	if _, err := n.jobs.Start(n.t.Context(), r.ID, wire.StartRun{Seen: r.Seen, Accept: yes}); err != nil {
		n.t.Fatal(err)
	}
	return n.until(r.ID, func(r wire.Run) bool { return r.State == wire.RunEnded })
}

func (n *workNAS) add(name string, a, b wire.Location, mode wire.Mode) string {
	n.t.Helper()
	j, err := n.jobs.Add(n.t.Context(), wire.NewJob{Name: name, A: a, B: b, Mode: mode})
	if err != nil {
		n.t.Fatal(err)
	}
	return j.ID
}

// tells returns what has not been done, for the text of an error.
func (n *workNAS) tells(run string) (all []string) {
	page, err := n.jobs.Entries(n.t.Context(), run, jobs.Filter{})
	if err != nil {
		return []string{err.Error()}
	}
	for _, e := range page.Entries {
		if text := fmt.Sprintf("%s %s %s", e.Path, e.Group, e.State); e.Error != nil {
			all = append(all, text+": "+e.Error.Message)
		} else if e.State != "done" {
			all = append(all, text)
		}
	}
	return all
}

// A mirror goes from this computer to a place of each kind, and from there to a second folder of this computer: through encrypted folders, also one in another
// one, through a connection for a folder of another one, through a part of a combine, over SFTP and WebDAV and into a bucket. Meanwhile people work in the
// original and, with a job of their own, in the target. After each round all three have the same, the next look finds nothing, and nothing that a target has
// ever had is gone.
func TestWorkThroughConnections(t *testing.T) {
	n := newWorkNAS(t)
	dav := filepath.Join(n.home, "dav")
	if err := os.Mkdir(dav, 0o700); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(dav), LockSystem: webdav.NewMemLS()})
	t.Cleanup(web.Close)
	bucket := s3test.Start(t)
	n.server.Mkdir("/secret")
	n.server.Mkdir("/open")
	readable := []string{"filename_encryption", "off", "directory_name_encryption", "false"}
	for _, c := range []store.Connection{
		{ID: "c_dav", Label: "web", Type: "webdav", Options: map[string]string{"url": web.URL}},
		{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: bucket.Options()},
		encrypted("c_vault", "first", reference("", "c_nas", "secret")),
		encrypted("c_inner", "second", reference("", "c_vault", "in it")),
		encrypted("c_readable", "third", reference("", "c_dav", ""), readable...),
		encrypted("c_sealed", "fourth", reference("", "c_s3", "sealed")),
		{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_vault", "other")}},
		{ID: "c_both", Label: "both", Type: "combine", BuildsOn: []wire.Reference{reference("here", wire.LocalID, n.here("").Path), reference("there", "c_nas", "open")}},
	} {
		if err := n.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for _, folder := range []string{"in it", "other"} {
		if err := n.files.MakeFolder(t.Context(), wire.Location{Connection: "c_vault", Path: folder}); err != nil {
			t.Fatal(err)
		}
	}
	for i, to := range []wire.Location{
		{Connection: "c_vault", Path: "docs"}, {Connection: "c_inner", Path: "docs"}, {Connection: "c_readable", Path: "docs"}, {Connection: "c_sealed", Path: "docs"},
		{Connection: "c_alias", Path: "docs"}, {Connection: "c_both", Path: "there/docs"},
	} {
		t.Run(to.Connection, func(t *testing.T) {
			t.Parallel() // so many runs are at work side by side
			rounds := 4
			if to.Connection == "c_readable" { // rclone waits for 10 ms after each request over WebDAV
				rounds = 2
			}
			n := &workNAS{shownNAS: n.shownNAS, t: t, jobs: n.jobs, had: map[wire.Location]map[string]string{}, at: n.at.Add(time.Duration(i) * 1000 * time.Hour)}
			n.goesThereAndBack(to, fmt.Sprint("w", i), rounds, rand.New(rand.NewPCG(uint64(i), 9)))
		})
	}
}

func (n *workNAS) goesThereAndBack(to wire.Location, base string, rounds int, random *rand.Rand) {
	original, back, others := n.here(base+"/original"), n.here(base+"/back"), n.here(base+"/others")
	for _, folder := range []wire.Location{original, back, others, to} {
		if err := n.files.MakeFolder(n.t.Context(), folder); err != nil {
			n.t.Fatal(err)
		}
	}
	count := 0
	name := func() string {
		all := []string{"a", "b b", "ç", "d", "AC／DC", "f.txt"}
		path := all[random.IntN(len(all))]
		for random.IntN(2) == 0 && strings.Count(path, "/") < 3 {
			path += "/" + all[random.IntN(len(all))]
		}
		return path
	}
	puts := func(folder, path string) { // also in the place of a folder, or below a file
		at := base + "/" + folder
		for _, part := range strings.Split(path, "/") {
			at += "/" + part
			if info, err := os.Lstat(filepath.Join(n.home, at)); err == nil && (!info.IsDir() || at == base+"/"+folder+"/"+path) {
				_ = os.RemoveAll(filepath.Join(n.home, at))
			}
		}
		count++
		n.writes(at, fmt.Sprintf("%s %04d%s", base, count, strings.Repeat("x", random.IntN(40))))
	}
	for range 25 {
		puts("original", name())
	}
	there, andBack, ofOthers := n.add(base+" there", original, to, wire.ModeMirror), n.add(base+" back", to, back, wire.ModeMirror), n.add(base+" others", others, to, wire.ModeCopy)
	mirrors := func(what, job string, target wire.Location, want map[string]string) {
		n.t.Helper()
		r := n.works(n.plans(job))
		if r.Result != wire.ResultDone {
			n.t.Fatalf("%s: %+v, %q", what, r, n.tells(r.ID))
		}
		if got := n.has(what, target); !maps.Equal(got, want) {
			n.t.Fatalf("%s: the target has\n%v, want\n%v", what, got, want)
		}
		if again := n.plans(job); len(again.Groups) != 0 || again.Look.Equal != int64(len(want)) {
			n.t.Errorf("%s: the next look finds %+v, and %d of %d files that are the same: %q", what, again.Groups, again.Look.Equal, len(want), n.tells(again.ID))
		}
	}
	for round := range rounds {
		want, _ := n.tree(original)
		mirrors(fmt.Sprintf("round %d, there", round), there, to, want)
		mirrors(fmt.Sprintf("round %d, back", round), andBack, back, want)

		paths := slices.Sorted(maps.Keys(want))
		for _, i := range random.Perm(len(paths))[:min(6, len(paths))] {
			full := filepath.Join(n.home, base, "original", filepath.FromSlash(paths[i]))
			switch random.IntN(3) {
			case 0:
				_ = os.RemoveAll(full)
			case 1:
				puts("original", paths[i])
			default:
				_ = os.Rename(full, filepath.Join(n.home, base, "original", fmt.Sprintf("renamed %d %d", round, i)))
			}
		}
		for range 4 {
			puts("original", name())
			puts("others", name())
		}
		r := n.plans(ofOthers)
		for _, group := range r.Groups { // what they bring takes the place of other files
			if group.Group != "kind" && group.Group != "older" && group.Group != "other_changed" {
				continue
			}
			now, err := n.jobs.Choose(n.t.Context(), r.ID, wire.Choose{Group: group.Group, To: group.To, Choice: "do"})
			if err != nil {
				n.t.Fatal(err)
			}
			r = now
		}
		if r = n.works(r); r.Steps.Failed > 0 {
			n.t.Errorf("round %d, others: %+v, %q", round, r, n.tells(r.ID))
		}
		n.has(fmt.Sprintf("round %d, others", round), to)
	}
}

// In a bucket an old file makes its place free by itself, so it goes to the trash like something that is deleted. It is an old version all the same: the page
// brings back all that a run has deleted with one button, and each old version would come as a second file beside the new one.
func TestWorkReplacesInABucket(t *testing.T) {
	t.Run("without versions", func(t *testing.T) { workReplacesInABucket(t, s3test.Never, 1) })
	t.Run("with versions", func(t *testing.T) { workReplacesInABucket(t, s3test.Enabled, 0) }) // which the bucket lists by itself
}

func workReplacesInABucket(t *testing.T, versions s3test.Versioning, wantOld int) {
	n := newWorkNAS(t)
	bucket := s3test.Start(t)
	bucket.Set(func(s *s3test.Switches) { s.Versions = versions })
	if err := n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: bucket.Options()}); err != nil {
		t.Fatal(err)
	}
	to := wire.Location{Connection: "c_s3", Path: "docs"}
	bucket.Put("docs/changed", "old")
	bucket.Put("docs/extra", "only here")
	bucket.Put("docs/kind", "a file")
	n.writes("original/changed", "a new version")
	n.writes("original/kind/in", "it is a folder now")
	r := n.works(n.plans(n.add("Backup", n.here("original"), to, wire.ModeMirror)))
	if r.Result != wire.ResultDone {
		t.Fatalf("%+v, %q", r, n.tells(r.ID))
	}
	for replaced, want := range map[bool][]string{true: {"docs/changed"}, false: {"docs/extra", "docs/kind"}} {
		page, err := n.queue.Trash(t.Context(), wire.TrashFilter{Run: &r.ID, Replaced: &replaced}, "")
		var got []string
		for _, e := range page.Entries {
			got = append(got, e.Path)
		}
		if slices.Sort(got); err != nil || !slices.Equal(got, want) {
			t.Errorf("replaced is %v: %q, want %q, %v", replaced, got, want, err)
		}
	}
	old, err := n.queue.OldVersions(t.Context(), wire.Location{Connection: "c_s3", Path: "docs/changed"}, 10)
	if err != nil || len(old) != wantOld {
		t.Errorf("the old versions are %+v, want %d, %v", old, wantOld, err)
	}
}

// Where nothing can be replaced, the old file goes to the trash before its new version comes. If somebody ends the run between the two, the page and the commands
// say what is missing, and go by this: the row of the copy has the id of the entry in the trash, also if no step of the run is done yet.
func TestWorkSaysWhatIsMissingInABucket(t *testing.T) {
	n := newWorkNAS(t)
	bucket := s3test.Start(t)
	if err := n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: bucket.Options()}); err != nil {
		t.Fatal(err)
	}
	bucket.Put("docs/changed", "old")
	n.writes("original/changed", "a new version")
	r := n.plans(n.add("Backup", n.here("original"), wire.Location{Connection: "c_s3", Path: "docs"}, wire.ModeMirror))
	arrived := make(chan struct{}, 100)
	bucket.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation != "PutObject" || r.Key != "docs/changed" {
			return s3test.None
		}
		arrived <- struct{}{}
		return s3test.Hangs
	})
	if _, err := n.jobs.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen}); err != nil {
		t.Fatal(err)
	}
	<-arrived
	if _, err := n.jobs.Cancel(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	r = n.until(r.ID, func(r wire.Run) bool { return r.State == wire.RunEnded })
	page, err := n.jobs.Entries(t.Context(), r.ID, jobs.Filter{State: "left"})
	if err != nil || r.Result != wire.ResultCancelled || r.Steps.Done != 0 || len(page.Entries) != 1 || page.Entries[0].Step != "copy" || page.Entries[0].Trash == "" {
		t.Errorf("the run is %+v, and its rows are %+v, %v", r, page.Entries, err)
	}
	if _, isThere := bucket.Objects()["docs/changed"]; isThere {
		t.Error("nothing is missing, so this proves nothing")
	}
}

// A server stops to answer in the middle of the work, and somebody pauses the run: it says that it stops, and is only paused when nothing of it can be at work
// there any more. After that it goes on with the same plan. Then all connections end again and again, and nothing is done twice or not at all.
func TestWorkWithAServerThatDoesNotAnswer(t *testing.T) {
	n := newWorkNAS(t)
	to := wire.Location{Connection: "c_nas", Path: "target"}
	n.server.Mkdir("/target")
	n.had = map[wire.Location]map[string]string{}
	for i := range 60 {
		n.writes(fmt.Sprintf("original/%d/%02d", i%5, i), fmt.Sprintf("%02d%s", i, strings.Repeat("x", 20_000)))
	}
	job := n.add("Backup", n.here("original"), to, wire.ModeMirror)
	begins := func() wire.Run {
		t.Helper()
		r := n.plans(job)
		var yes []string
		for _, b := range r.Brakes {
			yes = append(yes, b.Kind)
		}
		r, err := n.jobs.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen, Accept: slices.Compact(yes)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	ends := func(what string, r wire.Run) {
		t.Helper()
		if r = n.until(r.ID, func(r wire.Run) bool { return r.State == wire.RunEnded }); r.Result != wire.ResultDone || r.Steps.Done != r.Steps.Total {
			t.Errorf("%s: %+v, %q", what, r, n.tells(r.ID))
		}
		want, _ := n.tree(n.here("original"))
		if got := n.has(what, to); !maps.Equal(got, want) {
			t.Errorf("%s: the target has %d files, want %d", what, len(got), len(want))
		}
		if again := n.plans(job); len(again.Groups) != 0 {
			t.Errorf("%s: the next look finds %+v, %q", what, again.Groups, n.tells(again.ID))
		}
	}

	// One folder does not answer, with one file for it. All others are copied.
	n.writes("original/silent/file", "nobody hears of it")
	n.server.Mkdir("/target/silent")
	r := begins()
	n.server.FreezeFolder("/target/silent")
	n.until(r.ID, func(r wire.Run) bool { return r.Steps.Done > 5 && n.server.Held() > 0 })
	paused := make(chan wire.Run, 1)
	go func() {
		r, _ := n.jobs.Pause(context.WithoutCancel(t.Context()), r.ID) // which waits for some seconds
		paused <- r
	}()
	n.until(r.ID, func(r wire.Run) bool {
		return r.State == wire.RunWorking && r.Reason != nil && r.Reason.Code == wire.CodeInUse
	})
	n.server.UnfreezeFolder("/target/silent")
	<-paused
	r = n.until(r.ID, func(r wire.Run) bool { return r.State == wire.RunPaused })
	if parts, err := n.queue.Parts(t.Context(), r.ID); err != nil || len(parts) != 0 {
		t.Errorf("a paused run has the parts %+v, %v", parts, err)
	}
	if r.Steps.Done == r.Steps.Total {
		t.Fatal("the run was faster than the pause")
	}
	if _, err := n.jobs.Resume(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	ends("after the pause", r)

	for i := range 20 {
		n.writes(fmt.Sprintf("original/%d/%02d", i%5, i), fmt.Sprintf("new %02d%s", i, strings.Repeat("y", 20_000)))
	}
	if err := errors.Join(os.RemoveAll(filepath.Join(n.home, "original", "4")), os.Rename(filepath.Join(n.home, "original", "3", "58"), filepath.Join(n.home, "original", "0", "58"))); err != nil {
		t.Fatal(err)
	}
	r = begins()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 3 {
			time.Sleep(time.Duration(50*(i+1)) * time.Millisecond)
			n.server.DropConnections()
		}
	}()
	<-done
	ends("after the lost connections", r)
}

// A copy of somebody waits for a server that is off, and it needs a file that a run wants to delete. The run waits for it, says so, and goes on when it has gone.
func TestWorkWaitsForACopyOfSomebody(t *testing.T) {
	n := newWorkNAS(t)
	for _, name := range []string{"original/stays", "target/stays", "target/needed", "target/other"} {
		n.writes(name, name[strings.IndexByte(name, '/'):])
	}
	options := n.server.Options()
	options["host"], options["port"] = "127.0.0.1", "1"
	delete(options, "pass")
	if err := n.store.Add(store.Connection{ID: "c_off", Label: "off", Type: "sftp", Options: options}); err != nil {
		t.Fatal(err)
	}
	copied, err := n.queue.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationCopy, Sources: wire.Sources(n.here("target/needed")), Target: &wire.Location{Connection: "c_off", Path: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	r := n.plans(n.add("Mirror", n.here("original"), n.here("target"), wire.ModeMirror))
	var yes []string
	for _, b := range r.Brakes {
		yes = append(yes, b.Kind)
	}
	if _, err := n.jobs.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen, Accept: slices.Compact(yes)}); err != nil {
		t.Fatal(err)
	}
	r = n.until(r.ID, func(r wire.Run) bool { return r.Reason != nil })
	if r.Reason.Code != wire.CodeInUse || r.Reason.Details == nil || r.Reason.Details.Transfer != copied.ID || r.WaitsSince == nil {
		t.Errorf("the run waits for %+v", r.Reason)
	}
	if _, err := os.Stat(filepath.Join(n.home, "target", "needed")); err != nil {
		t.Error(err)
	}
	if _, err := n.queue.Cancel(t.Context(), copied.ID); err != nil {
		t.Fatal(err)
	}
	if r = n.until(r.ID, func(r wire.Run) bool { return r.State == wire.RunEnded }); r.Result != wire.ResultDone || r.Steps.Done != 3 {
		t.Errorf("got %+v, %q", r, n.tells(r.ID))
	}
	want, _ := n.tree(n.here("original"))
	if got, trash := n.tree(n.here("target")); !maps.Equal(got, want) || len(trash) != 3 {
		t.Errorf("the target has %v and %d files in the trash", got, len(trash))
	}
}
