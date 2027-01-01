package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Jobs compare two folders and make them the same, see docs/design/sync.md. *jobs.Service implements it. The errors are wire.Errors, not_found for an
// unknown id.
type Jobs interface {
	Jobs(ctx context.Context) ([]wire.Job, error)
	Job(ctx context.Context, id string) (wire.Job, error)
	Check(ctx context.Context, n wire.NewJob) (wire.JobCheck, error)
	Add(ctx context.Context, n wire.NewJob) (wire.Job, error)
	// AddUnseen is Add for a run without a person, which comes next.
	AddUnseen(ctx context.Context, n wire.NewJob) (wire.Job, error)
	Change(ctx context.Context, id string, c wire.JobChange) (wire.Job, error)
	Remove(ctx context.Context, id string) error
	SetPaused(ctx context.Context, id string, paused bool) (wire.Job, error)
	Ask(ctx context.Context, id string, paths []string) error

	Compare(ctx context.Context, job string, unseen bool) (wire.Run, error)
	Runs(ctx context.Context, job, cursor string) (wire.Runs, error)
	Run(ctx context.Context, id string) (wire.Run, error)
	Entries(ctx context.Context, run string, f jobs.Filter) (wire.RunEntries, error)
	Choose(ctx context.Context, run string, c wire.Choose) (wire.Run, error)
	Start(ctx context.Context, run string, c wire.StartRun) (wire.Run, error)
	Pause(ctx context.Context, run string) (wire.Run, error)
	Resume(ctx context.Context, run string) (wire.Run, error)
	Cancel(ctx context.Context, run string) (wire.Run, error)
	// GiveUp is for a run that was cancelled and waits for a server which never comes back.
	GiveUp(ctx context.Context, run string) (wire.Run, error)

	Subscribe(job func(wire.Job), removed func(id string), run func(wire.Run))
}

var _ Jobs = (*jobs.Service)(nil)

const (
	jobPath = "/v1/jobs/{id}"
	runPath = "/v1/runs/{id}"
)

func (s *server) jobRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/jobs", status: ok, handle: s.jobs},
		{pattern: "POST /v1/jobs", status: http.StatusCreated, handle: s.addJob, body: true, query: []string{"unseen"}},
		{pattern: "POST /v1/jobs/check", status: ok, handle: s.checkJob, body: true},
		{pattern: "GET " + jobPath, status: ok, handle: s.oneJob(s.Jobs.Job)},
		{pattern: "PATCH " + jobPath, status: ok, handle: s.changeJob, body: true},
		{pattern: "DELETE " + jobPath, status: http.StatusNoContent, handle: s.removeJob, query: []string{"give_up"}},
		{pattern: "POST " + jobPath + "/pause", status: ok, handle: s.oneJob(s.pauseJob(true))},
		{pattern: "POST " + jobPath + "/resume", status: ok, handle: s.oneJob(s.pauseJob(false))},
		{pattern: "POST " + jobPath + "/ask", status: ok, handle: s.askAgain, body: true},
		{pattern: "POST " + jobPath + "/compare", status: http.StatusCreated, handle: s.compareJob, body: true},
		{pattern: "GET /v1/runs", status: ok, handle: s.runs, query: []string{"job", "cursor"}},
		{pattern: "GET " + runPath, status: ok, handle: s.oneRun(s.Jobs.Run)},
		{pattern: "GET " + runPath + "/entries", status: ok, handle: s.runEntries, query: []string{"group", "to", "folder", "state", "cursor"}},
		{pattern: "POST " + runPath + "/choose", status: ok, handle: s.choose, body: true},
		{pattern: "POST " + runPath + "/start", status: ok, handle: s.startRun, body: true},
		{pattern: "POST " + runPath + "/pause", status: ok, handle: s.oneRun(s.Jobs.Pause)},
		{pattern: "POST " + runPath + "/resume", status: ok, handle: s.oneRun(s.Jobs.Resume)},
		{pattern: "POST " + runPath + "/cancel", status: ok, handle: s.cancelRun, body: true},
	}
}

func (s *server) jobs(r *http.Request) (any, error) {
	all, err := s.Jobs.Jobs(r.Context())
	views := make([]wire.Job, len(all))
	for i, j := range all {
		views[i] = s.job(j)
	}
	return views, err
}

