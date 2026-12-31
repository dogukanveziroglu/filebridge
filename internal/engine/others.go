package engine

import (
	"context"
	"iter"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file looks for things of somebody else in a folder of an encrypted one, before that is deleted for good. The user has seen them only in
// grey, and nobody can bring them back.

// stays returns cannot_erase if something in a thing in the trash does not open with the password. at is its place, and alive is called for
// each folder, because there can be many.
func (t *through) stays(ctx context.Context, at wire.Location, thing queue.Erased, alive func(things int64)) error {
	var other string
	var err error
	switch {
	case thing.Hidden != nil && thing.Kind == wire.Folder:
		other, err = t.hiddenOfOthers(ctx, wire.Location{Connection: at.Connection, Path: thing.Hidden.Path}, thing.Hidden.Known, alive)
	case thing.Hidden == nil && (thing.Kind == wire.Folder || thing.Kind == ""):
		other, err = t.ofOthers(ctx, at, alive)
	}
	if err != nil || other == "" {
		return err
	}
	return wire.Errorf(wire.CodeCannotErase, "“%s” in it is not encrypted with the password of this folder, so it can belong to somebody else. Put “%s” back, take that file out of it on the server, and delete the rest again", other, thing.Name)
}

// isForeign reports whether something that a list shows belongs to somebody else. What systems leave everywhere, and what is left of
// filebridge, does not count.
func isForeign(e wire.Entry) bool {
	return e.Kind == wire.Foreign && !names.IsTemporary(e.Name) && !names.IsJunk(e.Name)
}

// looked is a folder in which ofOthers looks, or has looked.
type looked struct {
	at    wire.Location
	mtime *time.Time
	above *looked
	print names.Print
}

// way goes up from a folder, see names.LeadsBack.
func (f *looked) way() iter.Seq[names.Step] {
	return func(yield func(names.Step) bool) {
		for ; f.above != nil; f = f.above {
			above := f.above
			if !yield(names.Step{Below: wire.Entry{Name: lastName(f.at.Path), MTime: f.mtime}, Print: func() names.Print { return above.print }}) {
				return
			}
		}
	}
}

// ofOthers returns the name of something in a folder, or deeper in it, that belongs to somebody else, or "". Only the link goes away with the
// folder, and never what is behind it, so nobody has to look there. The error of a folder that nobody can list is that of the thing: nobody
// knows what is in it. The same holds for a list that leaves something out: an erase finds that all the same.
func (t *through) ofOthers(ctx context.Context, at wire.Location, alive func(things int64)) (string, error) {
	for todo := []*looked{{at: at}}; len(todo) > 0; todo = todo[1:] {
		dir := todo[0]
		p, err := t.Below(ctx, dir.at, wire.Folder)
		if err != nil {
			return "", err
		}
		l, err := t.own.List(ctx, p.Location)
		alive(0)
		switch code := wire.CodeOf(err); {
		case err == nil:
		case code == wire.CodePathNotFound || code == wire.CodeNotAFolder: // an earlier call has moved it, or it is something else, and Erase sees that
			continue
		default:
			if isLink, asked := t.own.IsLink(ctx, p.Location, ""); asked == nil && isLink {
				continue
			}
			return "", t.errorAt(ctx, err, p)
		}
		list := p.List(l)
		shown, other, folders := list.Entries, "", []*looked(nil)
		for _, name := range l.Dead { // the link itself goes too
			if other == "" && isForeign(p.Entry(wire.Entry{Name: name, Path: p.Path + "/" + name, Kind: wire.Link})) {
				other = name
			}
		}
		for _, e := range shown {
			switch {
			case e.Kind == wire.Folder && !names.IsTrash(e.Name) && !names.IsTemporary(e.Name):
				folders = append(folders, &looked{at: wire.Location{Connection: at.Connection, Path: e.Path}, mtime: e.MTime, above: dir})
			case other == "" && isForeign(e):
				other = e.Name
			}
		}
		if other == "" && len(folders) == 0 && !list.Unseen {
			continue
		}
		child := "" // some servers tell only by that
		if len(l.Entries) > 0 {
			child = l.Entries[0].Name
		}
		// Most servers show a link as the folder to which it leads. Some do not even say it if somebody asks.
		switch isLink, err := t.own.IsLink(ctx, p.Location, child); {
		case isLink, names.LeadsBack(shown, l.FollowsLinks, dir.way()) > 0:
			continue
		case err != nil && wire.CodeOf(err).Retryable():
			return "", t.errorAt(ctx, err, p)
		}
		switch {
		case other != "":
			return other, nil
		case list.Unseen:
			return "", wire.Errorf(wire.CodeCannotErase, "“%s” has something in it that cannot be shown here, so it can belong to somebody else. Look at it on the server: %s", lastName(dir.at.Path), list.Lost)
		}
		dir.print = names.PrintOf(shown)
		todo = append(todo, folders...)
	}
	return "", nil
}

// hiddenOfOthers is ofOthers for a folder that a bucket with versions hides. Nothing is there to be listed, but the queue knows the keys of
// what was in it.
func (t *through) hiddenOfOthers(ctx context.Context, at wire.Location, known func(part int) ([]queue.Object, error), alive func(things int64)) (string, error) {
	p, err := t.place(ctx, at, wire.Folder)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{} // the folders in it
	for part := 0; ; part++ {
		objects, err := known(part)
		if err != nil || len(objects) == 0 {
			return "", err
		}
		alive(0)
		for _, o := range objects {
			parts := strings.Split(strings.TrimPrefix(o.Name, "/"), "/") // the last one is empty for the marker of a folder
			for i, name := range parts {
				e, isFolder := wire.Entry{Name: name, Path: p.Path + "/" + strings.Join(parts[:i+1], "/"), Kind: wire.File}, i < len(parts)-1
				if isFolder && names.IsTrash(name) || !isFolder && name == "" {
					break
				}
				if isFolder {
					if e.Kind = wire.Folder; seen[e.Path] {
						continue
					}
					seen[e.Path] = true
				}
				if name == "" { // no program of ours makes such a key
					return strings.TrimPrefix(o.Name, "/"), nil
				}
				if e = p.Entry(e); isForeign(e) {
					return e.Name, nil
				}
			}
		}
	}
}
