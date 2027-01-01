package engine

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// through leads every call for a place in a connection that is built on another one to the connection whose server has it. It turns what
// goes down, and turns back what comes from there. Whoever asks for files in this package asks it, and it asks ownFiles. So that sees the
// real place on the disk, also behind three lenses, and nobody gets past it to the places of the engine. See docs/design/lenses.md.
//
// For every other connection it hands on what it has got.
type through struct {
	own     *ownFiles // not embedded, so that a new method does not get past the lenses unseen
	objects objects
	content content
	infos   infos
	looks   looks
	heads   heads
	vaults  *inVaults // is behind own and the others, for every place at which the lenses end
	*lens.Table
}

// content reads a whole file for a function, with the rules of SHA256.
type content interface {
	Read(ctx context.Context, at wire.Location, seen wire.Entry, read func(content io.Reader) error) error
}

// infos says what is known about one thing, see transfer.Files.
type infos interface {
	Info(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error)
}

// looks is what only rcl.Runtime can say about encrypted folders.
type looks interface {
	MayChange(ctx context.Context, at wire.Location, seals bool) error
	ListOf(ctx context.Context, p lens.Place, l wire.Listing) (wire.Listing, error)
	ErrorAt(ctx context.Context, err error, places ...lens.Place) error
	Lenses() *lens.Table
}

var (
	_ servers      = (*through)(nil)
	_ objects      = (*through)(nil)
	_ queue.Places = (*through)(nil)
)

func newThrough(own *ownFiles, files disks, l looks) *through {
	table := l.Lenses()
	table.WithoutLinks = func(at wire.Location) wire.Location {
		ctx, cancel := context.WithTimeout(context.Background(), own.patience)
		defer cancel()
		return own.withoutLinks(ctx, at)
	}
	inVaults := withVaults(files, own.store)
	own.files = inVaults
	inVaults.around = &through{own: own, objects: inVaults, content: inVaults, infos: inVaults, looks: l, vaults: inVaults, Table: table}
	return inVaults.around
}

// find returns the place of something whose kind nobody knows: the one of its two that has it. If its name can be written in only one way,
// it asks no server, so nothing need be there.
func (t *through) find(ctx context.Context, at wire.Location) (lens.Place, error) {
	forms, err := t.Forms(ctx, at)
	if err != nil || len(forms) == 1 {
		return first(forms), err
	}
	p, _, err := t.looksAt(ctx, forms...)
	if err != nil {
		return forms[0], t.errorAt(ctx, err, forms...)
	}
	return p, nil
}

// looksAt is findAt with ownFiles.Look.
func (t *through) looksAt(ctx context.Context, forms ...lens.Place) (lens.Place, wire.Entry, error) {
	return t.findAt(ctx, forms, t.own.Look)
}

// findAt is lens.Find for the places from Forms. If an object store has a file and a folder with one name, a look shows only the folder. Where
// a file would be, that is something else to the user: "report.bin" and not "report". So the file is asked for by itself, and nobody knows its
// time then.
func (t *through) findAt(ctx context.Context, forms []lens.Place, look func(context.Context, wire.Location) (wire.Entry, error)) (lens.Place, wire.Entry, error) {
	return lens.Find(forms, func(p lens.Place) (wire.Entry, error) {
		e, err := look(ctx, p.Location)
		if err != nil || e.Kind != wire.Folder || len(forms) == 1 || p.Location != forms[0].Location {
			return e, err
		}
		isThere, size, err := t.fileAt(ctx, p.Location)
		if isThere {
			e.Kind, e.Size, e.MTime = wire.File, size, nil
		}
		if errors.Is(err, errors.ErrUnsupported) {
			err = nil
		}
		return e, err
	})
}

// fileAt says whether an object store has a file at a place, and its size there if that is known. It is one question, and a look would read all
// names beside it. The error is errors.ErrUnsupported for everything else.
func (t *through) fileAt(ctx context.Context, at wire.Location) (isThere bool, stored *int64, err error) {
	switch size, err := t.objects.Size(ctx, at, wire.File, wire.OperationCopy); {
	case err != nil && wire.CodeOf(err) == wire.CodePathNotFound:
		return false, nil, nil
	case err != nil:
		return false, nil, err
	case size.Way == wire.WayNone: // it was not asked, because of an option of the connection
		return false, nil, errors.ErrUnsupported
	case size.Refused != nil: // it is archived, for example
		return true, nil, nil
	default:
		return size.Objects > 0, &size.Bytes, nil
	}
}

func first(forms []lens.Place) lens.Place {
	if len(forms) == 0 {
		return lens.Place{}
	}
	return forms[0]
}

// place returns the place of something of a kind. If nobody knows the kind, or for a link, it is that of find.
func (t *through) place(ctx context.Context, at wire.Location, kind wire.EntryKind) (lens.Place, error) {
	if kind == wire.File || kind == wire.Folder {
		return t.Below(ctx, at, kind)
	}
	return t.find(ctx, at)
}

// errorAt returns the error of a call for some places as the user has to see it, or nil. The first one is that to which it belongs.
func (t *through) errorAt(ctx context.Context, err error, places ...lens.Place) error {
	if err == nil {
		return nil
	}
	return t.blame(places[0].Asked, t.looks.ErrorAt(ctx, err, places...))
}

// blame says for the queue which connection has the wrong password or is a locked vault, because no server has refused anything. rclone opens a union with all that is
// below it. No step goes through an encrypted folder there, so it is the union that waits, and only the details name the folder.
func (t *through) blame(at wire.Location, err error) error {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeWrongPassword && e.Code != wire.CodeLocked && e.Code != wire.CodeWrongVault {
		return err
	}
	id := at.Connection
	if e.Details != nil {
		id = cmp.Or(e.Details.Connection, id)
	}
	if !slices.Contains(t.Depends(at), id) && t.readOnly(at) != nil {
		id = t.serverAt(at)
	}
	return &queue.ConnectionError{Connection: id, Err: err}
}

// mayChange is asked before every call that changes something. After its error, nothing has happened: cannot_write is a refusal that lasts,
// and wrong_password goes away as a refused sign-in does. Only after it has said yes, nobody can enter another password any more. So a place
// that was worked out before has to be worked out once more, or something could be written with a password that is given up.
func (t *through) mayChange(ctx context.Context, at wire.Location, seals bool) error {
	err := t.readOnly(at, inside(ctx)...)
	if err == nil {
		err = t.looks.MayChange(ctx, at, seals)
	}
	if wire.CodeOf(err) == wire.CodeCannotWrite && err != nil {
		return &queue.Refused{Err: err, Lasting: true}
	}
	return t.blame(at, err)
}

// readOnly returns cannot_write for a place at which filebridge only reads: see policy.IsReadOnly, and a vault of Cryptomator at a server that gives
// nothing another name. That is so too for what is past a vault, through the connection of its server. Only the steps of the vault itself may change
// something there, and inside has the ids of these.
func (t *through) readOnly(at wire.Location, inside ...string) error {
	for _, id := range t.Depends(at) {
		if c, isVault := t.vaults.vault(id); isVault && !t.vaults.canRename(wire.Location{Connection: id}) {
			return errVaultReads(c.Label)
		}
	}
	if t.own.store.State() == store.Ready { // only files on this computer can be used before, and they do not wait for it
		if id, err := t.PastVault(at, inside...); err != nil {
			return err
		} else if id != "" {
			return errPastVault(t.Label(id), id)
		}
	}
	c, err := t.own.store.Connection(t.serverAt(at))
	if err != nil || !policy.IsReadOnly(c.Type) || len(c.BuildsOn) == 0 { // whoever uses the connection gets the error
		return nil
	}
	return wire.Errorf(wire.CodeCannotWrite, "filebridge does not write through “%s” yet, because a file there is in several places, and nobody could say for certain that all of them are right. Copy out of it, or choose one of its parts.", c.Label)
}

