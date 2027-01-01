package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/combine"
	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/hasher"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// This file gives an upload the name of a file that goes to the trash. Three places count: the temporary
// file, the final name, and the place in the trash. Every call looks at all of them and takes the step that is
// next, so it does not matter where the last call has ended, or the engine before this one. After each step
// that has not certainly worked, it looks again.

// What can be at the three places.
type (
	tempState  int
	nameState  int
	placeState int
)

const (
	tempGone   tempState = iota
	tempGood             // it is still what Upload has proven
	tempBad              // it is something else
	tempUnread           // it takes long to find out
)

const (
	nameFree  nameState = iota
	nameOld             // a file that may be replaced
	nameNew             // the content of the upload
	nameOther           // something that must not be replaced
)

const (
	placeEmpty  placeState = iota
	placeOld               // the old file
	placeOther             // what has got the name in the last moment, and must not be replaced
	placeUnseen            // nothing is shown, but the old file can be there, as a link that leads nowhere
	placeGone              // the folder of the place is missing too
)

type places struct {
	temp  tempState
	name  nameState
	place placeState
}

// isAway reports whether the first rename has certainly worked.
func (p places) isAway() bool { return p.place == placeOld || p.place == placeOther }

// action is what comes next.
type action int

const (
	putAway  action = iota + 1 // the old file goes to its place, and then the new one gets the name
	putNew                     // the new file gets the name
	takeBack                   // the old file gets its name again
	read                       // find out whether the temporary file is still good
	finish                     // the new file has the name
	// The rest are answers, see queue.Files.
	sayExists
	sayEdited
	sayChanged
	sayDamaged
	sayNoFolder
	sayNotMoved
	sayRefused
	sayUnknown
)

// next is the whole order of things. With ask, only what has begun goes on. no is the rename that the server
// has refused in this call, or 0.
func next(p places, ask bool, no action) action {
	switch {
	case p.isAway():
		switch {
		case p.name == nameNew:
			return finish
		case p.name != nameFree && p.temp == tempGone:
			return sayEdited
		case p.name != nameFree:
			return sayExists
		case p.temp == tempGood && p.place == placeOld && no != putNew:
			return putNew
		}
		return takeBack
	case p.place == placeUnseen: // so nobody can take it back
		switch {
		case p.name == nameNew:
			return finish
		case p.name == nameFree && p.temp == tempUnread:
			return read
		case p.name == nameFree && p.temp == tempGood && no != putNew:
			return putNew
		}
		return sayUnknown
	case p.temp == tempGone && p.place == placeGone: // these two names nobody else has, so this can be another disk
		return sayUnknown
	case p.temp == tempGone && p.name == nameNew:
		return finish
	case p.temp == tempGone && p.name == nameFree:
		return sayUnknown
	case p.temp == tempGone, p.temp == tempBad:
		return sayDamaged
	case ask:
		return sayNotMoved
	case p.name == nameOther:
		return sayChanged
	case p.name != nameFree && p.place == placeGone:
		return sayNoFolder
	case no == putNew && p.name == nameFree, no == putAway && p.name != nameFree: // otherwise that was the reason
		return sayRefused
	case p.temp == tempUnread:
		return read
	case p.name == nameFree:
		return putNew
	}
	return putAway
}

// habits is how a server gives something another name.
type habits struct {
	isAtOnce bool // in one moment. Others can copy it first, and go on with that without their connection
	replaces bool // it may delete what has the new name by then
}

// habitsOf returns those of a server.
func habitsOf(b *rcl.Backend) habits {
	return habits{isAtOnce: isAtOnce(b), replaces: b.Any(mayReplace)}
}

// mayReplace reports whether a server may put a file over another one when it gets its name. An SMB and a WebDAV server is
// asked not to, and the system of this computer too. The protocol of SFTP forbids it, and OpenSSH refuses it, but others do
// it all the same, such as the server of rclone (tested with "rclone serve sftp" 1.76.1). Over FTP and for the online
// services, nobody can ask.
func mayReplace(f fs.Fs) bool {
	switch f.(type) {
	case *local.Fs, *smb.Fs, *webdav.Fs, *crypt.Fs, *hasher.Fs, *combine.Fs: // the last three only pass it on
		return false
	}
	return true
}

// A rename without an answer can still happen, see late. If nobody waited for that, this could go wrong (tested with
// vsftpd, "rclone serve sftp" and Samba, and a network that was away for 28 to 45 seconds):
//
//   - The old file goes to its place, without an answer. It is still at its name, so the same is sent again, and
//     works, and the new file gets the name. Then the first one happens: the new file goes to the place of the
//     old one, and the old one is gone. A server that replaces nothing does the same as soon as somebody has taken the
//     old one out of the trash, and then the name is free, and no list knows where the new file is.
//   - The new file gets the name, without an answer. The name is still free, and the old file goes back. Then
//     the first one happens, and the new file replaces the old one.
//   - The old file goes to its place, without an answer, and is still at its name. So somebody who has cancelled hears that
//     nothing has happened. Then it goes to the trash, and no list has it.
//   - The old file goes back to its name, without an answer, and the name is still free. So the new file gets the name. If the
//     first one happens right before that, a server that replaces files puts the new one over the old one.
//
// Only the new file can get its name at once. If that was the late rename itself, nothing has the temporary name any
// more, and it finds nothing to do. If it is the way back of the old file, the server must not replace files, or it has to wait.

