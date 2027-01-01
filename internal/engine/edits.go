package engine

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/desktop"
	"github.com/dogukanveziroglu/filebridge/internal/edits"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins files that are open in programs to the rest of the engine. See docs/design/browser.md, section 3, "Files that are open in a program".

// openFolder is where the copies of such files are, or "" if this user has no home folder. It is no hidden one, because programs from a snap do not see
// those. home is the one that was chosen with --home.
func openFolder(home string) string {
	if home == "" {
		home = volumesFolder()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, "Open files")
}

func (c *realCore) openEdits(logger *slog.Logger, unsent spool.Spool, folder, stateDir string) (*edits.Service, error) {
	if real, err := filepath.EvalSymlinks(stateDir); err == nil { // see openDrops
		stateDir = real
	}
	return edits.Open(context.Background(), edits.Config{
		DB:      c.db,
		Spool:   unsent,
		Folder:  folder,
		State:   stateDir,
		Files:   forEdits{c},
		Queue:   &transfers{c.queue, c, c.queue},
		Sending: c.queue.Steps(),
		Logger:  logger,
		Told:    c.volumes.Told,
		Shut: func(at wire.Location) *wire.ErrorPayload { // in the order of volume.Unsent
			if paused := c.queue.WhyAllWaits(); paused != nil {
				return paused
			}
			if locked, ok := errors.AsType[*wire.Error](c.locked()); ok {
				return &wire.ErrorPayload{Code: locked.Code, Message: locked.Message}
			}
			return c.queue.Shut(at)
		},
		At:    c.onThisComputer,
		Check: c.mayEdit,
		Knows: func(connection string) bool {
			_, err := c.files.own.store.Connection(connection)
			return connection == wire.LocalID || wire.CodeOf(err) != wire.CodeNotFound
		},
		MayUse: func() error {
			if behind := c.files.own.shown.behind(); behind != nil {
				if v, _, ok := behind(folder); ok {
					return wire.Errorf(wire.CodeCannotWrite, "filebridge would keep the copies of open files in %s, but “%s” is shown there. Show it in another folder.", folder, v.Name)
				}
			}
			return nil
		},
		Keep:   c.keepEdit,
		Booted: desktop.Booted,
	})
}

// forEdits is what an edit asks a server, through the gates of the queue.
type forEdits struct{ core *realCore }

func (f forEdits) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return f.core.queue.Steps().Seen(ctx, at)
}

func (f forEdits) IgnoresCase(ctx context.Context, at wire.Location) (bool, error) {
	return f.core.queue.Steps().IgnoresCase(ctx, at)
}

func (f forEdits) Longest(at wire.Location) int {
	if longest := f.core.files.Room(at).Longest; longest > 0 {
		return longest
	}
	return 255
}

// mostLinks is how many links somebody follows from one to the next.
const mostLinks = 10

// mayEdit implements edits.Config.Check.
func (c *realCore) mayEdit(ctx context.Context, at wire.Location, isReadOnly bool) (edits.Place, error) {
	is := edits.Place{At: at}
	connection, err := c.Get(at.Connection)
	if err == nil {
		err = checkFiles("connection", connection)
	}
	if err == nil && at.Path == "" {
		err = refuseNew(wire.CodeBadRequest, "choose a file")
	}
	if err == nil {
		err = checkPath("path", at.Path)
	}
	if err == nil {
		err = c.checkDrive(ctx, "path", at, false)
	}
	if err != nil {
		return is, err
	}
	p, err := c.files.Below(ctx, at, wire.File)
	if err != nil {
		return is, err
	}
	if p.Parts != nil {
		return is, refuseNew(wire.CodeBadRequest, "choose a file")
	}
	// Below stops at a Cryptomator vault, even when the vault itself is on this disk.
	is.IsEncrypted = p.IsSealed() || c.files.vaults.isVault(p.Location)
	if !is.IsEncrypted && p.Location == at && c.files.own.IsLocal(at) {
		is.File, err = c.pathOnDisk(ctx, at)
		return is, err
	}
	// Whatever a person has to answer first, such as about the key of the server, comes at once, and not when somebody waits for a window.
	if found, err := c.queue.Steps().Seen(ctx, at); err != nil {
		return is, err
	} else if found.Kind == wire.Folder {
		return is, refuseNew(wire.CodeBadRequest, "%q is a folder; choose a file", at.Path)
	}
	if isReadOnly {
		return is, nil
	}
	if isInTrash(at.Path) || isReserved(at.Path) {
		return is, refuseNew(wire.CodeCannotWrite, "%q is in the trash of filebridge. Put it back first, or open it to read.", at.Path)
	}
	if err := c.files.MayWrite(at); err != nil {
		return is, err
	}
	if is.At, err = c.behindLinks(ctx, at); err == nil && isInTrash(is.At.Path) {
		err = refuseNew(wire.CodeCannotWrite, "%q is a link into the trash of filebridge. Open it to read.", at.Path)
	}
	return is, err
}

