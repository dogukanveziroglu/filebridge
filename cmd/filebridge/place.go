package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/address"
	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file reads how people write a place in a command. The rules are in docs/design/connections.md, section 3, "Addresses".

// parsePlace reads an argument that is a path on this computer, or a place in a connection: the ID or the name of the connection, a colon and
// a path, or an address such as sftp://nas.example/x.
func (a *app) parsePlace(ctx context.Context, arg string) (wire.Location, error) {
	// An unset variable of a script must not become the current folder.
	if arg == "" {
		return wire.Location{}, usageError{errors.New("a path is empty; write . for the current folder")}
	}
	if connection, _, found := cutConnection(arg); found {
		if _, err := os.Lstat(arg); err == nil {
			return wire.Location{}, usageError{fmt.Errorf("%q can mean two things: write ./%s for the file on this computer; for the connection %s, run the command in another folder", arg, arg, connection)}
		}
		return a.parseConnection(ctx, arg)
	}
	if err := a.checkSlash(ctx, arg); err != nil {
		return wire.Location{}, err
	}
	full, err := absolute(arg)
	if err == nil {
		err = a.checkDrive(ctx, arg, full)
	}
	if err != nil {
		return wire.Location{}, err
	}
	at, err := onComputer(full)
	if err != nil {
		return wire.Location{}, err
	}
	return at, checkUTF8(full) // also the folders above it
}

// parseListed is parsePlace for a command that also takes the name of a connection alone, as in "ls NAS". So a path on this computer has to look like one.
func (a *app) parseListed(ctx context.Context, arg string) (wire.Location, error) {
	path := filepath.ToSlash(arg)
	begin, _, _ := strings.Cut(path, "/")
	if filepath.VolumeName(arg) != "" || path == begin && slices.Contains([]string{".", "..", "~"}, begin) ||
		path != begin && slices.Contains([]string{"", ".", "..", "~"}, begin) {
		return a.parseTarget(ctx, arg)
	}
	return a.parseConnection(ctx, arg)
}

// matching puts the files in the place of a word such as *.jpg. No shell of Windows does that for a program, and no name there has such a sign.
// Everywhere else, the shell has done it, and what is left can be a name.
func (a *app) matching(ctx context.Context, args []string) ([]string, error) {
	if !ourNames.HasDrives {
		return args, nil
	}
	return a.filesFor(ctx, args)
}

func (a *app) filesFor(ctx context.Context, args []string) (all []string, err error) {
	for _, arg := range args {
		if _, _, isElsewhere := cutConnection(arg); isElsewhere || !hasSign(arg[len(filepath.VolumeName(arg)):]) {
			all = append(all, arg)
			continue
		}
		// What comes out of this is a full path, and nobody asks any more whether D:*.jpg is on the drive or in the connection with that name.
		full, err := absolute(arg)
		if err == nil {
			err = a.checkSlash(ctx, arg)
		}
		if err == nil {
			err = a.checkDrive(ctx, arg, full)
		}
		if err != nil {
			return nil, err
		}
		if ourNames.IsNetworkPath(full) { // which is refused, and until then nobody asks that computer
			all = append(all, arg)
			continue
		}
		found, isLeftOut, err := fitting(full, os.IsPathSeparator(arg[len(arg)-1]))
		switch {
		case err != nil:
			return nil, err
		case len(found) == 0 && isLeftOut:
			return nil, usageError{fmt.Errorf("nothing on this computer fits %q but what is hidden; write the name of that in full", arg)}
		case len(found) == 0:
			return nil, usageError{fmt.Errorf("nothing on this computer fits %q", arg)}
		}
		all = append(all, found...)
	}
	return all, nil
}

func hasSign(path string) bool { return strings.ContainsAny(path, "*?") }

