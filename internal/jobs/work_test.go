package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// workQueue does the parts with the files of the fakes, at once or when a test says so.
type workQueue struct {
	*fakeQueue
	b     *workBegun
	mu    sync.Mutex
	parts []*workPart // those that nobody has taken yet, in their order
	log   []string    // what each part was to do
	looks int         // how often somebody has asked for the parts
	count int
	// waits lets parts wait for the test. ends says how a thing ends, by its text in log, or nil if it is done.
	waits   bool
	ends    func(thing string) *queue.Result
	refuses func(p queue.Part) error
	untaken error    // what TakePart says
	given   []string // the parts that were given up
}

type workPart struct {
	queue.Part
	id     string
	state  wire.TransferState
	files  wire.FileCounts
	reason *wire.ErrorPayload
	things []string
}

func (q *workQueue) AddPart(_ *sql.Tx, p queue.Part) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.refuses != nil {
		if err := q.refuses(p); err != nil {
			return "", err
		}
	}
	q.count++
	part := &workPart{Part: p, id: fmt.Sprintf("t_%d", q.count), state: wire.TransferActive}
	for _, thing := range p.Things {
		text := string(p.Operation) + " " + thing.Source.Path
		if thing.Kind == wire.Folder {
			text += "/"
		}
		if p.Operation == wire.OperationMove || thing.Path != "" && "b"+strings.TrimPrefix(thing.Source.Path, "a") != thing.Path {
			text += " > " + thing.Path
		}
		if thing.Old != nil {
			text += " (new)"
		}
		if part.things = append(part.things, text); p.Operation != wire.OperationCopy || thing.Kind != wire.Folder {
			part.files.Total++
		}
	}
	q.parts, q.log = append(q.parts, part), append(q.log, strings.Join(part.things, ", "))
	if !q.waits {
		part.state = wire.TransferFinished
	}
	return part.id, nil
}

func (q *workQueue) view(p *workPart) wire.Transfer {
	return wire.Transfer{ID: p.id, Operation: p.Operation, Origin: wire.RunOrigin + p.Run, State: p.state, Files: p.files, Reason: p.reason}
}

func (q *workQueue) Parts(_ context.Context, run string) (all []wire.Transfer, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.looks++
	for _, p := range slices.Backward(q.parts) {
		if p.Run == run {
			all = append(all, q.view(p))
		}
	}
	return all, nil
}

func (q *workQueue) Cancel(_ context.Context, id string) (wire.Transfer, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, p := range q.parts {
		if p.id == id {
			p.state = wire.TransferCancelled
			return q.view(p), nil
		}
	}
	return wire.Transfer{}, wire.Errorf(wire.CodeNotFound, "no transfer has the id %q", id)
}

// GiveUp lets TakePart have the part, and Unanswered says that there is one deletion as long as it does not.
func (q *workQueue) GiveUp(_ *sql.Tx, id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.untaken, q.given = nil, append(q.given, id)
	return nil
}

func (q *workQueue) Unanswered(_ *sql.Tx, run string) (*wire.Unanswered, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !slices.ContainsFunc(q.parts, func(p *workPart) bool { return p.Run == run }) {
		return nil, nil
	}
	return &wire.Unanswered{Deletions: 1}, nil
}

func (q *workQueue) TakePart(_ *sql.Tx, id string) (results []queue.Result, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.IndexFunc(q.parts, func(p *workPart) bool { return p.id == id })
	if i < 0 || q.untaken != nil {
		return nil, q.untaken
	}
	p := q.parts[i]
	q.parts = slices.Delete(q.parts, i, i+1)
	for i, thing := range p.Things {
		r := queue.Result{Key: thing.Key, State: wire.ItemDone}
		if q.ends != nil {
			if is := q.ends(p.things[i]); is != nil {
				r, r.Key = *is, thing.Key
			}
		}
		if p.state == wire.TransferCancelled && r.State == wire.ItemDone {
			r = queue.Result{Key: thing.Key, State: wire.ItemCancelled}
		}
		if r.State == wire.ItemDone {
			q.does(p.Operation, thing, &r)
		}
		results = append(results, r)
	}
	return results, nil
}

// does changes the target as the queue does.
func (q *workQueue) does(operation wire.Operation, thing queue.Thing, r *queue.Result) {
	v := q.b.b
	switch operation {
	case wire.OperationCopy:
		size := int64(0)
		if thing.Kind == wire.Folder {
			v.put(thing.Path+"/", 0, time.Time{})
			return
		}
		if thing.Seen.Size != nil {
			size = *thing.Seen.Size
		}
		if thing.Old != nil {
			r.Trash = "x_" + thing.Path
		}
		v.put(thing.Path, size, *thing.Seen.MTime)
		r.Source, r.Target = compare.Save(thing.Seen), compare.Save(v.entries[thing.Path])
	case wire.OperationMove:
		e := v.entries[thing.Source.Path]
		v.drop(thing.Source.Path)
		v.put(thing.Path, *e.Size, *e.MTime)
	default:
		r.Trash = "x_" + thing.Source.Path
		v.drop(thing.Source.Path)
	}
}

func (q *workQueue) Told(ids ...string) {
	for _, id := range ids {
		q.b.partChanged(wire.Transfer{ID: id, Origin: wire.RunOrigin + q.b.run.id})
	}
}

