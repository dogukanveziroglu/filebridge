package queue

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for the runs that compare two folders and make them the same, see docs/design/sync.md, sections 4 and 11. A part of a run is a
// transfer with its own origin. It has the gates, proofs, pauses and crashes of every transfer, and differs from one of a person in this:
//
//   - Its things are known already, each with its kind and its place, so nobody reads a source, and no two of them are in one folder of the plan.
//   - Each goes exactly to its place. If anything but the file of the plan is there, the thing has failed with "changed", at once and without
//     another try, and never gets the name "name (2)".
//   - Right before something goes to the trash or gets another place, the run looks once more, see Checks.
//   - What a step has found out is kept until the run has taken it, see TakePart.

// Part is some work of a run.
type Part struct {
	Run       string         // its id, see wire.RunOrigin
	Operation wire.Operation // copy, move or delete
	// Target is the root of the side that changes. For a delete it does not go into transfers.target_connection: findWork would take that for a
	// move between connections.
	Target wire.Location
	Other  wire.Location // the root of the other side. Checks ask there too, so each step needs its server
	Mount  string        // where the disk of Target is mounted, as the run has seen it
	Things []Thing       // up to 1,000; each is an item of its own, with place and parent 0
}

// Thing is one step of a run.
type Thing struct {
	Key    int64          // of the row in entries. Checks and Result have it too
	Kind   wire.EntryKind // a copy only makes a folder, and copies nothing in it
	Source wire.Location
	Seen   wire.Entry // what is at the source by the plan
	Path   string     // where it goes, in the connection of Target; "" for a delete
	// Old is the only file that a copy may replace, and nil if the name has to be free.
	Old *wire.Entry
}

// Result is how a thing has ended.
type Result struct {
	Key   int64              `json:"-"`
	State wire.ItemState     `json:"state"` // done, failed or cancelled
	Error *wire.ErrorPayload `json:"error,omitempty"`
	Trash string             `json:"trash,omitempty"` // the id of the entry of what was deleted or replaced, also if the step has failed after that
	// Source and Target are only for a copy that is done: the source as it was read, and the copy as the target shows it.
	Source *compare.Saved `json:"source,omitempty"`
	Target *compare.Saved `json:"target,omitempty"`
	SHA256 string         `json:"sha256,omitempty"` // of the content, see Receipt.Content
}

// Checks looks for a run right before and right after something goes to the trash or gets another place. An outage closes the gate, as for
// every other call of a step.
type Checks interface {
	// Before returns nil only if everything is as the plan has it. Nothing has happened after an error.
	Before(ctx context.Context, key int64) error
	// After looks into a folder in the trash. After an error the entry there is "unproven", as that of a move between connections.
	After(ctx context.Context, key int64, place wire.Location) error
}

// Facts are what a connection says about the files at a place.
type Facts struct {
	wire.SideFacts
	// OneByOne says that Files.Detail knows more than a list: the time that a copy keeps, or a hash.
	OneByOne bool
}

// Disk is a disk of this computer on which files of a folder are.
type Disk struct {
	Inside string `json:"inside"` // "" for that of the folder itself, or the path below it at which another one is mounted
	ID     string `json:"id"`     // the UUID of the file system; without one, its type and its source
}

// exactly is the rule of a part for a name that is taken, in the column on_conflict. No client can send it.
const exactly = "exactly"

// isPart reports whether the transfer is a part of a run.
func (t transfer) isPart() bool { return strings.HasPrefix(t.origin, wire.RunOrigin) }

// errTaken is what a thing of a part gets if its name is not as the plan has it.
func errTaken(at wire.Location) error {
	return wire.Errorf(wire.CodeChanged, "something else has the name %q since the comparison, so nothing was done with it", shown(at))
}

// Use sets who checks the steps of parts. Before it, and after Use(nil), no step of a part begins, and only what has begun comes to its end.
func (s *Service) Use(c Checks) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks = c
	s.nudge()
}

// Told is called when a transaction with AddPart or TakePart has ended. It wakes the scheduler, which would not see the part before, and sends the
// events.
func (s *Service) Told(ids ...string) {
	for _, id := range ids {
		s.changed(id)
	}
	s.nudge()
}

// Parts returns the parts of a run that nobody has taken yet, the newest first.
func (s *Service) Parts(ctx context.Context, run string) ([]wire.Transfer, error) {
	return s.views(ctx, "WHERE origin = ? AND origin <> '' ORDER BY n DESC", wire.RunOrigin+run) // the second condition is that of the index
}

// AddPart makes the transfer in a transaction of the caller. in_use names the transfer that is in the way. The parts of one run are never in the
// way of each other.
func (s *Service) AddPart(tx *sql.Tx, p Part) (id string, err error) {
	return "", errors.ErrUnsupported
}

// TakePart returns the results of a part that has ended, and removes its transfer and its items in the same transaction. in_use: something of
// it can still be at work at the server.
func (s *Service) TakePart(tx *sql.Tx, id string) ([]Result, error) {
	return nil, errors.ErrUnsupported
}

// Reach makes a call that only reads, with the patience of a step: it waits while the gate of the place is shut, and makes the call again
// after an outage. It returns the answer of the server, or the error of ctx. waits gets the reason each time it begins to wait, and nil when it
// goes on. So a wrong password is sent once, whoever asks.
func (s *Service) Reach(ctx context.Context, at wire.Location, waits func(*wire.ErrorPayload), call func(ctx context.Context) error) error {
	return errors.ErrUnsupported
}

// checkedBefore asks the run right before a thing of a part goes to the trash or gets another place.
func (s *Service) checkedBefore(ctx context.Context, r *run, it item) error {
	return errors.ErrUnsupported
}

type newsKey struct{}

// WithNews returns a context for a call that can take long. List calls said whenever more names have come, with how many there are so far, and as
// long as they come, it has no time limit. SHA256 calls it with the bytes that it has read.
func WithNews(ctx context.Context, said func(soFar int64)) context.Context {
	return context.WithValue(ctx, newsKey{}, said)
}

// NewsOf returns the function of WithNews, or nil.
func NewsOf(ctx context.Context) func(soFar int64) {
	said, _ := ctx.Value(newsKey{}).(func(int64))
	return said
}
