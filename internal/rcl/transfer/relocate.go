package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// This file gives things in an object store another place by copying each object. See docs/design/objects.md. The rules:
// first all copies are made and proven, then the queue says so in one step, and only then the first original goes, right
// after a list has shown its twin. What has happened is never known from an answer alone, always from a list. So each step
// can begin again after any interruption.

// Relocate implements queue.Files.
func (t *Files) Relocate(ctx context.Context, r queue.Relocation, on queue.Relocating) error {
	if !itemID.MatchString(r.ID) {
		return wire.Errorf(wire.CodeInternal, "%q cannot be the id of a relocation", r.ID)
	}
	reports := &reports{on: on, clean: func(text string) string { return textOf(t.runtime.Clean(wire.Errorf(wire.CodeInternal, "%s", text))) }}
	err := t.runtime.Use(ctx, []string{r.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		return t.relocate(ctx, b[0], r, reports.all())
	})
	reports.end() // fn may still be running
	if own := (as{}); errors.As(err, &own) {
		return own.error
	}
	if open := (*rcl.OpenError)(nil); errors.As(err, &open) {
		err = open.Err
	}
	if errors.Is(err, queue.ErrExists) {
		return queue.ErrExists
	}
	if r.Begun && r.Way == wire.WayCopy {
		err = afterCopies(err)
	}
	return asRefused(err)
}

// afterCopies makes a refusal an error like all others. It would say that nothing has happened, and copies can be there.
func afterCopies(err error) error {
	if errors.As(err, new(refusal)) {
		return wire.Errorf(wire.CodeOf(err), "%s", textOf(err))
	}
	return err
}

// reports hands on what a call of Relocate has to say, one thing at a time and nothing after its end.
type reports struct {
	on     queue.Relocating
	clean  func(text string) string // of secrets, because a warning can have a text of the server in it
	mu     sync.Mutex
	isOver bool
}

func (r *reports) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.isOver = true
}

func (r *reports) report(call func() error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isOver {
		return errStopped
	}
	if err := call(); err != nil {
		return wire.Errorf(wire.CodeOf(err), "%w", as{err})
	}
	return nil
}

func (r *reports) all() queue.Relocating {
	return queue.Relocating{
		Stop:    r.on.Stop,
		Counted: func(c queue.Counted) error { return r.report(func() error { return r.on.Counted(c) }) },
		Known: func(part int) (list []queue.Object, err error) {
			err = r.report(func() (err error) {
				list, err = r.on.Known(part)
				return err
			})
			return list, err
		},
		Save: func(part int, list []queue.Object) error {
			return r.report(func() error { return r.on.Save(part, list) })
		},
		Seal:  func() error { return r.report(r.on.Seal) },
		Moved: func(p wire.ObjectProgress) { _ = r.report(func() error { r.on.Moved(p); return nil }) },
		Warn:  func(text string) { _ = r.report(func() error { r.on.Warn(r.clean(text)); return nil }) },
		// They write nothing down.
		Beside: r.on.Beside, FolderOf: r.on.FolderOf,
	}
}

func (t *Files) relocate(ctx context.Context, b *rcl.Backend, r queue.Relocation, on queue.Relocating) error {
	path := cmp.Or(r.From, r.To)
	s, from, err := t.bucketOf(ctx, b, path)
	if err != nil {
		return err
	}
	s.stop = on.Stop
	var once sync.Once
	sayParts := func() {
		if s.partsStay.Load() {
			once.Do(func() { on.Warn(partsStayOf(cmp.Or(outsideTrash(r.From), r.To))) })
		}
	}
	defer sayParts()
	if r.Way == wire.WayVersions {
		if err := s.tryOut(ctx, from, r.Begun); err != nil {
			return err
		}
		return t.hide(ctx, s, from, path, r, on)
	}
	other, to, err := t.bucketOf(ctx, b, r.To)
	if err != nil {
		return err
	}
	x := &relocation{
		Relocation: r, files: t, s: s, on: on, sayParts: sayParts, fromKey: from, toKey: to, fromTrash: isInTrash(r.From), toTrash: isInTrash(r.To), isBegun: r.Begun,
		most: atOnce, records: map[string]*copied{}, unsaved: map[int]bool{}, same: map[string]pair{}, unlike: map[string]pair{},
	}
	x.path = cmp.Or(outsideTrash(r.From), r.To)
	if s.name != other.name {
		return refuseForGood(wire.CodeCannotMove, "%q can only be moved within its bucket; copy it to the other one, and then delete the original", x.path)
	}
	i, leave, err := t.take(ctx, r.ID)
	if err != nil {
		return err
	}
	defer leave()
	x.item = i
	if err = x.run(ctx); err == nil || !x.isBegun {
		i.isRelocating = false
		return err
	}
	return afterCopies(err)
}

// outsideTrash returns a place, or nothing if that is in the trash, where nobody knows it.
func outsideTrash(path string) string {
	if isInTrash(path) {
		return ""
	}
	return path
}

// partsStayOf is the warning about parts of copies that nobody can see.
func partsStayOf(path string) string {
	return fmt.Sprintf("Parts of copies of %q stay in the bucket, because the service refuses to delete them. No list shows them, and they can cost money until a rule of the bucket for unfinished uploads deletes them. With the right s3:AbortMultipartUpload, this key can do that itself the next time.", path)
}

// relocation is one call of Relocate with WayCopy. Names are those of objects below the thing, as in queue.Object.
type relocation struct {
	queue.Relocation
	files *Files
	item  *item
	s     *bucket
	on    queue.Relocating
	path  string // the place that the user knows, for the texts
	// sayParts says once that parts of copies stay, if that is so. onlyHides says that the same was said about whole copies.
	sayParts  func()
	onlyHides bool

	fromKey, toKey     string // of the thing, as if it were a file
	from, to           string // what the keys at the two places begin with, see prefixOf
	fromTrash, toTrash bool   // nobody else knows this place
	isBegun            bool   // Counted has come to its end
	isReady            bool   // the bucket was tried out
	hasVersions        *bool  // the bucket keeps versions, or has done so before; nil if nobody has asked yet
	seesNone           bool   // but nobody can list them there
	// kept is the last answer about that. isAsked says that it is from a moment ago. See ready.
	kept    versioning
	isAsked bool
	// spared has the names at the new place where a new object or a marker would replace something hidden, and what that is.
	spared map[string]stored

	// src and dst are what the last lists have shown at the two places, and names has those of src in their order.
	src, dst map[string]stored
	names    []string
	isFresh  bool // these are the lists of the look, and nothing was sent since then

	records      map[string]*copied
	parts        [][]*copied // as they are saved
	unsaved      map[int]bool
	same, unlike map[string]pair // what was compared, because the ETags do not tell

	most  int // requests at a time
	sent  int // copies that this call has sent
	slow  int // the value of sent when most was changed
	round round
}

// pair are the ETags of an original and of what is at its new place.
type pair struct{ from, to string }

// copied is what is known about the copy of one object.
type copied struct {
	queue.Object
	part int // see relocation.parts
	// isUnsure says that an earlier request for it can have worked, or can still arrive.
	isUnsure bool
}

// round is what has become of the copies between two looks.
type round struct {
	answered int             // the requests with a clear answer
	silent   int             // those without one since then
	last     error           // the last one without
	delayed  map[string]bool // the copies that nobody has sent, or for which the service had no time
	unmet    map[string]bool // those that the service has refused, because of what is at one of the two places
	isLost   bool            // one without an answer can still replace something
	fatal    error           // why no more is sent
}

func (x *relocation) isFile() bool { return x.Kind == wire.File }

// done is what the user has asked for, for the end of a sentence.
func (x *relocation) done() string {
	if x.toTrash {
		return "deleted"
	}
	return "moved"
}

