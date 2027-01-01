package imports

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// The codes of the notes that the rules add to those of the readers in the package found.
const (
	runsProgram   = "runs_program"      // it would start a program on this computer
	notEncrypted  = "not_encrypted"     // the way to the server is open to everybody
	readsFile     = "reads_file"        // it reads a file of this computer
	missing       = "missing"           // a value that somebody has to enter
	badKey        = "bad_key"           // a key file that is not there or cannot be read
	usesAgent     = "agent"             // the SSH agent has to have the key
	noFile        = "no_file"           // the file that it reads is not there
	otherAddress  = "other_address"     // it leads to another server than its main address too
	signInLater   = "sign_in_later"     // it comes without a sign-in
	sharedSignIn  = "shared_sign_in"    // the other program has the same one
	wouldBePublic = "would_be_public"   // everybody could read what is uploaded
	otherKey      = "other_server_key"  // the user trusts another key of this server already
	otherSecret   = "other_secret"      // the saved connection has another password or key, which somebody has typed
	otherSignIn   = "other_sign_in"     // it has another sign-in, because a service or somebody has renewed it
	otherSettings = "other_settings"    // the saved connection of this name differs only in how it works
	looksLike     = "looks_like"        // a saved connection is like it but for the sign-in, so it can be another account
	nameTaken     = "name_taken"        // another connection has its name
	sameEntry     = "same_entry"        // the file has the same connection above
	gitServer     = "git_server"        // a server for source code, which lists no files
	hasVariable   = "path_has_variable" // the path can lead to another place here

	onThisComputer = "this_computer"  // a file from somewhere else leads to a folder here
	knownPassword  = "known_password" // the password of an encrypted folder is in a file from somewhere else
	onlyNames      = "only_names"     // only the names are encrypted there
	weakNames      = "weak_names"     // the names are not really encrypted
	noChecksums    = "no_checksums"   // the other program remembers some, and filebridge does not use them
	sourceOnly     = "source_only"    // filebridge only reads there
)

const (
	jumpOption = "jump" // has the id of the connection over which another one goes
	onlyAWay   = "ssh"  // the type of a server that only leads to others
)

func isSSH(typ string) bool { return typ == "sftp" || typ == onlyAWay }

// maxUnknown is how many settings that nobody knows get a note of their own.
const maxUnknown = 20

// entry is one connection of the preview with what no client may see.
type entry struct {
	view    wire.ImportEntry
	name    string            // the label before it got a number
	options map[string]string // as they will be saved; nil if it is blocked
	key     *store.TrustedKey // that of view.ServerKey
	// counts reports whether that key can still be trusted, by the lists of ssh as they are then.
	counts func(*servers) bool
	like   string            // the id of the saved connection that differs only in its settings
	why    []wire.ImportNote // it is blocked
	// What ssh would try for it: these key files, and the other keys of the SSH agent.
	keyFiles  []string
	asksAgent bool
	clean     func(string) string

	through *entry // the server over which this one is reached, or nil
	leads   string // the id of a saved connection that leads to the servers behind this one, or ""
	twin    *entry // the same connection above in the file, or nil
	at      place  // for SSH
	bases   []base // the folders on which it is built
	on      string // where those are, see placesOf
}

// place is where an SSH server is.
type place struct {
	address string // as the store has it with the key of the server
	account string // the same with the names of the users, also on the way there; for a way, it can also be where folders are, see placesOf
}

// nowhere is the way over a connection that is not there. No other one is the same.
var nowhere = place{account: "?"}

// way returns the place over which an entry is reached, or on which it is built.
func (e *entry) way() place {
	if e.through == nil {
		return place{account: e.on}
	}
	return e.through.at
}

// comes reports whether everything on the way to an entry is there or can be taken over as it is.
func (e *entry) comes() bool {
	isMissing := func(way *entry, saved string) bool {
		return saved == "" && (way.view.State != wire.ImportReady || !way.comes())
	}
	return (e.through == nil || !isMissing(e.through, e.through.leads)) &&
		!slices.ContainsFunc(e.bases, func(b base) bool { return b.entry != nil && isMissing(b.entry, b.entry.saved()) })
}

func (e *entry) note(code, field, format string, args ...any) {
	// A secret that is cut in two would not be found any more, so it is shortened at the end.
	message := wire.Shorten(e.clean(fmt.Sprintf(format, args...)))
	e.view.Notes = append(e.view.Notes, wire.ImportNote{Code: code, Field: field, Message: message})
}

func (e *entry) block(code, field, format string, args ...any) {
	e.view.State = wire.ImportBlocked
	e.note(code, field, format, args...)
	e.why = append(e.why, e.view.Notes[len(e.view.Notes)-1])
}

func (e *entry) need(code, field, format string, args ...any) {
	e.view.Needs = append(e.view.Needs, field)
	e.note(code, field, format, args...)
}

func (e *entry) blocked() bool { return e.view.State == wire.ImportBlocked }

// builder makes the entries of one preview.
type builder struct {
	*Service
	keyring
	source   string
	own      bool // the file is at its usual place, and nobody but the user could write it
	saved    []store.Connection
	known    *servers
	labels   labels             // that are taken
	keyFiles map[string]keyFile // many entries share one
	forms    map[string]form    // by type; to compare many entries with many connections needs them often
	clean    func(string) string
	raws     map[string]raw    // by their keys
	made     map[string]*entry // the same, with nil for one that is not ready yet
	entries  []*entry          // so far, in the order of the file, but each one behind those over which it is reached
	ways     map[string]place  // of saved connections, by their ids

	ctx    context.Context
	coming []store.Connection // the entries so far, as they could be saved
	silent map[string]error   // the servers that have not said where a folder is, by the ids of their connections
}

