package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
)

// This file gives things another place in their connection. After a rename the thing itself is
// somewhere else, so the queue has to know for certain what has happened. The rule is: only an answer
// of the server that refuses the rename proves that nothing has happened, and then a look at both
// places says why. Everything else is unclear until a later call has looked.

// Look implements queue.Files.
func (t *Files) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if at.Path == "" {
		return t.Stat(ctx, at)
	}
	var entry wire.Entry
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		return b.AskAgain(ctx, func() (err error) {
			entry, err = b.Look(ctx, at.Path)
			if err == nil && entry.Kind == wire.File && entry.MTime == nil {
				entry.MTime, err = b.TimeOnFTP(ctx, at.Path)
			}
			return err
		})
	})
	if err != nil {
		return wire.Entry{}, err // fn may still be running
	}
	return entry, nil
}

// IsLink implements queue.Files.
func (t *Files) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	if at.Path == "" {
		return false, nil
	}
	isLink := false
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		isLink, err = b.IsLink(ctx, at.Path, child)
		if errors.Is(err, rcl.ErrUntold) {
			err = cannotMove(untold)
		}
		return err
	})
	if err != nil {
		return false, err // fn may still be running
	}
	return isLink, nil
}

// CanMove implements queue.Files. Its answers for certain are ErrCannotMove, or a Refused error as from Move.
func (t *Files) CanMove(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		from, err := b.Path(at.Path)
		if err != nil {
			return err
		}
		if err := mayMove(b, from); err != nil {
			return err
		}
		r := &renaming{step: &step{Move: queue.Move{Kind: kind}}, b: b, from: from}
		v, err := r.check(ctx, kind != wire.Folder)
		switch {
		case v == impossible:
			return cannotMove(textOf(err)) // nothing was asked, so nobody has to hear that it is still there
		case errors.Is(err, errMounted):
			return certain(err)
		}
		return err
	})
	var mark refusal
	if errors.As(err, &mark) {
		return &queue.Refused{Err: err, Lasting: mark.lasting}
	}
	return err
}

// mayMove returns why nothing can have another place in a connection, or not what has one of these paths.
func mayMove(b *rcl.Backend, paths ...string) error {
	if err := canMove(b); err != nil {
		return err
	}
	for _, path := range paths {
		if isTop(b, path) {
			return refuse(wire.CodeBadRequest, "%q is a share or another part of the connection itself, which cannot be moved, renamed or deleted", path)
		}
	}
	return nil
}

// check returns why a rename of the thing would certainly fail, or would take along or move something else. It changes
// nothing, and is what Move and CanMove have in common. Over SMB, the rename itself looks once more.
func (r *renaming) check(ctx context.Context, isFile bool) (verdict, error) {
	switch r.b.Fs.(type) {
	case *local.Fs:
		return r.checkDisk(ctx)
	case *smb.Fs, *sftp.Fs, *ftp.Fs:
	default:
		if err := checkRequest(r.b, isFile); err != nil {
			return impossible, err
		}
	}
	return r.checkLink(ctx)
}

// checkDisk is check for the local disk.
func (r *renaming) checkDisk(ctx context.Context) (verdict, error) {
	entry, err := r.b.Look(ctx, r.from)
	if err != nil || entry.Kind == wire.Link { // the link goes, and nothing can be mounted at it
		return refused, err
	}
	mount, err := r.b.MountIn(r.from)
	switch {
	case err != nil:
		return refused, err
	case mount == "":
		return refused, nil
	}
	text := fmt.Sprintf("another disk is mounted at %q, which would go along with the folder; unmount it first", mount)
	if entry.Kind != wire.Folder {
		text = fmt.Sprintf("something else is mounted at %q; unmount it first", mount)
	}
	return busy, wire.Errorf(wire.CodeInUse, "%w", because{text, errMounted})
}

// checkRequest returns why a backend has no request that gives a file or a folder another name, or only one that could
// replace something. It is for WebDAV and all other providers.
func checkRequest(b *rcl.Backend, isFile bool) error {
	switch {
	case isFile && b.Any(func(f fs.Fs) bool { return f.Features().Move == nil }), !isFile && b.Fs.Features().DirMove == nil:
		// A combine would copy the file and then delete it.
		return errors.New("this provider cannot rename it")
	case isFile && b.Any(replacesFiles):
		return errors.New("through this kind of connection, a file with the new name could be replaced")
	}
	return nil
}

