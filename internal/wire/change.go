package wire

import "time"

// SpoolID is the connection to the files that programs have written in volumes. Only the engine can use it: the store does not
// know it, so every route says not_found.
const SpoolID = "spool"

// Change is a file that a program has written in a volume and that is not at the server yet. See docs/design/volumes.md, section 11.
type Change struct {
	ID         string      `json:"id"`     // "w_" and 12 characters
	Volume     string      `json:"volume"` // the id of the one through which it was begun
	Connection string      `json:"connection"`
	Path       string      `json:"path"` // its place, or where it was
	State      ChangeState `json:"state"`
	// Version says which content this is. Whoever gives the change up names it, so nobody gives up what was saved since. 0: no program has
	// closed the file yet.
	Version int64 `json:"version"`
	Size    int64 `json:"size"`
	IsNew   bool  `json:"is_new"` // nothing was at its place at the server
	// IsWritten says that a program is writing the next version, or has not closed it.
	IsWritten bool          `json:"is_written"`
	Since     time.Time     `json:"since"`     // when the first version came that was not sent, or when the one began that is being written
	ClosedAt  *time.Time    `json:"closed_at"` // when a program has last closed the content; null if something was written since
	Transfer  string        `json:"transfer"`  // the one that sends or has deleted it, or ""
	Reason    *ErrorPayload `json:"reason"`    // why it was not sent, or what it waits for
	// Edit is the id of the edit that has saved it, or "". Then everything about it is decided there, and no route of a change does anything with it.
	Edit string `json:"edit,omitempty"`
	// IsPrivate says that not everybody may read the file. Only the engine itself needs that.
	IsPrivate bool `json:"-"`
}

// ChangeState is how far a change has come.
type ChangeState string

// The states of a change. The last four are not sent by themselves.
const (
	ChangeOpen     ChangeState = "open"     // a program has it open, and nothing whole waits
	ChangeSettling ChangeState = "settling" // whole for a moment; most programs save in several steps
	ChangeQueued   ChangeState = "queued"
	// ChangeSending is ChangeQueued while a step of the queue works with it. It is looked up and never stored.
	ChangeSending     ChangeState = "sending"
	ChangeFailed      ChangeState = "failed"      // the server has refused it
	ChangeIncomplete  ChangeState = "incomplete"  // a write has failed on this computer
	ChangeInterrupted ChangeState = "interrupted" // the engine has ended while a program was writing, or the program was killed
	ChangeDeleted     ChangeState = "deleted"     // by a program, before it was sent; it can be put back
	ChangeKept        ChangeState = "kept"        // its name stays on this computer, such as the lock file of an office program
)

// IsUnsent reports whether a file still has to get to its server. What was deleted and what stays on this computer has not.
func (s ChangeState) IsUnsent() bool { return s != ChangeDeleted && s != ChangeKept }

// RetryChange is the body of POST /v1/changes/{id}/retry. Path is another place in the same connection, or empty. Force says that the
// folder at the server is the right one, although nothing in it is known.
type RetryChange struct {
	Path  string `json:"path"`
	Force bool   `json:"force"`
}

// RemovedChange is the data of EventChangeRemoved: it was sent or given up.
type RemovedChange struct {
	ID string `json:"id"`
}

// VolumeWork says what a transfer with OperationVolume has done for the programs in a volume.
type VolumeWork struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Sent      int64  `json:"sent"`
	Deleted   int64  `json:"deleted"`
	Moved     int64  `json:"moved"`
	Conflicts int64  `json:"conflicts"` // those of Sent that got another name, because somebody else has changed the file
}

// The names of the events about changes, see EventTransfer. The data of EventChange is a Change.
const (
	EventChange        = "change"
	EventChangeRemoved = "change_removed"
)