func errPastVault(label, id string) error {
	err := wire.Errorf(wire.CodeCannotWrite, "This folder belongs to “%s”, a vault of Cryptomator. A change in it past the vault could damage it, so filebridge only reads there.", label)
	err.Details = &wire.Details{Connection: id}
	return err
}

// serverAt returns the connection whose server has a place, or as much of the way to it as the store says now.
func (t *through) serverAt(at wire.Location) string {
	passes := t.Depends(at)
	return passes[len(passes)-1]
}

const (
	fixedText  = "%q is one of several folders that this connection shows side by side, and stays as it is; choose something in it"
	besideText = "nothing new can be beside the folders that this connection shows side by side; choose one of them"
)

// errParts is about a change in the root of a combine or of one of its parts, which nobody can make.
func errParts(at wire.Location) error {
	return &queue.Refused{Err: wire.Errorf(wire.CodeBadRequest, fixedText, at.Path), Lasting: true}
}

// asRefused marks an error of a call that has asked for no change yet. Otherwise the queue would look for what the call can have left, and wait
// for that as long as nobody has the right password.
func asRefused(err error) error {
	if err == nil || errors.As(err, new(*queue.Refused)) {
		return err
	}
	return &queue.Refused{Err: err, Unsent: true}
}

// errCannotMove is queue.ErrCannotMove with a text for people.
func errCannotMove(format string, args ...any) error {
	return errors.Join(wire.Errorf(wire.CodeCannotMove, format, args...), queue.ErrCannotMove)
}

func isFixed(p lens.Place) bool { return p.Parts != nil || p.IsPart }

// isBesideParts reports whether a place has no server because it is beside the parts of a combine. err is the error of Below for it.
func (t *through) isBesideParts(ctx context.Context, at wire.Location, err error) bool {
	if err == nil || wire.CodeOf(err) != wire.CodePathNotFound {
		return false
	}
	above, err := t.Below(ctx, folderAbove(at), wire.Folder)
	return err == nil && above.Parts != nil
}

// toChange returns the place of something that a call changes or makes, once that is allowed.
func (t *through) toChange(ctx context.Context, at wire.Location, kind wire.EntryKind, seals bool) (lens.Place, error) {
	p, err := t.place(ctx, at, kind)
	if t.isBesideParts(ctx, at, err) {
		return p, wire.Errorf(wire.CodeBadRequest, besideText).WithField("path")
	}
	if err == nil {
		err = t.mayChange(ctx, at, seals)
	}
	if err != nil || !p.IsSealed() {
		return p, err
	}
	return t.place(ctx, at, kind) // see mayChange
}

// isFree refuses the name of something new in an encrypted folder: with ErrExists if it has two forms and something has the other one, because
// no server sees that the two are one name, and with bad_request for a name that only an unfinished copy may have there.
func (t *through) isFree(ctx context.Context, p lens.Place) error {
	if !p.IsSealed() {
		return nil
	}
	if name := lastName(p.Path); names.IsTemporary(name) {
		return wire.Errorf(wire.CodeBadRequest, "“%s” has the name of an unfinished copy of filebridge", p.Asked.Path)
	}
	forms, err := t.Forms(ctx, p.Asked)
	if err != nil {
		return err
	}
	isStore := false
	for i, other := range forms {
		if other.Location == p.Location {
			continue
		}
		var isThere bool // in an object store, where a look would read all names beside it
		if i == 0 {
			isThere, _, err = t.fileAt(ctx, other.Location)
		} else {
			isThere, err = t.objects.HasFolder(ctx, other.Location)
		}
		switch {
		case err == nil && !isThere:
			isStore = true
			continue
		case err == nil && i == 0:
			return queue.ErrExists
		case err != nil && !errors.Is(err, errors.ErrUnsupported):
			return t.errorAt(ctx, err, other)
		}
		if _, _, err := t.looksAt(ctx, other); err == nil {
			return queue.ErrExists
		} else if wire.CodeOf(err) != wire.CodePathNotFound && !lens.IsUnseen(err) && !lens.IsShort(err) { // the last one has another name in a list
			if err = t.errorAt(ctx, err, other); !errors.Is(err, syscall.ENAMETOOLONG) { // or nothing can be there
				return err
			}
		}
	}
	if !isStore {
		return nil
	}
	return t.isNotInFile(ctx, p)
}

// isNotInFile returns not_a_folder if something new in an object store would be below a file. The store takes that, and if the name of the folder
// has two forms, no list shows that a file has it: "report.bin" is shown as "report". Above a folder that is there, nobody has to look.
func (t *through) isNotInFile(ctx context.Context, p lens.Place) error {
	for above := folderAbove(p.Asked); above.Path != ""; above = folderAbove(above) {
		forms, err := t.Forms(ctx, above)
		if err != nil {
			return err
		}
		if len(forms) == 1 {
			continue
		}
		if isThere, err := t.objects.HasFolder(ctx, forms[1].Location); isThere || err != nil {
			return t.errorAt(ctx, err, forms[1])
		}
		for _, form := range forms {
			isThere, _, err := t.fileAt(ctx, form.Location)
			if isThere {
				err = wire.Errorf(wire.CodeNotAFolder, "%q is a file", form.Path)
			}
			if err != nil {
				return t.errorAt(ctx, err, p)
			}
		}
	}
	return nil
}

func folderAbove(at wire.Location) wire.Location {
	at.Path = at.Path[:max(strings.LastIndexByte(at.Path, '/'), 0)]
	return at
}

// belowOf is Below without an error: whoever asks for something there gets that.
func (t *through) belowOf(folder wire.Location) wire.Location {
	p, err := t.Below(context.Background(), folder, wire.Folder)
	if err != nil {
		return folder
	}
	return p.Location
}

func lastName(path string) string { return path[strings.LastIndexByte(path, '/')+1:] }

// Stat implements queue.Files.
func (t *through) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return t.look(ctx, at, t.own.Stat)
}

// Look implements queue.Files.
func (t *through) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return t.look(ctx, at, t.own.Look)
}

func (t *through) look(ctx context.Context, at wire.Location, look func(context.Context, wire.Location) (wire.Entry, error)) (wire.Entry, error) {
	forms, err := t.Forms(ctx, at)
	if err != nil {
		return wire.Entry{}, err
	}
	_, found, err := t.findAt(ctx, forms, look)
	return found, t.errorAt(ctx, err, forms...)
}

// Detail implements queue.Files. The hash of what is stored in an encrypted folder is not that of the file, see lens.Place.Entry.
func (t *through) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return t.look(ctx, at, t.own.Detail)
}

// Facts implements queue.Files. The root of a combine is like the list of the drives.
func (t *through) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err == nil && p.Parts != nil {
		err = wire.Errorf(wire.CodeBadRequest, besideText).WithField("path")
	}
	if err != nil {
		return queue.Facts{}, err
	}
	facts, err := t.own.Facts(ctx, p.Location)
	if err != nil {
		return queue.Facts{}, t.errorAt(ctx, err, p)
	}
	if isHidden, _ := p.Names(); isHidden { // see Names
		facts.IgnoreCase = false
	}
	if facts.ReadOnly = t.readOnly(at, inside(ctx)...); facts.ReadOnly != nil {
		facts.Writes, facts.Replaces, facts.Deletes, facts.Erases = false, false, false, false
	}
	return facts, nil
}