// done says how much of the oldest part has ended. If that is all, so has the part.
func (q *workQueue) done(things int) {
	q.mu.Lock()
	p := q.parts[0]
	if p.files.Done = int64(things); things == len(p.Things) {
		p.state = wire.TransferFinished
	}
	q.mu.Unlock()
	q.Told(p.id)
}

func (q *workQueue) logged() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.log)
}

// workBegun is a run from the folder a of one server to the folder b of another one, with fakes for all but the look, the plan, the work and the checks.
type workBegun struct {
	*begun
	t    *testing.T
	q    *workQueue
	made int // files that puts has made
}

func workNew(t *testing.T, mode wire.Mode) *workBegun {
	t.Helper()
	b := &workBegun{begun: newBegun(t, asked{Mode: mode}), t: t}
	b.q = &workQueue{fakeQueue: b.queue, b: b}
	b.Service.Queue = b.q
	b.job.a.Path, b.job.b.Path = "a", "b"
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE jobs SET a_path = 'a', b_path = 'b' WHERE n = ?", b.job.n)
		return err
	})
	b.a.put("a/", 0, time.Time{})
	b.b.put("b/", 0, time.Time{})
	return b
}

// puts makes files with sizes and times that nothing else has. "a:x" is only at A, and "x" at both. With / at its end, it is a folder.
func (b *workBegun) puts(names ...string) {
	for _, name := range names {
		b.made++
		side, path, isOne := strings.Cut(name, ":")
		if !isOne {
			side, path = "ab", name
		}
		at := lookNoon.Add(time.Duration(b.made) * time.Minute)
		if strings.Contains(side, "a") {
			b.a.put("a/"+path, 100+int64(b.made), at)
		}
		if strings.Contains(side, "b") {
			b.b.put("b/"+path, 100+int64(b.made), at)
		}
	}
}

// renames gives a file of A another name.
func (b *workBegun) renames(from, to string) {
	e := b.a.entries["a/"+from]
	b.a.drop("a/" + from)
	b.a.put("a/"+to, *e.Size, *e.MTime)
}

// knows makes a memory of what both sides have, and begins the next run.
func (b *workBegun) knows() {
	b.t.Helper()
	b.plans()
	if err := b.remember(b.t.Context(), b.run.n); err != nil {
		b.t.Fatal(err)
	}
	lookAgain(b.t, b.begun)
}

// plans makes the plan of the run, and says yes to all of its brakes.
func (b *workBegun) plans() {
	b.t.Helper()
	b.plansWith(answerAccept)
}

func (b *workBegun) plansWith(answer string) (brakes int) {
	b.t.Helper()
	for _, stage := range []func(context.Context, int64) error{b.look, b.settle} {
		if err := stage(b.t.Context(), b.run.n); err != nil {
			b.t.Fatal(err)
		}
	}
	r := lookRead(b.t, b.begun).run
	for i := range r.brakes {
		r.brakes[i].Answer = answer
	}
	write(b.t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET brakes = ? WHERE n = ?", packList(r.brakes), r.n)
		return err
	})
	return len(r.brakes)
}

func (b *workBegun) works() {
	b.t.Helper()
	if err := b.work(b.t.Context(), b.run.n); err != nil {
		b.t.Fatal(err)
	}
}

// begins calls work beside the test. The returned function waits for its end.
func (b *workBegun) begins() (ends func() error) {
	ended := make(chan error, 1)
	go func() { ended <- b.work(b.t.Context(), b.run.n) }()
	return func() error {
		b.t.Helper()
		select {
		case err := <-ended:
			return err
		case <-time.After(time.Minute):
			b.t.Fatalf("the work does not end; the parts were %q", b.q.logged())
		}
		return nil
	}
}

// has waits until that many parts were made, and then until the work has looked at them some more times without making another one.
func (b *workBegun) has(parts int) {
	b.t.Helper()
	for end, looks := time.Now().Add(time.Minute), -1; ; time.Sleep(time.Millisecond) {
		b.q.mu.Lock()
		now, made := b.q.looks, len(b.q.log)
		b.q.mu.Unlock()
		switch {
		case made > parts:
			b.t.Fatalf("there are %d parts, want %d: %.300q", made, parts, b.q.logged())
		case made < parts:
			looks = -1
		case looks < 0:
			looks = now
		case now >= looks+3:
			return
		default:
			b.q.Told("t_0") // so it looks soon
		}
		if time.Now().After(end) {
			b.t.Fatalf("there are %d parts, want %d: %.300q", made, parts, b.q.logged())
		}
	}
}