func (x *relocation) run(ctx context.Context) error {
	if x.Phase == queue.PhaseUndo && !x.Begun {
		return nil // nothing was ever sent
	}
	if err := x.awaitLast(ctx); err != nil {
		return err
	}
	x.item.isRelocating, x.item.isKnown = true, x.item.isKnown || !x.Begun
	if x.Begun || x.Phase != queue.PhaseCopy {
		if err := x.load(ctx); err != nil {
			return err
		}
	} else if err := x.look(ctx); err != nil {
		return err
	}
	switch x.Phase {
	case queue.PhaseUndo:
		return x.undo(ctx)
	case queue.PhaseCopy:
		if err := x.copyAll(ctx); err != nil {
			return err
		}
	}
	return x.removeAll(ctx)
}

// removed is the last request of an item to an object store, if nobody knows what has become of it. See late.
const removed action = 100

// awaitLast makes sure that no deletion of an earlier call can arrive any more. If its object has got back meanwhile, that
// would have the same ETag, and be gone at both places.
func (x *relocation) awaitLast(ctx context.Context) error {
	if !x.item.late.isOpen() && (x.item.isKnown || !x.Begun || x.Phase == queue.PhaseCopy) { // see awaitTakenBack
		return nil
	}
	err := x.s.list(ctx, x.fromKey, 1, func(stored) error { return nil })
	if isNoAnswer(err) {
		return isGone(err)
	}
	// That the service refuses the list says nothing about the deletion, and after a refusal nobody asks again.
	if last := x.files.hear(x.Connection, x.item); !last.isOver(onItsWayFor) {
		return errCanArrive(whereAll(x.Relocation))
	}
	x.item.late, x.item.isKnown = late{}, true
	return err
}

// awaitTakenBack is awaitLast for the phase copy after a start of the engine. The one before can have asked for the deletion of
// an outdated copy, and a server that does not look at the ETag would then delete the next copy, when the original has gone. Or it
// has sent a copy that no list shows. If the server does not look at the conditions, that could come after everything else, and
// replace the next copy with what somebody has saved at the old place by then.
func (x *relocation) awaitTakenBack(ctx context.Context, todo, back []string) error {
	if x.item.isKnown || len(back) == 0 && !slices.ContainsFunc(todo, func(name string) bool {
		k := x.records[name]
		return k != nil && (k.Copy == "" || !isTag(k.ETag, x.src[name].etag)) // the list can be too old to show the copy
	}) {
		return nil
	}
	if err := x.ready(ctx); err != nil || !x.s.ignores {
		return err
	}
	if last := x.files.hear(x.Connection, x.item); !last.isOver(onItsWayFor) {
		x.item.late = late{what: removed, since: last.since} // so the next call asks before it reads the lists
		return errCanArrive(whereAll(x.Relocation))
	}
	x.item.isKnown = true
	return nil
}

// errCanArrive says why a call does nothing for two minutes: a deletion without an answer can still arrive. meanwhile is what
// is so until then. The web screens know how this begins.
func errCanArrive(meanwhile string) error {
	return wire.Errorf(wire.CodeRemoteTimeout, "%w", because{"filebridge waits for about two minutes, because the service can still be at work on the last request; " + meanwhile, queue.ErrAtWork})
}

// whereAll is for errCanArrive. At such a moment, a part of a thing can be neither at the old place nor in the list of the trash.
func whereAll(r queue.Relocation) string {
	is, isBack := "what has left its old place is at the new one, and the rest follows", r.From == "" || isInTrash(r.From)
	switch {
	case r.Phase != queue.PhaseRemove && isBack: // more is not known, because another program can have deleted something
		is = "filebridge has taken nothing out of the trash"
	case r.Phase != queue.PhaseRemove:
		is = "filebridge has deleted none of the originals"
	case isBack:
		is = "what has left the trash is at its old place, and the rest follows"
	case r.To == "" || isInTrash(r.To):
		is = "what has left its place is in the trash, and the rest follows"
	}
	return "nothing is lost: " + is
}

// lose notes a request that can still delete or replace something, although this call ends.
func (x *relocation) lose() { x.item.late = late{what: removed} }

// isGone makes an error of a service without time, or without an answer, one after which everybody waits for it. So nobody
// gives up a deletion that can still arrive, and puts the thing back before that.
func isGone(err error) error {
	if err == nil || !isPassing(err) || errors.As(err, new(*wire.Error)) || errors.Is(err, context.Canceled) {
		return err
	}
	if err = rcl.Said(err); strings.HasPrefix(err.Error(), "the service does not answer") {
		return wire.Errorf(wire.CodeRemoteUnreachable, "%w", err)
	}
	return wire.Errorf(wire.CodeRemoteUnreachable, "the service has no time or does not answer: %w", err)
}

// load reads what earlier calls have written.
func (x *relocation) load(ctx context.Context) error {
	for part := 0; ; part++ {
		list, err := x.on.Known(part)
		if err != nil {
			return err
		}
		if list == nil {
			break
		}
		x.parts = append(x.parts, nil)
		for _, o := range list {
			k := &copied{Object: o, part: part, isUnsure: o.Copy == ""}
			x.records[o.Name] = k
			x.parts[part] = append(x.parts[part], k)
		}
	}
	if x.Kind == "" {
		var err error
		if x.Kind, err = x.s.kindOf(ctx, x.fromKey, x.path, ""); wire.CodeOf(err) == wire.CodePathNotFound {
			x.Kind, err = x.s.kindOf(ctx, x.toKey, x.path, "")
		}
		if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
			return err
		}
	}
	x.from, x.to = prefixOf(x.fromKey, x.Kind), prefixOf(x.toKey, x.Kind)
	return nil
}

// save writes down what has changed.
func (x *relocation) save() error {
	x.sayParts() // because the row can forget their ids
	for _, part := range slices.Sorted(maps.Keys(x.unsaved)) {
		list := make([]queue.Object, len(x.parts[part]))
		for i, k := range x.parts[part] {
			list[i] = k.Object
		}
		if err := x.on.Save(part, list); err != nil {
			return err
		}
		delete(x.unsaved, part)
	}
	return nil
}

// expect notes that a copy of an object will be sent.
func (x *relocation) expect(name string) *copied {
	k, o := x.records[name], x.src[name]
	if k == nil {
		last := len(x.parts) - 1
		if last < 0 || len(x.parts[last]) >= manyKeys {
			x.parts = append(x.parts, nil)
			last++
		}
		k = &copied{part: last}
		x.records[name], x.parts[last] = k, append(x.parts[last], k)
	}
	if k.Copy != "" { // the service has made one, and perhaps no list shows it yet
		k.isUnsure = true
	}
	k.Object = queue.Object{Name: name, Size: o.size, ETag: o.etag, Parts: k.Parts}
	x.unsaved[k.part] = true
	return k
}

// forget is for a copy that is certainly not ours, because nobody has sent it or somebody else has the name.
func (x *relocation) forget(k *copied) {
	if k.isUnsure || k.Parts != "" {
		return
	}
	delete(x.records, k.Name)
	x.parts[k.part] = slices.DeleteFunc(x.parts[k.part], func(other *copied) bool { return other == k })
	x.unsaved[k.part] = true
}

// tell reports how far the call is.
func (x *relocation) tell(phase wire.ObjectPhase, p wire.ObjectProgress) {
	p.Phase = phase
	x.on.Moved(p)
}