// Disks implements queue.Files, like Facts. The disks below a folder have the names of folders, which an encrypted folder can hide.
func (t *through) Disks(ctx context.Context, at wire.Location) ([]queue.Disk, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err == nil && p.Parts != nil {
		err = wire.Errorf(wire.CodeBadRequest, besideText).WithField("path")
	}
	if err != nil {
		return nil, err
	}
	disks, err := t.own.Disks(ctx, p.Location)
	if err != nil {
		return nil, t.errorAt(ctx, err, p)
	}
	shown := make([]queue.Disk, len(disks))
	for i, disk := range disks {
		if disk.Inside != "" {
			inside := p.Entry(wire.Entry{Name: lastName(disk.Inside), Path: below(p.Path, disk.Inside), Kind: wire.Folder}).Path
			disk.Inside = strings.TrimPrefix(strings.TrimPrefix(inside, at.Path), "/")
		}
		shown[i] = disk
	}
	return shown, nil
}

// List implements queue.Files.
func (t *through) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	return t.list(ctx, at, t.own.List)
}

func (t *through) list(ctx context.Context, at wire.Location, list func(context.Context, wire.Location) (wire.Listing, error)) (wire.Listing, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err != nil {
		return wire.Listing{}, err
	}
	var listing wire.Listing
	if p.Parts == nil {
		if listing, err = list(ctx, p.Location); err != nil {
			return wire.Listing{}, t.errorAt(ctx, err, p)
		}
	}
	listing, err = t.looks.ListOf(ctx, p, listing)
	return listing, t.blame(at, err)
}

// Folder implements queue.Files.
func (t *through) Folder(ctx context.Context, at wire.Location) (string, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err != nil || p.Parts != nil {
		return "", err
	}
	mount, err := t.own.Folder(ctx, p.Location)
	if fileErr := t.isNoFile(ctx, p, err); fileErr != nil {
		return mount, fileErr
	}
	return mount, t.errorAt(ctx, err, p)
}

// isNoFile returns not_a_folder if a file has the name of a folder in its other form, because no server sees that the two are one name. If
// the folder is there too, that is no error. said is the answer of the server about the folder.
func (t *through) isNoFile(ctx context.Context, folder lens.Place, said error) error {
	isFile := wire.Errorf(wire.CodeNotAFolder, "%q is a file", folder.Asked.Path)
	forms, err := t.Forms(ctx, folder.Asked)
	if err != nil || len(forms) == 1 {
		return err
	}
	if said == nil {
		names, err := t.own.Names(ctx, folder.Location)
		if err != nil || !names.VirtualFolders {
			return t.errorAt(ctx, err, folder)
		}
		// An object store has a folder of every name that no file has. A look would read all names beside it, and there can be a million.
		if isThere, err := t.objects.HasFolder(ctx, folder.Location); (isThere || err != nil) && !errors.Is(err, errors.ErrUnsupported) {
			return t.errorAt(ctx, err, folder)
		}
		if isThere, _, err := t.fileAt(ctx, forms[0].Location); isThere {
			return isFile
		} else if !errors.Is(err, errors.ErrUnsupported) {
			return t.errorAt(ctx, err, forms[0])
		}
		switch _, err := t.own.Folder(ctx, forms[0].Location); wire.CodeOf(err) {
		case wire.CodeNotAFolder: // something has the name of the file
		case wire.CodePathNotFound:
			return nil
		default:
			return t.errorAt(ctx, err, forms[0])
		}
	} else if wire.CodeOf(said) != wire.CodePathNotFound && !lens.IsUnseen(said) {
		return nil
	}
	has, _, err := t.looksAt(ctx, forms...)
	switch code := wire.CodeOf(err); {
	case err == nil && has.Location != folder.Location:
		return isFile
	case err == nil, code == wire.CodePathNotFound, code == wire.CodeChanged, lens.IsUnseen(err):
		return nil
	}
	return t.errorAt(ctx, err, forms...)
}

// orFile returns not_a_folder in place of the error of a list if a file has the name. If that has two forms, the server was asked for a folder,
// and says only that there is none.
func (t *through) orFile(ctx context.Context, at wire.Location, said error) error {
	if wire.CodeOf(said) != wire.CodePathNotFound && !lens.IsUnseen(said) || said == nil {
		return said // and nobody asks a locked store once more
	}
	p, err := t.Below(ctx, at, wire.Folder)
	if err == nil && p.Parts == nil {
		err = t.isNoFile(ctx, p, said)
	}
	return cmp.Or(err, said)
}

// HasFolder implements queue.Files.
func (t *through) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err == nil && p.Parts != nil {
		err = errors.ErrUnsupported
	}
	if err != nil {
		return false, err
	}
	isThere, err := t.objects.HasFolder(ctx, p.Location)
	if err == nil && !isThere {
		return false, t.isMissing(ctx, p)
	}
	return isThere, t.errorAt(ctx, err, p)
}

// isMissing returns wrong_password for something that is certainly not at any of its places, if that is only so because the password is
// wrong: then nothing in an encrypted folder is found.
func (t *through) isMissing(ctx context.Context, forms ...lens.Place) error {
	if !forms[0].IsSealed() {
		return nil
	}
	err := t.errorAt(ctx, wire.Errorf(wire.CodePathNotFound, "%q does not exist", forms[0].Path), forms...)
	if wire.CodeOf(err) == wire.CodePathNotFound {
		return nil
	}
	return err
}

// Has implements queue.Files.
func (t *through) Has(ctx context.Context, at wire.Location) (bool, error) {
	forms, err := t.Forms(ctx, at)
	if err != nil || isFixed(forms[0]) {
		return err == nil, err
	}
	for i, p := range forms {
		isThere, err := t.own.Has(ctx, p.Location)
		if err = t.errorAt(ctx, err, p); errors.Is(err, syscall.ENAMETOOLONG) && i < len(forms)-1 {
			continue // no file can be there, but perhaps a folder
		}
		if isThere || err != nil {
			return isThere, err
		}
	}
	return false, t.isMissing(ctx, forms...)
}

// MakeFolder implements queue.Files. The folder on which a connection is built is like its root: if it is missing, somebody has moved it, or
// its disk is not there, and nobody makes it anew.
func (t *through) MakeFolder(ctx context.Context, at wire.Location) error {
	p, err := t.toChange(ctx, at, wire.Folder, false)
	if err != nil || p.Parts != nil {
		return err
	}
	var names queue.Names
	if p.Base != "" || p.IsSealed() {
		names, err = t.own.Names(ctx, p.Location)
	}
	if p.Base != "" {
		if err == nil && !names.VirtualFolders {
			_, err = t.own.Folder(ctx, wire.Location{Connection: p.Connection, Path: p.Base})
		}
		if err != nil || p.Path == p.Base {
			return t.errorAt(ctx, err, p)
		}
	}
	if err := t.isFree(ctx, p); errors.Is(err, queue.ErrExists) {
		return wire.Errorf(wire.CodeNotAFolder, "%q is a file", at.Path)
	} else if err != nil {
		return err
	}
	// The server makes the folders above too, except in an object store. It sees by itself what has the name of one if that has only one form.
	for above := folderAbove(at); p.IsSealed() && !names.VirtualFolders && above.Path != ""; above = folderAbove(above) {
		if forms, err := t.Forms(ctx, above); err != nil {
			return err
		} else if len(forms) == 1 {
			continue
		}
		_, err := t.Folder(ctx, above)
		if code := wire.CodeOf(err); code == wire.CodeNotAFolder {
			return err
		} else if err == nil || code != wire.CodePathNotFound && !lens.IsUnseen(err) {
			break
		}
	}
	return t.errorAt(ctx, t.own.MakeFolder(ctx, p.Location), p)
}

