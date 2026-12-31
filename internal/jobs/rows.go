package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the rows of the tables in internal/state, as the rest of the package uses them. Nothing else in it knows how they are written down.
// JSON changes a name that is not UTF-8, so a path is either a column or in a type of internal/compare.

// The stages of a run, in their order. A run in stageReady waits for a person.
const (
	stageLooking  = "looking"
	stageSettling = "settling"
	stageReading  = "reading"
	stageReady    = "ready"
	stageWorking  = "working"
	stageClosing  = "closing"
	stageEnded    = "ended"
)

// The states of a folder.
const (
	folderToRead = "to_read"
	folderRead   = "read"
	folderUnread = "unread" // with a reason
)

// The states of an entry, see wire.RunEntry.
const (
	entryOpen   = "open"
	entryGiven  = "given" // a part has it
	entryDone   = "done"
	entryFailed = "failed"
	entryLeft   = "left"
)

// job is a row of the table jobs.
type job struct {
	n         int64
	id        string
	name      string
	a, b      wire.Location
	asked     asked
	aIs, bIs  *identity // nil as long as there is no line
	seen      bool
	paused    bool
	dueFrom   *time.Time
	held      []wire.Brake
	age       int64
	countedAt *time.Time
	createdAt time.Time
	runsGone  int64 // how many of its runs are not kept any more
}

// asked is what somebody has said about a job, but for its name and its sides. A run has a copy of it.
type asked struct {
	Mode            wire.Mode      `json:"mode"`
	LeaveOut        []string       `json:"leave_out,omitempty"`
	WithSystemFiles bool           `json:"with_system_files,omitempty"`
	KeepBoth        bool           `json:"keep_both,omitempty"`
	MayDelete       *int64         `json:"may_delete,omitempty"`
	Schedule        *wire.Schedule `json:"schedule,omitempty"`
	Keep            *wire.Keep     `json:"keep,omitempty"`
}

func askedIn(n wire.NewJob) asked {
	return asked{n.Mode, n.LeaveOut, n.WithSystemFiles, n.KeepBoth, n.MayDelete, n.Schedule, n.Keep}
}

// identity is by what a job knows a side again, see "The brakes" in the design.
type identity struct {
	User  string       `json:"user,omitempty"`
	Disks []queue.Disk `json:"disks,omitempty"`
}

// others returns where a side is another one than the job knows: "" for all of it, or the paths below it, as the side writes them, at which another disk
// is mounted now, or one that was not there, or none any more. There are none if the job knows nothing yet. It is what the brake other_side is about: the
// lines below such a place do not count, and nobody writes any there.
func (i *identity) others(now *identity) (places []string) {
	if i == nil || now == nil {
		return nil
	}
	if i.User != now.User {
		return []string{""}
	}
	is := func(disks []queue.Disk, one queue.Disk) bool { return slices.Contains(disks, one) }
	for _, disks := range [2][2][]queue.Disk{{i.Disks, now.Disks}, {now.Disks, i.Disks}} {
		for _, disk := range disks[0] {
			if !is(disks[1], disk) {
				places = append(places, disk.Inside)
			}
		}
	}
	slices.Sort(places)
	if places = slices.Compact(places); len(places) > 0 && places[0] == "" {
		return places[:1]
	}
	return places
}

// side returns the root of a side.
func (j job) side(side compare.Side) wire.Location {
	if side == compare.B {
		return j.b
	}
	return j.a
}

const jobColumns = `n, id, name, mode, a_connection, a_path, b_connection, b_path, options, a_is, b_is, seen, paused, due_from, held, age, counted_at, created_at, runs_gone`

func scanJob(row scanner) (job, error) {
	var j job
	var mode, options, held string
	var aIs, bIs sql.NullString
	var dueFrom, countedAt sql.NullInt64
	var createdAt int64
	err := row.Scan(&j.n, &j.id, &j.name, &mode, &j.a.Connection, &j.a.Path, &j.b.Connection, &j.b.Path, &options, &aIs, &bIs, &j.seen, &j.paused, &dueFrom, &held, &j.age, &countedAt, &createdAt, &j.runsGone)
	if err != nil {
		return job{}, err
	}
	j.dueFrom, j.countedAt, j.createdAt = unpackMoment(dueFrom), unpackMoment(countedAt), time.UnixMilli(createdAt).UTC()
	err = damaged(unpack(options, &j.asked), unpackNull(aIs, &j.aIs), unpackNull(bIs, &j.bIs), unpack(held, &j.held))
	j.asked.Mode = wire.Mode(mode)
	return j, err
}

