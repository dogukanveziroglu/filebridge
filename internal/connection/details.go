package connection

import (
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the rules for what a person has chosen for a connection beside its options: the label and store.Details. No server is
// asked about any of it, and nothing that is open is closed.

const (
	maxNote   = 10_000 // characters
	maxGroups = 10     // of one connection
	maxGroup  = 50     // characters
)

// tidy checks these fields of a change, and writes them as they are saved. The rules for the names in a path are those of rclone, so the
// engine looks at them before.
func (s *Service) tidy(typ string, change *wire.ConnectionChange) error {
	if change.Label != nil {
		label, err := cleanLabel(*change.Label)
		if err != nil {
			return err
		}
		change.Label = &label
	}
	if change.Note != nil {
		note, err := CleanNote(*change.Note)
		if err != nil {
			return err
		}
		change.Note = &note
	}
	if change.Groups != nil {
		groups, err := cleanGroups(*change.Groups)
		if err != nil {
			return err
		}
		change.Groups = &groups
	}
	for field, folder := range map[string]*string{"start": change.Start, "download_to": change.DownloadTo} {
		if folder != nil && *folder != "" && typ == onlyAWay {
			return wire.Errorf(wire.CodeBadRequest, "this connection has no folders, because it only leads to other servers; leave %s out", field).WithField(field)
		}
	}
	if to := change.DownloadTo; to != nil && *to != "" {
		folder, ok := s.DownloadFolder(*to)
		if !ok {
			begin := "/"
			if s.HasDrives {
				begin = "a drive, such as C:/Users"
			}
			return wire.Errorf(wire.CodeBadRequest, "the download folder must be a whole path on this computer, which begins with %s", begin).WithField("download_to")
		}
		change.DownloadTo = &folder
	}
	return nil
}

// DownloadFolder returns a folder of this computer as Details has it. ok is false if a path does not say where it begins.
func (s *Service) DownloadFolder(folder string) (_ string, ok bool) {
	folder, ok = names.InBuiltIn(folder, s.HasDrives)
	return path.Clean("/" + folder), ok
}

// CleanNote removes empty space at the end of a note and checks the rest. No text about it repeats the note, because people write
// secrets into it.
func CleanNote(note string) (string, error) {
	note = strings.TrimRightFunc(strings.ReplaceAll(note, "\r\n", "\n"), unicode.IsSpace)
	problem := ""
	switch {
	case strings.ContainsRune(note, utf8.RuneError): // also what an encoder of JSON makes of damaged text
		problem = "the note is not valid text"
	case utf8.RuneCountInString(note) > maxNote:
		problem = "the note is too long; it can have 10,000 characters"
	case strings.ContainsFunc(note, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }):
		problem = "the note contains a control character"
	default:
		return note, nil
	}
	return "", wire.Errorf(wire.CodeBadRequest, "%s", problem).WithField("note")
}

// cleanGroups returns each group once.
func cleanGroups(all []string) ([]string, error) {
	var groups []string
	seen := map[string]bool{}
	for _, name := range all {
		name, err := cleanName("the name of a group", "groups", name, maxGroup)
		if err != nil {
			return nil, err
		}
		if key := groupKey(name); !seen[key] {
			seen[key] = true
			groups = append(groups, name)
		}
	}
	if len(groups) > maxGroups {
		return nil, wire.Errorf(wire.CodeBadRequest, "a connection can be in %d groups, and these are %d", maxGroups, len(groups)).WithField("groups")
	}
	return groups, nil
}

// GroupsOf makes groups of any names, and returns how many there was no room for.
func GroupsOf(names []string) (groups []string, more int) {
	for _, name := range names {
		name = name[:min(len(name), 8*maxGroup)] // enough for so many letters. A name can be as long as a file, and a thousand connections can have it
		name = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == utf8.RuneError {
				return -1
			}
			return r
		}, name))
		if r := []rune(name); len(r) > maxGroup {
			name = strings.TrimSpace(string(r[:maxGroup]))
		}
		switch isThere := slices.ContainsFunc(groups, func(other string) bool { return groupKey(other) == groupKey(name) }); {
		case name == "" || isThere:
		case len(groups) == maxGroups:
			more++
		default:
			groups = append(groups, name)
		}
	}
	return groups, more
}

// oneI is for Turkish, where I is the capital letter of ı and İ the one of i.
var oneI = strings.NewReplacer("ı", "i", "İ", "i")

// groupKey is the same for two names that differ only in case.
func groupKey(name string) string { return names.Key(oneI.Replace(norm.NFC.String(name)), true) }

// SameGroup reports whether two names mean the same group.
func SameGroup(one, other string) bool {
	return groupKey(strings.TrimSpace(one)) == groupKey(strings.TrimSpace(other))
}

// asSpelled returns the groups of a connection as others have them already. A group exists as long as a connection names it, so the one
// that is alone in its group can write it in another way.
func asSpelled(groups []string, id string, all []store.Connection) []string {
	there := map[string]string{}
	for _, c := range all {
		if c.ID == id {
			continue
		}
		for _, name := range c.Groups {
			there[groupKey(name)] = name
		}
	}
	spelled := make([]string, len(groups))
	for i, name := range groups {
		if other, ok := there[groupKey(name)]; ok {
			name = other
		}
		spelled[i] = name
	}
	return spelled
}

// edit saves a change after tidy and prepare in one save. If it is only about this file, nothing that is open is closed, and transfers go on.
// The caller holds saving.
func (s *Service) edit(id string, change wire.ConnectionChange, r ready) error {
	if err := s.spell(id, &change); err != nil {
		return err
	}
	into := func(c *store.Connection) error {
		apply(c, change, r)
		return nil
	}
	if !r.named {
		return s.store.Edit(id, nil, into)
	}
	return s.runtime.Edit(id, r.keys, into)
}

// spell writes the groups of a change as others have them.
func (s *Service) spell(id string, change *wire.ConnectionChange) error {
	if change.Groups == nil {
		return nil
	}
	all, err := s.store.Connections()
	if err == nil {
		change.Groups = new(asSpelled(*change.Groups, id, all))
	}
	return err
}

func apply(c *store.Connection, change wire.ConnectionChange, r ready) {
	set(&c.Label, change.Label)
	set(&c.Note, change.Note)
	set(&c.Groups, change.Groups)
	set(&c.Start, change.Start)
	set(&c.DownloadTo, change.DownloadTo)
	set(&c.Root, r.root)
	r.endSession(c.Type, c.Options) // rclone can have signed in as before while the change was on its way
	put(c.Options, r.values)
}

func set[T any](into, value *T) {
	if value != nil {
		*into = *value
	}
}