// NewFile implements queue.Files. Only the steps of a vault have a content for it.
func (t *through) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	p, err := t.toChange(ctx, at, wire.File, true)
	if err == nil && isFixed(p) {
		err = queue.ErrExists
	}
	if err == nil {
		err = t.isFree(ctx, p)
	}
	if err == nil && p.IsSealed() {
		content, err = t.sealNewFile(ctx, p, content)
	}
	if err != nil {
		return wire.Entry{}, err
	}
	made, err := t.own.NewFile(ctx, p.Location, content)
	if err != nil {
		return wire.Entry{}, t.errorAt(ctx, err, p)
	}
	return p.Entry(made), nil
}

// SetMode implements queue.Files.
func (t *through) SetMode(ctx context.Context, at wire.Location, mode changes.Mode) (fs.FileMode, error) {
	p, err := t.toChange(ctx, at, "", false)
	if err == nil && isFixed(p) {
		err = errParts(at)
	}
	if err != nil {
		return 0, err
	}
	now, err := t.own.SetMode(ctx, p.Location, mode)
	return now, t.errorAt(ctx, err, p)
}

// SetsTimes implements queue.Files.
func (t *through) SetsTimes(ctx context.Context, at wire.Location) error {
	p, err := t.Below(ctx, at, wire.File)
	if err == nil && isFixed(p) {
		err = errParts(at)
	}
	if err != nil {
		return err
	}
	return t.errorAt(ctx, t.own.SetsTimes(ctx, p.Location), p)
}

// SetTime implements queue.Files.
func (t *through) SetTime(ctx context.Context, at wire.Location, seen wire.Entry, to time.Time) (before, now wire.Entry, err error) {
	p, err := t.toChange(ctx, at, wire.File, false)
	if err == nil && isFixed(p) {
		err = errParts(at)
	}
	if err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	before, now, err = t.own.SetTime(ctx, p.Location, *p.Turned(&seen), to)
	if err != nil {
		return wire.Entry{}, wire.Entry{}, t.errorAt(ctx, err, p)
	}
	return p.Entry(before), p.Entry(now), nil
}

// upload turns an upload, and returns its two places. A marker has no source, and then the place of that is the zero value.
func (t *through) upload(ctx context.Context, u queue.Upload) (turned queue.Upload, from, to lens.Place, err error) {
	if to, err = t.Below(ctx, u.Target, wire.File); err != nil {
		return u, from, to, err
	}
	if isFixed(to) {
		return u, from, to, errParts(u.Target)
	}
	if u.Source != (wire.Location{}) {
		if from, err = t.Below(ctx, u.Source, wire.File); err != nil {
			return u, from, to, err
		}
		from.IsThere = true
	}
	u.Source, u.Target, u.Seen = from.Location, to.Location, *from.Turned(&u.Seen)
	return u, from, to, nil
}

// ending is upload for a call after the last byte, which works at the target. So it goes on if nobody can say where the source is: a copy to
// this computer waits neither for the store of the connections nor for a connection that is gone. Only Discard looks at the source, for a file
// that has its name already, and keeps the copy if it finds none.
func (t *through) ending(ctx context.Context, u queue.Upload) (turned queue.Upload, from, to lens.Place, err error) {
	source := u.Source
	if source != (wire.Location{}) {
		if _, err := t.Below(ctx, source, wire.File); err != nil {
			u.Source = wire.Location{}
			u, _, to, err = t.upload(ctx, u)
			u.Source = source
			return u, lens.Place{Location: source, Asked: source}, to, err
		}
	}
	return t.upload(ctx, u)
}

// turnOf returns how the bytes are changed on their way, or nil. why gets the reason if the source does not open. first is what the steps of a vault do
// with them before they come to a target that is in an encrypted folder itself: they have turned the source already.
func turnOf(from, to lens.Place, why *failure, first *queue.Turn) *queue.Turn {
	if first != nil && !to.IsSealed() {
		return first
	} else if first != nil {
		return sealedTwice(first, to)
	}
	if !from.IsSealed() && !to.IsSealed() {
		return nil
	}
	turn := &queue.Turn{Size: func(stored int64) (int64, error) {
		plain, err := from.Plain(stored)
		return to.Stored(plain), err
	}}
	if from.IsSealed() {
		turn.Open = func(stored io.Reader) (io.Reader, error) { return why.open(from, stored) }
		turn.Within, turn.OpenHead = from.Within, from.Head()
	}
	if to.IsSealed() {
		turn.Head, turn.NewSeal = to.Head(), sealOf(to)
	}
	return turn
}

// sealedTwice is turnOf for the content of a file in a vault that is in an encrypted folder. Nobody finds the head of the inner file without opening
// the outer one, so such a copy never goes on with half a file.
func sealedTwice(first *queue.Turn, to lens.Place) *queue.Turn {
	turn, seal := *first, sealOf(to)
	turn.Head = 0
	turn.Size = func(stored int64) (int64, error) {
		stored, err := first.Size(stored)
		return to.Stored(stored), err
	}
	turn.NewSeal = func(begin []byte) (func(plain io.Reader) io.Reader, error) {
		if begin != nil {
			return nil, queue.ErrExists
		}
		in, err := first.NewSeal(nil)
		if err != nil {
			return nil, err
		}
		out, err := seal(nil)
		return func(plain io.Reader) io.Reader { return out(in(plain)) }, err
	}
	return &turn
}

// toUpload is upload for a call that writes something new, once that is allowed.
func (t *through) toUpload(ctx context.Context, u queue.Upload, seals bool) (turned queue.Upload, from, to lens.Place, err error) {
	turned, from, to, err = t.upload(ctx, u)
	if err == nil {
		err = t.mayChange(ctx, u.Target, seals)
	}
	if err != nil || !to.IsSealed() {
		return turned, from, to, err
	}
	return t.upload(ctx, u) // see mayChange
}

// Mark implements queue.Files.
func (t *through) Mark(ctx context.Context, u queue.Upload) error {
	u, _, to, err := t.toUpload(ctx, u, false) // everybody may read what is in it
	if err != nil {
		return asRefused(err)
	}
	return t.errorAt(ctx, t.own.Mark(ctx, u), to)
}

// Upload implements queue.Files.
func (t *through) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	u, from, to, err := t.toUpload(ctx, u, true)
	if err == nil {
		err = t.isFree(ctx, to)
	}
	if err != nil {
		return queue.Receipt{}, asRefused(err)
	}
	why := &failure{}
	u.Turn = turnOf(from, to, why, u.Turn)
	said := progress
	if to.IsSealed() {
		said = func(p queue.Progress) {
			p.Bytes, p.From = to.SoFar(p.Bytes), to.SoFar(p.From)
			if p.Half != nil && p.Half.Size > 0 {
				p.Half = new(*p.Half)
				p.Half.Shown = to.SoFar(p.Half.Size)
			}
			progress(p)
		}
	}
	r, err := t.own.Upload(ctx, u, said)
	if err != nil {
		about, ok := errors.AsType[*queue.ConnectionError](err)
		switch {
		case why.err() != nil: // whatever the target has made of it
			return queue.Receipt{}, t.errorAt(ctx, why.err(), from)
		case !ok: // the queue finds out which of the two it is
			if wire.CodeOf(err) == wire.CodePathNotFound {
				if wrong := t.isMissing(ctx, from); wrong != nil {
					return queue.Receipt{}, wrong
				}
			}
			return queue.Receipt{}, lens.Place{}.Error(err, from, to)
		case about.Connection == from.Connection:
			return queue.Receipt{}, t.errorAt(ctx, err, from, to)
		}
		return queue.Receipt{}, t.errorAt(ctx, err, to, from)
	}
	if r.Shown != nil {
		r.Shown = compare.Save(to.Entry(r.Shown.Entry()))
	}
	r.Size, err = to.Plain(r.Size)
	return r, err
}

