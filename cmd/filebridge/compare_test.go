package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeJobs has one run, which takes the next step whenever somebody asks for it. It answers for every job that it has.
type fakeJobs struct {
	mu      sync.Mutex
	all     []wire.Job
	steps   []wire.Run // the last one stays
	after   []wire.Run // takes the place of steps with a start, a choice, a resume or a compare
	entries []wire.RunEntry
	calls   []string
	fail    map[string]error // the calls that fail, by their first word
	once    map[string]error // the same, but only the first time
	isGone  bool             // some older runs are not kept
	check   wire.JobCheck
	starts  func()            // called by Start, if set
	asks    func()            // called by Run, if set
	groups  []wire.GroupCount // what a run that was paused has of its plan
	waits   *wire.Run         // a cancelled run that waits for a server, if set
	pauses  time.Duration     // how long Pause takes
}

func (j *fakeJobs) call(name string, args ...any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	text := name
	for _, arg := range args {
		if word, isText := arg.(string); isText {
			text += " " + word
			continue
		}
		data, _ := json.Marshal(arg)
		text += " " + string(data)
	}
	j.calls = append(j.calls, text)
	if err := j.once[name]; err != nil {
		delete(j.once, name)
		return err
	}
	return j.fail[name]
}

// called returns the calls that change something.
func (j *fakeJobs) called() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	calls := slices.DeleteFunc(slices.Clone(j.calls), func(call string) bool {
		return strings.HasPrefix(call, "run ") || strings.HasPrefix(call, "job") || strings.HasPrefix(call, "entries ")
	})
	j.calls = nil
	return calls
}

func (j *fakeJobs) goesOn() wire.Run {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.after) > 0 {
		j.steps, j.after = j.after, nil
	}
	return j.steps[0]
}

func (j *fakeJobs) find(id string) (wire.Job, error) {
	if i := slices.IndexFunc(j.all, func(one wire.Job) bool { return one.ID == id }); i >= 0 {
		return j.all[i], nil
	}
	return wire.Job{}, wire.Errorf(wire.CodeNotFound, "there is no job %q", id)
}

func (j *fakeJobs) Jobs(context.Context) ([]wire.Job, error) { return j.all, j.call("jobs") }
func (j *fakeJobs) Job(_ context.Context, id string) (wire.Job, error) {
	one, err := j.find(id)
	if failed := j.call("job", id); failed != nil {
		err = failed
	}
	return one, err
}
func (j *fakeJobs) Check(_ context.Context, n wire.NewJob) (wire.JobCheck, error) {
	return j.check, j.call("check")
}
func (j *fakeJobs) Add(_ context.Context, n wire.NewJob) (wire.Job, error) {
	one := wire.Job{ID: "j_1", NewJob: n}
	if err := j.call("add", n); err != nil {
		return one, err
	}
	j.all = []wire.Job{one}
	return one, nil
}
func (j *fakeJobs) AddUnseen(_ context.Context, n wire.NewJob) (wire.Job, error) {
	one := wire.Job{ID: "j_1", NewJob: n}
	return one, j.call("add unseen", n)
}
func (j *fakeJobs) Change(_ context.Context, id string, c wire.JobChange) (wire.Job, error) {
	one, _ := j.find(id)
	return one, j.call("change", id, c)
}
func (j *fakeJobs) Remove(_ context.Context, id string) error { return j.call("remove", id) }
func (j *fakeJobs) SetPaused(_ context.Context, id string, paused bool) (wire.Job, error) {
	one, _ := j.find(id)
	return one, j.call("paused", id, paused)
}
func (j *fakeJobs) Ask(_ context.Context, id string, paths []string) error {
	return j.call("ask", id, paths)
}
func (j *fakeJobs) Compare(_ context.Context, job string, unseen bool) (wire.Run, error) {
	if err := j.call("compare", job, unseen); err != nil {
		return wire.Run{}, err
	}
	return j.goesOn(), nil
}
func (j *fakeJobs) Runs(_ context.Context, job, cursor string) (wire.Runs, error) {
	return wire.Runs{Runs: j.steps, OlderGone: j.isGone}, j.call("runs", job, cursor)
}
func (j *fakeJobs) Run(_ context.Context, id string) (wire.Run, error) {
	err := j.call("run", id)
	if j.asks != nil {
		defer j.asks()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.steps) == 0 || err == nil && j.steps[0].ID != id {
		return wire.Run{}, wire.Errorf(wire.CodeNotFound, "there is no run %q", id)
	}
	r := j.steps[0]
	if len(j.steps) > 1 {
		j.steps = j.steps[1:]
	}
	return r, err
}