// isDone reports whether a look shows that the rename has happened.
func (l late) isDone(p places, isAtOnce bool) bool {
	switch l.what {
	case putAway:
		return p.isAway() && (isAtOnce && p.name != nameOld || p.name == nameFree || p.name == nameNew) // others copy it first
	case putNew:
		return p.temp == tempGone
	case takeBack:
		return !p.isAway()
	}
	return true
}

// stops reports whether an action has to wait, or an answer would not be certain, because the rename can still
// happen. A server that does not do a rename at once goes on with it for longer, but it refuses a name that is
// taken. So nothing is lost if the next rename does not wait for so long, but what somebody wants to know
// does. See goesOnFor.
func (l late) stops(a action, p places, server habits) bool {
	isBack := l.what == takeBack
	// OpenSSH gives a file its new name as a second one, and then takes the old one away. If that is gone by then, it takes the new one
	// away too, so nobody may delete it before.
	hasTwo := l.what == putNew && server.isAtOnce && p.temp != tempGone
	switch {
	case a == read, a == sayUnknown, a == finish && !(isBack && server.replaces) && !hasTwo, a == putNew && isBack && server.isAtOnce && !server.replaces:
		return false
	}
	limit, isRename := goesOnFor, a <= takeBack
	if server.isAtOnce || isRename && !l.isSlow {
		limit = l.limit()
	}
	if l.what == 0 || l.isOver(limit) {
		return false
	}
	if l.what != putNew {
		return true
	}
	// On a server that copies, a file with the name can be the first part of the new one.
	return a == takeBack || a == finish || !server.isAtOnce && (l.isSlow || p.name != nameFree)
}

// canReplace returns an error if the target cannot replace a file with two renames.
func canReplace(b *rcl.Backend) error {
	if err := canMove(b); err != nil {
		return err
	}
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs, *ftp.Fs:
		return nil
	}
	if b.IsDirect() || b.Any(func(f fs.Fs) bool { return f.Features().Move == nil }) {
		return cannotMove("this storage cannot rename files, so it cannot put the old version into the trash")
	}
	if b.Any(replacesFiles) {
		return cannotMove("through this kind of connection, a file with the new name could be lost")
	}
	return nil
}

// Replace implements queue.Files.
func (t *Files) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	u.Replaces = true // the queue does not keep that in its database
	ended := make(chan *queue.Kept, 1)
	waits := make(chan struct{})
	err := t.useSoon(ctx, u.Target.Connection, func(ctx context.Context, b *rcl.Backend) error {
		return t.alone(ctx, b, u, func(u queue.Upload, i *item) error {
			x := &replacing{files: t, b: b, item: i, u: u, r: r, old: old, temp: partial(u), name: u.Target.Path}
			var err error
			if x.place, err = b.Path(old.Place); err != nil {
				return err
			}
			if u.Renames {
				if x.temp, err = b.Path(u.Source.Path); err != nil {
					return err
				}
			}
			if !isInOperation(x.place) && !(old.InEntry && isInOperation(folderOf(x.place))) {
				return wire.Errorf(wire.CodeInternal, "%q is no place in the trash", x.place)
			}
			leave, err := t.reserve(ctx, u.Target.Connection, u.Target.Path)
			if err != nil {
				return err
			}
			defer leave()
			close(waits)
			kept, err := x.run(ctx)
			if u.Renames {
				i.isRelocating = kept == nil // as there: the next call has to know what this one has sent
			} else if kept == nil {
				err = i.unproven(b, err)
			}
			ended <- kept
			return err
		})
	})
	var kept *queue.Kept // what is at the place, if that is known
	select {
	case kept = <-ended:
	default: // the work goes on without this call
		select {
		case <-waits:
		default:
			if wire.CodeOf(err) == wire.CodeRemoteTimeout && !errors.As(err, new(*rcl.OpenError)) {
				return queue.Kept{}, errAtWork
			}
		}
	}
	var mark refusal
	switch {
	case kept == nil:
		return queue.Kept{}, openEnd(t.unopened(u, err))
	case errors.Is(err, queue.ErrExists):
		return *kept, queue.ErrExists
	case errors.Is(err, queue.ErrNotMoved):
		return *kept, queue.ErrNotMoved
	case errors.Is(err, queue.ErrCannotMove):
		return *kept, err
	case errors.As(err, &mark):
		return *kept, &queue.Refused{Err: err, Lasting: mark.lasting}
	}
	return *kept, err
}

// openEnd returns an error after which nobody knows what has happened, without anything by which the queue
// would take it for one of the answers.
func openEnd(err error) error {
	if errors.Is(err, queue.ErrAtWork) {
		return err
	}
	if open := (*rcl.OpenError)(nil); errors.As(err, &open) {
		err = open.Err
	}
	code := wire.CodeOf(err)
	switch code {
	case wire.CodePathNotFound, wire.CodeChanged, wire.CodeCannotMove:
		code = wire.CodeRemoteError
	}
	plain := wire.Errorf(code, "%s", textOf(err))
	if errors.As(err, new(queue.Unproven)) { // which is no answer either
		plain = wire.Errorf(code, "%w", queue.Unproven{Err: errors.New(textOf(err))})
	}
	if known := (*wire.Error)(nil); errors.As(err, &known) {
		plain.Details = known.Details
	}
	return plain
}