func (b *workBegun) wantLog(want ...string) {
	b.t.Helper()
	if got := b.q.logged(); !slices.Equal(got, want) {
		b.t.Errorf("the parts are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// states returns the rows with a step as "path state", and the error or the trash if there is one.
func (b *workBegun) states() map[string]string {
	b.t.Helper()
	all := map[string]string{}
	for path, rows := range lookRead(b.t, b.begun).rows {
		for _, e := range rows {
			if e.step == compare.StepNone {
				continue
			}
			text := e.state
			if e.result != nil && e.result.Trash != "" {
				text += " " + e.result.Trash
			}
			if e.result != nil && e.result.Error != nil {
				text += " " + string(e.result.Error.Code) + ": " + e.result.Error.Message
			}
			all[path] = text
		}
	}
	return all
}

func (b *workBegun) wantStates(want map[string]string) {
	b.t.Helper()
	got := b.states()
	for path, text := range want {
		if !strings.HasPrefix(got[path], text) || text == "" && got[path] != "" {
			b.t.Errorf("%s is %q, want %q", path, got[path], text)
		}
	}
}

func (b *workBegun) steps() wire.StepCounts {
	return lookRead(b.t, b.begun).run.numbers.Steps
}

func (b *workBegun) wantSteps(done, failed int64) {
	b.t.Helper()
	if n := b.steps(); n.Done != done || n.Failed != failed {
		b.t.Errorf("the steps are %+v, want %d done and %d failed", n, done, failed)
	}
}

func workFails(code wire.Code) *queue.Result {
	return &queue.Result{State: wire.ItemFailed, Error: &wire.ErrorPayload{Code: code, Message: "no"}}
}

// The steps in their order: folders from the top, renames, copies, what makes room with what comes then, and deletions. Each waits for the end of the one before.
func TestWorkOrder(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("same", "old name", "changed", "gone", "old/1", "old/2", "file", "folder/in", "folder/too")
	b.knows()
	b.renames("old name", "new/deep/name")
	b.a.drop("a/gone")
	b.a.drop("a/old")
	b.a.drop("a/file")
	b.a.drop("a/folder")
	b.puts("a:changed", "a:new/1", "a:file/a/1", "a:file/2", "a:folder")
	b.plans()
	b.q.waits = true
	ends := b.begins()
	for i, want := range []struct {
		text   string
		things int
	}{
		{"copy a/new/, copy a/new/deep/", 2},
		{"move b/old name > b/new/deep/name", 1},
		{"copy a/changed (new), copy a/new/1", 2},
		{"delete b/file, delete b/folder/", 2},
		{"copy a/file/, copy a/file/a/", 2},
		{"copy a/folder, copy a/file/2, copy a/file/a/1", 3},
		{"delete b/gone, delete b/old/", 2},
	} {
		b.has(i + 1)
		if got := b.q.logged()[i]; got != want.text {
			t.Errorf("part %d is %q, want %q", i+1, got, want.text)
		}
		if want.things > 1 { // one is left, and nothing of the next step begins
			b.q.done(want.things - 1)
			b.has(i + 1)
		}
		b.q.done(want.things)
	}
	if err := ends(); err != nil {
		t.Fatal(err)
	}
	b.wantSteps(12, 0)
	b.wantStates(map[string]string{"old": "done x_b/old", "old/1": "done", "folder": "done x_b/folder", "folder/in": "done", "file": "done x_b/file", "file/a/1": "done"})
	is := lookRead(t, b.begun).run.numbers
	if is.Steps.Total != 12 || is.Bytes.Done != is.Bytes.Total || is.Bytes.Total == 0 {
		t.Errorf("the numbers are %+v and %+v", is.Steps, is.Bytes)
	}
	for path := range b.a.entries {
		if _, isThere := b.b.entries["b"+strings.TrimPrefix(path, "a")]; path != "" && !isThere {
			t.Errorf("the target lacks %s", path)
		}
	}
	if len(b.a.entries) != len(b.b.entries) {
		t.Errorf("the original has %d things, and the target %d", len(b.a.entries), len(b.b.entries))
	}
}

// Within one step, the next part begins when fewer than eight things of the last one are left. So there are never many more rows than those of one part.
func TestWorkNextPart(t *testing.T) {
	b := workNew(t, wire.ModeCopy)
	for i := range 2*mostThings + 5 {
		b.puts(fmt.Sprintf("a:%04d", i))
	}
	b.plans()
	b.q.waits = true
	ends := b.begins()
	b.has(1)
	b.q.done(mostThings - mostOpen)
	b.has(1)
	b.q.done(mostThings - mostOpen + 1)
	b.has(2)
	b.q.done(mostThings)
	b.has(2)
	b.q.done(mostThings)
	b.has(3)
	b.q.done(5)
	if err := ends(); err != nil {
		t.Fatal(err)
	}
	b.wantSteps(2*mostThings+5, 0)
}

// In an object store nothing can be replaced with a rename. At most a hundred names are missing at a time there, or a gigabyte of files, and no copy begins
// before the last of these places is free.
func TestWorkMakesRoom(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.b.facts.Folders = false
	for i := range 130 {
		b.puts(fmt.Sprintf("%03d", i))
	}
	b.puts("large 1", "large 2")
	b.knows()
	for i := range 130 {
		b.puts(fmt.Sprintf("a:%03d", i))
	}
	for i, name := range []string{"a/large 1", "a/large 2"} {
		b.a.put(name, 3<<30, lookNoon.Add(time.Duration(1000+i)*time.Hour))
	}
	b.puts("a:new")
	b.plans()
	b.q.waits = true
	ends := b.begins()
	for i, things := range []int{1, 100, 100, 30, 30, 1, 1, 1, 1} {
		if i == 6 { // of so few copies, fewer than eight are left from the beginning, so the next place is made free beside them
			b.has(8)
			b.q.done(1)
			b.has(8)
			continue
		}
		b.has(i + 1)
		if got := strings.Count(b.q.logged()[i], ", ") + 1; got != things {
			t.Fatalf("part %d has %d things, want %d: %.200q", i+1, got, things, b.q.logged()[i])
		}
		if isRoom := i > 0 && i%2 == 1; isRoom != strings.HasPrefix(b.q.logged()[i], "delete b/") {
			t.Errorf("part %d is %.200q", i+1, b.q.logged()[i])
		} else if isRoom && things > 1 {
			b.q.done(things - 1)
			b.has(i + 1)
		}
		b.q.done(things)
	}
	if err := ends(); err != nil {
		t.Fatal(err)
	}
	b.wantSteps(133, 0) // to make room is no step of its own
	b.wantStates(map[string]string{"000": "done x_b/000", "large 2": "done x_b/large 2", "new": "done"})
}

// A file whose copy or rename has failed can be the same as one that is to go, and this the last copy at this side. So nothing with its trace goes: neither by
// itself, nor in a folder, nor in one that makes room for a file.
func TestWorkLastCopy(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("alone", "folder/in", "room/in", "saved", "saved.new", "beside", "other/in")
	b.knows()
	// Two new files with the content of an old one are no rename.
	for from, to := range map[string]string{"alone": "1", "folder/in": "2", "room/in": "3"} {
		e := b.a.entries["a/"+from]
		b.a.put("a/"+to+" too", *e.Size, *e.MTime)
		b.renames(from, to)
	}
	b.renames("saved.new", "saved") // as many programs save
	for _, path := range []string{"folder", "room", "beside", "other"} {
		b.a.drop("a/" + path)
	}
	b.puts("a:room", "a:x")
	b.plans()
	b.q.ends = func(thing string) *queue.Result {
		if strings.HasPrefix(thing, "copy ") && !strings.HasSuffix(thing, " too") && thing != "copy a/x" && thing != "copy a/room" {
			return workFails(wire.CodeRemoteError)
		}
		return nil
	}
	b.works()
	const last = "left not_copied: "
	b.wantStates(map[string]string{
		"alone":     last + "it can be the last copy of “1”",
		"folder":    last + "something in it can be the last copy of “2”",
		"room":      last + "something in it can be the last copy of “3”",
		"saved.new": last + "it can be the last copy of “saved”",
		"room/in":   "open",
		"beside":    "done", "other": "done", "x": "done", "1": "failed", "1 too": "done", "saved": "failed",
	})
	for _, path := range []string{"b/alone", "b/folder/in", "b/room/in", "b/saved.new", "b/saved"} {
		if _, isThere := b.b.entries[path]; !isThere {
			t.Errorf("%s is gone", path)
		}
	}
}

// If a folder cannot be made, nobody asks the server for each of the things that were to go into it, and the report says why they are not there.
func TestWorkFolderThatFails(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("file", "old name", "keeps")
	b.knows()
	b.renames("old name", "new/name")
	b.a.drop("a/file")
	b.puts("a:new/deep/1", "a:new/2", "a:file/in", "a:other")
	b.plans()
	b.q.ends = func(thing string) *queue.Result {
		switch thing {
		case "copy a/new/", "copy a/new/deep/", "delete b/file":
			return workFails(wire.CodeRemoteDenied)
		}
		return nil
	}
	b.works()
	b.wantLog("copy a/new/, copy a/new/deep/", "copy a/other", "delete b/file")
	b.wantStates(map[string]string{
		"new": "failed remote_denied", "new/deep": "failed remote_denied", "file": "failed remote_denied", "other": "done",
		"new/2": "failed changed: the folder “new” is not in b (b), so", "new/deep/1": "failed changed: the folder", "new/name": "failed changed: the folder “new”", "file/in": "failed changed: the folder “file”",
	})
	b.wantSteps(1, 7)
	if _, isThere := b.b.entries["b/old name"]; !isThere {
		t.Error("the file under its old name is gone")
	}
}

// What a part has left when it was cancelled goes back into the plan, and nothing is done twice: a place that is free already needs only its copy.
func TestWorkTakenBack(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("room/in", "changed", "gone", "file")
	b.knows()
	b.a.drop("a/room")
	b.a.drop("a/gone")
	b.a.drop("a/file")
	b.puts("a:room", "a:changed", "a:new", "a:file/in")
	b.plans()
	b.q.waits = true
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- b.work(ctx, b.run.n) }()
	b.has(1)
	stop() // somebody pauses it
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	b.wantStates(map[string]string{"changed": "given", "new": "given", "gone": "open", "room": "open"})
	// The old version of a changed file is in the trash, and the new one did not come. As long as a rename can still be on its way, nobody knows that.
	b.q.untaken = wire.Errorf(wire.CodeInUse, "a rename is still on its way")
	b.q.ends = func(thing string) *queue.Result {
		if thing == "copy a/changed (new)" {
			b.b.drop("b/changed")
			return &queue.Result{State: wire.ItemCancelled, Trash: "x_1"}
		}
		return nil
	}
	back := make(chan error, 1)
	go func() { back <- b.takeBack(t.Context(), b.run.n) }()
	b.has(1)
	if r, err := b.Run(t.Context(), b.run.id); err != nil || r.Reason != nil && r.Reason.Message != "a rename is still on its way" {
		t.Errorf("the run says %+v, %v", r.Reason, err)
	}
	select {
	case err := <-back:
		t.Fatalf("it is back although something is still at work: %v", err)
	default:
	}
	b.q.mu.Lock()
	b.q.untaken = nil
	b.q.mu.Unlock()
	if err := <-back; err != nil {
		t.Fatal(err)
	}
	b.wantStates(map[string]string{"changed": "open x_1", "new": "open", "gone": "open", "room": "open"})
	b.wantSteps(0, 0)

	b.q.waits, b.q.ends = false, nil
	b.q.log = nil
	b.works()
	b.wantLog("copy a/changed, copy a/new", "delete b/file, delete b/room/", "copy a/file/", "copy a/room, copy a/file/in", "delete b/gone")
	b.wantStates(map[string]string{"changed": "done x_1", "room": "done x_b/room", "room/in": "done", "file": "done x_b/file"})
	b.wantSteps(6, 0)
}

// The same between the two halves of a step, and with an engine that ends there: a free place is remembered, also that of a folder of which the content is missing.
func TestWorkGoesOnWithFreePlaces(t *testing.T) {
	for _, parts := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(parts), func(t *testing.T) {
			b := workNew(t, wire.ModeMirror)
			b.puts("room/in", "file")
			b.knows()
			b.a.drop("a/room")
			b.a.drop("a/file")
			b.puts("a:room", "a:file/deep/in")
			b.plans()
			b.q.waits = true
			ctx, stop := context.WithCancel(t.Context())
			ended := make(chan error, 1)
			go func() { ended <- b.work(ctx, b.run.n) }()
			for i := range parts {
				b.has(i + 1)
				b.q.mu.Lock()
				things := len(b.q.parts[0].Things)
				b.q.mu.Unlock()
				if i < parts-1 {
					b.q.done(things)
				}
			}
			stop()
			<-ended
			b.q.waits = false
			b.q.mu.Lock()
			b.q.parts[0].state = wire.TransferFinished // the queue goes on without the run
			b.q.mu.Unlock()
			b.working.forget(b.run) // as a new engine
			b.works()
			b.wantLog("delete b/file, delete b/room/", "copy a/file/, copy a/file/deep/", "copy a/room, copy a/file/deep/in")
			b.wantSteps(4, 0)
		})
	}
}

