package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeJobs notes the last call and answers with the same job and the same run every time.
type fakeJobs struct {
	call    string
	job     wire.Job
	run     wire.Run
	entries wire.RunEntries
	err     error
	gaveUp  func() error // the end of GiveUp, if set

	changed func(wire.Job)
	removed func(id string)
	ran     func(wire.Run)
}

func (j *fakeJobs) note(args ...any) error {
	for i, arg := range args {
		if text, err := json.Marshal(arg); err == nil && i > 0 {
			args[i] = string(text)
		}
	}
	j.call = strings.TrimSpace(fmt.Sprintln(args...))
	return j.err
}

func (j *fakeJobs) Jobs(context.Context) ([]wire.Job, error) {
	return []wire.Job{j.job}, j.note("jobs")
}
func (j *fakeJobs) Job(_ context.Context, id string) (wire.Job, error) {
	if j.call != "" { // the answer to ask
		return j.job, nil
	}
	return j.job, j.note("job", id)
}
func (j *fakeJobs) Check(_ context.Context, n wire.NewJob) (wire.JobCheck, error) {
	return wire.JobCheck{}, j.note("check", n)
}
func (j *fakeJobs) Add(_ context.Context, n wire.NewJob) (wire.Job, error) {
	return j.job, j.note("add", n)
}
func (j *fakeJobs) AddUnseen(_ context.Context, n wire.NewJob) (wire.Job, error) {
	return j.job, j.note("add unseen", n)
}
func (j *fakeJobs) Change(_ context.Context, id string, c wire.JobChange) (wire.Job, error) {
	return j.job, j.note("change", id, c)
}
func (j *fakeJobs) Remove(_ context.Context, id string) error { return j.note("remove", id) }
func (j *fakeJobs) SetPaused(_ context.Context, id string, paused bool) (wire.Job, error) {
	return j.job, j.note("paused", id, paused)
}
func (j *fakeJobs) Ask(_ context.Context, id string, paths []string) error {
	return j.note("ask", id, paths)
}
func (j *fakeJobs) Compare(_ context.Context, job string, unseen bool) (wire.Run, error) {
	return j.run, j.note("compare", job, unseen)
}
func (j *fakeJobs) Runs(_ context.Context, job, cursor string) (wire.Runs, error) {
	return wire.Runs{Runs: []wire.Run{j.run}}, j.note("runs", job, cursor)
}
func (j *fakeJobs) Run(_ context.Context, id string) (wire.Run, error) {
	return j.run, j.note("run", id)
}
func (j *fakeJobs) Entries(_ context.Context, run string, f jobs.Filter) (wire.RunEntries, error) {
	return j.entries, j.note("entries", run, f)
}
func (j *fakeJobs) Choose(_ context.Context, run string, c wire.Choose) (wire.Run, error) {
	return j.run, j.note("choose", run, c)
}
func (j *fakeJobs) Start(_ context.Context, run string, c wire.StartRun) (wire.Run, error) {
	return j.run, j.note("start", run, c)
}
func (j *fakeJobs) Pause(_ context.Context, run string) (wire.Run, error) {
	return j.run, j.note("pause", run)
}
func (j *fakeJobs) Resume(_ context.Context, run string) (wire.Run, error) {
	return j.run, j.note("resume", run)
}
func (j *fakeJobs) Cancel(_ context.Context, run string) (wire.Run, error) {
	return j.run, j.note("cancel", run)
}
func (j *fakeJobs) GiveUp(_ context.Context, run string) (wire.Run, error) {
	if err := j.note("give up", run); err != nil || j.gaveUp == nil {
		return j.run, err
	}
	return j.run, j.gaveUp()
}
func (j *fakeJobs) Subscribe(job func(wire.Job), removed func(id string), run func(wire.Run)) {
	j.changed, j.removed, j.ran = job, removed, run
}

const aJob = `{"name":"Photos","a":{"connection":"local","path":"Photos"},"b":{"connection":"c_1","path":"backup"},"mode":"mirror","leave_out":["*.tmp"],"with_system_files":true,"keep_both":false,"may_delete":7,"schedule":null,"keep":null}`