// replacing is one call of Replace.
type replacing struct {
	files             *Files
	b                 *rcl.Backend
	item              *item
	u                 queue.Upload
	r                 queue.Receipt
	old               queue.Old
	temp, name, place string // the three places, as the connection writes them

	begun    bool        // a rename was sent
	isBad    bool        // the temporary file was read, and is not what was proven
	refused  error       // why the server refuses a rename
	no       action      // which one that is, see next
	open     error       // of a rename in this call after which nobody knows
	inTrash  *wire.Entry // what is at the place
	nameHas  *rcl.Rights // the permissions of what has the name
	placeHas *rcl.Rights // those of what is at the place
}

// mostRounds is how often one call looks. Without an answer, it looks again soon, because until the queue
// comes again there may be no file with the name.
const mostRounds = 6

// run returns what is at the place, or nil if nobody knows how it has ended.
func (x *replacing) run(ctx context.Context) (*queue.Kept, error) {
	if err := canReplace(x.b); err != nil {
		return &queue.Kept{}, err
	}
	if x.u.Renames {
		if err := x.mayRename(ctx); isSettled(err) {
			return &queue.Kept{}, err
		} else if err != nil {
			return nil, err
		}
	}
	long, end := x.files.runtime.Outlive(ctx)
	defer end()
	for round := 1; ; round++ {
		kept, isOver, err := x.step(ctx, long)
		if isOver {
			if kept != nil && kept.Old != nil && kept.Old.Kind == wire.File && kept.Old.MTime == nil {
				// The row in the trash needs it, see erasing.check. Without an answer it goes without.
				kept.Old.MTime, _ = x.b.TimeOnFTP(x.either(ctx, long), x.place)
			}
			return kept, err
		}
		if round == mostRounds {
			if err == nil {
				err = wire.Errorf(wire.CodeRemoteError, "the files with the name %q change all the time", x.b.Shown(x.name))
			}
			return nil, err
		}
		if err == nil {
			continue
		}
		select {
		case <-time.After(time.Duration(round) * x.files.looksAfter):
		case <-x.either(ctx, long).Done():
			return nil, err
		}
	}
}

// either returns the context for a look or a pause. Once a rename was sent, it does not matter any more whether
// somebody waits: for the moment nobody finds a file with the name.
func (x *replacing) either(ctx, long context.Context) context.Context {
	if x.begun {
		return long
	}
	return ctx
}

// step looks at the places and does what is next. Unless isOver, another look can help at once. The renames use
// long, but as long as the old file has its name, or has it again, ctx decides whether they begin.
func (x *replacing) step(ctx, long context.Context) (kept *queue.Kept, isOver bool, err error) {
	p, err := x.look(x.either(ctx, long))
	if err != nil {
		return nil, !x.b.CodeOf(err).Retryable(), err
	}
	server := habitsOf(x.b)
	_, isLocal := x.b.Fs.(*local.Fs)
	last := x.files.hear(x.u.Target.Connection, x.item)
	if !x.item.isKnown && !x.item.isGuessed && last.what == 0 && !isLocal {
		last.what = guess(p, server)
		x.item.late, x.item.isGuessed = last, true
	}
	if last.isDone(p, server.isAtOnce) {
		if last.what == takeBack && p.name != nameFree {
			x.item.isSaid, x.item.sentTo = false, "" // nothing is at the place any more
		}
		last, x.item.late = late{}, late{}
	}
	if p.temp != tempGone && p.name == nameFree && !x.item.late.isOpen() {
		x.item.isNamed, x.item.isClear = false, server.isAtOnce
	}
	if p.isAway() && p.temp != tempGone {
		x.item.hasOld = true
		if p.temp == tempGood && !x.u.Renames { // nobody knows whose file anything else is
			if err := x.keepRights(long); err != nil {
				return nil, false, err
			}
		}
	}
	todo := next(p, x.old.Ask, x.no)
	if !isLocal && last.stops(todo, p, server) {
		if x.open != nil {
			return nil, true, x.open // the server has said why, or that the connection is lost
		}
		return nil, true, errAtWork
	}
	switch todo {
	case putAway:
		return x.putAway(ctx, long)
	case putNew:
		return x.putNew(long)
	case takeBack:
		return nil, false, x.takeBack(long)
	case read:
		err := x.read(ctx) // which can take hours
		return nil, err != nil && ctx.Err() != nil, err
	case finish:
		if p.temp == tempGood && x.u.Renames { // anything else is from somebody who has used the old name again
			if isOne, err := x.dropTwin(x.either(ctx, long)); err != nil {
				return nil, false, err
			} else if !isOne {
				return x.say(sayExists)
			}
		} else if p.temp != tempGone && !x.u.Renames { // a server that copies has not deleted it yet, or it has two names for a moment
			if err := discardPartial(x.either(ctx, long), x.b, x.u); err != nil {
				return nil, false, err
			}
		}
		return x.finish()
	case sayUnknown:
		return nil, true, x.errUnknown(p)
	}
	return x.say(todo)
}