// fitting returns what a full path with such signs means on Windows, in the order of the names. A is the same as a there, or *.jpg would leave out the pictures of
// a camera. What is hidden is left out, as del and Remove-Item do it, and isLeftOut says that there was something like that. A folder that cannot be read is an
// error, because nobody would hear what a copy lacks.
func fitting(path string, isFolder bool) (all []string, isLeftOut bool, err error) {
	drive := filepath.VolumeName(path)
	parts := strings.FieldsFunc(filepath.ToSlash(path[len(drive):]), func(r rune) bool { return r == '/' })
	all = []string{drive + string(filepath.Separator)}
	for i, part := range parts {
		isInside := i < len(parts)-1 || isFolder // so it has to be a folder
		var next []string
		for _, folder := range all {
			if !hasSign(part) {
				if at := filepath.Join(folder, part); !hasSign(filepath.Join(parts[:i]...)) || isThere(at, isInside) {
					next = append(next, at)
				}
				continue
			}
			entries, err := os.ReadDir(folder)
			if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return nil, false, fmt.Errorf("nobody can say what fits, because a folder cannot be read: %w", err)
			}
			for _, entry := range entries {
				// A bracket is a sign like any other for the shells there.
				fits, err := filepath.Match(strings.ReplaceAll(strings.ToLower(part), "[", "[[]"), strings.ToLower(entry.Name()))
				if err != nil {
					return nil, false, err
				}
				at := filepath.Join(folder, entry.Name())
				if !fits || isInside && !isThere(at, true) {
					continue
				}
				if info, err := entry.Info(); err == nil && isHidden(info) {
					isLeftOut = true
					continue
				}
				next = append(next, at)
			}
		}
		all = next
	}
	return all, isLeftOut, nil
}