// Both roots and their disks are looked at once more before the first step. A disk below them matters only if something is to be done there.
func TestWorkLooksAtTheRoots(t *testing.T) {
	disks := func(id string, more ...string) (all []queue.Disk) {
		all = []queue.Disk{{ID: id}}
		for _, inside := range more {
			all = append(all, queue.Disk{Inside: inside, ID: "of " + inside})
		}
		return all
	}
	for name, c := range map[string]struct {
		change func(b *workBegun)
		code   wire.Code
		text   string
	}{
		"nothing":            {func(b *workBegun) {}, "", ""},
		"the original":       {func(b *workBegun) { b.a.drop("a") }, wire.CodePathNotFound, "a (a): "},
		"the target":         {func(b *workBegun) { b.b.drop("b") }, wire.CodePathNotFound, "b (b): "},
		"another disk":       {func(b *workBegun) { b.a.disks = disks("new", "usb", "far") }, wire.CodeChanged, "is on another disk"},
		"another target":     {func(b *workBegun) { b.b.disks = disks("new") }, wire.CodeChanged, "is on another disk"},
		"another user":       {func(b *workBegun) { b.b.user = "root" }, wire.CodeChanged, "the user name"},
		"one below":          {func(b *workBegun) { b.a.disks = disks("one", "far") }, wire.CodeChanged, `"usb"`},
		"one that is new":    {func(b *workBegun) { b.b.disks = disks("one", "docs/deep") }, wire.CodeChanged, `"docs/deep"`},
		"one without a step": {func(b *workBegun) { b.a.disks, b.b.disks = disks("one", "usb"), disks("one", "else") }, "", ""},
		"one that comes when somebody asks for it": {func(b *workBegun) {
			b.a.disks = disks("one", "far")
			b.files.hook = func(call string) error {
				if call == "folder a:a/usb" {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					b.a.disks = disks("one", "usb", "far")
				}
				return nil
			}
		}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := workNew(t, wire.ModeMirror)
			b.a.disks, b.b.disks = disks("one", "usb", "far"), disks("one")
			b.puts("same", "far/same", "else/same", "docs/deep/gone")
			b.knows()
			b.a.drop("a/docs")
			b.puts("a:usb/new")
			b.plans()
			if c.change(b); c.code != "" {
				err := b.work(t.Context(), b.run.n)
				if wire.CodeOf(err) != c.code || !strings.Contains(err.Error(), c.text) || len(b.q.logged()) != 0 {
					t.Errorf("got %v and the parts %q, want %s and %q", err, b.q.logged(), c.code, c.text)
				}
				return
			}
			b.works()
			b.wantLog("copy a/usb/", "copy a/usb/new", "delete b/docs/")
		})
	}
}