// guess returns the rename that can still happen if the engine before this one has made the upload: it can have sent one
// just before its end. p is what the first look has found. Of those that are possible then, it is the one that would do
// the most harm.
func guess(p places, server habits) action {
	switch {
	case !p.isAway(), p.name == nameOld: // which can have both names for a moment
		return putAway
	case server.replaces: // after the new file has got the name, the old one would replace it
		return takeBack
	}
	return putNew
}

// say gives one of the answers.
func (x *replacing) say(what action) (*queue.Kept, bool, error) {
	if err := x.flush(); err != nil {
		return nil, true, err
	}
	if x.item.isGuessed {
		x.item.late, x.item.isGuessed = late{}, false
	}
	kept := &queue.Kept{Old: x.inTrash}
	name := x.b.Shown(x.name)
	switch what {
	case sayExists:
		return kept, true, queue.ErrExists
	case sayEdited:
		return kept, true, wire.Errorf(wire.CodeChanged, "something else has the name of %q, and the new version is gone; perhaps it had the name before, and somebody has changed it or the server has damaged it since; the old version is at %q", name, x.b.Shown(x.place))
	case sayChanged:
		return kept, true, wire.Errorf(wire.CodeChanged, "%q is not the file any more that would be replaced", name)
	case sayDamaged:
		x.item.proven = time.Time{}
		return kept, true, wire.Errorf(wire.CodeRemoteError, "%w and before it got its name", queue.ErrDamaged)
	case sayNoFolder:
		return kept, true, wire.Errorf(wire.CodePathNotFound, "the folder of %q does not exist", x.b.Shown(x.place))
	case sayRefused:
		return kept, true, x.refused
	}
	return kept, true, queue.ErrNotMoved
}

// errUnknown is the error if the files do not show what has happened.
func (x *replacing) errUnknown(p places) error {
	name, place := x.b.Shown(x.name), x.b.Shown(x.place)
	if p.place != placeUnseen || p.temp == tempGone {
		return wire.Errorf(wire.CodeRemoteError, "neither the copy %q nor the old version %q is there; perhaps their disk is not mounted, or somebody has taken them away", x.b.Shown(x.temp), place)
	}
	reason := "the copy was damaged, or something else has the name"
	if x.refused != nil {
		reason = textOf(x.refused)
	}
	return wire.Errorf(wire.CodeRemoteError, "the new version of %q could not get its name (%s), and the server does not show the old one at %q; it can be there as a link that leads nowhere", name, reason, place)
}

// finish ends a call after which the new file has the name.
func (x *replacing) finish() (*queue.Kept, bool, error) {
	if err := x.flush(); err != nil {
		return nil, true, err
	}
	warning, isUnseen := "", x.inTrash == nil && hidesLinks(x.b) && x.mayBeThere()
	if x.item.hasOld { // otherwise nothing was replaced, and what it says is about an old file
		warning = x.item.warning
	}
	if isUnseen || x.inTrash == nil && x.item.isThere(x.place) {
		warning = fmt.Sprintf("the old version of %q cannot be seen at %q; it can be there as a link that leads nowhere, or somebody has taken it away before", x.b.Shown(x.name), x.b.Shown(x.place))
	}
	x.item.settle()
	return &queue.Kept{Old: x.inTrash, Unseen: isUnseen, Warning: warning}, true, nil
}

// look finds out what is at the three places, in the order in which things move. So what is moved between two
// looks is seen twice, and not lost. Only the old file can also go back. As soon as it seems to be at both places or at none, another look
// at the first one shows where it is.
func (x *replacing) look(ctx context.Context) (p places, err error) {
	begin := wallClock()
	p.temp, err = x.lookAtTemp(ctx)
	if err == nil && p.temp == tempGone {
		// Without its disk, everything is gone, and something below that can have the name. The disk can come back
		// at any moment. Once the folder of the place is seen, all that follows is about the right files, so only
		// then the temporary file is certainly gone.
		if p.place, err = x.lookAtFolder(ctx); err != nil || p.place == placeGone {
			return p, err
		}
		p.temp, err = x.lookAtTemp(ctx)
	}
	if err != nil {
		return p, err
	}
	name, err := x.lookAtName(ctx)
	if err != nil {
		return p, err
	}
	if p.place, err = x.lookAtPlace(ctx); err != nil {
		return p, err
	}
	if isAtPlace := p.isAway() || p.place == placeUnseen; isAtPlace == (name != nil) {
		if name, err = x.lookAtName(ctx); err != nil {
			return p, err
		}
	}
	// Whatever was sent back was seen before, so it is no link that the server hides. If something has the name now, that
	// is where it is.
	hasGoneBack := x.item.late.what == takeBack && name != nil
	if p.place == placeEmpty && hidesLinks(x.b) && !hasGoneBack && (x.item.isThere(x.place) || name == nil && x.mayBeThere()) {
		p.place = placeUnseen
	}

	if p.temp == tempGood && !x.u.Renames {
		// On a slow server, the look itself can take longer than that.
		if age := begin.Sub(x.item.proven); age < 0 || age > commitSoon {
			p.temp = tempUnread
		}
	}
	if p.temp == tempUnread && x.r.Size <= readsSoon {
		if err := x.read(ctx); err != nil {
			return p, err
		}
		if p.temp = tempGood; x.isBad {
			p.temp = tempBad
		}
	}

	switch {
	case name == nil:
	case p.temp != tempGone && !p.isAway() && p.place != placeUnseen:
		p.name = nameOther
		if x.mayGo(*name) {
			if isLink, err := isLinkAt(ctx, x.b, x.name); err != nil {
				return p, err
			} else if !isLink {
				p.name = nameOld
			}
		}
	default:
		p.name = nameOther
		if isNew, err := x.isNew(ctx, *name, p); err != nil {
			return p, err
		} else if isNew {
			p.name = nameNew
		} else if p.place == placeOld && name.Kind == wire.File && isSame(x.b.Fs, *x.inTrash, *name) {
			p.name = nameOld // which can have two names for a moment, see stops
		}
	}
	return p, nil
}