// insertJob gives the job its number and its id.
func insertJob(tx *sql.Tx, j *job) error {
	j.id = newID("j_")
	return tx.QueryRow(`INSERT INTO jobs (id, name, name_key, mode, a_connection, a_path, b_connection, b_path, options, a_is, b_is, seen, paused, due_from, held, age, counted_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`,
		j.id, j.name, names.Key(j.name, true), j.asked.Mode, j.a.Connection, j.a.Path, j.b.Connection, j.b.Path, pack(j.asked), packNull(j.aIs), packNull(j.bIs),
		j.seen, j.paused, packMoment(j.dueFrom), packList(j.held), j.age, packMoment(j.countedAt), j.createdAt.UnixMilli()).Scan(&j.n)
}

// run is a row of the table runs.
type run struct {
	n          int64
	id         string
	job        int64
	by         wire.RunBy
	stage      string
	starts     int
	paused     bool
	result     wire.RunResult
	reason     *wire.ErrorPayload
	jobAs      asked // the job as it was when the run began
	waitsSince *time.Time
	aIs, bIs   *identity          // at the look
	clocks     map[string]*clocks // by disk: "" for that of the roots, or the key of the path below which another one is
	numbers    numbers
	brakes     []answered
	notes      []string
	choices    int64
	touchedAt  time.Time // when somebody has last looked at the plan
	startedAt  time.Time
	endedAt    *time.Time
	givesUp    bool             // a person has said that nobody waits for an answer any more
	unanswered *wire.Unanswered // not in the row; see withParts
}

// clocks are those of one disk of a side against the other side, and of each side against its memory.
type clocks struct {
	Between compare.Clock `json:"between"`
	A       compare.Clock `json:"a"`
	B       compare.Clock `json:"b"`
}

// numbers are what clients see of a run, as they were last written down. The look writes the first ones with each folder, settling the others, and
// the work Steps.
type numbers struct {
	Look   wire.LookProgress `json:"look"`
	Groups []wire.GroupCount `json:"groups,omitempty"`
	Bytes  wire.ByteCounts   `json:"bytes"`
	Steps  wire.StepCounts   `json:"steps"`
	RoomA  *int64            `json:"room_a,omitempty"`
	RoomB  *int64            `json:"room_b,omitempty"`
	// NeedsYou is wire.Job.NeedsYou, from the end of the run on.
	NeedsYou int64 `json:"needs_you,omitempty"`
	// Empty: the original had no file at all, and nothing would have gone because of it, so no brake has said so.
	Empty bool `json:"empty,omitempty"`
	// Listed is how many files the lists alone have shown to be the same. Look.Equal has those too of which only settling, or their content, could say it.
	Listed *int64 `json:"listed,omitempty"`
	// FactsA and FactsB are from the beginning of the look. No client sees them.
	FactsA *queue.Facts `json:"facts_a,omitempty"`
	FactsB *queue.Facts `json:"facts_b,omitempty"`
}

// answered is a brake with what a person has said to it: "", accept or hold.
type answered struct {
	wire.Brake
	Answer string `json:"answer,omitempty"`
}

// The answers to a brake, see answered.
const (
	answerAccept = "accept"
	answerHold   = "hold"
)

// isUnseen reports whether a run is without a person: it decides nothing that somebody has to decide.
func (r run) isUnseen() bool { return r.by != wire.ByPerson && r.by != wire.ByUndo }

const runColumns = `n, id, job, started_by, stage, starts, paused, result, reason, job_as, waits_since, a_is, b_is, clocks, numbers, brakes, notes, choices, touched_at, started_at, ended_at, gives_up`

func scanRun(row scanner) (run, error) {
	var r run
	var jobAs, clocks, numbers, brakes, notes string
	var reason, aIs, bIs sql.NullString
	var waitsSince, endedAt sql.NullInt64
	var touchedAt, startedAt int64
	err := row.Scan(&r.n, &r.id, &r.job, &r.by, &r.stage, &r.starts, &r.paused, &r.result, &reason, &jobAs, &waitsSince, &aIs, &bIs, &clocks, &numbers, &brakes, &notes, &r.choices, &touchedAt, &startedAt, &endedAt, &r.givesUp)
	if err != nil {
		return run{}, err
	}
	r.waitsSince, r.endedAt = unpackMoment(waitsSince), unpackMoment(endedAt)
	r.touchedAt, r.startedAt = time.UnixMilli(touchedAt).UTC(), time.UnixMilli(startedAt).UTC()
	return r, damaged(unpackNull(reason, &r.reason), unpack(jobAs, &r.jobAs), unpackNull(aIs, &r.aIs), unpackNull(bIs, &r.bIs),
		unpack(clocks, &r.clocks), unpack(numbers, &r.numbers), unpack(brakes, &r.brakes), unpack(notes, &r.notes))
}

