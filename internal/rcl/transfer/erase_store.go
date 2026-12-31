package transfer

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file deletes for good what is in the trash of an object store. See docs/design/objects.md, "Deleting for good". A list
// says what goes, and after the requests another one says what has gone. Everything goes by the id of its version. Nothing
// else gets that, but what was hidden still has it after it was put back. So a request without an answer has to be over
// before anybody hears that a thing is still there.

const (
	// eraseLists is how many lists one call reads at the same time.
	eraseLists = 8
	// eraseRounds is how often one call asks again for what is still there without a reason.
	eraseRounds = 3
	// goesOn is for errCanArrive.
	goesOn = "then it goes on by itself"
)

// inStore is run for an object store. bucketOf returns the bucket and the key of a path.
func (w *erasing) inStore(ctx context.Context, bucketOf func(path string) (versioned, string, error)) (err error) {
	last := w.files.reserved(w.Folder.Connection, w.folder)
	s, folder, err := bucketOf(w.folder)
	if errors.As(err, new(refusal)) { // by an option of the connection, which can change
		if w.Ask { // nobody has asked the server anything yet, and only its answer begins the time to wait
			if asked := w.askStore(ctx); asked != nil && (statusOf(asked) == 0 || w.b.CodeOf(asked) == wire.CodeRemoteAuthFailed) {
				return asked
			}
		}
		err = afterAChange(wire.CodeCannotErase, "%s", textOf(err))
	}
	if err != nil {
		return w.orAtWork(last, err)
	}
	x := &storeErasing{erasing: w, s: s, folder: folder + "/", last: last, refused: map[string]error{}, counted: map[string]bool{}}
	if !w.Ask && !x.last.isErasing {
		x.last.isKnown = true // otherwise somebody would have asked first, see queue.Files
	}
	defer func() {
		err = w.orAtWork(last, err)
		x.last.isErasing = err != nil && wire.CodeOf(err) != wire.CodeCannotErase // after that nobody asks
		x.last.isKnown = x.last.isKnown && x.last.isErasing
	}()
	rows := 0
	for _, t := range w.Things {
		one := &storeThing{Erased: t}
		switch err := x.find(one, bucketOf); {
		case err != nil && w.Ask:
			return err
		case err != nil:
			w.ended(t.Name, false, err)
			continue
		}
		if rows += len(one.rows); rows > mostObjects && len(x.things) > 0 { // all of them are in memory
			if err := x.run(ctx); err != nil {
				return err
			}
			x.things, rows = nil, len(one.rows)
		}
		x.things = append(x.things, one)
	}
	return x.run(ctx)
}

// askStore asks for something small. That works with every option.
func (w *erasing) askStore(ctx context.Context) error {
	server, err := w.b.S3()
	if err == nil {
		server.Client, err = w.b.Locate(ctx, w.folder)
	}
	if err != nil {
		return err
	}
	name, key := server.Key(w.folder)
	return (&bucket{s3: server, name: name}).list(ctx, key, 1, func(stored) error { return nil })
}

// orAtWork returns ErrAtWork instead of an error of a call that only asks, as long as the last request can still arrive: that
// the service refuses a list, or cannot make one now, says nothing about that. Without an answer the error stays, because the
// time to wait begins with the first one. So does that for a wrong key, or the service would get the key again and again.
func (w *erasing) orAtWork(last *item, err error) error {
	hasAnswered := statusOf(err) != 0 || wire.CodeOf(err) == wire.CodeCannotErase // see errKeeps
	if !w.Ask || !hasAnswered || w.b.CodeOf(err) == wire.CodeRemoteAuthFailed || !w.files.canArrive(w.Folder.Connection, last) {
		return err
	}
	return errCanArrive(goesOn)
}