// The disk of a side goes while a part is at work. Nothing more is given to the queue before it is back: each file would say that it is missing, or get to
// the folder in the place of the disk. If one below a root goes and something is still to be done there, the run ends.
func TestWorkWaitsForADiskBetweenTwoParts(t *testing.T) {
	disks := func(id string, more ...string) []queue.Disk {
		all := []queue.Disk{{ID: id}}
		for _, inside := range more {
			all = append(all, queue.Disk{Inside: inside, ID: "of " + inside})
		}
		return all
	}
	for name, c := range map[string]struct {
		goes, comes func(b *workBegun)
		text        string // of what it waits for, or of the error
		ends        bool
	}{
		"the original":  {func(b *workBegun) { b.a.disks = disks("one") }, func(b *workBegun) { b.a.disks = disks("stick", "usb") }, "a (a) is on another disk", false},
		"the target":    {func(b *workBegun) { b.b.disks = disks("one") }, func(b *workBegun) { b.b.disks = disks("two") }, "b (b) is on another disk", false},
		"its folder":    {func(b *workBegun) { b.a.drop("a") }, nil, "a (a): ", false},
		"one below it":  {func(b *workBegun) { b.a.disks = disks("stick") }, nil, `at "usb"; compare again`, true},
		"one elsewhere": {func(b *workBegun) { b.b.disks = disks("two", "else") }, func(b *workBegun) {}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			b := workNew(t, wire.ModeMirror)
			b.a.disks, b.b.disks = disks("stick", "usb"), disks("two")
			b.puts("a:1", "a:2", "a:3", "a:usb/4", "else/stays")
			b.plans()
			const all = 3 // parts: the folder, and two times two files
			b.working.most = 2
			b.q.ends = func(string) *queue.Result { // while the first part is at work
				if len(b.q.log) == 1 {
					b.files.mu.Lock()
					defer b.files.mu.Unlock()
					c.goes(b)
				}
				return nil
			}
			ends := b.begins()
			if c.text == "" {
				if err := ends(); err != nil || len(b.q.logged()) != all {
					t.Errorf("got %v and the parts %q", err, b.q.logged())
				}
				return
			}
			if c.ends {
				if err := ends(); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), c.text) || len(b.q.logged()) != 1 {
					t.Errorf("got %v and the parts %q", err, b.q.logged())
				}
				return
			}
			for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
				b.mu.Lock()
				w := b.waiting[b.run.n]
				isTold := w != nil && w.calls[0].reason.Code == wire.CodePathNotFound && strings.HasPrefix(w.calls[0].reason.Message, c.text) && !strings.Contains(w.calls[0].reason.Message, "compare again")
				b.mu.Unlock()
				if isTold {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("the run does not say for what it waits, after the parts %q", b.q.logged())
				}
			}
			if log := b.q.logged(); len(log) != 1 {
				t.Errorf("without the disk, the parts were %q", log)
			}
			if c.comes == nil {
				return
			}
			b.files.mu.Lock()
			c.comes(b)
			b.files.mu.Unlock()
			pokes(b.working.of(b.run).wake)
			if err := ends(); err != nil || len(b.q.logged()) != all {
				t.Errorf("with the disk again: %v and the parts %q", err, b.q.logged())
			}
		})
	}
}