// Entries has pages of two, so that every command has to ask for the next one.
func (j *fakeJobs) Entries(_ context.Context, run string, f jobs.Filter) (page wire.RunEntries, err error) {
	matches := slices.DeleteFunc(slices.Clone(j.entries), func(e wire.RunEntry) bool {
		return f.Group != "" && e.Group != f.Group || f.To != "" && e.To != f.To || f.State != "" && e.State != f.State || f.Folder != "" && !strings.HasPrefix(e.Path, f.Folder+"/")
	})
	first := 0
	if f.Cursor != "" {
		_, _ = fmt.Sscan(f.Cursor, &first)
	}
	page.Entries = matches[first:min(first+2, len(matches))]
	if first+2 < len(matches) {
		page.Next = new(fmt.Sprint(first + 2))
	}
	return page, j.call("entries", run, f)
}
func (j *fakeJobs) Choose(_ context.Context, run string, c wire.Choose) (wire.Run, error) {
	if err := j.call("choose", run, c); err != nil {
		return wire.Run{}, err
	}
	return j.goesOn(), nil
}
func (j *fakeJobs) Start(_ context.Context, run string, c wire.StartRun) (wire.Run, error) {
	if err := j.call("start", run, c); err != nil {
		return wire.Run{}, err
	}
	if j.starts != nil {
		j.starts()
	}
	return j.goesOn(), nil
}
func (j *fakeJobs) Pause(_ context.Context, run string) (wire.Run, error) {
	time.Sleep(j.pauses)
	return wire.Run{ID: run, Job: "j_1", By: j.steps[0].By, State: wire.RunPaused, Groups: j.groups}, j.call("pause", run)
}
func (j *fakeJobs) Resume(_ context.Context, run string) (wire.Run, error) {
	return j.goesOn(), j.call("resume", run)
}
func (j *fakeJobs) Cancel(_ context.Context, run string) (wire.Run, error) {
	if j.waits != nil {
		return *j.waits, j.call("cancel", run)
	}
	return wire.Run{ID: run, State: wire.RunEnded, Result: wire.ResultCancelled}, j.call("cancel", run)
}
func (j *fakeJobs) GiveUp(_ context.Context, run string) (wire.Run, error) {
	return ended(wire.ResultCancelled, 3, 5), j.call("give up", run)
}
func (j *fakeJobs) Subscribe(func(wire.Job), func(id string), func(wire.Run)) {}

// comparison is an engine with one job and its run.
type comparison struct {
	*fakeEngine
	*fakeJobs
	home string
}

func newComparison(t *testing.T, steps ...wire.Run) *comparison {
	t.Helper()
	j := &fakeJobs{steps: steps}
	c := &comparison{startWith(t, j), j, ""}
	c.home = "filebridge --home " + c.fakeEngine.home
	c.listed = []wire.Connection{{ID: "local", Label: "This computer", BuiltIn: true}, {ID: "c_nas", Label: "NAS"}}
	j.all = []wire.Job{pictures()}
	return c
}

func pictures() wire.Job {
	return wire.Job{ID: "j_1", NewJob: wire.NewJob{Name: "Pictures", Mode: wire.ModeMirror, LeaveOut: []string{"*.tmp"},
		A: wire.Location{Connection: wire.LocalID, Path: ours("/srv/Documents")}, B: wire.Location{Connection: "c_nas", Path: "backup"}}}
}

const said = "Documents: 12,411 files, the newest from 3 March 2025. backup (NAS): 13,603 files, the newest from 2 January 2024.\n"

// planned is a run with the plan of the design.
func planned() wire.Run {
	return wire.Run{ID: "r_1", Job: "j_1", By: wire.ByPerson, State: wire.RunReady, Seen: "r_1.7",
		Look:   wire.LookProgress{Folders: 40, FoldersKnown: 40, FilesA: 12411, FilesB: 13603, Equal: 12359, NewestA: ptr(time.Date(2025, 3, 3, 12, 0, 0, 0, time.Local)), NewestB: ptr(time.Date(2024, 1, 2, 12, 0, 0, 0, time.Local))},
		Groups: []wire.GroupCount{{Group: "new", To: "b", Files: 12, Bytes: 88 << 20}, {Group: "changed", To: "b", Files: 40, Bytes: 1200 << 20}, {Group: "only_there", To: "b", Files: 1204, Bytes: 5}},
		Steps:  wire.StepCounts{Total: 1256}, StartedAt: time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)}
}