// look finds out what the thing is and whether it can get to its new place. It changes nothing but for the try-out.
func (x *relocation) look(ctx context.Context) error {
	if x.Kind != wire.File && x.Kind != wire.Folder {
		kind, err := x.s.kindOf(ctx, x.fromKey, x.path, "")
		if err != nil {
			return isGone(err)
		}
		x.Kind = kind
	}
	x.from, x.to = prefixOf(x.fromKey, x.Kind), prefixOf(x.toKey, x.Kind)
	if x.from == x.to || !x.isFile() && strings.HasPrefix(x.to, x.from) {
		return refuseForGood(wire.CodeBadRequest, "%q cannot be moved into itself", x.path)
	}
	isTaken, err := x.s.isTaken(ctx, x.toKey)
	if err != nil {
		return isGone(err)
	}
	if isTaken {
		return queue.ErrExists
	}
	// The texts name the place where the thing is, also in the trash, because the user has to look there with another program.
	c := &counting{s: x.s, path: x.From, prefix: x.from, to: x.to, moved: func(objects, bytes int64) {
		x.tell(wire.ObjectsCounting, wire.ObjectProgress{Total: objects, BytesTotal: bytes})
	}}
	if err := c.run(ctx); err != nil {
		return isGone(err)
	}
	switch {
	case len(c.found) == 0:
		return refuse(wire.CodePathNotFound, "%q does not exist", x.From)
	case x.isFile() && !c.found[0].fits(x.Size):
		return refuseForGood(wire.CodeChanged, "%q was changed since it was chosen, so it was not %s", x.path, x.done())
	}
	x.src, x.dst, x.isFresh = make(map[string]stored, len(c.found)), map[string]stored{}, true
	for _, o := range c.found {
		name := o.key[len(x.from):]
		x.src[name], x.names = o, append(x.names, name)
	}
	if err := x.mayWrite(ctx, x.names); err != nil {
		return err
	}
	x.warnBefore(c.found)
	if err := x.on.Counted(queue.Counted{Kind: x.Kind, Objects: int64(len(c.found)), Bytes: c.bytes}); err != nil {
		return err
	}
	x.isBegun = true
	return nil
}

// warnBefore says what can get lost at this server, and what the copies cannot keep.
func (x *relocation) warnBefore(all []stored) {
	if x.s.ignores {
		places := fmt.Sprintf("%q or %q", x.From, x.To)
		if x.fromTrash || x.toTrash { // where nobody else writes
			places = fmt.Sprintf("%q", x.path)
		}
		x.on.Warn(fmt.Sprintf("This server does not protect files that somebody writes meanwhile. Do not write to %s until this is done.", places))
	}
	var classes, unknown, restored []string
	for _, o := range all {
		name := o.key[len(x.from):]
		if o.class != "" && o.class != string(types.StorageClassStandard) && classFor(o) == "" {
			classes, unknown = append(classes, o.class), append(unknown, name)
		}
		if o.isRestored {
			restored = append(restored, name)
		}
	}
	which := func(names []string) string {
		if len(names) == 1 {
			return fmt.Sprintf("%q", x.at(names[0]))
		}
		return some(len(names), "", "") + fmt.Sprintf(" of %q", x.path)
	}
	if n := len(unknown); n > 0 {
		slices.Sort(classes)
		x.on.Warn(fmt.Sprintf("filebridge does not know the storage class of %s (%s), so %s that of the bucket, which can cost more.",
			which(unknown), strings.Join(slices.Compact(classes), ", "), oneOr(n, "the copy gets", "the copies get")))
	}
	if n := len(restored); n > 0 {
		x.on.Warn(fmt.Sprintf("%s from an archive, and %s archived again. Before somebody can read, move or put back %s, it has to be restored there with the console of the service.",
			which(restored)+oneOr(n, " was restored", " were restored"), oneOr(n, "its copy is", "their copies are"), oneOr(n, "the copy", "one of the copies")))
	}
}

// ready comes before each large request that changes something. Somebody can switch the versions of a bucket off at any time,
// so it asks each time, and looks again if the answer is another one.
func (x *relocation) ready(ctx context.Context) error {
	if !x.isReady {
		if err := x.s.tryOut(ctx, x.toKey, x.Phase != queue.PhaseCopy); err != nil {
			return isGone(err)
		}
		// The last answer can be from before the lists, and the try-out can have found out that there are versions.
		x.isReady, x.hasVersions = true, nil
		return x.spare(ctx, x.Phase)
	}
	if x.isAsked || x.neverKept() {
		return nil
	}
	last := x.kept
	x.hasVersions = nil
	if _, err := x.keptVersions(ctx); err != nil {
		return isGone(err)
	}
	if x.isAsked = true; reflect.DeepEqual(x.kept, last) {
		return nil
	}
	return x.spare(ctx, x.Phase)
}

// neverKept reports whether this call has heard that the bucket has no versions, and nothing else since then.
func (x *relocation) neverKept() bool {
	state := x.s.shared()
	return x.isReady && x.kept.Status == "" && !x.kept.isGuess && !state.get(&state.hasVersions)
}

// spare finds out what somebody has deleted before and what this phase could delete for good. Where a bucket does not keep all
// versions any more, a new object or a marker replaces the version of its name with the id "null", also if that is hidden, and
// so perhaps in the trash. If an original has something like that behind it, nothing goes. For the new place see spared.
func (x *relocation) spare(ctx context.Context, phase queue.Phase) error {
	x.spared = map[string]stored{}
	if _, err := x.keptVersions(ctx); err != nil {
		return isGone(err)
	}
	if x.isAsked = true; x.kept.Status == "" && !x.kept.isGuess || x.kept.hidesAll() {
		return nil
	}
	for _, place := range []struct {
		prefix         string
		isTrash, isNew bool        // in the trash, each name is used only once
		not            queue.Phase // in which nothing changes there
	}{{x.from, x.fromTrash, false, queue.PhaseUndo}, {x.to, x.toTrash, true, queue.PhaseRemove}} {
		if place.isTrash || phase == place.not {
			continue
		}
		var marks []stored // or something with content that has such a name, see isMark
		note := func(old stored) error {
			name := old.key[len(place.prefix):]
			if place.isNew {
				x.spared[name] = old
			} else if x.isTwin(name) || phase == queue.PhaseCopy && x.isAtOldPlace(name) { // everything else stays
				return x.errLost(x.From, name)
			}
			return nil
		}
		err := x.s.versions(ctx, place.prefix, func(all []stored) error {
			key := all[0].key
			hidden := slices.IndexFunc(all, func(v stored) bool { return v.version == noVersion })
			isInDanger := hidden > 0 && !all[hidden].isMarker && all[hidden-1].isMarker && !x.kept.hides(key)
			if isInDanger && all[hidden].isUnsaid && strings.HasSuffix(key, "/") {
				marks = append(marks, all[hidden])
			} else if isInDanger && !all[hidden].isMark() {
				if err := note(all[hidden]); err != nil {
					return err
				}
			}
			if x.isFile() {
				return errEnough // all others only begin like it
			}
			return nil
		})
		// A key that may not see versions has never deleted anything by them, and without markers nothing in the trash needs them.
		// But where a bucket keeps some, every other refusal is no answer.
		isNone := isUnknown(err) && x.kept.Status == "" || errors.Is(err, errNoMarkers)
		if err != nil && !errors.Is(err, errEnough) && !isForbidden(err) && !isNone {
			return isGone(err)
		}
		if err := x.s.measure(ctx, marks); err != nil {
			return isGone(err)
		}
		for _, old := range marks {
			if old.isMark() {
				continue
			}
			if err := note(old); err != nil {
				return err
			}
		}
	}
	return nil
}