// behindLinks returns the file to which a link leads. Nothing ever takes the place of a link, or what it stands for would be lost. Where a server does not say
// what is a link, nobody can tell.
func (c *realCore) behindLinks(ctx context.Context, at wire.Location) (wire.Location, error) {
	first := at
	for range mostLinks {
		isLink, err := c.queue.Steps().IsLink(ctx, at, "")
		if err != nil {
			return at, err
		}
		if !isLink {
			return at, nil
		}
		refused := refuseNew(wire.CodeCannotWrite, "%q is a link to another file. Open that one.", first.Path)
		info, err := c.Contents().Info(ctx, at, wire.File)
		if err != nil || info.LeadsTo == "" {
			return at, refused
		}
		to, ok := leadsInside(at.Path, info.Shown, info.LeadsTo)
		if !ok {
			return at, refuseNew(wire.CodeCannotWrite, "%q is a link to %q, which is not in this connection.", first.Path, info.LeadsTo)
		}
		at.Path = to
	}
	return at, refuseNew(wire.CodeCannotWrite, "%q is a link that leads to no file.", first.Path)
}

// leadsInside returns the path of what a link leads to, in the connection in which the link has a path. shown is that of the link as the server knows it.
func leadsInside(link, shown, leads string) (to string, ok bool) {
	if !strings.HasPrefix(leads, "/") {
		to = path.Join(path.Dir(link), leads)
	} else {
		root, isBelow := strings.CutSuffix(shown, link)
		if !isBelow || !strings.HasPrefix(root, "/") {
			return "", false
		}
		if to, ok = strings.CutPrefix(path.Clean(leads), strings.TrimSuffix(root, "/")+"/"); !ok {
			return "", false
		}
	}
	return to, to != "" && to != "." && to != ".." && !strings.HasPrefix(to, "../")
}

// keepEdit implements edits.Config.Keep.
func (c *realCore) keepEdit(ctx context.Context, content spool.File, name string, isPrivate bool, folder wire.Location) (file string, err error) {
	if folder, err = c.mayKeepIn(ctx, folder); err != nil {
		return "", err
	}
	if isPrivate {
		content = privateFile{content}
	}
	made, err := c.files.own.save(ctx, content, folder, wire.Location{Connection: folder.Connection, Path: below(folder.Path, name)})
	if err != nil {
		return "", err
	}
	if file, err = c.pathOnDisk(ctx, wire.Location{Connection: folder.Connection, Path: made.Path}); err != nil {
		return made.Path, nil // it is there all the same
	}
	return file, nil
}

// pathOnDisk is the whole path of something in the built-in connection, or in one that shows a folder of this computer.
func (c *realCore) pathOnDisk(ctx context.Context, at wire.Location) (string, error) {
	found := make(chan string, 1) // the function can still be running when named has returned
	err := c.files.own.named(ctx, at.Connection, []string{at.Path}, func(_ context.Context, names []string) error {
		found <- names[0]
		return nil
	})
	if err != nil {
		return "", err
	}
	select {
	case file := <-found:
		return file, nil
	default: // no disk has that, such as the list of the drives
		return "", wire.Errorf(wire.CodeBadRequest, "%q is no file of this computer", at.Path)
	}
}

