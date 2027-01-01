package transfer

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
)

// This file deletes things on an SFTP server for good. Every request names a whole path, so between a look and
// a request somebody can exchange a folder for a link, and some servers follow links where others do not. The
// rules are:
//
//   - Everything gets a REMOVE first, which no server that somebody has read follows a link for. So a link
//     goes by itself, whatever the server says about it. What is refused, and is certainly a folder, comes next.
//   - Before anybody looks into a folder, it is moved into a folder that only this account can change: work.
//     The server refuses that if a disk is mounted there, also a part of the same disk. Afterwards
//     nobody else can exchange it any more.
//   - Somebody can still exchange the folders around work. So nobody else may see the names in work, and nothing is
//     touched there but these names, which are in no other folder.
//   - Not every server shows a link as one, and not every RMDIR leaves a folder alone that has something in it.
//     So both are tried out in work, once in each call, before the first folder is touched.
//   - "There is no such file" as the answer to a request proves nothing. Only a look does.

const (
	// requestsAtOnce is how many requests are on their way at the same time, for all things together.
	requestsAtOnce = 32
	thingsAtOnce   = 16
	foldersAtOnce  = 16 // of one thing
	// listFor is how long a list may be read before its first names are deleted: one of 500,000 files needs
	// 5,000 requests one after the other. If even the first answer takes longer, OpenSSH keeps the folder
	// open until the connection ends. mostListFor is for a folder in which the first names stay.
	listFor     = 2 * time.Second
	mostListFor = 30 * time.Second
	// lookFor is how long the list of one folder may take before anything is deleted, and mostLooked how many
	// folders are looked at then.
	lookFor    = 10 * time.Second
	mostLooked = 200_000
	// mostTries is how often something is tried again although the last time has changed nothing.
	mostTries = 3
)

// onSFTP is run for an SFTP server.
func (w *erasing) onSFTP(ctx context.Context) error {
	return w.b.WithSFTP(ctx, w.folder, func(c *pkgsftp.Client, at func(path string) string) error {
		ctx, end := context.WithCancelCause(ctx)
		defer end(nil)
		s := &erasingOnSFTP{
			erasing: w, ctx: ctx, end: end, c: c, at: at,
			slots: make(chan struct{}, requestsAtOnce), call: rand.Text()[:10],
		}
		s.ownDisk = sync.OnceValue(func() uint64 {
			disk, _ := s.diskOf(at(w.folder))
			return disk
		})
		if err := s.checkFolders(); err != nil {
			return err
		}
		each(w.Things, thingsAtOnce, s.erase)
		return context.Cause(ctx)
	})
}

type erasingOnSFTP struct {
	*erasing
	ctx     context.Context
	end     context.CancelCauseFunc // ends all of it, with the reason
	c       *pkgsftp.Client
	at      func(path string) string
	slots   chan struct{}
	call    string        // makes the names in work unique
	ownDisk func() uint64 // the number of the one with the trash, or 0 if nobody knows it

	closed   sync.Once // see closeTrash
	closeErr error
	trash    atomic.Pointer[onServer] // what the folder of the operation has to look like since then

	testing  sync.Mutex // see testServer
	isTested bool
	testErr  error
	owner    *uint32 // of what this account makes, or nil if that could not be tried
}

// ask sends one request, unless the call has ended. A lost connection ends the call.
func (s *erasingOnSFTP) ask(request func() error) error {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-s.ctx.Done():
	}
	if s.ctx.Err() != nil {
		return context.Cause(s.ctx)
	}
	err := request()
	if err != nil && !rcl.IsAnswerOfSFTP(err) {
		// Perhaps only an answer that the library does not understand.
		if _, lost := s.c.Getwd(); lost != nil && !rcl.IsAnswerOfSFTP(lost) {
			s.end(err)
			return err
		}
	}
	s.wentAway(s.ctx, 0)
	if named := (*os.PathError)(nil); errors.As(err, &named) {
		return named.Err // whoever reads it knows the path in another form
	}
	return err
}

// onServer is what the server says about something.
type onServer struct {
	wire.Entry
	mode  os.FileMode
	owner uint32
}

func (o *onServer) isFolder() bool { return o != nil && o.Kind == wire.Folder }

// look describes something without following a link, and returns nil if the server says that there is nothing, see
// hasNoLink. LSTAT alone is not enough: ProFTPD follows links there, and what has a target is a link all the same.
func (s *erasingOnSFTP) look(at string) (*onServer, error) {
	var isLink bool
	var other sync.WaitGroup
	other.Go(func() {
		isLink = s.ask(func() error { _, err := s.c.ReadLink(at); return err }) == nil
	})
	var info os.FileInfo
	err := s.ask(func() (err error) { info, err = s.c.Lstat(at); return err })
	other.Wait()
	switch {
	case s.ctx.Err() != nil:
		return nil, context.Cause(s.ctx)
	case isLink:
		return &onServer{Entry: wire.Entry{Kind: wire.Link}}, nil
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}
	found := &onServer{Entry: wire.Entry{Kind: wire.Special}, mode: info.Mode()}
	if attributes, ok := info.Sys().(*pkgsftp.FileStat); ok {
		found.owner = attributes.UID
	}
	switch mode := info.Mode(); {
	case mode.IsRegular():
		size := info.Size()
		found.Kind, found.Size = wire.File, &size
	case mode.IsDir():
		found.Kind = wire.Folder
	case mode&os.ModeSymlink != 0:
		found.Kind = wire.Link
	}
	if t := info.ModTime(); rcl.SaysTime(t) {
		found.MTime = &t
	}
	return found, nil
}