// form is what the rules need to know about the options of a provider.
type form struct {
	classes  map[string]policy.Class
	defaults map[string]string
	choices  map[string][]wire.Choice
	switches map[string]bool // the options that are on or off
	// The names of the options that can have a password in them.
	secrets, urls []string
}

// oneWord returns the value of an option as it is saved. rclone takes several words for a switch that is on, but asks some of its
// questions only for "true".
func (f form) oneWord(name, value string) string {
	if f.switches[name] {
		if on, err := strconv.ParseBool(value); err == nil {
			return strconv.FormatBool(on)
		}
	}
	return value
}

func (b *builder) form(typ string) form {
	f, ok := b.forms[typ]
	if !ok {
		f = form{classes: b.Connections.Classes(typ), defaults: map[string]string{}, choices: map[string][]wire.Choice{}, switches: map[string]bool{}}
		for name, class := range f.classes {
			switch class {
			case policy.Secret:
				f.secrets = append(f.secrets, name)
			case policy.URL:
				f.urls = append(f.urls, name)
			}
		}
		if provider, err := b.Catalog.Provider(typ); err == nil {
			for _, field := range provider.Fields {
				f.defaults[field.Name], f.choices[field.Name] = field.Default, field.Choices
				f.switches[field.Name] = field.Kind == wire.KindBool
			}
		}
		b.forms[typ] = f
	}
	return f
}

// raw is a connection of the other program with all its options in one place.
type raw struct {
	found.Connection
	typ        string // the name that filebridge has for the provider, or ""
	options    map[string]string
	unreadable []string // passwords that are not in the form in which rclone writes them
}

// raw collects the options, and tells the redactor of the preview about the secrets in them.
func (b *builder) raw(c found.Connection, secrets *redact.Redactor) raw {
	r := raw{Connection: c, options: maps.Clone(c.Options)}
	if r.options == nil {
		r.options = map[string]string{}
	}
	maps.Copy(r.options, c.Hidden)
	delete(r.options, "type")
	maps.DeleteFunc(r.options, func(_, value string) bool { return value == "" }) // to rclone it is the same as none
	// rclone does not have the type for a server that only leads to others.
	if typ, ok := b.Catalog.Named(c.Type); ok && (typ != onlyAWay || b.source != wire.ImportRclone) {
		r.typ = typ
		if len(c.Typed) > 0 {
			hidden, err := b.Runtime.ObscureFor(typ, c.Typed, secrets)
			if err != nil { // the readers leave out what no option can have
				hidden = nil
			}
			maps.Copy(r.options, hidden)
		}
		if typ == "koofr" && r.options["provider"] == "" && r.options["endpoint"] == "" {
			r.options["provider"] = "koofr" // as rclone reads an entry from before it had the option
		}
		if typ == crypt {
			for name, value := range r.options {
				r.options[name] = lens.Setting(name, value)
			}
		}
		r.unreadable = b.Runtime.Adopt(typ, r.options, secrets)
	}
	return r
}

// add makes the entry for a connection of the other program, after those for the servers on the way there. Its error is one of
// the store.
func (b *builder) add(key string) (*entry, error) {
	if e, ok := b.made[key]; ok {
		return e, nil
	}
	c, ok := b.raws[key]
	if !ok {
		return nil, nil
	}
	b.made[key] = nil // a reader that leads us in a circle would be wrong
	var through *entry
	if c.Through != "" {
		var err error
		if through, err = b.add(c.Through); err != nil {
			return nil, err
		}
		through = through.first()
	}
	below := make([]*entry, len(c.BuiltOn))
	for i, folder := range c.BuiltOn {
		if folder.Key == "" {
			continue
		}
		one, err := b.add(folder.Key)
		if err != nil {
			return nil, err
		}
		below[i] = one.first()
	}
	e, err := b.entry(c, through, below)
	b.made[key] = e
	return e, err
}

// first returns the first entry of the file for the same connection.
func (e *entry) first() *entry {
	for e != nil && e.twin != nil {
		e = e.twin
	}
	return e
}

// entry decides what becomes of a connection of the other program.
func (b *builder) entry(c raw, through *entry, below []*entry) (*entry, error) {
	e := &entry{options: map[string]string{}, clean: b.clean, through: through, view: wire.ImportEntry{
		Key:     c.Key,
		Type:    c.typ,
		Label:   cleaned(c.Name),
		Root:    c.Root,
		Options: map[string]wire.OptionValue{},
		State:   wire.ImportReady,
		LeadsTo: slices.Clone(c.LeadsTo),
	}}
	e.name = e.view.Label
	if way := e.way().account; way != "" {
		// In a small file, a thousand entries can go the same way over ten servers with very long names.
		sum := sha256.Sum256([]byte(way))
		e.view.Way = hex.EncodeToString(sum[:])
	}
	// Clients take the servers on the way along. One that is not saved itself must not come if another connection leads there.
	if through != nil && (through.leads == "" || through.view.State == wire.ImportKnown) {
		e.view.LeadsTo = append(e.view.LeadsTo, through.view.Key)
	}
	if err := b.fill(e, c, below); err != nil {
		return nil, err
	}
	if e.blocked() {
		// Nothing of it comes, so only the reason matters, and nobody has to keep its secrets.
		e.view.Notes, e.view.Needs, e.view.ServerKey, e.key, e.options = e.why, nil, nil, nil, nil
		e.view.LeadsTo, e.view.BuildsOn, e.bases = slices.Clone(c.LeadsTo), nil, nil
	} else if b.coming = append(b.coming, e.coming()); len(e.view.Needs) > 0 && e.view.State == wire.ImportReady {
		e.view.State = wire.ImportNeeds
	}
	e.view.Suggested = e.view.State == wire.ImportReady && !e.has(sameEntry) && !e.has(otherSettings) && !e.has(gitServer) && !e.has(found.Closed) && e.comes()
	b.entries = append(b.entries, e)
	return e, nil
}