// readsSoon is how large a temporary file can be that is read again although nothing may have the name
// meanwhile. For a larger one, the old file goes back to its name before that.
const readsSoon = 64 << 20

// read proves the temporary file once more, for the reason that commitSoon has.
func (x *replacing) read(ctx context.Context) error {
	o, err := lookAt(ctx, x.b, x.temp)
	if err != nil || o == nil {
		return err // the next look sees that it is gone
	}
	err = x.item.prove(x.files.runtime.Reading(ctx), x.b, o, x.want())
	if x.isBad = errors.Is(err, errDiffers); x.isBad {
		return nil
	}
	return err
}

// proveOpened proves an open file, see item.proveOpened. It can be large, and its disk slow.
func (x *replacing) proveOpened(ctx context.Context) func(*os.File) error {
	return func(f *os.File) error {
		return x.item.proveOpened(x.files.runtime.Reading(ctx), x.b, x.temp, x.want(), f)
	}
}

func (x *replacing) want() content {
	return content{size: x.r.Size, sums: map[hash.Type]string{proof: x.r.SHA256}}
}

// lookAtTemp finds out what is at the first place. A copy that has the right size is good as far as its proof is young enough, see look.
func (x *replacing) lookAtTemp(ctx context.Context) (tempState, error) {
	if x.u.Renames {
		return x.lookAtFile(ctx)
	}
	temp, err := lookAt(ctx, x.b, x.temp)
	switch {
	case err != nil || temp == nil:
		return tempGone, err
	case x.isBad, temp.Size() >= 0 && temp.Size() != x.r.Size:
		return tempBad, nil
	}
	return tempGood, nil
}

// isNew reports whether the file with the name has the content of the upload.
func (x *replacing) isNew(ctx context.Context, name wire.Entry, p places) (bool, error) {
	if x.u.Renames {
		return x.isRenamed(name, p), nil
	}
	if name.Kind != wire.File || name.Size != nil && *name.Size != x.r.Size {
		return false, nil
	}
	o, err := lookAt(ctx, x.b, x.name)
	if err != nil || o == nil {
		return false, err
	}
	_, err = verify(x.files.runtime.Reading(ctx), x.b, o, x.want())
	if errors.Is(err, errDiffers) {
		return false, nil
	}
	return err == nil, err
}

// mayGo reports whether something is a file that may be replaced.
func (x *replacing) mayGo(found wire.Entry) bool {
	seen := x.old.Seen
	switch {
	case found.Kind != wire.File:
		return false
	case seen == nil, isSame(x.b.Fs, *seen, found):
		return true
	}
	// A server that copies a file to rename it can give it another time.
	return !isAtOnce(x.b) && found.Path == x.place && isSame(x.b.Fs, wire.Entry{Size: seen.Size}, found)
}

// lookAtName describes what has the name, or returns nil if it is free.
func (x *replacing) lookAtName(ctx context.Context) (name *wire.Entry, err error) {
	for isAgain := false; ; isAgain = true {
		entry, rights, err := x.b.LookAtSelf(ctx, x.name, false)
		x.nameHas = rights
		switch {
		case err == nil:
			return &entry, nil
		case errors.Is(err, rcl.ErrUntold): // which Upload has said already, and why
			return &wire.Entry{Path: x.name, Kind: wire.Special}, nil
		case wire.CodeOf(err) != wire.CodePathNotFound && !(isFTP(x.b) && rcl.IsUnseen(err)):
			return nil, err
		case !isFTP(x.b):
			return nil, nil
		}
		// The disk of the server may ignore case, see holder. Then the new file would replace what has the name in
		// another spelling. Otherwise that has nothing to do with it.
		if _, err := holder(ctx, x.b, x.name); err == nil || !errors.Is(err, queue.ErrExists) {
			return nil, err
		}
		if isAgain { // so it was not the file itself that has come back just then
			break
		}
	}
	if isOther, err := x.tellsCase(ctx); err != nil || isOther {
		return nil, err
	}
	return &wire.Entry{Path: x.name, Kind: wire.Special}, nil
}