// hasNoLink makes sure that nothing is at a place where look has found nothing. If a server follows links in
// LSTAT and has no READLINK, a link that leads nowhere looks like nothing.
func (s *erasingOnSFTP) hasNoLink(at string) bool {
	return errors.Is(s.ask(func() error { _, err := s.c.ReadLink(at); return err }), os.ErrNotExist)
}

// checkFolders returns an error unless the folders of the trash are there and are no links. Somebody who may
// write beside them could lead the engine somewhere else with one.
func (s *erasingOnSFTP) checkFolders() error {
	for {
		trash := s.trash.Load()
		err := s.lookAtFolders(trash)
		if s.trash.Load() == trash {
			return err
		}
		// closeTrash has changed the rights meanwhile, so an answer can have the old ones. Only a new look shows whether that is still the
		// same folder.
	}
}

// lookAtFolders is checkFolders with what closeTrash has seen before the looks, or nil.
func (s *erasingOnSFTP) lookAtFolders(trash *onServer) error {
	ways := s.ways()
	errs := make([]error, len(ways))
	var looks sync.WaitGroup
	for i, path := range ways {
		looks.Go(func() {
			found, err := s.look(s.at(path))
			switch {
			case err != nil:
				errs[i] = err
			case found == nil:
				errs[i] = wire.Errorf(wire.CodePathNotFound, "%q does not exist", path)
			case !found.isFolder():
				errs[i] = wire.Errorf(wire.CodeChanged, "%q is a link or something else, and not the folder of these things", path)
			case path == s.folder && trash != nil && found.isOther(trash):
				errs[i] = wire.Errorf(wire.CodeChanged, "somebody has put another folder in the place of %q", path)
			}
		})
	}
	looks.Wait()
	for _, err := range errs { // the first one says more
		if err != nil {
			return err
		}
	}
	return nil
}

// closeTrash takes the rights in the folder of the operation from all other accounts, once for the call. One that
// shares the folder could otherwise open work in the moment in which it is made, and see the names in it from then on.
func (s *erasingOnSFTP) closeTrash() error {
	s.closed.Do(func() {
		at := s.at(s.folder)
		found, err := s.look(at)
		if err == nil && found.isFolder() && found.mode&0o077 != 0 {
			refusal := s.ask(func() error { return s.c.Chmod(at, found.mode.Perm()&0o700) })
			if refusal != nil && s.canOthersWrite() { // whatever it says, others may still do so
				s.closeErr = errOpen
				return
			}
			found, err = s.look(at) // the disk of some servers has no permissions, and they say yes all the same
		}
		if err == nil && !found.isFolder() {
			err = wire.Errorf(wire.CodeChanged, "%q is not there any more, or a link leads to it", s.folder)
		}
		if s.closeErr = err; err == nil {
			s.trash.Store(found)
		}
	})
	return s.closeErr
}

var errOpen = wire.Errorf(wire.CodeRemoteDenied, "other accounts may change what is in the trash here, and the server does not let filebridge forbid that; so a link could turn up where a folder was, and filebridge deletes no folder for good here; do it with another program")

// isOther reports whether this is another folder than the one that closeTrash has seen. Nobody else can make one with
// the same owner that is closed.
func (o *onServer) isOther(trash *onServer) bool {
	return o.owner != trash.owner || o.mode != trash.mode
}

// canOthersWrite reports whether another account may change names in the trash or beside it.
func (s *erasingOnSFTP) canOthersWrite() bool {
	ways := s.ways()
	return slices.ContainsFunc(append(ways, folderOf(ways[0])), func(path string) bool {
		var info os.FileInfo
		err := s.ask(func() (err error) { info, err = s.c.Stat(cmp.Or(s.at(path), ".")); return err })
		return err != nil || info.Mode()&0o022 != 0
	})
}

// areStillThere is checkFolders once other things can be gone already. If they are not, the call ends.
func (s *erasingOnSFTP) areStillThere() bool {
	err := s.checkFolders()
	if err != nil {
		s.end(wire.Errorf(wire.CodeRemoteError, "the folder of the trash has gone away while things in it were deleted: %s", textOf(err)))
	}
	return err == nil
}

// diskOf returns the number of the disk with a folder. Two folders with the same number can be on different
// disks all the same: a part of a disk that is mounted once more has the number of the disk.
func (s *erasingOnSFTP) diskOf(at string) (uint64, error) {
	if _, ok := s.c.HasExtension("statvfs@openssh.com"); !ok {
		return 0, errors.ErrUnsupported
	}
	var disk *pkgsftp.StatVFS
	if err := s.ask(func() (err error) { disk, err = s.c.StatVFS(at); return err }); err != nil {
		return 0, err
	}
	return disk.Fsid, nil
}

// erase deletes one thing and says how that has ended, unless the call ends before.
func (s *erasingOnSFTP) erase(t queue.Erased) {
	if s.ctx.Err() != nil {
		return
	}
	path, err := s.place(t)
	if err == nil && !itemID.MatchString(t.ID) {
		err = wire.Errorf(wire.CodeInternal, "%q cannot be a part of a file name", t.ID)
	}
	if err != nil {
		s.ended(t.Name, false, err)
		return
	}
	e := &thingOnSFTP{
		erasingOnSFTP: s, thing: t, place: s.at(path), shown: path, stuck: make(map[string]bool),
		works: [2]string{s.at(below(s.folder, "fb-"+t.ID+".partial")), s.at(below(s.folder, "fb-"+t.ID+"-2.partial"))},
	}
	isThere, err := e.run()
	for try := 1; err != nil && e.isDisturbed.Load() && try < mostTries; try++ {
		e.isDisturbed.Store(false)
		e.remains, e.next, e.stuck = rcl.Remains{}, nil, make(map[string]bool)
		isThere, err = e.run()
	}
	if err != nil {
		e.areStillThere() // if all of the trash has gone away meanwhile, that is no reason about this thing
	}
	if s.ctx.Err() == nil && (err != nil || !isThere) {
		s.ended(t.Name, err != nil && e.partly.Load(), err)
	}
}

