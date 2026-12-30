package store

import (
	"reflect"
	"slices"
)

// Details is what a person has chosen for a connection, beside its options. An engine that does not know one of them would drop it with
// its next save, so a file with a new one needs a new version, see Memory.version.
type Details struct {
	Note   string   `json:"note,omitzero"`
	Groups []string `json:"groups,omitzero"`
	Start  string   `json:"start,omitzero"` // a folder, relative to the root
	// DownloadTo is a folder of this computer: a slash, and its path as the built-in connection has it.
	DownloadTo string `json:"download_to,omitzero"`
}

// NoteOption is what every provider of rclone has for the note. Here it is no option, because a note can change at any time.
const NoteOption = "description"

// isEmpty reports whether nobody has chosen anything.
func (d Details) isEmpty() bool { return reflect.ValueOf(d).IsZero() }

func copyDetails(d Details) Details {
	if d.Groups = slices.Clone(d.Groups); len(d.Groups) == 0 {
		d.Groups = nil // or the file would say that there are some
	}
	return d
}
