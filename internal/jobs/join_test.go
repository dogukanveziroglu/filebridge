package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The questions in this file are about everything that a run needs: the look and the memory, the plan, the service, the work, the parts in the queue and
// the servers. Each is one that none of these can answer alone, with the real queue and real files. Two more are in internal/engine/jobs_join_test.go and
// in ui/e2e/fake.jobs.spec.ts.

// files are those of this computer, and say what otherwise internal/engine says.
type files struct {
	*transfer.Files
	queue.OnePlace
	// hides returns what the list of a folder lacks, although it says that it is complete.
	hides func(folder string) []string
	// asked is called right before somebody asks for one name.
	asked func(path string)
}

func (f *files) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if f.asked != nil {
		f.asked(at.Path)
	}
	return f.Files.Detail(ctx, at)
}

func (f *files) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	l, err := f.Files.List(ctx, at)
	if f.hides != nil {
		hidden := f.hides(at.Path)
		l.Entries = slices.DeleteFunc(l.Entries, func(e wire.Entry) bool { return slices.Contains(hidden, e.Name) })
	}
	return l, err
}
func (*files) Lists(at wire.Location) (string, int)                 { return at.Connection, 4 }
func (*files) MayBeSide(context.Context, wire.Location, bool) error { return nil }
func (*files) User(wire.Location) (string, error)                   { return "", nil }
func (*files) KeepsOut(context.Context, wire.Location, []string) (map[string]string, error) {
	return nil, nil
}

// world is two folders of this computer with an engine for them.
type world struct {
	*testing.T
	runtime *rcl.Runtime
	files   *files
	db      *state.DB
	queue   *queue.Service
	jobs    *jobs.Service
	at      map[string]string // "a" and "b", as full paths
	clock   time.Time
	ever    map[string]bool // every content that there has ever been
}

func newWorld(t *testing.T) *world {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{T: t, at: map[string]string{"a": filepath.Join(base, "Documents"), "b": filepath.Join(base, "backup")}, ever: map[string]bool{}, clock: time.Date(2026, 12, 1, 12, 0, 0, 123456700, time.UTC)}
	for _, dir := range w.at {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, t.TempDir())
	}
	w.runtime, err = rcl.Start(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: store.NewMemory(), Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.runtime.Close(context.Background()) })
	w.files = &files{Files: transfer.New(w.runtime)}
	if w.db, err = teststate.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.db.Close() })
	w.begin()
	t.Cleanup(w.end)
	return w
}

// begin starts an engine, and end stops it in good order. What it has sent goes on.
func (w *world) begin() {
	w.Helper()
	var err error
	if w.queue, err = queue.Open(w.db, w.files, w.files, slog.New(slog.DiscardHandler)); err != nil {
		w.Fatal(err)
	}
	w.jobs, err = jobs.Open(context.Background(), jobs.Config{DB: w.db, Files: w.files, Queue: w.queue, Logger: slog.New(slog.DiscardHandler), Now: time.Now})
	if err != nil {
		w.Fatal(err)
	}
}

func (w *world) end() {
	if w.jobs != nil {
		_ = w.jobs.Close(context.Background())
	}
	_ = w.queue.Close(context.Background())
}

// side is the place of one of the two folders.
func (w *world) side(side string) wire.Location {
	path, ok := names.InBuiltIn(filepath.ToSlash(w.at[side]), names.HasDrives)
	if !ok {
		w.Fatalf("%s is on no drive", w.at[side])
	}
	place, err := w.runtime.OnDrive(wire.Location{Connection: wire.LocalID, Path: path})
	if err != nil {
		w.Fatal(err)
	}
	return place.Location
}

// write makes a file, each time with a content that nothing else has and with a later time. It returns the content.
func (w *world) write(side, path string, more ...string) string {
	w.Helper()
	text := fmt.Sprintf("%05d", len(w.ever)) + strings.Join(more, "")
	w.ever[text] = true
	w.writeAs(side, path, text)
	return text
}

