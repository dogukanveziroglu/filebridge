package wire

import (
	"encoding/json"
	"time"
)

// Mode says what a job does with the differences between its two sides, A and B. See docs/design/sync.md.
type Mode string

// The modes.
const (
	ModeCopy   Mode = "copy"   // what is new or changed in A goes to B; nothing is deleted
	ModeMirror Mode = "mirror" // B becomes like A
	ModeBoth   Mode = "both"   // changes go in both directions
	ModeMerge  Mode = "merge"  // as both, but nothing is deleted
)

// NewJob is the body of POST /v1/jobs and of POST /v1/jobs/check.
type NewJob struct {
	// Name is empty for a comparison that nobody has saved. It goes 7 days after its last run.
	Name string   `json:"name"`
	A    Location `json:"a"`
	B    Location `json:"b"`
	Mode Mode     `json:"mode"`
	// LeaveOut has one pattern in each line, see "What is left out" in the design.
	LeaveOut []string `json:"leave_out"`
	// WithSystemFiles compares also what each computer makes by itself.
	WithSystemFiles bool `json:"with_system_files"`
	// KeepBoth makes every run keep both versions in a conflict. Otherwise it leaves them alone.
	KeepBoth bool `json:"keep_both"`
	// MayDelete is a limit in place of the usual numbers, see "The brakes" in the design.
	MayDelete *int64    `json:"may_delete"`
	Schedule  *Schedule `json:"schedule"`
	// Keep is null if nothing of this job ever leaves the trash by itself. It is only for ModeCopy and ModeMirror.
	Keep *Keep `json:"keep"`
}

// JobChange is the body of PATCH /v1/jobs/{id}. What the body does not have stays as it is, and null takes it away.
type JobChange struct {
	Name            Patch[string]    `json:"name,omitzero"`
	Mode            Patch[Mode]      `json:"mode,omitzero"`
	LeaveOut        Patch[[]string]  `json:"leave_out,omitzero"`
	WithSystemFiles Patch[bool]      `json:"with_system_files,omitzero"`
	KeepBoth        Patch[bool]      `json:"keep_both,omitzero"`
	MayDelete       Patch[*int64]    `json:"may_delete,omitzero"`
	Schedule        Patch[*Schedule] `json:"schedule,omitzero"`
	Keep            Patch[*Keep]     `json:"keep,omitzero"`
}

// Patch is a field of the body of a PATCH. IsSet is true if the body has it, also as null.
type Patch[T any] struct {
	IsSet bool
	Value T
}

// Set returns a field that the body has.
func Set[T any](value T) Patch[T] { return Patch[T]{IsSet: true, Value: value} }

// IsZero is true for a field that the body does not have.
func (f Patch[T]) IsZero() bool { return !f.IsSet }

// MarshalJSON implements json.Marshaler.
func (f Patch[T]) MarshalJSON() ([]byte, error) { return json.Marshal(f.Value) }

// UnmarshalJSON implements json.Unmarshaler. A null is the empty value.
func (f *Patch[T]) UnmarshalJSON(b []byte) error {
	f.IsSet, f.Value = true, *new(T)
	return json.Unmarshal(b, &f.Value)
}

// Schedule has At or Every, or Changes, or Changes beside one of the two.
type Schedule struct {
	At      []string `json:"at,omitempty"`    // "03:00", in the time of this computer
	Days    []string `json:"days,omitempty"`  // only with At: "mon" to "sun"; none means every day
	Every   int      `json:"every,omitempty"` // minutes after the end of the last run, 5 to 10,080
	Changes bool     `json:"changes,omitempty"`
}

// Keep says how long old versions stay at least.
type Keep struct {
	Days     int `json:"days"`     // 1 to 3,650
	Versions int `json:"versions"` // the newest of each file that still exists stay for longer; 0 to 100
}