// Commit implements queue.Files.
func (t *through) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	at := u.Target
	u, from, to, err := t.ending(ctx, u)
	if err == nil {
		err = t.mayChange(ctx, at, false)
	}
	if err != nil {
		return err
	}
	if !r.Committed {
		if err := t.isFree(ctx, to); err != nil {
			return err
		}
	}
	r.Size = to.Stored(r.Size)
	return t.errorAt(ctx, t.own.Commit(ctx, u, r), to, from)
}

// Replace implements queue.Files.
func (t *through) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	at := u.Target
	if u.Renames {
		return t.renameOver(ctx, u, r, old)
	}
	u, from, to, err := t.ending(ctx, u)
	if err == nil {
		err = t.mayChange(ctx, at, false)
	}
	var place lens.Place
	if err == nil {
		place, err = t.Below(ctx, wire.Location{Connection: at.Connection, Path: old.Place}, wire.File)
	}
	if err != nil {
		return queue.Kept{}, err
	}
	return t.replace(ctx, u, r, old, from, to, place)
}

func (t *through) replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old, from, to, place lens.Place) (queue.Kept, error) {
	r.Size, old.Place, old.Seen = to.Stored(r.Size), place.Path, to.Turned(old.Seen)
	kept, err := t.own.Replace(ctx, u, r, old)
	if kept.Old != nil {
		kept.Old = new(place.Entry(*kept.Old))
	}
	kept.Warning = place.Text(kept.Warning, to)
	return kept, t.errorAt(ctx, err, to, place, from)
}

// renameOver is Replace for a file that has its content already, see queue.Upload.Renames. Its two places have to be right as for Move.
func (t *through) renameOver(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	from, to, err := t.toMove(ctx, u.Source, u.Target, wire.File)
	if err == nil && !from.IsWith(to) {
		err = errCannotMove("%q and %q are at two servers, or are encrypted with two passwords", u.Source.Path, u.Target.Path)
	}
	var place lens.Place
	if err == nil {
		place, err = t.Below(ctx, wire.Location{Connection: u.Target.Connection, Path: old.Place}, wire.File)
	}
	if err != nil && u.Again { // the last call can have done it
		return queue.Kept{}, err
	} else if err != nil {
		return queue.Kept{}, asRefused(err)
	}
	u.Source, u.Target, u.Seen = from.Location, to.Location, *from.Turned(&u.Seen)
	return t.replace(ctx, u, r, old, from, to, place)
}

// TimeStep implements queue.Files.
func (t *through) TimeStep(ctx context.Context, marker queue.Upload) (time.Duration, error) {
	marker, _, to, err := t.upload(ctx, marker)
	if err != nil {
		return 0, err
	}
	step, err := t.own.TimeStep(ctx, marker)
	return step, t.errorAt(ctx, err, to)
}

// Discard implements queue.Files. It needs no password, because everybody can read a temporary name.
func (t *through) Discard(ctx context.Context, u queue.Upload) error {
	u, from, to, err := t.ending(ctx, u)
	if err != nil {
		return err
	}
	return t.errorAt(ctx, t.own.Discard(ctx, u), to, from)
}

// SHA256 implements queue.Files.
func (t *through) SHA256(ctx context.Context, at wire.Location, seen wire.Entry) (string, error) {
	p, err := t.Below(ctx, at, wire.File)
	if err == nil && p.IsSealed() {
		return t.hashSealed(ctx, p, seen)
	}
	if err != nil {
		return "", err
	}
	sum, err := t.own.SHA256(ctx, p.Location, seen)
	return sum, t.errorAt(ctx, err, p)
}

// IsLink implements queue.Files.
func (t *through) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	p, err := t.find(ctx, at)
	if err != nil || isFixed(p) {
		return false, err
	}
	if child != "" {
		in, err := t.find(ctx, wire.Location{Connection: at.Connection, Path: strings.TrimPrefix(at.Path+"/"+child, "/")})
		if err != nil {
			return false, err
		}
		child = lastName(in.Path)
	}
	isLink, err := t.own.IsLink(ctx, p.Location, child)
	return isLink, t.errorAt(ctx, err, p)
}

// IsLocal implements queue.Files.
func (t *through) IsLocal(at wire.Location) bool {
	p, err := t.Below(context.Background(), at, wire.Folder)
	return err == nil && p.Parts == nil && t.own.IsLocal(p.Location)
}

// Names implements queue.Files. In the root of a combine nothing is ever made, so it has no rules.
func (t *through) Names(ctx context.Context, at wire.Location) (queue.Names, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err != nil || p.Parts != nil {
		return queue.Names{}, err
	}
	n, err := t.own.Names(ctx, p.Location)
	if err != nil {
		return queue.Names{}, t.errorAt(ctx, err, p)
	}
	isHidden, longest := p.Names()
	if n.Longest = cmp.Or(longest, n.Longest); isHidden { // two names that differ only in case look like two at the server, whatever it does with case
		n.IgnoreCase, n.CaseUnknown, n.Slash = false, false, ""
	}
	return n, nil
}

// Move implements queue.Files.
func (t *through) Move(ctx context.Context, m queue.Move) error {
	at := func(path string) wire.Location { return wire.Location{Connection: m.Connection, Path: path} }
	from, to, err := t.toMove(ctx, at(m.From), at(m.To), m.Kind)
	if err == nil && !from.IsWith(to) {
		err = errCannotMove("%q and %q are at two servers, or are encrypted with two passwords", m.From, m.To)
	}
	if err == nil && !m.Again { // or the thing can be there already
		err = t.isFree(ctx, to)
	}
	if err != nil && (m.Again || wire.CodeOf(err) == wire.CodePathNotFound) { // the last call can have done it, and the queue looks for what is missing
		return err
	}
	if err != nil {
		return asRefused(err)
	}
	m.Connection, m.From, m.To = from.Connection, from.Path, to.Path
	return t.errorAt(ctx, t.own.Move(ctx, m), from, to)
}

// toMove is toChange for the two places of a move.
func (t *through) toMove(ctx context.Context, from, to wire.Location, kind wire.EntryKind) (one, other lens.Place, err error) {
	one, other, err = t.pair(ctx, from, to, kind)
	switch {
	case err != nil:
		return one, other, err
	case isFixed(one):
		return one, other, errParts(from)
	case isFixed(other):
		return one, other, errParts(to)
	case !one.IsWith(other): // which is the error of the caller
		return one, other, nil
	}
	if err = t.mayChange(ctx, from, false); err != nil || !one.IsSealed() {
		return one, other, err
	}
	return t.pair(ctx, from, to, kind) // see mayChange
}

// pair returns two places for one thing, in the form of its name that is there. It can be at the second one already.
func (t *through) pair(ctx context.Context, from, to wire.Location, kind wire.EntryKind) (one, other lens.Place, err error) {
	if kind != wire.File && kind != wire.Folder {
		both := [][]lens.Place{nil, nil}
		for i, at := range []wire.Location{from, to} {
			if both[i], err = t.Forms(ctx, at); err != nil {
				return one, other, err
			}
		}
		if len(both[0]) == 1 && len(both[1]) == 1 {
			return both[0][0], both[1][0], nil // whatever it is, these are its names
		}
		kind = ""
		for i, forms := range both { // if it is at its old place, whatever has the name at the new one says nothing about it
			is, isThere, err := t.kindAt(ctx, forms)
			if err != nil {
				return one, other, t.errorAt(ctx, err, forms...)
			}
			if i == 0 || isThere {
				kind = is
			}
			if isThere {
				break
			}
		}
		if kind == "" {
			return one, other, t.errorAt(ctx, wire.Errorf(wire.CodePathNotFound, "%q does not exist", both[0][0].Path), both[0]...)
		}
	}
	if one, err = t.Below(ctx, from, kind); err == nil {
		other, err = t.Below(ctx, to, kind)
	}
	return one, other, err
}

