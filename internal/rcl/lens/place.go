package lens

import (
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
)

// Place is where something is.
type Place struct {
	wire.Location               // at the server
	Asked         wire.Location // what the user knows
	// Base is the folder at the server on which the connection that was asked for is built, or the part of it: a part of Location.Path.
	// Nobody may make it anew if it is missing.
	Base string
	// Parts are those of a combine, if this is its root. Then Location is empty, and there is nothing to ask a server for.
	Parts []wire.Reference
	// IsPart says that it is a part of a combine, also through other lenses. It is a folder whose name is no name at the server, so it
	// cannot be moved, deleted or replaced.
	IsPart bool
	// IsThere says that the thing has its name at the server already, as the source of a copy. So the name is not too long.
	IsThere bool

	keys      []*Key // the outermost first
	disk      string // on this computer, what comes before the path in an error of the disk; only for an encrypted place
	plainBase string // Base with the names that its folders have in an encrypted one
}

// Renamed is the place of something that the user knows by another path, for its texts. base is the folder in which the two paths go on alike.
func Renamed(path, shown, base string) Place {
	return Place{Location: wire.Location{Path: path}, Asked: wire.Location{Path: shown}, Base: base, plainBase: base}
}

// IsSealed reports whether a file there is written with a key. With settings that encrypt only the names, Open and NewSeal change nothing.
func (p Place) IsSealed() bool { return len(p.keys) > 0 }

// IsWith reports whether one rename can bring something from one place to the other: they are at one server, and are written with the
// same keys.
func (p Place) IsWith(other Place) bool {
	return p.Parts == nil && other.Parts == nil && p.Connection == other.Connection && slices.EqualFunc(p.keys, other.keys, (*Key).isSame)
}

// Names says how names there differ from those that the user sees. isHidden: the names at the server say nothing about them, so two that
// differ only in case are two, whatever the server does. longest is how many bytes a name can have, or 0 if the server decides that.
func (p Place) Names() (isHidden bool, longest int) {
	if !p.IsSealed() {
		return false, 0
	}
	longest = 255 // on most disks and servers
	for _, k := range slices.Backward(p.keys) {
		isHidden, longest = isHidden || k.hidesFolders, k.longest(longest)
	}
	return isHidden, longest
}

// Stored returns the size at the server of a file with a plain size.
func (p Place) Stored(plain int64) int64 {
	for _, k := range p.keys {
		plain = k.stored(plain)
	}
	return plain
}

// Plain is the opposite of Stored. The error is remote_error for a size that no file there can have: it is damaged.
func (p Place) Plain(stored int64) (int64, error) {
	for _, k := range slices.Backward(p.keys) {
		var ok bool
		if stored, ok = k.plain(stored); !ok {
			return 0, wire.Errorf(wire.CodeRemoteError, "“%s” is damaged: no encrypted file has this size%w", p.Asked.Path, silent{ErrDamaged})
		}
	}
	return stored, nil
}

// SoFar returns how much of the plain content is certainly in the first stored bytes of a file. For more bytes it is never less.
func (p Place) SoFar(stored int64) int64 {
	for _, k := range slices.Backward(p.keys) {
		stored = k.soFar(stored)
	}
	return stored
}

// Turned returns something that the user has seen as the server shows it: with its size there. nil stays nil.
func (p Place) Turned(seen *wire.Entry) *wire.Entry {
	if seen == nil || seen.Size == nil || !p.IsSealed() {
		return seen
	}
	turned := *seen
	turned.Size = new(p.Stored(*seen.Size))
	return &turned
}

// Entry returns what the server shows of the thing at the place, or of something in it, as the user sees it. What does not open with the
// keys is wire.Foreign. The root of a combine and its parts are folders, whatever e is.
func (p Place) Entry(e wire.Entry) wire.Entry {
	e, _ = p.entry(e)
	return e
}