func ended(result wire.RunResult, done, failed int64) wire.Run {
	r := planned()
	r.State, r.Result, r.Seen, r.EndedAt = wire.RunEnded, result, "", ptr(r.StartedAt.Add(time.Minute))
	r.Steps.Done, r.Steps.Failed = done, failed
	return r
}

func looking() wire.Run {
	return wire.Run{ID: "r_1", Job: "j_1", State: wire.RunLooking, Look: wire.LookProgress{Folders: 12400, FoldersKnown: 15500, FilesA: 400000, FilesB: 12000}}
}

// goOnText is what begins the plan, before the command for that.
const goOnText = "Copy 12 files to backup (NAS), replace 40 there and delete 1,204 there with: "

const planText = said + `12,359 files are the same.
12 new files: copy them to backup (NAS), 92.3 MB
40 changed files: replace them in backup (NAS), 1.26 GB
1,204 files that are only in backup (NAS): delete them there
`

func TestCompare(t *testing.T) {
	c := newComparison(t, looking(), planned())
	r := c.run(t, "", "compare", "--delete-extra", "--leave-out", "*.tmp", "--leave-out", "/a b", "/srv/Documents/", "NAS:backup/")
	want := planText + goOnText + c.home + " runs start r_1\n"
	if r.code != exitSkipped || r.out != want {
		t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	contains(t, "errors", r.errOut, "Comparing: 12,400 folders read, at least 3,100 to go. 412,000 files so far.\n", "filebridge: nothing was changed\n", "![y/N]")
	place, _ := json.Marshal(ours("/srv/Documents"))
	added := `add {"name":"","a":{"connection":"local","path":` + string(place) + `},"b":{"connection":"c_nas","path":"backup"},"mode":"mirror","leave_out":["*.tmp","/a b"],"with_system_files":false,"keep_both":false,"may_delete":null,"schedule":null,"keep":null}`
	if calls := c.called(); !slices.Equal(calls, []string{added, "compare j_1 false"}) {
		t.Errorf("the engine has got %q", calls)
	}

	// Without a difference, a script goes on.
	same := ended(wire.ResultDone, 0, 0)
	same.Groups, same.Steps = nil, wire.StepCounts{}
	same.Look.FilesA, same.Look.FilesB = same.Look.Equal, same.Look.Equal
	c = newComparison(t, same)
	r = c.run(t, "", "run", "pictures")
	if r.code != exitOK || !strings.HasSuffix(r.out, ".\n12,359 files are the same.\nThere is no difference.\nr_1: done\n") {
		t.Errorf("nothing to do: %+v", r)
	}

	// Files that somebody has left as they are do not come up again, but the two folders are not the same.
	same.Look.FilesB += 3
	r = newComparison(t, same).run(t, "", "run", "pictures")
	if r.code != exitOK || !strings.HasSuffix(r.out, ".\n12,359 files are the same.\nThere is no new difference. If you have left something as it is before, that is not shown again.\nr_1: done\n") {
		t.Errorf("with files that were left: %+v", r)
	}

	// With --json there is only the answer of the engine, and the same exit code.
	c = newComparison(t, looking(), planned())
	r = c.run(t, "", "compare", "--json", "/srv/Documents", "c_nas:backup")
	var got wire.Run
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.Seen != "r_1.7" || r.code != exitSkipped {
		t.Errorf("--json: %v, %+v", err, r)
	}
}

// Somebody has gone through a plan and not begun it. A script says so, and how to go on, with the code for something that somebody has to decide.
func TestScriptBesideAPlan(t *testing.T) {
	refused := wire.Errorf(wire.CodeNeedsAnswer, "somebody has decided something")
	refused.Details = &wire.Details{Run: "r_1"}
	paused := planned()
	paused.State = wire.RunPaused
	for begin, waits := range map[string]wire.Run{"start": planned(), "resume": paused} {
		c := newComparison(t, waits)
		c.fail = map[string]error{"compare": refused}
		r := c.run(t, "", "run", "--yes", "Pictures")
		want := "Look at the plan with: " + c.home + " runs show r_1\nGo on with it: " + c.home + " runs " + begin + " r_1\nEnd it with: " + c.home + " runs cancel r_1\n"
		if r.code != exitSkipped || r.out != want {
			t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
		}
		contains(t, "the reason", r.errOut, "filebridge: nothing was done, because somebody has decided something in the plan r_1 and has not begun it yet\n")
		if calls := c.called(); !slices.Equal(calls, []string{"compare j_1 true"}) {
			t.Errorf("the engine has got %q", calls)
		}
		r = c.run(t, "", "run", "--yes", "--json", "Pictures")
		var got wire.Run
		if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.ID != "r_1" || got.State != waits.State || r.code != exitSkipped {
			t.Errorf("--json: %v, %+v", err, r)
		}

		// A comparison without a name would get the options of the script first.
		want = strings.ReplaceAll(want, c.home, "HOME")
		c = newComparison(t, waits)
		c.fail = map[string]error{"add unseen": refused}
		r = c.run(t, "", "compare", "--yes", "/srv/Documents", "NAS:backup")
		if calls := c.called(); r.code != exitSkipped || strings.ReplaceAll(r.out, c.home, "HOME") != want || len(calls) != 1 || !strings.HasPrefix(calls[0], "add unseen ") {
			t.Errorf("without a name: %q, %d\n%s", calls, r.code, r.out)
		}
	}
}

// A script says how long it waits, with the words and the exit code of the other commands. A look ends then, and work that has begun is paused.
func TestGiveUpAfterOfRuns(t *testing.T) {
	const away = "“NAS”: 192.0.2.7 does not answer"
	waits := func(r wire.Run, code wire.Code, why string) wire.Run {
		r.By, r.Reason = wire.ByScript, &wire.ErrorPayload{Code: code, Message: why, Retryable: true}
		return r
	}
	working := planned()
	working.By, working.State, working.Steps.Done = wire.ByScript, wire.RunWorking, 3
	night := []string{"run", "Pictures", "--yes"}
	for name, test := range map[string]struct {
		args  []string
		step  wire.Run
		calls []string
		texts []string
	}{
		"the server is away from the first moment on": {night, waits(looking(), wire.CodeRemoteUnreachable, away), []string{"compare j_1 true", "cancel r_1"},
			[]string{"The comparison was ended, and nothing was changed.\n", "gave up after 1 second; the run was waiting: " + away + "\n", "!resume"}},
		"during the look": {night, looking(), []string{"compare j_1 true", "cancel r_1"}, []string{"gave up after 1 second; the two folders were still being read\n"}},
		"without --yes":   {[]string{"compare", "/srv/Documents", "NAS:backup"}, looking(), []string{"compare j_1 false", "cancel r_1"}, []string{"gave up after 1 second; the two folders were still being read\n"}},
		"while it waits for its turn": {night, waits(looking(), wire.CodeInUse, "“Other” is at work in the same folder, so this begins when that has ended."), []string{"compare j_1 true", "cancel r_1"},
			[]string{"gave up after 1 second; the run was waiting: “Other” is at work in the same folder"}},
		"during the work": {night, working, []string{"compare j_1 true", "pause r_1"},
			[]string{"The run is paused. Go on with: ", "runs resume r_1\n", "runs cancel r_1\n", "The next command with --yes for these two folders goes on with it by itself.\n",
				"gave up after 1 second; the run was working, 3 of 1,256 steps done\n", "!interrupted"}},
		"the server goes away during the work": {night, waits(working, wire.CodeRemoteUnreachable, away), []string{"compare j_1 true", "pause r_1"}, []string{"gave up after 1 second; the run was waiting: " + away}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newComparison(t, test.step)
			c.groups = test.step.Groups
			r := c.run(t, "", append(test.args, "--give-up-after", "1s")...)
			calls := slices.DeleteFunc(c.called(), func(call string) bool { return strings.HasPrefix(call, "add ") })
			if r.code != exitGaveUp || !slices.Equal(calls, test.calls) {
				t.Errorf("got %d, the engine has got %q", r.code, calls)
			}
			contains(t, name, r.errOut, test.texts...)
		})
	}

	c := newComparison(t, looking(), planned())
	c.after = []wire.Run{ended(wire.ResultDone, 1256, 0)}
	if r := c.run(t, "", append(night, "--give-up-after", "2h")...); r.code != exitOK {
		t.Errorf("with time enough: %+v", r)
	}
	if r := c.run(t, "", append(night, "--give-up-after", "2")...); r.code != exitUsage || !strings.Contains(r.errOut, "--give-up-after needs a whole number with s, m, h or d") {
		t.Errorf("without a unit: %+v", r)
	}
}