// kindAt says whether something has the name of a file or that of a folder at the places from Forms, also a link that leads nowhere, and
// whether anything has it. If not, it is the name at which nothing else is, and "" if something is at both. What the server shows there under
// the name of something else, such as a file of somebody else, is not the thing, and nobody may take that in its place.
func (t *through) kindAt(ctx context.Context, forms []lens.Place) (kind wire.EntryKind, isThere bool, err error) {
	kindOf := func(p lens.Place) wire.EntryKind {
		if len(forms) > 1 && p.Location != forms[0].Location {
			return wire.Folder
		}
		return wire.File
	}
	isShown := map[string]bool{}
	p, is, err := t.findAt(ctx, forms, func(ctx context.Context, at wire.Location) (wire.Entry, error) {
		e, err := t.own.Look(ctx, at)
		isShown[at.Path] = err == nil
		return e, err
	})
	if err == nil && is.Kind == wire.Folder { // its name can have two forms only at the other place
		return wire.Folder, true, nil
	}
	if err == nil || wire.CodeOf(err) != wire.CodePathNotFound && !lens.IsUnseen(err) {
		return kindOf(p), err == nil, err
	}
	for _, p := range forms {
		if isShown[p.Path] {
			continue
		}
		if isThere, err := t.own.Has(ctx, p.Location); isThere || err != nil && !errors.Is(err, errors.ErrUnsupported) {
			return kindOf(p), isThere, err
		}
		kind = cmp.Or(kind, kindOf(p))
	}
	return kind, false, nil
}

// CanMove implements queue.Files. If nobody knows the kind, and the name can be written in two ways, the server says which of them is there.
func (t *through) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	forms, err := t.Forms(ctx, at)
	if err != nil {
		return err
	}
	p := forms[0]
	switch {
	case len(forms) == 1 || kind == wire.File:
	case kind == wire.Folder:
		p = forms[1]
	default:
		switch found, _, err := t.looksAt(ctx, forms...); {
		case err == nil:
			p = found
		case wire.CodeOf(err) != wire.CodePathNotFound && !lens.IsUnseen(err): // or it is as without an encrypted folder
			return t.errorAt(ctx, err, forms...)
		}
	}
	if isFixed(p) {
		return errCannotMove(fixedText, at.Path)
	}
	return t.errorAt(ctx, t.own.CanMove(ctx, p.Location, kind), p)
}

// TrashFolder implements queue.Files.
func (t *through) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	p, err := t.toChange(ctx, folder, wire.Folder, false)
	if err == nil && p.Parts != nil {
		err = errParts(folder)
	}
	if err != nil {
		return "", err
	}
	path, err := t.own.TrashFolder(ctx, p.Location, operation)
	if err != nil {
		return "", t.errorAt(ctx, err, p)
	}
	return p.Above(path), nil
}

// Tidy implements queue.Files.
func (t *through) Tidy(ctx context.Context, at wire.Location) {
	if p, err := t.Below(ctx, at, wire.Folder); err == nil && !isFixed(p) {
		t.own.Tidy(ctx, p.Location)
	}
}

// Erase implements queue.Files.
func (t *through) Erase(ctx context.Context, e queue.Erase, on queue.Erasing) error {
	folder, err := t.toChange(ctx, e.Folder, wire.Folder, false)
	if err != nil {
		return interrupted(ctx, e.Things, on, err)
	}
	if folder.Location == e.Folder {
		return t.own.Erase(ctx, e, on)
	}
	in := func(path string) wire.Location {
		return wire.Location{Connection: e.Folder.Connection, Path: strings.TrimPrefix(e.Folder.Path+"/"+path, "/")}
	}
	names, paths := map[string]string{}, map[string]string{} // as the user knows them, by how they are at the server
	things, placeOf := make([]queue.Erased, 0, len(e.Things)), t.inTrash(ctx, folder)
	for i, thing := range e.Things {
		if folder.IsSealed() && !e.Ask {
			err := t.stays(ctx, in(thing.Name), thing, on.Gone)
			switch wire.CodeOf(err) {
			case wire.CodeCannotErase, wire.CodeRemoteDenied, wire.CodeRemoteError:
				if err != nil {
					e.Whole = false
					on.Ended(thing.Name, false, err)
					continue
				}
			}
			if err != nil {
				return interrupted(ctx, append(things, e.Things[i:]...), on, err)
			}
		}
		things = append(things, thing)
	}
	if len(things) == 0 && len(e.Things) > 0 {
		return nil
	}
	asked := slices.Clone(things) // nothing has been done with them yet
	for i, thing := range asked {
		p, err := placeOf(in(thing.Name), thing.Kind)
		if err != nil {
			return interrupted(ctx, asked, on, err)
		}
		name := lastName(p.Path)
		names[name], things[i].Name = thing.Name, name
		if thing.Size != nil {
			things[i].Size = new(p.Stored(*thing.Size))
		}
		things[i].Holds = nil
		for _, hold := range thing.Holds {
			held, err := t.Below(ctx, in(thing.Name+"/"+hold), wire.Folder)
			if err != nil {
				return interrupted(ctx, asked, on, err)
			}
			below := strings.TrimPrefix(held.Path[len(p.Path)-len(name):], name+"/")
			things[i].Holds = append(things[i].Holds, below)
			// A link can be anywhere on the way, and the two paths have the same number of names.
			for here, there := hold, below; ; here, there = folderAbove(wire.Location{Path: here}).Path, folderAbove(wire.Location{Path: there}).Path {
				if paths[name+"\x00"+there] = here; here == "" {
					break
				}
			}
		}
		if thing.Hidden != nil {
			hidden, err := t.place(ctx, wire.Location{Connection: e.Folder.Connection, Path: thing.Hidden.Path}, thing.Kind)
			if err != nil {
				return interrupted(ctx, asked, on, err)
			}
			with := *thing.Hidden
			with.Path = hidden.Path
			things[i].Hidden = &with
		}
	}
	e.Folder, e.Things = folder.Location, things
	turned := queue.Erasing{Gone: on.Gone,
		Ended: func(name string, partly bool, err error) {
			on.Ended(names[name], partly, t.errorAt(ctx, err, folder))
		},
		Link: func(name, path string) error { return on.Link(names[name], paths[name+"\x00"+path]) },
	}
	return t.errorAt(ctx, t.own.Erase(ctx, e, turned), folder)
}

// inTrash returns a function for the places of things that shall be deleted for good. If a name can be written in two ways, and somebody has
// put a folder where a file was, or a file where a folder was, it is the place of that one: then Erase finds out that something else is there.
// At the other place nothing is, and that would look as if all had been done. The folder is listed only once, and only if it matters.
func (t *through) inTrash(ctx context.Context, folder lens.Place) func(at wire.Location, kind wire.EntryKind) (lens.Place, error) {
	var kinds map[string]wire.EntryKind // by name; a link that leads nowhere can be both
	return func(at wire.Location, kind wire.EntryKind) (lens.Place, error) {
		forms, err := t.Forms(ctx, at)
		if err != nil || len(forms) == 1 {
			return first(forms), err
		}
		if kinds == nil {
			listing, err := t.own.List(ctx, folder.Location)
			if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
				return lens.Place{}, t.errorAt(ctx, err, folder)
			}
			kinds = map[string]wire.EntryKind{}
			for _, e := range listing.Entries {
				kinds[e.Name] = e.Kind
			}
			for _, name := range listing.Dead {
				kinds[name] = wire.Link
			}
		}
		has := func(p lens.Place, not wire.EntryKind) bool { // or it is something of somebody else
			is, isThere := kinds[lastName(p.Path)]
			return isThere && is != not
		}
		file, tree := forms[0], forms[1]
		hasFile, hasTree := has(file, wire.Folder), has(tree, wire.File)
		switch {
		case kind != wire.File && kind != wire.Folder && hasFile && hasTree:
			return lens.Place{}, wire.Errorf(wire.CodeChanged, "there is a file and a folder with the name %q, and nobody knows which one was deleted; give one of them another name with another program first", at.Path)
		case hasTree && (kind == wire.Folder || !hasFile), !hasFile && kind == wire.Folder:
			return tree, nil
		}
		return file, nil // or it is gone, and Erase says so
	}
}