// checkLink makes sure that the server does not move what a link leads to.
func (r *renaming) checkLink(ctx context.Context) (verdict, error) {
	err := r.b.CheckLink(ctx, r.from, r.Kind)
	return unsent, r.linkError(err)
}

// linkError says for the user what the server does with a link.
func (r *renaming) linkError(err error) error {
	switch {
	case errors.Is(err, rcl.ErrLeadsAway):
		return cannotMove(fmt.Sprintf("%q is a link, and this server would move what it leads to; delete or move the link with another program", r.from))
	case errors.Is(err, rcl.ErrUntold):
		return cannotMove(untold)
	}
	return err
}

// Move implements queue.Files.
func (t *Files) Move(ctx context.Context, m queue.Move) error {
	m.Again = m.Again || m.Ask
	s := &step{Move: m, files: t}
	if !itemID.MatchString(m.Item) {
		return s.answer(wire.Errorf(wire.CodeInternal, "%q cannot be a part of a file name", m.Item))
	}
	return s.answer(t.useSoon(ctx, m.Connection, func(ctx context.Context, b *rcl.Backend) error {
		if m.Again && t.isBusy(m.Item) && s.hasArrived(ctx, b) {
			return nil
		}
		s.hasToWait(true)
		i, leave, err := t.take(ctx, m.Item)
		if err != nil {
			return err
		}
		s.hasToWait(false)
		defer leave()
		s.item = i
		err = s.run(ctx, b)
		if err == nil || isSettled(err) || errors.Is(err, queue.ErrNotMoved) {
			i.late = late{}
		}
		return err
	}))
}

// step is one call of Move.
type step struct {
	queue.Move
	files *Files
	item  *item

	mu      sync.Mutex
	sent    bool   // something was handed to the backend that can change the server
	over    bool   // the call has ended for its caller
	waits   bool   // for the end of another call for the same thing or the same name
	between string // the name that the thing can have for a moment, see respell
}

func (s *step) hasToWait(waits bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waits = waits
}

// begin has to come right before everything that can change the server. Once the caller has given up
// it is an error, so the caller knows whether something can still happen.
func (s *step) begin(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if s.over {
		return context.Canceled
	}
	s.sent = true
	rcl.Patience(ctx, moveLimit)
	return nil
}

func (s *step) hasSent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent
}

// moveLimit is how much longer than for an API call the server may be silent during a rename. Some move a
// folder file by file. Afterwards the request goes on, see Outlive, and the next call waits for its end.
const moveLimit = 30 * time.Second

// A gateway in front of a server can give up while the server goes on with a rename that takes long, and so
// does the server if the connection is lost. Nobody can ask it. For goesOnFor after the server has answered again, the
// thing at the old place proves nothing then to somebody who wants to know the end. Whoever still wants the
// rename asks again at once, but not if isAtWork: the server would do everything twice.
const (
	slowAfter = 20 * time.Second
	goesOnFor = 5 * time.Minute
)

// isAtWork reports whether the server is probably still busy with a request that has ended after some time,
// although nobody has said what has become of it. A connection that was lost says nothing about that, also
// if it has taken long to notice it.
func isAtWork(took time.Duration, wasLost bool) bool { return took >= slowAfter && !wasLost }

// lateAfter returns what is left of a rename after an error that does not say what has become of it. took is how long that
// has taken. A server that does it at once has lost its connection then, and has not answered.
func lateAfter(b *rcl.Backend, what action, took time.Duration, err error) late {
	return late{what: what, isSlow: isAtWork(took, b.WasLost(err)), hasArrived: !isAtOnce(b) && b.HasAnswered(err)}
}

// mayHave notes a name that the thing can have now, and that the queue does not know.
func (s *step) mayHave(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.between = name
}

// refusal marks an error after which nothing has happened for certain. It has to be inside of the
// wire.Error, because Use takes everything around that away.
type refusal struct {
	error
	lasting bool // see queue.Refused, and so is unsent
	unsent  bool
}

func (r refusal) Unwrap() error { return r.error }

// errMounted is the reason of a refusal that lasts until the user has unmounted a disk.
var errMounted = errors.New("another disk is mounted there")

// certain marks an error as a refusal.
func certain(err error) error { return certainly(err, false) }