func (e *entry) has(code string) bool {
	return slices.ContainsFunc(e.view.Notes, func(n wire.ImportNote) bool { return n.Code == code })
}

func (b *builder) fill(e *entry, c raw, below []*entry) error {
	for _, n := range c.Notes {
		if n.Blocks {
			e.block(n.Code, n.Field, "%s", n.Message)
		} else {
			e.note(n.Code, n.Field, "%s", n.Message)
		}
	}
	if c.Through != "" {
		b.checkWay(e, c.Through)
	}
	switch {
	case c.Type == "" && !e.blocked():
		e.block(found.Unknown, "", "It does not say what kind of server it is for.")
		return nil
	case c.Type == "":
		return nil
	case c.typ == "":
		e.block(found.Unknown, "", "This version of filebridge does not know the service %q.", c.Type)
		return nil
	}
	if !b.isValue(c.Root) {
		e.block(found.BadValue, "", "Its folder is not valid text.")
		e.view.Root = ""
	}

	pinned := b.keep(e, c)
	for _, n := range c.Lacks {
		// A file from a stranger must not ask for something that is no option, or that no form has.
		if b.canAsk(c.typ, n.Field) && e.lacks(n.Field) {
			e.need(n.Code, n.Field, "%s", n.Message)
		}
	}
	b.keepWords(e, c.Connection)
	b.checkPassword(e)
	b.buildOn(e, c, below)
	b.checkSignIn(e)
	b.checkServers(e)
	if isSSH(c.typ) {
		if e.at = nowhere; !e.blocked() { // or a small file could have a thousand servers one behind the other, each with the names of all before it
			e.at = b.placeOf(c.typ, e.options, e.way())
		}
		b.checkSSH(e, c.Connection)
		if !c.OwnList && !b.computer.hasOwnList(c.options["known_hosts_file"]) {
			if err := b.findServerKey(e, c.KnownAs, pinned); err != nil {
				return err
			}
		}
		if c.typ != onlyAWay && e.options["user"] == "git" {
			e.note(gitServer, "user", "Servers with the user git keep source code, and most of them list no files.")
		}
	}
	b.checkRest(e)
	b.checkAddresses(e)
	b.about(e)
	if !e.blocked() {
		b.compare(e)
	}
	e.view.Options = b.Connections.Show(c.typ, e.options)
	return nil
}

// checkWay says what becomes of the server over which an entry is reached.
func (b *builder) checkWay(e *entry, key string) {
	switch way := e.through; {
	case way == nil:
		e.block(found.Jump, jumpOption, "It is reached through “%s”, which is not in the file.", key)
	case way.blocked():
		e.block(found.Jump, jumpOption, "It is reached through “%s”, which cannot be taken over.", way.view.Label)
	case way.leads != "":
		saved := b.saved[slices.IndexFunc(b.saved, func(c store.Connection) bool { return c.ID == way.leads })]
		e.note(found.Jump, jumpOption, "It is reached through “%s”, which is there already.", saved.Label)
	default:
		e.note(found.Jump, jumpOption, "It is reached through “%s”, which comes along with it.", way.view.Label)
	}
}

// canAsk reports whether somebody can be asked for an option: for a password, an address, or a name with which people sign in.
func (b *builder) canAsk(typ, name string) bool {
	class, known := b.form(typ).classes[name]
	return known && (class == policy.Secret || class == policy.URL || class == policy.Plain) && !policy.RunsOnServer(typ, name)
}

// checkServers refuses a way that filebridge itself would refuse later, so that one entry does not keep all others from being saved. A file of
// filebridge can name anything as the way, and one of ssh only what ssh can do.
func (b *builder) checkServers(e *entry) {
	for _, name := range []string{"host", "socks_proxy", "http_proxy"} {
		if isSSH(e.view.Type) && len(e.options[name]) > mostAddress {
			e.block(found.BadValue, name, "The address in %s is longer than one can be.", name)
		}
	}
	if e.through == nil || e.blocked() {
		return
	}
	if _, canHaveOne := b.form(e.view.Type).classes[jumpOption]; !canHaveOne {
		e.block(found.Jump, jumpOption, "It is reached through “%s”, and filebridge does that only for servers with SFTP.", e.through.view.Label)
		return
	}
	if err := b.Connections.CheckWay(e.coming(), b.coming); err != nil {
		message, _ := asError(err)
		e.block(found.Jump, jumpOption, "%s", message)
	}
}

// Each entry has the addresses of all servers on its way, and their users. A thousand entries can go over one server, so none of them may be
// as long as the file. No name of a server has more than 253 bytes. For users, a hash takes the place of what is longer.
const mostAddress, mostAccount = 1000, 1000

// placeOf returns where the options of an SSH connection lead, over a way or directly.
func (b *builder) placeOf(typ string, options map[string]string, way place) place {
	address, err := b.Runtime.ServerAddress(options)
	if err != nil {
		return nowhere // checkRest says what is wrong
	}
	at := place{address, cmp.Or(options["user"], b.form(typ).defaults["user"]) + "@" + address}
	if way != (place{}) {
		at.address += " via " + way.address
		at.account += " via " + way.account
	}
	if len(at.account) > mostAccount {
		sum := sha256.Sum256([]byte(at.account))
		at.account = hex.EncodeToString(sum[:])
	}
	return at
}

