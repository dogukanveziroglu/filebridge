// Package found is what the readers of other programs' settings have in common. Everything after them does not know the
// format any more, so more programs can be added without a change there.
package found

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Connection is one connection as another program has it.
type Connection struct {
	Key    string   // unique in the file
	Name   string   // for people
	Folder []string // where the program shows it, from the outermost one; most programs have none
	// Type is rclone's name of the provider, or "" if there is none. Then Notes say why. A file can have an old name of a
	// provider, or one that does not exist: a reader does not know the providers.
	Type string
	Root string
	// Options are as they stand in the file, without empty ones. Hidden are passwords in rclone's obscured form, if a reader
	// can tell them from the rest. The reader of rclone's own settings cannot: there, passwords are among the Options and
	// obscured, and the provider's description of an option says whether it is one.
	Options map[string]string
	Hidden  map[string]string
	// KeyFiles are the private keys that the program tries for a server with SSH, in its order, and Certificates the ones that
	// it has for some of them. The rules after the reader choose, because only they look into files.
	KeyFiles, Certificates []string
	// AsksAgent is true if the program also tries the other keys of an SSH agent.
	AsksAgent bool
	// HostKey is a server key that the program has pinned, as "type base64", or "".
	HostKey string
	// KnownAs is the name by which the program knows the key of the server, or "" for its address. It has no port.
	KnownAs string
	// OwnList is true if the program does not look for the key of the server in the usual lists of ssh, or can refuse one that
	// stands there.
	OwnList bool
	// LeadsTo are the keys of other connections in the file, or the names in it, on which this one is built.
	LeadsTo []string
	// BuiltOn are the folders on which it is built, in their order. There is none if a note says why that is not possible.
	BuiltOn []Folder
	// Through is the key of the connection over which the program reaches the server, or "" if it goes there directly.
	Through string
	Notes   []Note
}

// Folder is a folder on which a connection is built.
type Folder struct {
	Key  string // of the connection that has it, or "" for this computer
	Path string // as it stands in the file, for this computer from the root of its disk
	Name string // under which the program shows it, if it shows several side by side
}

// Note says what a reader had to leave out, or what is different, and why.
type Note struct {
	Code    string // see the constants
	Field   string // the option, or ""
	Message string // for people; it never repeats a value of the file that can be a secret
	// Blocks is true if the connection would not be the same without it, so it cannot be taken over.
	Blocks bool
}

// Readable reports whether a text can be shown to people and sent as JSON. A control character could make a terminal do
// something.
func Readable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// The codes of the readers. The rules after them add more.
const (
	Unknown     = "unknown_type"     // no such provider
	BadName     = "bad_name"         // a name that the program itself cannot use
	BadValue    = "bad_value"        // a value that cannot be read
	BuiltOn     = "built_on"         // it leads to another connection
	Inherited   = "inherited"        // some of its options stand at another connection in the file
	Jump        = "jump"             // it is reached through another server or a program
	OneKey      = "one_key"          // ssh would try more key files
	NoKey       = "no_key"           // no key file is there
	NotDecided  = "not_decided"      // a condition that only ssh could decide
	LeftOut     = "left_out"         // an option that filebridge does not take over
	OwnPassword = "password_as_text" // a password that is not in the form in which the program writes it
)