func certainly(err error, unsent bool) error {
	var known *wire.Error
	if !errors.As(err, &known) {
		return refusal{error: err, unsent: unsent} // Use makes a wire.Error of it
	}
	marked := wire.Errorf(known.Code, "%w", refusal{errors.New(known.Message), errors.Is(err, errMounted), unsent})
	marked.Details = known.Details
	return marked
}

func refuse(code wire.Code, format string, args ...any) error {
	return certain(wire.Errorf(code, format, args...))
}

// refuseForGood is refuse for an answer that stays the same until the user has done something about it.
func refuseForGood(code wire.Code, format string, args ...any) error {
	return wire.Errorf(code, "%w", refusal{fmt.Errorf(format, args...), true, false})
}

// because is an error of the queue with a text for the user.
type because struct {
	text string
	is   error
}

func (b because) Error() string { return b.text }
func (b because) Unwrap() error { return b.is }

func cannotMove(text string) error {
	return wire.Errorf(wire.CodeCannotMove, "%w", because{text, queue.ErrCannotMove})
}

func (r *renaming) errGone() error {
	return refuse(wire.CodePathNotFound, "%q does not exist", r.b.Shown(r.from))
}

// isSettled reports whether an error says for certain that nothing has happened.
func isSettled(err error) bool {
	return errors.As(err, new(refusal)) || errors.Is(err, queue.ErrExists) || errors.Is(err, queue.ErrCannotMove)
}

// answer turns the error of a call into one of the answers that queue.Files has for Move.
func (s *step) answer(err error) error {
	s.mu.Lock()
	s.over = true
	var mark refusal
	isMarked := errors.As(err, &mark)
	settled := isMarked || !s.sent && !s.Again
	between, waits := s.between, s.waits
	s.mu.Unlock()
	switch {
	case err == nil:
		return nil
	case waits && wire.CodeOf(err) == wire.CodeRemoteTimeout:
		return errAtWork
	case errors.Is(err, queue.ErrAtWork):
		return err
	}
	for _, known := range []error{queue.ErrExists, queue.ErrPartly, queue.ErrNotShown, queue.ErrNotMoved} {
		if errors.Is(err, known) {
			return known
		}
	}
	if open := (*rcl.OpenError)(nil); errors.As(err, &open) {
		err = open.Err
	}
	code := wire.CodeOf(err)
	var known *wire.Error
	switch {
	case errors.Is(err, queue.ErrCannotMove), settled && code == wire.CodePathNotFound:
		return err
	case settled:
		return &queue.Refused{Err: err, Lasting: mark.lasting, Unsent: mark.unsent || !isMarked}
	case !errors.As(err, &known):
		return err
	}
	open := *known
	if code == wire.CodePathNotFound { // the queue would take that for a proof
		open.Code = wire.CodeRemoteError
	}
	if between != "" { // the queue knows only the other two
		open.Message += fmt.Sprintf("; it can also have the name %q in its folder", between)
	}
	return &open
}

// errAtWork is the answer of a call that has waited in vain for the end of another one.
var errAtWork = wire.Errorf(wire.CodeRemoteTimeout, "%w", queue.ErrAtWork)

// hasArrived reports whether the thing is only at its new place, while the call that has sent it there
// still waits for the answer. That can take minutes if the connection has died without a word. Everything
// else that can be seen now proves nothing: the server may be at it.
func (s *step) hasArrived(ctx context.Context, b *rcl.Backend) bool {
	from, to, err := s.places(b)
	if err != nil {
		return false
	}
	where, err := s.renaming(b, from, to).look(ctx)
	return err == nil && where == atNew
}

// places returns both places as the connection writes them.
func (s *step) places(b *rcl.Backend) (from, to string, err error) {
	if from, err = b.Path(s.From); err == nil {
		to, err = b.Path(s.To)
	}
	return from, to, err
}

func (s *step) renaming(b *rcl.Backend, from, to string) *renaming {
	respells := folderOf(from) == folderOf(to) && isAlike(nameOf(from), nameOf(to))
	return &renaming{step: s, b: b, from: from, to: to, again: s.Again, respells: respells}
}

