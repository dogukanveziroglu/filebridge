package wire

import "time"

// Location is a file or folder of a connection. The path is relative to the root of the
// connection, as in every other route.
type Location struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
}

// Operation is what a transfer does with its sources.
type Operation string

// The operations. None of them deletes anything for good.
const (
	OperationCopy    Operation = "copy"    // the default
	OperationMove    Operation = "move"    // gives things another place in their connection, or another name
	OperationDelete  Operation = "delete"  // puts things into the trash
	OperationRestore Operation = "restore" // brings things back from the trash; made by the routes for that
)

// The answers to "the name exists already at the target". Nothing is ever replaced.
const (
	KeepBoth = "keep_both" // the default without a new name: the new file becomes "name (2).ext"
	Skip     = "skip"
	Fail     = "fail" // the default with a new name, and only for a move: the error is "exists"
)

// Source is something that the user has chosen. Kind, Size and MTime are what the client has shown
// of it. They are optional. A transfer can wait for hours before it begins, and if something else
// has the name by then, a move or a delete leaves it alone, with the error "changed".
type Source struct {
	Location
	Kind  EntryKind  `json:"kind,omitempty"`
	Size  *int64     `json:"size,omitempty"`
	MTime *time.Time `json:"mtime,omitempty"`
}

// Sources are things of which nobody has seen more than the path.
func Sources(all ...Location) []Source {
	sources := make([]Source, len(all))
	for i, at := range all {
		sources[i].Location = at
	}
	return sources
}

// NewTransfer is the body of POST /v1/transfers.
type NewTransfer struct {
	Operation Operation `json:"operation,omitempty"`
	Sources   []Source  `json:"sources"`
	// Target is the folder that the sources go into. It must exist. Only a delete has none.
	Target *Location `json:"target,omitempty"`
	// TargetHas is the name of something that the client has seen in the target folder. If it is
	// not there when the transfer begins, this may be the empty folder below a disk that is not
	// mounted, and the transfer waits.
	TargetHas string `json:"target_has,omitempty"`
	// Name is the new name of the only source. To rename something, move it into the folder that
	// it is in.
	Name       string `json:"name,omitempty"`
	OnConflict string `json:"on_conflict,omitempty"` // not for a delete
}

// TransferState is what a transfer as a whole is doing.
type TransferState string

// The transfer states. A transfer is finished when no item has a next step; whether every
// item arrived is in Files.
const (
	TransferActive    TransferState = "active"
	TransferWaiting   TransferState = "waiting" // Reason says for what; it goes on by itself or after the user has acted
	TransferPaused    TransferState = "paused"
	TransferFinished  TransferState = "finished"
	TransferCancelled TransferState = "cancelled"
)

