package transfer

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file deletes for good on WebDAV servers. They show a link as the file or the folder that it leads to, and
// nothing in the protocol says that, or that another disk is mounted in a folder. Whoever deletes a folder
// there, with a walk of our own or with one request, can empty what is somewhere else. So folders stay.
//
// A file goes with one DELETE. Only two kinds of servers are known to take away a link then and not what it leads
// to, and only on a disk of their own, see rcl.DAVServer. On all others, everything stays. So does the
// empty folder of the operation: a server would delete it together with what it does not show.

// davErasing is a call of Erase on a WebDAV server.
type davErasing struct {
	*erasing
	server  rcl.DAVServer
	last    *item // knows of a request without an answer
	things  []*davThing
	shown   map[string]wire.Entry // what the last look into the folder has shown
	hasSent bool                  // something that can change the server
	stop    error                 // why this call sends nothing more
}

type davThing struct {
	queue.Erased
	name      string // as the connection writes it
	wasSeen   bool   // the server has shown it during this call
	canBeGone bool   // the server was asked to delete it, and has not refused
	why       error  // it is still there; nil if the next call has to go on with it
}

// looksAfter is how many files are deleted between two looks into their folder. Some servers need seconds
// for a list of 10,000 names.
const looksAfter = 500

func (w *erasing) onWebDAV(ctx context.Context) error {
	d := &davErasing{erasing: w, last: w.files.reserved(w.Folder.Connection, w.folder)}
	for _, t := range w.Things {
		path, err := w.b.Path(w.Folder.Path + "/" + t.Name)
		if err != nil || folderOf(path) != w.folder {
			return wire.Errorf(wire.CodeInternal, "%q cannot be the name of something in %q", t.Name, w.folder)
		}
		d.things = append(d.things, &davThing{Erased: t, name: nameOf(path)})
	}
	var err error
	d.server, err = w.b.DAVServer(ctx, w.folder)
	isOther := wire.CodeOf(err) == wire.CodeCannotErase
	if err != nil && !(isOther && w.Ask) {
		return err
	}
	if err := d.look(ctx); err != nil {
		return err
	}
	if w.Ask {
		// Nothing was ever sent to another server, so nobody has to wait for it. And what it does not show can be a
		// link that leads nowhere.
		if isOther {
			return nil
		}
		if err := d.report(ctx, d.things); err != nil {
			return err
		}
		names := make([]string, len(d.things))
		for i, t := range d.things {
			names[i] = t.name
		}
		if len(names) == 0 { // then it is about everything that a request can have been for
			names = slices.Collect(maps.Keys(d.shown))
		}
		if slices.ContainsFunc(names, d.mayGoOn) {
			return errStillAtIt
		}
		return nil
	}
	for left := d.things; len(left) > 0; {
		tried := 0
		for d.stop == nil && tried < min(len(left), looksAfter) {
			left[tried].why = cmp.Or(d.erase(ctx, left[tried]), errStillShown)
			tried++
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := d.look(ctx); err != nil {
			return cmp.Or(d.stop, err)
		}
		if last := left[tried-1]; d.isShown(last) {
			if d.stop != nil {
				last.why = nil
			}
		} else {
			d.stop = nil // the answer was lost, but it is gone
		}
		if err := d.report(ctx, left[:tried]); err != nil {
			return cmp.Or(d.stop, err)
		}
		if d.stop != nil {
			return d.stop
		}
		left = left[tried:]
	}
	return nil
}

var (
	errStillShown = errors.New("it says that it has deleted it, but still shows it")
	errStillAtIt  = wire.Errorf(wire.CodeRemoteTimeout, "%w", because{"the server may still be deleting what it was asked for", queue.ErrAtWork})
)

func (d *davErasing) isShown(t *davThing) bool {
	_, isShown := d.shown[t.name]
	return isShown
}

// mayGoOn reports whether the server can still be at work on a request to delete a file. Only the engine that has
// sent it knows which one that is. After a restart, it can be any file that is still there.
func (d *davErasing) mayGoOn(name string) bool {
	since := d.last.unanswered
	if since.IsZero() {
		since = d.files.started
	} else if d.last.about != name {
		return false
	}
	return d.shown[name].Kind == wire.File && time.Since(since) < goesOnFor
}

// look reads the folder of the operation. One answer shows both that something is gone and that the folder
// is not.
func (d *davErasing) look(ctx context.Context) error {
	shown, err := d.b.EntriesIn(ctx, d.folder)
	if err == nil {
		err = d.noLinkAbove(ctx)
	}
	if err != nil {
		return d.failed(err)
	}
	d.shown = shown
	for _, t := range d.things {
		t.wasSeen = t.wasSeen || d.isShown(t)
	}
	return nil
}

// noLinkAbove returns an error if a folder of the trash can be a link. Somebody else who may write into the
// folder above could have put it there, to have something deleted that he cannot delete himself. On a
// Nextcloud nobody can make a link without the rights of the Nextcloud itself. Apache does not list links.
func (d *davErasing) noLinkAbove(ctx context.Context) error {
	if d.server != rcl.ApacheDAV {
		return nil
	}
	for path := d.folder; ; path = folderOf(path) {
		names, _, err := d.b.NamesIn(ctx, folderOf(path))
		if err != nil {
			return err
		}
		if !slices.Contains(names, nameOf(path)) {
			return wire.Errorf(wire.CodeChanged, "the server does not list %q, so it is probably a symbolic link, and nobody knows where that leads", path)
		}
		if queue.IsTrash(nameOf(path)) {
			return nil
		}
	}
}

// failed changes the error of a look if its code would say that nothing has happened, but something was
// deleted before.
func (d *davErasing) failed(err error) error {
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound, wire.CodeChanged:
		if d.hasSent {
			return wire.Errorf(wire.CodeRemoteError, "while things in %q were deleted, something has happened to it: %s", d.folder, textOf(err))
		}
	}
	return err
}