func (w *world) writeAs(side, path, text string) {
	w.Helper()
	full := filepath.Join(w.at[side], filepath.FromSlash(path))
	w.clock = w.clock.Add(time.Minute + time.Duration(len(w.ever))*time.Second)
	err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o700), os.WriteFile(full, []byte(text), 0o600))
	if err == nil {
		err = os.Chtimes(full, w.clock, w.clock)
	}
	if err != nil {
		w.Fatal(err)
	}
}

// tree returns what a side has, by path, and apart from that what is in its trash.
func (w *world) tree(side string) (here map[string]string, trash []string) {
	w.Helper()
	here = map[string]string{}
	err := filepath.WalkDir(w.at[side], func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		text, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		path, err := filepath.Rel(w.at[side], full)
		if path = filepath.ToSlash(path); strings.Contains(path, names.Trash) {
			trash = append(trash, string(text))
		} else {
			here[path] = string(text)
		}
		return err
	})
	if err != nil {
		w.Fatal(err)
	}
	slices.Sort(trash)
	return here, trash
}

// nothingIsLost is the question of all tests: every content that there has ever been is still somewhere, but for those that a program has written over.
func (w *world) nothingIsLost(when string, but ...string) {
	w.Helper()
	found := map[string]bool{}
	for _, side := range []string{"a", "b"} {
		here, trash := w.tree(side)
		for _, text := range slices.Concat(slices.Collect(maps.Values(here)), trash) {
			found[text] = true
		}
	}
	for text := range w.ever {
		if !found[text] && !slices.Contains(but, text) {
			w.Errorf("%s: %q is nowhere any more", when, text)
		}
	}
}

func (w *world) add(mode wire.Mode) wire.Job {
	w.Helper()
	j, err := w.jobs.Add(w.Context(), wire.NewJob{Name: "Backup", A: w.side("a"), B: w.side("b"), Mode: mode})
	if err != nil {
		w.Fatal(err)
	}
	return j
}

// until waits for a run that is as a function says.
func (w *world) until(id, what string, is func(r wire.Run) bool) wire.Run {
	w.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		r, err := w.jobs.Run(w.Context(), id)
		if err != nil {
			w.Fatal(err)
		}
		if is(r) {
			return r
		}
		if time.Now().After(end) || r.State == wire.RunEnded {
			w.Fatalf("the run is not %s: %+v", what, r)
		}
	}
}

func isReady(r wire.Run) bool  { return r.State == wire.RunReady }
func hasEnded(r wire.Run) bool { return r.State == wire.RunEnded }

// look compares the two sides and returns the plan.
func (w *world) look(job string) wire.Run {
	w.Helper()
	r, err := w.jobs.Compare(w.Context(), job, false)
	if err != nil {
		w.Fatal(err)
	}
	return w.until(r.ID, "ready", func(r wire.Run) bool { return isReady(r) || hasEnded(r) })
}

