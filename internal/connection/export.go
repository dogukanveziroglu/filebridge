package connection

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/imports/exported"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file gives connections away as a file. Everything that is not known to be harmless stays here. See docs/design/connections.md,
// "Export".

// Export returns a file with some connections and with those that they need. No server is asked.
func (s *Service) Export(n wire.NewExport) (wire.Export, error) {
	none := wire.Export{}
	if len(n.Connections) == 0 {
		return none, wire.Errorf(wire.CodeBadRequest, "nothing is chosen").WithField("connections")
	}
	all, err := s.store.Connections()
	if err != nil {
		return none, err
	}
	byID := make(map[string]store.Connection, len(all))
	for _, c := range all {
		byID[c.ID] = c
	}
	e := exporting{Service: s, wants: n, keys: map[string]string{}, answer: wire.Export{Names: []string{}, Added: []string{}, LeftOut: []wire.ExportNote{}, StillNamed: []string{}}}
	var chosen []store.Connection
	taken := map[string]bool{}
	ids := slices.Clone(n.Connections)
	for i := 0; i < len(ids); i++ { // what the chosen ones need comes behind them
		id, isChosen := ids[i], i < len(n.Connections)
		c, ok := byID[id]
		switch {
		case taken[id], isLocal(id) && !isChosen:
			continue
		case isLocal(id):
			return none, wire.Errorf(wire.CodeBadRequest, "the built-in connection is on every computer, so it does not go into a file").WithField("connections")
		case !ok:
			return none, wire.Errorf(wire.CodeNotFound, "there is no connection %q", id).WithField("connections")
		case !isChosen:
			e.answer.Added = append(e.answer.Added, c.Label)
		}
		taken[id] = true
		chosen, ids = append(chosen, c), append(ids, c.Needs()...)
	}
	keys := found.Keys{}
	for _, c := range chosen {
		e.keys[c.ID] = keys.Free(nil, c.Label)
		e.answer.Names = append(e.answer.Names, c.Label)
	}
	var written []exported.Connection
	for _, c := range chosen {
		written = append(written, e.connection(c))
	}
	text, err := exported.Write(written)
	if err != nil {
		return none, wire.Errorf(wire.CodeInternal, "cannot write the file: %w", err)
	}
	e.answer.File = string(text)
	return e.answer, nil
}

type exporting struct {
	*Service
	wants  wire.NewExport
	keys   map[string]string // in the file, by the ids
	answer wire.Export
}

func (e *exporting) leaveOut(c store.Connection, field, message string) {
	e.answer.LeftOut = append(e.answer.LeftOut, wire.ExportNote{Connection: c.Label, Field: field, Message: message})
}

func (e *exporting) connection(c store.Connection) exported.Connection {
	one := exported.Connection{Key: e.keys[c.ID], Label: c.Label, Type: c.Type, Root: c.Root, Start: e.Names.ToServer(c.Type, c.Start), Groups: c.Groups, Options: map[string]string{}}
	if c.Note != "" {
		if e.wants.Notes {
			one.Note = c.Note
		} else {
			e.leaveOut(c, "", "the note")
		}
	}
	if c.DownloadTo != "" {
		e.leaveOut(c, "", "the folder for downloads, which is one of this computer")
	}
	classes := e.classes(c.Type)
	for _, name := range slices.Sorted(maps.Keys(c.Options)) {
		if value := c.Options[name]; value != "" {
			e.option(&one, c, classes[name], name, value)
		}
	}
	for _, r := range c.BuildsOn {
		folder := exported.Folder{Connection: e.keys[r.Connection], Path: r.Path, Name: r.Name}
		if isLocal(r.Connection) {
			home := "" // or nobody knows it, and the path stays as it is
			if is, ok := e.homeFolder(); ok {
				home = names.OnThisComputer(is)
			}
			folder.Path = belowHome(names.OnThisComputer(r.Path), home)
			e.leaveOut(c, "", "the files in "+names.OnThisComputer(r.Path)+", on which it is built: on another computer, that is another folder")
		}
		one.BuiltOn = append(one.BuiltOn, folder)
	}
	if !e.wants.Users {
		e.look(c, one)
	}
	return one
}