type storeErasing struct {
	*erasing
	s      versioned
	folder string // the key of the folder of the operation, with its slash
	last   *item  // knows of the requests without an answer
	things []*storeThing
	// isBlind says that nobody can list the versions, so a deletion can turn out to be only a marker. isProven says that
	// one has not, and onlyHides that one has, or that nobody knows it. Then nothing else goes.
	isBlind, isProven, onlyHides bool
	hasListed                    bool // a list of versions had something in it, so an empty one is a proof
	isOff                        bool // the bucket says that it keeps no versions, or only those from before
	// refused has the reason for each version that the service does not delete, by versionID. Nobody asks for it again. An answer
	// is about all versions of a name, and some of them can be gone. So each look collects in stay what is still there of
	// refused, for which it needs the lock.
	refused, stay map[string]error
	// counted has the files, by versionID, that wentAway knows although the service had no time for a part of that request.
	counted map[string]bool
	goes    atomic.Int64 // how much all things together have in next, see takes
	// keeps is the last answer to mayGo, whether the bucket keeps versions, and kept says that it was so before the last look too.
	keeps, kept bool
}

// storeThing is one thing of the call.
type storeThing struct {
	queue.Erased
	key  string                  // of its place, or for WayVersions, of its old place
	rows map[string]queue.Object // for WayVersions, by the name

	// What the last look has found.
	there   int     // how much has to go
	first   stored  // of that, or if the service keeps some of it, the first one of those
	stays   int     // how much of it the service keeps
	next    []going // what goes now
	isOther bool    // something else is at the place
	waits   bool    // something else has to go, for which next has no room
	hasGone bool    // a part of the thing is not there any more, so nobody can put all of it back
	// For WayVersions, shown are the objects that can be seen, and others those that are hidden or gone. canGo says that the
	// deletion can still hide one, unless hasWaited.
	shown, others    int
	canGo, hasWaited bool
	hidesNewer       bool // see there
	// missing is how many objects of the deletion the last list did not have, and isListed says that there was one before it.
	// covered is an error of cover.find: then they can still be there.
	missing  int
	isListed bool
	over     *cover
	covered  error

	most      int  // how much was there at most
	isBegun   bool // something was sent for it
	hasMarker bool // a marker of this call hides a part of it, and nobody can take that away
	isOver    bool
}

// going is one version or marker that has to go.
type going struct {
	stored
	t       *storeThing
	isFile  bool // the last of a file that the trash has, and no earlier version or marker
	isAgain bool // it gets a second try
}

func versionID(v stored) string { return v.key + "\x00" + v.version }

// canProve reports whether the deletion of something shows if the bucket only hides. What has an id always goes for good, and so does
// the marker of a folder on MinIO.
func (v going) canProve() bool { return v.version == "" && !strings.HasSuffix(v.key, "/") }

func (x *storeErasing) find(t *storeThing, bucketOf func(path string) (versioned, string, error)) (err error) {
	if t.Hidden == nil {
		path, err := x.place(t.Erased)
		if err == nil {
			_, t.key, err = bucketOf(path)
		}
		return err
	}
	path, err := x.b.Path(t.Hidden.Path)
	if err != nil {
		return err
	}
	if _, t.key, err = bucketOf(path); err != nil {
		return err
	}
	t.rows, t.over = map[string]queue.Object{}, newCover(t.key, t.Hidden.Path)
	for i := 0; ; i++ {
		part, err := t.Hidden.Known(i)
		if err != nil || len(part) == 0 {
			return err
		}
		for _, o := range part {
			t.rows[o.Name] = o
			t.over.has(o.Name)
		}
	}
}