func TestJobRoutes(t *testing.T) {
	for _, test := range []struct {
		request, body string
		status        int
		call          string
	}{
		{"GET /v1/jobs", "", 200, "jobs"},
		{"POST /v1/jobs", aJob, 201, "add " + aJob},
		{"POST /v1/jobs?unseen=true", aJob, 201, "add unseen " + aJob},
		{"POST /v1/jobs/check", aJob, 200, "check " + aJob},
		{"GET /v1/jobs/j_1", "", 200, `job "j_1"`},
		{"PATCH /v1/jobs/j_1", `{"name":"X","may_delete":null}`, 200, `change "j_1" {"name":"X","may_delete":null}`},
		{"PATCH /v1/jobs/j_1", `{"leave_out":null,"keep":{"days":30,"versions":3},"mode":"copy"}`, 200, `change "j_1" {"mode":"copy","leave_out":null,"keep":{"days":30,"versions":3}}`},
		{"DELETE /v1/jobs/j_1", "", 204, `remove "j_1"`},
		{"POST /v1/jobs/j_1/pause", "", 200, `paused "j_1" true`},
		{"POST /v1/jobs/j_1/resume", "", 200, `paused "j_1" false`},
		{"POST /v1/jobs/j_1/ask", `{}`, 200, `ask "j_1" null`},
		{"POST /v1/jobs/j_1/ask", `{"paths":["a/b"]}`, 200, `ask "j_1" ["a/b"]`},
		{"POST /v1/jobs/j_1/compare", `{"unseen":true}`, 201, `compare "j_1" true`},
		{"GET /v1/runs?job=j_1&cursor=5", "", 200, `runs "j_1" "5"`},
		{"GET /v1/runs/r_1", "", 200, `run "r_1"`},
		{"GET /v1/runs/r_1/entries?group=gone&to=b&folder=a&state=left&cursor=9", "", 200, `entries "r_1" {"Group":"gone","To":"b","Folder":"a","State":"left","Cursor":"9"}`},
		{"POST /v1/runs/r_1/choose", `{"ids":["e_1"],"choice":"nothing"}`, 200, `choose "r_1" {"ids":["e_1"],"choice":"nothing"}`},
		{"POST /v1/runs/r_1/choose", `{"group":"new","to":"b","folder":"a","choice":"leave"}`, 200, `choose "r_1" {"group":"new","to":"b","folder":"a","choice":"leave"}`},
		{"POST /v1/runs/r_1/start", `{"seen":"x","accept":["empty"],"hold":["many_deleted"]}`, 200, `start "r_1" {"seen":"x","accept":["empty"],"hold":["many_deleted"]}`},
		{"POST /v1/runs/r_1/pause", "", 200, `pause "r_1"`},
		{"POST /v1/runs/r_1/resume", "", 200, `resume "r_1"`},
		{"POST /v1/runs/r_1/cancel", "", 200, `cancel "r_1"`},
		{"POST /v1/runs/r_1/cancel", `{}`, 200, `cancel "r_1"`},
		{"POST /v1/runs/r_1/cancel", `{"give_up":true}`, 200, `give up "r_1"`},
	} {
		method, path, _ := strings.Cut(test.request, " ")
		f := newFixture()
		f.jobs.run = wire.Run{ID: "r_1", Reason: &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: "reason " + password}, Notes: []string{"note " + password}}
		f.jobs.job = wire.Job{ID: "j_1", LastRun: &f.jobs.run}
		f.jobs.entries = wire.RunEntries{Entries: []wire.RunEntry{{ID: "e_1", Error: &wire.ErrorPayload{Code: wire.CodeChanged, Message: "error " + password}}}}
		w := f.do(method, path, test.body, nil)
		if body := w.Body.String(); w.Code != test.status || f.jobs.call != test.call || strings.Contains(body, password) {
			t.Errorf("%s: got %d and the call %s, want %d and %s; %s", test.request, w.Code, f.jobs.call, test.status, test.call, w.Body)
		} else if test.status != 204 && !strings.HasSuffix(path, "/check") && !strings.Contains(body, "[redacted]") {
			t.Errorf("%s: the answer is %s", test.request, body)
		}
		if f.jobs.run.Notes[0] != "note "+password {
			t.Errorf("%s has changed the run of the service", test.request)
		}
		f = newFixture()
		f.jobs.err = wire.Errorf(wire.CodeNeedsAnswer, "a brake")
		if w := f.do(method, path, test.body, nil); w.Code != http.StatusConflict {
			t.Errorf("%s: an error gives %d %s", test.request, w.Code, w.Body)
		}
	}
}