// thingOnSFTP is one thing that is to be deleted.
type thingOnSFTP struct {
	*erasingOnSFTP
	thing queue.Erased
	place string
	shown string // the place as people write it
	work  string // the folder beside it in which its folders are emptied, one of works
	// works are two names, because the server can do what an earlier call has asked for at any moment, if the connection was lost before
	// the answer. So where that one has worked, this one only takes away what is left, and gives its own folder the other name. Nothing
	// that comes late gets into that, or takes it away.
	works [2]string

	remains rcl.Remains
	partly  atomic.Bool  // something of it is gone or has another place
	names   atomic.Int64 // that this call has used in work
	// isDisturbed says that a request of an earlier call has just made work or taken it away. That is over then, so this call begins again,
	// as the next one would.
	isDisturbed atomic.Bool
	// hasVanished says that something was not at its place any more, and that this call has not deleted it.
	hasVanished atomic.Bool

	mu    sync.Mutex
	next  []folderInWork
	stuck map[string]bool // names in work that stay
}

// folderInWork waits to be emptied. shown is where it was before.
type folderInWork struct{ name, shown string }

// nameInWork is what the names in work look like: a number for something that was moved there, or a word for
// something of testServer.
var nameInWork = regexp.MustCompile(`^fb-[A-Za-z0-9]+-([0-9]+|link|folder)$`)

func (e *thingOnSFTP) newName() string { return fmt.Sprintf("fb-%s-%d", e.call, e.names.Add(1)) }

// run deletes the thing. isThere says that it is still there, for a call that only asks. An error is about
// this thing alone.
func (e *thingOnSFTP) run() (isThere bool, err error) {
	found, err := e.look(e.place)
	var works [len(e.works)]*onServer
	if err == nil && e.thing.Kind != wire.File { // which never had anything there
		var errs [len(e.works)]error
		sideBySide(len(works), len(works), func(i int) { works[i], errs[i] = e.look(e.works[i]) })
		err = cmp.Or(errs[0], errs[1])
	}
	hasWork := works[0] != nil || works[1] != nil
	switch {
	case e.Ask:
		for i, work := range works {
			if e.work = e.works[i]; err == nil && found != nil && work.isFolder() {
				e.wasUsed()
				e.putAway()
			}
		}
		if err != nil || found != nil || hasWork || !e.hasNoLink(e.place) {
			return true, nil // or nobody can say, and then the next call finds out
		}
		return e.confirm() != nil, nil
	case err != nil:
		return true, err
	}
	if hasWork && !e.begins(e.thing.Name) {
		return true, nil
	}
	for i, work := range works {
		if e.work = e.works[i]; work != nil {
			e.wasUsed()
			if found, err = e.goOn(work, found); err != nil {
				return true, err
			}
		}
	}
	e.work = e.unused()
	if found == nil && e.hasNoLink(e.place) {
		return false, e.confirm()
	}
	if found != nil {
		if err := e.check(e.thing, found.Entry); err != nil {
			return true, err
		}
	}
	if found != nil {
		stays, err := e.tellLinks(e.thing, func(path string) (bool, error) {
			// The path is as the connection writes it. The server can have another name for the same place.
			found, err := e.look(e.at(strings.TrimSuffix(e.shown+"/"+path, "/")))
			return found != nil && found.Kind == wire.Link, err
		})
		if err != nil {
			e.end(err)
		}
		if err != nil || stays != nil {
			return true, stays
		}
	}
	// Right before the first request that changes something, because somebody else can have exchanged one of
	// them for a link.
	if !e.areStillThere() || !e.begins(e.thing.Name) {
		return true, nil
	}
	folder, _, hasDeleted := e.takeFile(e.place, e.shown)
	// The server has shown a link as what it leads to, or as nothing if that is not there now.
	if hasDeleted && (found == nil || found.isFolder()) && len(e.thing.Holds) > 0 {
		if err := e.link(e.thing.Name, ""); err != nil {
			e.end(err)
			return true, nil
		}
	}
	if folder != nil {
		if !e.partly.Load() { // by what goOn has done
			e.rests(e.thing.Name)
		}
		if !found.isFolder() {
			e.isDisturbed.Store(found == nil && !e.partly.Load()) // it has just come back to its place, see makeRoom
			return true, errOther(e.thing.Name)
		}
		if err := e.prepare(); err != nil {
			return true, err
		}
		if !e.areStillThere() || !e.begins(e.thing.Name) {
			return true, nil
		}
		e.takeFolder(e.place, e.shown, folder.mode)
		e.emptyWork(false, false)
	}
	if err := e.remains.Err(); err != nil {
		return true, err
	}
	return false, e.confirm()
}

