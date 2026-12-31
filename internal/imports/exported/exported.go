// Package exported is the file with which filebridge gives connections away: to another person, or to another computer. It never has a
// secret in it. The package writes and reads the form, and internal/connection decides what goes in.
package exported

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

// Version is the one of the form. A file with a higher one can have something in it that this program would drop without a word.
const Version = 1

// ErrNewer is a kind of found.ErrInvalid.
var ErrNewer = fmt.Errorf("%w: a newer version of filebridge has made it", found.ErrInvalid)

// what says what is in the file, in its first field.
const what = "connections"

// File is the whole of it.
type File struct {
	Filebridge  string       `json:"filebridge"`
	Version     int          `json:"version"`
	Connections []Connection `json:"connections"`
}

// Connection is one of them.
type Connection struct {
	Key     string            `json:"key"` // unique in the file
	Label   string            `json:"label"`
	Type    string            `json:"type"`
	Root    string            `json:"root,omitempty"`
	Start   string            `json:"start,omitempty"` // with the names of the server
	Groups  []string          `json:"groups,omitempty"`
	Note    string            `json:"note,omitempty"`
	Options map[string]string `json:"options,omitempty"`
	// Asks are the options that the connection has and the file does not: passwords, and user names if nobody wanted them in it.
	Asks []string `json:"asks,omitempty"`
	// Through is the key of the connection over which the server is reached.
	Through string   `json:"through,omitempty"`
	BuiltOn []Folder `json:"built_on,omitempty"`
}

// Folder is one on which a connection is built.
type Folder struct {
	Connection string `json:"connection,omitempty"` // the key, or "" for a folder of the computer on which somebody reads the file
	Path       string `json:"path"`                 // for such a folder the whole path, or one that begins with ~/
	Name       string `json:"name,omitempty"`
}

// Write returns the text of a file.
func Write(all []Connection) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetIndent("", "  ")
	e.SetEscapeHTML(false) // so that people can read an address with an & in it
	err := e.Encode(File{Filebridge: what, Version: Version, Connections: all})
	return b.Bytes(), err
}

// mark stands in front of a text in UTF-8 that some editors of Windows have saved.
var mark = []byte("\xEF\xBB\xBF")

// Is reports whether a file is one of filebridge.
func Is(data []byte) bool {
	head := bytes.TrimPrefix(data[:min(len(data), 200)], mark)
	return bytes.HasPrefix(bytes.TrimSpace(head), []byte("{")) && bytes.Contains(head, []byte(`"filebridge"`))
}

// Read returns the connections of a file. home is the folder of the user, for what begins with ~/.
func Read(data []byte, home string) (all []found.Connection, warnings []string, err error) {
	var version struct {
		Filebridge string `json:"filebridge"`
		Version    int    `json:"version"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, mark), &version); err != nil || version.Filebridge != what || version.Version < 1 {
		return nil, nil, lineOf(data, err)
	}
	if version.Version > Version {
		return nil, nil, ErrNewer
	}
	var f File
	if err := json.Unmarshal(bytes.TrimPrefix(data, mark), &f); err != nil {
		return nil, nil, lineOf(data, err)
	}
	seen, twice, bad := map[string]bool{}, 0, 0
	for i, one := range f.Connections {
		switch {
		case len(all) == found.MaxConnections:
			warnings = append(warnings, fmt.Sprintf("The file has %d connections. Only the first %d are here.", len(f.Connections), found.MaxConnections))
			return all, warnings, nil
		case one.Key == "" || len(one.Key) > 1000 || !found.Readable(one.Key):
			if bad++; bad == 1 {
				warnings = append(warnings, fmt.Sprintf("Connection %d of the file has no name that somebody can read, so it was left out, and so were all others like it.", i+1))
			}
		case seen[one.Key]:
			if twice++; twice == 1 {
				warnings = append(warnings, "Several connections of the file have the same name. Only the first of them counts.")
			}
		default:
			seen[one.Key] = true
			all = append(all, one.found(home))
		}
	}
	return all, warnings, nil
}

// lineOf says where the form is broken.
func lineOf(data []byte, err error) error {
	at := int64(-1)
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		at = syntax.Offset
	} else if typ, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		at = typ.Offset
	}
	if at < 0 || at > int64(len(data)) {
		return found.ErrInvalid
	}
	return found.LineError{Line: 1 + bytes.Count(data[:at], []byte("\n"))}
}

func (one Connection) found(home string) found.Connection {
	c := found.Connection{Key: one.Key, Name: one.Label, Folder: one.Groups, Type: one.Type, Root: one.Root, Start: one.Start, Note: one.Note,
		Options: map[string]string{}, Through: one.Through}
	if one.Type == "" {
		c.Block(found.Unknown, "", "It does not say what kind of server it is for.")
	}
	for name, value := range one.Options {
		if found.Readable(name) {
			c.Options[name] = value
		}
	}
	for _, name := range one.Asks {
		switch value := c.Options[name]; {
		case value == "":
			c.Ask(name, "It is not in the file, because such a file has no passwords and perhaps no user names. Enter it here.")
		default: // an address without the password, the user or the signature that was in it
			delete(c.Options, name)
			c.Ask(name, "A part of this address is not in the file, because it was a password, a user name or something else that can be secret. Enter the whole address here: %s", found.Shown(value))
		}
	}
	if !found.Readable(one.Through) {
		c.Through = ""
		c.Block(found.BadValue, "", "The name of the connection through which it is reached has characters that nobody can read.")
	}
	for _, f := range one.BuiltOn {
		if !found.Readable(f.Connection + f.Path + f.Name) {
			c.BuiltOn, c.LeadsTo = nil, nil
			c.Block(found.BadValue, "", "The folder on which it is built has characters that nobody can read.")
			break
		}
		folder := found.Folder{Key: f.Connection, Path: f.Path, Name: f.Name}
		if rest, ok := strings.CutPrefix(f.Path, "~/"); ok && f.Connection == "" {
			folder.Path = strings.TrimSuffix(home, "/") + "/" + rest
		}
		if f.Connection != "" {
			c.LeadsTo = append(c.LeadsTo, f.Connection)
		}
		c.BuiltOn = append(c.BuiltOn, folder)
	}
	return c
}
