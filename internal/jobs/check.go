package jobs

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// longestName is that of a job, in characters. A list shows it.
const longestName = 100

// refuse returns bad_request with the field for a job that nobody has to ask a server about. Only the sides are left then.
func refuse(n wire.NewJob) error {
	wrong := func(field, format string, args ...any) *wire.Error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
	}
	switch {
	case n.Name != strings.TrimSpace(n.Name) || !utf8.ValidString(n.Name) || strings.ContainsFunc(n.Name, unicode.IsControl):
		return wrong("name", "a name neither begins nor ends with a space, and has no line breaks")
	case utf8.RuneCountInString(n.Name) > longestName:
		return wrong("name", "a name has at most %d characters", longestName)
	case slices.Contains([]wire.Mode{wire.ModeBoth, wire.ModeMerge}, n.Mode):
		return wrong("mode", "changes can only go in one direction yet: copy or mirror")
	case n.Mode != wire.ModeCopy && n.Mode != wire.ModeMirror:
		return wrong("mode", "mode must be copy or mirror")
	case n.KeepBoth:
		return wrong("keep_both", "both versions can only be kept if changes go in both directions, and that is not possible yet")
	case n.Schedule != nil:
		return wrong("schedule", "no job runs by itself yet")
	case n.Keep != nil:
		return wrong("keep", "no old version goes by itself yet")
	case n.MayDelete != nil && *n.MayDelete < 1:
		return wrong("may_delete", "the limit must be a number of files, from 1 on; leave it out for the usual ones")
	}
	if _, err := compare.Patterns(n.LeaveOut, n.WithSystemFiles); err != nil {
		refused := wrong("leave_out", "%s", textOf(err))
		if e, ok := errors.AsType[*wire.Error](err); ok && e.Details != nil {
			refused.Details.Line = e.Details.Line
		}
		return refused
	}
	return nil
}

// asksFor is how long a request waits for the answer of a server.
const asksFor = 20 * time.Second

// mayBe refuses a job that would do harm or could do nothing, see "Refused with 400" in the design. It asks the disks of this computer, and the servers
// only if two paths differ in nothing but case.
func (s *Service) mayBe(ctx context.Context, n wire.NewJob) error {
	if err := refuse(n); err != nil {
		return err
	}
	for _, side := range []struct {
		field string
		at    wire.Location
	}{{"a", n.A}, {"b", n.B}} {
		if side.at.Connection == "" || side.at.Path != "" && strings.Contains("/"+side.at.Path+"/", "//") {
			return wire.Errorf(wire.CodeBadRequest, "each side needs a connection, and a path without empty names that neither begins nor ends with /").WithField(side.field)
		}
	}
	return s.mayStillBe(ctx, job{a: n.A, b: n.B, asked: askedIn(n)})
}

// mayStillBe is what can change after a job was made, so it is asked again before each look and before the first step: a volume shows a server in one of
// the folders, a connection leads to the other side now, or somebody has made an encrypted folder there, and everybody could read what a run would copy
// into that.
func (s *Service) mayStillBe(ctx context.Context, j job) error {
	changesA := j.asked.Mode == wire.ModeBoth || j.asked.Mode == wire.ModeMerge
	if err := s.Files.MayBeSide(ctx, j.a, changesA); err != nil {
		return aboutSide(err, "a")
	}
	if err := s.Files.MayBeSide(ctx, j.b, true); err != nil {
		return aboutSide(err, "b")
	}
	if changesA {
		if err := s.Files.Exposes(j.a, wire.Folder, time.Time{}); err != nil {
			return aboutSide(err, "a")
		}
	}
	if err := s.Files.Exposes(j.b, wire.Folder, time.Time{}); err != nil {
		return aboutSide(err, "b")
	}
	return s.areApart(ctx, j.a, j.b)
}

// aboutSide names the side in an error about a place, whatever else that says already. The names of a request with one path mean nothing here.
func aboutSide(err error, field string) error {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok {
		return err
	}
	about, details := e.WithMessage(e.Message), wire.Details{}
	if e.Details != nil {
		details = *e.Details
	}
	details.Field = field
	about.Details = &details
	return about
}

// areApart refuses two sides that are one place, or one inside of the other: a mirror of that would delete its own original.
func (s *Service) areApart(ctx context.Context, a, b wire.Location) error {
	placesA, placesB := s.placesOf(a), s.placesOf(b)
	paths := s.Files.Paths(a, b) // on this computer, a link on the way can lead from one to the other
	placesA, placesB = append(placesA, paths[a]...), append(placesB, paths[b]...)
	nameA, nameB := s.named(a, b)
	refused := wire.Errorf(wire.CodeBadRequest, "“%s” and “%s” are the same folder, or one is inside of the other", nameA, nameB).WithField("b")
	switch {
	case areTogether(placesA, placesB, false):
		return refused
	case !areTogether(placesA, placesB, true):
		return nil
	}
	for i, at := range []wire.Location{a, b} { // two folders on most servers, and one on the others
		isOne := false
		err := s.asks(ctx, at, func(ctx context.Context) error {
			facts, err := s.Files.Facts(ctx, at)
			if err != nil {
				return err
			}
			rules, err := s.Files.Names(ctx, at)
			isOne = ignoresCase(facts, rules)
			return err
		})
		if err != nil {
			return wire.AboutField(err, []string{"a", "b"}[i])
		}
		if isOne {
			return refused
		}
	}
	return nil
}