// On a disk that goes, only what a brake holds was to be deleted, or what is in a part already and says itself that it is not as planned. So the rest is done.
func TestWorkGoesOnBesideADiskThatIsGone(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.a.disks, b.b.disks = []queue.Disk{{ID: "stick"}, {Inside: "usb", ID: "small"}}, []queue.Disk{{ID: "two"}}
	for i := range 12 {
		b.puts(fmt.Sprintf("usb/%d", i))
	}
	b.puts("stays")
	b.knows()
	for i := range 12 {
		b.a.drop(fmt.Sprintf("a/usb/%d", i))
	}
	b.puts("a:1", "a:2", "a:3")
	if b.plansWith(answerHold) == 0 {
		t.Fatal("no brake")
	}
	b.working.most = 1
	b.q.ends = func(string) *queue.Result {
		b.files.mu.Lock()
		defer b.files.mu.Unlock()
		b.a.disks = b.a.disks[:1]
		return nil
	}
	b.works()
	b.wantLog("copy a/1", "copy a/2", "copy a/3")
}

// If another transfer is in the way of a part, the run says so, and tries again when that has ended.
func TestWorkInTheWay(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("a:x")
	b.plans()
	inTheWay := wire.Errorf(wire.CodeInUse, "a copy is at work there")
	inTheWay.Details = &wire.Details{Transfer: "t_other"}
	tries := 0
	b.q.refuses = func(queue.Part) error {
		tries++
		return inTheWay
	}
	ends := b.begins()
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		b.mu.Lock()
		w := b.waiting[b.run.n]
		isTold := w != nil && w.calls[0].reason.Details != nil && w.calls[0].reason.Details.Transfer == "t_other"
		b.mu.Unlock()
		if isTold {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the run does not say for what it waits")
		}
	}
	b.wantStates(map[string]string{"x": "open"})
	b.q.mu.Lock()
	b.q.refuses = nil
	b.q.mu.Unlock()
	b.partChanged(wire.Transfer{ID: "t_other", State: wire.TransferFinished})
	if err := ends(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.waiting) != 0 || tries == 0 {
		t.Errorf("it still waits: %+v, after %d tries", b.waiting, tries)
	}
}

