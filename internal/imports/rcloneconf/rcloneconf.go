// Package rcloneconf reads the settings of rclone as rclone itself reads them, without rclone. It writes nothing, starts
// nothing and reads no other file. A test in internal/rcl compares it with rclone.
package rcloneconf

import (
	"encoding/csv"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/policy"

	"golang.org/x/crypto/ssh"
)

var (
	// ErrPassword means that the file is encrypted, and that the password is missing or wrong.
	ErrPassword = errors.New("the file is encrypted, and this is not its password")
	// ErrInvalid is for everything that is no such file. LineError says more.
	ErrInvalid = errors.New("this is not a configuration of rclone")
	// ErrTooLarge and ErrNewer are kinds of ErrInvalid.
	ErrTooLarge = fmt.Errorf("%w: it is too large", ErrInvalid)
	ErrNewer    = fmt.Errorf("%w that this version can read: it is encrypted in another way", ErrInvalid)
)

// LineError is ErrInvalid with the number of the line. It never repeats the line, which can have a secret.
type LineError struct{ Line int }

func (e LineError) Error() string { return ErrInvalid.Error() }
func (e LineError) Unwrap() error { return ErrInvalid }

// MaxSize is the size of the largest file that Read takes.
const MaxSize = 1 << 20

// A small file can stand for a very large one: a value can have other values in it, again and again, and connections can
// take over the options of others. With 100 bytes, rclone itself takes all the memory of the computer. Nobody can recover
// from that, so everything that grows has a limit.
const (
	maxConnections = 1000
	maxName        = 1000      // bytes of the name of a connection
	maxValue       = 256 << 10 // bytes of one value that has others in it
	maxFilled      = 16 << 20  // bytes that are looked through or copied to fill in all values
	maxOptions     = 8 << 20   // bytes of all options of all connections
	optionSize     = 64        // what an option takes beside its bytes
	maxDepth       = 200       // values in values in values
	maxWarnings    = 20
)

// Read returns the connections of a file, in their order, and what has to be said about the file as a whole.
func Read(data []byte, password string) (all []found.Connection, warnings []string, err error) {
	if len(data) > MaxSize {
		return nil, nil, ErrTooLarge
	}
	plain, err := decrypt(data, password)
	if err != nil {
		return nil, nil, err
	}
	f, err := parse(string(plain))
	if err != nil {
		return nil, nil, err
	}
	unnamed := 0
	for _, s := range f.sections {
		if len(all) == maxConnections {
			warnings = append(warnings, fmt.Sprintf("The file has more than %d connections. Only the first %d are here.", maxConnections, maxConnections))
			break
		}
		if len(s.name) > maxName || !found.Readable(s.name) {
			if unnamed++; unnamed > maxWarnings {
				continue
			}
			warnings = append(warnings, fmt.Sprintf("Line %d: the name of this connection is too long or has characters that nobody can read, so it was left out.", s.line))
			continue
		}
		c, err := f.connection(s)
		if err != nil {
			return nil, nil, err
		}
		if s.name == defaults && c.Type == "" {
			continue // values for the others, and no connection
		}
		all = append(all, c)
	}
	if unnamed > maxWarnings {
		warnings = append(warnings, fmt.Sprintf("There are %d more names like these.", unnamed-maxWarnings))
	}
	return all, warnings, nil
}

// connection returns what rclone would use for a section.
func (f *file) connection(s *section) (found.Connection, error) {
	c := found.Connection{Key: s.name, Name: s.name, Options: map[string]string{}}
	var heirOf string
	seen := map[string]bool{marker: true, "": true}
	for from := s; from != nil; from = f.parent(from) {
		for _, key := range from.keys {
			if seen[key] || !found.Readable(key) {
				continue
			}
			seen[key] = true
			value, ok := f.value(from, key, 0)
			if f.options -= len(key) + len(value) + optionSize; f.options < 0 {
				return c, ErrTooLarge
			}
			if from != s && value != "" && heirOf == "" {
				heirOf = from.name
			}
			switch {
			case !ok:
				c.Notes = append(c.Notes, found.Note{Code: found.BadValue, Field: key, Blocks: true,
					Message: "The value of this option leads back to itself, or it is too long."})
			case !utf8.ValidString(value):
				c.Notes = append(c.Notes, found.Note{Code: found.BadValue, Field: key, Blocks: true,
					Message: "The value of this option has characters that nobody can read."})
			case value == "": // counts as not set, also if the parent has a value
			case key == "type":
				c.Type = value
			default:
				c.Options[key] = value
			}
		}
	}
	if heirOf != "" {
		c.Notes = append(c.Notes, found.Note{Code: found.Inherited,
			Message: fmt.Sprintf("What this entry does not say itself comes from the entry “%s”, because its name begins like that. rclone does the same.", heirOf)})
	}
	if c.Type == "" {
		c.Notes = append(c.Notes, found.Note{Code: found.Unknown, Field: "type", Blocks: true,
			Message: "The entry has no type, so rclone cannot use it either."})
	}
	if !names.MatchString(s.name) {
		c.Notes = append(c.Notes, found.Note{Code: found.BadName, Message: "rclone itself cannot use an entry with this name."})
	}
	// With known_hosts_file, rclone does not look at host_keys.
	if c.Type == "sftp" && c.Options["host_keys"] != "" && c.Options["known_hosts_file"] == "" {
		c.HostKey = hostKey(c.Options["host_keys"])
		c.OwnList = c.HostKey == ""
	}
	for _, key := range slices.Sorted(maps.Keys(c.Options)) {
		if policy.Classify(policy.Option{Provider: c.Type, Name: key}) == policy.Reference {
			f.follow(&c, key)
		}
	}
	return c, nil
}

