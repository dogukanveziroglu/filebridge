package wire

import "time"

// NewWalk is the body of POST /v1/walks. Either Find or Count is set.
type NewWalk struct {
	At []Location `json:"at"` // each with everything below it
	// Find looks for names. Count adds up what is there, and At can then be files too.
	Find  *Find `json:"find,omitempty"`
	Count bool  `json:"count,omitempty"`
}

// Find says which files and folders somebody looks for. Everything that is set has to fit. Only files have a size.
type Find struct {
	// Name fits every name that has it somewhere in it, or with * or ? every one that it describes as a whole. Case and accents do not matter.
	Name    string     `json:"name,omitempty"`
	Kind    EntryKind  `json:"kind,omitempty"`   // file, folder or "" for all
	Hidden  bool       `json:"hidden,omitempty"` // also names with a dot in front, and what is in such folders
	Larger  *int64     `json:"larger,omitempty"` // than so many bytes
	Smaller *int64     `json:"smaller,omitempty"`
	After   *time.Time `json:"after,omitempty"` // changed at this time or later, or for an object store, stored there
	Before  *time.Time `json:"before,omitempty"`
}

// WalkState is what a walk does at the moment.
type WalkState string

// The states of a walk.
const (
	WalkWorking WalkState = "working" // also as long as it waits for a client that does not fetch what was found
	WalkWaiting WalkState = "waiting" // Reason says for what
	WalkAsks    WalkState = "asks"    // whether it may send still more requests to a service that can charge for them
	WalkDone    WalkState = "done"
	WalkStopped WalkState = "stopped" // Reason has ended it before it was done
)

// Walk is a way through all folders below some places. The engine forgets it when nobody has asked for it for five minutes.
type Walk struct {
	ID     string        `json:"id"`
	State  WalkState     `json:"state"`
	Reason *ErrorPayload `json:"reason"` // for waiting and stopped
	// What was read so far. Folders are those below the places where the walk has begun.
	Folders  int64 `json:"folders"`
	Files    int64 `json:"files"`
	Bytes    int64 `json:"bytes"`
	Requests int64 `json:"requests"` // about how many went to object stores
	Unsized  int64 `json:"unsized"`  // files of which nobody knows the size
	Unknown  int64 `json:"unknown"`  // files and folders of which nobody knows whether they fit, because the server shows no size or time
	Unread   int64 `json:"unread"`   // folders that were not read, or not wholly
	// Problems are the first 100 of the unread folders.
	Problems []Problem `json:"problems"`
	// IsProven is false if a server never says whether a list is whole.
	IsProven bool  `json:"is_proven"`
	Hits     []Hit `json:"hits"`
	// Next gets what comes after these hits, also if nothing was found yet. Without it, nothing more will come.
	Next *string `json:"next"`
}

// Hit is something that a walk has found.
type Hit struct {
	Entry
	Connection string `json:"connection"`
}

// Problem is why a folder was not read, or not wholly.
type Problem struct {
	Location
	Error ErrorPayload `json:"error"`
}