// wasUsed notes that an earlier call has worked in work.
func (e *thingOnSFTP) wasUsed() {
	e.files.mu.Lock()
	defer e.files.mu.Unlock()
	last := e.files.items[idOfName(e.Folder.Connection, e.folder)] // which this call has reserved
	if last.works == nil {
		last.works = make(map[string]time.Time)
	}
	last.works[e.work] = time.Now()
}

// unused returns the name for work that no earlier call has used, or not for the longest time.
func (e *thingOnSFTP) unused() string {
	e.files.mu.Lock()
	defer e.files.mu.Unlock()
	last := e.files.items[idOfName(e.Folder.Connection, e.folder)]
	if last.works[e.works[1]].Before(last.works[e.works[0]]) {
		return e.works[1]
	}
	return e.works[0]
}

// putAway removes work if the last call was interrupted before anything of the thing has got there. Then the thing is
// as it was, and somebody can put it back, so nobody would ever remove work.
func (e *thingOnSFTP) putAway() {
	entries, isAll, err := e.list(e.work, listFor)
	if err != nil || !isAll {
		return
	}
	var kinds []string // of the things of testServer
	for _, info := range entries {
		parts := nameInWork.FindStringSubmatch(info.Name())
		if parts == nil || parts[1] != "link" && parts[1] != "folder" {
			return
		}
		kinds = append(kinds, parts[1])
	}
	for i, info := range entries {
		at := e.work + "/" + info.Name()
		if kinds[i] == "folder" {
			_ = e.removeTest(at)
		} else {
			_ = e.ask(func() error { return rcl.RemoveOnSFTP(e.c, at) })
		}
	}
	_ = e.removeWork()
}

// goOn deletes what an earlier call has left in work, and returns what is at the place of the thing then.
func (e *thingOnSFTP) goOn(work, found *onServer) (*onServer, error) {
	e.hasVanished.Store(false)
	if !work.isFolder() {
		return found, errTaken(e.work)
	}
	entries, _, err := e.list(e.work, listFor)
	if err != nil {
		e.isDisturbed.Store(errors.Is(err, os.ErrNotExist))
		return found, err
	}
	hasMoved := false
	var tests []string
	for _, info := range entries {
		switch parts := nameInWork.FindStringSubmatch(info.Name()); {
		case parts != nil && parts[1] == "folder":
			tests = append(tests, e.work+"/"+info.Name())
		case parts != nil:
			hasMoved = hasMoved || parts[1] != "link"
		case found != nil:
			e.isDisturbed.Store(true) // that was before the look at work, see makeRoom
			return found, errTaken(e.work)
		case !e.areStillThere():
			return found, nil
		default:
			// It is the thing itself, see makeRoom.
			e.partly.Store(true)
			if err := e.ask(func() error { return e.c.Rename(e.work, e.place) }); err != nil {
				left, lookErr := e.look(e.work)
				e.isDisturbed.Store(lookErr == nil && left == nil)
				return found, err
			}
			return e.look(e.place)
		}
	}
	if hasMoved {
		e.partly.Store(true)
	}
	for _, check := range []func() error{e.closeTrash, e.testServer, e.closeWork} {
		if err := check(); err != nil {
			if hasMoved { // what was in work has gone away with it, and no request of the engine does that
				e.isDisturbed.Store(false)
			}
			return found, err
		}
	}
	for _, at := range tests { // or they would get a number, and the next call would take them for the thing
		_ = e.removeTest(at)
	}
	e.emptyWork(true, !hasMoved)
	if err := e.remains.Err(); err != nil {
		return found, err
	}
	if hasMoved && found != nil { // before the look at work, and it can have got there since
		if found, err = e.look(e.place); err == nil && found != nil {
			err = errOther(e.thing.Name)
		}
	}
	return found, err
}

func errTaken(work string) error {
	return wire.Errorf(wire.CodeChanged, "something else has the name %q, which the engine needs to delete the folder", nameOf(work))
}

// confirm returns nil only if nothing is at the place, and if the folder of the trash is seen after that.
// Without its disk, everything seems to be gone.
func (e *thingOnSFTP) confirm() error {
	left, err := e.look(e.place)
	if err == nil && left != nil {
		e.isDisturbed.Store(!e.partly.Load()) // nothing was there, so it can be the thing after all, see makeRoom
		err = errOther(e.thing.Name)
	}
	if err == nil && e.hasVanished.Load() && e.thing.Kind != wire.File { // perhaps into the place of work, see makeRoom
		for _, at := range e.works {
			if left, err = e.look(at); err == nil && left != nil {
				e.isDisturbed.Store(true)
				err = errTaken(at)
			}
			if err != nil {
				return err
			}
		}
	}
	if err == nil {
		e.areStillThere()
	}
	return err
}

// stays notes that something cannot be deleted. at is where it is now.
func (e *thingOnSFTP) stays(at, shown string, err error) {
	if e.ctx.Err() != nil {
		return
	}
	if now := strings.TrimPrefix(at, e.at(e.folder)); !strings.HasSuffix(shown, now) {
		err = fmt.Errorf("%w (it is at %q now)", err, e.folder+now)
	}
	e.remains.Add(shown, err)
}

func (e *thingOnSFTP) deleted() {
	e.partly.Store(true)
	e.wentAway(e.ctx, 1)
}

// take deletes something, or moves it into work if it is a folder with something in it. It reports whether
// nothing is at the place any more.
func (e *thingOnSFTP) take(at, shown string) bool {
	folder, isGone, _ := e.takeFile(at, shown)
	return isGone || folder != nil && e.takeFolder(at, shown, folder.mode)
}