// mayWrite is what ready is, before requests that give objects these names at the new place. It refuses one that is in spared.
// What comes back from the trash with the same content may have it: that is mostly what the deletion has left behind, and a
// cancellation loses nothing, because until the end the trash has the content too.
func (x *relocation) mayWrite(ctx context.Context, names []string) error {
	if err := x.ready(ctx); err != nil || len(x.spared) == 0 { // as almost always, and there can be 500,000 names
		return err
	}
	var some [][2]stored // whose ETags prove nothing: with KMS, for example, a copy has another one than its original
	for _, name := range names {
		old, isSpared := x.spared[name]
		switch o := x.src[name]; {
		case !isSpared:
		case x.fromTrash && isTag(old.etag, o.etag):
			delete(x.spared, name)
		case x.fromTrash && old.canBeAsLarge(o):
			some = append(some, [2]stored{old, o})
		default:
			return x.errLost(x.To, name)
		}
	}
	if len(some) == 0 {
		return nil
	}
	var different error // the first one
	err := x.each(len(some), func(i int) (func(), error) {
		old, o := some[i][0], some[i][1]
		isSame, err := x.s.isSame(ctx, old, o)
		if err != nil && !isForbidden(err) {
			return nil, err
		}
		return func() {
			if isSame {
				delete(x.spared, old.key[len(x.to):])
			} else {
				different = cmp.Or(different, x.errLost(x.To, old.key[len(x.to):]))
			}
		}, nil
	})
	return cmp.Or(err, different)
}

// errLost names what would be lost, and what the user can do about it.
func (x *relocation) errLost(path, name string) error {
	more := "" // if the one behind an original is put back now, that is a copy, and it stays where it is
	if path == x.To {
		more = ", or put the older one back first"
	}
	if name != "" {
		path = below(path, x.s.shown(name))
	}
	return refuseForGood(wire.CodeCannotMove, "the bucket still has an older %q, which was deleted, and would lose that for good, because %s%s", path, x.kept.whyLost(), more)
}

// lists reads both places.
func (x *relocation) lists(ctx context.Context) error {
	x.src, x.dst, x.names, x.isFresh = map[string]stored{}, map[string]stored{}, nil, false
	x.isAsked = x.isAsked && x.isFile() // that of a folder can take long
	err := x.read(ctx, x.from, x.fromTrash, func(o stored) {
		name := o.key[len(x.from):]
		x.src[name], x.names = o, append(x.names, name)
	})
	if err == nil {
		err = x.read(ctx, x.to, x.toTrash, func(o stored) { x.dst[o.key[len(x.to):]] = o })
	}
	return isGone(err)
}

// read lists one place. In the trash, objects have the ids of their versions if there are any, because there they shall go
// without a marker.
func (x *relocation) read(ctx context.Context, prefix string, isTrash bool, each func(stored)) error {
	if isTrash {
		hasVersions, err := x.keptVersions(ctx)
		if err != nil {
			return err
		}
		if hasVersions && !x.seesNone {
			var found []stored // if an error comes in the middle, only the list after that counts
			err := x.s.versions(ctx, prefix, func(all []stored) error {
				if (!x.isFile() || all[0].key == prefix) && !all[0].isMarker {
					found = append(found, all[0])
				}
				if x.isFile() {
					return errEnough // all others only begin like it
				}
				return nil
			})
			switch isRead := err == nil || errors.Is(err, errEnough); {
			case isRead && len(found) > 0:
				if err := x.s.measure(ctx, found); err != nil {
					return err
				}
				for _, o := range found {
					each(o)
				}
				return nil
			case isRead: // some servers answer with something else than versions, see lookBelow
			case !isForbidden(err) && !isUnknown(err):
				return err
			default:
				x.seesNone = true
			}
		}
	}
	most := 0
	if x.isFile() {
		most = 1
	}
	return x.s.sized(ctx, prefix, most, func(o stored) error {
		if !x.isFile() || o.key == prefix {
			each(o)
		}
		return nil
	})
}

func (x *relocation) keptVersions(ctx context.Context) (bool, error) {
	if x.hasVersions == nil {
		v, err := x.s.versioning(ctx)
		// Who has answered this before and refuses it once has not said that there are none.
		if state := x.s.shared(); isNoAnswer(err) || err != nil && !isForbidden(err) && state.get(&state.saysVersions) {
			return false, err
		}
		if err != nil && !x.isReady { // the try-out can still find out more
			return false, nil
		}
		has := err == nil && v.Status != ""
		x.hasVersions, x.kept = &has, v
	}
	return *x.hasVersions, nil
}

// together works on n things, some of them at a time. What work gives to tell is done here, one after the other, so that
// nothing of the relocation needs a lock. It begins no more once goesOn is false, and returns how many it has begun.
func (x *relocation) together(n int, work func(i int, tell func(func())), goesOn func() bool, everySecond func()) int {
	news, clock := make(chan func()), time.NewTicker(time.Second)
	defer clock.Stop()
	begun, running := 0, 0
	for {
		for begun < n && running < x.most && goesOn() {
			i := begun
			begun++
			running++
			go func() {
				work(i, func(what func()) { news <- what })
				news <- func() { running-- }
			}()
		}
		if running == 0 {
			return begun
		}
		select {
		case what := <-news:
			what()
		case <-clock.C:
			everySecond()
		}
	}
}

// isTwin reports whether the last lists show an object at both places with the same content, as far as somebody has proven.
func (x *relocation) isTwin(name string) bool {
	o, c, k := x.src[name], x.dst[name], x.records[name]
	if c.key == "" || o.key == "" || !o.canBeAsLarge(c) {
		return false
	}
	compared, isCompared := x.same[name]
	// The same ETag at both places can only be made from the content.
	return isTag(o.etag, c.etag) || k != nil && isTag(k.ETag, o.etag) && isTag(k.Copy, c.etag) || isCompared && compared == pair{o.etag, c.etag}
}

// showsWithin is how long the lists of a service may not show what it has just done.
const showsWithin = 2 * time.Minute

// askForCopies asks about copies that the last list does not show as the service has said a moment ago. A list can be older
// than that at some services, and then a missing copy only means "not yet".
func (x *relocation) askForCopies(ctx context.Context, wants func(name string) bool) error {
	if time.Since(x.item.said) > showsWithin {
		return nil
	}
	var names []string
	for name, k := range x.records {
		c := x.dst[name]
		if wants(name) && !x.isTwin(name) && (c.key == "" || k.Copy != "" && !isTag(k.Copy, c.etag)) {
			names = append(names, name)
		}
	}
	for name := range x.round.unmet {
		if x.records[name] == nil && x.dst[name].key == "" {
			names = append(names, name)
		}
	}
	return x.askAbout(ctx, x.dst, x.to, x.toTrash, names)
}

// askAbout corrects some entries of a list. What the service names no size for gets that of its original. That proves nothing:
// an ETag, or a comparison to the end of both, still has to say that the content is the same.
func (x *relocation) askAbout(ctx context.Context, list map[string]stored, prefix string, isTrash bool, names []string) error {
	versions := make([]string, len(names))
	for i, name := range names {
		versions[i] = list[name].version
	}
	return x.each(len(names), func(i int) (func(), error) {
		name := names[i]
		leave, err := x.s.takeTurn(ctx)
		if err != nil {
			return nil, err
		}
		defer leave()
		o, err := x.s.about(ctx, prefix+name, versions[i])
		if isNoAnswer(err) {
			return nil, err
		}
		if !isTrash { // see read
			o.version = ""
		}
		return func() { // without the right to ask, the list has to do
			switch {
			case err == nil:
				if o.size < 0 {
					o.size = x.src[name].size
				}
				list[name] = o
			case outcomeOf(err) == isMissing:
				delete(list, name)
			}
		}, nil
	})
}