// tellsCase reports whether an FTP server certainly takes two names that differ only in case for different ones.
// Nobody can ask for that. But as soon as the old file is at its place, it is in a folder that nobody else has,
// and either the server lists that in capital letters too, or not.
func (x *replacing) tellsCase(ctx context.Context) (bool, error) {
	hasOld := func(folder string) (bool, error) {
		entries, err := x.b.List(ctx, folder)
		if errors.Is(err, fs.ErrorDirNotFound) {
			return false, nil
		}
		return slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return nameOf(e.Remote()) == nameOf(x.place) }), err
	}
	folder := folderOf(x.place)
	isThere, err := hasOld(folder)
	if err != nil || !isThere {
		return false, err
	}
	isAlsoThere, err := hasOld(below(folderOf(folder), strings.ToUpper(nameOf(folder))))
	return err == nil && !isAlsoThere, err
}

// mayBeThere reports whether something can be at the place. Its name is new, so nothing is there before this
// upload has sent something.
func (x *replacing) mayBeThere() bool { return !x.item.isKnown || x.item.sentTo == x.place }

// lookAtPlace finds out what is at the place, and keeps it in inTrash.
func (x *replacing) lookAtPlace(ctx context.Context) (placeState, error) {
	x.inTrash, x.placeHas = nil, nil
	if x.mayBeThere() { // otherwise some servers would list all old files of the operation, only to say no
		entry, rights, err := x.b.LookAtSelf(ctx, x.place, true)
		switch {
		case err == nil:
			x.inTrash, x.placeHas = &entry, rights
			if x.mayGo(entry) {
				return placeOld, nil
			}
			return placeOther, nil
		case hidesLinks(x.b) && x.b.CodeOf(err) == wire.CodeRemoteDenied:
			// Apache says that for a link that leads nowhere (tested with 2.4.66), and 404 if nothing has the name.
			return placeUnseen, nil
		case wire.CodeOf(err) != wire.CodePathNotFound && !(isFTP(x.b) && rcl.IsUnseen(err)):
			return placeEmpty, err
		}
	}
	return x.lookAtFolder(ctx)
}

// lookAtFolder tells an empty place from one whose folder is missing.
func (x *replacing) lookAtFolder(ctx context.Context) (placeState, error) {
	folder := folderOf(x.place)
	// CheckFolder lists it on an FTP server, with all files that were replaced before.
	if kind, err := x.b.SureKindOnFTP(ctx, folder); err != nil || kind == wire.Folder {
		return placeEmpty, err
	}
	err := x.b.CheckFolder(ctx, folder)
	if wire.CodeOf(err) == wire.CodePathNotFound || err != nil && isFTP(x.b) && rcl.IsUnseen(err) { // which can never say more
		return placeGone, nil
	}
	return placeEmpty, err
}

// takeRights gives the temporary file the permissions of an old one, as far as a program has not said another thing, unless
// it has them already. If it would have to stay more open than that, the rename that comes next is refused.
func (x *replacing) takeRights(ctx context.Context, from *rcl.Rights, next action) error {
	if _, hasRights := x.b.Fs.(*sftp.Fs); hasRights && from == nil && x.item.rights == nil {
		x.item.warning = "the server does not say who could use the old file, so more or fewer people can perhaps use the new one"
	}
	if from == nil {
		return nil
	}
	old := from
	if from = old.With(func(now iofs.FileMode) iofs.FileMode { return x.u.Mode.Of(now, false) }); from.Equal(x.item.rights) {
		return nil
	}
	x.item.rights = nil // a call that fails can have changed a part of them
	before, warning, err := x.b.TakeRights(ctx, from, x.temp, x.item.file, x.proveOpened(ctx))
	if errors.Is(err, rcl.ErrTooOpen) && x.u.Mode != nil && !x.isShut(err) { // then it is enough if it is not more open than the old one
		_, warning, err = x.b.TakeRights(ctx, old, x.temp, x.item.file, x.proveOpened(ctx))
	}
	if x.item.before == nil {
		x.item.before = before
	}
	if errors.Is(err, rcl.ErrTooOpen) {
		x.refused, x.no = refuse(wire.CodeRemoteDenied, "the new version of %q cannot get the permissions of the old one: %s", x.b.Shown(x.name), textOf(err)), next
		return nil
	}
	if err == nil {
		x.item.rights, x.item.warning = from, warning
	} else if errors.Is(err, rcl.ErrOther) {
		x.item.doubt()
	}
	return err
}

// isShut reports whether a program has shut somebody out who could read the file all the same, and the server keeps permissions.
func (x *replacing) isShut(err error) bool {
	return x.u.Mode.Shuts() && !errors.Is(err, rcl.ErrKeepsNone)
}

// keepRights compares the permissions once more when the old file is at its place. Only there nobody exchanges
// it any more, and nobody closes it for others.
func (x *replacing) keepRights(ctx context.Context) error {
	x.item.hasOld = true
	return x.takeRights(ctx, x.placeHas, putNew)
}