func (x *storeErasing) run(ctx context.Context) error {
	var busy error // why nobody has done what the service was asked for last
	for round, last := 0, -1; ; round++ {
		if err := x.look(ctx); err != nil {
			return err
		}
		all, there, isLeft := []going{}, 0, len(x.things) == 0
		var late error // why nobody knows yet whether a thing is back
		looksAgain, stays := false, len(x.refused)
		for _, t := range x.things {
			switch {
			case t.isOver:
			case t.stays > 0 && stays >= mostObjects && !x.Ask: // the reasons are in memory too, so there are no more for this one
				stays -= t.stays
				x.ends(ctx, t)
			case len(t.next) > 0 && !x.Ask:
				all = append(all, t.next...)
				there += t.there
			case t.waits && !x.Ask: // also if what has taken all the room does not need it any more
				there += t.there
				looksAgain = true
			case !x.Ask && t.canGo && !t.hasWaited:
				if err := x.files.awaitDeletion(ctx, x.Folder.Connection, t.Hidden.Path, goesOn); err != nil {
					late = err
				} else {
					t.hasWaited, looksAgain = true, true
				}
			case !x.Ask || t.there == 0 && !t.isOther && !t.isBack() && !t.canGo && t.covered == nil && !x.isInDoubt(t):
				x.ends(ctx, t)
			}
			isLeft = isLeft || !t.isOver
		}
		switch {
		case x.Ask && isLeft && x.files.canArrive(x.Folder.Connection, x.last):
			return errCanArrive(goesOn)
		case len(all) == 0 && looksAgain:
			continue
		case x.Ask || len(all) == 0:
			return late
		}
		if last < 0 || there < last {
			round, last = 0, there
		}
		if round == eraseRounds {
			if busy == nil {
				busy = wire.Errorf(wire.CodeRemoteError, "the service says again and again that it has deleted %q for good, and still has it", x.named(all[0]))
			}
			return busy
		}
		var err error
		if busy, err = x.remove(ctx, all); err != nil {
			return err
		}
	}
}

func (x *storeErasing) ends(ctx context.Context, t *storeThing) {
	t.isOver, t.next = true, nil
	err := x.reason(ctx, t)
	x.ended(t.Name, err != nil && (t.hasGone || t.hasMarker || x.isInDoubt(t)), err)
}

// named is the name of a version for the user, from the thing on.
func (x *storeErasing) named(v going) string {
	return v.t.Name + x.s.shown(strings.TrimPrefix(v.key, v.t.key))
}

// has counts something that has to go. It comes for the newest version of a file first.
func (x *storeErasing) has(t *storeThing, v stored) {
	id := versionID(v)
	why := x.refused[id]
	if t.there++; t.there == 1 || why != nil && t.stays == 0 {
		t.first = v
	}
	if why != nil {
		t.stays++
		x.mu.Lock()
		x.stay[id] = why
		x.mu.Unlock()
	}
}

// takes notes what goes now, unless the service keeps it. All things together have only room for mostObjects, because all of it
// is in memory, and the rest waits for the next look.
func (x *storeErasing) takes(v going) {
	switch {
	case x.refused[versionID(v.stored)] != nil:
	case x.goes.Add(1) > int64(mostObjects):
		x.goes.Add(-1)
		v.t.waits = true
	default:
		v.t.next = append(v.t.next, v)
	}
}

// goesNow returns which versions and markers of a name go with the next request, and there is always one. The service answers for
// each of them by itself, and can keep any. So the file itself, which is the newest version, waits until no earlier one is left:
// without it, the next call would not know that the rest belongs to the thing. Also the way back would bring an earlier one.
func goesNow(all []stored) []stored {
	n := firstVersion(all)
	if n+1 < len(all) {
		return all[n+1:]
	}
	return all[n:]
}

// isBack reports whether nothing of a deletion by versions is hidden any more, because another program has brought it back.
func (t *storeThing) isBack() bool { return t.shown > 0 && t.others == 0 }

// isInDoubt reports whether nothing of a thing can be seen, and an earlier call can have hidden a part of it.
func (x *storeErasing) isInDoubt(t *storeThing) bool {
	return t.there == 0 && x.isBlind && t.CanBeHidden && t.Hidden == nil
}