// oneJob makes the handler for a call that needs only an id and returns the job.
func (s *server) oneJob(call func(ctx context.Context, id string) (wire.Job, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		j, err := call(r.Context(), r.PathValue("id"))
		return s.job(j), err
	}
}

func (s *server) oneRun(call func(ctx context.Context, id string) (wire.Run, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		run, err := call(r.Context(), r.PathValue("id"))
		return s.run(run), err
	}
}

func (s *server) pauseJob(paused bool) func(ctx context.Context, id string) (wire.Job, error) {
	return func(ctx context.Context, id string) (wire.Job, error) { return s.Jobs.SetPaused(ctx, id, paused) }
}

func (s *server) checkJob(r *http.Request) (any, error) {
	var n wire.NewJob
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	c, err := s.Jobs.Check(r.Context(), n)
	c.Warnings = s.redacted(c.Warnings)
	return c, err
}

func (s *server) addJob(r *http.Request) (any, error) {
	var n wire.NewJob
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	add := s.Jobs.Add
	if unseen := r.URL.Query().Get("unseen"); unseen == "true" {
		add = s.Jobs.AddUnseen
	} else if unseen != "" {
		return nil, wire.Errorf(wire.CodeBadRequest, "unseen must be true or left out").WithField("unseen")
	}
	j, err := add(r.Context(), n)
	return s.job(j), err
}

// changeJob takes a null as it is: it takes a schedule or a limit away.
func (s *server) changeJob(r *http.Request) (any, error) {
	var c wire.JobChange
	if err := decode(r, &c); err != nil {
		return nil, err
	}
	j, err := s.Jobs.Change(r.Context(), r.PathValue("id"), c)
	return s.job(j), err
}