// report says what has become of things, after a look.
func (d *davErasing) report(ctx context.Context, things []*davThing) error {
	var gone []*davThing
	hasAsked, deleted := false, int64(0)
	for _, t := range things {
		isThere := d.isShown(t)
		switch {
		case t.wasSeen && !isThere:
			deleted++
		case !t.wasSeen:
			var err error
			if isThere, err = d.isHidden(ctx, t); err != nil {
				return err
			}
			hasAsked = true
		}
		switch {
		case !isThere:
			gone = append(gone, t)
		case t.why != nil && !d.Ask:
			d.ended(t.Name, t.canBeGone, d.reason(t))
		}
	}
	if hasAsked {
		if err := d.b.CheckFolder(ctx, d.folder); err != nil {
			return d.failed(err)
		}
	}
	if deleted > 0 {
		d.wentAway(ctx, deleted)
	}
	for _, t := range gone {
		d.ended(t.Name, false, nil)
	}
	return nil
}

// isHidden asks for a thing that the list of the folder does not have, and says why it stays if it can be there.
// Apache lists no links, but describes what they lead to, and refuses that if they lead nowhere.
func (d *davErasing) isHidden(ctx context.Context, t *davThing) (bool, error) {
	_, err := d.b.CheckDAVFile(ctx, d.server, d.folder+"/"+t.name)
	switch {
	case d.isAboutAll(err):
		return false, err
	case wire.CodeOf(err) != wire.CodePathNotFound:
		t.why = wire.Errorf(wire.CodeCannotErase, "the server does not list %q, but does not say that it is gone either. So it is probably a symbolic link, which nobody can tell from what it leads to. Delete it on the server itself, in %q, and take it off the list", t.Name, d.folder)
	case t.Kind == wire.Folder:
		// The engine never deletes one, so this is not its work.
		t.why = wire.Errorf(wire.CodePathNotFound, "the server does not show %q in %q. Somebody has taken it away, or it is a symbolic link that leads nowhere from there. Take it off the list", t.Name, d.folder)
	default:
		return false, nil // an engine that was killed has deleted it, for example
	}
	return true, nil
}