// Job is two folders and what happens with their differences.
type Job struct {
	ID string `json:"id"` // "j_" and 12 characters
	NewJob
	// NameA and NameB are what sentences call the two folders, such as "backup (NAS)". Of a connection, the sides have only the id.
	NameA string `json:"a_name"`
	NameB string `json:"b_name"`
	// Seen is false until somebody has begun a run of the job as it is now. Until then, no schedule runs it.
	Seen    bool       `json:"seen"`
	Paused  bool       `json:"paused"` // the schedule
	NextRun *time.Time `json:"next_run"`
	LastRun *Run       `json:"last_run"` // the newest, also if it is at work
	// LastComplete is the end of the last run that was done or needs_you.
	LastComplete *time.Time `json:"last_complete"`
	// Needs says why the job needs somebody: waits, stopped, not_seen, late, empty or entries, the first that is true; or "". empty: the original had no file at
	// all in the last run, although the target has some, so nothing was copied.
	Needs string `json:"needs"`
	// NeedsYou is the number of the last run that has ended, but for those that somebody has cancelled.
	NeedsYou  int64     `json:"needs_you"`
	CreatedAt time.Time `json:"created_at"`
}

// JobCheck is the answer to POST /v1/jobs/check. Warnings are sentences for people, in the order of their weight.
type JobCheck struct {
	A        SideFacts `json:"a"`
	B        SideFacts `json:"b"`
	Warnings []string  `json:"warnings"`
}

// SideFacts say what a run can rely on at a side. They come from the server or the backend, never from a name of a product.
type SideFacts struct {
	Writes   bool `json:"writes"`
	Replaces bool `json:"replaces"` // also if the old file has to go to the trash first, as in an object store
	Deletes  bool `json:"deletes"`  // to the trash
	Erases   bool `json:"erases"`   // old versions can go for good after some days
	Proves   bool `json:"proves"`   // its lists prove that something is gone
	// Sees says by what a changed file is known: "stamp", "time" or "size".
	Sees       string `json:"sees"`
	KeepsTimes bool   `json:"keeps_times"`
	IgnoreCase bool   `json:"ignore_case"`
	Folders    bool   `json:"folders"` // false for object stores, where empty folders are not compared
}

// RunState is what a run is doing.
type RunState string

// The states of a run.
const (
	RunLooking RunState = "looking"
	RunReady   RunState = "ready" // the plan waits for a person
	RunWorking RunState = "working"
	RunPaused  RunState = "paused"
	RunEnded   RunState = "ended"
)

// RunResult is how a run has ended.
type RunResult string

// The results of a run.
const (
	ResultDone      RunResult = "done"
	ResultNeedsYou  RunResult = "needs_you" // done, but some entries wait for a person
	ResultStopped   RunResult = "stopped"   // it did not come to its end, and Reason or Brakes say why; mostly it has changed nothing
	ResultCancelled RunResult = "cancelled"
)

// RunBy says what has begun a run.
type RunBy string

// All but the first and the last are runs without a person: they decide nothing that somebody has to decide.
const (
	ByPerson   RunBy = "person"
	BySchedule RunBy = "schedule"
	ByChange   RunBy = "change"
	ByScript   RunBy = "script"
	ByUndo     RunBy = "undo"
)