// insertRun writes down a run that has just begun, with a job as it is now.
func insertRun(tx *sql.Tx, j job, by wire.RunBy, now time.Time) (run, error) {
	return scanRun(tx.QueryRow(`INSERT INTO runs (id, job, started_by, stage, job_as, touched_at, started_at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING `+runColumns,
		newID("r_"), j.n, by, stageLooking, pack(j.asked), now.UnixMilli(), now.UnixMilli()))
}

// folder is a row of the table folders.
type folder struct {
	n, run, above int64 // above is 0 for the sides themselves
	depth         int
	path          string  // the key of its path, relative to the sides, as in the table memory
	aPath, bPath  *string // in the connection of the side, as that writes it; nil if it does not have the folder
	state         string
	starts        int
	why           string
	looked        compare.Inside // what only the look knows: that a rule leaves something out there
	inside        compare.Inside // all of it, also from the folders below; only settling writes it
	aPrint        *names.Print
	bPrint        *names.Print
	aTime, bTime  *compare.Moment
	filesA        int64
	filesB        int64
	alongA        int64 // files of a system that go with the folder, and that nobody compares
	alongB        int64
}

// at returns where the folder is at a side, and nil if that does not have it.
func (f folder) at(side compare.Side) *string {
	if side == compare.B {
		return f.bPath
	}
	return f.aPath
}

const folderColumns = `n, run, above, depth, path, a_path, b_path, state, starts, why, looked, inside, a_print, b_print, a_time, b_time, files_a, files_b, along_a, along_b`

func scanFolder(row scanner) (folder, error) {
	var f folder
	var looked, inside int64
	var aPrint, bPrint []byte
	var aTime, bTime sql.NullString
	err := row.Scan(&f.n, &f.run, &f.above, &f.depth, &f.path, &f.aPath, &f.bPath, &f.state, &f.starts, &f.why, &looked, &inside, &aPrint, &bPrint, &aTime, &bTime, &f.filesA, &f.filesB, &f.alongA, &f.alongB)
	if err != nil {
		return folder{}, err
	}
	f.looked, f.inside = unpackInside(looked), unpackInside(inside)
	var errs [5]error
	f.aPrint, errs[0] = unpackPrint(aPrint)
	f.bPrint, errs[1] = unpackPrint(bPrint)
	f.aTime, errs[2] = unpackTime(aTime)
	f.bTime, errs[3] = unpackTime(bTime)
	if f.above >= f.n { // it is written down after the one that it is in, so every way up has an end
		errs[4] = fmt.Errorf("the folder %d is in the folder %d", f.n, f.above)
	}
	return f, damaged(errs[:]...)
}

// aboveOf asks for the number of the folder around one. Without a row, the way up would never end, see scanFolder.
const aboveOf = "SELECT above FROM folders WHERE n = ? AND above < n"

// insertFolder returns the number of a new row.
func insertFolder(tx *sql.Tx, f folder) (n int64, err error) {
	err = tx.QueryRow(`INSERT INTO folders (run, above, depth, path, a_path, b_path, state, starts, why, looked, inside, a_print, b_print, a_time, b_time, files_a, files_b, along_a, along_b)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`,
		f.run, f.above, f.depth, f.path, f.aPath, f.bPath, f.state, f.starts, f.why, packInside(f.looked), packInside(f.inside), packPrint(f.aPrint), packPrint(f.bPrint), packTime(f.aTime), packTime(f.bTime), f.filesA, f.filesB, f.alongA, f.alongB).Scan(&n)
	return n, err
}

// entry is a row of the table entries.
type entry struct {
	n, run, folder int64
	key            string // compare.Pair.Key
	kind           wire.EntryKind
	a, b           compare.Found
	line           *compare.Line // what the memory had
	group          compare.Group
	step           compare.Step
	to             compare.Side
	other          int64 // of a move: the row of the old name, which has the step none
	whole          int64 // the row of the folder that takes this one along when it is deleted as a whole
	size           int64
	trace          string
	choices        []compare.Choice
	choice         compare.Choice
	state          string
	transfer       string // the id of the part
	result         *queue.Result
	isNoted        bool // the memory has it
}

// pair is what the rules decide about.
func (e entry) pair() compare.Pair { return compare.Pair{Key: e.key, Line: e.line, A: e.a, B: e.b} }