// All that a run has deleted comes back with one command. It is in the target then, and people look for it in the original.
func TestPutBackWhatARunHasDeleted(t *testing.T) {
	c := newComparison(t, ended(wire.ResultDone, 1256, 0))
	old, going := binned("e_9", "b.txt", wire.File, nil), binned("e_8", "c.txt", wire.File, nil)
	old.Replaced, going.Restoring = true, true
	var all []wire.TrashEntry
	var ids []string
	for i := range mostBack + 1 {
		ids = append(ids, fmt.Sprintf("x_%d", i))
		all = append(all, binned(ids[i], fmt.Sprintf("%d.txt", i), wire.File, nil))
	}
	c.queue.trash = map[string]wire.Trash{"": {Entries: append(all, old, going)}}
	c.queue.set(taking(wire.OperationRestore, wire.TransferFinished, 3))
	r := c.run(t, "", "trash", "restore", "--run", "r_1")
	want := []string{"restore trash " + strings.Join(ids[:mostBack], " "), "restore trash " + ids[mostBack]}
	calls := slices.DeleteFunc(slices.Clone(c.queue.calls), func(call string) bool { return !strings.HasPrefix(call, "restore") })
	if r.code != exitOK || !slices.Equal(calls, want) || *c.queue.which.Run != "r_1" {
		t.Errorf("got %d with %d calls, %+v", r.code, len(calls), c.queue.which)
	}
	contains(t, "at the end", r.out, "What this run has deleted comes back in backup (NAS), and not in Documents, so the next comparison can want to delete it again. Bring it to Documents too with: "+
		c.home+" compare -- c_nas:backup "+onScreen("/srv/Documents")+"\n", "The old versions of 1 file that it has replaced are still in the trash. See: "+c.home+" trash --run r_1 --replaced\n")

	c.queue.trash, c.queue.calls = nil, nil
	if r := c.run(t, "", "trash", "restore", "--run", "r_1"); r.code != exitOK || !strings.Contains(r.out, "Nothing that this run has deleted is in the trash any more.") || len(c.queue.calls) != 0 {
		t.Errorf("with nothing there: %+v, %q", r, c.queue.calls)
	}
	// What somebody has begun to delete for good is missing after that, and no script may take it for put back. A bucket still has the files that are left.
	part, hidden := binned("e_1", "a", wire.Folder, nil), binned("e_2", "b", wire.Folder, nil)
	part.Incomplete, hidden.Incomplete, hidden.Way = true, true, wire.WayVersions
	c.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{part, hidden}}}
	if r := c.run(t, "", "trash", "restore", "--run", "r_1"); r.code != exitError || !slices.Contains(c.queue.calls, "restore trash e_2") ||
		!strings.Contains(r.errOut, "1 thing cannot be put back, because a deletion for good has begun. See: ") {
		t.Errorf("with a part of one: %+v, %q", r, c.queue.calls)
	}
	c.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{going}}}
	if r := c.run(t, "", "trash", "restore", "--run", "r_1"); r.code != exitOK || !strings.Contains(r.out, "What this run has deleted is on its way back already.") {
		t.Errorf("a second time: %+v", r)
	}
	c.queue.trash = nil
	if r := c.run(t, "", "trash", "restore", "--run", "r_9"); r.code != exitError || !strings.Contains(r.errOut, `there is no run "r_9"`) {
		t.Errorf("a run that is not there: %+v", r)
	}
	for _, args := range [][]string{{}, {"e_1", "--run", "r_1"}, {"--run", ""}} {
		if r := c.run(t, "", append([]string{"trash", "restore"}, args...)...); r.code != exitUsage {
			t.Errorf("%q: %+v", args, r)
		}
	}
}