// Transfer is one job, as GET /v1/transfers/{id} and the event "transfer" show it.
type Transfer struct {
	ID        string    `json:"id"`
	Operation Operation `json:"operation"`
	// Sources are what the user has chosen. For a restore, they are the places from which the things
	// were deleted.
	Sources []Location `json:"sources"`
	// Target is null for a delete and a restore.
	Target     *Location `json:"target"`
	Name       string    `json:"name"`        // the new name of the only source, or ""
	OnConflict string    `json:"on_conflict"` // "" for a delete and a restore
	// Folders are those in which something appears or disappears, each once. Who shows one of
	// them reads it again when the transfer has ended. A restore can also make them again, and then
	// they appear in the folders above.
	Folders []Location `json:"folders"`
	// InTrash is how many things of this transfer are in the trash and can be put back. A folder
	// counts as one.
	InTrash int64         `json:"in_trash"`
	State   TransferState `json:"state"`
	Reason  *ErrorPayload `json:"reason"`
	// Scanned is false while the folders are still being read, and Files and Bytes grow.
	Scanned    bool       `json:"scanned"`
	Files      FileCounts `json:"files"`
	Bytes      ByteCounts `json:"bytes"`
	Speed      int64      `json:"speed"` // bytes per second, 0 when unknown
	ETA        *int64     `json:"eta"`   // seconds
	Warnings   []string   `json:"warnings"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// FileCounts add up the items of a transfer. A folder that is moved as a whole counts as one.
type FileCounts struct {
	Total   int64 `json:"total"`
	Done    int64 `json:"done"`
	Skipped int64 `json:"skipped"`
	Failed  int64 `json:"failed"`
}

// ByteCounts are the sizes of the files, not the network traffic: reading a file back to
// verify it does not count twice.
type ByteCounts struct {
	Total int64 `json:"total"`
	Done  int64 `json:"done"`
}

// ClearedTransfers is the answer to POST /v1/transfers/clear.
type ClearedTransfers struct {
	Removed int `json:"removed"`
}

// ItemState is the step a single file has reached.
type ItemState string

// The item states.
const (
	ItemQueued     ItemState = "queued"
	ItemCopying    ItemState = "copying"
	ItemVerifying  ItemState = "verifying"
	ItemCommitting ItemState = "committing"
	ItemMoving     ItemState = "moving" // the server renames it: to its new place, to the trash or back
	ItemDone       ItemState = "done"
	ItemSkipped    ItemState = "skipped"
	ItemFailed     ItemState = "failed"
	ItemCancelled  ItemState = "cancelled"
)

// TransferItem is one file, or one thing that is moved as a whole or cannot be copied, such as a
// symbolic link.
type TransferItem struct {
	ID     string     `json:"id"`
	Kind   *EntryKind `json:"kind"`   // null as long as nobody has looked
	Source Location   `json:"source"` // for a restore, the place in the trash
	Target *Location  `json:"target"` // null for a delete
	// Trashed is where a deleted thing is now. It is null when the thing is not in the trash, or
	// not any more.
	Trashed *Location `json:"trashed"`
	State   ItemState `json:"state"`
	Size    *int64    `json:"size"`
	Bytes   int64     `json:"bytes"`
	// Verified says how the copy was proven: "hash:<type>" or "readback". "moved" means that the
	// server has renamed it, so there was nothing to prove. It is empty until the item is done.
	Verified string        `json:"verified"`
	Error    *ErrorPayload `json:"error"`
	// Attempts counts those that have failed. Waiting for a server is none.
	Attempts int `json:"attempts"`
}

// TransferItems is one page of GET /v1/transfers/{id}/items?state=&cursor=.
type TransferItems struct {
	Items []TransferItem `json:"items"`
	Next  *string        `json:"next"`
}

// The names of the server-sent events of GET /v1/events. The data of EventTransfer is a
// Transfer, that of EventRemoved an object with the id of the transfer, that of EventResync
// is empty. Events are hints; the GET routes are the truth.
const (
	EventTransfer = "transfer"
	EventRemoved  = "transfer_removed"
	EventResync   = "resync"
)

// TrashEntry is one thing in the trash, as GET /v1/trash shows it. It stays in this list when its
// transfer is removed.
type TrashEntry struct {
	ID string `json:"id"`
	// Path is where the thing was, and Place is where it is now, both in the same connection.
	Connection string     `json:"connection"`
	Path       string     `json:"path"`
	Place      string     `json:"place"`
	Kind       *EntryKind `json:"kind"` // null if nobody knows
	Size       *int64     `json:"size"` // only of a file
	DeletedAt  time.Time  `json:"deleted_at"`
	Transfer   string     `json:"transfer"` // the id of the transfer that has put it there, or ""
	// Restoring is true while a transfer is on its way that brings it back.
	Restoring bool `json:"restoring"`
}

// Trash is one page of GET /v1/trash?connection=&cursor=, the newest first.
type Trash struct {
	Entries []TrashEntry `json:"entries"`
	Next    *string      `json:"next"`
}

// RestoreTrash is the body of POST /v1/trash/restore.
type RestoreTrash struct {
	IDs []string `json:"ids"`
}

// NewFolder is the body of POST /v1/connections/{id}/folders. With Parents, the folders above are
// made as well, and it is no error if the folder exists.
type NewFolder struct {
	Path    string `json:"path"`
	Parents bool   `json:"parents,omitempty"`
}

// RemovedTransfer is the data of EventRemoved.
type RemovedTransfer struct {
	ID string `json:"id"`
}