// names is the rule of rclone for the names of connections.
var names = regexp.MustCompile(`^[\w\p{L}\p{N}.+@]+(?:[ -]+[\w\p{L}\p{N}.+@-]+)*$`)

// follow notes the folders on which a connection is built, and takes out the option that names them: the settings of a server can stand
// in it, also a password. No message repeats a folder.
func (f *file) follow(c *found.Connection, key string) {
	value := c.Options[key]
	delete(c.Options, key)
	say := func(message string) {
		c.Notes = append(c.Notes, found.Note{Code: found.BuiltOn, Field: key, Message: message, Blocks: true})
	}
	if policy.Bases(c.Type) == nil {
		say("It is built on another connection in a way that filebridge does not know.")
	}
	targets := []string{value}
	var parts []string
	if key == "upstreams" {
		list := csv.NewReader(strings.NewReader(value))
		list.Comma = ' '
		var err error
		if targets, err = list.Read(); err != nil {
			say("It is built on other connections, but this list cannot be read.")
			return
		}
		if c.Type == "combine" { // folder=target
			parts = make([]string, len(targets))
			for i, target := range targets {
				parts[i], targets[i], _ = strings.Cut(target, "=")
			}
		}
	}
	seen := map[string]bool{}
	var missing, inline, changed, relative bool
	for i, target := range targets {
		name, own := connectionIn(target)
		one := found.Folder{Key: name, Path: target}
		if name != "" {
			one.Path = strings.TrimPrefix(target[len(name):], ":")
		}
		one.Path = filepath.ToSlash(one.Path) // on Windows, rclone takes a backslash for a slash in every path, also at a server
		if c.Type == "union" {
			one.Path = withoutRule(one.Path)
		}
		switch {
		case name == "" && own:
			inline = true
		case name == "":
			relative = relative || !filepath.IsAbs(one.Path)
		default:
			changed = changed || own
			if !seen[name] {
				seen[name] = true
				c.LeadsTo = append(c.LeadsTo, name)
				missing = missing || f.byName[name] == nil
			}
		}
		if parts != nil {
			one.Name = parts[i]
		}
		c.BuiltOn = append(c.BuiltOn, one)
	}
	if missing {
		say("It leads to an entry that is not in the file.")
	}
	if inline {
		say("It leads to a server that has no entry of its own. Give it one in rclone, then import it here.")
	}
	if changed {
		say("It uses another entry with different settings. Give it an entry of its own in rclone, then import it here.")
	}
	if relative {
		say("It leads to a folder that depends on where rclone runs. Write the whole path of the folder into the entry, then import it here.")
	}
	if slices.ContainsFunc(c.Notes, func(n found.Note) bool { return n.Code == found.BuiltOn }) {
		c.BuiltOn = nil // a server with its password can stand there
	}
}

// withoutRule removes from a folder of a union what rclone may write there: filebridge writes nothing. Only one can stand there, so a folder
// can still be called "x:ro".
func withoutRule(path string) string {
	for _, rule := range []string{":ro", ":nc", ":writeback"} {
		if rest, ok := strings.CutSuffix(path, rule); ok {
			return rest
		}
	}
	return path
}

// connectionIn returns the name before the first colon of a target, or "" for a folder of this computer. own is true if
// settings stand in the target itself: beside the name, or in its place.
func connectionIn(target string) (name string, own bool) {
	end := strings.IndexAny(target, `:,/\`)
	if strings.HasPrefix(target, ":") {
		return "", true
	}
	if end < 0 || target[end] == '/' || target[end] == '\\' || !strings.Contains(target, ":") {
		return "", false
	}
	if letter := target[0] &^ 0x20; runtime.GOOS == "windows" && end == 1 && target[end] == ':' && letter >= 'A' && letter <= 'Z' {
		return "", false // a drive
	}
	return target[:end], target[end] == ','
}

// hostKey returns one of the server keys that rclone has pinned. Of several, it is the one for which filebridge asks a
// server first. If there are two of that type, it is "": rclone accepts both, and the wrong one would look like an attack later.
func hostKey(list string) string {
	r := csv.NewReader(strings.NewReader(list))
	entries, err := r.Read()
	if err != nil {
		return ""
	}
	pinned := map[string][]string{}
	for _, entry := range entries {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(entry))
		if err != nil {
			continue
		}
		text := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if kind := key.Type(); !slices.Contains(pinned[kind], text) {
			pinned[kind] = append(pinned[kind], text)
		}
	}
	for _, kind := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA} {
		switch len(pinned[kind]) {
		case 0:
		case 1:
			return pinned[kind][0]
		default:
			return ""
		}
	}
	return ""
}