func (s *step) run(ctx context.Context, b *rcl.Backend) error {
	from, to, err := s.places(b)
	if err != nil {
		return err
	}
	if err := mayMove(b, from, to); err != nil {
		return err
	}
	if err := onOneServer(b, from, to); err != nil {
		return err
	}
	switch {
	case from == to || b.IsSame(from, to):
		_, err := b.Look(ctx, from)
		return err
	case strings.HasPrefix(to, from+"/"):
		return refuse(wire.CodeBadRequest, "%q cannot be moved into itself", b.Shown(from))
	}
	s.hasToWait(true)
	leave, err := s.files.reserve(ctx, s.Connection, to)
	if err != nil {
		return err
	}
	s.hasToWait(false)
	defer leave()
	r := s.renaming(b, from, to)
	if r.respells {
		return r.respell(ctx)
	}
	return r.run(ctx)
}

func onOneServer(b *rcl.Backend, from, to string) error {
	if first, _, _ := strings.Cut(from, "/"); !strings.HasPrefix(to, first+"/") && b.Any(isCombineRoot) {
		// rclone would rename something on the wrong server (backend/combine/combine.go, Move).
		return cannotMove("the two places are on different servers behind one connection")
	}
	return nil
}

func nameOf(path string) string { return path[strings.LastIndex(path, "/")+1:] }

// renaming gives one thing another place.
type renaming struct {
	*step
	b        *rcl.Backend
	from, to string
	again    bool // an earlier rename may have been sent, and may still be at work
	respells bool // only the spelling of the name changes
	last     late // what is left of the last one, see lateAfter
}

// place says at which of its two places a thing is.
type place int

const (
	nowhere place = iota
	atOld
	atNew
	atBoth
)

func placeOf(isAtOld, isAtNew bool) place {
	switch {
	case isAtOld && isAtNew:
		return atBoth
	case isAtOld:
		return atOld
	case isAtNew:
		return atNew
	}
	return nowhere
}

// verdict is what the answer to a rename says.
type verdict int

const (
	unclear verdict = iota
	moved
	taken      // something has the name
	impossible // the server cannot do it, or not between these places
	busy       // somebody uses it
	refused    // for another reason, which the error says
	unsent     // it came to no rename, because something before it has failed
)

func (r *renaming) run(ctx context.Context) error {
	if r.again {
		where, err := r.look(ctx)
		if err != nil {
			return err
		}
		if where == atOld || where == atBoth {
			if err := r.stillAtWork(); err != nil {
				return err
			}
		}
		if where != atOld {
			return r.end(ctx, where)
		}
		if r.Ask {
			return queue.ErrNotMoved
		}
	}
	// rclone would make it, also on the disk below one that is not mounted.
	if err := r.checkFolder(ctx); err != nil {
		return err
	}
	if isTaken, err := r.isTaken(ctx); err != nil {
		return err
	} else if isTaken {
		return r.judge(ctx, taken, queue.ErrExists)
	}
	v, err := r.try(ctx)
	return r.judge(ctx, v, err)
}

// try sends one rename, and notes for the next call if there was no answer.
func (r *renaming) try(ctx context.Context) (verdict, error) {
	v, err := r.send(ctx)
	switch {
	case v == moved:
		r.item.late = late{}
	case v == unclear && r.hasSent() && r.b.Any(isRemote):
		r.item.late = r.last
		r.item.late.what = putAway
	}
	return v, err
}

// stillAtWork returns ErrAtWork if an earlier rename can still happen, and somebody has to know, or would lose something. If
// the same was sent again and has worked, the late one takes what has the old name by then: the thing itself, if somebody
// has put it back, or something new. That goes to the new place, where no list has it, and some servers put it over the
// thing. If only the answer was missing, although somebody has said something, nothing is on its way.
func (r *renaming) stillAtWork() error {
	if !r.b.Any(isRemote) {
		return nil
	}
	last := r.files.hear(r.Connection, r.item)
	limit := last.limit()
	switch goesOn := !r.isAtOnce() && (last.isSlow || r.Ask); {
	case goesOn:
		limit = goesOnFor
	case last.hasArrived:
		return nil
	}
	if last.isOver(limit) {
		return nil
	}
	return wire.Errorf(wire.CodeRemoteTimeout, "%w", because{"the server may still be at work on the last request", queue.ErrAtWork})
}

// checkFolder makes sure that the folder of the new place is there.
func (r *renaming) checkFolder(ctx context.Context) error {
	folder := folderOf(r.to)
	if folder == "" {
		// For most backends CheckFolder reads the whole root.
		if found, err := r.b.Has(ctx, folder); err == nil && found {
			return nil
		}
	}
	err := r.b.CheckFolder(ctx, folder)
	if code := wire.CodeOf(err); err != nil && (code == wire.CodePathNotFound || code == wire.CodeNotAFolder) {
		return certain(err) // nothing can have gone there
	}
	return err
}