// Store implements queue.Files.
func (t *through) Store(ctx context.Context, at wire.Location) (queue.Store, error) {
	p, err := t.Below(ctx, at, wire.File)
	if err == nil && p.Parts != nil {
		err = errors.ErrUnsupported
	}
	if err != nil {
		return queue.Store{}, err
	}
	keeps, err := t.own.Store(ctx, p.Location)
	return keeps, t.errorAt(ctx, err, p)
}

// Relocate implements queue.Files. The names and sizes in what it writes down stay as the server has them, because only it reads them again.
// The queue adds up the sizes for what the user sees, so that of a single file is there twice.
func (t *through) Relocate(ctx context.Context, r queue.Relocation, on queue.Relocating) error {
	at := func(path string) wire.Location { return wire.Location{Connection: r.Connection, Path: path} }
	from, to, err := t.toMove(ctx, at(cmp.Or(r.From, r.To)), at(cmp.Or(r.To, r.From)), r.Kind)
	if err == nil && !from.IsWith(to) {
		err = &queue.Refused{Err: wire.Errorf(wire.CodeCannotMove, "%q and %q are at two servers, or are encrypted with two passwords", r.From, r.To), Lasting: true}
	}
	if err == nil && r.To != "" && !r.Begun && r.Way != wire.WayVersions { // that brings a file back beside what has its name
		err = t.isFree(ctx, to)
	}
	if err != nil {
		return err
	}
	if r.Connection = from.Connection; r.From != "" {
		r.From = from.Path
	}
	if r.To != "" {
		r.To = to.Path
	}
	if r.Size != nil {
		r.Size = new(from.Stored(*r.Size))
	}
	turned, isFile := on, r.Kind == wire.File || r.Way == wire.WayVersions // that calls Save first, and there only a file has an empty name
	if on.Counted != nil {
		turned.Counted = func(c queue.Counted) error {
			if isFile = c.Kind == wire.File; isFile { // the plain size of a whole folder cannot be told from the one at the server
				if c.Bytes, err = from.Plain(c.Bytes); err != nil {
					c.Bytes, err = -1, nil // it is damaged, or the service does not say how large it is, and it can go all the same
				}
			}
			return on.Counted(c)
		}
	}
	if on.Save != nil && from.IsSealed() {
		turned.Save = func(part int, list []queue.Object) error {
			list = slices.Clone(list)
			for i, o := range list {
				if o.Name != "" || !isFile { // in a copy, the marker of the chosen folder has no name either, and it is no encrypted file
					continue
				}
				plain, err := from.Plain(o.Size)
				if err != nil {
					plain = -1 // see Counted
				}
				list[i].Plain = &plain
			}
			return on.Save(part, list)
		}
	}
	if on.Warn != nil {
		turned.Warn = func(text string) { on.Warn(to.Text(text, from)) }
	}
	if to.IsSealed() {
		turned.Beside = func(name string, number int, fits func(string) bool) (string, string, error) {
			return t.beside(ctx, to, name, number, fits)
		}
		turned.FolderOf = to.FolderOf
	}
	return t.errorAt(ctx, t.own.Relocate(ctx, r, turned), from, to)
}

// beside is queue.Relocating.Beside for what comes back to a place in an encrypted folder. A name is written in the same way in each folder
// below it.
func (t *through) beside(ctx context.Context, to lens.Place, name string, number int, fits func(string) bool) (file, folder string, err error) {
	plain, isOurs := to.Opens("", name, wire.File)
	if !isOurs {
		return "", "", nil
	}
	_, longest := to.Names()
	queue.NumberedToFit(plain, number, longest, func(name string) bool {
		at, p := folderAbove(to.Asked), lens.Place{}
		at.Path = below(at.Path, name)
		if p, err = t.Below(ctx, at, wire.File); err != nil {
			return true
		}
		if file, folder = lastName(p.Path), ""; !fits(file) {
			return false
		}
		if p, noFolder := t.Below(ctx, at, wire.Folder); noFolder == nil && lastName(p.Path) != file {
			folder = lastName(p.Path)
		}
		return true
	})
	return file, folder, err
}

// Open implements volume.Files.
func (t *through) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	p, err := t.Below(ctx, at, wire.File)
	if err == nil && p.IsSealed() {
		return t.openSealed(ctx, p, seen, from)
	}
	if err != nil {
		return nil, wire.Entry{}, err
	}
	s, now, err := t.own.Open(ctx, p.Location, seen, from)
	return s, shownAt(p, now), t.errorAt(ctx, err, p)
}

// Whole implements volume.Files.
func (t *through) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	p, err := t.Below(ctx, at, wire.File)
	if err == nil && p.IsSealed() {
		return t.wholeSealed(ctx, p, most)
	}
	if err != nil {
		return nil, wire.Entry{}, err
	}
	content, now, err := t.own.Whole(ctx, p.Location, most)
	return content, shownAt(p, now), t.errorAt(ctx, err, p)
}

// Info asks for all that is known about one thing. What the server says about a file in an encrypted folder is about something else than the user
// sees, so only what holds for both is left of it.
func (t *through) Info(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	p, err := t.place(ctx, at, kind)
	if err != nil {
		return wire.Info{}, err
	}
	if p.Parts != nil {
		return wire.Info{Entry: p.Entry(wire.Entry{Kind: wire.Folder})}, nil
	}
	if err := t.own.check(ctx, p.Location); err != nil {
		return wire.Info{}, t.errorAt(ctx, err, p)
	}
	info, err := t.infos.Info(ctx, p.Location, kind)
	if err != nil {
		return wire.Info{}, t.errorAt(ctx, err, p)
	}
	info.Entry = p.Entry(info.Entry)
	if info.Encrypted = info.Encrypted || p.IsSealed(); info.Encrypted {
		info.Shown, info.LeadsTo, info.Type, info.Hashes, info.More = "", "", "", nil, nil
	}
	return info, nil
}

// shownAt is Place.Entry for an answer that can be empty, beside an error.
func shownAt(p lens.Place, e wire.Entry) wire.Entry {
	if e.Kind == "" {
		return e
	}
	return p.Entry(e)
}

// Space implements volume.Files. Several folders side by side can be on several disks.
func (t *through) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	p, err := t.Below(ctx, at, wire.Folder)
	if err != nil || p.Parts != nil {
		return wire.Space{}, err
	}
	space, err := t.own.Space(ctx, p.Location)
	return space, t.errorAt(ctx, err, p)
}

// Room implements volume.Files. The list of the root of a combine comes from no connection.
func (t *through) Room(at wire.Location) volume.Room {
	p, err := t.Below(context.Background(), at, wire.Folder)
	switch {
	case err != nil:
		return volume.Room{Connection: at.Connection, Streams: 1, Lists: 1}
	case p.Parts != nil:
		return volume.Room{Connection: p.Asked.Connection, Streams: 1, Lists: 1}
	}
	room := t.own.Room(p.Location)
	if _, longest := p.Names(); longest > 0 {
		room.Longest = longest
	}
	room.Way = strings.Join(t.Depends(at), "\n")
	return room
}

