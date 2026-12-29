package volume

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about links at the server. Programs see them as what they lead to, so whoever deletes a folder goes through a link in it, and
// would empty the folder behind it, which can be outside of the volume and belong to others. On a disk only the link goes. So what is behind
// a link stays as it is: no program can delete it, rename it to a place that is not behind the same link, or change who can use it.
//
// Editors have to delete their own temporary files. So a program can take away what it has made there itself, or has given its name, unless
// it has read the list of the folder since: nobody deletes a folder without that.

// linkAnswer is what a server has said about a place. It counts as long as a list does.
type linkAnswer struct {
	isLink bool
	until  time.Time
}

// isLink asks the server whether something is a link. child is the name of something in it at the server, or empty, and then a no is not
// remembered: some servers know better if they get one.
func (w *writable) isLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	c := w.writes
	c.mu.Lock()
	links := c.links // another one takes its place when everything is forgotten
	is, began := links[at], time.Now()
	c.mu.Unlock()
	if began.Before(is.until) {
		return is.isLink, nil
	}
	isLink, err := w.with.Steps.IsLink(ctx, at, child)
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(links) >= mostPairs {
		clear(links)
	}
	if now := time.Now(); isLink || child != "" {
		links[at] = linkAnswer{isLink, now.Add(min(max(10*now.Sub(began), shortestList), longestList))}
	}
	return isLink, nil
}

// behind returns the folder nearest to something in this volume that is a link, or "". That of the volume itself does not count, because
// the user has chosen it. isThere is false if the server does not have the thing itself.
func (w *writable) behind(ctx context.Context, path string, isThere bool) (link string, err error) {
	folder, child := split(path)
	if !isThere {
		child = ""
	}
	for folder != "" {
		if isLink, err := w.isLink(ctx, w.place(folder), child); err != nil || isLink {
			return folder, err
		}
		folder, child = split(folder)
	}
	return "", nil
}

// mayTake returns ErrLink if a program would take something away from behind a link. to is where that will be in the volume, or "" if it is
// deleted. What only this computer has can also go if the server does not answer: it can be put back, and nothing changes at the server.
func (w *writable) mayTake(ctx context.Context, path, to string, isThere bool, by Program) error {
	c, at := w.writes, w.place(path)
	folder, name := split(path)
	target, _ := split(to)
	c.mu.Lock()
	isOwn := c.made[c.madeBy(by, at)]
	c.mu.Unlock()
	if folder == "" || to != "" && target == folder || isOwn || w.with.IsKept(name) {
		return nil
	}
	asking, cancel := ctx, func() {}
	if !isThere { // or a server that is silent would take all the time of the call, and the deletion would never come
		asking, cancel = context.WithTimeout(ctx, answerLimit/2)
	}
	defer cancel()
	link, err := w.behind(asking, path, isThere)
	if err == nil && link != "" && to != "" {
		var other string
		if other, err = w.behind(asking, to, false); err == nil && other == link {
			return nil
		}
	}
	switch {
	case err != nil && !isThere && ctx.Err() == nil:
		return nil
	case err != nil || link == "":
		return err
	}
	return w.stopsAt(link)
}

// mayChange returns ErrLink if a program would change who can use something at the server that is behind a link. Whoever does that with all
// of a folder does not follow a link on a disk.
func (w *writable) mayChange(ctx context.Context, path string, by Program) error {
	c := w.writes
	c.mu.Lock()
	_, isOwn := c.made[c.madeBy(by, w.place(path))] // such as a folder of an archive, which gets its permissions when all is in it
	c.mu.Unlock()
	if isOwn {
		return nil
	}
	link, err := w.behind(ctx, path, true)
	if err != nil || link == "" {
		return err
	}
	return w.stopsAt(link)
}

func (w *writable) stopsAt(link string) error {
	w.warn(fmt.Sprintf("“%s” is a link at the server. Programs see a folder there, but they cannot delete what is behind it, take it away or change its permissions: on a disk, they would find only the link. To delete the link, or something behind it, use the connection in filebridge. If programs work there all the time, mount “%s” as a folder of its own.", link, link))
	return ErrLink
}

// mayReplace returns ErrLink if a program would save in a file that is a link. The new content could only get the name if the link went, and
// what it leads to would stay as it was.
func (w *writable) mayReplace(ctx context.Context, path string) error {
	isLink, err := w.isLink(ctx, w.place(path), "")
	if err != nil || !isLink {
		return err
	}
	w.warn(fmt.Sprintf("“%s” is a link at the server, so programs cannot save there. Save in the file to which it leads.", path))
	return ErrLink
}

// hasMade notes that a program has made something at a place, or has given a file that name. For a folder that says nothing about what is in
// it. The caller holds the lock.
func (w *writes) hasMade(by Program, at wire.Location, kind wire.EntryKind) {
	if len(w.made) >= mostPairs {
		clear(w.made)
	}
	if by != (Program{}) {
		w.made[w.madeBy(by, at)] = kind == wire.File
	}
}

// unmakes forgets who has made what was at a place or below it: it is gone, and what comes there now is something else. The caller holds the lock.
func (w *writes) unmakes(at wire.Location) {
	maps.DeleteFunc(w.made, func(key pairKey, _ bool) bool {
		return key.at.Connection == at.Connection && isIn(key.at.Path, at.Path)
	})
}

// madeBy is the key of made. The caller holds the lock.
func (w *writes) madeBy(by Program, at wire.Location) pairKey { return pairKey{w.pairs.keyOf(by), at} }

// Lists implements Writable.
func (w *writable) Lists(folder Node, by Program) {
	c, at := w.writes, w.place(folder.Path)
	c.mu.Lock()
	defer c.mu.Unlock()
	who := c.madeBy(by, at).programKey
	for key := range c.made {
		if key.programKey == who && folderOf(key.at) == at {
			delete(c.made, key)
		}
	}
}