// end says what the place of a thing means after a rename that may have been sent.
func (r *renaming) end(ctx context.Context, where place) error {
	switch where {
	case atBoth:
		return queue.ErrPartly
	case atNew:
		return r.flush()
	}
	// If the disk is not mounted, everything seems to be gone.
	if err := r.b.CheckFolder(ctx, folderOf(r.to)); err != nil {
		if wire.CodeOf(err) == wire.CodePathNotFound {
			err = wire.Errorf(wire.CodeRemoteError, "%q is not at its old place, and the folder of its new place, %q, is not there", r.b.Shown(r.from), r.b.Shown(r.to))
		}
		return err
	}
	return queue.ErrNotShown
}

// look finds out where the thing is. The old place comes first: if the server moves it between the two
// looks, it is seen twice and not lost.
func (r *renaming) look(ctx context.Context) (place, error) {
	if r.respells {
		names, _, err := r.b.NamesIn(ctx, folderOf(r.to))
		if err != nil {
			return nowhere, err
		}
		return r.placeIn(names), nil
	}
	isAtOld, err := isThere(ctx, r.b, r.from)
	isDenied := func(err error) bool {
		return err != nil && r.b.Any(isWebDAV) && r.b.CodeOf(err) == wire.CodeRemoteDenied
	}
	isClosed := isDenied(err)
	if err != nil && !isClosed {
		return nowhere, err
	}
	isAtNew, newErr := isThere(ctx, r.b, r.to)
	// Apache says so of a link that leads nowhere, as in the trash (tested with 2.4.66). What nobody may look at is
	// there, as long as this is not the answer about both places, or about every name in the folder.
	if !isClosed && isDenied(newErr) {
		if isNobody, err := isThere(ctx, r.b, below(folderOf(r.to), nobody)); err == nil && !isNobody {
			isAtNew, newErr = true, nil
		} else if err != nil && !isDenied(err) {
			newErr = err // such as a lost connection, which is no refusal
		}
	} else if isClosed && newErr == nil {
		isAtOld, err = true, nil
	}
	return placeOf(isAtOld, isAtNew), cmp.Or(err, newErr)
}

// nobody is a name that nothing ever has.
const nobody = "fb-nobody.partial"

func (r *renaming) placeIn(names []string) place {
	return placeOf(slices.Contains(names, nameOf(r.from)), slices.Contains(names, nameOf(r.to)))
}

// isThere is false only if there is certainly nothing, or if an FTP server does not show it: it cannot
// say more.
func isThere(ctx context.Context, b *rcl.Backend, path string) (bool, error) {
	_, err := b.Look(ctx, path)
	switch {
	case err == nil:
		return true, nil
	case wire.CodeOf(err) == wire.CodePathNotFound, isFTP(b) && rcl.IsUnseen(err), errors.As(err, new(rcl.ShortName)):
		return false, nil
	}
	return false, err
}

// judge makes an answer for the queue out of what the server has said.
func (r *renaming) judge(ctx context.Context, v verdict, err error) error {
	switch v {
	case unclear:
		return err
	case moved:
		return r.confirm(ctx)
	case unsent:
		if r.again || errors.Is(err, queue.ErrCannotMove) {
			return err
		}
		return certainly(err, true)
	}
	// This rename was refused, but one before it may still be at work, or have worked.
	open := func() error {
		return wire.Errorf(r.b.CodeOf(err), "the server refuses to move %q again: %s", r.from, textOf(err))
	}
	where, lookErr := r.look(ctx)
	if lookErr != nil {
		if r.again {
			return open()
		}
		return r.reason(v, err)
	}
	switch where {
	case atBoth:
		if r.again || v != taken && !r.isAtOnce() {
			return queue.ErrPartly
		}
		return queue.ErrExists
	case atNew:
		if v == taken && !r.again {
			return r.errGone() // the name was taken before
		}
		return r.flush()
	case nowhere:
		if r.again {
			return r.end(ctx, nowhere)
		}
		if isFTP(r.b) {
			return r.reason(v, err)
		}
		return r.errGone()
	}
	if r.again && !r.isAtOnce() {
		return open()
	}
	if v != taken {
		if err := r.checkFolder(ctx); errors.As(err, new(refusal)) {
			return err
		}
	}
	return r.reason(v, err)
}