// Without a word about it, nobody gives up a server that has not answered. With it, only the run that waits for one is given up before its job goes.
func TestRemoveAJobThatWaits(t *testing.T) {
	for query, want := range map[string]string{"": `remove "j_1"`, "?give_up=true": `give up "r_1"`} {
		f := newFixture()
		f.jobs.call = "nothing yet" // so a look at the job is no call
		f.jobs.job = wire.Job{ID: "j_1", LastRun: &wire.Run{ID: "r_1", Unanswered: &wire.Unanswered{Deletions: 1}}}
		f.jobs.gaveUp = func() error { return wire.Errorf(wire.CodeInternal, "the disk is full") }
		if query == "" {
			f.jobs.gaveUp = nil
		}
		w := f.do(http.MethodDelete, "/v1/jobs/j_1"+query, "", nil)
		if f.jobs.call != want || (w.Code == http.StatusNoContent) != (query == "") {
			t.Errorf("%q: %d, %s", query, w.Code, f.jobs.call)
		}
		f.jobs.gaveUp, f.jobs.job.LastRun.Unanswered = nil, nil
		if w := f.do(http.MethodDelete, "/v1/jobs/j_1"+query, "", nil); w.Code != http.StatusNoContent || f.jobs.call != `remove "j_1"` {
			t.Errorf("%q, and nothing waits: %d, %s", query, w.Code, f.jobs.call)
		}
	}
}

// A mistake must not become a request that means more, or an empty list that looks like good news.
func TestRefusedJobRequests(t *testing.T) {
	for _, test := range []struct{ request, body, field string }{
		{"POST /v1/jobs", `{"name":"x","folder":"y"}`, ""},
		{"POST /v1/jobs?unseen=yes", aJob, "unseen"},
		{"POST /v1/jobs/j_1/ask", `{"paths":null}`, "paths"},
		{"POST /v1/jobs/j_1/ask", `{"paths":[]}`, "paths"},
		{"GET /v1/runs?job=", "", "job"},
		{"GET /v1/runs/r_1/entries?group=broken", "", "group"},
		{"GET /v1/runs/r_1/entries?state=", "", "state"},
		{"GET /v1/runs/r_1/entries?to=c", "", "to"},
		{"POST /v1/runs/r_1/choose", `{"choice":"do"}`, ""},
		{"POST /v1/runs/r_1/choose", `{"ids":[],"choice":"do"}`, "ids"},
		{"POST /v1/runs/r_1/choose", `{"ids":["e_1"],"group":"new","choice":"do"}`, ""},
		{"POST /v1/runs/r_1/choose", `{"ids":["e_1"],"folder":"a","choice":"do"}`, ""},
		{"POST /v1/runs/r_1/choose", `{"group":"broken","choice":"do"}`, "group"},
		{"POST /v1/runs/r_1/choose", `{"group":"new","to":"c","choice":"do"}`, "to"},
		{"POST /v1/runs/r_1/choose", `{"group":"new"}`, "choice"},
		{"POST /v1/runs/r_1/choose", `{"group":"new","choice":null}`, "choice"},
		{"POST /v1/runs/r_1/start", `{}`, "seen"},
		{"POST /v1/runs/r_1/start", `{"seen":"x","accept":["all"]}`, "accept"},
		{"POST /v1/runs/r_1/start", `{"seen":"x","hold":["none"]}`, "hold"},
		{"POST /v1/runs/r_1/start", `{"seen":"x","accept":["went_back"],"hold":["went_back"]}`, "hold"},
		{"POST /v1/runs/r_1/start", `{"seen":"x","accept":null}`, "accept"},
		{"POST /v1/runs/r_1/cancel", `{"give_up":null}`, "give_up"},
		{"POST /v1/runs/r_1/cancel", `{"giveup":true}`, ""},
		{"DELETE /v1/jobs/j_1?give_up=false", "", "give_up"},
	} {
		f := newFixture()
		method, path, _ := strings.Cut(test.request, " ")
		e := wantError(t, f.do(method, path, test.body, nil), wire.CodeBadRequest)
		field := ""
		if e.Details != nil {
			field = e.Details.Field
		}
		if f.jobs.call != "" || field != test.field {
			t.Errorf("%s %s: the field is %q, want %q, and the call %q; %s", test.request, test.body, field, test.field, f.jobs.call, e.Message)
		}
	}
}