// Run is one look at both sides, one plan, and the work.
type Run struct {
	ID    string   `json:"id"` // "r_" and 12 characters
	Job   string   `json:"job"`
	By    RunBy    `json:"by"`
	Mode  Mode     `json:"mode"` // of the job when the run began: what the plan says is about this one, also if the job has another one by now
	State RunState `json:"state"`
	// Pausing: somebody has paused it, but a server has not answered yet what it was asked for before. Until then the state is still that of a run at work.
	Pausing bool      `json:"pausing,omitempty"`
	Result  RunResult `json:"result"` // "" until it has ended
	// Reason says what the run waits for, since WaitsSince, or why it was stopped.
	Reason     *ErrorPayload `json:"reason"`
	WaitsSince *time.Time    `json:"waits_since"`
	// Unanswered is not null if somebody has ended the run, or it was stopped, and the server of the target has not answered yet what it was asked for
	// before. The run waits for that, for as long as it takes. If the server never comes back, a person can say so, see CancelRun.
	Unanswered *Unanswered  `json:"unanswered"`
	Look       LookProgress `json:"look"`
	Groups     []GroupCount `json:"groups"` // only those that are not empty
	Brakes     []Brake      `json:"brakes"`
	Bytes      ByteCounts   `json:"bytes"` // to copy
	Steps      StepCounts   `json:"steps"`
	// RoomA and RoomB are how much is free at each side, null if nobody says it.
	RoomA *int64 `json:"room_a"`
	RoomB *int64 `json:"room_b"`
	// Seen stands for exactly this plan. StartRun has to send it.
	Seen      string     `json:"seen"`
	Notes     []string   `json:"notes"` // sentences about the whole run, such as a clock that is shifted
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// StepCounts count a folder that goes as a whole as one.
type StepCounts struct {
	Total  int64 `json:"total"`
	Done   int64 `json:"done"`
	Failed int64 `json:"failed"`
}

// LookProgress is how far the comparison is. There is no total before its end.
type LookProgress struct {
	Folders      int64      `json:"folders"`       // read at both sides
	FoldersKnown int64      `json:"folders_known"` // read or found so far
	Unread       int64      `json:"unread"`        // of Folders: nobody could read them, or not completely. From the plan on
	FilesA       int64      `json:"files_a"`
	FilesB       int64      `json:"files_b"`
	NewestA      *time.Time `json:"newest_a"` // the time of the newest file, so that people notice swapped sides
	NewestB      *time.Time `json:"newest_b"`
	Equal        int64      `json:"equal"`
	Now          string     `json:"now"`       // the folder that takes longest at the moment
	NowNames     int64      `json:"now_names"` // how many names of it have come so far, since NowSince
	NowSince     *time.Time `json:"now_since"`
	// LeftOut says for each pattern of the job how many files and folders it has left out, not counting what is in a folder.
	LeftOut []LeftOut `json:"left_out"`
}

// LeftOut is one line of NewJob.LeaveOut with the number of names that it has left out in a look.
type LeftOut struct {
	Pattern string `json:"pattern"`
	Names   int64  `json:"names"`
}

// Unanswered is what a server can still do for a run that has ended, or has done without an answer: how many files and folders it renames, deletes or
// replaces, and how many copies it makes. All of them are 0 if no file there can change any more. Then an unfinished copy can be left, for which nobody waits
// long.
type Unanswered struct {
	Servers      []string `json:"servers"` // the names of the connections that have not answered
	Renames      int64    `json:"renames"`
	Deletions    int64    `json:"deletions"`
	Replacements int64    `json:"replacements"`
	Copies       int64    `json:"copies"`
}

// CancelRun is the body of a request that ends a run. With GiveUp, a run that was cancelled already does not wait any more for the server that has not
// answered: see Run.Unanswered.
type CancelRun struct {
	GiveUp bool `json:"give_up"`
}

// GroupCount is how many entries of a plan have one group and change one side.
type GroupCount struct {
	Group  string `json:"group"` // as in RunEntry
	To     string `json:"to"`    // "a", "b" or ""
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
	Undone int64  `json:"undone"` // how many of them will not be done, because somebody, a brake or rule 6 has said so
	// Folders is how many of Files are folders into which nobody has looked, because they stay anyway. Nobody knows how many files they have, and
	// LookProgress does not count these either.
	Folders int64 `json:"folders"`
}

// Brake is a reason why a run, or a part of it, waits for a person. The screens and the commands make its sentence from these fields.
type Brake struct {
	Kind   string `json:"kind"`
	Side   string `json:"side"`   // "a" or "b": the one that the condition is about, and not always the one that would lose something
	Folder string `json:"folder"` // "" for the whole side
	Files  int64  `json:"files"`  // how many files it is about, and of how many; for no_room these are bytes, and with 0 for many_replaced only deletions wait
	Of     int64  `json:"of"`     // for other_side 0, or, if nobody can say whether it is another disk, how many files the last run knew there: none of them is as it was
	Held   bool   `json:"held"`   // it is from an earlier run, and its condition is not true any more
}

// The kinds of a Brake, see "The brakes" in docs/design/sync.md.
const (
	BrakeOtherSide     = "other_side"
	BrakeEmpty         = "empty"
	BrakeNoRoom        = "no_room"
	BrakeManyDeleted   = "many_deleted"
	BrakeManyReplaced  = "many_replaced"
	BrakeWentBack      = "went_back"
	BrakeEmptiedFolder = "emptied_folder"
)

// Runs is one page of GET /v1/runs?job=&cursor=, the newest first.
type Runs struct {
	Runs []Run   `json:"runs"`
	Next *string `json:"next"`
	// OlderGone says that some older runs are not kept any more. Those that are can be older still.
	OlderGone bool `json:"older_gone"`
}

// RunEntries is one page of GET /v1/runs/{id}/entries?group=&to=&folder=&state=&cursor=, by path.
type RunEntries struct {
	Entries []RunEntry `json:"entries"`
	Next    *string    `json:"next"`
}

// RunEntry is one name in a plan, and what became of it.
type RunEntry struct {
	ID   string    `json:"id"`
	Path string    `json:"path"` // relative to the sides
	Kind EntryKind `json:"kind"`
	// Group is new, changed, older, other_changed, kind, moved, gone, only_there, returns, conflict, unclear or left.
	Group string     `json:"group"`
	Step  string     `json:"step"` // copy, move, delete, both or none
	To    string     `json:"to"`   // the side that changes: "a", "b" or ""
	From  string     `json:"from"` // of a move, the old path
	A     *EntrySide `json:"a"`    // null if there is nothing
	B     *EntrySide `json:"b"`
	// Files and Bytes count what is in a folder that goes as a whole. Along are the files in it that a computer has made by itself, such as .DS_Store:
	// nobody compares them, and they go with it.
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
	Along int64 `json:"along"`
	// Choices is what POST /v1/runs/{id}/choose takes for it: do, leave, never, a, b, both, newer, same, read or ChoiceNothing. The first one is
	// what happens if nobody says anything. There are none if nobody can say anything.
	Choices []string `json:"choices"`
	// Choice is the one that counts now, never newer.
	Choice string `json:"choice"`
	State  string `json:"state"` // open, given, done, failed or left
	// Error says why the step has failed, or, in the group left and for a deletion that waits for another file, why nothing can happen.
	Error *ErrorPayload `json:"error"`
	Trash string        `json:"trash"` // the id of what this step has put there
}

// ChoiceNothing means that the entry stays as it is, and is asked about again in the next run.
const ChoiceNothing = "nothing"

// EntrySide is what one side has of an entry.
type EntrySide struct {
	Path  string     `json:"path"`
	Kind  EntryKind  `json:"kind"`
	Size  *int64     `json:"size"`
	MTime *time.Time `json:"mtime"`
}

// NewRun is the body of POST /v1/jobs/{id}/compare. With Unseen it is a run without a person: it does not wait for a start.
type NewRun struct {
	Unseen bool `json:"unseen"`
}

// AskAgain is the body of POST /v1/jobs/{id}/ask: the paths that somebody has once wanted to stay as they are, or none for all of them.
type AskAgain struct {
	Paths []string `json:"paths,omitempty"`
}

// Choose is the body of POST /v1/runs/{id}/choose, with either IDs or Group. To and Folder go only with Group.
type Choose struct {
	IDs    []string `json:"ids,omitempty"`
	Group  string   `json:"group,omitempty"`
	To     string   `json:"to,omitempty"`
	Folder string   `json:"folder,omitempty"` // only what is in it
	// Choice is one of RunEntry.Choices, or newer, which gives each entry a or b.
	Choice string `json:"choice"`
}

// StartRun is the body of POST /v1/runs/{id}/start.
type StartRun struct {
	// Seen is that of the Run. If the plan is another one by now, the error is "changed".
	Seen string `json:"seen"`
	// Accept and Hold are the kinds of the brakes, by the answer of the person. What is in Hold waits for another run.
	Accept []string `json:"accept,omitempty"`
	Hold   []string `json:"hold,omitempty"`
}

// The names of the events about jobs, see EventTransfer. The data of EventJob is a Job, and that of EventRun a Run.
const (
	EventJob        = "job"
	EventJobRemoved = "job_removed"
	EventRun        = "run"
)

// RemovedJob is the data of EventJobRemoved.
type RemovedJob struct {
	ID string `json:"id"`
}

// RunOrigin comes before the id of a run in Transfer.Origin. Such a transfer is a part of the run, and is only shown to whoever asks for the
// parts of that run. Nobody can pause, retry or remove it by itself.
const RunOrigin = "run:"