const entryColumns = `n, run, folder, key, kind, a, b, line, grp, step, side, other, whole, size, trace, choices, choice, state, transfer, result, noted`

func scanEntry(row scanner) (entry, error) {
	var e entry
	var a, b, line, result sql.NullString
	var trace []byte
	var choices string
	err := row.Scan(&e.n, &e.run, &e.folder, &e.key, &e.kind, &a, &b, &line, &e.group, &e.step, &e.to, &e.other, &e.whole, &e.size, &trace, &choices, &e.choice, &e.state, &e.transfer, &result, &e.isNoted)
	if err != nil {
		return entry{}, err
	}
	e.trace = string(trace)
	err = damaged(unpackNull(a, &e.a), unpackNull(b, &e.b), unpackNull(line, &e.line), unpack(choices, &e.choices), unpackNull(result, &e.result))
	if e.result != nil {
		e.result.Key = e.n
	}
	return e, err
}

const insertEntry = `INSERT INTO entries (run, folder, key, kind, a, b, line, grp, step, side, other, whole, size, trace, choices, choice, state, transfer, result, noted)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`

func (e entry) values() []any {
	var trace any
	if e.trace != "" {
		trace = []byte(e.trace)
	}
	return []any{e.run, e.folder, e.key, e.kind, packFound(e.a), packFound(e.b), packNull(e.line), e.group, e.step, e.to, e.other, e.whole, e.size, trace,
		packList(e.choices), e.choice, e.state, e.transfer, packNull(e.result), e.isNoted}
}

// readLines returns what the memory of a job has of one folder, by the keys of its rules. folder is the key of its path.
func readLines(tx *sql.Tx, job int64, folder string, key func(name string) string) (map[string]compare.Line, error) {
	var packed []byte
	err := tx.QueryRow("SELECT lines FROM memory WHERE job = ? AND folder = ?", job, folder).Scan(&packed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	all, err := unpackLines(packed)
	if err != nil {
		return nil, err
	}
	lines := make(map[string]compare.Line, len(all))
	for _, line := range all {
		lines[key(nameOf(line))] = line
	}
	return lines, nil
}

// writeLines writes them down again. A folder without a line has no row.
func writeLines(tx *sql.Tx, job int64, folder string, lines map[string]compare.Line) error {
	if len(lines) == 0 {
		_, err := tx.Exec("DELETE FROM memory WHERE job = ? AND folder = ?", job, folder)
		return err
	}
	all, files := make([]compare.Line, 0, len(lines)), 0
	for _, key := range slices.Sorted(maps.Keys(lines)) {
		all = append(all, lines[key])
		if lines[key].Kind == wire.File && !lines[key].Left {
			files++
		}
	}
	packed, err := packLines(all)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO memory (job, folder, files, lines) VALUES (?, ?, ?, ?)", job, folder, files, packed)
	return err
}

// nameOf is the name of a line from which its key is made. If only B had something, there is none of A.
func nameOf(line compare.Line) string {
	if len(line.NameA) == 0 {
		return string(line.NameB)
	}
	return string(line.NameA)
}

func packLines(all []compare.Line) ([]byte, error) {
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	err := errors.Join(json.NewEncoder(z).Encode(all), z.Close())
	return packed.Bytes(), err
}

func unpackLines(packed []byte) (all []compare.Line, err error) {
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err == nil {
		err = json.NewDecoder(z).Decode(&all)
	}
	return all, damaged(err)
}

// scanner is a sql.Row or sql.Rows.
type scanner interface{ Scan(dest ...any) error }

// list runs a query and reads all its rows.
func list[T any](tx *sql.Tx, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []T
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, row)
	}
	return all, rows.Err()
}

func newID(kind string) string { return kind + strings.ToLower(rand.Text()[:12]) }

// damaged marks errors about values that this package cannot have written. After one of them, the next engine begins with an empty database, so it is never
// for the error of a query: that can also be the end of a request that somebody has given up.
func damaged(errs ...error) error {
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", state.ErrDamaged, err)
	}
	return nil
}

