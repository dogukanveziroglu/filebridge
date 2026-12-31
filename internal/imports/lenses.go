package imports

import (
	"cmp"
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about connections that are built on folders of others, such as an encrypted folder. See docs/design/lenses.md, "The import".

const crypt = "crypt" // the type of an encrypted folder

// base is a folder on which an entry is built.
type base struct {
	entry      *entry // whose connection has it, or nil
	connection string // the id of the saved one if entry is nil
	path, name string
}

// saved returns the id of a connection that shows the same files as an entry, or "".
func (e *entry) saved() string {
	if e.view.State == wire.ImportKnown {
		return e.view.SameAs
	}
	return e.like
}

// patience is how long a server may need to say where a folder is.
const patience = 15 * time.Second

// buildOn finds the folders on which an entry is built. below are the entries that have them, in the same order, with nil for this computer
// and for one that leads back to this entry.
func (b *builder) buildOn(e *entry, c raw, below []*entry) {
	if policy.Bases(c.typ) == nil || e.blocked() {
		return
	}
	if len(c.BuiltOn) == 0 {
		e.block(found.BuiltOn, "", "It does not say on which folder it is built.")
		return
	}
	e.view.LeadsTo = nil
	for i, folder := range c.BuiltOn {
		one := base{entry: below[i], path: folder.Path, name: folder.Name}
		label := ""
		switch {
		case one.entry != nil:
			label = one.entry.view.Label
		case folder.Key != "":
			e.block(found.BuiltOn, "", "It is built on “%s”, which leads back to it.", folder.Key)
			return
		}
		switch {
		case folder.Key == "":
			one.connection = wire.LocalID
		case one.entry.blocked():
			e.block(found.BuiltOn, "", "It is built on “%s”, which cannot be taken over.", label)
			return
		case one.entry.view.Type == "local": // for rclone, such an entry has no folder in which it begins
			if !filepath.IsAbs(one.path) {
				e.block(found.BuiltOn, "", "It is built on “%s” with a folder that depends on where rclone runs. Write the whole path of the folder into the entry, and read the file again.", label)
				return
			}
			one.path = b.Runtime.DiskPath(path.Clean(one.path), one.entry.options["encoding"]) // the built-in connection has none
			one.entry, one.connection = nil, wire.LocalID
		case strings.HasPrefix(one.path, "/"):
			if !b.fromTheTop(e, &one, label) {
				return
			}
		}
		if one.entry == nil && names.HasDrives {
			path, ok := names.InBuiltIn(one.path, true)
			if !ok {
				e.block(found.BuiltOn, "", "It is built on the folder %s, which is on no drive of this computer. For a shared folder of another one, make a connection of the type SMB.", one.path)
				return
			}
			one.path = path
		}
		isBucket := one.entry != nil && policy.TopOf(one.entry.view.Type) == "bucket"
		if isBucket && strings.Contains(strings.Trim(one.path, "/"), "//") {
			e.block(found.BuiltOn, "", "There is a folder without a name in its path in “%s”, which filebridge cannot open.", label)
			return
		}
		inside := path.Join(".", strings.TrimLeft(one.path, "/"))
		if inside == ".." || strings.HasPrefix(inside, "../") {
			e.block(found.BuiltOn, "", "It leads out of the folder in which “%s” begins. Write the whole path of the folder into the entry, and read the file again.", label)
			return
		}
		if one.entry != nil && mayBeDots(one.entry.view.Type, folder.Path) {
			e.block(found.BuiltOn, "", "Its path in “%s” has “.” or “..” in it, and rclone can have made a folder with that name. If your files are in one that is called “．” or “．．”, move them into another one first. Then write the path of the folder without such names into the entry, and read the file again.", label)
			return
		}
		if one.path = inside; inside == "." {
			one.path = ""
		}
		b.see(e, one)
	}
	e.on = b.placesOf(e.bases)
	b.checkBases(e)
}

// mayBeDots reports whether rclone can have made a folder with the name “.” or “..” for a path in a connection of a type. On a disk, and
// behind a connection that is built on another one, it leaves them out. For a server and in an encrypted folder it does that only if something
// follows the colon.
func mayBeDots(typ, folder string) bool {
	isDots := func(name string) bool { return name == "." || name == ".." }
	switch hasDots := slices.ContainsFunc(strings.Split(folder, "/"), isDots); typ {
	case "ftp", "smb", "webdav": // here it always does, but it cannot open every path that ends with one
		return hasDots && isDots(path.Base(folder))
	default:
		return hasDots && (policy.Bases(typ) == nil || typ == crypt)
	}
}

// see adds a folder to those of an entry, and to what the user sees of it.
func (b *builder) see(e *entry, one base) {
	e.bases = append(e.bases, one)
	view := wire.ImportFolder{Path: one.path, Name: one.name}
	switch {
	case one.entry != nil:
		view.Entry = one.entry.view.Key
		// Clients take the entries below along. One must not come if a saved connection shows the same files.
		if key := view.Entry; (one.entry.like == "" || one.entry.view.State == wire.ImportKnown) && !slices.Contains(e.view.LeadsTo, key) {
			e.view.LeadsTo = append(e.view.LeadsTo, key)
		}
	case !b.own:
		e.note(onThisComputer, "", "It leads to the folder %s of this computer.", names.OnThisComputer(one.path))
	}
	e.view.BuildsOn = append(e.view.BuildsOn, view)
}

// fromTheTop finds the folder of a path that begins with a slash, and reports whether it could. At an SFTP or FTP server that is a path from
// the top, and the connection begins in a folder of the user, so only the server knows whether the one is in the other. A second connection
// is only for a folder that is not: through two that show the same files, a delete in one would not see what was deleted through the other.
func (b *builder) fromTheTop(e *entry, one *base, label string) bool {
	typ := one.entry.view.Type
	switch {
	case typ == "http", policy.Bases(typ) != nil:
		e.block(found.BuiltOn, "", "Its path in “%s” begins with a slash, and can be another one than without it. If it is the same folder, write it without the slash into the entry, and read the file again.", label)
		return false
	case typ != "sftp" && typ != "ftp":
		return true // the slash means nothing there
	case one.entry.saved() == "":
		e.block(found.BuiltOn, "", "It is built on the folder %s at the server of “%s”, and only the server can say where that is. Import “%[2]s” first and check that it works. Then read the file again.", one.path, label)
		return false
	}
	begin, written, err := b.begins(one.entry.saved(), path.Clean(one.path)) // rclone sends no dots over FTP, and a server can see a link before “..”
	if err != nil {
		message, _ := asError(err)
		e.block(found.BuiltOn, "", "It is built on the folder %s at the server of “%s”, and the server has not said where that is: %s. Check that connection, and read the file again.", one.path, label, strings.TrimSuffix(message, "."))
		return false
	}
	if rest, isIn := strings.CutPrefix(strings.TrimSuffix(written, "/")+"/", strings.TrimSuffix(begin, "/")+"/"); isIn {
		one.path = strings.Trim(rest, "/")
		return true
	}
	top, err := b.fromTop(one.entry)
	if err != nil || top == nil || top.blocked() {
		e.block(found.BuiltOn, "", "It is built on the folder %s at the server of “%s”, which that connection does not show.", one.path, label)
		return false
	}
	one.entry, one.path = top, strings.Trim(written, "/")
	return true
}

// begins is Runtime.Begins, but a server that does not answer is asked only once.
func (b *builder) begins(id, absolute string) (begin, written string, err error) {
	if err := b.silent[id]; err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(b.ctx, patience)
	defer cancel()
	begin, written, err = b.Runtime.Begins(ctx, id, absolute)
	if code := wire.CodeOf(err); err != nil && code != wire.CodePathNotFound && code != wire.CodeRemoteDenied {
		b.silent[id] = err
	}
	return begin, written, err
}

// fromTop returns the entry for a second connection to the server of an entry, which begins at the top there. All that need it share one.
func (b *builder) fromTop(e *entry) (*entry, error) {
	for e.twin != nil {
		e = e.twin
	}
	c := b.raws[e.view.Key]
	c.Key, c.Name, c.Root = c.Key+" (/)", c.Name+" (/)", "/"
	for b.raws[c.Key].options != nil && b.raws[c.Key].Root != "/" { // the file can have an entry with this name
		c.Key += "'"
	}
	b.raws[c.Key] = c
	return b.add(c.Key)
}

// checkBases refuses what filebridge itself would refuse later, so that one entry does not keep all others from being saved.
func (b *builder) checkBases(e *entry) {
	c := e.coming()
	err := b.Connections.CheckBases(c, b.coming)
	if err == nil {
		err = b.mayBuildIn(b.ctx, c.BuildsOn, b.coming)
	}
	if err != nil {
		message, _ := asError(err)
		e.block(found.BuiltOn, "", "%s", message)
	}
}

// mayBuildIn asks MayBuildOn about some folders, also for where those are that lie in connections which are not saved yet, together.
func (s *Service) mayBuildIn(ctx context.Context, folders []wire.Reference, together []store.Connection) error {
	if s.MayBuildOn == nil {
		return nil
	}
	for _, r := range s.Connections.Below(folders, together) {
		if _, err := s.MayBuildOn(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// coming returns an entry as it could be saved, with an id that no saved connection has.
func (e *entry) coming() store.Connection {
	c := store.Connection{ID: "entry " + e.view.Key, Label: e.view.Label, Type: e.view.Type, Root: e.view.Root, Options: map[string]string{}}
	if e.through != nil {
		c.Options[jumpOption] = cmp.Or(e.through.leads, "entry "+e.through.view.Key)
		whole := e.whole()
		for _, name := range []string{"socks_proxy", "http_proxy"} { // nobody goes both ways
			c.Options[name] = whole[name]
		}
	}
	for _, one := range e.bases {
		r := wire.Reference{Connection: one.connection, Path: one.path, Name: one.name}
		if one.entry != nil {
			if r.Connection = one.entry.saved(); r.Connection == "" {
				r.Connection = "entry " + one.entry.view.Key
			}
		}
		c.BuildsOn = append(c.BuildsOn, r)
	}
	return c
}

// checkPassword is about the password of an encrypted folder, without which rclone cannot use the entry either.
func (b *builder) checkPassword(e *entry) {
	if e.view.Type != crypt {
		return
	}
	for _, name := range []string{"password", "password2"} {
		if b.Runtime.IsEmptySecret(crypt, name, e.options[name]) {
			e.block(found.BadValue, name, "The password in %s is empty, so everybody could open what is written with it.", name)
		}
	}
	if e.lacks("password") {
		e.need(missing, "password", "The entry has no password. Enter it here.")
	}
}

// about says what a user should know about a connection that is built on another one.
func (b *builder) about(e *entry) {
	switch {
	case e.blocked():
	case e.view.Type == crypt:
		if isOn(e.options["no_data_encryption"]) {
			what := "Only the names are encrypted there."
			if names := e.options["filename_encryption"]; names != "" && names != "standard" {
				what = "Nothing is encrypted there."
			}
			e.note(onlyNames, "no_data_encryption", "%s Everybody who can read that folder can read the files.", what)
		}
		if e.options["filename_encryption"] == "obfuscate" {
			e.note(weakNames, "filename_encryption", "Its names are only disguised, and anybody can undo that.")
		}
		if !b.own && e.options["password"] != "" {
			e.note(knownPassword, "", "Whoever has made this file knows the password.")
		}
	case e.view.Type == "hasher":
		e.note(noChecksums, "", "What rclone remembers about checksums is not used. The folder is shown as it is.")
	case policy.IsReadOnly(e.view.Type):
		e.note(sourceOnly, "", "filebridge only reads there, because a file can be in several places. Write to the folders on which it is built.")
	}
}

// placesOf says for a comparison where folders are: through all connections that only give another name to one.
func (b *builder) placesOf(bases []base) string {
	var all strings.Builder
	for _, one := range bases {
		all.WriteString(one.name + "\x00" + b.placeBelow(one, 0) + "\x00")
	}
	return all.String()
}

func (b *builder) placeBelow(one base, depth int) string {
	id := one.connection
	var next []base
	if one.entry != nil {
		if id = one.entry.saved(); id == "" {
			id, next = "entry "+one.entry.view.Key, one.entry.bases
		}
	}
	typ := ""
	switch i := slices.IndexFunc(b.saved, func(c store.Connection) bool { return c.ID == id }); {
	case next != nil:
		typ = one.entry.view.Type
	case i >= 0:
		typ, next = b.saved[i].Type, savedBases(b.saved[i])
	}
	if depth <= lens.Most && len(next) > 0 {
		inside := one.path
		switch {
		case typ == "combine" && inside != "":
			part, rest, _ := strings.Cut(inside, "/")
			next, inside = slices.DeleteFunc(slices.Clone(next), func(b base) bool { return b.name != part }), rest
		case typ != "alias" && typ != "hasher":
			next = nil
		}
		if len(next) == 1 {
			below := next[0]
			below.path = strings.Trim(below.path+"/"+inside, "/")
			return b.placeBelow(below, depth+1)
		}
	}
	return id + "\x00" + one.path
}

func savedBases(c store.Connection) (all []base) {
	for _, r := range c.BuildsOn {
		all = append(all, base{connection: r.Connection, path: r.Path, name: r.Name})
	}
	return all
}

// base returns the id of the connection on which others are built: the one that shows the same files already, the one that is chosen, or one
// that comes along. If the user takes one that is there once more, that one counts.
func (t *taking) base(one base) (string, error) {
	if one.entry == nil {
		return one.connection, nil
	}
	return t.comesAs(one.entry, one.entry.saved())
}