// What waits for the answer to a brake stays, and everything else is done.
func TestWorkHoldsWhatABrakeHolds(t *testing.T) {
	for _, answer := range []string{answerHold, "", answerAccept} {
		b := workNew(t, wire.ModeMirror)
		for i := range 12 {
			b.puts(fmt.Sprintf("caf\xe9/%d", i))
		}
		b.puts("gone", "stays")
		b.knows()
		for i := range 12 {
			b.a.drop(fmt.Sprintf("a/caf\xe9/%d", i))
		}
		b.a.drop("a/gone")
		b.puts("a:new")
		if b.plansWith(answer) == 0 {
			t.Fatal("no brake")
		}
		b.works()
		_, isThere := b.b.entries["b/caf\xe9/1"]
		if _, isNew := b.b.entries["b/new"]; !isNew || isThere == (answer == answerAccept) {
			t.Errorf("with the answer %q: the file in the folder is there: %v, and the new one: %v", answer, isThere, isNew)
		}
	}
}

// Each side writes a ／ in its own way, and what is there already keeps its name.
func TestWorkWritesNamesAsTheTargetDoes(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.b.names.Slash = "‛／"
	b.puts("a:AC／DC/live／1", "a:sole", "a:Höhle")
	b.b.put("b/Ho\u0308hle", 1, lookNoon)
	b.plans()
	b.works()
	b.wantLog("copy a/AC／DC/ > b/AC‛／DC", "copy a/Höhle > b/Ho\u0308hle (new), copy a/sole, copy a/AC／DC/live／1 > b/AC‛／DC/live‛／1")
}

// A plan can have a million rows, and each part asks for its own. SQLite must not go through all of them for the few of which the places were just made free.
func TestWorkByIndex(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.plans()
	w, err := b.newWorker(t.Context(), b.run.n)
	if err != nil {
		t.Fatal(err)
	}
	for want, one := range map[string]some{
		"USING INDEX entries_to_do (run=? AND step=? AND side=? AND rowid>?)": {step: compare.StepCopy, side: compare.B, where: "b IS NULL AND folder NOT IN (" + foldersIn + ")", args: []any{"[1]"}},
		"USING INTEGER PRIMARY KEY (rowid=?)":                                 {step: compare.StepCopy, side: compare.B, where: "b IS NULL" + ofFree, args: []any{"[1]", "[1]", "[1]"}, isAFew: true},
	} {
		query, args := w.rowsOf(one, 0, 10)
		write(t, b.DB, func(tx *sql.Tx) error {
			plan, err := list(tx, func(row scanner) (step string, err error) {
				var n, above, unused int
				err = row.Scan(&n, &above, &unused, &step)
				return step, err
			}, "EXPLAIN QUERY PLAN "+query, args...)
			if text := strings.Join(plan, "; "); len(plan) == 0 || !strings.Contains(plan[0], want) {
				t.Errorf("SQLite does this, want %s: %s", want, text)
			}
			return err
		})
	}
}

// Everything that a run puts into the trash says whose it is, and how old the job was then. The old versions of a file belong to the name that it has now.
func TestWorkAndTheTrash(t *testing.T) {
	w := meetCase(t, meetRuntime(t), wire.ModeMirror, "")
	w.sets("name", "folder/in", "stays", "other")
	does := func() wire.Run {
		t.Helper()
		r := w.looks(false)
		var yes []string
		for _, b := range r.Brakes {
			yes = append(yes, b.Kind)
		}
		if r = w.begins(r, wire.StartRun{Accept: slices.Compact(yes)}); r.Result != wire.ResultDone {
			t.Fatalf("the run is %+v", r)
		}
		return r
	}
	does()
	type row struct {
		run, now string
		age      int64
	}
	trash := func() (all []row) {
		t.Helper()
		err := w.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
			all, err = list(tx, func(s scanner) (one row, err error) {
				var job string
				err = s.Scan(&job, &one.run, &one.now, &one.age)
				if one.now = strings.TrimPrefix(strings.TrimPrefix(one.now, w.sides[1].at.Path), "/"); err == nil && job != w.job {
					err = fmt.Errorf("the job is %q", job)
				}
				return one, err
			}, "SELECT job, run, now_path, job_age FROM trash ORDER BY n")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	ages := func(age int64) {
		write(t, w.db, func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE jobs SET age = ?", age)
			return err
		})
	}
	ages(7)
	f := w.newFile()
	w.puts(0, "name", f)
	first := does()
	if got, want := trash(), []row{{first.ID, "name", 7}}; !slices.Equal(got, want) {
		t.Fatalf("after a new version: %+v, want %+v", got, want)
	}
	if e := w.entries(first)["name"]; e.Trash == "" {
		t.Errorf("the report does not say where the old version is: %+v", e)
	}
	w.deletes(0, "name")
	w.puts(0, "new/name", f)
	if r := does(); !slices.ContainsFunc(r.Groups, func(g wire.GroupCount) bool { return g.Group == "moved" }) {
		t.Fatalf("it is no rename: %+v", r.Groups)
	}
	if got, want := trash(), []row{{first.ID, "new/name", 7}}; !slices.Equal(got, want) {
		t.Errorf("after the rename: %+v, want %+v", got, want)
	}
	ages(9)
	w.deletes(0, "folder")
	last := does()
	if got, want := trash(), []row{{first.ID, "new/name", 7}, {last.ID, "folder", 9}}; !slices.Equal(got, want) {
		t.Errorf("after a deletion: %+v, want %+v", got, want)
	}
	page, err := w.queue.Trash(t.Context(), wire.TrashFilter{Run: &last.ID}, "")
	if err != nil || len(page.Entries) != 1 {
		t.Errorf("the run has %+v in the trash, %v", page.Entries, err)
	}
}

