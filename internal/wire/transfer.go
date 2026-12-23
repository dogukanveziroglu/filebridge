package wire

import "time"

// Location is a file or folder of a connection. The path is relative to the root of the
// connection, as in every other route.
type Location struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
}

// The answers to "the name exists already at the target". Nothing is ever replaced.
const (
	KeepBoth = "keep_both" // the default: the new file becomes "name (2).ext"
	Skip     = "skip"
)

// NewTransfer is the body of POST /v1/transfers. It copies files and whole folders into
// the folder Target, which must exist.
type NewTransfer struct {
	Sources    []Location `json:"sources"`
	Target     Location   `json:"target"`
	OnConflict string     `json:"on_conflict,omitempty"`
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

// Transfer is one copy job, as GET /v1/transfers/{id} and the event "transfer" show it.
type Transfer struct {
	ID         string        `json:"id"`
	Sources    []Location    `json:"sources"`
	Target     Location      `json:"target"`
	OnConflict string        `json:"on_conflict"`
	State      TransferState `json:"state"`
	Reason     *ErrorPayload `json:"reason"`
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

// FileCounts add up the items of a transfer.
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
	ItemDone       ItemState = "done"
	ItemSkipped    ItemState = "skipped"
	ItemFailed     ItemState = "failed"
	ItemCancelled  ItemState = "cancelled"
)

// TransferItem is one file, or one thing that cannot be copied, such as a symbolic link.
type TransferItem struct {
	ID     string    `json:"id"`
	Source Location  `json:"source"`
	Target Location  `json:"target"`
	State  ItemState `json:"state"`
	Size   *int64    `json:"size"`
	Bytes  int64     `json:"bytes"`
	// Verified says how the copy was proven: "hash:<type>" or "readback". It is empty until
	// the item is done.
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

// RemovedTransfer is the data of EventRemoved.
type RemovedTransfer struct {
	ID string `json:"id"`
}
