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

// The operations. Only an erase deletes anything for good.
const (
	OperationCopy    Operation = "copy"    // the default
	OperationMove    Operation = "move"    // gives things another place in their connection, or another name
	OperationDelete  Operation = "delete"  // puts things into the trash
	OperationRestore Operation = "restore" // brings things back from the trash; made by the routes for that
	OperationErase   Operation = "erase"   // deletes for good what is in the trash; made by the route for that
	OperationVolume  Operation = "volume"  // what programs have done in a volume within an hour; made by the engine
)

// The answers to "the name exists already at the target". What is replaced goes to the trash beside it.
const (
	KeepBoth = "keep_both" // the default without a new name: the new file becomes "name (2).ext"
	Skip     = "skip"
	Fail     = "fail"    // the default with a new name, and only for a move: the error is "exists"
	Replace  = "replace" // only for a copy, and only a file by a file; folders are joined
	Update   = "update"  // the same, but only if the file at the source was changed later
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
	// Origin is that of the transfer. No client can say it.
	Origin string `json:"-"`
	// Unencrypted says that things go into an encrypted folder as they are, past the connection that would encrypt them.
	Unencrypted bool `json:"unencrypted,omitzero"`
	// SpeedLimit is that of the transfer.
	SpeedLimit int64 `json:"speed_limit,omitzero"`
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
	// Origin is "drop:" with the id of a drop if a page has handed the files over, "run:" with the id of a run if the transfer is a part of it,
	// and otherwise empty. The sources of a drop are in a folder of the engine, and go away.
	Origin string `json:"origin"`
	// Sources are what the user has chosen. For a restore and an erase, they are the places from
	// which the things were deleted. An erase and a drop can have very many, and show only the first ones;
	// Files.Total is how many files there are.
	Sources []Location `json:"sources"`
	// Target is null for a delete, a restore and an erase.
	Target     *Location `json:"target"`
	Name       string    `json:"name"`        // the new name of the only source, or ""
	OnConflict string    `json:"on_conflict"` // "" without a target
	// Folders are those in which something appears or disappears, each once. Who shows one of
	// them reads it again when the transfer has ended. A restore can also make them again, and then
	// they appear in the folders above. An erase has none.
	Folders []Location `json:"folders"`
	// InTrash is how many things of this transfer are in the trash and can be put back. A folder
	// counts as one.
	InTrash int64 `json:"in_trash"`
	// Erased is how many files and folders an erase has deleted since it has begun or gone on, with
	// all that was inside of the folders. It is 0 when nothing is being deleted.
	Erased int64         `json:"erased"`
	State  TransferState `json:"state"`
	Reason *ErrorPayload `json:"reason"`
	// Scanned is false while the folders are still being read, and Files and Bytes grow.
	Scanned bool       `json:"scanned"`
	Files   FileCounts `json:"files"`
	Bytes   ByteCounts `json:"bytes"`
	// Originals is null for everything but a move to another connection. There, Files and Bytes count only
	// the copy, and what was chosen goes to the trash when nothing is left to copy.
	Originals *Originals `json:"originals"`
	// Objects is null unless something gets another place in an object store right now.
	Objects *ObjectProgress `json:"objects"`
	// Volume is only there for OperationVolume. Nobody can pause, cancel or repeat such a transfer.
	Volume *VolumeWork `json:"volume,omitempty"`
	Speed  int64       `json:"speed"` // bytes per second, 0 when unknown
	ETA    *int64      `json:"eta"`   // seconds
	// SpeedLimit is the limit of this transfer alone, for each of the two ways in bytes per second. 0 is none.
	SpeedLimit int64    `json:"speed_limit"`
	Warnings   []string `json:"warnings"`
	// Notes are about what the user has chosen himself, such as the new name of something with KeepBoth. Nothing is wrong then.
	Notes      []string   `json:"notes"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// FileCounts add up the items of a transfer. A folder that is moved as a whole counts as one.
type FileCounts struct {
	Total   int64 `json:"total"`
	Done    int64 `json:"done"`
	Skipped int64 `json:"skipped"`
	Failed  int64 `json:"failed"`
	// Replaced are those of Done whose name an older file had, which is in the trash now.
	Replaced int64 `json:"replaced"`
	// Unchanged are files that an update has left alone, because the target has them already. No
	// other number and no list has them.
	Unchanged int64 `json:"unchanged"`
}

// ByteCounts are the sizes of the files, not the network traffic: reading a file back to
// verify it does not count twice.
type ByteCounts struct {
	Total int64 `json:"total"`
	Done  int64 `json:"done"`
}

// Originals are the things that were chosen for a move to another connection. A folder counts as one.
type Originals struct {
	Total int64 `json:"total"`
	// Done are those that went to the trash, with everything in them as it was copied.
	Done int64 `json:"done"`
	// Failed are those with an item of their own, which has no target. They have stayed where they were, or they are in the
	// trash with something new in them; then the item has the place there. What is neither done nor failed when the
	// transfer has ended has stayed, and the item of its copy says why.
	Failed int64 `json:"failed"`
	// Unclear are those of which nobody knows whether they have got to the trash. The list of the trash has them, so InTrash
	// counts them too: putting one back is what finds it out.
	Unclear int64 `json:"unclear"`
	Bytes   int64 `json:"bytes"` // of the files in those that are certainly still in the trash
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
	ItemMoving     ItemState = "moving"  // the server renames it: to its new place, to the trash or back
	ItemErasing    ItemState = "erasing" // it is being deleted for good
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
	Source Location   `json:"source"` // for a restore and an erase, the place in the trash as in TrashEntry
	Target *Location  `json:"target"` // null for a delete and an erase
	// Trashed is where a deleted thing is now. It is null when the thing is not in the trash, or
	// not any more.
	Trashed *Location `json:"trashed"`
	State   ItemState `json:"state"`
	Size    *int64    `json:"size"`
	Bytes   int64     `json:"bytes"`
	// ResumedAt says that a copy which was broken off goes on, or will go on, behind so many bytes, which the target has already. They are a part
	// of Bytes and not of the speed. It is null for a file that is sent from its start.
	ResumedAt *int64 `json:"resumed_at"`
	// Verified says how the copy was proven: "hash:<type>" or "readback". "moved" means that the
	// server has renamed it, so there was nothing to prove. "server" means that an object store has copied
	// everything itself, and each copy was proven there. It is empty until the item is done.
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
	// Path is where the thing was, and Place is where it is now, both in the same connection. With WayVersions, the two
	// are the same.
	Connection string     `json:"connection"`
	Path       string     `json:"path"`
	Place      string     `json:"place"`
	Way        Way        `json:"way"`  // how it was deleted
	Kind       *EntryKind `json:"kind"` // null if nobody knows
	Size       *int64     `json:"size"` // of a file, or of all files in a thing that was counted: the original of a move to another connection, or a folder of an object store
	DeletedAt  time.Time  `json:"deleted_at"`
	Transfer   string     `json:"transfer"` // the id of the transfer that has put it there, or ""
	// Until is when the rules of the bucket can delete it for good, or the first file of a folder. It is null if there is no
	// such rule, or, with UntilUnknown, if nobody may read them.
	Until        *time.Time `json:"until"`
	UntilUnknown bool       `json:"until_unknown"`
	// Objects is how many there are in a thing of an object store. It is null, like Size, if nobody knows how much of the
	// thing is there.
	Objects *int64 `json:"objects"`
	// Earlier are the versions from before that go with it if it is deleted for good.
	Earlier Versions `json:"earlier"`
	// Holds is how many other entries are inside of it. They go with it.
	Holds int64 `json:"holds"`
	// Replaced is true for the old version of a file whose name a copy has got. Otherwise somebody
	// has deleted the thing, or moved it to another connection.
	Replaced bool `json:"replaced"`
	// MovedTo is where its copy went, if it was moved to another connection.
	MovedTo *Location `json:"moved_to"`
	// Restoring is true while a transfer is on its way that brings it back, and Erasing while one is
	// that deletes it for good, by itself or with a folder around it.
	Restoring bool `json:"restoring"`
	Erasing   bool `json:"erasing"`
	// Incomplete is true for a folder of which a part can be gone, because an erase has begun with it
	// and not come to its end, and for everything inside of it. It cannot be put back any more, only
	// deleted for good. With WayVersions, that can be a file too, and what is left of it can still be put back.
	// Nobody knows how much that is, so Size and Objects are null, and Earlier is empty.
	Incomplete bool `json:"incomplete"`
	// Unclear is true if nobody knows whether it has got here, and whether all of it has.
	Unclear bool `json:"unclear"`
	// Unproven is true for the original of a move to another connection that was not found here as it was copied, or
	// that was changed since. It is also true for everything around such a thing that was taken off this list.
	// Something in it can be nowhere else, and Problem says why. An erase of everything leaves it. Somebody has to look
	// at it and to choose it by itself.
	Unproven bool `json:"unproven"`
	// Problem is why the last try to put it back or to delete it for good has failed. If there is a Mark, it says what that is
	// about too, also after other tries.
	Problem *ErrorPayload `json:"problem"`
	// Mark stands for what an erase has found if something else is at its place, with the code "changed". It stays until the entry
	// is gone. Only if an erase finds something else once more it is another one, also if the Problem is the same. Otherwise it is
	// empty.
	Mark string `json:"mark"`
}

// Trash is one page of GET /v1/trash?connection=&before=&replaced=&transfer=&cursor=, the newest first.
// The first four are those of TrashFilter.
type Trash struct {
	Entries []TrashEntry `json:"entries"`
	Next    *string      `json:"next"`
	// Totals are about all entries that match, and not only about this page. Pages after the first
	// have none.
	Totals *TrashTotals `json:"totals"`
}

// TrashTotals say what an erase of all entries that match would take.
type TrashTotals struct {
	// Things also counts those that are inside of others that match. The transfer has no items for them.
	Things   int64 `json:"things"`
	Replaced int64 `json:"replaced"` // how many of them are old versions
	Bytes    int64 `json:"bytes"`    // of the files
	// Unsized is how many of them have no known size, such as all folders.
	Unsized int64 `json:"unsized"`
	// Left are those that would stay, because another transfer works with them or nobody knows
	// whether all of them is there. The other numbers do not count them.
	Left int64 `json:"left"`
	// Holds is how many entries do not match and are inside of one that does. They go with it.
	Holds int64 `json:"holds"`
	// Earlier are the earlier versions of files that go with them, in buckets that keep versions.
	Earlier Versions `json:"earlier"`
	// Seen stands for exactly these entries. An erase of all of them has to send it.
	Seen string `json:"seen"`
}

// RestoreTrash is the body of POST /v1/trash/restore.
type RestoreTrash struct {
	IDs []string `json:"ids"`
}

// EraseTrash is the body of POST /v1/trash/erase, with either IDs or All.
type EraseTrash struct {
	IDs []string `json:"ids,omitempty"`
	// Holds is what the user has seen of these, by id: how many other entries go along with each, see
	// TrashEntry.Holds. If one has more by now, the error is "changed" and nothing happens. Without it, nobody has
	// looked.
	Holds map[string]int64 `json:"holds,omitzero"`
	// Marks is what the user has read of these and of everything that goes along, by id: each TrashEntry.Mark that is not
	// empty. If one has another one by now, the error is "changed" and nothing happens. Without it, nobody has read
	// anything.
	Marks map[string]string `json:"marks,omitzero"`
	All   *AllTrash         `json:"all,omitempty"`
}

// TrashFilter chooses entries of the trash.
type TrashFilter struct {
	// Connection is null for the entries of all connections. An empty one is sent as it is, and
	// refused: it is the variable of a script that was not set, and must not mean all of them.
	Connection *string    `json:"connection,omitzero"`
	Before     *time.Time `json:"before,omitzero"`   // only what was deleted before
	Replaced   *bool      `json:"replaced,omitzero"` // true: only old versions; false: only what was deleted
	// Transfer is the id of the transfer that has put them there. An empty one is refused, as for Connection.
	Transfer *string `json:"transfer,omitzero"`
	// Run is the id of the run that has put them there, in the same way.
	Run *string `json:"run,omitzero"`
}

// AllTrash is everything in the trash that matches, as GET /v1/trash shows it with the same filter.
type AllTrash struct {
	TrashFilter
	// Seen is that of the totals which the user has seen. If something would go that they have not counted,
	// the error is "changed" and nothing happens.
	Seen string `json:"seen"`
}

// ForgetTrash is the body of POST /v1/trash/forget, with either IDs or Missing. It takes entries off
// the list and touches no file. All of them must have a problem.
type ForgetTrash struct {
	IDs []string `json:"ids,omitempty"`
	// Missing stands for all entries that were not found at their places in the trash, of one
	// connection if that is set.
	Missing    bool    `json:"missing,omitempty"`
	Connection *string `json:"connection,omitzero"`
}

// ForgottenTrash is the answer to POST /v1/trash/forget. Afterwards, nothing says any more where these things
// were.
type ForgottenTrash struct {
	Removed int          `json:"removed"`
	Entries []TrashEntry `json:"entries"`
}

// NewFolder is the body of POST /v1/connections/{id}/folders. With Parents, the folders above are
// made as well, and it is no error if the folder exists.
type NewFolder struct {
	Path    string `json:"path"`
	Parents bool   `json:"parents,omitempty"`
}

// NewFile is the body of POST /v1/connections/{id}/files. The file is empty.
type NewFile struct {
	Path string `json:"path"`
}

// RemovedTransfer is the data of EventRemoved.
type RemovedTransfer struct {
	ID string `json:"id"`
}
