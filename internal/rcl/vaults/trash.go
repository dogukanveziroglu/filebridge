package vaults

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about the trash of a vault. It is beside DataFolder and not in the place of a folder, because an app that deletes a folder deletes
// everything in its place. See docs/design/cryptomator.md, "The trash".
//
// For people and for the queue, each folder has its trash in it, as at every server: "<folder>/.filebridge-trash/<operation>". Through an alias or a part
// of a combine nobody could name another place. What comes before the trash in such a path says nothing about where it is, so it goes on being right
// when the folder gets another name or is deleted itself.
//
// One operation can take things out of several folders. Their names are sealed with the id of the folder from which they come, so each of these has a
// folder of its own in the trash. A mark behind the operation keeps them apart, and a BackupFile says which one it is. Nothing else is needed to open
// what is in it.

// markOf is what the folder of an operation in the trash has at its end, so that two folders never have the same one.
func markOf(f cryptomator.Folder) string {
	return letters("trash of a folder", f.ID())[:names.MarkSize]
}

// letters makes a name of small letters and digits out of some texts, as long as the id of an item.
func letters(texts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(texts, "\x00")))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:]))[:26]
}

// splitTrash returns the folder of an operation in the trash to which a path leads, from the folder of the vault on, and what comes behind that. In a
// folder that was deleted can be the path of another trash, and the last one counts. isTrash is also true for a trash itself, and operation is "" then.
func splitTrash(path string) (operation string, inside []string, isTrash bool) {
	all := strings.Split(path, "/")
	for i := len(all) - 1; i >= 0; i-- {
		switch {
		case !names.IsTrash(all[i]):
			continue
		case all[i] != names.Trash && all[i] != names.VisibleTrash: // where another account has made the usual one
			return all[i], all[i+1:], true
		case i == len(all)-1:
			return "", nil, true
		}
		return all[i] + "/" + all[i+1], all[i+2:], true
	}
	return "", all, false
}

// begins returns the folder from which a way goes, and the names on it.
func (o *opened) begins(ctx context.Context, path string) (first step, names []string, err error) {
	root := step{folder: o.keys.Root()}
	if path == "" {
		return root, nil, nil
	}
	operation, names, isTrash := splitTrash(path)
	if !isTrash {
		return root, names, nil
	}
	if operation == "" {
		return root, nil, wire.Errorf(wire.CodePathNotFound, "%q does not exist", path)
	}
	o.mu.Lock()
	id, isKnown := o.trashes[operation]
	o.mu.Unlock()
	folder := o.keys.Root()
	if isKnown && id != "" {
		folder, err = o.keys.Folder([]byte(id))
	} else if !isKnown {
		folder, err = o.trashOf(ctx, operation)
	}
	shown := path
	if len(names) > 0 {
		shown = strings.TrimSuffix(path, "/"+strings.Join(names, "/"))
	}
	return step{folder: folder, path: shown, trash: operation}, names, err
}

// trashOf reads from which folder the things in the folder of an operation come. That never changes.
func (o *opened) trashOf(ctx context.Context, operation string) (cryptomator.Folder, error) {
	backup, err := o.files().Read(ctx, operation+"/"+cryptomator.BackupFile, cryptomator.MostSmall)
	switch {
	case ctx.Err() != nil:
		return cryptomator.Folder{}, context.Cause(ctx)
	case isMissing(err):
		return cryptomator.Folder{}, o.notFound(err, operation)
	case err != nil:
		return cryptomator.Folder{}, o.error(err, nil)
	}
	folder, err := o.keys.FolderOf(backup)
	if err != nil {
		return folder, o.explained(err, operation)
	}
	o.mu.Lock()
	o.trashes[operation] = folder.ID()
	o.mu.Unlock()
	return folder, nil
}

// TrashFolder makes the folder for what one operation takes out of a folder, see queue.Files.
func (t *Table) TrashFolder(ctx context.Context, at wire.Location, operation string) (string, error) {
	c, in, err := t.changes(ctx, at)
	if err != nil {
		return "", err
	}
	path, err := c.to.TrashFolder(ctx, c.o.base, operation+markOf(in.folder))
	if err != nil {
		return "", c.o.error(err, places{"": c.o.saved().Label})
	}
	path = c.o.from(path)
	backup, err := in.folder.Backup()
	if err != nil {
		return "", c.o.explained(err, at.Path)
	}
	err = c.small(ctx, path+"/"+cryptomator.BackupFile, backup, func(is []byte) bool {
		folder, err := c.o.keys.FolderOf(is)
		return err == nil && folder.ID() == in.folder.ID()
	})
	return join(at.Path, path), err
}