// reason is why a thing is still there, in words for the user.
func (d *davErasing) reason(t *davThing) error {
	if errors.As(t.why, new(*wire.Error)) {
		return t.why
	}
	return wire.Errorf(d.b.CodeOf(t.why), "the server has not deleted %q: %s", t.Name, textOf(t.why))
}

// isAboutAll reports whether an error means that no other request would fare better.
func (d *davErasing) isAboutAll(err error) bool {
	if err == nil {
		return false
	}
	code := d.b.CodeOf(err)
	return code.Retryable() || code == wire.CodeRemoteAuthFailed
}

// erase asks the server to delete a thing, if that is a file. Without an error, only a look says whether it is
// gone.
func (d *davErasing) erase(ctx context.Context, t *davThing) error {
	found, isShown := d.shown[t.name]
	switch {
	case !isShown:
		return errors.New("it was not there a moment ago")
	case found.Kind == "":
		return wire.Errorf(wire.CodeCannotErase, "nobody can tell what %q in the trash is, because the server lists it twice", t.Name)
	}
	if err := d.check(t.Erased, found); err != nil {
		return err
	}
	if found.Kind != wire.File {
		return wire.Errorf(wire.CodeCannotErase, "over WebDAV, filebridge deletes only files for good, because nobody can see from here whether %q is a symbolic link, or has one or another disk in it. The server could empty what is there. Delete it on the server itself, in %q, and take it off the list", t.Name, d.folder)
	}
	// The list can be from before hundreds of deletions.
	found, err := d.b.CheckDAVFile(ctx, d.server, d.folder+"/"+t.name)
	if err == nil {
		err = d.check(t.Erased, found)
	}
	if err == nil {
		err = d.send(ctx, t)
	}
	if d.stop == nil && d.isAboutAll(err) {
		d.stop = err
	}
	return err
}

// send sends the one request that changes the server. If it gets no answer, it is the last one of this call.
func (d *davErasing) send(ctx context.Context, t *davThing) error {
	if ctx.Err() != nil || !d.begins(t.Name) {
		return cmp.Or(context.Cause(ctx), context.Canceled)
	}
	d.hasSent = true
	rcl.Patience(ctx, moveLimit)
	// The server goes on when nobody waits any more. Whoever wants to know the end needs the answer.
	outlives, end := d.files.runtime.Outlive(ctx)
	defer end()
	status, err := d.b.DeleteOnDAV(outlives, d.folder+"/"+t.name)
	t.canBeGone = !hasRefused(status)
	switch {
	case status == http.StatusLocked && d.mayGoOn(t.name):
		d.stop = errStillAtIt // it is probably its own work on the last request that has locked it
	case hasAnswered(status):
		if d.last.about == t.name {
			d.last.unanswered = time.Time{}
		}
		d.wentAway(ctx, 0) // only a look knows more
	case !rcl.WasNotSent(err):
		d.last.unanswered, d.last.about = time.Now(), t.name
		if !d.isAboutAll(err) {
			d.stop = wire.Errorf(wire.CodeRemoteTimeout, "nobody knows whether the server has got the request: %w", err)
		}
	}
	return err
}

// hasAnswered reports whether a status says that a WebDAV server is done with a request. A gateway in front
// of it can give up while the server goes on.
func hasAnswered(status int) bool {
	return status != 0 && status <= http.StatusNotImplemented || status == http.StatusInsufficientStorage
}

// hasRefused reports whether a status says that a WebDAV server has done nothing.
func hasRefused(status int) bool {
	return status/100 == 3 || status/100 == 4 || status == http.StatusNotImplemented
}