// each asks n questions, some of them at a time. What one of them returns is done here, one after the other.
func (x *relocation) each(n int, ask func(i int) (note func(), err error)) error {
	var failed error
	x.together(n, func(i int, tell func(func())) {
		note, err := ask(i)
		tell(func() {
			if err != nil {
				failed = cmp.Or(failed, err)
				return
			}
			note()
		})
	}, func() bool { return failed == nil && !x.s.isStopped() }, func() {})
	if failed == nil && x.s.isStopped() {
		return errStopped
	}
	return isGone(failed)
}

// lookAgainAfter is how long the first pause is before a look at what has changed, or what the service does not show yet.
var lookAgainAfter = time.Second

func (x *relocation) pause(ctx context.Context, n int) error { return pause(ctx, x.s.stop, n) }

// pause waits, each time twice as long as before.
func pause(ctx context.Context, stop <-chan struct{}, n int) error {
	select {
	case <-time.After(lookAgainAfter << (n - 1)):
		return nil
	case <-stop:
		return errStopped
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// isOutdated reports whether what is at the new place is our copy of an original that was changed since.
func (x *relocation) isOutdated(name string) bool {
	k := x.records[name]
	return k != nil && isTag(k.Copy, x.dst[name].etag) && !isTag(k.ETag, x.src[name].etag)
}

// prove compares the content where the ETags do not tell, as after a copy without an answer.
func (x *relocation) prove(ctx context.Context, wants func(name string) bool) error {
	type question struct {
		name     string
		from, to stored
	}
	var all []question
	for _, name := range x.names {
		o, c := x.src[name], x.dst[name]
		if c.key != "" && o.canBeAsLarge(c) && !x.isTwin(name) && !x.isOutdated(name) && x.unlike[name] != (pair{o.etag, c.etag}) && wants(name) {
			all = append(all, question{name, o, c})
		}
	}
	return x.each(len(all), func(i int) (func(), error) {
		q := all[i]
		isSame, err := x.s.isSame(ctx, q.from, q.to)
		return func() {
			if p := (pair{q.from.etag, q.to.etag}); isSame {
				x.same[q.name] = p
			} else {
				x.unlike[q.name] = p
			}
		}, err
	})
}

const (
	// mostLooks is a limit for a service that loses some requests every time.
	mostLooks = 25
)

// copyAll makes copies until a look finds a twin of every original, and seals that.
func (x *relocation) copyAll(ctx context.Context) error {
	changes, hasPaused := 0, false
	for n := 0; ; n++ {
		if !x.isFresh {
			x.tell(wire.ObjectsChecking, wire.ObjectProgress{Total: int64(len(x.src))})
			if err := x.lists(ctx); err != nil {
				return err
			}
		}
		x.isFresh = false
		if err := x.askForCopies(ctx, x.isAtOldPlace); err != nil {
			return err
		}
		if err := x.prove(ctx, func(name string) bool { return x.records[name] != nil }); err != nil {
			return err
		}
		todo, back, hasChanged, err := x.compare()
		if err != nil {
			return err
		}
		if len(todo) == 0 {
			return x.seal(ctx)
		}
		if hasPaused = hasChanged && n > 0 && !hasPaused; hasPaused {
			if changes++; changes > mostChanges {
				return wire.Errorf(wire.CodeChanged, "%q was changed again and again while it was copied, so nothing was %s; try again when no program writes there", x.at(todo[0]), x.done())
			}
			if err := x.pause(ctx, changes); err != nil {
				return err
			}
			continue // the next look says what there is to do
		}
		if n >= mostLooks {
			return isGone(cmp.Or(x.round.last, error(wire.Errorf(wire.CodeRemoteError, "the service does not show the copies that it has made"))))
		}
		if err := x.awaitTakenBack(ctx, todo, back); err != nil {
			return err
		}
		if err := x.takeBack(ctx, back); err != nil {
			return err
		}
		if err := x.send(ctx, todo); err != nil {
			return err
		}
	}
}

func (x *relocation) isAtOldPlace(name string) bool { return x.src[name].key != "" }

// at returns the path of an object as the user knows it.
func (x *relocation) at(name string) string {
	if name == "" {
		return x.path
	}
	return below(x.path, x.s.shown(name))
}

// seal comes when all copies are there and proven.
func (x *relocation) seal(ctx context.Context) error {
	if len(x.names) == 0 && !slices.ContainsFunc(slices.Collect(maps.Keys(x.dst)), func(name string) bool { return x.records[name] != nil }) {
		return wire.Errorf(wire.CodeChanged, "somebody has moved or deleted %q meanwhile, so nothing was %s", x.path, x.done())
	}
	if x.s.isStopped() {
		return errStopped
	}
	if err := x.endParts(ctx); err != nil { // of an original that has gone meanwhile, for example
		return err
	}
	if err := x.save(); err != nil {
		return err
	}
	if !x.fromTrash && !x.neverKept() { // the copies can have taken hours, and afterwards nobody takes anything back
		if !x.isReady { // there was nothing left to copy, and only the try-out can find out that there are versions
			if err := x.ready(ctx); err != nil {
				return err
			}
		}
		x.hasVersions = nil
		if err := x.spare(ctx, queue.PhaseRemove); err != nil {
			return err
		}
	}
	if err := x.on.Seal(); err != nil {
		return err
	}
	// What the engine before has sent was looked at as in awaitTakenBack, and all other deletions come from this one.
	x.Phase, x.item.isKnown = queue.PhaseRemove, true
	return nil
}

// compare returns what still has to be copied, and what of that has an old copy of ours, which has to go first.
// hasChanged says that this is not only because a request was lost.
func (x *relocation) compare() (todo, back []string, hasChanged bool, err error) {
	for _, name := range x.names {
		o, k := x.src[name], x.records[name]
		c, isThere := x.dst[name]
		if err := checkKey(o.key, below(x.From, name), x.From); err != nil { // it has come after the look
			return nil, nil, false, afterCopies(err)
		}
		switch {
		case strings.Trim(o.etag, `"`) == "": // so nobody could prove a copy
			return nil, nil, false, wire.Errorf(wire.CodeCannotMove, "this server does not say which content %q has (ETag), so nothing can be moved or deleted here", x.at(name))
		case !isThere:
			// If the service has refused it for a reason that nobody can see, that is none to send the same again at once.
			if !x.round.delayed[name] && (k == nil || k.Copy != "" || !isTag(k.ETag, o.etag) || x.round.unmet[name]) {
				hasChanged = true
			}
			todo = append(todo, name)
		case k != nil && x.isTwin(name):
		case k != nil && (x.toTrash || isTag(k.Copy, c.etag)):
			hasChanged = true
			todo, back = append(todo, name), append(back, name)
		case x.isFile() && (k == nil || !k.isUnsure): // so nothing there is ours
			return nil, nil, false, queue.ErrExists
		default:
			return nil, nil, false, wire.Errorf(wire.CodeChanged, "somebody has put %q at the new place meanwhile, so nothing was %s; your files are where they were", x.at(name), x.done())
		}
	}
	return todo, back, hasChanged, nil
}

// ourCopy returns what is at the new place under a name, so that remove takes away our copy and nothing else.
func (x *relocation) ourCopy(name string) stored {
	c, k := x.dst[name], x.records[name]
	isOurs := k != nil && isTag(k.Copy, c.etag)
	switch {
	case x.toTrash && c.version == "" && isOurs:
		c.version = k.Version
	case !x.toTrash:
		c.version = ""
		if isOurs && k.Version != noVersion { // everybody can write another one with that id there
			c.version = k.Version
		}
	}
	return c
}

// stays reports whether an undo has to leave a copy where it is, because only a marker could hide it.
func (x *relocation) stays(name string) bool {
	_, isSpared := x.spared[name]
	return isSpared && x.ourCopy(name).version == ""
}

// takeAway removes objects of ours, or originals. It returns why the service has kept some of them. Where it does not
// delete a version, a marker hides it.
func (x *relocation) takeAway(ctx context.Context, all []stored) (map[string]error, error) {
	x.isAsked = false
	refused, err := x.removeOrLose(ctx, all)
	var rest []stored
	if len(refused) > 0 && (err == nil || outcomeOf(err) == isBusy) {
		// A list tells whether that is about these objects, or about the key.
		if err := x.s.list(ctx, x.from, 1, func(stored) error { return nil }); err != nil {
			return nil, err
		}
		if err := signInOf(refused); err != nil { // it can work again by now
			return nil, err
		}
		// The answer to the look before a deletion has no text for that. So each one gets a second try.
		if again := slices.DeleteFunc(slices.Clone(all), func(o stored) bool { return !errors.As(refused[o.key], new(notSent)) }); len(again) > 0 {
			for _, o := range again {
				delete(refused, o.key)
			}
			more, last := x.removeOrLose(ctx, again)
			if maps.Copy(refused, more); isOnItsWay(last) { // then the call sends nothing more
				return refused, last
			}
			err = cmp.Or(last, err)
		}
		for _, o := range all {
			if o.version != "" && refused[o.key] != nil { // for a lock, not every server says AccessDenied
				rest = append(rest, o)
			}
		}
	}
	if len(rest) > 0 {
		if err := x.ready(ctx); err != nil { // a marker can replace something, and a version cannot
			return nil, err
		}
		rest = slices.DeleteFunc(rest, func(o stored) bool {
			_, isSpared := x.spared[strings.TrimPrefix(o.key, x.to)]
			return isSpared
		})
		for i := range rest {
			rest[i].version = ""
			delete(refused, rest[i].key)
		}
		x.isAsked = false
	}
	if len(rest) > 0 {
		if !x.onlyHides { // before that, because afterwards no list has them
			x.onlyHides = true
			x.on.Warn(fmt.Sprintf("The service refuses to delete some of the copies of %q for good, for example because the bucket locks new files, so filebridge can only hide them. They stay in the bucket as old versions and can cost money until its rules delete them, or somebody does that with the console of the service.", x.path))
		}
		more, last := x.removeOrLose(ctx, rest)
		maps.Copy(refused, more)
		err = cmp.Or(last, err)
	}
	return refused, cmp.Or(err, signInOf(refused))
}

// removeOrLose removes objects, and notes at once if one of the requests can still arrive, because every question after that can
// end the call. Nothing gets the id of a version again, so nobody has to wait for the deletion of one.
func (x *relocation) removeOrLose(ctx context.Context, all []stored) (map[string]error, error) {
	_, refused, err := x.s.remove(ctx, all)
	if isOnItsWay(err) && slices.ContainsFunc(all, func(o stored) bool { return o.version == "" }) {
		x.lose()
	}
	return refused, err
}

// signInOf returns an error that is about the sign-in, if there is one: it says nothing about the object that has got it.
func signInOf(refused map[string]error) error {
	for _, err := range refused {
		if isAboutSignIn(err) {
			return err
		}
	}
	return nil
}

// takeBack removes copies of originals that were changed since.
func (x *relocation) takeBack(ctx context.Context, names []string) error {
	for chunk := range slices.Chunk(names, manyKeys) {
		if err := x.mayWrite(ctx, chunk); err != nil {
			return err
		}
		if x.s.isStopped() {
			return errStopped
		}
		var all []stored
		for _, name := range chunk {
			c := x.ourCopy(name)
			if c.version == noVersion { // like the next copy, which a late request would take away then
				c.version = ""
			}
			all = append(all, c)
		}
		refused, err := x.takeAway(ctx, all)
		if err != nil {
			return isGone(err)
		}
		for _, name := range chunk {
			if err := refused[x.to+name]; err != nil {
				return wire.Errorf(wire.CodeRemoteDenied, "%q was changed while it was copied, and the service refuses to delete the old copy: %s", x.at(name), x.files.plain(err))
			}
		}
	}
	return nil
}

// asksEvery is how long after a question about versions other copies can begin. Tests use less.
var asksEvery = time.Minute

// send copies objects. Afterwards only a look says what has become of them.
func (x *relocation) send(ctx context.Context, todo []string) error {
	x.round = round{delayed: map[string]bool{}, unmet: map[string]bool{}}
	r := &x.round
	for _, name := range todo {
		r.delayed[name] = true
	}
	total := wire.ObjectProgress{Total: int64(len(x.names)), Done: int64(len(x.names) - len(todo))}
	for _, o := range x.src {
		total.BytesTotal += o.size
	}
	total.BytesDone = total.BytesTotal
	for _, name := range todo {
		total.BytesDone -= x.src[name].size
	}
	x.tell(wire.ObjectsCopying, total)
	goesOn := func() bool {
		if r.fatal == nil && ctx.Err() != nil {
			r.fatal = context.Cause(ctx)
		}
		if r.fatal == nil && x.s.isStopped() {
			r.fatal = errStopped
		}
		// The lists tell sooner than thousands of requests whether the service is there at all.
		return r.fatal == nil && !r.isLost && r.silent < 2*atOnce
	}
	save := func() {
		if err := x.save(); err != nil {
			r.fatal = cmp.Or(r.fatal, err)
		}
	}
	for len(todo) > 0 && goesOn() {
		if err := x.mayWrite(ctx, todo); err != nil {
			return err
		}
		x.isAsked = false
		chunk, asked, isAny := todo[:min(manyKeys, len(todo))], time.Now(), false
		originals, copies := make([]stored, len(chunk)), make([]*copied, len(chunk))
		for i, name := range chunk {
			originals[i], copies[i] = x.src[name], x.expect(name)
		}
		if save(); r.fatal != nil { // nothing goes that nobody knows
			return r.fatal
		}
		begun := x.together(len(chunk), func(i int, tell func(func())) {
			number := 0
			tell(func() {
				x.sent++
				number = x.sent
				delete(r.delayed, chunk[i])
			})
			made, err := x.sendOne(ctx, originals[i], copies[i], tell)
			tell(func() {
				x.hasSent(originals[i], copies[i], made, err, number)
				if err == nil {
					total.Done++
					total.BytesDone += originals[i].size
				}
				x.tell(wire.ObjectsCopying, total)
			})
		}, func() bool { // large files can take hours
			isNew := !isAny || x.neverKept() || time.Since(asked) < asksEvery
			isAny = true
			return isNew && goesOn()
		}, save)
		for _, k := range copies[begun:] {
			x.forget(k)
		}
		save()
		todo = todo[begun:]
	}
	switch {
	case r.isLost:
		x.lose()
		return isGone(r.last)
	case r.fatal != nil:
		return r.fatal
	case r.answered == 0 && r.last != nil:
		return isGone(r.last)
	}
	return nil
}

// sendOne runs beside the others, so it changes the record only through tell.
func (x *relocation) sendOne(ctx context.Context, from stored, k *copied, tell func(func())) (stored, error) {
	write := func(parts string) error {
		result := make(chan error, 1)
		tell(func() {
			k.Parts = parts
			x.unsaved[k.part] = true
			result <- x.save()
		})
		return <-result
	}
	to := x.to + from.key[len(x.from):]
	if k.Parts != "" { // an earlier call has begun with it
		if err := x.s.giveUp(ctx, to, k.Parts, nil); err != nil {
			return stored{}, err
		}
		tell(func() { delete(x.item.unclear, k.Name) }) // without its parts it cannot come any more
		if err := write(""); err != nil {
			return stored{}, err
		}
	}
	return x.s.copy(ctx, from, to, write)
}

// hasSent notes what the service has said about one copy. Nobody else uses a place in the trash. So what is there is ours,
// whatever the service has said, and undo has to know of it.
func (x *relocation) hasSent(from stored, k *copied, made stored, err error, number int) {
	r := &x.round
	x.unsaved[k.part] = true
	slower := func() {
		// Those that were sent before the last change say nothing about the new number.
		if number > x.slow {
			x.most, x.slow = max(1, x.most/2), x.sent
		}
	}
	isUnsent := errors.As(err, new(notSent))
	r.silent++
	switch f := outcomeOf(err); {
	case err == nil:
		r.answered, r.silent, x.item.said = r.answered+1, 0, time.Now()
		k.Copy, k.Version, k.Parts = made.etag, made.version, ""
		if state := x.s.shared(); made.version != "" {
			state.set(&state.hasVersions)
		}
		k.isUnsure = made.etag == ""
	case errors.Is(err, queue.ErrExists), f == isMissing:
		r.answered, r.silent, r.unmet[k.Name] = r.answered+1, 0, true
		if errors.Is(err, queue.ErrExists) {
			k.Parts, x.item.said = "", time.Now() // see copyInParts
			k.isUnsure = k.isUnsure || x.toTrash
		}
		x.forget(k)
	case errors.Is(err, errStopped), errors.As(err, new(as)):
		r.fatal = cmp.Or(r.fatal, err)
		if errors.Is(err, errStopped) {
			x.forget(k)
		}
	case f == isBusy, f == isUnclear && isUnsent:
		slower()
		r.last, r.delayed[k.Name] = err, true
		k.isUnsure = k.isUnsure || x.toTrash && !isUnsent
		x.forget(k)
	case f == isUnclear:
		slower()
		if r.last = err; x.item.unclear == nil {
			x.item.unclear = map[string]unclearCopies{}
		}
		x.item.unclear[k.Name] = unclearCopies{count: x.item.unclear[k.Name].count + 1, last: time.Now()}
		k.isUnsure = true
		// It can still replace what somebody writes at the new place, or a copy in the trash with what gets the old name.
		r.isLost = r.isLost || x.s.ignores
	default:
		r.fatal = cmp.Or(r.fatal, x.whyNotCopied(from, err))
		x.forget(k)
	}
}

func (x *relocation) whyNotCopied(from stored, err error) error {
	path := x.From // see look
	if name := from.key[len(x.from):]; name != "" {
		path = below(path, x.s.shown(name))
	}
	if serviceCode(err) == "InvalidObjectState" {
		return errArchived(path, cmp.Or(from.class, "ARCHIVE"))
	}
	return fmt.Errorf("%q cannot be copied: %w", path, err)
}

// removeAll takes away every original that a list has just shown at both places.
func (x *relocation) removeAll(ctx context.Context) error {
	refused, asked := map[string]error{}, map[string]int{}
	total := wire.ObjectProgress{}
	var busy error // from the last round
	before, hasPaused := 0, false
	for {
		if err := x.lists(ctx); err != nil {
			return err
		}
		if err := x.askForCopies(ctx, x.isAtOldPlace); err != nil {
			return err
		}
		again := slices.DeleteFunc(slices.Collect(maps.Keys(asked)), func(name string) bool { return !x.isAtOldPlace(name) })
		if err := x.askAbout(ctx, x.src, x.from, x.fromTrash, again); err != nil {
			return err
		}
		x.names = slices.DeleteFunc(x.names, func(name string) bool { return !x.isAtOldPlace(name) })
		if len(x.names) == 0 {
			return x.endRemoving(ctx)
		}
		if err := x.prove(ctx, func(name string) bool { return refused[name] == nil }); err != nil {
			return err
		}
		var ready []string
		times := 0 // how often the service has said that it has deleted one of them
		for _, name := range x.names {
			if refused[name] == nil && x.isTwin(name) && checkKey(name, "", "") == nil {
				ready, times = append(ready, name), max(times, asked[name])
			}
		}
		if len(ready) == 0 {
			return x.sayWhatStays(ctx, refused)
		}
		if busy != nil && len(ready) >= before {
			return isGone(busy)
		}
		if hasPaused = times > 0 && !hasPaused; hasPaused {
			if err := x.pause(ctx, times); err != nil {
				return err
			}
			continue
		}
		busy, before = nil, len(ready)
		if err := x.ready(ctx); err != nil {
			return err
		}
		all, left := int64(0), int64(0)
		for _, c := range x.dst {
			all += c.size
		}
		for _, name := range ready {
			left += x.src[name].size
		}
		total.Done, total.BytesDone = max(total.Done, int64(len(x.dst)-len(ready))), max(total.BytesDone, all-left) // also by earlier calls
		total.Total = max(total.Total, int64(len(x.dst)), total.Done+int64(len(ready)))
		total.BytesTotal = max(total.BytesTotal, all, total.BytesDone+left)
		x.tell(wire.ObjectsRemoving, total)
		for chunk := range slices.Chunk(ready, x.s.step(x.src[ready[0]])) {
			if err := x.ready(ctx); err != nil {
				return err
			}
			if x.s.isStopped() {
				return errStopped
			}
			all := make([]stored, len(chunk))
			for i, name := range chunk {
				all[i] = x.src[name] // only those in the trash have a version
			}
			why, err := x.takeAway(ctx, all)
			if err != nil && outcomeOf(err) != isBusy {
				return isGone(err)
			}
			for i, name := range chunk {
				if e := why[all[i].key]; e != nil {
					refused[name] = e
				} else if err == nil {
					if asked[name]++; asked[name] > mostChanges {
						refused[name] = errStays
					}
				}
			}
			if err != nil {
				busy = err
				continue
			}
			total.Done += int64(len(chunk) - len(why))
			for i, name := range chunk {
				if why[all[i].key] == nil {
					total.BytesDone += all[i].size
					delete(x.src, name)
				}
			}
			x.tell(wire.ObjectsRemoving, total)
		}
	}
}

// errStays is about a service that says yes to a deletion again and again, and still shows the object.
var errStays = errors.New("it does not say why")

// sayWhatStays ends the phase if nothing at the old place has a twin any more, or if the service refuses to delete the rest.
func (x *relocation) sayWhatStays(ctx context.Context, refused map[string]error) error {
	if len(refused) > 0 {
		first, where, more := slices.Min(slices.Collect(maps.Keys(refused))), "", ""
		if x.fromTrash {
			where = " in the trash"
		}
		if only := slices.DeleteFunc(slices.Clone(x.names), func(name string) bool { return refused[name] != nil }); len(only) > 0 {
			more = fmt.Sprintf("; %s only there, because somebody has added or changed something meanwhile, and the first one is %q", some(len(only), " is", " are"), x.at(only[0]))
		}
		return wire.Errorf(wire.CodeRemoteDenied, "all of %q is %s, but %s still at the old place%s too, because the service refuses to delete %s: %s%s; try again when this key may delete there",
			x.path, x.newPlace(), some(len(refused), " is", " are"), where, oneOr(len(refused), "it", "them"), x.files.plain(refused[first]), more)
	}
	if len(x.dst) == 0 {
		return wire.Errorf(wire.CodeChanged, "the copies of %q are not %s any more, so nothing else was removed from the old place; try again to copy it anew", x.path, x.newPlace())
	}
	if x.fromTrash { // the entry in the trash has to stay, or no list would have the rest
		return wire.Errorf(wire.CodeChanged, "%q is back, but %s still in the trash too, because somebody has added or changed something meanwhile; put it back once more to get that under another name; the first one is %q",
			x.path, some(len(x.names), " is", " are"), x.at(x.names[0]))
	}
	x.on.Warn(stillThere(x.path, x.done(), len(x.names), x.at(x.names[0])))
	return x.endRemoving(ctx)
}

// stillThere is the warning about files that nobody has asked to move or delete.
func stillThere(path, done string, left int, first string) string {
	return fmt.Sprintf("%q was %s, but %s still at the old place, because somebody has added or changed something meanwhile. The first one is %q.",
		path, done, some(left, " is", " are"), first)
}

// endRemoving says what a deletion has not reached.
func (x *relocation) endRemoving(ctx context.Context) error {
	if !x.toTrash {
		return nil
	}
	if hasVersions, err := x.keptVersions(ctx); err == nil && hasVersions {
		x.on.Warn(fmt.Sprintf("This bucket has kept versions before, so older ones of %q can still be there under the old name. filebridge does not delete those.", x.path))
	}
	return nil
}

func (x *relocation) newPlace() string {
	if x.toTrash {
		return "in the trash"
	}
	return fmt.Sprintf("at %q", x.To)
}

// undo takes the copies away again: at a visible place only those that the service has said to be ours and whose original it
// has just shown, and in the trash all that were perhaps sent, because nobody else knows the place.
func (x *relocation) undo(ctx context.Context) error {
	refused, asked := map[string]error{}, map[string]stored{}
	came := map[string]int{} // how many copies of an object were there to take away
	var busy error           // from the last round
	before, pauses, hasPaused := 0, 0, false
	// isStill reports whether the service shows something that it has said to be gone. In the trash nobody else has the name, so that
	// can also be another copy of ours, whose answer was lost. Then isNext: it was below the one that has gone, or has come since then.
	isStill := func(name string) bool {
		c, isThere := x.dst[name]
		return isThere && refused[name] == nil && (x.toTrash || isTag(c.etag, asked[name].etag))
	}
	isNext := func(name string) bool {
		c, last := x.dst[name], asked[name]
		return x.toTrash && isStill(name) && (hasPaused || c.version != last.version || !isTag(c.etag, last.etag))
	}
	for {
		if err := x.lists(ctx); err != nil {
			return err
		}
		if err := x.askForCopies(ctx, func(name string) bool { return asked[name].key == "" }); err != nil {
			return err
		}
		again := slices.DeleteFunc(slices.Collect(maps.Keys(asked)), func(name string) bool { return !isStill(name) })
		if err := x.askAbout(ctx, x.dst, x.to, x.toTrash, again); err != nil {
			return err
		}
		var ready []string
		for name, c := range x.dst {
			o, k := x.src[name], x.records[name]
			if k == nil || asked[name].key != "" && !isNext(name) || x.stays(name) {
				continue
			}
			if x.toTrash || isTag(k.Copy, c.etag) && o.key != "" && (isTag(k.ETag, o.etag) || isTag(o.etag, c.etag)) {
				ready = append(ready, name)
			}
		}
		if len(ready) == 0 && pauses < mostChanges && slices.ContainsFunc(again, isStill) {
			pauses++
			if err := x.pause(ctx, pauses); err != nil {
				return err
			}
			hasPaused = true
			continue
		}
		if len(ready) == 0 {
			break
		}
		hasPaused = false
		if busy != nil && len(ready) >= before {
			return isGone(busy)
		}
		busy, before = nil, len(ready)
		slices.Sort(ready)
		if err := x.ready(ctx); err != nil {
			return err
		}
		total := int64(len(asked) + len(ready))
		x.tell(wire.ObjectsUndoing, wire.ObjectProgress{Total: total, Done: int64(len(asked))})
		for chunk := range slices.Chunk(ready, x.s.step(x.ourCopy(ready[0]))) {
			if err := x.ready(ctx); err != nil {
				return err
			}
			if x.s.isStopped() {
				return errStopped
			}
			chunk = slices.DeleteFunc(slices.Clone(chunk), x.stays)
			all := make([]stored, len(chunk))
			for i, name := range chunk {
				all[i] = x.ourCopy(name)
			}
			why, err := x.takeAway(ctx, all)
			if outcomeOf(err) == isBusy {
				busy = err
				continue
			}
			if err != nil {
				return isGone(err)
			}
			for _, name := range chunk {
				asked[name] = x.dst[name]
				came[name]++
				if e := why[x.to+name]; e != nil {
					refused[name] = e
				}
			}
			x.tell(wire.ObjectsUndoing, wire.ObjectProgress{Total: total, Done: int64(len(asked))})
		}
	}
	if err := x.endParts(ctx); err != nil {
		return err
	}
	var left []string
	for name := range x.dst {
		if x.records[name] == nil || refused[name] != nil {
			continue
		}
		if x.toTrash {
			refused[name] = errStays
		} else {
			left = append(left, name)
		}
	}
	of, all, originals := fmt.Sprintf("of %q", x.path), " Everything is still at its old place.", "; the originals are all there"
	if x.fromTrash { // the thing has the name of the place
		of, all = "of what is in the trash", " Everything is still in the trash."
	}
	for name := range x.records {
		if !x.isAtOldPlace(name) { // somebody has deleted it meanwhile
			all, originals = "", ""
		}
	}
	if len(left) > 0 {
		slices.Sort(left)
		first := x.To
		if left[0] != "" {
			first = below(x.To, x.s.shown(left[0]))
		}
		x.on.Warn(fmt.Sprintf("%q still has %s %s or belong to somebody else, so filebridge has left %s there. The first one is %q.",
			x.To, some(len(left), " that can be a copy", " that can be copies"), of, oneOr(len(left), "it", "them"), first))
	}
	late := 0
	for name, copies := range x.item.unclear {
		if k := x.records[name]; k != nil && k.Copy != "" {
			copies.count++ // one had an answer
		}
		if time.Since(copies.last) < onItsWayFor && x.dst[name].key == "" && copies.count > came[name] {
			late++
		}
	}
	if late > 0 {
		x.on.Warn(fmt.Sprintf("%q can still get %s %s in the next minutes, because the service has not answered.%s",
			x.To, oneOr(late, "a copy", queue.Grouped(int64(late))+" copies"), of, all))
	}
	if len(refused) > 0 {
		names := slices.Sorted(maps.Keys(refused))
		if only := slices.DeleteFunc(slices.Clone(names), x.isAtOldPlace); len(only) > 0 {
			originals = fmt.Sprintf("; %s only there, because somebody has deleted the original meanwhile, and the first one is %q", some(len(only), " is", " are"), x.at(only[0]))
		}
		return wire.Errorf(wire.CodeRemoteDenied, "%s %s %s still %s, because the service refuses to delete %s: %s%s",
			queue.Grouped(int64(len(refused)))+oneOr(len(refused), " copy", " copies"), of, oneOr(len(refused), "is", "are"), x.newPlace(), oneOr(len(refused), "it", "them"), x.files.plain(refused[names[0]]), originals)
	}
	return nil
}

// endParts takes away the parts of copies that have not come to their end. They cost money, and no list shows them. If the
// service refuses that, the next call of save or the end of this one says so.
func (x *relocation) endParts(ctx context.Context) error {
	for _, k := range x.records {
		if k.Parts == "" {
			continue
		}
		if x.s.isStopped() {
			return errStopped
		}
		if err := x.s.abort(ctx, x.to+k.Name, k.Parts); isNoAnswer(err) {
			return isGone(err)
		}
		k.Parts = ""
	}
	return nil
}

// isFolderMark reports whether an object is only the marker of a folder. MinIO keeps no versions of these. If nobody knows how large it
// is, it can have content, unless its ETag is that of nothing.
func isFolderMark(o queue.Object) bool {
	return strings.HasSuffix(o.Name, "/") && o.Size == 0 && (!o.Unsized || isTag(o.ETag, ofNothing))
}

// ofNothing is the MD5 of no content, which is the ETag of most empty objects.
const ofNothing = "d41d8cd98f00b204e9800998ecf8427e"