// savedWay returns the place over which a saved connection goes, or on which it is built.
func (b *builder) savedWay(c store.Connection) place {
	id := c.Jump()
	if id == "" {
		return place{account: b.placesOf(savedBases(c))}
	}
	way, ok := b.ways[id]
	if !ok {
		way = nowhere // also if it leads in a circle
		b.ways[id] = way
		if i := slices.IndexFunc(b.saved, func(c store.Connection) bool { return c.ID == id }); i >= 0 {
			way = b.placeOf(b.saved[i].Type, b.saved[i].Options, b.savedWay(b.saved[i]))
			b.ways[id] = way
		}
	}
	return way
}

// keep takes over the options that may come, and notes what happens to the others. It returns the key
// of the server that the other program accepts.
func (b *builder) keep(e *entry, c raw) (pinned ssh.PublicKey) {
	typ, all := c.typ, c.options
	form := b.form(typ)
	classes := form.classes
	pinned = parseKey(c.HostKey)
	unknown := 0
	for _, name := range slices.Sorted(maps.Keys(all)) {
		value := all[name]
		class, known := classes[name]
		if !known {
			class = policy.Classify(policy.Option{Provider: typ, Name: name})
			if class != policy.Denied {
				if unknown++; unknown <= maxUnknown {
					name = shortened(name, connection.MaxLabel)
					e.note(found.LeftOut, name, "%s is left out: %s has no such setting in this version.", name, typ)
				}
				continue
			}
		}
		if !b.isValue(value) {
			e.block(found.BadValue, name, "The value of %s is not valid text, or has a line break in it.", name)
			continue
		}
		if typ == "sftp" && name == "host_keys" && pinned != nil {
			continue
		}
		if name == store.NoteOption {
			note, err := connection.CleanNote(value)
			if err != nil {
				message, _ := asError(err)
				e.note(found.LeftOut, name, "The description is left out: %s.", message)
			}
			e.view.Note = note
			continue
		}
		switch policy.ImportOption(class, typ, name, value) {
		case policy.Keep:
			if slices.Contains(c.unreadable, name) {
				e.need(found.OwnPassword, name, "%s is not written as the other program writes it, so nobody can read it. Enter it here.", name)
				continue
			}
			e.options[name] = form.oneWord(name, value)
			// That ssh uses the keys of the user is no news. The option shows which.
			if class == policy.File && b.source != wire.ImportSSH {
				if typ != "sftp" && b.computer.isGone(value) { // checkSSH says it for a key
					e.note(noFile, name, "It uses the file %s, which is not on this computer.", value)
				} else {
					e.note(readsFile, name, "It uses the file %s on this computer.", value)
				}
				if strings.Contains(value, "$") {
					e.note(hasVariable, name, "The path in %s has a variable, which can have another value for filebridge than in your shell.", name)
				}
			}
		case policy.LeaveOut:
			if policy.MakesPublic(typ, name, value) {
				e.note(wouldBePublic, name, "%s is left out: with %s, everybody on the internet could read what you upload.", name, value)
				continue
			}
			if name == "ask_password" && isOn(value) && all["pass"] == "" {
				e.need(missing, "pass", "The other program asks for the password each time. Enter it here.")
				continue
			}
			e.note(found.LeftOut, name, "%s", whyLeftOut(class, typ, name, value))
		case policy.Block:
			if class == policy.Reference { // the reader has taken out those that filebridge can follow
				e.block(found.BuiltOn, name, "It is built on another connection in a way that filebridge does not know.")
			} else {
				e.block(runsProgram, name, "It can start a program on this computer (%s). filebridge does not do that.", name)
			}
		}
	}
	if unknown > maxUnknown {
		e.note(found.LeftOut, "", "%d more settings that %s does not have are left out.", unknown-maxUnknown, typ)
	}
	return pinned
}

// keepWords takes over what a person has chosen for a connection beside its options.
func (b *builder) keepWords(e *entry, c found.Connection) {
	if c.Note != "" {
		note, err := connection.CleanNote(c.Note)
		if err != nil {
			message, _ := asError(err)
			e.note(found.LeftOut, "", "Its comment is left out: %s.", message)
		}
		e.view.Note = note
	}
	var more int
	if e.view.Groups, more = connection.GroupsOf(c.Folder); more > 0 {
		e.note(found.LeftOut, "", "It is in more groups than a connection can have. %d of them are left out.", more)
	}
	if e.view.Type == onlyAWay {
		return // it has no folders
	}
	if start := b.Connections.FromServer(e.view.Type, c.Start); start != "" {
		var err error
		if b.CheckStart != nil {
			err = b.CheckStart(start)
		}
		if err != nil || !found.Readable(start) || !filepath.IsLocal(filepath.FromSlash(start)) || strings.Contains("/"+start+"/", "//") {
			e.note(found.LeftOut, "", "The folder in which it begins is left out, because filebridge cannot open a folder with this path.")
			start = ""
		}
		e.view.Start = start
	}
	if c.DownloadTo == "" {
		return
	}
	// Whoever chooses this folder can choose one from which this computer starts programs.
	folder, ok := b.Connections.DownloadFolder(b.computer.fromHome(c.DownloadTo))
	switch {
	case !b.own:
		e.note(found.LeftOut, "", "The folder for downloads is left out, because only a file at its usual place can choose one: %s", found.Shown(c.DownloadTo))
	case !ok:
		e.note(found.LeftOut, "", "The folder for downloads is left out, because it is no folder of this computer: %s", found.Shown(c.DownloadTo))
	default:
		e.view.DownloadTo = folder
	}
}