// One night in which the server was away must not block all nights after it: the next one goes on with what is paused, and then compares again.
func TestNightAfterAPause(t *testing.T) {
	inTheWay := &wire.Error{Code: wire.CodeInUse, Message: "“Pictures” was paused in the middle of its work.", Details: &wire.Details{Run: "r_1"}}
	paused := ended("", 3, 0)
	paused.State, paused.By = wire.RunPaused, wire.ByScript
	done := ended(wire.ResultDone, 1256, 0)
	pausing := paused // the server has come back in this moment, and has not answered yet
	pausing.State, pausing.Pausing = wire.RunWorking, true
	for name, args := range map[string][]string{"compare": {"run", "Pictures", "--yes"}, "add unseen": {"compare", "/srv/Documents", "NAS:backup", "--yes"}} {
		c := newComparison(t, map[bool]wire.Run{true: paused, false: pausing}[name == "compare"])
		c.once, c.after = map[string]error{name: inTheWay}, []wire.Run{done}
		r := c.run(t, "", args...)
		calls := slices.DeleteFunc(c.called(), func(call string) bool { return strings.HasPrefix(call, "add ") })
		want := []string{"compare j_1 true", "resume r_1", "compare j_1 true"}
		if name != "compare" {
			want = []string{"resume r_1", "compare j_1 true"}
		}
		if r.code != exitOK || !slices.Equal(calls, want) {
			t.Errorf("%s: got %+v, the engine has got %q", name, r, calls)
		}
		contains(t, name, r.errOut, "The run r_1 was paused before its end. It goes on first, and then the two folders are compared again.\n")
	}

	// What a person has begun and paused is for that person, and so is everything without --yes. The error says how to go on.
	byPerson := paused
	byPerson.By = wire.ByPerson
	for name, test := range map[string]struct {
		step wire.Run
		args []string
	}{"begun by a person": {byPerson, []string{"run", "Pictures", "--yes"}}, "without --yes": {paused, []string{"run", "Pictures"}}} {
		c := newComparison(t, test.step)
		c.fail = map[string]error{"compare": inTheWay}
		r := c.run(t, "", test.args...)
		if calls := c.called(); r.code != exitError || len(calls) != 1 {
			t.Errorf("%s: got %+v, the engine has got %q", name, r, calls)
		}
		contains(t, name, r.errOut, "was paused in the middle of its work", "Go on with it: "+c.home+" runs resume r_1\n", "End it with: "+c.home+" runs cancel r_1\n")
	}

	// A run that waits for a person for the third night is no secret.
	waits := planned()
	waits.State, waits.By, waits.Reason = wire.RunWorking, wire.ByScript, &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "“NAS”: the server refused the sign-in"}
	c := newComparison(t, waits)
	c.fail = map[string]error{"compare": &wire.Error{Code: wire.CodeInUse, Message: "“Pictures” is at work.", Details: &wire.Details{Run: "r_1"}}}
	contains(t, "a password", c.run(t, "", "run", "Pictures", "--yes").errOut, "It is waiting: “NAS”: the server refused the sign-in\n", "!resume")
}