func (p Place) entry(e wire.Entry) (wire.Entry, opening) {
	switch {
	case p.Parts != nil:
		return wire.Entry{Kind: wire.Folder}, isOpen
	case p.IsPart && deep(e.Path) <= deep(p.Path):
		return WithPath(wire.Entry{Name: lastOf(p.Asked.Path), Kind: wire.Folder}, p.Asked.Path), isOpen
	case p.Location == p.Asked:
		return e, isOpen
	}
	base, rest, is := p.shownBase(), after(e.Path, deep(p.Base)), isOpen
	switch {
	case rest == "": // the name of a base is not the one of the lens
		e.Name = lastOf(base)
	case p.IsSealed():
		e.Hash = "" // it is that of what is stored
		if rest, is = p.openedPath(rest, e.Kind); is != isOpen {
			e.Kind = wire.Foreign
		} else if e.Name = lastOf(rest); e.Kind == wire.File && e.Size != nil {
			size, err := p.Plain(*e.Size)
			if e.Size = &size; err != nil {
				e.Size = nil
			}
		}
	}
	return WithPath(e, below(base, rest)), is
}

// openedPath returns the names that the user knows for some behind Base. Those of the place itself are the ones that he has asked for, also
// if the last one is no name of a user, such as that of an unfinished copy. is says it for the last one, which stays as it is if it does
// not open.
func (p Place) openedPath(path string, kind wire.EntryKind) (shown string, is opening) {
	parts, known := strings.Split(path, "/"), strings.Split(after(p.Asked.Path, deep(p.shownBase())), "/")
	last := len(parts) - 1
	above := ""
	for i, name := range parts {
		if i < last && i < len(known) && known[i] != "" {
			parts[i], above = known[i], name
			continue
		}
		as := wire.Folder
		if i == last {
			as = kind
		}
		if parts[i], is = p.opened(above, name, as); is != isOpen && i < len(known) && known[i] != "" {
			parts[i], is = known[i], isOpen
		}
		above = name
	}
	return strings.Join(parts, "/"), is
}

// opened returns the name that the user knows for one at the server, or that one if it does not open. above is that of its folder at the
// server, or "" for one directly in Base. A link can have the name of a file or that of a folder.
func (p Place) opened(above, name string, kind wire.EntryKind) (plain string, is opening) {
	forms := []wire.EntryKind{kind}
	if kind != wire.File && kind != wire.Folder {
		forms = []wire.EntryKind{wire.File, wire.Folder}
	}
	for _, form := range forms {
		plain, is = name, isOpen
		for _, k := range slices.Backward(p.keys) {
			if plain, is = k.opened(above, plain, form); is != isOpen {
				break
			}
		}
		if is == isOpen {
			return plain, isOpen
		}
	}
	return name, is
}

// Opens is Key.Opens for the names in the place.
func (p Place) Opens(above, name string, kind wire.EntryKind) (plain string, ok bool) {
	plain, is := p.opened(above, name, kind)
	return plain, is == isOpen
}

// Proves reports whether something that has opened in the place says that a password is right, see Key.Proves, or that nobody can tell that
// by the names there. A folder whose name everybody can read says nothing.
func (p Place) Proves(e wire.Entry) bool {
	return slices.ContainsFunc(p.keys, func(k *Key) bool {
		return k.KeepsNames() && !names.IsTrash(e.Name) || k.Proves(e.Name) && (e.Kind != wire.Folder || k.hidesFolders)
	})
}

// IsNoise reports whether something has opened in the place to a name that nobody can read. A file can have such a name, but a wrong password opens one name
// in 254 to one.
func (p Place) IsNoise(e wire.Entry) bool {
	return slices.ContainsFunc(p.keys, func(k *Key) bool {
		return k.HidesNames() && (e.Kind != wire.Folder || k.hidesFolders) && !names.IsTrash(e.Name) && !k.Proves(e.Name)
	})
}

// LooksWritten is LooksWritten for the names in the place, which can also be disguised.
func (p Place) LooksWritten(name string) bool {
	return LooksWritten(name) || disguised.MatchString(name) && slices.ContainsFunc(p.keys, func(k *Key) bool {
		return k.cipher.NameEncryptionMode() == crypt.NameEncryptionObfuscated
	})
}

// disguised is how rclone begins the names that it only obfuscates: with a number that depends on the name, or with a sign for one that is no text.
var disguised = regexp.MustCompile(`^(\d{1,3}|!)\.`)