// putAway sends the first rename, and the second one right after that.
func (x *replacing) putAway(ctx, long context.Context) (*queue.Kept, bool, error) {
	x.refused, x.no = nil, 0 // the new file could not get the name because it was taken in the last moment
	hasTwin, err := x.b.HasTwin(ctx, x.name)
	if err != nil {
		return nil, false, err
	}
	if hasTwin {
		// It would have the name as soon as that is free, and nobody could give it back to the old file.
		x.refused, x.no = refuseForGood(wire.CodeExists, "another file beside %q has a name that differs only in case, and the server does not tell the two apart", x.b.Shown(x.name)), putAway
	} else if x.u.Renames { // as on a disk, the file keeps its own
	} else if err := x.takeRights(ctx, x.nameHas, putAway); err != nil {
		return nil, false, err
	}
	if x.no != 0 {
		return nil, false, nil
	}
	if err := x.b.Flush(x.temp); err != nil {
		return nil, false, err
	}
	if ctx.Err() != nil {
		return nil, true, context.Cause(ctx)
	}
	x.begun, x.item.sentTo, x.item.isSaid = true, x.place, false
	v, err := x.send(long, putAway, x.name, x.place)
	if v != moved {
		return nil, false, err
	}
	x.item.isSaid, x.item.hasOld = true, true
	// If the old file was exchanged in the last moment, or if the server does not show it, all three places count
	// again.
	if where, err := x.lookAtPlace(long); err != nil || where != placeOld {
		return nil, false, err
	}
	if x.u.Renames {
		return x.putNew(long)
	}
	if err := x.keepRights(long); err != nil || x.no != 0 {
		return nil, false, err
	}
	// If the first rename has taken that long, the next look reads a small file once more. A large one goes on, because the old
	// file would go back first, and a server that is always that slow would never get the new one. It is read when it has its name.
	if isOld(x.item.proven) && x.r.Size <= readsSoon {
		return nil, false, nil
	}
	return x.putNew(long)
}

// putNew gives the new file the name.
func (x *replacing) putNew(ctx context.Context) (*queue.Kept, bool, error) {
	if !x.u.Renames { // which keeps the permissions that it has
		if err := openForAll(ctx, x.b, x.u, x.item, x.proveOpened(ctx)); errors.Is(err, queue.ErrDamaged) {
			return &queue.Kept{}, true, err
		} else if err != nil {
			return nil, false, err
		}
	}
	x.begun = true
	for try := 1; ; try++ {
		v, err := x.send(ctx, putNew, x.temp, x.name)
		if v == busy && try < mostRenames { // a program that looks at every new file, for example
			time.Sleep(commitPause)
			continue
		}
		if v != moved {
			return nil, false, err
		}
		o, err := lookAt(ctx, x.b, x.name)
		size := &x.r.Size
		if x.u.Renames {
			size = x.u.Seen.Size
		}
		if err == nil && (o == nil || size != nil && o.Size() >= 0 && o.Size() != *size) {
			err = wire.Errorf(wire.CodeRemoteError, "the target has renamed the copy, but does not have it")
		}
		if err == nil && x.u.Renames && isAtOnce(x.b) && !x.item.late.stops(finish, places{}, habitsOf(x.b)) {
			return x.finish()
		}
		// With an old proof, or if something else had the temporary name in the last moment, the next look reads the file under its name.
		if err != nil || x.u.Renames || isOld(x.item.proven) || !x.b.IsStill(ctx, o, x.item.file) || x.item.late.stops(finish, places{}, habitsOf(x.b)) {
			return nil, false, err
		}
		return x.finish()
	}
}

// takeBack gives the old file its name again. The next look shows why.
func (x *replacing) takeBack(ctx context.Context) error {
	x.begun = true
	if x.no == putNew {
		x.no = putAway // whatever becomes of this, the old file does not go away once more
	}
	v, err := x.send(ctx, takeBack, x.place, x.name)
	if v == moved {
		x.item.isSaid = false
		return nil
	}
	return err
}

// send sends one rename, and remembers what its answer means for the next one.
func (x *replacing) send(ctx context.Context, what action, from, to string) (verdict, error) {
	rcl.Patience(ctx, moveLimit)
	defer rcl.Progress(ctx)
	s := &step{Move: queue.Move{Connection: x.u.Target.Connection, From: from, To: to, Kind: wire.File}, files: x.files, item: x.item}
	r := &renaming{step: s, b: x.b, from: from, to: to}
	var v verdict
	var err error
	switch x.b.Fs.(type) {
	case *sftp.Fs:
		var isSent bool
		if isSent, err = x.b.RenameOnSFTP(ctx, from, to); isSent {
			v = sftpVerdict(err)
		} else {
			v = unsent
		}
	case *smb.Fs:
		v, err = r.onSMB(ctx, what == putNew && !x.u.Renames)
	default:
		v, err = r.send(ctx)
	}
	if v == unclear {
		last := r.last
		last.what = what
		if back := x.item.late; back.what == takeBack && !back.isOver(back.limit()) {
			last.what, last.hasArrived = takeBack, false // which can still do more harm
		}
		x.item.late, x.open = last, err
	}
	if what == takeBack { // the refusal before it counts
		return v, err
	}
	if what == putNew && v != unsent {
		x.item.isNamed = true // also if it was refused: only a look tells whether that is true, see step
	}
	switch v {
	case unclear: // which can have worked, also if one before it was refused
		x.refused, x.no = nil, 0
	case busy, impossible, refused:
		x.refused, x.no = r.reason(v, err), what
	}
	return v, err
}

// flush makes both renames survive a power failure of this computer.
func (x *replacing) flush() error {
	err := flushFolder(x.b, folderOf(x.place))
	if errors.Is(err, os.ErrNotExist) {
		err = nil // nothing has gone there
	}
	if from := folderOf(x.temp); from != folderOf(x.name) {
		if last := flushFolder(x.b, from); !errors.Is(last, os.ErrNotExist) {
			err = errors.Join(err, last)
		}
	}
	return errors.Join(err, flushFolder(x.b, folderOf(x.name)))
}