// removeJob does not wait with give_up for a server that never comes back, if the last run of the job was cancelled and waits for one, as cancelRun.
func (s *server) removeJob(r *http.Request) (any, error) {
	id := r.PathValue("id")
	giveUp := r.URL.Query().Get("give_up")
	if giveUp != "" && giveUp != "true" {
		return nil, wire.Errorf(wire.CodeBadRequest, "give_up must be true or left out").WithField("give_up")
	}
	if giveUp != "" {
		j, err := s.Jobs.Job(r.Context(), id)
		if err == nil && j.LastRun != nil && j.LastRun.Unanswered != nil {
			_, err = s.Jobs.GiveUp(r.Context(), j.LastRun.ID)
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, s.Jobs.Remove(r.Context(), id)
}

// cancelRun has no body in most requests.
func (s *server) cancelRun(r *http.Request) (any, error) {
	var c wire.CancelRun
	if r.ContentLength != 0 {
		if err := decodeWithoutNull(r, &c); err != nil {
			return nil, err
		}
	}
	if c.GiveUp {
		return s.oneRun(s.Jobs.GiveUp)(r)
	}
	return s.oneRun(s.Jobs.Cancel)(r)
}

// askAgain means more without paths, so null is no way to leave them out, and an empty list is a mistake.
func (s *server) askAgain(r *http.Request) (any, error) {
	var a wire.AskAgain
	if err := decodeWithoutNull(r, &a); err != nil {
		return nil, err
	}
	if a.Paths != nil && len(a.Paths) == 0 {
		return nil, wire.Errorf(wire.CodeBadRequest, "name at least one path, or leave paths out for all of them").WithField("paths")
	}
	id := r.PathValue("id")
	if err := s.Jobs.Ask(r.Context(), id, a.Paths); err != nil {
		return nil, err
	}
	j, err := s.Jobs.Job(r.Context(), id)
	return s.job(j), err
}

func (s *server) compareJob(r *http.Request) (any, error) {
	var n wire.NewRun
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	run, err := s.Jobs.Compare(r.Context(), r.PathValue("id"), n.Unseen)
	return s.run(run), err
}

func (s *server) runs(r *http.Request) (any, error) {
	q := r.URL.Query()
	if q.Has("job") && q.Get("job") == "" {
		return nil, wire.Errorf(wire.CodeBadRequest, "the id of the job is empty; leave it out for the runs of all jobs").WithField("job")
	}
	page, err := s.Jobs.Runs(r.Context(), q.Get("job"), q.Get("cursor"))
	runs := make([]wire.Run, len(page.Runs))
	for i, run := range page.Runs {
		runs[i] = s.run(run)
	}
	page.Runs = runs
	return page, err
}

func isSide(word string) bool { return word == "a" || word == "b" }

// runEntries refuses values that no entry can have. The list would be empty, and a script would take that for "nothing has failed".
func (s *server) runEntries(r *http.Request) (any, error) {
	q := r.URL.Query()
	f := jobs.Filter{Group: q.Get("group"), To: q.Get("to"), Folder: q.Get("folder"), State: q.Get("state"), Cursor: q.Get("cursor")}
	for _, one := range []struct {
		name, value string
		is          func(word string) bool
	}{{"group", f.Group, jobs.IsGroup}, {"to", f.To, isSide}, {"state", f.State, jobs.IsState}} {
		if q.Has(one.name) && !one.is(one.value) {
			return nil, wire.Errorf(wire.CodeBadRequest, "there is no %s %q", one.name, one.value).WithField(one.name)
		}
	}
	page, err := s.Jobs.Entries(r.Context(), r.PathValue("id"), f)
	entries := make([]wire.RunEntry, len(page.Entries))
	for i, e := range page.Entries {
		e.Error, e.Choices = s.reason(e.Error), list(e.Choices)
		entries[i] = e
	}
	page.Entries = entries
	return page, err
}

// choose takes nothing for granted, because a choice can delete files.
func (s *server) choose(r *http.Request) (any, error) {
	var c wire.Choose
	if err := decodeWithoutNull(r, &c); err != nil {
		return nil, err
	}
	switch {
	case (c.IDs == nil) == (c.Group == ""):
		return nil, wire.Errorf(wire.CodeBadRequest, "send either ids or group")
	case c.Group == "" && len(c.IDs) == 0:
		return nil, wire.Errorf(wire.CodeBadRequest, "name at least one entry of the plan").WithField("ids")
	case c.Group == "" && (c.To != "" || c.Folder != ""):
		return nil, wire.Errorf(wire.CodeBadRequest, "to and folder go only with group")
	case c.Group != "" && !jobs.IsGroup(c.Group):
		return nil, wire.Errorf(wire.CodeBadRequest, "there is no group %q", c.Group).WithField("group")
	case c.To != "" && !isSide(c.To):
		return nil, wire.Errorf(wire.CodeBadRequest, "to must be a or b").WithField("to")
	case !jobs.IsChoice(c.Choice):
		return nil, wire.Errorf(wire.CodeBadRequest, "there is no choice %q", c.Choice).WithField("choice")
	}
	run, err := s.Jobs.Choose(r.Context(), r.PathValue("id"), c)
	return s.run(run), err
}

// startRun is where files begin to go away. So whoever calls it has to say which plan he has seen, and what he says about each brake.
func (s *server) startRun(r *http.Request) (any, error) {
	var c wire.StartRun
	if err := decodeWithoutNull(r, &c); err != nil {
		return nil, err
	}
	if c.Seen == "" {
		return nil, wire.Errorf(wire.CodeBadRequest, "seen is missing; it comes with the plan that the user has seen").WithField("seen")
	}
	for _, answers := range []struct {
		field string
		kinds []string
	}{{"accept", c.Accept}, {"hold", c.Hold}} {
		for _, kind := range answers.kinds {
			switch {
			case !slices.Contains([]string{wire.BrakeOtherSide, wire.BrakeEmpty, wire.BrakeNoRoom, wire.BrakeManyDeleted, wire.BrakeManyReplaced, wire.BrakeWentBack, wire.BrakeEmptiedFolder}, kind):
				return nil, wire.Errorf(wire.CodeBadRequest, "there is no brake %q", kind).WithField(answers.field)
			case answers.field == "hold" && slices.Contains(c.Accept, kind):
				return nil, wire.Errorf(wire.CodeBadRequest, "%q is accepted and held at the same time", kind).WithField("hold")
			}
		}
	}
	run, err := s.Jobs.Start(r.Context(), r.PathValue("id"), c)
	return s.run(run), err
}

// job is j as clients may see it.
func (s *server) job(j wire.Job) wire.Job {
	j.LeaveOut = list(j.LeaveOut)
	if j.LastRun != nil {
		j.LastRun = new(s.run(*j.LastRun))
	}
	return j
}

// run is r as clients may see it.
func (s *server) run(r wire.Run) wire.Run {
	r.Reason, r.Notes = s.reason(r.Reason), s.redacted(r.Notes)
	r.Groups, r.Brakes, r.Look.LeftOut = list(r.Groups), list(r.Brakes), list(r.Look.LeftOut)
	return r
}