// Tidy removes the folder of an operation if nothing of the user is in it. Its BackupFile goes too, and the folder for a long name into which nothing
// has come, and the one for the places of a folder that was not deleted for good after all. Whether that has worked is not important.
func (t *Table) Tidy(ctx context.Context, at wire.Location) {
	operation, inside, isTrash := splitTrash(at.Path)
	if !isTrash || operation == "" || len(inside) > 0 {
		return
	}
	o, err := t.open(ctx, at.Connection)
	if err != nil {
		return
	}
	c := o.changing()
	l, err := t.below.List(ctx, o.at(operation))
	if err != nil || !listedAll(l) {
		return
	}
	l.Entries = slices.DeleteFunc(l.Entries, func(e wire.Entry) bool {
		if at := operation + "/" + e.Name; e.Kind == wire.Folder && isGathering(e.Name) && strings.HasPrefix(e.Name, gatheredPlaces) && c.hasNoPlaces(ctx, at) {
			mine, err := c.takes(ctx, at) // another engine can be about to bring something there
			return err == nil && c.restores(ctx, mine, func() {}) == nil
		}
		return false
	})
	var things []queue.Erased
	for _, e := range l.Entries {
		isOurs := e.Kind == wire.File && (e.Name == cryptomator.BackupFile || names.IsTemporary(e.Name)) // the last one is half of a BackupFile
		if e.Kind == wire.Folder && cryptomator.IsShort(e.Name) {
			inside, err := t.below.List(ctx, o.at(operation+"/"+e.Name)) // the engine can have ended before the name was there
			isOurs = err == nil && listedAll(inside) && (len(inside.Entries) == 0 || onlyName(namesOf(inside)))
		} else if e.Kind == wire.Folder && isGathering(e.Name) {
			isOurs = c.hasNoPlaces(ctx, operation+"/"+e.Name)
		}
		if !isOurs {
			return
		}
		things = append(things, erased(e))
	}
	// The BackupFile goes last. If something has come there meanwhile, it stays, or nobody could open its name.
	isLast := func(e queue.Erased) bool { return e.Name == cryptomator.BackupFile }
	for _, last := range []bool{false, true} {
		var some []queue.Erased
		for _, e := range things {
			if isLast(e) == last {
				some = append(some, e)
			}
		}
		if last {
			if now, err := t.below.List(ctx, o.at(operation)); err != nil || !listedAll(now) || len(now.Entries) != len(some) {
				return
			}
		}
		if len(some) > 0 && c.erase(ctx, operation, some) != nil {
			return
		}
	}
	o.mu.Lock()
	delete(o.trashes, operation)
	o.mu.Unlock()
	c.to.Tidy(ctx, o.at(operation))
}

// erased describes something of ours in the folder of an operation, as the server shows it now.
func erased(e wire.Entry) queue.Erased {
	one := queue.Erased{ID: letters(e.Name), Name: e.Name, Kind: e.Kind}
	if e.Kind == wire.File {
		one.Size, one.MTime = e.Size, e.MTime
	}
	return one
}

// nameOf is the name of an operation, by its folder.
func nameOf(operation string) string {
	_, name := split(operation)
	for _, trash := range []string{names.Trash, names.VisibleTrash} { // in the form in which another account has made the usual one
		name = strings.TrimPrefix(name, trash+"-")
	}
	return name
}

// erase deletes things of ours in the folder of an operation for good. The error is the first one.
func (c changing) erase(ctx context.Context, operation string, things []queue.Erased) error {
	var first error
	err := c.to.Erase(ctx, queue.Erase{Folder: c.o.at(operation), Operation: nameOf(operation), Things: things}, queue.Erasing{
		Gone: func(int64) {},
		Ended: func(_ string, _ bool, err error) {
			if first == nil {
				first = err
			}
		},
		Link: func(string, string) error { return nil },
	})
	if err != nil {
		return err
	}
	return first
}

// sameClock is how far two clocks can be apart and still count as one: some servers round the time of a file, and an answer takes its time.
const sameClock = 2 * time.Second

var errStopped = errors.New("nothing was done")