// ignoresCase reports whether two names in a folder that differ only in case are one, or can be. The facts know what is so in this folder, such as one on a
// stick below a system that tells case apart, and the names what is so for all of the connection.
func ignoresCase(facts queue.Facts, rules queue.Names) bool {
	return facts.IgnoreCase || rules.IgnoreCase || rules.CaseUnknown
}

// asks makes a call for a request. It goes through the gates of the queue, so nobody sends a wrong password again and again, but it does not wait at one:
// whoever has asked wants to know why there is no answer.
func (s *Service) asks(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error {
	ctx, end := context.WithTimeoutCause(ctx, asksFor, wire.Errorf(wire.CodeRemoteTimeout, "“%s” does not answer", s.Files.Label(at.Connection)))
	defer end()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	err := s.Queue.Reach(queue.Asked(ctx), at, func(reason *wire.ErrorPayload) {
		if reason != nil {
			cancel(reason.AsError())
		}
	}, call)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func (s *Service) factsOf(ctx context.Context, at wire.Location) (facts queue.Facts, err error) {
	err = s.asks(ctx, at, func(ctx context.Context) (err error) {
		facts, err = s.Files.Facts(ctx, at)
		return err
	})
	return facts, err
}

// Check asks the servers what a run of a new job could rely on, and says what somebody should know before it is saved.
func (s *Service) Check(ctx context.Context, n wire.NewJob) (wire.JobCheck, error) {
	if err := s.mayBe(ctx, n); err != nil {
		return wire.JobCheck{}, err
	}
	var a, b queue.Facts
	var errA, errB error
	var both sync.WaitGroup
	both.Go(func() { a, errA = s.factsOf(ctx, n.A) })
	both.Go(func() { b, errB = s.factsOf(ctx, n.B) })
	both.Wait()
	if errA != nil {
		return wire.JobCheck{}, wire.AboutField(errA, "a")
	}
	if errB != nil {
		return wire.JobCheck{}, wire.AboutField(errB, "b")
	}
	others, err := s.othersInTheWay(ctx, n)
	if err != nil {
		return wire.JobCheck{}, err
	}
	nameA, nameB := s.named(n.A, n.B)
	return wire.JobCheck{A: a.SideFacts, B: b.SideFacts, Warnings: warnings(n, a.SideFacts, b.SideFacts, nameA, nameB, others)}, nil
}

// notWritten is the error for a side in which nothing can be written.
func notWritten(facts queue.Facts, where string) *wire.Error {
	if said, ok := errors.AsType[*wire.Error](facts.ReadOnly); ok {
		return wire.Errorf(wire.CodeCannotWrite, "%s", said.Message)
	}
	return wire.Errorf(wire.CodeCannotWrite, "nothing can be written %s", where)
}

// warnings are sentences for people, in the order of their weight. The texts are those of section 9 of the design.
func warnings(n wire.NewJob, a, b wire.SideFacts, nameA, nameB string, others []string) (all []string) {
	isMirror := n.Mode == wire.ModeMirror
	if !b.Writes {
		all = append(all, nameB+" cannot be written, so it gets nothing.")
	}
	all = append(all, others...)
	if b.Writes && !b.Replaces {
		all = append(all, "Files in "+nameB+" cannot be replaced, so only new ones are copied.")
	}
	switch {
	case isMirror && !b.Deletes:
		all = append(all, nameB+" has no trash, so nothing is deleted there.")
	case isMirror && !a.Proves:
		all = append(all, nameA+" does not say what is gone, so this job never deletes anything in "+nameB+".")
	}
	for _, side := range []struct {
		facts wire.SideFacts
		name  string
	}{{a, nameA}, {b, nameB}} {
		if side.facts.Sees == "size" {
			all = append(all, "A change that keeps the size of a file cannot be seen on "+side.name+".")
		}
	}
	if !b.Erases && (b.Replaces || isMirror && b.Deletes) {
		all = append(all, "Old versions in "+nameB+" can only be deleted with another program, so they become more and more.")
	}
	return append(all, "Rights, owners and links are not copied.")
}

// othersInTheWay names the jobs that change the same folder, or the original of this one from its copy.
func (s *Service) othersInTheWay(ctx context.Context, n wire.NewJob) (all []string, err error) {
	var saved []job
	err = s.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		saved, err = list(tx, scanJob, "SELECT "+jobColumns+" FROM jobs WHERE name <> '' AND name_key <> ? ORDER BY name_key", names.Key(n.Name, true))
		return err
	})
	a, b := s.placesOf(n.A), s.placesOf(n.B)
	nameA, nameB := s.named(n.A, n.B)
	for _, j := range saved {
		from, to := s.placesOf(j.a), s.placesOf(j.b)
		switch {
		case areTogether(b, to, true):
			all = append(all, "“"+j.name+"” changes the same folder in "+nameB+". Each of the two jobs can undo what the other has done.")
		case areTogether(a, to, true) && areTogether(b, from, true):
			all = append(all, "“"+j.name+"” copies from "+nameB+" to "+nameA+". Each of the two jobs can undo what the other has done.")
		}
	}
	return all, err
}