// isThere reports whether there is something at a path, or a folder.
func isThere(path string, isFolder bool) bool {
	if !isFolder {
		_, err := os.Lstat(path)
		return err == nil
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// onComputer returns where a full path of this computer is in the built-in connection.
func onComputer(full string) (wire.Location, error) {
	if ourNames.HasDrives && ourNames.IsNetworkPath(full) {
		return wire.Location{}, usageError{errors.New(rcl.NetworkPath(full))}
	}
	path := strings.TrimPrefix(filepath.ToSlash(ourNames.Usual(full)), "/")
	return wire.Location{Connection: wire.LocalID, Path: toEngine(strings.TrimSuffix(path, "/"))}, nil // C:/ is C: there
}

// cutConnection takes an argument apart that is ID:PATH. An address is one too, with its scheme in the place of the ID.
func cutConnection(arg string) (id, path string, found bool) {
	id, path, found = strings.Cut(arg, ":")
	return id, path, found && id != "" && !strings.ContainsAny(id, `/\`) && filepath.VolumeName(arg) == ""
}

// checkSlash refuses a path on this computer if it can be the name of a connection too, as in Work/Home:x.
func (a *app) checkSlash(ctx context.Context, arg string) error {
	name, _, found := strings.Cut(arg, ":")
	if !found || filepath.VolumeName(arg) != "" || !strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, "/") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~/") {
		return nil
	}
	all, err := a.saved(ctx)
	if err != nil {
		return err
	}
	for _, c := range all {
		if !c.BuiltIn && strings.ContainsAny(c.Label, `/\`) && isBefore(c.Label, arg) {
			return usageError{fmt.Errorf("%q can mean two things: write ./%s for the file on this computer; for the connection %q, use its ID, which is %s", arg, arg, c.Label, c.ID)}
		}
	}
	return nil
}

// checkDrive refuses D:docs on Windows if a connection has the name D: there, it is a folder in the one in which that drive was left. With a slash,
// as in D:/docs, it is always the drive. full is the whole path on this computer.
func (a *app) checkDrive(ctx context.Context, arg, full string) error {
	drive := filepath.VolumeName(arg)
	if len(drive) != 2 || len(arg) > 2 && os.IsPathSeparator(arg[2]) {
		return nil
	}
	all, err := a.saved(ctx)
	if err != nil {
		return err
	}
	for _, c := range all {
		if !c.BuiltIn && strings.EqualFold(c.Label+":", drive) {
			return usageError{fmt.Errorf("%q can mean two things: write %s for the place on this computer; for the connection %q, use its ID, which is %s", arg, quote(full), c.Label, c.ID)}
		}
	}
	return nil
}

// parseSource is parsePlace for something that is to be copied. Of a root, all that is in it goes into the target, without a folder around
// it. Nobody can see in an address that its folder is a root.
func (a *app) parseSource(ctx context.Context, arg string) (wire.Location, error) {
	at, err := a.parsePlace(ctx, arg)
	if err != nil || at.Path != "" || at.Connection == wire.LocalID || !address.HasScheme(arg) {
		return at, err
	}
	place, err := address.Read(arg)
	if web, _ := url.Parse(place.Options["url"]); err == nil && (strings.Trim(place.Root, "/")+place.Path != "" || web != nil && strings.Trim(web.Path, "/") != "") {
		err = usageError{fmt.Errorf("a connection begins at this folder, so only what is in it would be copied, and not the folder itself; if you mean that, write %s", printPlace(at))}
	}
	return at, err
}

// parseTarget is parsePlace for the folder into which something goes. People write a slash after it, and a
// link means what it leads to with and without one.
func (a *app) parseTarget(ctx context.Context, arg string) (wire.Location, error) {
	at, err := a.parsePlace(ctx, arg)
	at.Path = strings.TrimRight(at.Path, "/")
	return at, err
}

// parseConnection reads a place where a path on this computer has no meaning: ID, ID:PATH or an address. What stands before the first colon
// is always a connection, so that nas.example:2222 does not become another place when somebody gives a connection another name.
func (a *app) parseConnection(ctx context.Context, arg string) (at wire.Location, err error) {
	if err := checkUTF8(arg); err != nil {
		return at, err
	}
	if address.HasScheme(arg) {
		return a.placeAt(ctx, arg)
	}
	name, path, _ := strings.Cut(arg, ":")
	if name == "" {
		return at, usageError{errors.New("the ID of the connection is empty")}
	}
	if name != wire.LocalID && !isID(name) {
		all, err := a.saved(ctx)
		if err != nil {
			return at, err
		}
		if meant := namesWithColon(all, arg); len(meant) > 0 {
			for _, c := range all {
				if !c.BuiltIn && sameLabel(c.Label, name) {
					meant = append(meant, c.ID)
				}
			}
			return at, usageError{fmt.Errorf("the name of a connection ends at the first colon here, but one has a colon in its name; use the ID of the one that you mean: %s", strings.Join(meant, ", "))}
		}
	}
	at.Connection, err = a.idOf(ctx, name)
	if _, missing := os.Stat(arg); missing == nil && wire.CodeOf(err) == wire.CodeNotFound {
		return at, usageError{fmt.Errorf("no connection has the ID or the name %q; for the folder or file of this computer with that name, write %s", name, quote("."+string(filepath.Separator)+arg))}
	}
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeNotFound && strings.ContainsAny(name, "@.") {
		err = wire.Errorf(wire.CodeNotFound, "no connection has the ID or the name %q; if it is a server, write sftp:// or its other kind in front of it; to see all connections, use: %s", name, a.command("connections"))
	}
	at.Path = path
	return at, err
}

// namesWithColon returns the ids of the connections that a place can mean because their names have a colon.
func namesWithColon(all []wire.Connection, place string) (ids []string) {
	for _, c := range all {
		if !c.BuiltIn && strings.Contains(c.Label, ":") && isBefore(c.Label, place) {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// isBefore reports whether a place begins with the name of a connection.
func isBefore(label, place string) bool {
	return strings.HasPrefix(norm.NFC.String(place)+":", norm.NFC.String(label)+":")
}

// shown returns an argument for a text about it. An address can have a password in it, which no text repeats.
func shown(arg string) string {
	if address.HasScheme(arg) && strings.Contains(arg, "@") {
		return "the address"
	}
	return fmt.Sprintf("%q", arg)
}

// readAddress asks the engine what an address means. No server is asked.
func (a *app) readAddress(ctx context.Context, arg string) (found wire.Address, err error) {
	if err := checkUTF8(arg); err != nil {
		return found, err
	}
	if strings.TrimSpace(arg) != arg {
		return found, usageError{errors.New("the address begins or ends with a space, which does not count there; write %20 for one that belongs to a name")}
	}
	_, err = a.call(ctx, http.MethodPost, "/v1/addresses", wire.TypedAddress{Address: arg, Highest: true}, &found)
	if err == nil && len(found.LeftOut) > 0 {
		what := "a password"
		if slices.Contains(found.LeftOut, address.KeyID) {
			what = "a key"
		}
		err = usageError{fmt.Errorf("the address has %s in it, which other users of this computer can read; leave that out, and give it with --secret when you add the connection", what)}
	}
	return found, err
}

// placeAt returns the place of an address in the connection that leads there. No command adds a connection on its way.
func (a *app) placeAt(ctx context.Context, arg string) (at wire.Location, err error) {
	found, err := a.readAddress(ctx, arg)
	if err != nil {
		return at, err
	}
	if slices.ContainsFunc(found.Notes, func(n wire.ImportNote) bool { return n.Code == address.RestLeftOut }) {
		return at, usageError{errors.New("what stands behind a ? or # does not count in this address, so it would mean another file; in a name, write %3F for a ? and %23 for a #")}
	}
	// This computer needs no saved connection, so it works while the store is locked.
	if len(found.Matches) == 1 && found.Matches[0].Connection == wire.LocalID {
		at = wire.Location{Connection: wire.LocalID, Path: found.Matches[0].Path}
		if end := address.Decoded(arg); strings.HasSuffix(end, "/") || strings.HasSuffix(end, "/.") { // of a link, it is what that leads to
			return a.parsePlace(ctx, printPlace(at)+"/")
		}
		return at, nil
	}
	all, err := a.saved(ctx)
	if err != nil {
		return at, err
	}
	saved := func(id string) (c wire.Connection) {
		if i := slices.IndexFunc(all, func(c wire.Connection) bool { return c.ID == id }); i >= 0 {
			c = all[i]
		}
		return c
	}
	// Over another server, the same name can be another server.
	isBehind := func(id string) bool {
		return slices.ContainsFunc([]string{jumpOption, "socks_proxy", "http_proxy"}, func(way string) bool { return saved(id).Options[way] != wire.OptionValue{} })
	}
	if direct := slices.DeleteFunc(slices.Clone(found.Matches), func(m wire.Match) bool { return isBehind(m.Connection) }); len(direct) > 0 {
		found.Matches = direct
	}
	var places []string
	for _, m := range found.Matches {
		at = wire.Location{Connection: m.Connection, Path: m.Path}
		places = append(places, fmt.Sprintf("%s (%s)", quote(printPlace(at)), saved(m.Connection).Label))
	}
	switch {
	case len(places) > 1:
		return wire.Location{}, usageError{fmt.Errorf("several connections lead there; write the one that you mean: %s", strings.Join(places, ", "))}
	case len(places) == 1 && isBehind(at.Connection):
		return wire.Location{}, usageError{fmt.Errorf("the connection that shows this folder goes over another server, so from here the name can mean another one; if you mean that connection, write: %s", places[0])}
	case len(places) == 1:
		return at, nil
	}
	// A second one like a connection over another server would go over that one too.
	if i := slices.IndexFunc(found.OtherRoot, func(id string) bool { return !isBehind(id) }); i >= 0 {
		id := found.OtherRoot[i]
		return at, wire.Errorf(wire.CodeNotFound, "the connection “%s” leads to this server, but not to this folder; for a second one with the same sign-in that has it, use: %s",
			saved(id).Label, a.command("connections", "copy", id, "--label", "NAME", "--root", cmp.Or(quote(found.Root), "''")))
	}
	return at, wire.Errorf(wire.CodeNotFound, "no connection leads there; to add one, use: %s", a.command("connections", "add", quote(arg)))
}

// looksLikeAddress reports whether a word cannot be the type of a connection.
func looksLikeAddress(word string) bool { return strings.ContainsAny(word, `:@.[\`) }

// fromAddress fills in what an address says about a new connection. The options come back as somebody would have written them.
func (a *app) fromAddress(ctx context.Context, arg string, n *wire.NewDraft) (options []string, err error) {
	found, err := a.readAddress(ctx, arg)
	switch {
	case err != nil:
		return nil, err
	case len(found.Types) == 0:
		return nil, usageError{errors.New("this address leads to a connection that is there already, or to this computer")}
	}
	n.Type, n.Root, n.Start, n.Label = found.Types[0], found.Root, found.Start, cmp.Or(n.Label, found.Label)
	for _, name := range slices.Sorted(maps.Keys(found.Options)) {
		options = append(options, name+"="+found.Options[name])
	}
	for _, note := range found.Notes {
		say(a.errOut, "%s\n", note.Message)
	}
	if len(found.Types) > 1 {
		say(a.errOut, "This becomes a connection with WebDAV. For a web page that lists files, use: %s\n", a.command("connections", "add", found.Types[1], "--label", "NAME", "-o", quote("url="+found.Options["url"])))
	}
	return options, nil
}