// isGone reports whether a file is not on this computer, for a path that says exactly where it would be.
func (c computer) isGone(path string) bool {
	path = c.expand(path)
	if !filepath.IsAbs(path) || c.elsewhere(path) {
		return false
	}
	_, err := stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func whyLeftOut(class policy.Class, typ, name, value string) string {
	// Neither would be about one certificate: the first takes all of them, and the second every one that somebody has signed.
	if _, option, isGlobal := strings.Cut(name, "."); name == "no_check_certificate" || isGlobal && (option == "no_check_certificate" || option == "ca_cert") {
		if policy.AsksAboutCertificate(typ) {
			return name + " is left out: filebridge always checks the certificate of a server. If this computer does not trust it, filebridge asks you at the first contact, and your answer counts for that certificate and this connection."
		}
		return name + " is left out: filebridge always checks the certificate of a server, and makes no exception for this kind of connection. If this computer does not trust it, add the one who has signed it to those that it trusts."
	}
	switch class {
	case policy.Managed:
		if name == "known_hosts_file" || name == "host_keys" || name == "pin_host_key" || name == "host_key_algorithms" {
			return name + " is left out: filebridge asks you itself about the key of a server."
		}
		return name + " is left out: filebridge decides about that itself."
	case policy.Weakens:
		return name + " is left out: it makes the connection less secure. If the server needs it, the connection will not work."
	case policy.Denied:
		return name + " is left out: it changes settings outside of the connection."
	case policy.Through:
		return name + " is left out: only filebridge has this setting, and it names a connection of filebridge."
	default:
		return fmt.Sprintf("%s is left out: the server would run this command: %s", name, value)
	}
}

// checkSignIn looks after providers where people sign in with a browser.
func (b *builder) checkSignIn(e *entry) {
	if signIn, _ := policy.SignInOf(e.view.Type); !signIn.Browser {
		return
	}
	switch hasToken := e.options["token"] != ""; {
	case hasToken && policy.OneHolder(e.view.Type):
		delete(e.options, "token")
		e.note(signInLater, "token", "Its sign-in stays with the other program, because only one can use it. Sign in after the import.")
	case hasToken:
		e.note(sharedSignIn, "token", "The other program goes on with the same sign-in. If the service refuses it one day, sign in again.")
	case !policy.SignsInOtherwise(e.options):
		e.note(signInLater, "token", "Nobody has signed in with it yet. Sign in after the import.")
	}
}

// isAnybodys reports whether options do not say yet whose account it is: only a sign-in does, and there is none.
func isAnybodys(typ string, options map[string]string) bool {
	signIn, asks := policy.SignInOf(typ)
	return asks && options[signIn.Option] == "" && options["user"] == "" && options["email"] == "" && options["apple_id"] == "" &&
		!policy.SignsInOtherwise(options)
}

func isOn(value string) bool {
	on, err := strconv.ParseBool(value)
	return err == nil && on
}

// checkRest finds everything else that would refuse the connection later.
func (b *builder) checkRest(e *entry) {
	if e.blocked() {
		return
	}
	err := b.Catalog.Validate(e.view.Type, e.whole()) // or the answer would only be what is missing
	if err == nil {
		return
	}
	message, field := asError(err)
	switch {
	case wire.CodeOf(err) == wire.CodeOptionDenied: // everything else that is denied is gone already
		e.block(notEncrypted, field, "%s", message)
	default:
		e.block(found.BadValue, field, "%s", message)
	}
}

// whole returns the options with something in place of what somebody has to enter.
func (e *entry) whole() map[string]string {
	if len(e.view.Needs) == 0 {
		return e.options
	}
	whole := maps.Clone(e.options)
	for _, name := range e.view.Needs {
		whole[name] = "x"
	}
	return whole
}

// checkAddresses names each server beside the main address. A file can come from a stranger, and all of them get
// requests of the connection, some with its password.
func (b *builder) checkAddresses(e *entry) {
	if e.blocked() {
		return
	}
	form := b.form(e.view.Type)
	main := ""
	for _, name := range []string{"host", "url", "endpoint"} {
		if main == "" && e.options[name] != "" {
			main = name
		}
	}
	shown := b.Connections.Show(e.view.Type, e.options)
	for _, name := range slices.Sorted(maps.Keys(e.options)) {
		value, class := e.options[name], form.classes[name]
		if name == main || value == form.defaults[name] || !policy.NamesServer(class, e.view.Type, name) || policy.IsUsualSignIn(e.view.Type, value) {
			continue
		}
		// Where rclone offers a list of names, these are the usual ones of the service.
		if class != policy.URL && slices.ContainsFunc(form.choices[name], func(c wire.Choice) bool { return c.Value == value }) {
			continue
		}
		format := "It leads to %s too (%s)."
		switch {
		case strings.HasSuffix(name, "proxy"):
			format = "It goes by way of the proxy %s (%s)."
		case name == "auth_url" || name == "token_url" || name == "tokenURL":
			format = "Its sign-in goes to an address that is not the usual one: %s (%s)."
		case main == "":
			format = "It leads to %s (%s)."
		}
		address, _, _ := strings.Cut(shown[name].Value, "?") // what follows can be a secret, and does not say where it leads
		e.note(otherAddress, name, format, address, name)
	}
}

// alike are the saved connections that lead to the same place as an entry. Each is nil if there is none.
type alike struct {
	same     *store.Connection // with the same password or sign-in too
	named    *store.Connection // only with the same name
	changed  *store.Connection // with the same name and other settings
	settings []string          // those
	similar  *store.Connection // with another name, so it can be another account
}

// lookUp looks for the saved connections that are like an entry. A connection does not know where it comes from: another field in
// the store would make its file unreadable for older versions.
func (b *builder) lookUp(e *entry) (a alike) {
	for i := range b.saved {
		c := &b.saved[i]
		way := b.savedWay(*c)
		differ, elsewhere := b.difference(e, c.Type, c.Root, c.Options, way)
		switch {
		case elsewhere && policy.Bases(c.Type) != nil && c.Type == e.view.Type && way == e.way(): // only read in another way
			a.similar = c
		case elsewhere:
		case len(differ) > 0:
			if hasName(c.Label, e.name) {
				a.changed, a.settings = c, differ
			}
		case e.lacksUser() && c.Label != e.name: // two people have two folders at one server, and only the name could tell which this is
			a.similar = c
		case b.sameAccount(e, c.Options):
			if a.same == nil {
				a.same = c
			}
		case hasName(c.Label, e.name) && e.view.Type != crypt: // with another password, that would be another one
			a.named = c
		default:
			a.similar = c
		}
	}
	return a
}

// lacksUser reports whether somebody has to enter who signs in.
func (e *entry) lacksUser() bool { return slices.ContainsFunc(e.view.Needs, policy.NamesUser) }

// leadsThere returns the id of a saved connection that leads to the servers behind an entry, or "".
func (b *builder) leadsThere(e *entry, a alike) string {
	if one := cmp.Or(a.same, a.named); one != nil {
		return one.ID
	}
	if isSSH(e.view.Type) {
		// For the servers behind it, its folder and its settings for files do not matter, and it can have no files at all.
		way := *e
		way.view.Type, way.view.Root = onlyAWay, ""
		if a := b.lookUp(&way); a.same != nil || a.named != nil {
			return cmp.Or(a.same, a.named).ID
		}
	}
	return ""
}

// compare says which saved connection an entry is, or which one above it in the file.
func (b *builder) compare(e *entry) {
	a := b.lookUp(e)
	e.leads = b.leadsThere(e, a)
	switch {
	case a.same != nil:
		e.view.State, e.view.SameAs = wire.ImportKnown, a.same.ID
		if isOn(a.same.Options["key_use_agent"]) && !isOn(e.options["key_use_agent"]) {
			e.note(usesAgent, "key_use_agent", "“%s” takes its key from the SSH agent. If that does not work, change its sign-in.", a.same.Label)
		}
		return
	case a.named != nil:
		e.view.State, e.view.SameAs = wire.ImportKnown, a.named.ID
		switch {
		case isAnybodys(e.view.Type, e.options):
		case b.hasOtherSecret(e, a.named.Options): // the password was changed, or there is a key in its place
			differ := b.otherSecrets(e, a.named.Options)
			if i := slices.IndexFunc(differ, func(name string) bool { return b.form(e.view.Type).classes[name] == policy.URL }); i >= 0 {
				e.note(otherSecret, differ[i], "“%s” leads to the same place, but with another password in %s, or none. An address cannot be changed later. To use this one, remove “%[1]s” and import it again.", a.named.Label, differ[i])
			} else {
				e.note(otherSecret, "", "“%s” leads to the same place, but with another password or key, or none.", a.named.Label)
			}
		case isAnybodys(a.named.Type, a.named.Options):
			e.note(otherSignIn, "", "“%s” leads to the same place, but nobody has signed in to it yet.", a.named.Label)
		default:
			e.note(otherSignIn, "", "“%s” leads to the same place and has another sign-in, because the service has renewed it or somebody has signed in again.", a.named.Label)
		}
		return
	case a.similar != nil && e.view.Type == crypt:
		e.note(looksLike, "", "“%s” is the same folder with another password or other settings. At most one of the two opens all files there.", a.similar.Label)
	case a.similar != nil && policy.Bases(e.view.Type) != nil:
		e.note(looksLike, "", "“%s” is the same folder with other settings, so it shows other files.", a.similar.Label)
	case a.similar != nil:
		e.note(looksLike, "", "“%s” is the same but for the sign-in, so this can be another account.", a.similar.Label)
	}
	for _, other := range b.entries {
		// One that lacks something must not stand in for one that has everything.
		if other.blocked() || len(other.view.Needs) > len(e.view.Needs) || e.lacksUser() {
			continue
		}
		if differ, elsewhere := b.difference(e, other.view.Type, other.view.Root, other.options, other.way()); !elsewhere && len(differ) == 0 && b.sameAccount(e, other.whole()) {
			e.twin = other
			e.note(sameEntry, "", "It is the same as “%s” above.", other.view.Label)
			break
		}
	}
	if e.view.Label = b.labels.free(e.name); a.changed != nil {
		e.like = a.changed.ID
		text := "“%s” leads to the same place, but has other settings: %s."
		if b.hasOtherSecret(e, a.changed.Options) {
			text += " Its password or key is another one too."
		}
		e.note(otherSettings, "", text, a.changed.Label, strings.Join(a.settings, ", "))
	} else if i := slices.IndexFunc(b.saved, func(c store.Connection) bool { return c.Label == e.name }); i >= 0 && a.similar != &b.saved[i] {
		e.note(nameTaken, "", "Another connection has the name “%s” and leads elsewhere.", e.name)
	}
}

// sameAccount reports whether an entry has the same password or sign-in as other options for the same place.
func (b *builder) sameAccount(e *entry, options map[string]string) bool {
	typ := e.view.Type
	if isSSH(typ) {
		typedByHand := slices.ContainsFunc(e.view.Notes, func(n wire.ImportNote) bool { return n.Code == found.OwnPassword && n.Field == "pass" })
		key, password := usesKey(e.options), e.options["pass"] != "" || typedByHand
		otherKey, otherPassword := usesKey(options), options["pass"] != ""
		if key != password && otherKey != otherPassword && key != otherKey {
			return false // one has only a key, and the other one only a password
		}
	}
	return !isAnybodys(typ, e.options) && !isAnybodys(typ, options) && len(b.otherSecrets(e, options)) == 0
}

// otherSecrets returns the secrets in which an entry differs from other options for the same place. What one side lacks
// counts only if they have none in common: one of the two is for everybody then, or signs in in another way.
func (b *builder) otherSecrets(e *entry, options map[string]string) []string {
	typ, whole := e.view.Type, e.whole()
	differ := b.Runtime.OtherSecrets(typ, e.options, options)
	if typ == crypt { // without the second password, the first one is another key
		for _, name := range []string{"password", "password2"} {
			if (whole[name] == "") != (options[name] == "") {
				differ = append(differ, name)
			}
		}
		return differ
	}
	for _, name := range b.form(typ).urls {
		_, one := policy.SplitURL(e.options[name])
		if _, other := policy.SplitURL(options[name]); one != other {
			differ = append(differ, name)
		}
	}
	if len(differ) > 0 || isSSH(typ) { // for which sameAccount has a rule of its own
		return differ
	}
	signIn, _ := policy.SignInOf(typ)
	for _, name := range b.form(typ).secrets {
		has, otherHas := whole[name] != "", options[name] != ""
		if !has && !otherHas || name != signIn.Option && isRenewed(typ, name, options) {
			continue
		}
		if has && otherHas {
			return nil
		}
		differ = append(differ, name)
	}
	return differ
}

// hasOtherSecret reports whether other options for the same place have another password or key than an entry, and not only
// another sign-in.
func (b *builder) hasOtherSecret(e *entry, options map[string]string) bool {
	typ := e.view.Type
	if isSSH(typ) {
		return !b.sameAccount(e, options)
	}
	return slices.ContainsFunc(b.otherSecrets(e, options), func(name string) bool { return !isRenewed(typ, name, options) })
}

// isRenewed reports whether a secret can become another one without a new password: a sign-in gives it, or rclone writes it.
// The secret of a client goes with its id, but where a program signs in itself, it is the password.
func isRenewed(typ, name string, options map[string]string) bool {
	signIn, asks := policy.SignInOf(typ)
	return asks && name == signIn.Option || policy.WrittenBack(typ, name) != policy.ByUser ||
		signIn.Browser && name == "client_secret" && !isOn(options["client_credentials"])
}

// usesKey reports whether an SFTP connection signs in with a key.
func usesKey(options map[string]string) bool {
	return options["key_file"] != "" || options["key_pem"] != "" || isOn(options["key_use_agent"])
}

// difference compares all options that are no secrets. It returns the settings that differ, or that the two do not lead to
// the same place. way is the one of the other options: two ids say nothing, but where they lead does.
func (b *builder) difference(e *entry, typ, root string, options map[string]string, way place) (settings []string, elsewhere bool) {
	if e.view.Type == onlyAWay && isSSH(typ) {
		typ, root = onlyAWay, "" // a server with files leads to others too, and whoever only leads to others has no folder
	}
	if typ != e.view.Type || root != e.view.Root || way.account != e.way().account {
		return nil, true
	}
	// An address that somebody has to enter can be any other one too.
	if slices.ContainsFunc(e.view.Needs, func(name string) bool {
		class := b.form(typ).classes[name]
		return class != policy.Secret && !policy.NamesUser(name) && policy.SaysWhere(class, typ, name)
	}) {
		return nil, true
	}
	// A sign-in can end with the choice of a folder, so an entry without one does not lead elsewhere because of that.
	open := isAnybodys(typ, e.options)
	// ssh tries several keys, and which of them an import takes depends on what the agent has at the time.
	triesKey := slices.ContainsFunc(e.keyFiles, func(path string) bool { return b.sameValue(typ, "key_file", path, options["key_file"]) })
	for _, some := range []map[string]string{e.options, options} {
		for name := range some {
			switch one := e.options[name]; {
			case typ == crypt && !b.counts(name, e.options["filename_encryption"]):
			case slices.Contains(e.view.Needs, name): // the user in a file without names, for which the callers have rules of their own
			case name == "client_id" && one != options[name] && (isOn(e.options["client_credentials"]) || isOn(options["client_credentials"])):
				return nil, true // it says who signs in, and not only which program asks
			case b.sameValue(typ, name, one, options[name]), open && one == "" && policy.TellsApart(name):
			case triesKey && (name == "key_file" || name == "pubkey_file"):
			case policy.SaysWhere(b.form(typ).classes[name], typ, name):
				return nil, true
			case !slices.Contains(settings, name):
				settings = append(settings, name)
			}
		}
	}
	slices.Sort(settings)
	return settings, false
}

// counts reports whether a setting of an encrypted folder changes anything if its names are written in a certain way.
func (b *builder) counts(name, names string) bool {
	names = cmp.Or(names, b.form(crypt).defaults["filename_encryption"])
	switch name {
	case "suffix":
		return names == "off"
	case "directory_name_encryption":
		return names != "off"
	case "filename_encoding":
		return names == "standard"
	}
	return true
}

func (b *builder) sameValue(typ, name, one, other string) bool {
	if one == other {
		return true
	}
	form := b.form(typ)
	class := form.classes[name]
	one, other = form.oneWord(name, one), form.oneWord(name, other)
	if one == other || class == "" || class == policy.Secret || class == policy.Through || name == store.NoteOption || policy.RunsOnServer(typ, name) {
		return true
	}
	if signIn, _ := policy.SignInOf(typ); signIn.Browser && name == "client_id" { // it says which program asks
		return true
	}
	oneLacks := one == "" || other == ""
	switch policy.WrittenBack(typ, name) {
	case policy.Passing:
		return true
	case policy.Lasting:
		if oneLacks {
			return true
		}
	}
	if isSSH(typ) {
		switch name {
		case "key_use_agent": // the user can have chosen it in an earlier import
			return true
		case "key_file", "pubkey_file": // a key says how to sign in, and it can be made later
			if oneLacks {
				return true
			}
		}
	}
	one, other = cmp.Or(one, form.defaults[name]), cmp.Or(other, form.defaults[name])
	switch {
	case class == policy.File:
		return filepath.Clean(b.computer.expand(one)) == filepath.Clean(b.computer.expand(other))
	case policy.NamesServer(class, typ, name):
		if class == policy.URL { // otherSecrets compares the passwords in them
			one, _ = policy.SplitURL(one)
			other, _ = policy.SplitURL(other)
		}
		return policy.SameServer(one, other)
	}
	return one == other
}

// lacks reports whether a value is neither there nor already asked for.
func (e *entry) lacks(name string) bool {
	return e.options[name] == "" && !slices.Contains(e.view.Needs, name)
}

// findServerKey looks for the key of the server among those that the user has approved for the other
// program or for ssh. A key that filebridge trusts already stays.
func (b *builder) findServerKey(e *entry, knownAs string, pinned ssh.PublicKey) error {
	if e.blocked() || e.at.address == "" {
		return nil // checkRest says what is wrong
	}
	address, accepts := e.at.address, pinned
	if !b.own { // in a file from a stranger, both could make another server pass for one of the user
		knownAs, accepts = "", nil
	}
	host, port := "", ""
	// With a proxy, the address has more parts, and behind that the same name can be another server. ssh does not tell them apart
	// behind a server either. But in the user's own file it is the same server as for ssh, which has checked its key there.
	itself, _, _ := strings.Cut(address, " via ")
	if h, p, err := net.SplitHostPort(itself); err == nil && (itself == address || e.through != nil && b.own) {
		if host, port = h, p; knownAs != "" {
			host, port = strings.ToLower(knownAs), "22" // ssh looks for such a name without the port
		}
	}
	key, refused := b.known.offer(host, port, accepts)
	if !b.own && pinned != nil && (key == nil || !sameKey(key, pinned)) {
		refused = "only a file at its usual place can say which key a server has"
	}
	ours, isTrusted, err := b.Store.TrustedKey(address)
	if err != nil {
		return err
	}
	if refused != "" && !isTrusted {
		if key == nil {
			refused += ". filebridge asks you when it sees the one of the server"
		}
		e.note(found.LeftOut, "host_keys", "host_keys is left out: %s.", refused)
	}
	if key == nil {
		return nil
	}
	one := trusted(address, key)
	switch {
	case !isTrusted:
		e.key = &one
		e.counts = func(s *servers) bool { return s.counts(host, port, key, accepts) }
		e.view.ServerKey = &wire.ImportKey{Address: address, KeyType: key.Type(), Fingerprint: ssh.FingerprintSHA256(key)}
	case ours.Key != one.Key:
		e.note(otherKey, "", "You have approved another key for the server %s in filebridge than for the other program. The one of filebridge stays.", address)
	}
	return nil
}

// settleKeys takes the offers for a server back if they differ, for example because each entry has a HostKeyAlias of its own.
// Only one of them could be trusted.
func (b *builder) settleKeys() {
	first, differ := map[string]string{}, map[string]bool{}
	for _, e := range b.entries {
		if e.key != nil {
			if first[e.key.Address] == "" {
				first[e.key.Address] = e.key.Key
			}
			differ[e.key.Address] = differ[e.key.Address] || first[e.key.Address] != e.key.Key
		}
	}
	for _, e := range b.entries {
		if e.key != nil && differ[e.key.Address] {
			e.note(found.LeftOut, "", "The file has several keys for the server %s. filebridge asks you when it sees the one of the server.", e.key.Address)
			e.key, e.view.ServerKey = nil, nil
		}
	}
}

// labels are the names that are taken.
type labels map[string]bool

func labelsOf(saved []store.Connection) labels {
	l := make(labels, len(saved))
	for _, c := range saved {
		l[c.Label] = true
	}
	return l
}

// free returns the label, with a number if it is taken.
func (l labels) free(label string) string {
	one := label
	for n := 2; l[one]; n++ {
		one = numbered(label, n)
	}
	l[one] = true
	return one
}

func numbered(label string, n int) string {
	number := fmt.Sprintf(" (%d)", n)
	return shortened(label, connection.MaxLabel-len(number)) + number
}

// hasName reports whether a label is the name, or the name with a number behind it.
func hasName(label, name string) bool {
	if label == name {
		return true
	}
	number := label[strings.LastIndexByte(label, '(')+1:]
	n, err := strconv.Atoi(strings.TrimSuffix(number, ")"))
	return err == nil && n > 1 && label == numbered(name, n)
}

// cleaned makes a label of any name.
func cleaned(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	if name = shortened(strings.TrimSpace(name), connection.MaxLabel); name == "" {
		return "Without a name"
	}
	return name
}

func shortened(text string, most int) string {
	if r := []rune(text); len(r) > most {
		return strings.TrimSpace(string(r[:most]))
	}
	return text
}

// isValue reports whether a value can be one of an option. In a file of rclone, no value has a line break. In the files of the others, one
// could bring a second command along for a server that takes a command in each line, such as one with FTP.
func (b *builder) isValue(value string) bool {
	return isText(value) && (!hasSites(b.source) || found.Readable(value))
}

// isText reports whether the store can keep a value.
func isText(value string) bool { return utf8.ValidString(value) && !strings.ContainsRune(value, 0) }