// isAtOnce reports whether the server does a rename in one moment. Others may copy everything and
// then delete the old place, and go on with that after the connection has ended.
func (r *renaming) isAtOnce() bool { return isAtOnce(r.b) }

func isAtOnce(b *rcl.Backend) bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs, *ftp.Fs:
		return true
	}
	return false
}

// confirm looks whether a server that says yes has done it.
func (r *renaming) confirm(ctx context.Context) error {
	switch r.b.Fs.(type) {
	case *local.Fs:
		return r.flush()
	case *sftp.Fs, *smb.Fs:
		if isAtNew, err := r.b.Has(ctx, r.to); err != nil || isAtNew {
			return nil
		}
		// Perhaps a link that leads nowhere from its new place.
		if isAtOld, err := r.b.Has(ctx, r.from); err != nil || !isAtOld {
			return nil
		}
		return r.errStays()
	case *webdav.Fs:
		if isAtOld, err := r.b.Has(ctx, r.from); err != nil || !isAtOld {
			return err
		}
	default:
		if !r.b.Any(isWebDAV) {
			return nil
		}
	}
	where, err := r.look(ctx)
	switch {
	case err != nil:
		return err
	case where == atBoth:
		return queue.ErrPartly
	case where == atOld:
		return r.errStays()
	}
	return nil
}

func (r *renaming) errStays() error {
	return wire.Errorf(wire.CodeRemoteError, "the server says that it has moved %q, but still shows it at its old place", r.from)
}

// flush makes the change of names on the local disk survive a power failure.
func (r *renaming) flush() error {
	from, to := folderOf(r.from), folderOf(r.to)
	if err := flushFolder(r.b, to); err != nil || from == to {
		return err
	}
	err := flushFolder(r.b, from)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil // the old name has gone with its folder
	}
	return err
}

// flushFolder is Flush for a folder in which a name has changed. Who may change it need not be allowed
// to open it.
func flushFolder(b *rcl.Backend, folder string) error {
	err := b.Flush(folder)
	if b.CodeOf(err) == wire.CodeRemoteDenied {
		return nil
	}
	return err
}

// isTaken reports whether something has the name, where the rename itself does not look, or looks
// at less than there is. A server that does what WebDAV says looks again in the moment of the rename,
// and so do SMB servers and the local disk. SFTP does it for files, and FTP replaces what it finds.
func (r *renaming) isTaken(ctx context.Context) (bool, error) {
	switch r.b.Fs.(type) {
	case *local.Fs:
		return isThere(ctx, r.b, r.to)
	case *webdav.Fs, *smb.Fs:
		// An SMB server does not see links that lead nowhere, and the thing would go to where that is. And if the
		// connection is lost during the rename, nobody could say what was there before.
		return r.b.Has(ctx, r.to)
	case *sftp.Fs, *ftp.Fs:
		if isInOperation(r.to) {
			return false, nil
		}
		if !isFTP(r.b) { // the server may replace a link that leads nowhere
			return r.b.Has(ctx, r.to)
		}
	}
	names, isAll, err := r.b.NamesIn(ctx, folderOf(r.to))
	if err != nil {
		return false, err
	}
	// See holder for FTP. Many services ignore case as well, and some of them replace a file whose name
	// differs only in that.
	ignoresCase := isFTP(r.b) || r.b.Any(func(f fs.Fs) bool { return f.Features().CaseInsensitive })
	found := slices.ContainsFunc(names, func(name string) bool {
		return name == nameOf(r.to) || ignoresCase && isAlike(name, nameOf(r.to))
	})
	switch {
	case found, isAll:
		return found, nil
	case isFTP(r.b): // it can never say more
		return false, r.checkHidden(ctx, names)
	}
	return isThere(ctx, r.b, r.to) // it knows why nobody can tell
}