// opened are the edits for the API.
type openedFiles struct {
	*edits.Service
	core *realCore
}

var _ api.Edits = openedFiles{}

// Edits returns the files that are open in programs, for the API.
func (c *realCore) Edits() api.Edits { return openedFiles{c.edits, c} }

// Create implements api.Edits.
func (o openedFiles) Create(ctx context.Context, n wire.NewEdit, on desktop.Session) (wire.Edit, bool, error) {
	if err := checkPath("path", n.Path); err != nil {
		return wire.Edit{}, false, err
	}
	o.core.files.vaults.opening.RLock()
	defer o.core.files.vaults.opening.RUnlock()
	o.core.using.RLock()
	defer o.core.using.RUnlock()
	if !n.Start {
		return o.Service.Create(ctx, n, nil)
	}
	if on == nil {
		return wire.Edit{}, false, errNoDesktop()
	}
	if err := desktop.CheckName(path.Base(n.Path)); err != nil { // before anything is fetched
		return wire.Edit{}, false, err
	}
	e, isNew, err := o.Service.Create(ctx, n, o.starts(on))
	if err == nil && e.ID == "" { // it is on this computer already
		err = desktop.Open(on, e.File)
	}
	return e, isNew, err
}

// starts returns what comes when a copy is here.
func (o openedFiles) starts(on desktop.Session) func(wire.Edit) {
	if on == nil {
		return nil
	}
	return func(e wire.Edit) {
		go func() { // whoever calls this looks at the copy next
			var why *wire.ErrorPayload
			if err, ok := errors.AsType[*wire.Error](desktop.Open(on, e.File)); ok {
				why = &wire.ErrorPayload{Code: err.Code, Message: err.Message, Details: err.Details}
			}
			o.Notice(e.ID, why)
		}()
	}
}

// Open implements api.Edits.
func (o openedFiles) Open(ctx context.Context, id string, how wire.OpenEdit, on desktop.Session) error {
	e, err := o.Get(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case how.Here && e.File != "":
		return o.Used(ctx, id)
	case on == nil && !how.Here:
		return errNoDesktop()
	case e.File == "":
		return wire.Errorf(wire.CodeInUse, "the copy of %q is not here yet", e.Path)
	case how.Folder:
		return desktop.Show(on, e.File)
	}
	if err := o.Used(ctx, id); err != nil {
		return err
	}
	err = desktop.Open(on, e.File)
	if err == nil {
		o.Notice(id, nil)
	}
	return err
}

// Show implements api.Edits. Nobody can name any other place of this computer here.
func (o openedFiles) Show(ctx context.Context, file string, on desktop.Session) error {
	all, err := o.List(ctx)
	if err != nil {
		return err
	}
	places := slices.Concat(all.Strays, all.Left)
	n := slices.IndexFunc(places, func(place string) bool { return string([]rune(place)) == file }) // as JSON has given it to the page, also if it is no UTF-8
	switch {
	case n < 0:
		return wire.Errorf(wire.CodeNotFound, "this file is not there any more")
	case on == nil:
		return errNoDesktop()
	}
	file = places[n]
	if n < len(all.Strays) { // the file manager shows the folder in which something is
		if inside, err := os.ReadDir(file); err == nil && len(inside) > 0 {
			file = filepath.Join(file, inside[0].Name())
		}
	}
	return desktop.Show(on, file)
}

// Answer implements api.Edits.
func (o openedFiles) Answer(ctx context.Context, id string, a wire.EditAnswer, on desktop.Session) (wire.Edit, error) {
	o.core.files.vaults.opening.RLock() // an answer can start another copy
	defer o.core.files.vaults.opening.RUnlock()
	o.core.using.RLock()
	defer o.core.using.RUnlock()
	return o.Service.Answer(ctx, id, a, o.starts(on))
}

func errNoDesktop() error {
	err := wire.Errorf(wire.CodeCannotOpen, "filebridge runs on another computer than the one in front of you, or has no desktop here, so it cannot open a program. In a terminal, use: filebridge edit")
	err.Details = &wire.Details{Missing: []string{"desktop"}}
	return err
}