// option decides about one option. Only what is known to be harmless goes into the file.
func (e *exporting) option(one *exported.Connection, c store.Connection, class policy.Class, name, value string) {
	signIn, asks := policy.SignInOf(c.Type)
	switch written := policy.WrittenBack(c.Type, name); {
	case class == policy.Through:
		one.Through = e.keys[value]
	case asks && name == signIn.Option:
		e.leaveOut(c, name, "the sign-in")
	case written == policy.Passing: // it belongs to a session, and the next one brings its own
	case class == policy.Secret && written == policy.Lasting: // the sign-in brings it
	case class == policy.Secret:
		one.Asks = append(one.Asks, name)
	case class == policy.URL:
		clean, whole := bareAddress(name, value, e.wants.Users)
		if one.Options[name] = clean; !whole {
			one.Asks = append(one.Asks, name)
		}
	case !e.wants.Users && policy.NamesUser(name):
		one.Asks = append(one.Asks, name)
	case class == policy.File:
		home, _ := os.UserHomeDir()
		path := belowHome(value, home)
		if !strings.HasPrefix(path, "~") {
			e.leaveOut(c, name, "the file "+value+", because only this computer has it there")
			return
		}
		one.Options[name] = path
	case policy.RunsOnServer(c.Type, name):
		if policy.UsualCommand(name, value) { // nobody has chosen it: rclone finds out by itself what a server has, also on the other computer
			return
		}
		e.leaveOut(c, name, "the command "+name+", because nobody takes over what a stranger wants a server to run")
	case policy.CanHaveSecret(name):
		e.leaveOut(c, name, "the variables in "+name+", because one of them can be a password")
	case class == policy.Plain:
		one.Options[name] = value
	default: // what no form has, or what this version does not know
		e.leaveOut(c, name, "the setting "+name)
	}
}

// bareAddress returns an address without a password, and without the user if nobody wants that in the file. whole is false if something was
// taken out. If nobody can tell where a password ends, nothing of the address is left.
func bareAddress(name, value string, users bool) (clean string, whole bool) {
	if policy.CheckLogin(name, value) != nil {
		return "", false
	}
	clean, password := policy.SplitURL(value)
	whole = password == ""
	if at := strings.IndexAny(clean, "?#"); at >= 0 { // which can be a signature
		clean, whole = clean[:at], false
	}
	scheme, rest, ok := strings.Cut(clean, "://")
	if scheme += "://"; !ok { // as that of a SOCKS proxy
		scheme, rest = "", clean
	}
	server, _, _ := strings.Cut(rest, "/")    // an @ behind it is in the name of a folder
	isToken := scheme != "" && password == "" // or it can be one: some services take it in the place of a name, as in https://TOKEN@host
	if at := strings.LastIndex(server, "@"); at >= 0 && (!users || isToken) {
		return scheme + rest[at+1:], false
	}
	return clean, whole
}

// userIn returns the user in front of the server in an address, or "".
func userIn(address string) string {
	clean, _ := policy.SplitURL(address)
	if _, rest, ok := strings.Cut(clean, "://"); ok {
		clean = rest
	}
	server, _, _ := strings.Cut(clean, "/")
	user := server[:max(strings.LastIndex(server, "@"), 0)]
	if plain, err := url.PathUnescape(user); err == nil {
		return plain
	}
	return user
}

// belowHome writes a path in the home folder of the user with a ~, because the name of the user is in that folder and another one has
// another. Other paths stay as they are.
func belowHome(path, home string) string {
	rest, err := filepath.Rel(home, path)
	if home == "" || !filepath.IsAbs(filepath.FromSlash(path)) || err != nil || rest == ".." || strings.HasPrefix(rest, ".."+string(filepath.Separator)) {
		return path
	}
	return "~/" + filepath.ToSlash(rest)
}

// look finds out whether the name of the user is still somewhere in a connection.
func (e *exporting) look(c store.Connection, one exported.Connection) {
	shown := []string{one.Label, one.Root, one.Start, one.Note}
	shown = append(append(shown, one.Groups...), slices.Collect(maps.Values(one.Options))...)
	for _, folder := range one.BuiltOn {
		shown = append(shown, folder.Path)
	}
	text := strings.ToLower(strings.Join(shown, "\n"))
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	classes := e.classes(c.Type)
	for name, value := range c.Options {
		if classes[name] == policy.URL {
			value = userIn(value)
		} else if !policy.NamesUser(name) {
			continue
		}
		if value == "" {
			continue
		}
		// A short name is a part of many words, such as "me" of "home".
		if value = strings.ToLower(value); slices.Contains(words, value) || utf8.RuneCountInString(value) > 3 && strings.Contains(text, value) {
			e.answer.StillNamed = append(e.answer.StillNamed, c.Label)
			return
		}
	}
}
