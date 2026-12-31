package jobs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What cannot be done yet is refused with its field, so that nobody saves a job that does less than it says.
func TestRefuse(t *testing.T) {
	good := wire.NewJob{Name: "Photos", Mode: wire.ModeMirror, LeaveOut: []string{"*.tmp", "/docs/drafts"}, MayDelete: new(int64(1))}
	if err := refuse(good); err != nil {
		t.Errorf("a good job: %v", err)
	}
	if err := refuse(wire.NewJob{Mode: wire.ModeCopy}); err != nil {
		t.Errorf("a comparison without a name: %v", err)
	}
	for field, changes := range map[string][]func(n *wire.NewJob){
		"name":       {func(n *wire.NewJob) { n.Name = " a" }, func(n *wire.NewJob) { n.Name = "a\nb" }, func(n *wire.NewJob) { n.Name = "a\xff" }, func(n *wire.NewJob) { n.Name = strings.Repeat("ü", 101) }},
		"mode":       {func(n *wire.NewJob) { n.Mode = "" }, func(n *wire.NewJob) { n.Mode = wire.ModeBoth }, func(n *wire.NewJob) { n.Mode = wire.ModeMerge }},
		"keep_both":  {func(n *wire.NewJob) { n.KeepBoth = true }},
		"schedule":   {func(n *wire.NewJob) { n.Schedule = &wire.Schedule{} }},
		"keep":       {func(n *wire.NewJob) { n.Keep = &wire.Keep{Days: 30} }},
		"may_delete": {func(n *wire.NewJob) { n.MayDelete = new(int64(0)) }},
		"leave_out":  {func(n *wire.NewJob) { n.LeaveOut = []string{"a", `b\`} }},
	} {
		for i, change := range changes {
			n := good
			change(&n)
			e, ok := errors.AsType[*wire.Error](refuse(n))
			if !ok || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != field {
				t.Errorf("%s, %d: got %v", field, i, e)
			}
			if field == "leave_out" && ok && (e.Details.Line != 2 || !strings.HasPrefix(e.Message, "line 2, ")) { // people read this text
				t.Errorf("the second pattern is wrong: %q, %+v", e.Message, e.Details)
			}
		}
	}
}

// A request without a choice is none, and every other word comes back as it went out.
func TestWords(t *testing.T) {
	for _, c := range choices {
		if back, ok := choiceOf(shownChoice(c)); !ok || back != c {
			t.Errorf("%q comes back as %q", c, back)
		}
	}
	for _, s := range []compare.Step{compare.StepNone, compare.StepCopy, compare.StepMove, compare.StepDelete, compare.StepBoth, compare.StepRemember, compare.StepForget} {
		if !slices.Contains([]string{"copy", "move", "delete", "both", "none"}, shownStep(s)) {
			t.Errorf("a client gets the step %q", shownStep(s))
		}
	}
	if IsChoice("") || !IsChoice(wire.ChoiceNothing) || !IsGroup(string(compare.GroupOnlyThere)) || IsGroup("") || !IsState("failed") || IsState("gone") {
		t.Error("a word is taken for something else")
	}
}

// The check says what a run can rely on, and what somebody should know before the job is saved, the most important first.
func TestCheck(t *testing.T) {
	good := wire.SideFacts{Writes: true, Replaces: true, Deletes: true, Erases: true, Proves: true, Sees: "time", KeepsTimes: true, Folders: true}
	const rights = "Rights, owners and links are not copied."
	for _, test := range []struct {
		name  string
		mode  wire.Mode
		facts func(a, b *wire.SideFacts)
		want  []string
	}{
		{"good", wire.ModeMirror, func(_, _ *wire.SideFacts) {}, []string{rights}},
		{"FTP as the original", wire.ModeMirror, func(a, _ *wire.SideFacts) { a.Proves, a.Sees = false, "size" }, []string{
			"Documents (a) does not say what is gone, so this job never deletes anything in backup (b).", "A change that keeps the size of a file cannot be seen on Documents (a).", rights}},
		{"nothing is deleted anyway", wire.ModeCopy, func(a, _ *wire.SideFacts) { a.Proves = false }, []string{rights}},
		{"a server without a trash", wire.ModeMirror, func(_, b *wire.SideFacts) { b.Replaces, b.Deletes, b.Erases = false, false, false }, []string{
			"Files in backup (b) cannot be replaced, so only new ones are copied.", "backup (b) has no trash, so nothing is deleted there.", rights}},
		{"old versions stay", wire.ModeMirror, func(_, b *wire.SideFacts) { b.Erases, b.Sees = false, "size" }, []string{
			"A change that keeps the size of a file cannot be seen on backup (b).", "Old versions in backup (b) can only be deleted with another program, so they become more and more.", rights}},
		{"read only", wire.ModeMirror, func(_, b *wire.SideFacts) { *b = wire.SideFacts{Proves: true, Sees: "time"} }, []string{
			"backup (b) cannot be written, so it gets nothing.", "backup (b) has no trash, so nothing is deleted there.", rights}},
	} {
		b := newBegun(t, asked{Mode: wire.ModeMirror})
		b.Files = checkLabels{b.files}
		b.a.facts.SideFacts, b.b.facts.SideFacts = good, good
		test.facts(&b.a.facts.SideFacts, &b.b.facts.SideFacts)
		n := wire.NewJob{Name: "Job", Mode: test.mode, A: wire.Location{Connection: "a", Path: "x/Documents"}, B: wire.Location{Connection: "b", Path: "backup"}}
		got, err := b.Check(t.Context(), n)
		if err != nil || got.A != b.a.facts.SideFacts || got.B != b.b.facts.SideFacts || !slices.Equal(got.Warnings, test.want) {
			t.Errorf("%s: got %+v, %v, want %q", test.name, got, err, test.want)
		}
	}
}

// checkLabels are files whose connections have names.
type checkLabels struct{ *fakeFiles }

func (checkLabels) Label(connection string) string { return connection }

// Two jobs that change one folder, or that go the two ways between two folders, each undo what the other one has done.
func TestCheckOtherJobs(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror}) // from a: to b:
	b.Files = checkLabels{b.files}
	b.files.servers["c"] = newFakeFiles("c").servers["c"]
	at := func(connection, path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	const undoes = " Each of the two jobs can undo what the other has done."
	for _, test := range []struct {
		n    wire.NewJob
		want string
	}{
		{wire.NewJob{Name: "New", A: at("c", ""), B: at("b", "x")}, "“Job” changes the same folder in x (b)." + undoes},
		{wire.NewJob{Name: "New", A: at("b", "x"), B: at("a", "")}, "“Job” copies from all of a to x (b)." + undoes},
		{wire.NewJob{Name: "New", A: at("b", ""), B: at("c", "")}, ""}, // one after the other
		{wire.NewJob{Name: "New", A: at("a", ""), B: at("c", "")}, ""}, // two copies of one folder
		{wire.NewJob{Name: "New", A: at("c", ""), B: at("a", "")}, ""}, // the original of the other one is a copy itself
		{wire.NewJob{Name: "JOB", A: at("a", ""), B: at("b", "")}, ""}, // the job itself
	} {
		test.n.Mode = wire.ModeMirror
		got, err := b.Check(t.Context(), test.n)
		if err != nil || len(got.Warnings) == 0 || (len(got.Warnings) == 2) != (test.want != "") || test.want != "" && got.Warnings[0] != test.want {
			t.Errorf("%+v: got %q, %v, want %q", test.n, got.Warnings, err, test.want)
		}
	}
}

// A check asks through the gates, but does not wait at one, and never for ever. The error names the side.
func TestCheckServerIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlay(t)
		n := wire.NewJob{Mode: wire.ModeMirror, A: wire.Location{Connection: "a"}, B: wire.Location{Connection: "b"}}
		p.log.reach = func(ctx context.Context, waits func(*wire.ErrorPayload), _ func(ctx context.Context) error) error {
			waits(&wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "the password is wrong", Details: &wire.Details{Asked: "a code"}})
			<-ctx.Done()
			return ctx.Err()
		}
		_, err := p.Check(t.Context(), n)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeRemoteAuthFailed || e.Message != "the password is wrong" {
			t.Errorf("behind a gate: %v", err)
		}
		p.log.reach = func(ctx context.Context, _ func(*wire.ErrorPayload), _ func(ctx context.Context) error) error {
			<-ctx.Done()
			return ctx.Err()
		}
		began := time.Now()
		_, err = p.Check(t.Context(), n)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeRemoteTimeout || e.Details == nil || e.Details.Field != "a" || time.Since(began) != asksFor {
			t.Errorf("a silent server: %v after %s", err, time.Since(began))
		}
		p.log.reach = nil
		p.files.hook = func(call string) error {
			if call == "facts b:" {
				return wire.Errorf(wire.CodeRemoteDenied, "no")
			}
			return nil
		}
		_, err = p.Check(t.Context(), n)
		requestsWant(t, "one that refuses", err, wire.CodeRemoteDenied, "b")
		_, err = p.Check(t.Context(), wire.NewJob{Mode: wire.ModeMirror, A: n.A, B: n.A})
		requestsWant(t, "a job that nobody can add", err, wire.CodeBadRequest, "b")
	})
}
