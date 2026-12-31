package wire

import "time"

// What a file is, and what is in it. See docs/design/browser.md, section 3, "Details and preview".

// Seen is the version of a file that a client has shown. Without a size, the file of now is meant.
type Seen struct {
	Size  *int64
	MTime *time.Time
}

// The kinds of a preview.
const (
	PreviewPicture = "picture"
	PreviewText    = "text"
	PreviewNothing = "nothing"
)

// Preview is the first line of the answer to GET /v1/connections/{id}/preview, and Bytes bytes come after it. The line makes sure that no browser
// takes the answer itself for a picture, a page or a script, whatever is in the file.
type Preview struct {
	Kind string `json:"kind"`
	// Format is png, jpeg, gif or webp for a picture, UTF-8 or UTF-16 for a text, and for nothing what people call such a file, or "". A text is sent in
	// UTF-8 in any case.
	Format string `json:"format"`
	Width  int64  `json:"width"` // of the picture in the file, or 0
	Height int64  `json:"height"`
	Moves  bool   `json:"moves"` // the file has more than one picture
	// Size and MTime are those of the file that was read.
	Size  *int64     `json:"size"`
	MTime *time.Time `json:"mtime"`
	Whole bool       `json:"whole"` // false: the text goes on in the file
	Bytes int64      `json:"bytes"`
	// Refused is why there is nothing to see, or null.
	Refused *ErrorPayload `json:"refused"`
}

// Content is the first line of the answer to GET /v1/connections/{id}/content, and the bytes From to To of the file come after it. Only programs
// get that: a page gets what a preview shows.
type Content struct {
	Size  int64      `json:"size"` // of the whole file
	MTime *time.Time `json:"mtime"`
	From  int64      `json:"from"`
	To    int64      `json:"to"` // the first byte that is not there
}

// Info answers GET /v1/connections/{id}/info?path=. What nobody knows is empty or null, and nobody guesses.
type Info struct {
	Entry
	Shown   string     `json:"shown"`    // the whole path as the server knows it, or with the names of an encrypted folder
	LeadsTo string     `json:"leads_to"` // of a link, also where a list shows what it leads to
	Mode    string     `json:"mode"`     // such as "rw-r--r--"
	Owner   string     `json:"owner"`    // a name, or a number if there is no more
	Group   string     `json:"group"`
	Created *time.Time `json:"created"`
	Read    *time.Time `json:"read"`
	Type    string     `json:"type"` // what the service says that it is. Nobody has looked into the file for that
	// Hashes are those that the service knows without reading the file, by their usual names. More is what else it says, by its own words.
	Hashes map[string]string `json:"hashes"`
	More   map[string]string `json:"more"`
	// Encrypted says that all of this is about a file that the server has only in an encrypted form.
	Encrypted bool `json:"encrypted"`
}

// Checksum answers GET /v1/connections/{id}/checksum?path=. The whole file is read for it.
type Checksum struct {
	SHA256 string `json:"sha256"`
}