// Size implements objects.
func (t *through) Size(ctx context.Context, at wire.Location, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	p, err := t.place(ctx, at, kind)
	if err == nil && isFixed(p) {
		err = errParts(at)
	}
	if err != nil {
		return wire.Size{}, err
	}
	size, err := t.objects.Size(ctx, p.Location, kind, operation)
	if kind == "" && err == nil && p.IsSealed() {
		if is, lookErr := t.own.Look(ctx, p.Location); lookErr == nil {
			kind = is.Kind
		}
	}
	if plain, plainErr := p.Plain(size.Bytes); kind == wire.File && plainErr == nil {
		size.Bytes = plain
	}
	if size.Refused != nil { // a part of the answer, so errorAt does not see it
		said := *size.Refused
		said.Message = p.Text(said.Message)
		size.Refused = &said
	}
	return size, t.errorAt(ctx, err, p)
}

// CanBeFolder implements objects.
func (t *through) CanBeFolder(ctx context.Context, at wire.Location) error {
	p, err := t.toChange(ctx, at, wire.Folder, false)
	if err != nil || isFixed(p) {
		return err
	}
	return t.errorAt(ctx, t.objects.CanBeFolder(ctx, p.Location), p)
}

// NewFolder implements objects.
func (t *through) NewFolder(ctx context.Context, at wire.Location) error {
	p, err := t.toChange(ctx, at, wire.Folder, false)
	if err == nil && isFixed(p) {
		err = queue.ErrExists
	}
	if err == nil {
		err = t.isFree(ctx, p)
	}
	if err != nil {
		return err
	}
	return t.errorAt(ctx, t.objects.NewFolder(ctx, p.Location), p)
}

// Conditions implements objects.
func (t *through) Conditions(connection, path string) *bool {
	p, err := t.Below(context.Background(), wire.Location{Connection: connection, Path: path}, wire.File)
	if err != nil || p.Parts != nil {
		return nil
	}
	return t.objects.Conditions(p.Connection, p.Path)
}

// MayWrite implements volume.Writing.MayWrite. Programs cannot say that they want to write plain files into an encrypted folder, so there they
// can only read. In a combine it is enough if one of its parts can be written to: each file is asked for again.
func (t *through) MayWrite(at wire.Location) error {
	p, err := t.Below(context.Background(), at, wire.File)
	if t.isBesideParts(context.Background(), at, err) { // or a program would hear that its folder is missing
		return wire.Errorf(wire.CodeCannotWrite, besideText)
	}
	if err != nil {
		return err
	}
	if p.Parts != nil {
		for _, part := range p.Parts {
			mayErr := t.MayWrite(wire.Location{Connection: part.Connection, Path: part.Path})
			if mayErr == nil {
				return nil
			}
			err = cmp.Or(err, mayErr)
		}
		return err
	}
	if err := t.past("read_only", at, ""); err != nil {
		if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeBadRequest {
			return &wire.Error{Code: wire.CodeCannotWrite, Message: "programs can only read there. " + e.Message, Details: e.Details}
		}
		return err
	}
	return p.Error(t.objects.MayWrite(p.Location))
}

// KnowsModes implements volume.Writing.KnowsModes.
func (t *through) KnowsModes(at wire.Location) bool {
	p, err := t.Below(context.Background(), at, wire.File)
	return err == nil && p.Parts == nil && t.objects.KnowsModes(p.Location)
}

// past returns an error about a field of the request if something at a place would be in an encrypted folder without being encrypted.
func (t *through) past(field string, at wire.Location, kind wire.EntryKind) error {
	return t.pastSince(field, at, kind, time.Time{})
}

// Exposes implements queue.Places.
func (t *through) Exposes(at wire.Location, kind wire.EntryKind, since time.Time) error {
	return t.pastSince("", at, kind, since)
}

// pastSince is past for the encrypted folders that were made after a time. As long as the store cannot be read, only files on this computer can
// be used, and they do not wait for it. Then nobody notices that.
func (t *through) pastSince(field string, at wire.Location, kind wire.EntryKind, since time.Time) error {
	if t.own.store.State() != store.Ready {
		return nil
	}
	id, err := t.Past(at, kind, since)
	if err != nil || id == "" {
		return err
	}
	if _, isVault := t.vaults.vault(id); isVault {
		err := errPastVault(t.Label(id), id)
		if field != "" {
			err.(*wire.Error).Details.Field = field
		}
		return err
	}
	refused := wire.Errorf(wire.CodeBadRequest, "This folder is encrypted. Use “%s”, or the files can be read there by everybody.", t.Label(id))
	c, err := t.own.store.Connection(id)
	if leavesFiles, _ := strconv.ParseBool(c.Options["no_data_encryption"]); err == nil && leavesFiles { // somebody has set it up like that in rclone
		refused = wire.Errorf(wire.CodeBadRequest, "This folder belongs to “%s”, which cannot open what comes there directly. Use “%[1]s”.", t.Label(id))
	}
	refused.Details = &wire.Details{Field: field, Connection: id}
	return refused
}

// refused is ownFiles.refused for each form of a name.
func (t *through) refused(ctx context.Context, field, connection string, paths []string, into bool) error {
	below, places := map[string][]string{}, map[string][]lens.Place{} // by connection
	for _, path := range paths {
		forms, err := t.Forms(ctx, wire.Location{Connection: connection, Path: path})
		if err != nil {
			continue // every step asks again
		}
		for _, p := range forms {
			switch {
			case isFixed(p) && !into:
				return errParts(p.Asked).(*queue.Refused).Err.(*wire.Error).WithField(field)
			case p.Parts == nil:
				below[p.Connection], places[p.Connection] = append(below[p.Connection], p.Path), append(places[p.Connection], p)
			}
		}
	}
	for id, all := range below {
		if err := t.own.refused(ctx, field, id, all, into); err != nil {
			return places[id][0].Error(err, places[id][1:]...)
		}
	}
	return nil
}

// check is ownFiles.check for each form of a name.
func (t *through) check(ctx context.Context, at wire.Location) error {
	forms, err := t.Forms(ctx, at)
	if err != nil {
		return err
	}
	for _, p := range forms {
		if p.Parts != nil {
			continue
		}
		if err := t.own.check(ctx, p.Location); err != nil {
			return p.Error(err)
		}
	}
	return nil
}

// findShown is ownFiles.findShown. What a volume shows in an encrypted folder has nothing to do with its password, so nobody gets there
// through it.
func (t *through) findShown(ctx context.Context, connection string, paths ...string) (map[string]turned, error) {
	below := map[string][]lens.Place{} // by connection
	for _, path := range paths {
		forms, err := t.Forms(ctx, wire.Location{Connection: connection, Path: path})
		if err != nil && t.own.store.State() != store.Ready {
			return nil, err // one more look for the next path could be one more window that asks for a password
		}
		if err != nil {
			continue // whoever uses the path gets the error
		}
		for _, p := range forms {
			if p.Parts == nil {
				below[p.Connection] = append(below[p.Connection], p)
			}
		}
	}
	all := map[string]turned{}
	for id, places := range below {
		names := make([]string, len(places))
		for i, p := range places {
			names[i] = p.Path
		}
		found, err := t.own.findShown(ctx, id, names...)
		if err != nil {
			return nil, err
		}
		for _, p := range places {
			if one, ok := found[p.Path]; ok && p.IsSealed() {
				return nil, errInVolume(one.volume)
			} else if ok {
				all[p.Asked.Path] = one
			}
		}
	}
	return all, nil
}