// checkHidden returns an error if something can have the new name that an FTP server does not show,
// because the name starts with a dot. The server would replace it. Only one that shows such a name
// shows all of them.
func (r *renaming) checkHidden(ctx context.Context, names []string) error {
	hasDot := func(name string) bool { return strings.HasPrefix(name, ".") }
	if !hasDot(nameOf(r.to)) || !r.b.MayHideDots() || slices.ContainsFunc(names, hasDot) {
		return nil
	}
	if hasDot(nameOf(r.from)) {
		if isShown, err := isThere(ctx, r.b, r.from); err != nil || isShown {
			return err
		}
	}
	return refuse(wire.CodeRemoteError, "cannot tell whether something has the name %q already; %s", nameOf(r.to), rcl.WhyHidden)
}

// send sends one rename.
func (r *renaming) send(ctx context.Context) (verdict, error) {
	switch r.b.Fs.(type) {
	case *local.Fs:
		return r.onDisk(ctx)
	case *smb.Fs:
		if err := r.begin(ctx); err != nil {
			return unclear, err
		}
		return r.onSMB(ctx, false)
	case *sftp.Fs, *ftp.Fs:
		if v, err := r.checkLink(ctx); err != nil {
			return v, err
		}
		// Not Move of rclone, which replaces files. DirMove renames them too, and looks right before, but then it makes the folder again if that has just
		// gone with its disk, and the thing would go there.
		rename := r.b.RenameOnSFTP
		look := func() (bool, error) { return r.b.Has(ctx, r.to) }
		if isFTP(r.b) {
			rename = r.b.RenameOnFTP
			look = func() (bool, error) { kind, err := r.b.KindOnFTP(ctx, r.to); return kind != "", err }
		}
		if isTaken, err := look(); err != nil {
			return unsent, err
		} else if isTaken {
			return taken, queue.ErrExists
		}
		if err := r.begin(ctx); err != nil {
			return unclear, err
		}
		isSent, err := rename(ctx, r.from, r.to)
		if !isSent {
			return unsent, err
		}
		return verdictOf(r.b, err), err
	}
	return r.elsewhere(ctx)
}

// onSMB sends the rename to an SMB server. isOurs says that this engine has made the file.
func (r *renaming) onSMB(ctx context.Context, isOurs bool) (verdict, error) {
	isSent, err := r.b.RenameOnSMB(ctx, r.from, r.to, isOurs)
	v := verdictOf(r.b, err)
	switch {
	case errors.Is(err, rcl.ErrLeadsAway), errors.Is(err, rcl.ErrUntold):
		return unsent, r.linkError(err)
	case v == unclear && !isSent:
		return unsent, err
	}
	return v, err
}

func (r *renaming) onDisk(ctx context.Context) (verdict, error) {
	if nameOf(r.from) != nameOf(r.to) { // or it could not even go to the trash
		if err := mayBeNew(r.b, r.to); err != nil {
			return refused, err
		}
		if err := r.b.CheckShort(r.to); err != nil { // Windows refuses that of another thing, but takes the one of this thing, which then keeps its name
			return taken, err
		}
	}
	if v, err := r.checkDisk(ctx); err != nil {
		return v, err
	}
	if err := r.begin(ctx); err != nil {
		return unclear, err
	}
	err := r.b.RenameOnDisk(r.from, r.to)
	return verdictOf(r.b, err), err
}

// elsewhere is send for WebDAV and all other providers. The name of a file and of a folder can be
// written in different ways there (crypt), so each has its own call.
func (r *renaming) elsewhere(ctx context.Context) (verdict, error) {
	features := r.b.Fs.Features()
	var file fs.Object
	if r.Kind != wire.Folder {
		o, err := r.b.Fs.NewObject(ctx, r.from)
		switch {
		case err == nil:
			file = o
		case errors.Is(err, fs.ErrorIsDir):
		case errors.Is(err, fs.ErrorObjectNotFound), errors.Is(err, fs.ErrorNotAFile), errors.Is(err, fs.ErrorDirNotFound):
			entry, err := r.b.Look(ctx, r.from)
			if err != nil {
				return unsent, err
			}
			if entry.Kind != wire.Folder {
				return unsent, wire.Errorf(wire.CodeRemoteError, "%q is there but cannot be opened", r.from)
			}
		case r.b.Any(isWebDAV) && r.b.CodeOf(err) == wire.CodeRemoteDenied:
			return unsent, wire.Errorf(wire.CodeRemoteDenied, "the server lets nobody see %q, so it cannot be moved; perhaps it is a link that leads nowhere from there, which has to be moved on the server itself: %s", r.b.Shown(r.from), textOf(err))
		default:
			return unsent, err
		}
	}
	if err := checkRequest(r.b, file != nil); err != nil {
		return impossible, err
	}
	if err := r.begin(ctx); err != nil {
		return unclear, err
	}
	begin := time.Now()
	ctx, end := r.files.runtime.Outlive(ctx)
	defer end()
	ctx, watched := rcl.WatchMove(ctx)
	ctx = rcl.InItsFolder(ctx, r.b.Fs, r.to) // or the thing would go to the disk below if that of the folder has just gone
	var err error
	if file != nil {
		_, err = features.Move(ctx, file, r.to)
	} else {
		err = features.DirMove(ctx, r.b.Fs, r.from, r.to)
	}
	v := otherVerdict(err)
	if r.b.Any(isWebDAV) {
		status, isSent := watched.Answer()
		v = davVerdict(status, isSent, err)
	}
	if errors.Is(err, rcl.ErrLeadsAway) || errors.Is(err, rcl.ErrUntold) {
		return unsent, r.linkError(err)
	}
	r.last = lateAfter(r.b, putAway, time.Since(begin), err)
	return v, err
}