// takeFile deletes something that is no folder. A folder is left alone and returned. isGone without hasDeleted says that
// nothing was at the place.
func (e *thingOnSFTP) takeFile(at, shown string) (folder *onServer, isGone, hasDeleted bool) {
	refusal := e.ask(func() error { return rcl.RemoveOnSFTP(e.c, at) })
	if refusal == nil {
		e.deleted()
		return nil, true, true
	}
	found, err := e.look(at)
	switch {
	case err != nil:
		e.stays(at, shown, err)
	case found.isFolder():
		return found, false, false
	case found == nil && (errors.Is(refusal, os.ErrNotExist) || e.hasNoLink(at)):
		e.hasVanished.Store(true)
		return nil, true, false
	default:
		e.stays(at, shown, refusal)
	}
	return nil, false, false
}

// takeFolder deletes a folder if it is empty, and else moves it into work.
func (e *thingOnSFTP) takeFolder(at, shown string, mode os.FileMode) bool {
	// OpenSSH on Windows shows a junction as a folder, and here deletes only the junction. It has to come
	// after the look, because ProFTPD follows links for it.
	err := e.ask(func() error { return e.c.RemoveDirectory(at) })
	switch {
	case err == nil:
		e.deleted()
		return true
	case errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist):
		if found, lookErr := e.look(at); lookErr == nil && found == nil {
			e.hasVanished.Store(true)
			return true
		}
		e.stays(at, shown, err)
		return false
	}
	return e.moveToWork(at, shown, mode)
}

// moveToWork gives a folder a place where nobody else can change it, and where no other disk is.
func (e *thingOnSFTP) moveToWork(at, shown string, mode os.FileMode) bool {
	f := folderInWork{e.newName(), shown}
	move := func(to string) func() error { return func() error { return e.c.Rename(at, e.work+"/"+to) } }
	err := e.ask(move(f.name))
	isOpened := false
	if isDenied(err) && mode&0o700 != 0o700 {
		// The folder itself has to be writable, because it gets another one above it. If it still does not
		// move, it can be the folder of a mounted disk, so it gets its old mode back.
		if e.ask(func() error { return e.c.Chmod(at, 0o700) }) == nil {
			isOpened = true
			if err = e.ask(move(f.name)); err != nil {
				_ = e.c.Chmod(at, mode) // also after a pause
			}
		}
	}
	if err != nil {
		if found, lookErr := e.look(at); lookErr == nil && found == nil {
			e.hasVanished.Store(true)
			return true
		}
		e.stays(at, shown, whyNotMoved(err))
		return false
	}
	e.partly.Store(true)
	// Somebody can have mounted a disk in the moment in which the server has moved the folder. Then it has
	// come along, and the server refuses to move it once more.
	at = e.work + "/" + f.name
	last := folderInWork{e.newName(), shown}
	if err := e.ask(move(last.name)); err != nil {
		e.keep(f, whyNotMoved(err))
		return true
	}
	// Only this look counts, because nobody else can change what has this name now.
	found, err := e.look(e.work + "/" + last.name)
	switch {
	case err != nil:
		e.keep(last, err)
	case found.isFolder():
		e.enter(last, found.mode)
	case found != nil && isOpened:
		e.keep(last, because{"somebody has just exchanged it for a link, and what that leads to can have other permissions now", rcl.ErrMoved})
	case found != nil: // somebody has just exchanged it, perhaps for a link
		if err := e.ask(func() error { return rcl.RemoveOnSFTP(e.c, e.work+"/"+last.name) }); err != nil {
			e.keep(last, err)
		} else {
			e.deleted()
		}
	}
	return true
}

// isDenied reports whether the server has refused a RENAME because of the permissions. Those that are built with
// package sftp say that only in the text.
func isDenied(err error) bool {
	return errors.Is(err, os.ErrPermission) || err != nil && strings.Contains(err.Error(), "permission denied")
}

// whyNotMoved is the reason if a server does not move a folder. Most give none if a disk is mounted there.
func whyNotMoved(err error) error {
	text := strings.ToLower(err.Error())
	is := func(part string) bool { return strings.Contains(text, part) }
	switch {
	case isDenied(err):
		return because{err.Error(), os.ErrPermission}
	case errors.Is(err, os.ErrNotExist):
		return rcl.ErrMoved
	case is(`"failure"`), is(`""`), is("busy"), is("cross-device"):
		return because{fmt.Sprintf("the server does not let it be moved; another disk may be mounted there, or a program uses it (%v)", err), rcl.ErrDisk}
	}
	return fmt.Errorf("the server does not let it be moved: %w", err)
}