// pack is for types that can always be encoded.
func pack(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// packNull writes a nil as NULL.
func packNull[T any](v *T) any {
	if v == nil {
		return nil
	}
	return pack(v)
}

// packList writes a nil as an empty list.
func packList[T any](all []T) string {
	if all == nil {
		return "[]"
	}
	return pack(all)
}

// packFound writes NULL for a side that has and had nothing.
func packFound(f compare.Found) any {
	if f.State == compare.None {
		return nil
	}
	return pack(f)
}

func unpack(text string, into any) error { return json.Unmarshal([]byte(text), into) }

func unpackNull(text sql.NullString, into any) error {
	if !text.Valid {
		return nil
	}
	return unpack(text.String, into)
}

func packMoment(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func unpackMoment(ms sql.NullInt64) *time.Time {
	if !ms.Valid {
		return nil
	}
	return new(time.UnixMilli(ms.Int64).UTC())
}

// packTime writes the time of a file. compare.Moment has every year and every nanosecond.
func packTime(t *compare.Moment) any {
	if t == nil {
		return nil
	}
	return pack(t)
}

func unpackTime(text sql.NullString) (t *compare.Moment, err error) { return t, unpackNull(text, &t) }

func packPrint(p *names.Print) any {
	if p == nil {
		return nil
	}
	return append(p.Names[:len(p.Names):len(p.Names)], p.Files[:]...)
}

func unpackPrint(b []byte) (*names.Print, error) {
	switch len(b) {
	case 0:
		return nil, nil
	case 2 * sha256.Size:
		return &names.Print{Names: [sha256.Size]byte(b), Files: [sha256.Size]byte(b[sha256.Size:])}, nil
	}
	return nil, errors.New("the fingerprint of a folder has another length")
}

// bits are those of a compare.Inside, in their order.
func bits(in *compare.Inside) []*bool {
	return []*bool{&in.StaysA, &in.StaysB, &in.ComesToA, &in.ComesToB, &in.HoldsA, &in.HoldsB}
}

func packInside(in compare.Inside) (n int64) {
	for i, bit := range bits(&in) {
		if *bit {
			n |= 1 << i
		}
	}
	return n
}

func unpackInside(n int64) (in compare.Inside) {
	for i, bit := range bits(&in) {
		*bit = n>>i&1 == 1
	}
	return in
}

// What more than one file asks of a row.

// scanOne is for a query with one column.
func scanOne[T any](row scanner) (one T, err error) {
	err = row.Scan(&one)
	return one, err
}

// isThere reports whether a query finds anything.
func isThere(tx *sql.Tx, query string, args ...any) (found bool, err error) {
	err = tx.QueryRow("SELECT EXISTS ("+query+")", args...).Scan(&found)
	return found, err
}

// each calls do for each row of a query about entries. There can be 300,000 in one folder, so they are not all in memory.
func each(tx *sql.Tx, do func(e entry) error, query string, args ...any) error {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return err
		}
		if err := do(e); err != nil {
			return err
		}
	}
	return rows.Err()
}

// eachRow calls do for every row of a query, without having all of them in memory.
func eachRow(ctx context.Context, tx *sql.Tx, do func(row scanner) error, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := do(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// lookSides are both sides, for whoever counts them.
var lookSides = [2]compare.Side{compare.A, compare.B}

func otherSide(side compare.Side) compare.Side {
	if side == compare.A {
		return compare.B
	}
	return compare.A
}

func (e *entry) on(side compare.Side) *compare.Found {
	if side == compare.B {
		return &e.b
	}
	return &e.a
}

func kindOf(f *compare.Found) wire.EntryKind {
	if f.Entry == nil {
		return ""
	}
	return f.Entry.Kind
}

func printOf(e *compare.Saved) compare.Print {
	return compare.Print{Size: e.Size, Time: e.Time, Stamp: e.Stamp}
}

// hasFolder reports whether one of the sides has a folder with this name.
func (e entry) hasFolder() bool {
	return e.kind == wire.Folder || slices.ContainsFunc([]*compare.Saved{e.a.Entry, e.b.Entry}, func(f *compare.Saved) bool { return f != nil && f.Kind == wire.Folder })
}

func (f folder) pathOf(j job) string {
	switch {
	case f.aPath != nil:
		return fromRoot(j.a.Path, *f.aPath)
	case f.bPath != nil:
		return fromRoot(j.b.Path, *f.bPath)
	}
	return f.path
}

// key makes the keys of a run whose look has begun.
func (r run) key() func(name string) string {
	a, b := r.numbers.FactsA, r.numbers.FactsB
	return compare.Key(a != nil && a.IgnoreCase || b != nil && b.IgnoreCase)
}

// otherSides returns the keys of the places at which one of the sides of a run is another one than the job knows, see identity.others.
func (j job) otherSides(r run) []string {
	places := append(j.aIs.others(r.aIs), j.bIs.others(r.bIs)...)
	for i, place := range places {
		places[i] = keyOfPath(r.key(), place)
	}
	return places
}