// What a part has done so far counts at once, and once: with its last thing it goes, and its numbers go into those of the run.
func TestWorkCountsWhatItsPartsHaveDone(t *testing.T) {
	w := meetCase(t, meetRuntime(t), wire.ModeMirror, "")
	for i := range 40 {
		w.sets(fmt.Sprintf("a:%02d", i))
	}
	w.service.working.most = 7
	r := w.looks(false)
	if _, err := w.service.Start(t.Context(), r.ID, wire.StartRun{Seen: r.Seen}); err != nil {
		t.Fatal(err)
	}
	var last wire.Run
	seen := map[int64]bool{}
	r = w.until(r.ID, func(now wire.Run) bool {
		if now.Steps.Done < last.Steps.Done || now.Bytes.Done < last.Bytes.Done || now.Steps.Done > 40 || now.Bytes.Done > now.Bytes.Total {
			t.Errorf("after %+v and %+v comes %+v and %+v", last.Steps, last.Bytes, now.Steps, now.Bytes)
		}
		last, seen[now.Steps.Done] = now, true
		return meetHasEnded(now)
	})
	if r.Steps != (wire.StepCounts{Total: 40, Done: 40}) || r.Bytes.Done != r.Bytes.Total || r.Bytes.Total < 160 {
		t.Errorf("at its end it has %+v and %+v", r.Steps, r.Bytes)
	}
	t.Logf("seen: %d numbers", len(seen))
}

// If the target never comes back, a run that somebody has cancelled ends without the rest of its copies, and says where that is.
func TestWorkNamesWhatIsLeftOfItsCopies(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.puts("a:docs/large", "a:docs/small", "a:docs/stored")
	b.plans()
	is := lookRead(t, b.begun)
	w, err := b.newWorker(t.Context(), b.run.n)
	if err != nil {
		t.Fatal(err)
	}
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO transfers (n, id, connections, target_connection, target_path, on_conflict, state, created_at) VALUES (9, 't_9', '[]', 'b', 'b', '', 'cancelled', 0)")
		for i, name := range []string{"docs/large", "docs/small", "docs/stored"} {
			_, itemErr := tx.Exec("INSERT INTO items (n, transfer, kind, state, source_connection, source_path, target_path, entry) VALUES (?, 9, 'file', 'queued', 'a', ?, ?, ?)",
				i+1, "a/"+name, "b/"+name, is.row(t, name).n)
			_, uploadErr := tx.Exec("INSERT INTO uploads (id, transfer, item, source_connection, source_path, target_connection, target_path, target_key, receipt, half) VALUES (?, 9, ?, 'a', ?, 'b', ?, ?, ?, ?)",
				"id of "+name, i+1, "a/"+name, "b/"+name, "b/"+name, map[bool]any{true: "{}"}[name == "docs/small"], // which only needs its name, so nobody leaves it
				map[bool]any{true: `{"size":5,"parts":"some-id"}`}[name == "docs/stored"])
			err = errors.Join(err, itemErr, uploadErr)
		}
		return errors.Join(err, w.marksTrash(tx, "t_9"))
	})
	want := []string{"An unfinished copy of “docs/large” may still be in b (b), with “id of docs/large” in its name.",
		"The parts of an unfinished copy of “docs/stored” may still be in the bucket of b (b), where no list of files shows them, and they can cost money."}
	if got := lookRead(t, b.begun).run.notes; !slices.Equal(got, want) {
		t.Errorf("the notes are %q, want %q", got, want)
	}
}

// The warnings of a part go with its transfer, so the run keeps them, each once, and not without an end.
func TestWorkKeepsTheWarningsOfItsParts(t *testing.T) {
	b := workNew(t, wire.ModeMirror)
	b.plans()
	w, err := b.newWorker(t.Context(), b.run.n)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, mostNotes)
	for i := range many {
		many[i] = fmt.Sprint("more ", i)
	}
	const rest = "There were more warnings than are shown here. The log of the engine has all of them."
	for i, part := range []struct {
		warnings []string
		more     int
		want     []string
	}{
		{nil, 0, []string{}},
		{[]string{"a copy is still there", "a copy is still there", "two"}, 0, []string{"a copy is still there", "two"}},
		{[]string{"two"}, 0, []string{"a copy is still there", "two"}},
		{[]string{"three"}, 4, []string{"a copy is still there", "two", "three", rest}},
		{many, 0, append([]string{"a copy is still there", "two", "three", rest}, many[:mostNotes-4]...)},
	} {
		id := fmt.Sprint("t_", i)
		write(t, b.DB, func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO transfers (id, connections, target_connection, target_path, on_conflict, state, warnings, more_warnings, created_at) VALUES (?, '[]', '', '', '', 'finished', ?, ?, 0)", id, packList(part.warnings), part.more)
			return errors.Join(err, w.marksTrash(tx, id))
		})
		if got := lookRead(t, b.begun).run.notes; !slices.Equal(got, part.want) {
			t.Errorf("part %d: the notes are %q, want %q", i, got, part.want)
		}
	}
}