// What a run without a person leaves is not done, and a script has to hear of it.
func TestExitCodesOfRuns(t *testing.T) {
	undecided := ended(wire.ResultNeedsYou, 52, 0)
	stopped := ended(wire.ResultStopped, 0, 0)
	stopped.Brakes = []wire.Brake{{Kind: wire.BrakeEmpty, Side: "a", Files: 13603, Of: 12411}}
	gone := ended(wire.ResultStopped, 0, 0)
	gone.Reason = &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: "Documents is not there"}
	full, noTarget := stopped, gone
	full.Brakes = []wire.Brake{{Kind: wire.BrakeNoRoom, Side: "b", Files: 4096, Of: 1024}}
	noTarget.Reason = &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: `backup (NAS): "backup" does not exist`}
	empty := ended(wire.ResultNeedsYou, 0, 0)
	empty.Mode, empty.Look.FilesA, empty.Look.Equal, empty.Steps = wire.ModeCopy, 0, 0, wire.StepCounts{}
	empty.Groups = []wire.GroupCount{{Group: "gone", Files: 42}}
	closed := empty
	closed.Look.Unread = 1
	for name, test := range map[string]struct {
		end   wire.Run
		code  int
		texts []string
	}{
		"done":      {ended(wire.ResultDone, 1256, 0), exitOK, []string{"r_1: done, 1,256 of 1,256 steps done\n"}},
		"undecided": {undecided, exitSkipped, []string{"r_1: done, but something needs you, 52 of 1,256 steps done\n", "nothing has failed, but 4 files or folders need you. See: filebridge"}},
		"failed":    {ended(wire.ResultNeedsYou, 1254, 2), exitError, []string{"1,254 of 1,256 steps done, 2 failed", "failed: a.txt: it was changed\n", "trash restore e_9\n", "not everything was done: 2 steps have failed"}},
		"cancelled": {ended(wire.ResultCancelled, 0, 0), exitError, []string{"the run was cancelled", "\nmissing in backup (NAS): b.txt: the old one is in the trash, and the new one was not copied. Put it back with: ", "trash restore e_8\n", "!c.txt"}},
		"an accident": {stopped, exitError, []string{"\nSTOP: None of the 12,411 files of the last run is in Documents. If you go on, 13,603 files in backup (NAS) go to its trash. Is the disk there?\n",
			"the original has lost all of its files, so nothing was done. Look at it, and decide, with: ", " run Pictures\n", "!runs start"}},
		"a full disk": {full, exitError, []string{"there is not enough room for the copies, so nothing was done. ", "!accident"}},
		"gone":        {gone, exitError, []string{"r_1: stopped, 0 of 1,256 steps done: Documents is not there\n", "the run was stopped\n", "!mkdir"}},
		"no target":   {noTarget, exitError, []string{"If this folder shall be new, make it first with: ", " mkdir c_nas:backup\n"}},
		// Nothing is deleted there, so no brake speaks of it. A script would take that for a good backup, night after night.
		"an empty original": {empty, exitSkipped, []string{"r_1: done, but something needs you\n", "filebridge: Documents is empty, so there was nothing to copy. Is its disk there?\n"}},
		// All of its files can be in there.
		"a folder that nobody can read": {closed, exitSkipped, []string{"filebridge: nothing has failed, but 4 files or folders need you. See: ", "!is empty"}},
	} {
		c := newComparison(t, looking(), test.end)
		c.all[0].NeedsYou, c.all[0].LastRun = 4, &test.end
		c.entries = []wire.RunEntry{{ID: "e_1", Path: "a.txt", Group: "changed", State: "failed", To: "b", Trash: "e_9", Error: &wire.ErrorPayload{Code: wire.CodeChanged, Message: "it was changed"}},
			{ID: "e_2", Path: "b.txt", Group: "changed", Step: "copy", State: "left", To: "b", Trash: "e_8"}, {ID: "e_3", Path: "c.txt", Group: "changed", Step: "copy", State: "left", To: "b"}}
		c.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{binned("e_9", "a.txt", wire.File, nil)}}}
		r := c.run(t, "", "run", "--yes", "Pictures")
		if r.code != test.code {
			t.Errorf("%s: the exit code is %d, want %d", name, r.code, test.code)
		}
		contains(t, name, r.out+r.errOut, test.texts...)
		if calls := c.called(); !slices.Equal(calls, []string{"compare j_1 true"}) {
			t.Errorf("%s: the engine has got %q", name, calls)
		}
		if test.code == exitOK {
			contains(t, name, r.out, planText, "What it has replaced or deleted is in the trash. See: "+c.home+" trash --run r_1\n")
			if c.queue.which.Run == nil || *c.queue.which.Run != "r_1" {
				t.Errorf("the trash was asked for %+v", c.queue.which)
			}
		}
	}
}