// respell changes only the case or the form of the characters in a name. Many servers take the old and
// the new name for the same, so only the names in the folder tell what is there, and most of them say
// that the new name is taken. Then the thing gets a temporary name in between.
func (r *renaming) respell(ctx context.Context) error {
	folder, dot, name := partsOfPartial(queue.Upload{Item: r.Item, Target: wire.Location{Path: r.to}})
	between := folder + dot + name
	if r.again {
		r.mayHave(dot + name)
	}
	names, _, err := r.b.NamesIn(ctx, folderOf(r.to))
	if err != nil {
		return err
	}
	if slices.Contains(names, dot+name) { // an earlier call has come this far
		r.mayHave(dot + name)
		r.mu.Lock()
		r.Again = true // also if the queue does not know
		r.mu.Unlock()
		return r.fromBetween(ctx, between)
	}
	where := r.placeIn(names)
	if where != atOld {
		if r.again && where != nowhere {
			return r.end(ctx, where)
		}
		if where == atBoth {
			return queue.ErrExists
		}
		// The folder can have it in a third spelling, or already in the new one.
		isAtOld, err := isThere(ctx, r.b, r.from)
		switch {
		case err != nil:
			return err
		case !isAtOld && r.again:
			return r.end(ctx, nowhere)
		case !isAtOld:
			return r.errGone()
		case where == atNew:
			return nil
		}
	}
	if r.again {
		if err := r.stillAtWork(); err != nil {
			return err
		}
	}
	if r.Ask {
		return queue.ErrNotMoved
	}
	isOther := func(name string) bool { return name != nameOf(r.from) && isAlike(name, nameOf(r.to)) }
	if isFTP(r.b) && slices.ContainsFunc(names, isOther) {
		return queue.ErrExists // see holder
	}
	if _, isLocal := r.b.Fs.(*local.Fs); !isLocal {
		ignoresIt, err := isThere(ctx, r.b, r.to)
		if err != nil {
			return err
		}
		if ignoresIt || r.b.Fs.Features().CaseInsensitive {
			return r.throughBetween(ctx, between)
		}
	}
	v, err := r.try(ctx)
	if v == taken {
		return r.throughBetween(ctx, between)
	}
	return r.judge(ctx, v, err)
}

func (r *renaming) throughBetween(ctx context.Context, between string) error {
	r.mayHave(nameOf(between))
	first := &renaming{step: r.step, b: r.b, from: r.from, to: between}
	if err := first.run(ctx); err != nil {
		return err
	}
	return r.fromBetween(ctx, between)
}

// fromBetween gives a thing with the temporary name its new one, or the old one if that fails.
func (r *renaming) fromBetween(ctx context.Context, between string) error {
	second := &renaming{step: r.step, b: r.b, from: between, to: r.to}
	err := second.run(ctx)
	if err == nil {
		return nil
	}
	if isSettled(err) {
		back := &renaming{step: r.step, b: r.b, from: between, to: r.from}
		if back.run(ctx) == nil {
			if r.Ask {
				return queue.ErrNotMoved
			}
			return err
		}
	} else if errors.As(err, new(*wire.Error)) {
		return err
	}
	return wire.Errorf(r.b.CodeOf(err), "%s", textOf(err)) // for the thing itself, nothing of that is certain
}