// FolderOf returns how a folder is written that the user sees with the name of a file. name is the one of the file at the server. It is empty
// if that is the same one, or if the name does not open: then the user sees it as it is, and that of the folder too.
func (p Place) FolderOf(name string) string {
	folder, isOurs := p.Opens("", name, wire.File)
	if !isOurs {
		return ""
	}
	for _, k := range p.keys {
		folder = k.name("", folder, wire.Folder)
	}
	if folder == name {
		return ""
	}
	return folder
}

// List returns the list of the place, with everything in it that names something: the entries, Dead, Lost and the warnings. For the root of a
// combine these are its parts, whatever l is. A name that opens to one that nobody can use in a path is left out as everywhere.
func (p Place) List(l wire.Listing) wire.Listing {
	if p.Parts != nil {
		l = wire.Listing{Entries: make([]wire.Entry, len(p.Parts)), Complete: true, Warnings: []string{}}
		for i, r := range p.Parts {
			l.Entries[i] = WithPath(wire.Entry{Name: r.Name, Kind: wire.Folder}, below(p.Asked.Path, r.Name))
		}
		return l
	}
	if p.Location == p.Asked {
		return l
	}
	entries, warnings := make([]wire.Entry, 0, len(l.Entries)), make([]string, 0, len(l.Warnings))
	for _, e := range l.Entries {
		if e, is := p.entry(e); is != isUseless {
			entries = append(entries, e)
		}
	}
	for _, warning := range l.Warnings {
		warnings = append(warnings, p.Text(warning))
	}
	useless := len(l.Entries) - len(entries)
	l.Entries, l.Warnings, l.Lost = entries, warnings, p.Text(l.Lost)
	if !p.IsSealed() {
		return l
	}
	slices.SortStableFunc(l.Entries, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
	l.Dead = slices.Clone(l.Dead)
	for i, name := range l.Dead {
		l.Dead[i], _ = p.opened(lastOf(after(p.Path, deep(p.Base))), name, wire.Link)
	}
	if useless > 0 {
		text := fmt.Sprintf("%d entries were left out because their names cannot be used in a path", useless)
		if l.Lost == "" {
			l.Lost = text
		}
		l.Complete, l.Dead, l.Unseen, l.Warnings = false, nil, true, append(l.Warnings, text)
	}
	return l
}

// shownBase is Base as the user sees it: nothing for the root of the connection, or the name of a part.
func (p Place) shownBase() string {
	return cut(p.Asked.Path, deep(p.Asked.Path)-(deep(p.Path)-deep(p.Base)))
}

// Above returns the path that the user sees for something in this place that the engine has made at the server, such as a trash.
func (p Place) Above(path string) string {
	if p.Location == p.Asked {
		return path
	}
	return below(p.Asked.Path, after(path, deep(p.Path)))
}

// Find asks for a thing at each of the places that Forms has returned, and returns the one that has it, with what the server shows there as
// the user sees it. path_not_found comes only if both say so. If both have something, these are a file and a folder with one name, and the
// error is changed. A combine and its parts are there without a question.
//
// An FTP server never says that it has nothing at one of them, only that it does not show it. That is enough if the thing is at the other one.
// The same goes for a server that cannot have one of them, because it is too long: with readable names, only that of a file has an ending.
//
// On a disk of Windows, one of them can be the short name of something else. That is not the thing either, but nothing new can have the name, so it
// is the error if the thing is at none of them.
//
// What a server shows at one of them can be something else: with readable names, a file "report" belongs to somebody else, and "report.bin"
// is no folder but the file "report". That does not count.
func Find(forms []Place, look func(Place) (wire.Entry, error)) (at Place, found wire.Entry, err error) {
	if forms[0].Parts != nil || forms[0].IsPart {
		return forms[0], forms[0].Entry(wire.Entry{Path: forms[0].Path}), nil
	}
	isThere := false
	var missing error
	for _, p := range forms {
		e, err := look(p)
		if err == nil && !p.isAsked(e) {
			err = wire.Errorf(wire.CodePathNotFound, "%q does not exist", p.Path)
		}
		switch {
		case err == nil && isThere:
			return Place{}, wire.Entry{}, wire.Errorf(wire.CodeChanged, "there is a file and a folder with the name %q, and nobody has said which one is meant; give one of them another name with another program first", p.Path)
		case err == nil:
			at, found, isThere = p, p.Entry(e), true
		case wire.CodeOf(err) != wire.CodePathNotFound && !IsUnseen(err) && !IsShort(err) && !errors.Is(p.Error(err), syscall.ENAMETOOLONG):
			return Place{}, wire.Entry{}, err
		case missing == nil || IsUnseen(err) || IsShort(err): // then nobody can say that nothing is there
			missing = err
		}
	}
	if !isThere {
		return Place{}, wire.Entry{}, missing
	}
	return at, found, nil
}

// IsUnseen reports whether the server does not show something, but does not say that it is missing either.
func IsUnseen(err error) bool { return errors.As(err, new(wire.Unseen)) }

// IsShort reports whether something is only found under a name because Windows has given it that one for old programs, see names.ShortName.
func IsShort(err error) bool { return errors.As(err, new(names.ShortName)) }

// isAsked reports whether what the server shows at the place has the name that somebody has asked for.
func (p Place) isAsked(e wire.Entry) bool {
	asked := lastOf(p.Asked.Path)
	if !p.IsSealed() || p.Path == p.Base || names.IsTemporary(asked) {
		return true
	}
	behind := after(p.Path, deep(p.Base))
	shown, is := p.opened(lastOf(cut(behind, deep(behind)-1)), lastOf(e.Path), e.Kind)
	return is == isOpen && names.Key(shown, true) == names.Key(asked, true)
}

// deep returns how many names a path has.
func deep(path string) int {
	if path == "" {
		return 0
	}
	return strings.Count(path, "/") + 1
}

// cut returns the first names of a path, and after what comes behind them.
func cut(path string, names int) string {
	return strings.TrimSuffix(path[:len(path)-len(after(path, names))], "/")
}

func after(path string, names int) string {
	for ; names > 0 && path != ""; names-- {
		_, path, _ = strings.Cut(path, "/")
	}
	return path
}

func lastOf(path string) string { return path[strings.LastIndexByte(path, '/')+1:] }

func above(path string) string { return path[:max(strings.LastIndexByte(path, '/'), 0)] }

// Text returns a text for people with the paths that the user knows in place of those at the server. One about several places needs all of them
// in one call: what it has turned already can look like a path at the server.
func (p Place) Text(text string, others ...Place) string { return textOf(text, append(others, p)...) }

// Error returns an error of a call for this place as the user has to see it: with the paths that they know, also those of the other places of
// the call. If it is about the connection at the server, it names that. Everything that code compares stays: the code, the cause, and what
// is around the wire.Error. An error without one stays as it is, and so does one with ErrDamaged, because that has the paths of the user
// already.
func (p Place) Error(err error, others ...Place) error {
	was, ok := errors.AsType[*wire.Error](err)
	if !ok || errors.Is(err, ErrDamaged) {
		return err
	}
	shown := was
	message := was.Message
	for _, one := range append([]Place{p}, others...) {
		message = one.withShortName(message, err)
	}
	if long := tooLong(was, append([]Place{p}, others...)); long != nil {
		shown = long
	} else if text := p.Text(message, others...); text != was.Message {
		shown = was.WithMessage(text)
	}
	if p.Connection != p.Asked.Connection && isAboutConnection(was.Code) && (was.Details == nil || was.Details.Connection == "") {
		with, details := *shown, wire.Details{}
		if was.Details != nil {
			details = *was.Details
		}
		details.Connection = p.Connection
		with.Details = &details
		shown = &with
	}
	return inPlaceOf(err, was, shown)
}

// withShortName returns the text of an error that has a names.ShortName about the place, with the two names that the user knows. With readable
// names, Text leaves a name alone if nothing says in which folder it is.
func (p Place) withShortName(text string, err error) string {
	short, ok := errors.AsType[names.ShortName](err)
	if !ok || !p.IsSealed() || p.Path == p.Base || lastOf(p.Path) != short.Name {
		return text
	}
	behind := after(p.Path, deep(p.Base))
	long, _ := p.opened(lastOf(cut(behind, deep(behind)-1)), short.Long, "")
	return strings.ReplaceAll(text, short.Error(), names.ShortName{Name: lastOf(p.Asked.Path), Long: long}.Error())
}

// WithText returns an error with another text in its wire.Error, if it has one. Everything that code compares stays.
func WithText(err error, turn func(text string) string) error {
	was, ok := errors.AsType[*wire.Error](err)
	if !ok {
		return err
	}
	shown := was
	if text := turn(was.Message); text != was.Message {
		shown = was.WithMessage(text)
	}
	return inPlaceOf(err, was, shown)
}

// inPlaceOf returns an error that has another wire.Error in place of its own one.
func inPlaceOf(err error, was, shown *wire.Error) error {
	if shown == was {
		return err
	}
	if err == error(was) {
		return shown
	}
	return turned{err, shown}
}

// tooLong returns the error for a name that a server has refused because of its length, or nil. The user sees that one in a folder in which it
// is much shorter, and some servers say only "Bad message" about it. What others say can also mean something else: an FTP server does not show the
// name, and to an SMB server it is invalid. So there it has to be longer than any disk takes. The error is also ENAMETOOLONG, because some
// programs shorten a name if they hear that.
func tooLong(err *wire.Error, places []Place) *wire.Error {
	text, known := strings.ToLower(err.Message), []string{}
	for _, p := range places { // a name that is long enough can have these words in it
		for name := range strings.SplitSeq(strings.ToLower(p.disk+p.Path+"/"+p.Asked.Path), "/") {
			if len(name) >= len("too long") {
				known = append(known, name, strings.ToLower(inQuotes(name)))
			}
		}
	}
	slices.SortStableFunc(known, func(a, b string) int { return len(b) - len(a) }) // the name of a folder is often a part of that of a file
	for _, name := range known {
		text = strings.NewReplacer("/"+name, "/", `"`+name, `"`, "“"+name, "“").Replace(text)
		if len(name) > len("file name too long") { // a shorter one can be what the server says
			text = strings.ReplaceAll(text, name, "")
		}
	}
	isVague := IsUnseen(err) || strings.Contains(text, "object name is invalid") || isInvalidOnWindows(err)
	if !isVague && !errors.Is(err, syscall.ENAMETOOLONG) && !strings.Contains(text, "too long") && !strings.Contains(text, "bad message") && !strings.Contains(text, "fx_bad_message") {
		return nil
	}
	for _, p := range places {
		size := len(lastOf(p.Path))
		if p.IsThere || !p.IsSealed() || size <= 143 { // the least that is known of a server
			continue
		}
		if isVague && p.fitsOnDisks() {
			continue
		}
		advice := "Give it a shorter name."
		if _, longest := p.Names(); size > 255 {
			advice = fmt.Sprintf("Up to %d letters fit, and fewer with letters such as “ş”.", longest)
		}
		return wire.Errorf(wire.CodeBadRequest, "“%s” is too long for an encrypted folder: encrypted it has %d bytes, and this server takes fewer. %s%w", lastOf(p.Asked.Path), size, advice, silent{errors.Join(err, syscall.ENAMETOOLONG)})
	}
	return nil
}

// isInvalidOnWindows reports whether Windows has refused a name. It says ERROR_INVALID_NAME for one that is too long, and for some others.
func isInvalidOnWindows(err error) bool {
	return runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(123))
}

// fitsOnDisks reports whether some disk can have the name of the place. Some count bytes, and others characters in the way of UTF-16.
func (p Place) fitsOnDisks() bool { return len(utf16.Encode([]rune(lastOf(p.Path)))) <= 255 }

func isAboutConnection(code wire.Code) bool {
	switch code {
	case wire.CodeTrustRequired, wire.CodeCodeRequired, wire.CodeRemoteAuthFailed, wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeLocked, wire.CodeWrongVault:
		return true
	}
	return false
}

// turned is an error with something around its wire.Error, such as a queue.Refused.
type turned struct {
	error
	shown *wire.Error
}

func (t turned) Unwrap() error { return t.error }

func (t turned) Is(target error) bool { return errors.Is(t.shown, target) }

func (t turned) As(target any) bool {
	at, ok := target.(**wire.Error)
	if ok {
		*at = t.shown
	}
	return ok
}