// enter plans to empty a folder in work.
func (e *thingOnSFTP) enter(f folderInWork, mode os.FileMode) {
	if mode&0o700 != 0o700 {
		// Without the right to write, nothing in it could be deleted. If the server refuses this, it refuses
		// that too, and says why.
		_ = e.ask(func() error { return e.c.Chmod(e.work+"/"+f.name, 0o700) })
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.next = append(e.next, f)
}

// keep notes that something in work stays. The error is nil if there is a reason already.
func (e *thingOnSFTP) keep(f folderInWork, err error) {
	if err != nil {
		e.stays(e.work+"/"+f.name, f.shown, err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stuck[f.name] = true
}

// prepare makes work, and makes sure that a folder can be deleted there. After an error, work is gone again.
func (e *thingOnSFTP) prepare() error {
	if err := e.closeTrash(); err != nil {
		return err
	}
	if err := e.makeWork(); err != nil {
		return err
	}
	for _, check := range []func() error{e.testServer, e.findDisk, e.closeWork} {
		if err := check(); err != nil {
			_ = e.removeWork()
			return err
		}
	}
	return nil
}

// makeWork makes the folder in which the thing is emptied.
func (e *thingOnSFTP) makeWork() error {
	makeIt := func() error { return e.c.Mkdir(e.work) }
	err := e.ask(makeIt)
	if err == nil {
		return nil
	}
	hint := ""
	isThere := func() bool { // neither of them was before
		e.isDisturbed.Store(slices.ContainsFunc(e.works[:], func(at string) bool {
			work, lookErr := e.look(at)
			return lookErr == nil && work != nil
		}))
		return e.isDisturbed.Load()
	}
	if !isThere() && !errors.Is(err, os.ErrPermission) {
		hint = "; perhaps its disk is full"
		if _, isOpenSSH := e.hasReadlink(); isOpenSSH {
			if err := e.findDisk(); err != nil {
				return err
			}
			for range mostTries {
				if !e.makeRoom() {
					isThere() // also the thing itself, if a request of an earlier makeRoom has just come
					break
				}
				if err = e.ask(makeIt); err == nil {
					return nil
				}
			}
		}
	}
	return wire.Errorf(e.b.CodeOf(err), "the server cannot make a folder in the trash, which is needed to delete a folder%s: %w", hint, err)
}

// makeRoom deletes one part of the thing, and reports whether that has worked. On a full disk nobody can make a
// folder, and that is when people empty the trash. So the thing itself is work for a moment. If the call ends
// there, goOn gives it its place back. Nothing can be tried out on such a disk, so the server has to be OpenSSH.
func (e *thingOnSFTP) makeRoom() (hasWorked bool) {
	if !e.areStillThere() || !e.begins(e.thing.Name) {
		return false
	}
	if e.ask(func() error { return e.c.RemoveDirectory(e.place) }) == nil {
		e.deleted()
		return true
	}
	if e.ask(func() error { return e.c.Rename(e.place, e.work) }) != nil {
		return false // takeFolder finds out why
	}
	e.partly.Store(true)
	defer func() {
		_ = e.ask(func() error { return e.c.Rename(e.work, e.place) })
		e.remains = rcl.Remains{} // whatever stays is there again at the next look
	}()
	found, err := e.look(e.work)
	if err != nil || !found.isFolder() {
		return false
	}
	entries, _, err := e.list(e.work, listFor)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(info os.FileInfo) bool {
		name := info.Name()
		if e.ctx.Err() != nil || !isName(name) || !e.take(e.work+"/"+name, e.shown+"/"+name) {
			return false
		}
		e.emptyFolders()
		return true
	})
}

// hasReadlink reports whether READLINK works on this server: it says of a folder that this is no link, which only the
// system can know, and of nothing that there is nothing. isOpenSSH says that it does so like OpenSSH, or like others that
// have taken over its source. There, RMDIR certainly leaves a folder alone that has something in it.
func (s *erasingOnSFTP) hasReadlink() (works, isOpenSSH bool) {
	folder := s.at(s.folder)
	var status *pkgsftp.StatusError
	err := s.ask(func() error { _, err := s.c.ReadLink(folder); return err })
	if !errors.As(err, &status) {
		return false, false
	}
	isOpenSSH = status.FxCode() == pkgsftp.ErrSSHFxBadMessage
	works = (isOpenSSH || strings.Contains(strings.ToLower(err.Error()), "invalid argument")) && s.hasNoLink(folder+"/fb-"+s.call)
	return works, works && isOpenSSH
}

// testServer finds out in work, once for the call, whether folders can be deleted on this server.
func (e *thingOnSFTP) testServer() error {
	e.testing.Lock()
	defer e.testing.Unlock()
	if e.isTested {
		return e.testErr
	}
	var tests sync.WaitGroup
	var rmdirErr error
	tests.Go(func() { rmdirErr = e.testRmdir() })
	e.testErr = e.testLinks()
	tests.Wait()
	if e.testErr == nil {
		e.testErr = rmdirErr
	}
	if e.testErr != nil {
		if work, err := e.look(e.work); err == nil && work == nil { // which says nothing about the server
			e.isDisturbed.Store(true)
			return e.testErr
		}
	}
	e.isTested = true
	return e.testErr
}

// testLinks returns an error unless the server shows a link as one. Otherwise everything that links lead to
// would be deleted.
func (e *thingOnSFTP) testLinks() error {
	at := e.work + "/fb-test-link" // always the same, so an earlier one that the server has kept is good enough
	// It leads to work itself, whatever a server does with it. Some expect the two names in the other order, and
	// refuse this one, because there is a "." everywhere.
	if e.ask(func() error { return e.c.Symlink(".", at) }) != nil {
		_ = e.ask(func() error { return e.c.Symlink(at, ".") })
	}
	found, err := e.look(at)
	if err != nil {
		return err
	}
	works := false
	if found != nil {
		works = found.Kind == wire.Link
		err = e.ask(func() error { return rcl.RemoveOnSFTP(e.c, at) })
		if errors.Is(err, os.ErrNotExist) { // the request of an earlier call has just taken it away
			err = nil
		}
	} else { // SFTPGo makes no links, and neither does a disk with FAT
		works, _ = e.hasReadlink()
	}
	if !works {
		return wire.Errorf(wire.CodeCannotErase, "nobody can tell on this server whether a folder is a link to another one, so filebridge deletes no folder for good here; do it with another program")
	}
	return err
}

// testRmdir returns an error unless RMDIR leaves a folder alone that has something in it. rclone knows servers that
// do not (backend/sftp/sftp.go:1941), and there it would also delete what is on a disk that is mounted inside.
func (e *thingOnSFTP) testRmdir() error {
	at := e.work + "/fb-" + e.call + "-folder" // a new one, whose owner is this account
	err := e.ask(func() error { return e.c.Mkdir(at) })
	if err == nil {
		err = e.ask(func() error { return e.c.Mkdir(at + "/in") })
	}
	if err != nil {
		_ = e.removeTest(at)
		if _, isOpenSSH := e.hasReadlink(); isOpenSSH {
			return nil
		}
		return wire.Errorf(e.b.CodeOf(err), "the server cannot make a folder in the trash, which is needed to delete a folder: %w", err)
	}
	refusal := e.ask(func() error { return e.c.RemoveDirectory(at) })
	found, err := e.look(at)
	switch {
	case err != nil:
		return err
	case refusal == nil || !found.isFolder():
		return wire.Errorf(wire.CodeCannotErase, "this server deletes a folder together with everything in it, also with what is on a disk that is mounted there, so filebridge deletes no folder for good here; do it with another program")
	}
	e.owner = &found.owner
	return e.removeTest(at)
}

// removeTest removes what testRmdir has made.
func (e *thingOnSFTP) removeTest(at string) error {
	_ = e.ask(func() error { return e.c.RemoveDirectory(at + "/in") })
	return e.ask(func() error { return e.c.RemoveDirectory(at) })
}

// closeWork makes sure that work belongs to this account, and that nobody else can change what is in it. Otherwise
// somebody could exchange a folder there for a link at any time.
func (e *thingOnSFTP) closeWork() error {
	work, err := e.look(e.work)
	switch {
	case err != nil:
		return err
	case !work.isFolder():
		e.isDisturbed.Store(work == nil)
		return wire.Errorf(wire.CodeChanged, "somebody has taken the folder %q in the trash away, which is needed to delete a folder", nameOf(e.work))
	}
	err = e.ask(func() error { return e.c.Chmod(e.work, 0o700) })
	isOwn := err == nil
	if e.owner != nil {
		isOwn = work.owner == *e.owner
	}
	switch {
	case !isOwn:
		return wire.Errorf(wire.CodeRemoteDenied, "the folder %q in the trash belongs to somebody else", nameOf(e.work))
	case err != nil && work.mode&0o022 != 0:
		return errOpen
	}
	return nil // nobody else may write there, or the disk has no permissions and the server says yes all the same
}

// removeWork removes work if it is empty. The error is ErrMoved if it is not there any more.
func (e *thingOnSFTP) removeWork() error {
	found, err := e.look(e.work)
	if err != nil {
		return err
	}
	if !found.isFolder() {
		return rcl.ErrMoved
	}
	return e.ask(func() error { return e.c.RemoveDirectory(e.work) })
}

// emptyWork deletes everything in work, and work itself. If something stays, remains has the reason. isRest says
// that there can be something from an earlier call, and isEmpty that nothing was in it at the last look then.
func (e *thingOnSFTP) emptyWork(isRest, isEmpty bool) {
	// Only this file gives such names, and nobody else can see them. So if there is another one, somebody has put
	// another folder in the place of work, or a link to one, and nothing there may be touched.
	isOther := func(info os.FileInfo) bool {
		name := info.Name()
		return !nameInWork.MatchString(name) || !isRest && !strings.HasPrefix(name, "fb-"+e.call+"-")
	}
	var seen passes
	for patience := listFor; e.ctx.Err() == nil; {
		// What was just moved can be in a folder of somebody else, if he was quick enough. So nobody looks into it
		// before this.
		if !e.areStillThere() {
			return
		}
		e.emptyFolders()
		refusal := e.removeWork()
		if refusal == nil {
			return
		}
		// If nothing was left in it, an earlier request to remove it has come just now.
		isDone := isEmpty && !e.hasVanished.Load()
		if errors.Is(refusal, rcl.ErrMoved) {
			if !isDone {
				e.remains.Add(e.shown, refusal)
			}
			return
		}
		entries, isAll, err := e.list(e.work, patience)
		if isDone && errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			e.stays(e.work, e.shown, err)
			return
		}
		rest := withoutThem(entries, e.stuck)
		switch {
		case slices.ContainsFunc(rest, isOther):
			e.remains.Add(e.shown, because{"somebody has put something else in the place of the folder in which it was to be deleted", rcl.ErrMoved})
			return
		case !isAll && len(rest) == 0 && patience < mostListFor:
			patience *= 2
		case len(rest) == 0 && len(e.stuck) > 0:
			return
		case seen.areEnough(rest):
			e.stays(e.work, e.shown, whyNotEmpty(refusal, rest))
			return
		default:
			each(rest, requestsAtOnce, func(info os.FileInfo) {
				if name := info.Name(); !e.take(e.work+"/"+name, e.shown) {
					e.keep(folderInWork{name, e.shown}, nil)
				}
			})
			isEmpty = isRest && isAll
		}
	}
}

// emptyFolders empties the folders in work that wait for it, and those that turn up in them.
func (e *thingOnSFTP) emptyFolders() {
	for e.ctx.Err() == nil {
		e.mu.Lock()
		folders := e.next
		e.next = nil
		e.mu.Unlock()
		if len(folders) == 0 {
			return
		}
		each(folders, foldersAtOnce, e.empty)
	}
}

// empty deletes everything in a folder in work and then the folder. The folders in it go to work.
func (e *thingOnSFTP) empty(f folderInWork) {
	at := e.work + "/" + f.name
	var mu sync.Mutex
	stays := make(map[string]bool)
	var seen passes
	var refusal error
	for patience := listFor; e.ctx.Err() == nil; {
		entries, isAll, err := e.list(at, patience)
		if err != nil {
			if found, lookErr := e.look(at); lookErr != nil || found != nil {
				e.keep(f, err)
			}
			e.hasVanished.Store(true)
			return
		}
		rest := withoutThem(entries, stays)
		if (isAll || len(rest) > 0) && seen.areEnough(rest) {
			e.keep(f, whyNotEmpty(refusal, rest))
			return
		}
		each(rest, requestsAtOnce, func(info os.FileInfo) {
			name := info.Name()
			if !isName(name) {
				e.stays(at, f.shown, errName(name))
			} else if e.take(at+"/"+name, f.shown+"/"+name) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			stays[name] = true
		})
		switch {
		case e.ctx.Err() != nil:
			return
		case !isAll && len(rest) > 0:
			continue // with the next part of the list
		case !isAll && patience < mostListFor:
			patience *= 2
			continue
		case !isAll:
			e.keep(f, errors.New("its list takes too long"))
			return
		case len(stays) > 0:
			e.keep(f, nil)
			return
		}
		if refusal = e.ask(func() error { return e.c.RemoveDirectory(at) }); refusal == nil {
			e.deleted()
			return
		}
		if found, lookErr := e.look(at); lookErr == nil && found == nil {
			e.hasVanished.Store(true)
			return
		}
	}
}

// passes counts how often a folder was read again for nothing. Its names can be gone by the answers of the server
// and still be there, a file that is open gets another name on some disks when it is deleted, and a folder can
// have something in it that the server does not show.
type passes struct {
	last  []os.FileInfo
	count int // of all, and in vain of those that have brought nothing new
	vain  int
}

// areEnough is asked before each pass, with the names of the list that are not known to stay.
func (p *passes) areEnough(names []os.FileInfo) bool {
	before := make(map[string]bool, len(p.last))
	for _, info := range p.last {
		before[info.Name()] = true
	}
	isNew := func(info os.FileInfo) bool { return !before[info.Name()] && !rcl.IsRest(info.Name()) }
	if p.count > 0 && !slices.ContainsFunc(names, isNew) {
		p.vain++
	}
	p.count++
	p.last = names
	return p.vain == mostTries
}

// withoutThem returns the entries of a list whose names are not among some others.
func withoutThem(entries []os.FileInfo, others map[string]bool) []os.FileInfo {
	return slices.DeleteFunc(entries, func(info os.FileInfo) bool { return others[info.Name()] })
}

// whyNotEmpty is the reason if a server does not remove a folder. Most give none. rest is what it shows there,
// although nothing should be left.
func whyNotEmpty(refusal error, rest []os.FileInfo) error {
	if errors.Is(refusal, os.ErrPermission) {
		return refusal
	}
	for _, info := range rest {
		if !rcl.IsRest(info.Name()) {
			return fmt.Errorf("%w; the server still shows %q in it", rcl.ErrNotEmpty, info.Name())
		}
	}
	return rcl.ErrNotEmpty
}

// list reads a folder, or as much of its list as comes in the given time.
func (s *erasingOnSFTP) list(at string, patience time.Duration) (entries []os.FileInfo, isAll bool, err error) {
	isAll = true
	err = s.ask(func() error {
		ctx, cancel := context.WithTimeout(s.ctx, patience)
		defer cancel()
		var err error
		entries, err = s.c.ReadDirContext(ctx, at)
		if ctx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
			isAll, err = false, nil
		}
		return err
	})
	return entries, isAll, err
}