// kinds returns the brakes of a run, each once.
func kinds(r wire.Run) (all []string) {
	for _, b := range r.Brakes {
		all = append(all, b.Kind)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// start begins the work of a plan, with yes to all of its brakes, and waits for its end.
func (w *world) start(r wire.Run) wire.Run {
	w.Helper()
	if _, err := w.jobs.Start(w.Context(), r.ID, wire.StartRun{Seen: r.Seen, Accept: kinds(r)}); err != nil {
		w.Fatal(err)
	}
	return w.until(r.ID, "at its end", hasEnded)
}

func (w *world) entries(run string, f jobs.Filter) map[string]wire.RunEntry {
	w.Helper()
	all := map[string]wire.RunEntry{}
	for {
		page, err := w.jobs.Entries(w.Context(), run, f)
		if err != nil {
			w.Fatal(err)
		}
		for _, e := range page.Entries {
			all[e.Path] = e
		}
		if page.Next == nil {
			return all
		}
		f.Cursor = *page.Next
	}
}

// groups returns the numbers of a plan, such as "gone b 2".
func groups(r wire.Run) (all []string) {
	for _, g := range r.Groups {
		all = append(all, strings.Join(strings.Fields(fmt.Sprintf("%s %s %d", g.Group, g.To, g.Files)), " "))
	}
	slices.Sort(all)
	return all
}

// 1. Does a mirror make B like A, and does the next look find nothing? What the target shows of a copy becomes a result and then a line, and
// the list of the next look has to say the same as that line. Renames are renames, and nothing that B had is lost.
func TestJoinMirrorAndLookAgain(t *testing.T) {
	w := newWorld(t)
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 30 {
		w.write("a", fmt.Sprintf("%c/%c/%02d.txt", 'a'+rune(random.IntN(3)), 'x'+rune(random.IntN(3)), i))
	}
	w.write("b", "only/there.txt")
	w.write("b", "a/x/other.txt")
	job := w.add(wire.ModeMirror)
	for round := range 4 {
		done := w.start(w.look(job.ID))
		if done.Result != wire.ResultDone {
			t.Fatalf("round %d: %+v", round, done)
		}
		a, _ := w.tree("a")
		if b, _ := w.tree("b"); !maps.Equal(a, b) {
			t.Fatalf("round %d: B has %v, and A %v", round, b, a)
		}
		if again := w.look(job.ID); len(again.Groups) != 0 || again.Look.Equal != int64(len(a)) {
			t.Fatalf("round %d: the next look finds %v, and %d of %d files that are the same", round, groups(again), again.Look.Equal, len(a))
		}
		paths := slices.Sorted(maps.Keys(a))
		renamed, changed, gone := paths[0], paths[1], paths[2]
		if err := errors.Join(os.Rename(filepath.Join(w.at["a"], renamed), filepath.Join(w.at["a"], fmt.Sprintf("renamed %d.txt", round))), os.Remove(filepath.Join(w.at["a"], gone))); err != nil {
			t.Fatal(err)
		}
		w.writeAs("a", changed, a[changed]) // as large as before, with another time
		w.write("a", "new/file.txt", strings.Repeat("x", round))
		if plan := groups(w.look(job.ID)); !slices.Contains(plan, "moved b 1") || !slices.Contains(plan, "gone b 1") {
			t.Errorf("round %d: the plan is %q", round, plan)
		}
	}
	w.nothingIsLost("at the end")
}

// 2. Is only that done which the plan has shown? Between the plan and its step, people go on working at both sides.
func TestJoinChangesAfterThePlan(t *testing.T) {
	w := newWorld(t)
	twice := w.write("a", "edited") // both sides write over it, so it is gone by the will of people
	for _, name := range []string{"replaced", "deleted", "back", "folder/one", "folder/two"} {
		w.write("a", name)
	}
	job := w.add(wire.ModeMirror)
	w.start(w.look(job.ID))
	for _, name := range []string{"replaced", "edited"} {
		w.write("a", name, "changed")
	}
	for _, name := range []string{"deleted", "back", "folder"} {
		if err := os.RemoveAll(filepath.Join(w.at["a"], name)); err != nil {
			t.Fatal(err)
		}
	}
	plan := w.look(job.ID)
	edited, back := w.write("b", "edited", "by somebody"), w.write("a", "back")
	late := w.write("b", "folder/new")
	done := w.start(plan)
	if done.Result != wire.ResultNeedsYou || done.Steps.Failed != 3 {
		t.Errorf("the run is %+v", done)
	}
	b, _ := w.tree("b")
	if b["edited"] != edited || b["folder/new"] != late || b["back"] == "" || b["deleted"] != "" || b["back"] == back {
		t.Errorf("B has %v", b)
	}
	for path, e := range w.entries(plan.ID, jobs.Filter{State: "failed"}) {
		if e.Error == nil || e.Error.Code != wire.CodeChanged {
			t.Errorf("%s has failed with %+v", path, e.Error)
		}
	}
	w.nothingIsLost("after the run", twice)
	w.start(w.look(job.ID)) // the next run sees it as it is now, and a person says yes
	a, _ := w.tree("a")
	if b, _ = w.tree("b"); !maps.Equal(a, b) {
		t.Errorf("after the next run, B has %v, and A %v", b, a)
	}
	w.nothingIsLost("after the next run", twice)
}

// 3. Does an engine that ends at any moment leave a run that goes on, and nothing twice? The rows of the plan, the parts and the stage of the run
// are three things in one database.
func TestJoinEngineEnds(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			w, random := newWorld(t), rand.New(rand.NewPCG(seed, 3))
			for i := range 60 {
				w.write("a", fmt.Sprintf("%d/%02d", i%7, i), strings.Repeat("x", random.IntN(100_000)))
			}
			for i := range 15 {
				w.write("b", fmt.Sprintf("old/%d", i))
			}
			r, err := w.jobs.Compare(t.Context(), w.add(wire.ModeMirror).ID, false)
			if err != nil {
				t.Fatal(err)
			}
			ends := func() {
				time.Sleep(time.Duration(random.IntN(40)) * time.Millisecond)
				w.end()
				w.begin()
			}
			ends()
			r = w.until(r.ID, "ready", isReady)
			if _, err := w.jobs.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen, Accept: kinds(r)}); err != nil {
				t.Fatal(err)
			}
			for range 1 + random.IntN(4) {
				ends()
			}
			if r = w.until(r.ID, "at its end", hasEnded); r.Result != wire.ResultDone {
				t.Errorf("the run has ended as %+v", r)
			}
			a, _ := w.tree("a")
			if b, trash := w.tree("b"); !maps.Equal(a, b) || len(trash) != 15 {
				t.Errorf("B has %d files, want %d, and %d in the trash", len(b), len(a), len(trash))
			}
			if parts, err := w.queue.Parts(t.Context(), r.ID); err != nil || len(parts) != 0 {
				t.Errorf("parts are left: %+v, %v", parts, err)
			}
			w.nothingIsLost("after the run")
		})
	}
}

