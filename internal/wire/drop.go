package wire

import "time"

// DropOrigin comes before the id of a drop in Transfer.Origin.
const DropOrigin = "drop:"

// NewDrop is the body of POST /v1/drops. A page gets the content of what somebody drops on it, and never its place. So it hands
// the files over to the engine, which keeps them until the queue has copied them.
type NewDrop struct {
	Target     Location `json:"target"`               // the folder that they go into
	TargetHas  string   `json:"target_has,omitempty"` // this one and the next are those of NewTransfer
	OnConflict string   `json:"on_conflict,omitempty"`
	Files      int      `json:"files"` // how many there are, without the folders
	Bytes      int64    `json:"bytes"` // the size of all of them together
}

// Drop is a folder of the engine for the files that a page hands over. The engine forgets it after ten minutes without a piece.
type Drop struct {
	ID string `json:"id"`
}

// DropPiece is the query of PUT /v1/drops/{id}/content, whose body is the piece itself. The pieces of a file come one after the other.
type DropPiece struct {
	N     int       `json:"n"`    // the number of the file, from 1 to the number of files. Two files can have the same name, and then the second one is refused
	Path  string    `json:"path"` // in the drop
	From  int64     `json:"from"` // where the piece begins. One that comes twice is written twice
	Size  int64     `json:"size"` // of the whole file
	MTime time.Time `json:"mtime"`
}

// DropFolder is the body of POST /v1/drops/{id}/folders. It is for folders without files; the others come with what is in them.
type DropFolder struct {
	Path string `json:"path"`
}

// SendDrop is the body of POST /v1/drops/{id}/send. Files is how many the page has handed over to their ends. What it has given up
// halfway is not copied.
type SendDrop struct {
	Files int `json:"files"`
}