// reason says why a thing is there, or nil if it is gone.
func (x *storeErasing) reason(ctx context.Context, t *storeThing) error {
	switch {
	case t.isOther:
		return errOther(t.Name)
	case x.onlyHides && (t.there > 0 || t.hasMarker):
		if (x.isProven || x.hasListed) && (t.hasGone || t.hasMarker) { // what had an id of its own has gone for good
			return afterAChange(wire.CodeCannotErase, cannotSee+", so nobody knows whether what has gone was deleted for good; the rest stays")
		}
		return x.errKeeps(nil)
	case x.isInDoubt(t):
		return errInDoubt(t.Name)
	case t.there == 0 && t.hidesNewer:
		return wire.Errorf(wire.CodeChanged, "%q was changed while it was deleted, and nobody has seen that; put it back, and then delete it again", t.Name)
	case t.isBack():
		return wire.Errorf(wire.CodePathNotFound, "%q is not in the trash any more, because another program has brought it back, or its deletion has never got so far; nothing was deleted, and you can take it off the list", t.Name)
	case t.there == 0 && t.covered != nil:
		return afterAChange(wire.CodeCannotErase, "%q stays in the trash: %w", t.Name, t.covered)
	case t.there == 0:
		return nil
	}
	// What is left was refused. The marker of a version stays with it, so that is not the first reason.
	name := x.named(going{stored: t.first, t: t})
	why := x.refused[versionID(t.first)]
	if t.first.version != "" && why != nil { // not every service says that this is about a right
		if until, err := x.s.lockedUntil(ctx, t.first); err == nil && time.Now().Before(until) {
			return wire.Errorf(wire.CodeCannotErase, "%q is locked by the bucket until %s, so it stays", name, until.Local().Format("2 January 2006"))
		}
	}
	switch {
	case isForbidden(why):
		return wire.Errorf(wire.CodeRemoteDenied, "the service refuses to delete %q for good (s3:DeleteObjectVersion), so it stays: %s", name, x.files.plain(why))
	case isAboutSignIn(why): // see remove
		return wire.Errorf(wire.CodeRemoteDenied, "the service refuses to delete %q for good, although this key works otherwise, so it stays: the server says %q", name, serviceCode(why))
	}
	return why
}

// look finds out what is there of every thing.
func (x *storeErasing) look(ctx context.Context) error {
	x.kept = x.keeps
	x.stay = map[string]error{}
	x.goes.Store(0)
	places, hidden := map[string]*storeThing{}, []*storeThing{}
	for _, t := range x.things {
		if t.isOver {
			continue
		}
		t.forget()
		if t.Hidden != nil {
			hidden = append(hidden, t)
		} else {
			places[t.key] = t
		}
	}
	if len(places) > 0 {
		if err := x.lookBelow(ctx, places); err != nil {
			return err
		}
	} else if len(x.things) == 0 { // the question is only whether the server answers
		return x.s.list(ctx, x.folder, 1, func(stored) error { return nil })
	}
	errs := make([]error, len(hidden))
	sideBySide(len(hidden), eraseLists, func(i int) { errs[i] = x.lookBehind(ctx, hidden[i]) })
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	x.refused = x.stay
	return nil
}

// forget comes before a look.
func (t *storeThing) forget() {
	t.there, t.next, t.isOther, t.hasGone, t.shown, t.others, t.missing = 0, nil, false, false, 0, 0, 0
	t.canGo, t.hidesNewer, t.waits, t.stays = false, false, false, 0
}