// isLinkAt reports whether something that LookAtSelf has described as a file is a link that an SFTP server follows, or that an
// FTP server shows only in its lists. WebDAV servers do not say what is a link.
func isLinkAt(ctx context.Context, b *rcl.Backend, path string) (bool, error) {
	if _, ok := b.Fs.(*ftp.Fs); ok {
		kind, err := b.KindOnFTP(ctx, path)
		return kind != "" && kind != wire.File, err // ProFTPD says "folder" for a link to one
	}
	return b.FollowsLink(ctx, path)
}

// untold is why something on an SMB server stays that could be a link.
const untold = "the server does not say whether this is a link, and could move what that leads to"

// hasFile reports whether a file has a name that an upload may take from it. If something else has it, the error
// is queue.ErrExists.
func hasFile(ctx context.Context, b *rcl.Backend, path string) (bool, error) {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs:
	case *ftp.Fs:
		switch kind, err := b.KindOnFTP(ctx, path); {
		case err != nil || kind == wire.File:
			return err == nil, err
		case kind != "":
			return false, queue.ErrExists
		}
		_, err := holder(ctx, b, path)
		return false, err
	default:
		o, err := holder(ctx, b, path)
		if err == nil && o != nil && !o.Storable() {
			err = queue.ErrExists
		}
		return o != nil, err
	}
	entry, _, err := b.LookAtSelf(ctx, path, false)
	switch {
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return false, nil
	case errors.Is(err, rcl.ErrUntold):
		return false, cannotMove(untold)
	case err != nil:
		return false, err
	}
	isLink, err := isLinkAt(ctx, b, path)
	hasTwin := false
	if err == nil {
		hasTwin, err = b.HasTwin(ctx, path)
	}
	if err == nil && (isLink || hasTwin || entry.Kind != wire.File) {
		err = queue.ErrExists
	}
	return err == nil, err
}

// errOpenMeanwhile is the error if the temporary file for an upload cannot be closed for those who could not read the old one, or whom a
// program has shut out.
func errOpenMeanwhile(b *rcl.Backend, u queue.Upload) error {
	if u.Mode.Shuts() {
		return errTooOpen(b, u)
	}
	return wire.Errorf(wire.CodeRemoteDenied, "while it arrives, the new version of %q would be open to people who cannot read the old one, and the server does not let filebridge change that", b.Shown(u.Target.Path))
}

// errTooOpen is for a file that a program has made private, or that was private when the program has changed it.
func errTooOpen(b *rcl.Backend, u queue.Upload) error {
	return wire.Errorf(wire.CodeRemoteDenied, "a program does not want everybody to read %q, and the server does not let filebridge close it for others. If they may read it, change its permissions in the folder (chmod a+r) and try again", b.Shown(u.Target.Path))
}

// openForAll gives a temporary file that was made for a replacement the permissions of a new file, because no
// file has the name any more. But whom a program has shut out does not get in.
func openForAll(ctx context.Context, b *rcl.Backend, u queue.Upload, i *item, prove func(*os.File) error) (err error) {
	if !u.Replaces || i.hasOld {
		return nil
	}
	defer func() {
		if errors.Is(err, rcl.ErrOther) {
			i.doubt()
		}
	}()
	if i.isKnown {
		i.rights = nil // it can still turn out to replace a file, also after a call that has changed only a part of them
		if i.before != nil {
			if _, _, err := b.TakeRights(ctx, i.before, partial(u), i.file, prove); err != nil {
				return err
			}
			i.before = nil
		}
		if i.newMode == 0 && u.Mode == nil {
			return nil
		}
		return setMode(ctx, b, u, i.file, prove, func(now iofs.FileMode) iofs.FileMode { return u.Mode.Of(cmp.Or(i.newMode, now), true) })
	}
	isPrivate, err := b.IsPrivate(ctx, partial(u))
	switch {
	case err != nil:
		return err
	case !isPrivate && u.Mode == nil:
		return nil
	case !isPrivate, u.Mode != nil && u.Mode.IsWhole():
		return setMode(ctx, b, u, i.file, prove, func(now iofs.FileMode) iofs.FileMode { return u.Mode.Of(now, true) })
	}
	// The engine before this one knew what a new file gets there. The next upload finds out again.
	return wire.Errorf(wire.CodeRemoteError, "nobody knows any more which permissions the copy needs: %w", queue.ErrDamaged)
}

// setMode gives the temporary file its last permissions. file and prove are those of rcl.Backend.SetMode.
func setMode(ctx context.Context, b *rcl.Backend, u queue.Upload, file os.FileInfo, prove func(*os.File) error, to func(now iofs.FileMode) iofs.FileMode) error {
	err := b.SetMode(ctx, partial(u), file, prove, to)
	switch {
	case errors.Is(err, errors.ErrUnsupported), errors.Is(err, rcl.ErrKeepsNone):
		return nil
	case errors.Is(err, rcl.ErrTooOpen) && !u.Mode.Shuts(): // others can only do more than read it
		return nil
	case errors.Is(err, rcl.ErrTooOpen):
		return errTooOpen(b, u)
	}
	return err
}