// 4. Is nothing deleted because of a list that lies? A name that the list of A lacks is asked for right before its step, one by one and for many at once.
func TestJoinListHidesNames(t *testing.T) {
	for _, hidden := range []int{1, 15} {
		t.Run(fmt.Sprint(hidden), func(t *testing.T) {
			w := newWorld(t)
			var missing []string
			for i := range 40 {
				w.write("a", fmt.Sprintf("folder/%02d", i))
				if i < hidden {
					missing = append(missing, fmt.Sprintf("%02d", i))
				}
			}
			job := w.add(wire.ModeMirror)
			w.start(w.look(job.ID))
			w.files.hides = func(folder string) []string {
				if strings.HasPrefix(folder, w.side("a").Path) {
					return missing
				}
				return nil
			}
			plan := w.look(job.ID)
			if got := groups(plan); !slices.Equal(got, []string{fmt.Sprintf("gone b %d", hidden)}) {
				t.Fatalf("the plan is %q", got)
			}
			done := w.start(plan)
			if b, trash := w.tree("b"); len(b) != 40 || len(trash) != 0 || done.Steps.Done != 0 {
				t.Errorf("with %d hidden names, B has %d files, and %d in the trash: %+v", hidden, len(b), len(trash), done)
			}
		})
	}
}