// findDisk returns an error if another disk is mounted in the thing, before anything is deleted. It only sees
// what the server says about its disks, and only folders that it may read. What it does not see turns up
// when the folder is to be moved, but then a part of the thing is gone.
func (e *thingOnSFTP) findDisk() error {
	own := e.ownDisk()
	if own == 0 {
		return nil
	}
	type folder struct{ at, shown string }
	var mu sync.Mutex
	found := ""
	folders := 0
	for now := []folder{{e.place, e.shown}}; len(now) > 0 && found == "" && folders < mostLooked && e.ctx.Err() == nil; {
		folders += len(now)
		var next []folder
		each(now, requestsAtOnce, func(f folder) {
			// A list can show a link as a folder, and then this could go in circles.
			if seen, err := e.look(f.at); err != nil || !seen.isFolder() {
				return
			}
			disk, err := e.diskOf(f.at)
			if err == nil && disk != own {
				mu.Lock()
				defer mu.Unlock()
				found = f.shown
				return
			}
			entries, _, _ := e.list(f.at, lookFor)
			mu.Lock()
			defer mu.Unlock()
			for _, info := range entries {
				if name := info.Name(); info.IsDir() && isName(name) {
					next = append(next, folder{f.at + "/" + name, f.shown + "/" + name})
				}
			}
		})
		now = next
	}
	if found == "" {
		return nil
	}
	return wire.Errorf(wire.CodeInUse, "nothing of %q was deleted, because another disk is mounted at %q; unmount it first", e.thing.Name, found)
}

// isName is false for a name with which a path would lead somewhere else. The library makes ".." of the name
// "x/..", and "." of an empty one.
func isName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func errName(name string) error {
	return fmt.Errorf("the server shows the name %q, which nothing can have", name)
}