// lookBelow reads the folder of the operation. Nobody else knows its name, so all of it is what the engine has put there.
func (x *storeErasing) lookBelow(ctx context.Context, places map[string]*storeThing) error {
	isEmpty := true
	each := func(all []stored) error {
		isEmpty, x.hasListed = false, x.hasListed || !x.isBlind
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		name, _, isInFolder := strings.Cut(strings.TrimPrefix(all[0].key, x.folder), "/")
		t := places[x.folder+name]
		if t != nil && !t.isOther && !t.isBegun && !isInFolder && t.Size != nil {
			if err := x.s.measure(ctx, all); err != nil {
				return err
			}
		}
		switch {
		case t == nil || t.isOther:
			return nil
		case t.isBegun: // it was the right one
		case t.Kind != "" && isInFolder == (t.Kind == wire.File), !isInFolder && !hasSize(t.Erased, all):
			t.isOther = true
			return nil
		}
		t.CanBeHidden = t.CanBeHidden && t.Kind != wire.File // this one is there to see
		for _, v := range all {
			x.has(t, v)
		}
		if !x.onlyHides {
			for _, v := range goesNow(all) {
				x.takes(going{stored: v, t: t, isFile: !v.isMarker && v.version == all[0].version})
			}
		}
		return nil
	}
	if !x.isBlind {
		err := x.s.versions(ctx, x.folder, each)
		if err != nil && !isForbidden(err) && !isUnknown(err) {
			return err
		}
		if err != nil { // the key may not list versions, or the server has none
			keeps, asked := x.s.keepsVersions(ctx)
			if asked != nil && !isForbidden(asked) && !isUnknown(asked) {
				return asked
			}
			if keeps {
				return x.errKeeps(err)
			}
			for _, t := range places {
				t.there, t.next, t.isOther, t.waits, t.stays = 0, nil, false, false, 0
			}
			x.isBlind = true
			x.goes.Store(0)
		}
	}
	if !x.isBlind && isEmpty {
		// Some servers answer with something else than versions, and then everything would seem to be gone. But the list of what can
		// be seen can also be late. A question about one of these tells, unless the server does not know its own folders.
		isLate := false
		err := x.s.list(ctx, x.folder, 1, func(o stored) error {
			_, err := x.s.about(ctx, o.key, "")
			if isNoAnswer(err) {
				return err
			}
			isLate = outcomeOf(err) == isMissing
			x.isBlind = err == nil || !isLate && !x.hasListed
			return nil
		})
		if err == nil && !x.isBlind && !x.hasListed && (isLate || slices.ContainsFunc(slices.Collect(maps.Values(places)), func(t *storeThing) bool { return t.CanBeHidden })) {
			x.isBlind, err = x.cannotList(ctx) // both lists would be empty then too
		}
		if err != nil {
			return err
		}
	}
	if x.isBlind {
		if err := x.s.list(ctx, x.folder, 0, func(v stored) error { return each([]stored{v}) }); err != nil {
			return err
		}
	}
	rcl.Progress(ctx)
	for _, t := range places {
		if t.isOther {
			t.there, t.next, t.waits, t.stays = 0, nil, false, 0
		}
		t.most = max(t.most, t.there)
		t.hasGone = t.there < t.most
	}
	return nil
}

// cannotList reports whether nothing proves that the server has lists of versions. One that has them shows something of the bucket.
func (x *storeErasing) cannotList(ctx context.Context) (bool, error) {
	err := x.s.versions(ctx, "", func([]stored) error { return errEnough })
	switch {
	case errors.Is(err, errEnough):
		return false, nil
	case err == nil, isForbidden(err), isUnknown(err), wire.CodeOf(err) == wire.CodeCannotMove: // see errOnePage
		return true, nil
	}
	return false, err
}

// hasSize reports whether one of the versions of a file has the size that the trash knows. If only markers are left, that
// is the rest of a deletion.
func hasSize(t queue.Erased, all []stored) bool {
	return t.Size == nil || slices.ContainsFunc(all, func(v stored) bool { return !v.isMarker && v.fits(t.Size) }) ||
		!slices.ContainsFunc(all, func(v stored) bool { return !v.isMarker })
}

const cannotSee = "the bucket keeps what is deleted, and this key may not see old versions (s3:GetBucketVersioning, s3:ListBucketVersions, s3:DeleteObjectVersion)"

// errKeeps is for a bucket where a deletion only hides. Its owner can give the key these rights.
func (x *storeErasing) errKeeps(err error) error {
	const text = cannotSee + ", so nothing was deleted for good"
	if err != nil {
		return afterAChange(wire.CodeCannotErase, text+": %s", x.files.plain(err))
	}
	return afterAChange(wire.CodeCannotErase, text)
}

// errInDoubt is for a thing that a marker perhaps hides, and nobody can see that.
func errInDoubt(name string) error {
	return afterAChange(wire.CodeCannotErase, cannotSee+", so nobody knows whether %q was deleted for good", name)
}