// Nothing goes on by itself after a STOP, not even at a terminal, and the text says what would be lost.
func TestStop(t *testing.T) {
	for name, test := range map[string]struct {
		brakes []wire.Brake
		texts  []string
	}{
		"many deleted": {[]wire.Brake{{Kind: wire.BrakeManyDeleted, Side: "b", Files: 1204, Of: 13603}},
			[]string{"\nSTOP: 1,204 files are 9 % of backup (NAS), and more than 1,000. They would go to the trash of backup (NAS). The first ones: c.jpg, photos/2019/, b.jpg, …\n",
				"Leave these files alone for now, and do only the rest with: ", "runs start r_1 --hold many_deleted\n", "\n" + goOnText, "runs start r_1 --accept many_deleted\n"}},
		"empty": {[]wire.Brake{{Kind: wire.BrakeEmpty, Side: "a", Files: 13603}},
			[]string{"STOP: Documents is empty. If you go on, 13,603 files in backup (NAS) go to its trash. Is the disk there? The first ones: c.jpg, photos/2019/, b.jpg, …\n", "--accept empty\n", "!--hold"}},
		"held": {[]wire.Brake{{Kind: wire.BrakeEmpty, Side: "a", Files: 3, Of: 20, Held: true}},
			[]string{"STOP: Documents was empty at an earlier run. If you go on, 3 files in backup (NAS) go to its trash. The first ones: c.jpg, photos/2019/, b.jpg, … Nobody has accepted that since.\n", "--hold empty\n", "--accept empty\n"}},
		"held for a folder": {[]wire.Brake{{Kind: wire.BrakeEmptiedFolder, Side: "a", Folder: "music", Files: 11, Of: 11, Held: true}},
			[]string{"STOP: At an earlier run, “music” in Documents had lost all of its 11 files. If you go on, what waits because of that goes to the trash of backup (NAS). Nobody has accepted that since.\n"}},
		"held for old versions": {[]wire.Brake{{Kind: wire.BrakeWentBack, Side: "a", Files: 40, Of: 50, Held: true}},
			[]string{"STOP: At an earlier run, Documents showed older versions of 40 files. If you go on, what waits because of that is replaced or deleted in backup (NAS). Nobody has accepted that since.\n"}},
		"two": {[]wire.Brake{{Kind: wire.BrakeEmptiedFolder, Side: "a", Folder: "photos/2019", Files: 212, Of: 212}, {Kind: wire.BrakeEmptiedFolder, Side: "a", Folder: "music", Files: 11, Of: 11}, {Kind: wire.BrakeWentBack, Side: "b", Files: 40, Of: 50}},
			[]string{"STOP: “photos/2019” in Documents had 212 files at the last run, and none of them is there now. Is a disk missing?\n", "STOP: “music” in ",
				"STOP: backup (NAS) shows older versions of 40 files than at the last run. Was it restored from a backup? If you go on, they replace those in Documents.\n", "--accept emptied_folder --accept went_back\n"}},
		"replaced, but only deletions are left": {[]wire.Brake{{Kind: wire.BrakeManyReplaced, Side: "b", Of: 12411, Held: true}},
			[]string{"At an earlier run, very many files in backup (NAS) would have been replaced. None would be now. If you go on, what waits because of that goes to the trash of backup (NAS)."}},
		"replaced": {[]wire.Brake{{Kind: wire.BrakeManyReplaced, Side: "b", Files: 9100, Of: 12411}},
			[]string{"STOP: 9,100 of 12,411 files in backup (NAS) would be replaced. If you have not changed so many, look at some of them in Documents first: a program can have damaged them.\n"}},
		"room":                  {[]wire.Brake{{Kind: wire.BrakeNoRoom, Side: "b", Files: 40 << 30, Of: 12 << 30}}, []string{"STOP: 42.9 GB are to be copied, and backup (NAS) has 12.9 GB left.\n", "!--hold"}},
		"a disk":                {[]wire.Brake{{Kind: wire.BrakeOtherSide, Side: "a", Files: 7}}, []string{"STOP: Documents is on another disk than at the last run. If that disk is not connected, connect it and compare again.", "!--hold"}},
		"a disk below":          {[]wire.Brake{{Kind: wire.BrakeOtherSide, Side: "a", Folder: "stick", Files: 7}}, []string{"STOP: “stick” in Documents is on another disk", "--hold other_side\n"}},
		"a disk without a name": {[]wire.Brake{{Kind: wire.BrakeOtherSide, Side: "a", Files: 7, Of: 5}}, []string{"STOP: This can be another disk than at the last run: none of the 5 files that Documents had then is as it was, and nothing tells this disk from others.", "--accept other_side\n"}},
		"a user":                {[]wire.Brake{{Kind: wire.BrakeOtherSide, Side: "b", Files: 7}}, []string{"STOP: filebridge signs in at backup (NAS) with another user name than at the last run"}},
		"a newer one":           {[]wire.Brake{{Kind: "full_moon", Side: "b"}}, []string{"STOP: this plan needs an answer to “full_moon”\n"}},
	} {
		plan := planned()
		plan.Brakes = test.brakes
		c := newComparison(t, plan)
		c.entries = []wire.RunEntry{{ID: "e_1", Path: "photos/2019", Kind: wire.Folder, Group: "only_there", To: "b"}, {ID: "e_2", Path: "b.jpg", Group: "only_there", To: "b"}, {ID: "e_3", Path: "c.jpg", Group: "gone", To: "b"},
			{ID: "e_4", Path: "d.jpg", Group: "only_there", To: "b"}}
		r := c.run(t, "", "run", "Pictures")
		if r.code != exitSkipped {
			t.Errorf("%s: the exit code is %d", name, r.code)
		}
		contains(t, name, r.out, test.texts...)
		if calls := c.called(); !slices.Equal(calls, []string{"compare j_1 false"}) {
			t.Errorf("%s: the engine has got %q", name, calls)
		}
	}
}
