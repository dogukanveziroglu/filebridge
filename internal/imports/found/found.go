// Package found is what the readers of other programs' settings have in common. Everything after them does not know the
// format any more, so more programs can be added without a change there.
package found

import (
	"errors"
	"fmt"
	"slices"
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
	// Typed are passwords as somebody has typed them, of a program that does not use rclone's form.
	Typed map[string]string
	// Lacks are the options that the file does not have, although the connection needs them, and why: mostly passwords that the
	// program keeps somewhere else, or asks for each time.
	Lacks []Note
	// Note is what the user has written about it. Start is the folder that the program shows first, relative to Root, as the server
	// has its name. DownloadTo is a folder of this computer. A file from somebody else must not choose that one.
	Note, Start, DownloadTo string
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

// ErrInvalid is for a file that is not one of the program. LineError says where.
var ErrInvalid = errors.New("this is no such file")

// ErrPassword means that the program has locked the passwords in the file with one of its own, and that this one is missing or wrong.
var ErrPassword = errors.New("the passwords in the file are locked, and this does not open them")

// LineError is ErrInvalid with the number of the line. It never repeats the line, which can have a secret.
type LineError struct{ Line int }

func (e LineError) Error() string { return ErrInvalid.Error() }
func (e LineError) Unwrap() error { return ErrInvalid }

// MaxConnections is how many of one file come.
const MaxConnections = 1000

// maxKey is the length of the longest key in bytes.
const maxKey = 1000

// Keys are those of a file so far.
type Keys map[string]bool

// Free returns a key for an entry: its name with the folders in which the program shows it, and a number if there are several.
func (k Keys) Free(folder []string, name string) string {
	var b strings.Builder
	for i, part := range append(slices.Clip(folder), name) {
		if b.Len() > maxKey { // a thousand entries can be in one folder, whose name is as long as a file can be
			break
		}
		if i > 0 {
			b.WriteByte('/')
		}
		b.WriteString(strings.TrimSpace(Shown(part[:min(len(part), 4*maxKey)])))
	}
	key := b.String()
	if key == "" {
		key = "Without a name"
	}
	key = strings.ToValidUTF8(key[:min(len(key), maxKey)], "")
	one := key
	for n := 2; k[one]; n++ {
		one = fmt.Sprintf("%s (%d)", key, n)
	}
	k[one] = true
	return one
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
	Missing     = "missing"          // a value that somebody has to enter
	Encrypted   = "encrypted_now"    // the program connects without encryption, or can fall back to that, and filebridge does not
	Account     = "account"          // whose account it is, where only a sign-in can say that to filebridge
	Closed      = "read_only"        // the other program only reads there
)

// LeaveOut adds a note about something of the program that does not come.
func (c *Connection) LeaveOut(field, format string, args ...any) {
	c.Notes = append(c.Notes, Note{Code: LeftOut, Field: field, Message: fmt.Sprintf(format, args...)})
}

// Block says why the connection cannot be taken over.
func (c *Connection) Block(code, field, format string, args ...any) {
	c.Notes = append(c.Notes, Note{Code: code, Field: field, Message: fmt.Sprintf(format, args...), Blocks: true})
}

// Ask says that somebody has to enter an option.
func (c *Connection) Ask(field, format string, args ...any) {
	c.Lacks = append(c.Lacks, Note{Code: Missing, Field: field, Message: fmt.Sprintf(format, args...)})
}

// Shown returns a text of the file as a message can repeat it: without what nobody can read. The rules after the reader shorten the message,
// but only after they have taken the secrets out: nobody would find half of one.
func Shown(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
}