// 5. Is a run that is paused in nobody's way? Its parts hold the places of files until they are taken back, and the page says that nothing happens any more.
func TestJoinPauseFreesAllPlaces(t *testing.T) {
	w := newWorld(t)
	for i := range 200 {
		w.write("a", fmt.Sprintf("%03d", i), strings.Repeat("x", 200_000))
	}
	plan := w.look(w.add(wire.ModeCopy).ID)
	if _, err := w.jobs.Start(t.Context(), plan.ID, wire.StartRun{Seen: plan.Seen}); err != nil {
		t.Fatal(err)
	}
	w.until(plan.ID, "at work", func(r wire.Run) bool { return r.Steps.Done > 0 })
	paused, err := w.jobs.Pause(t.Context(), plan.ID)
	if err != nil || paused.State != wire.RunPaused {
		t.Fatalf("got %+v, %v", paused, err)
	}
	folder := w.side("a")
	folder.Path += "/199"
	tr, err := w.queue.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(folder)})
	if err != nil {
		t.Fatalf("a paused run is in the way: %v", err)
	}
	for end := time.Now().Add(20 * time.Second); tr.State != wire.TransferFinished; tr, err = w.queue.Get(t.Context(), tr.ID) {
		if err != nil || time.Now().After(end) {
			t.Fatalf("got %+v, %v", tr, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := w.jobs.Resume(t.Context(), plan.ID); err != nil {
		t.Fatal(err)
	}
	done := w.until(plan.ID, "at its end", hasEnded)
	b, _ := w.tree("b")
	if done.Steps.Done != 199 || done.Steps.Failed != 1 || len(b) != 199 {
		t.Errorf("after the pause: %+v, and %d files", done, len(b))
	}
	for path, text := range b {
		if len(text) != 200_005 {
			t.Errorf("%s has %d bytes", path, len(text))
		}
	}
}

// A run of a script begins while everything is paused, and another pause comes in the middle of its work, with a new engine in it. It comes later and does
// all of it, and nothing of it counts as failed.
func TestJoinPauseForAll(t *testing.T) {
	w := newWorld(t)
	for i := range 200 {
		w.write("a", fmt.Sprintf("%03d", i), strings.Repeat("x", 400_000))
	}
	pause := func() {
		t.Helper()
		if is, err := w.queue.PauseAll(t.Context(), wire.NewPause{}); err != nil || !is.Paused {
			t.Fatalf("%+v, %v", is, err)
		}
	}
	goOn := func() {
		t.Helper()
		if _, err := w.queue.ResumeAll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	waits := func(r wire.Run) bool { return r.Reason != nil && r.Reason.Code == wire.CodePaused }
	pause()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if is, err := w.jobs.Check(ctx, wire.NewJob{Name: "Another one", Mode: wire.ModeCopy, A: w.side("a"), B: w.side("b")}); err != nil || !is.B.Writes {
		t.Errorf("somebody looks at the dialog of a job in the pause: %+v, %v", is, err)
	}
	r, err := w.jobs.Compare(t.Context(), w.add(wire.ModeCopy).ID, true)
	if err != nil {
		t.Fatal(err)
	}
	w.until(r.ID, "waiting for the end of the pause", waits)
	time.Sleep(300 * time.Millisecond)
	if b, _ := w.tree("b"); len(b) > 0 {
		t.Errorf("%d files were copied in the pause", len(b))
	}
	goOn()
	w.until(r.ID, "at work", func(r wire.Run) bool { return r.Steps.Done > 0 })
	pause()
	w.until(r.ID, "waiting in its work", waits)
	time.Sleep(200 * time.Millisecond)
	before, _ := w.tree("b")
	w.end()
	w.begin()
	time.Sleep(300 * time.Millisecond)
	if b, _ := w.tree("b"); len(b) > len(before) {
		t.Errorf("%d files were there at the pause, and %d after a new start", len(before), len(b))
	}
	goOn()
	done := w.until(r.ID, "at its end", hasEnded)
	if b, _ := w.tree("b"); done.Result != wire.ResultDone || done.Steps.Done != 200 || done.Steps.Failed != 0 || len(b) != 200 {
		t.Errorf("after the pause: %+v, and %d files", done, len(b))
	}
}

// A run that waits for another one in the same folder, or for a transfer there, waits for the end of the pause as well, because that one does. If it only said
// that something is in its way, a command would stand still with it, and after a day it would be stopped and need somebody.
func TestJoinPauseBehindAnother(t *testing.T) {
	w := newWorld(t)
	w.write("a", "one/x")
	w.write("a", "two/x")
	into := func(name string) wire.Location {
		at := w.side("b")
		at.Path += "/" + name
		return at
	}
	isSo := func(id, what string, code wire.Code) {
		t.Helper()
		w.until(id, what, func(r wire.Run) bool { return r.Reason != nil && r.Reason.Code == code && r.WaitsSince != nil })
	}
	pauses := func(is bool) {
		t.Helper()
		_, err := w.queue.ResumeAll(t.Context())
		if is {
			_, err = w.queue.PauseAll(t.Context(), wire.NewPause{})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	first, err := w.jobs.Compare(t.Context(), w.add(wire.ModeCopy).ID, true)
	if err != nil {
		t.Fatal(err)
	}
	w.until(first.ID, "at its end", hasEnded)
	w.write("a", "one/y")

	other, err := w.jobs.Add(t.Context(), wire.NewJob{Name: "Another one", A: w.side("a"), B: into("one"), Mode: wire.ModeCopy})
	if err != nil {
		t.Fatal(err)
	}
	pauses(true)
	if first, err = w.jobs.Compare(t.Context(), first.Job, true); err != nil {
		t.Fatal(err)
	}
	isSo(first.ID, "waiting for the end of the pause", wire.CodePaused)
	second, err := w.jobs.Compare(t.Context(), other.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	isSo(second.ID, "waiting for it too", wire.CodePaused)
	pauses(false)
	w.until(first.ID, "at its end", hasEnded)
	w.until(second.ID, "at its end", hasEnded)
}

// The same for a run that waits for a transfer of somebody in the middle of its work.
func TestJoinPauseBehindATransfer(t *testing.T) {
	w := newWorld(t)
	w.write("a", "one/x")
	w.write("b", "one/old")
	r := w.look(w.add(wire.ModeCopy).ID)
	pauses := func() {
		t.Helper()
		if _, err := w.queue.PauseAll(t.Context(), wire.NewPause{}); err != nil {
			t.Fatal(err)
		}
	}
	goesOn := func() {
		t.Helper()
		if _, err := w.queue.ResumeAll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	waitsWith := func(code wire.Code) {
		t.Helper()
		w.until(r.ID, "waiting with "+string(code), func(r wire.Run) bool { return r.Reason != nil && r.Reason.Code == code })
	}
	folder := w.side("b")
	folder.Path += "/one"
	pauses() // so that the transfer has done nothing yet
	inTheWay, err := w.queue.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(folder)})
	if err == nil {
		_, err = w.queue.Pause(t.Context(), inTheWay.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	goesOn()
	if _, err := w.jobs.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen}); err != nil {
		t.Fatal(err)
	}
	waitsWith(wire.CodeInUse)
	pauses()
	waitsWith(wire.CodePaused)
	goesOn()
	waitsWith(wire.CodeInUse)
	if _, err := w.queue.Cancel(t.Context(), inTheWay.ID); err != nil {
		t.Fatal(err)
	}
	w.until(r.ID, "at its end", hasEnded)
}

// A run can be cancelled while everything is paused, and that does not wait for the end of the pause.
func TestJoinCancelInAPause(t *testing.T) {
	w := newWorld(t)
	for i := range 200 {
		w.write("a", fmt.Sprintf("%03d", i), strings.Repeat("x", 400_000))
	}
	r, err := w.jobs.Compare(t.Context(), w.add(wire.ModeCopy).ID, true)
	if err != nil {
		t.Fatal(err)
	}
	w.until(r.ID, "at work", func(r wire.Run) bool { return r.Steps.Done > 0 })
	if _, err := w.queue.PauseAll(t.Context(), wire.NewPause{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.jobs.Cancel(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	if done := w.until(r.ID, "at its end", hasEnded); done.Result != wire.ResultCancelled {
		t.Errorf("got %+v", done)
	}
	if b, _ := w.tree("b"); slices.ContainsFunc(slices.Collect(maps.Keys(b)), func(path string) bool { return strings.Contains(path, ".partial") }) {
		t.Errorf("the rest of a copy stays: %q", slices.Collect(maps.Keys(b)))
	}
}

// 6. Does a choice change exactly what it says, also around it? A choice for one file deep in a folder that would go settles all folders above it, and whoever
// has seen the plan before can not begin it any more.
func TestJoinChoiceInAFolderThatGoes(t *testing.T) {
	w := newWorld(t)
	w.write("a", "stays")
	for _, name := range []string{"old/deep/er/keep", "old/deep/er/go", "old/other/go"} {
		w.write("a", name)
	}
	job := w.add(wire.ModeMirror)
	w.start(w.look(job.ID))
	if err := os.RemoveAll(filepath.Join(w.at["a"], "old")); err != nil {
		t.Fatal(err)
	}
	before := w.look(job.ID)
	if before.Steps.Total != 1 || !slices.Equal(groups(before), []string{"gone b 3"}) {
		t.Fatalf("the plan has %d steps and %q", before.Steps.Total, groups(before))
	}
	inside := w.entries(before.ID, jobs.Filter{Group: "gone"})
	after, err := w.jobs.Choose(t.Context(), before.ID, wire.Choose{IDs: []string{inside["old/deep/er/keep"].ID}, Choice: "leave"})
	if err != nil || after.Seen == before.Seen {
		t.Fatalf("got %+v, %v", after, err)
	}
	if _, err := w.jobs.Start(t.Context(), before.ID, wire.StartRun{Seen: before.Seen}); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("a plan that nobody has seen begins: %v", err)
	}
	w.start(after)
	if b, trash := w.tree("b"); len(b) != 2 || b["old/deep/er/keep"] == "" || len(trash) != 2 {
		t.Errorf("B has %v, and the trash %q", b, trash)
	}
	if again := w.look(job.ID); len(again.Groups) != 0 { // somebody wants it so
		t.Errorf("the next look asks again: %q", groups(again))
	}
}

// 7. Does an empty original cost nothing until somebody says so? The brake is found with the plan, asked about by the service, and what goes then can be found in
// the trash by the run.
func TestJoinEmptyOriginal(t *testing.T) {
	w := newWorld(t)
	for i := range 12 {
		w.write("a", fmt.Sprintf("%d/%d", i%3, i))
	}
	job := w.add(wire.ModeMirror)
	w.start(w.look(job.ID))
	if err := errors.Join(os.RemoveAll(w.at["a"]), os.Mkdir(w.at["a"], 0o700)); err != nil {
		t.Fatal(err)
	}
	plan := w.look(job.ID)
	_, err := w.jobs.Start(t.Context(), plan.ID, wire.StartRun{Seen: plan.Seen})
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeNeedsAnswer || e.Details == nil || !slices.ContainsFunc(e.Details.Brakes, func(b wire.Brake) bool { return b.Kind == wire.BrakeEmpty && b.Side == "a" }) {
		t.Fatalf("got %v", err)
	}
	if b, _ := w.tree("b"); len(b) != 12 {
		t.Fatalf("B has %v", b)
	}
	// The same as a script: nobody has seen it, so it stops.
	unseen, err := w.jobs.Compare(t.Context(), job.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if unseen = w.until(unseen.ID, "at its end", hasEnded); unseen.Result != wire.ResultStopped || len(unseen.Brakes) == 0 {
		t.Errorf("a run without a person has ended as %+v", unseen)
	}
	plan = w.look(job.ID)
	w.start(plan)
	page, err := w.queue.Trash(t.Context(), wire.TrashFilter{Run: &plan.ID}, "")
	if b, trash := w.tree("b"); err != nil || len(b) != 0 || len(trash) != 12 || len(page.Entries) != 3 {
		t.Errorf("B has %v, %d files in the trash, and the run %d things there, %v", b, len(trash), len(page.Entries), err)
	}
	w.nothingIsLost("after the run")
}

// 8. Can the engine find out that two files are the same, and does it remember that? Reading begins with a choice and ends with a line, and copies nothing.
func TestJoinSameContent(t *testing.T) {
	w := newWorld(t)
	same := w.write("a", "same")
	w.writeAs("b", "same", same) // later
	w.write("a", "other")
	other := w.write("b", "other")
	job := w.add(wire.ModeMirror)
	plan := w.look(job.ID)
	all := w.entries(plan.ID, jobs.Filter{})
	if len(all) != 2 || !slices.Contains(all["same"].Choices, "read") || !slices.Contains(all["other"].Choices, "read") {
		t.Fatalf("the plan is %+v", all)
	}
	if _, err := w.jobs.Choose(t.Context(), plan.ID, wire.Choose{IDs: []string{all["same"].ID, all["other"].ID}, Choice: "read"}); err != nil {
		t.Fatal(err)
	}
	now := w.until(plan.ID, "ready with one entry", func(r wire.Run) bool { return isReady(r) && len(w.entries(r.ID, jobs.Filter{State: "open"})) == 1 })
	b, _ := w.tree("b")
	if b["same"] != same || b["other"] != other {
		t.Errorf("reading has changed something: %v", b)
	}
	if again := w.look(job.ID); again.ID == now.ID || again.Look.Equal != 1 || len(again.Groups) != 1 {
		t.Errorf("the next look has forgotten it: %+v", again)
	}
}