// lookBehind finds out what is right below the markers of a deletion by versions. A list can leave something out, see classify.
// So what the first one of a call does not have is gone only if another one says so too.
func (x *storeErasing) lookBehind(ctx context.Context, t *storeThing) error {
	err := x.listBehind(ctx, t)
	if err == nil && t.missing > 0 && !t.isListed {
		t.forget()
		err = x.listBehind(ctx, t)
	}
	if err == nil && t.missing > 0 && !t.isListed { // later, that is what this call has deleted
		kind := wire.Folder
		if _, isFile := t.rows[""]; isFile {
			kind = wire.File
		}
		var missing stored // the last one, because an earlier call has begun with the first ones
		for name, o := range t.rows {
			if key := t.key + name; o.Version != "" && key >= missing.key {
				missing = stored{key: key, etag: o.ETag, version: o.Version}
			}
		}
		if err = t.over.find(ctx, x.s, kind, missing); errors.As(err, new(covered)) {
			t.covered, err = err, nil
		}
	}
	t.isListed = true
	if t.covered != nil && !t.isBegun {
		t.hasGone = false // nobody knows that
	}
	return err
}

func (x *storeErasing) listBehind(ctx context.Context, t *storeThing) error {
	seen := map[string]bool{}
	_, isFile := t.rows[""]
	prefix := t.key
	if !isFile {
		prefix += "/"
	}
	t.over.begins()
	err := x.s.versions(ctx, prefix, func(all []stored) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if isFile && all[0].key != t.key {
			return errEnough // it would be the first one
		}
		name := all[0].key[len(t.key):]
		t.over.shows(name)
		if o, isOurs := t.rows[name]; isOurs {
			seen[name] = true
			x.lookBehindOne(t, o, all)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		if isForbidden(err) {
			return x.errKeeps(err)
		}
		return err
	}
	rcl.Progress(ctx)
	for name, o := range t.rows {
		if !seen[name] {
			x.lookBehindOne(t, o, nil)
		}
	}
	return nil
}

func (x *storeErasing) lookBehindOne(t *storeThing, o queue.Object, all []stored) {
	own, marker := behind(o, all, x.s.hidesOthers())
	if marker >= 0 && (o.Marker != "" && all[marker].version != o.Marker || o.Marker == "" && o.Parts != isOpen) {
		marker = -1 // that is of a later deletion, and perhaps another entry has it
	}
	isNewer := own >= 0 && o.Version != "" && all[own].version != o.Version
	if marker >= 0 && (own > marker+1 || isNewer) {
		// Somebody has deleted it right before our request, so that marker is right above it. Perhaps another entry has that. Or
		// he has written it anew then, and our marker hides that.
		t.shown, t.hidesNewer = t.shown+1, true
		return
	}
	switch {
	case marker < 0 && (own >= 0 || isNothing(o) && !isFolderMark(o)): // somebody has brought it back, or it never went
		t.shown++
		t.canGo = t.canGo || canHide(o, all)
		t.hidesNewer = t.hidesNewer || hidesNewer(o, own, marker, all, x.s.hidesOthers())
	case own < 0 && isFolderMark(o): // the way back makes it again
	default:
		t.others++
		if own < 0 {
			t.hasGone = true
			t.missing++
		}
	}
	if marker < 0 {
		return // if it was not brought back, the last call was done with it
	}
	if own >= 0 && (o.Marker == "" || o.Parts != "") {
		// So the marker goes too, when nothing is left below it, and once ours has gone, what is still there is older.
		o.Marker, o.Parts = all[marker].version, ""
		t.rows[o.Name] = o
	}
	below := all[marker+1:]
	if n := slices.IndexFunc(below, func(v stored) bool { return v.isMarker }); n >= 0 {
		below = below[:n] // what is below the next marker was deleted at another time
	}
	for _, v := range below {
		x.has(t, v)
	}
	x.has(t, all[marker])
	if len(below) == 0 { // before that, the name would show an old version again
		below = all[marker : marker+1]
	}
	for _, v := range goesNow(below) {
		x.takes(going{stored: v, t: t, isFile: own >= 0 && v.version == all[own].version})
	}
}

// remove asks for everything, up to 1,000 with one request. busy says that the service had no time for any of them.
func (x *storeErasing) remove(ctx context.Context, all []going) (busy, err error) {
	isAny := false // whether the service has had time for anything
	for len(all) > 0 {
		n := min(len(all), manyKeys)
		if x.isBlind && !x.isProven {
			// Before anything else goes, the answer says whether it was only hidden. If the bucket says that itself, not even one goes.
			if n = 1; all[0].canProve() {
				keeps, err := x.s.keepsVersions(ctx)
				if err != nil && !isForbidden(err) && !isUnknown(err) {
					return nil, err
				}
				if x.onlyHides, x.isOff = keeps, err == nil && !keeps; keeps {
					return nil, nil // the next look ends everything
				}
			}
		}
		some, err := x.mayGo(ctx, all[:n])
		if err != nil {
			return nil, err
		}
		if all = all[n:]; len(some) == 0 {
			continue
		}
		list := []stored{}
		for _, v := range some {
			if !x.begins(v.t.Name) {
				return nil, context.Canceled // nobody waits for this call any more
			}
			v.t.isBegun = true
			list = append(list, v.stored)
		}
		markers, refused, touched, err := x.s.removeTouched(ctx, list)
		if isOnItsWay(err) {
			x.files.isLost(x.last)
		}
		if isOnItsWay(err) || rcl.WasNotSent(err) {
			for _, v := range some { // nothing else is sent, so what the other answers have hidden stays so, see show
				if _, isHidden := markers[v.key]; isHidden && x.isBlind {
					x.hides(v.t.Name, errInDoubt(v.t.Name))
				}
			}
			return nil, err
		}
		files, again, asks := int64(0), []going{}, false
		for _, v := range some {
			why := refused[v.key]
			if why == nil && !isPassing(err) && !isAboutSignIn(err) {
				why = err
			}
			// Is it about this version, or about the key? The answer to the look before a deletion has no text for that.
			isUnsure := isAboutSignIn(why) || errors.As(why, new(notSent))
			asks = asks || isUnsure
			switch {
			case why == nil && v.isFile && touched[v.key] && !x.counted[versionID(v.stored)]:
				if files++; err != nil { // perhaps it is still there, and then it comes again
					x.counted[versionID(v.stored)] = true
				}
			case why == nil:
			case isUnsure && !v.isAgain:
				v.isAgain = true
				again = append(again, v)
			default:
				x.refused[versionID(v.stored)] = why
			}
		}
		if x.isBlind && len(markers) > 0 {
			if err := x.show(ctx, markers); err != nil || x.onlyHides {
				return nil, err
			}
		}
		x.wentAway(ctx, files)
		if isAboutSignIn(err) {
			return nil, err
		}
		if asks { // so a list tells, and if the key works, each one gets a second try
			if err := x.s.list(ctx, x.folder, 1, func(stored) error { return nil }); err != nil {
				return nil, err
			}
			all = append(all, again...)
		}
		if isPassing(err) {
			busy = err
			continue
		}
		isAny = true
		// If nothing has happened to it, because it is another one by now, nothing is proven.
		x.isProven = x.isProven || err == nil && len(refused) == 0 && touched[some[0].key] && some[0].canProve()
	}
	if isAny {
		return nil, nil
	}
	return busy, nil
}

// mayGo leaves out what a deletion by versions has hidden and what has no id of its own, unless the bucket keeps versions:
// otherwise somebody can have written a new file by now, which has the same id. If the bucket keeps them again only since the
// last look, that can have happened before. So after the first question comes another look.
func (x *storeErasing) mayGo(ctx context.Context, some []going) ([]going, error) {
	isInDoubt := func(v going) bool { return v.t.Hidden != nil && v.version == noVersion }
	if !slices.ContainsFunc(some, isInDoubt) {
		return some, nil
	}
	keeps, err := x.s.keepsVersions(ctx)
	if err != nil {
		return nil, err
	}
	x.keeps, x.kept = keeps, x.kept && keeps
	if x.kept {
		return some, nil
	}
	rest := []going{}
	for _, v := range some {
		if isInDoubt(v) && keeps {
			continue // until the next look
		}
		if isInDoubt(v) {
			x.refused[versionID(v.stored)] = wire.Errorf(wire.CodeCannotErase,
				"%q is from a time before the bucket kept versions, and it does not keep them any more; so it stays, because a new file could have the same id; delete it with the console of the service", x.named(v))
		} else {
			rest = append(rest, v)
		}
	}
	return rest, nil
}

// show is for a key that cannot list versions, and has perhaps only hidden something. It takes the markers away, if the key may
// do that. A marker without an id of its own has replaced what had none either, so only what can be seen again was hidden. If a
// marker stays, no list shows that any more. So its thing ends here, and the queue remembers it for the next call.
func (x *storeErasing) show(ctx context.Context, markers map[string]string) error {
	x.onlyHides = true
	list, isHidden, isNamed := []stored{}, false, true
	for key, id := range markers {
		if id == "" && x.isOff { // MinIO does not name that one
			id = noVersion
		}
		list, isHidden = append(list, stored{key: key, version: id, isMarker: true}), isHidden || id != noVersion
		isNamed = isNamed && id != ""
	}
	isProven := x.isProven
	x.isProven = isProven || !isHidden || !isNamed // perhaps, see reason
	some := slices.DeleteFunc(slices.Clone(x.things), func(t *storeThing) bool {
		return t.isOver || !slices.ContainsFunc(list, t.isAbout)
	})
	for _, t := range some {
		t.hasMarker, t.hasGone = true, true
		x.hides(t.Name, x.reason(ctx, t))
	}
	refused, err := x.takeAway(ctx, list)
	for _, t := range some {
		if t.hasMarker = err != nil || slices.ContainsFunc(list, func(v stored) bool { return t.isAbout(v) && refused[v.key] != nil }); t.hasMarker {
			x.ends(ctx, t)
		} else {
			x.hides(t.Name, nil)
		}
	}
	switch {
	case isOnItsWay(err):
		return err
	case err != nil || len(refused) > 0:
		return nil
	}
	if x.isProven = isProven; isHidden {
		return nil
	}
	x.onlyHides, err = x.canSee(ctx, markers)
	return err
}

// isAbout reports whether a version belongs to a thing.
func (t *storeThing) isAbout(v stored) bool {
	return v.key == t.key || strings.HasPrefix(v.key, t.key+"/")
}

// takeAway deletes markers. If one stays, no list of this key shows what is behind it, also not to the next call. So as long as
// the service answers that it has no time, or that something is wrong with the sign-in, it is asked again. Nothing else gets the
// id of a marker in the trash.
func (x *storeErasing) takeAway(ctx context.Context, markers []stored) (refused map[string]error, err error) {
	refused = map[string]error{}
	for try := 1; ; try++ {
		var more map[string]error
		_, more, err = x.s.remove(ctx, markers)
		err = cmp.Or(err, signInOf(more))
		maps.DeleteFunc(more, func(_ string, why error) bool { return isAboutSignIn(why) })
		maps.Copy(refused, more)
		markers = slices.DeleteFunc(slices.Clone(markers), func(v stored) bool { return refused[v.key] != nil })
		if !isPassing(err) && !isAboutSignIn(err) || errors.Is(err, errSilent) || try > mostChanges || len(markers) == 0 {
			return refused, err
		}
		if pause(ctx, nil, try) != nil {
			return refused, err
		}
	}
}

// canSee reports whether something has one of these names. The list ends behind the last one, and what was before the first one
// is mostly gone by now, so it is short.
func (x *storeErasing) canSee(ctx context.Context, names map[string]string) (isAny bool, err error) {
	keys := slices.Sorted(maps.Keys(names))
	first, last, n := keys[0], keys[len(keys)-1], 0
	for n < min(len(first), len(last)) && first[n] == last[n] {
		n++
	}
	err = x.s.list(ctx, first[:strings.LastIndex(first[:n], "/")+1], 0, func(o stored) error {
		if _, isAny = names[o.key]; isAny || o.key > last {
			return errEnough
		}
		return nil
	})
	if errors.Is(err, errEnough) {
		err = nil
	}
	return isAny, err
}