// A part of a run is no transfer that somebody has asked for. Neither the list nor the events have it.
func TestPartsAreNoTransfers(t *testing.T) {
	f := newFixture()
	f.queue.transfer = wire.Transfer{ID: "t_1", Origin: wire.RunOrigin + "r_1"}
	if w := f.do(http.MethodGet, "/v1/transfers", "", nil); w.Body.String() != "[]" {
		t.Errorf("the list is %s", w.Body)
	}
	f.queue.changed(f.queue.transfer)
	f.queue.removed("t_1")
	f.queue.changed(wire.Transfer{ID: "t_2", Origin: wire.DropOrigin + "d_1"})
	f.queue.removed("t_3")
	f.jobs.changed(wire.Job{ID: "j_1"})
	f.jobs.ran(wire.Run{ID: "r_1"})
	f.jobs.removed("j_2")
	kept := f.handler.(*server).events.kept
	var names []string
	for _, e := range kept {
		names = append(names, e.name+" "+e.about)
	}
	if want := []string{"transfer t_2", "transfer_removed t_3", "job j_1", "run r_1", "job_removed j_2"}; !slices.Equal(names, want) {
		t.Errorf("the events are %q, want %q", names, want)
	}
	if !strings.Contains(string(kept[3].data), `"groups":[],"brakes":[]`) || !strings.Contains(string(kept[2].data), `"leave_out":[]`) {
		t.Errorf("a run is %s, and a job is %s", kept[3].data, kept[2].data)
	}

	// One that the last engine has left can go before there was any news of it.
	f = newFixture(func(f *fixture, _ *Config) {
		f.queue.transfer = wire.Transfer{ID: "t_4", Origin: wire.RunOrigin + "r_1"}
	})
	f.queue.removed("t_4")
	if kept := f.handler.(*server).events.kept; len(kept) != 0 {
		t.Errorf("the events of an old part are %+v", kept)
	}
}

// Who shows a run can ask for its parts and for what it has put into the trash. A mistake is no empty list, which would say that nothing is at work.
func TestWhatARunHasDone(t *testing.T) {
	f := newFixture()
	f.queue.transfer = wire.Transfer{ID: "t_1", Origin: wire.RunOrigin + "r_1", Reason: &wire.ErrorPayload{Message: "reason " + password}}
	w := f.do(http.MethodGet, "/v1/transfers?run=r_1", "", nil)
	if body := w.Body.String(); w.Code != http.StatusOK || f.queue.call != "parts r_1" || f.jobs.call != `run "r_1"` || !strings.Contains(body, `"id":"t_1"`) || strings.Contains(body, password) {
		t.Errorf("the parts: %d, %q, %q, %s", w.Code, f.queue.call, f.jobs.call, body)
	}
	if w := f.do(http.MethodGet, "/v1/trash?run=r_1", "", nil); w.Code != http.StatusOK || f.queue.which.Run == nil || *f.queue.which.Run != "r_1" {
		t.Errorf("the trash: %d, %+v", w.Code, f.queue.which)
	}
	for _, path := range []string{"/v1/transfers?run=", "/v1/trash?run="} {
		if e := wantError(t, f.do(http.MethodGet, path, "", nil), wire.CodeBadRequest); e.Details == nil || e.Details.Field != "run" {
			t.Errorf("%s: %+v", path, e)
		}
	}
	f.jobs.err = wire.Errorf(wire.CodeNotFound, "no such run")
	wantError(t, f.do(http.MethodGet, "/v1/transfers?run=r_2", "", nil), wire.CodeNotFound)
}
