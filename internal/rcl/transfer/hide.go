package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file deletes things in a bucket that keeps versions, and brings them back. A deletion sets a marker on each object,
// and the way back takes it away. See docs/design/objects.md, "By versions". What is hidden is always the version right
// below a marker, and only a list of the versions says whether it is.

// versioned is what this way needs of a bucket. Tests can put something in front of it.
type versioned interface {
	list(ctx context.Context, prefix string, most int, each func(stored) error) error
	measure(ctx context.Context, all []stored) error
	about(ctx context.Context, key, version string) (stored, error)
	versions(ctx context.Context, prefix string, each func(all []stored) error) error
	versionsAfter(ctx context.Context, prefix, after string, each func(all []stored) error) error
	copy(ctx context.Context, from stored, to string, saved func(parts string) error) (stored, error)
	remove(ctx context.Context, all []stored) (markers map[string]string, refused map[string]error, err error)
	removeTouched(ctx context.Context, all []stored) (markers map[string]string, refused map[string]error, touched map[string]bool, err error)
	isSame(ctx context.Context, one, other stored) (bool, error)
	keepsVersions(ctx context.Context) (bool, error)
	putFolder(ctx context.Context, key string) error
	lockedUntil(ctx context.Context, v stored) (time.Time, error)
	shown(key string) string
	written(name string) string
	step(first stored) int
	hidesOthers() bool
}

var _ versioned = (*bucket)(nil)

// hidesOthers reports whether a deletion can hide something else than what its ETag names. As long as nobody has tried that
// out here, or in the way in which objects go here by now, it can.
func (s *bucket) hidesOthers() bool {
	state := s.shared()
	return s.ignores || state.ignoresSome() || !state.get(&state.isTried)
}

// hideRounds is how often one call looks and sends again what was not done.
const hideRounds = 5

// hide is Relocate for WayVersions, in both directions, after the try-out. key and path are those of the thing.
func (t *Files) hide(ctx context.Context, s *bucket, key, path string, r queue.Relocation, on queue.Relocating) error {
	if r.To == "" && !r.Begun && s.noWayBack {
		return refuseForGood(wire.CodeRemoteDenied, "the bucket keeps old versions, but this key may not bring them back (s3:DeleteObjectVersion); without that nobody could put anything back, so nothing was deleted")
	}
	return t.hideIn(ctx, s, key, path, r, on)
}

func (t *Files) hideIn(ctx context.Context, s versioned, key, path string, r queue.Relocation, on queue.Relocating) error {
	if r.Phase != queue.PhaseRemove || (r.From == "") == (r.To == "") {
		return wire.Errorf(wire.CodeInternal, "a deletion by versions cannot have the phase %q from %q to %q", r.Phase, r.From, r.To)
	}
	item, leave, err := t.take(ctx, r.ID)
	if err != nil {
		return err
	}
	defer leave()
	h := &hiding{files: t, s: s, r: r, on: on, item: item, key: key, path: path, at: map[string]*hidden{}, folders: map[string]*hidden{}, over: newCover(key, path), changed: map[int]bool{}, refused: map[string]error{}, told: wire.ObjectProgress{Phase: wire.ObjectsCounting}}
	if r.Begun { // what the calls before have done is known only after a list, and until then it must not look like nothing
		h.told.Phase = wire.ObjectsChecking
	}
	if r.To != "" {
		err = h.back(ctx)
	} else {
		err = h.away(ctx)
	}
	h.remember(err != nil && h.r.Begun && !errors.As(err, new(refusal)))
	return err
}

// remember keeps what this engine knows about the requests of a deletion or a way back for the next call, if that has something to
// go on with: whether it has sent all of them itself, and which ones had no answer.
func (h *hiding) remember(goesOn bool) {
	h.files.mu.Lock()
	defer h.files.mu.Unlock()
	h.item.isRelocating = goesOn
}

// hiding is one call of hide.
type hiding struct {
	files *Files
	s     versioned
	r     queue.Relocation
	on    queue.Relocating
	item  *item
	key   string // of the chosen thing, without the slash of a folder
	path  string // the same as the user knows it, for the texts

	kind    wire.EntryKind
	all     []*hidden          // in the order of the parts
	at      map[string]*hidden // by the name
	folders map[string]*hidden // files that come back, by the name of a folder that the user sees with theirs; only if that is another one
	over    *cover
	bytes   int64
	changed map[int]bool // the parts that have to be written down
	told    wire.ObjectProgress
	// done and bytesDone are what is done, as the last list and the answers since then have said it. See tell.
	done, bytesDone int64
	// refused has the reason for each name that the service does not touch. Nobody asks for it again in this call.
	refused map[string]error
	// keeps says that the bucket keeps versions, as the way back has last heard. See replaces.
	keeps bool

	mu      sync.Mutex
	numbers map[string]int // the last one that nextNumber has given for a name
}

// hidden is one object of a hiding.
type hidden struct {
	queue.Object
	number int // in all
	state  hiddenState
	// isAsked says that this call has perhaps hidden it, and wasLost that a list was without its version before. wasOnTop says that
	// one has still shown it after the last request, and wasGone that the service has called it deleted, without naming the marker.
	isAsked  bool
	wasLost  bool
	wasOnTop bool
	wasGone  bool
	isLater  bool // a later deletion hides what is newer

	// For the way back: the markers to take away, or if that does not show it, the version to copy and what has its old
	// name, or is above it there. isCopied says that this call has made that copy, and newName that it is beside the old name.
	// isTried says that this call or the last one has perhaps made one there. isSeen says that it was there to see again in a
	// list of this call. For canGo see canHide. instead is what comes back in the place of its version, see behind, and isOther
	// says that its version is gone and had another content.
	markers  []stored
	from     stored
	top      stored
	isCopied bool
	newName  string
	isTried  bool
	isSeen   bool
	canGo    bool
	instead  stored
	isOther  bool
	missing  string // the version that a copy has not found
	// folder is the key of a folder that the user sees with the name of this file, or "" if that is the key of the file, see
	// queue.Relocating.FolderOf. isTaken says that a folder has its name, for the user or at the server, and isTwin that it is so for the
	// user. hadFolder says that the deletion has found both, so they belong together.
	folder                     string
	isTaken, isTwin, hadFolder bool
}

type hiddenState int

const (
	stateUnseen hiddenState = iota // the last list has not shown its key
	stateTodo                      // something is left to do
	stateDone                      // a marker hides it, or for the way back, it is there again
	stateNewer                     // something newer is there, which nobody has asked to delete
	stateLost                      // its version is gone for good
	stateEnded                     // the same, and perhaps by a request of this call
)

// isOpen is in Object.Parts from right before a request to hide an object until a list has shown what has become of it, or an
// answer has said that nothing has. As long as it is there, a marker that nobody knows can be ours. Otherwise that belongs to a
// later deletion.
const isOpen = "open"

// forget is for what the deletion has not hidden, so that its entry never has what a later one hides.
func (o *hidden) forget() { o.Version, o.Marker, o.Parts = "", "", "" }

// isNothing reports whether the deletion has hidden nothing of an object that anybody could bring back.
func isNothing(o queue.Object) bool { return o.Version == "" && o.Marker == "" }

// find returns where the version of an object is in the list of its key, and where the marker right above it is, or -1.
func find(o queue.Object, all []stored) (own, marker int) {
	own = slices.IndexFunc(all, func(v stored) bool {
		return !v.isMarker && v.version == o.Version && o.Version != "" && (o.Version != noVersion || v.etag == o.ETag)
	})
	if own > 0 && all[own-1].isMarker {
		return own, own - 1
	}
	return own, -1
}

// behind is find for what is in the trash: what the marker of the deletion hides. That can be a version which somebody has
// written in the last moment, if the deletion was given up before it saw that. Then ours is further down, or gone by now. If a
// list has shown ours behind the marker, and ours is gone, what is below the marker is older, and nobody has deleted that.
func behind(o queue.Object, all []stored, hidesOthers bool) (own, marker int) {
	n := slices.IndexFunc(all, func(v stored) bool { return v.isMarker && v.version == o.Marker })
	own, marker = find(o, all)
	switch {
	case n < 0 || o.Marker == noVersion: // that could be the marker of somebody else by now
		return own, marker
	case n+1 < len(all) && !all[n+1].isMarker && (own > n || o.Version == "" || own < 0 && canHaveHidden(o, all[n+1], hidesOthers)):
		return n + 1, n
	case own > n: // the marker of somebody else is between them
		return own, n
	}
	return -1, n
}

// canHaveHidden reports whether a request of the deletion can have hidden another version than the one that it was about, and no
// list has shown yet what became of it. Where the server looks at the ETag, that can only be the same content. See hidesOthers.
func canHaveHidden(o queue.Object, other stored, hidesOthers bool) bool {
	return o.Parts == isOpen && (hidesOthers || isTag(other.etag, o.ETag))
}

// hidesNewer reports whether a marker is on top that no answer has named, and right below it something newer than what the
// deletion was about, and a request of the deletion can have done that. Then it would be in no list. If ours is gone, nothing
// says that this marker is younger than the deletion, and another entry can have it.
func hidesNewer(o queue.Object, own, marker int, all []stored, hidesOthers bool) bool {
	return o.Marker == "" && own > 0 && marker < 0 && all[0].isMarker && canHaveHidden(o, all[firstVersion(all)], hidesOthers)
}

// firstVersion returns where the newest version is that is no marker, or -1.
func firstVersion(all []stored) int {
	return slices.IndexFunc(all, func(v stored) bool { return !v.isMarker })
}

// cover finds a file that has the name of a folder. MinIO shows nothing below one in its lists, also no versions and markers,
// although all of it is still there. So what is missing there is not gone.
type cover struct {
	key, path string          // of the thing, without a slash at the end; path is for the texts
	folders   map[string]bool // in the thing, by what comes after its key
	files     map[string]bool // those of them that are files in the last list
	isAny     bool            // whether the last list has shown anything of the thing
	showsBoth bool            // a list has shown something below a file, so this server hides nothing
}

func newCover(key, path string) *cover {
	return &cover{key: key, path: path, folders: map[string]bool{}}
}

// has gets the name of each object of the thing.
func (c *cover) has(name string) {
	for dir := folderOf(name); dir != "" && !c.folders[dir]; dir = folderOf(dir) {
		c.folders[dir] = true
	}
}

// begins comes before a list, and shows gets each name in it.
func (c *cover) begins() { c.files, c.isAny = map[string]bool{}, false }

func (c *cover) shows(name string) {
	c.isAny = true
	for dir := folderOf(name); dir != "" && len(c.files) > 0; dir = folderOf(dir) {
		c.showsBoth = c.showsBoth || c.files[dir]
	}
	if c.folders[name] && !strings.HasSuffix(name, "/") {
		c.files[name] = true
	}
}

// find returns a covered error if such a file can be the reason why the last list was without something of the thing. That
// list does not show the name of the thing itself and of the folders above it, so the service is asked about these. And some
// answers only look like a list without versions, for example those of a gateway that does not know the question. So if nothing
// of the thing is in it, a question about missing, which is one of its versions, has to say the same.
func (c *cover) find(ctx context.Context, s versioned, kind wire.EntryKind, missing stored) error {
	switch {
	case c.showsBoth:
		return nil
	case len(c.files) > 0:
		return errCovered(c.path + s.shown(slices.Min(slices.Collect(maps.Keys(c.files)))))
	case c.isAny:
		return nil
	}
	key, path := c.key, c.path
	if kind == wire.File {
		key, path = folderOf(key), folderOf(path)
	}
	for ; key != ""; key, path = folderOf(key), folderOf(path) {
		isFile := false
		err := s.versions(ctx, key, func(all []stored) error {
			isFile = all[0].key == key
			return errEnough // it would be the first one
		})
		if err != nil && !errors.Is(err, errEnough) {
			return err
		}
		if isFile {
			return errCovered(cmp.Or(path, s.shown(key))) // it can be above the root of the connection
		}
	}
	if missing.version == "" {
		return nil
	}
	switch now, err := s.about(ctx, missing.key, missing.version); {
	case isNoAnswer(err):
		return err
	case err == nil && isTag(now.etag, missing.etag):
		return wire.Errorf(wire.CodeRemoteError, "the service still has old versions of %q and does not list them, so nobody can see what has become of it; nothing is lost", c.path)
	}
	return nil
}

// covered is the error of cover.find about such a file.
type covered struct{ error }

func errCovered(path string) error {
	return covered{fmt.Errorf("there is a file with the name of the folder %q, perhaps a deleted one, and some servers do not show what is in such a folder; give that file another name or delete it for good, and try again", path)}
}

// away hides everything.
func (h *hiding) away(ctx context.Context) error {
	hasLooked := !h.r.Begun
	if !h.r.Begun {
		if err := h.look(ctx); err != nil {
			return err
		}
		h.r.Begun, h.item.isKnown = true, true
	} else if err := h.load(); err != nil {
		return err
	} else if err := h.waits(ctx); err != nil {
		return err
	}
	ends := "" // why nothing else is hidden
	for round, last := 0, len(h.all)+1; ; round++ {
		left, first, err := 0, "", error(nil)
		if !hasLooked {
			if left, first, err = h.classify(ctx, h.isAway); err != nil {
				return err
			}
		}
		hasLooked = false
		ready := h.ready()
		for _, o := range h.all {
			if !o.isAsked || o.Marker != "" && o.Marker != noVersion {
				continue
			}
			if o.Marker == noVersion {
				ends = h.stopped()
			}
			if o.state == stateLost && (o.Marker == "" || o.Version == noVersion) { // such a marker only replaces such a version
				o.state = stateEnded
			}
		}
		if gone, first := h.count(stateEnded); gone > 0 {
			why := "or another program has deleted something for good at the same moment, so " + some(gone, " is", " are") + " gone"
			if ends != "" { // a marker without an id says it
				why = "so " + some(gone, " was", " were") + " deleted for good"
			}
			ends = fmt.Sprintf("the bucket has stopped to keep versions just now, %s; nothing else of %q was deleted after that; the first one is %q", why, h.path, h.shown(first))
		}
		if len(ready) == 0 || ends != "" {
			h.tellEnd(ctx)
			return h.isGone(left, first, ends)
		}
		if len(ready) < last {
			round, last = 0, len(ready)
		}
		if round == hideRounds {
			return wire.Errorf(wire.CodeRemoteError, "the service says again and again that it has deleted %q, and still has it", h.shown(ready[0].Name))
		}
		if ends, err = h.send(ctx, ready); err != nil {
			return err
		}
	}
}

// ready returns the objects that something is left to do about, and that the service has not refused in this call.
func (h *hiding) ready() []*hidden {
	ready := []*hidden{}
	for _, o := range h.all {
		if o.state == stateTodo && h.refused[o.Name] == nil {
			ready = append(ready, o)
		}
	}
	return ready
}

// send hides objects, up to 1,000 with one request. ends says why it has not gone on to the last one, if that is because the
// bucket does not keep versions any more.
func (h *hiding) send(ctx context.Context, ready []*hidden) (ends string, err error) {
	var busy error
	isAny := false      // whether anything was hidden, or is gone
	isReplaced := false // whether a marker has no id of its own, so that the bucket does not keep versions any more
	left := len(ready)
	for now := range slices.Chunk(ready, h.s.step(stored{})) {
		left -= len(now)
		if err := h.halted(ctx); err != nil {
			return "", err
		}
		switch keeps, err := h.s.keepsVersions(ctx); {
		case err != nil:
			return "", err
		case !keeps:
			return h.stopped(), nil
		}
		if err := h.halted(ctx); err != nil {
			return "", err
		}
		list, before := []stored{}, []queue.Object{} // what is known from earlier requests
		for _, o := range now {
			before = append(before, o.Object)
			o.Marker, o.Parts, o.wasOnTop, h.changed[o.number/manyKeys] = "", isOpen, false, true
			list = append(list, stored{key: h.key + o.Name, etag: o.ETag, size: o.Size})
		}
		if err := h.save(); err != nil {
			return "", err
		}
		markers, refused, touched, sent := h.remove(ctx, list)
		isLost := isOnItsWay(sent)
		if isLost {
			h.files.isLost(h.item)
			// If this was the last attempt, the way back or an erase is next, and they have other ids.
			if at, leave, err := h.files.take(context.WithoutCancel(ctx), idOfDeletion(h.r.Connection, h.path)); err == nil {
				h.files.isLost(at)
				leave()
			}
		}
		isAway := isLost || rcl.WasNotSent(sent) // so nobody would answer the next one either
		isUnclear := false                       // whether one of them can have gone, and no answer names its marker
		isKept := false                          // whether a marker has an id of its own
		for i, o := range now {
			why, id := refused[list[i].key], markers[list[i].key]
			switch {
			case id != "":
				h.markDone(o)
				o.Marker, isAny = id, true
				isKept, isReplaced = isKept || id != noVersion, isReplaced || id == noVersion
			case why != nil:
				o.Object, h.refused[o.Name] = before[i], why
			case !touched[list[i].key]:
				o.Object = before[i]
			default:
				o.wasGone = o.wasGone || sent == nil
			}
			o.isAsked = o.Parts == isOpen
			isUnclear = isUnclear || o.isUnclear()
			h.changed[o.number/manyKeys] = true
		}
		for _, o := range now { // if the bucket keeps versions, what has no marker and is gone was deleted by somebody else
			o.isAsked = o.isAsked && (o.Marker != "" || !isKept)
		}
		if err := h.save(); err != nil {
			return "", err
		}
		h.tell(ctx)
		switch {
		case isAway:
			return "", isGone(sent)
		case sent != nil:
			busy = sent
		default:
			isAny = true
		}
		if isReplaced { // the whole list says what that has done
			return "", nil
		}
		if left == 0 || !isUnclear || sent != nil && isKept { // after the last one, the whole list comes anyway
			continue
		}
		// Before anything else goes, a list says what has become of these.
		isKept, hasGone, err := h.hasKept(ctx, now, sent != nil)
		if err != nil {
			return "", err
		}
		if isAny = isAny || hasGone; !isKept {
			break
		}
	}
	if isAny {
		return "", nil
	}
	return "", busy
}

// isUnclear reports whether an object can have gone, and no answer names its marker. For that of a folder it does no harm.
func (o *hidden) isUnclear() bool {
	return o.Parts == isOpen && o.Marker == "" && !isFolderMark(o.Object)
}

// hasKept reports whether a list shows the unclear objects of the last request behind a marker, or behind something newer, so that
// the bucket still keeps versions. If one is missing there, or still on top because the list is late, only the whole list can say
// what that means. But if the answer hadError, that can be about the ones on top, and the others have to do. hasGone says that not
// all of them are still on top. After each request the whole list would take far too long, so this one has only the names from the
// first of these objects to the last one.
func (h *hiding) hasKept(ctx context.Context, asked []*hidden, hadError bool) (isKept, hasGone bool, err error) {
	open := map[string]*hidden{} // those that the list has not shown so far
	for _, o := range asked {
		if o.isUnclear() {
			open[o.Name] = o
		}
	}
	after, last := "", asked[len(asked)-1].number
	if n := asked[0].number; n > 0 {
		after = h.key + h.all[n-1].Name
	}
	isBehind := false // whether it has shown one behind something
	err = h.read(ctx, h.kind, after, func(all []stored) error {
		name := all[0].key[len(h.key):]
		if o := open[name]; o != nil {
			switch own, _ := find(o.Object, all); {
			case own < 0, own == 0 && !hadError:
				return errEnough
			case own > 0:
				isBehind = true
				if h.note(o, all, h.isAway); o.state == stateDone {
					h.markDone(o)
				}
				if o.Marker == noVersion { // the bucket has stopped to keep them
					return errEnough
				}
			}
			delete(open, name)
		}
		if o := h.at[name]; len(open) == 0 || o != nil && o.number > last {
			return errEnough
		}
		return nil
	})
	if err != nil && !isUnknown(err) { // a server that does not know such a list gets a question for the whole one
		return false, false, h.mayList(err)
	}
	h.tell(ctx)
	return isBehind && len(open) == 0, isBehind || len(open) > 0, h.save()
}

// remove is removeTouched, but refused has no errors about the sign-in. They say nothing about an object, so they are in err.
func (h *hiding) remove(ctx context.Context, all []stored) (markers map[string]string, refused map[string]error, touched map[string]bool, err error) {
	markers, refused, touched, err = h.s.removeTouched(ctx, all)
	again := slices.DeleteFunc(slices.Clone(all), func(o stored) bool { return !errors.As(refused[o.key], new(notSent)) })
	if len(again) > 0 && (err == nil || outcomeOf(err) == isBusy) {
		// The answer to the look before a deletion has no text for that, and the one to this question has. If the sign-in works by
		// now, each one gets a second try.
		for _, o := range again {
			delete(refused, o.key)
		}
		keeps, why := h.s.keepsVersions(ctx)
		if isOnItsWay(why) { // that is only the question
			why = noTime{why}
		}
		if err = cmp.Or(why, err); keeps && why == nil {
			moreMarkers, moreRefused, moreTouched, last := h.s.removeTouched(ctx, again)
			maps.Copy(markers, moreMarkers)
			maps.Copy(refused, moreRefused)
			maps.Copy(touched, moreTouched)
			err = cmp.Or(last, err)
		}
	}
	return markers, refused, touched, cmp.Or(err, withoutSignIn(refused))
}

// withoutSignIn takes the errors about the sign-in away and returns one of them, if there are any.
func withoutSignIn(refused map[string]error) error {
	err := signInOf(refused)
	maps.DeleteFunc(refused, func(_ string, why error) bool { return isAboutSignIn(why) })
	return err
}

func (h *hiding) stopped() string {
	return fmt.Sprintf("the bucket does not keep versions any more, so nothing else of %q was deleted; try again", h.path)
}

// count returns how many objects have one of these states, and the name of the first one.
func (h *hiding) count(state hiddenState) (n int, first string) {
	for _, o := range h.all {
		if o.state == state {
			if n++; n == 1 {
				first = o.Name
			}
		}
	}
	return n, first
}

// isGone ends a deletion. left objects can be seen at the old place.
func (h *hiding) isGone(left int, first string, ends string) error {
	hides, _ := h.count(stateDone)
	gone, firstGone := h.count(stateLost)
	stays, firstThere := h.count(stateTodo)
	_, firstNew := h.count(stateNewer)
	if ends != "" || stays > 0 || hides == 0 {
		// The entry has only what is hidden. Otherwise it would also take what a later deletion hides for its own. For the
		// marker of a folder that does no harm, because the way back can always make it again. If nothing at all is hidden,
		// what is gone for good must not look as if it were in the trash either.
		for _, o := range h.all {
			if (o.state == stateTodo || hides == 0 && (o.state == stateLost || o.state == stateEnded)) && !isFolderMark(o.Object) {
				o.forget()
				h.changed[o.number/manyKeys] = true
			}
		}
		if err := h.save(); err != nil {
			return err
		}
	}
	// If nothing at all is hidden, the entry in the trash has nothing in it.
	end := func(code wire.Code, format string, args ...any) error {
		if hides == 0 {
			return refuseForGood(code, format, args...)
		}
		return wire.Errorf(code, format, args...)
	}
	if gone > 0 && (hides > 0 || stays > 0 || ends != "") { // no error names these
		h.on.Warn(h.goneText(gone, firstGone) + ".")
	}
	if left > 0 && hides > 0 {
		h.on.Warn(stillThere(h.path, "deleted", left, h.shown(first)))
	}
	switch {
	case ends != "":
		return end(wire.CodeChanged, "%s", ends)
	case stays > 0 && hides == 0:
		return end(wire.CodeRemoteDenied, "the service refuses to delete %q, so nothing was deleted: %s", h.shown(firstThere), h.files.plain(h.refused[firstThere]))
	case stays > 0:
		return end(wire.CodeRemoteDenied, "the service refuses to delete %s of %q, and the rest is in the trash; the first one is %q: %s",
			some(stays, "", ""), h.path, h.shown(firstThere), h.files.plain(h.refused[firstThere]))
	case hides == 0 && gone > 0:
		return end(wire.CodeChanged, "%s", h.goneText(gone, firstGone))
	case hides == 0 && h.at[firstNew].isLater:
		return end(wire.CodeChanged, "%q was deleted in another way meanwhile, so nothing was left to delete here", h.shown(firstNew))
	case hides == 0:
		return end(wire.CodeChanged, "%q was changed meanwhile, so it was not deleted", h.shown(firstNew))
	}
	return nil
}

func (h *hiding) goneText(gone int, first string) string {
	who := "its rules or another program have"
	if h.r.To != "" {
		who = "its rules, another program or an earlier try to empty the trash have"
	}
	if gone == 1 {
		return fmt.Sprintf("%q is not in the bucket any more: %s deleted it for good", h.shown(first), who)
	}
	return fmt.Sprintf("%s of %q are not in the bucket any more: %s deleted them for good; the first one is %q", some(gone, "", ""), h.path, who, h.shown(first))
}

// isAway finds out whether an object is hidden, and by what. It is asked about every object of the thing after each list.
func (h *hiding) isAway(o *hidden, all []stored) {
	own, marker := find(o.Object, all)
	ours := slices.IndexFunc(all[:max(own, 0)], func(v stored) bool { return v.isMarker && v.version == o.Marker })
	newer, _ := behind(o.Object, all, h.s.hidesOthers()) // what our request has hidden, if that is something newer
	if hidesNewer(o.Object, own, marker, all, h.s.hidesOthers()) {
		newer = firstVersion(all)
	}
	// Another deletion has hidden it, and perhaps another entry has it.
	isLater := marker >= 0 && ours < 0 && o.Parts != isOpen
	defer func() {
		// Another list can still have what is lost, or our marker above what is on top.
		if isLate := o.state == stateTodo && (o.wasGone || !o.wasOnTop); o.state != stateLost && !isLate {
			o.Parts = "" // nothing of ours can arrive any more, see waits
		}
	}()
	switch {
	case isNothing(o.Object) && !isFolderMark(o.Object):
		// Something newer was there, or the service has refused to hide it. In the second case it is still the same.
		if o.state = stateNewer; len(all) > 0 && !all[0].isMarker && all[0].etag == o.ETag {
			o.state, o.Version = stateTodo, all[0].version
		}
	case newer > 0 && newer != own:
		// Somebody has written it anew right before the request. That is what the trash has, or it would be in no list.
		o.Object = queue.Object{Name: o.Name, Size: all[newer].size, Unsized: all[newer].isUnsaid, ETag: all[newer].etag, Beside: o.Beside, Version: all[newer].version, Marker: all[newer-1].version}
		o.state = stateDone
		h.on.Warn(fmt.Sprintf("%q was changed while it was deleted, and the new version is in the trash.", h.shown(o.Name)))
	case marker >= 0 && !isLater:
		// If the answer has named ours, and that is gone, somebody has taken it away, and another entry can have this one.
		if o.state = stateDone; ours >= 0 || o.Marker == "" {
			o.Marker = all[marker].version
		}
	case own == 0:
		// If an answer or a list has named our marker, that stays known: perhaps this list is late, and the next one has it.
		o.state = stateTodo
	case own > 0: // nobody has asked to delete what is on top, or a later deletion has hidden it
		o.forget()
		o.state, o.isLater = stateNewer, all[0].isMarker
	case isFolderMark(o.Object):
		// Nothing is lost, because the way back makes it again.
		o.state, o.Version, o.Marker = stateDone, "", ""
		if len(all) > 0 && !all[0].isMarker {
			o.state = stateNewer
		}
	default:
		o.state = stateLost
	}
}

// look reads what the thing is, before anything is changed.
func (h *hiding) look(ctx context.Context) error {
	var earlier wire.Versions
	var found, older []stored // what can be seen, and some of what is behind that
	count := func() error {
		err := h.s.measure(ctx, older)
		for _, v := range older {
			earlier.Bytes += v.size
		}
		if older = older[:0]; isPassing(err) { // only the user sees that number, so nothing has to wait for it
			return nil
		}
		return err
	}
	add := func(all []stored) error {
		if all[0].isMarker {
			return nil
		}
		name := all[0].key[len(h.key):]
		if err := h.check(name); err != nil {
			return err
		}
		if len(found) == mostObjects {
			return errTooMany(h.path)
		}
		found = append(found, all[0])
		for _, v := range all[1:] {
			if v.isMarker {
				break
			}
			earlier.Count++
			older = append(older, v)
		}
		if len(older) >= manyKeys {
			return count()
		}
		return nil
	}
	h.kind = h.r.Kind
	if h.kind != wire.Folder {
		if err := h.read(ctx, wire.File, "", add); err != nil {
			return h.mayList(err)
		}
	}
	isFile := len(found) > 0
	if h.kind != wire.File {
		if err := h.read(ctx, wire.Folder, "", add); err != nil {
			return h.mayList(err)
		}
	}
	if err := count(); err != nil {
		return err
	}
	if err := h.s.measure(ctx, found); err != nil {
		return err
	}
	for _, o := range found {
		name := o.key[len(h.key):]
		if strings.HasSuffix(name, "/") && !o.isMark() && o.version == noVersion {
			// Perhaps the bucket keeps no versions of such names, and then a deletion is for good. Nothing else would tell.
			return refuseForGood(wire.CodeCannotMove, "%q is a file with a slash at the end of its name, and perhaps the bucket keeps no versions of such files, so %q stays; rename or delete that file with another program first", h.shown(name), h.path)
		}
		h.add(queue.Object{Name: name, Size: o.size, Unsized: o.isUnsaid, ETag: o.etag, Version: o.version})
		h.at[name].state = stateTodo
	}
	switch {
	case len(h.all) == 0:
		return refuseForGood(wire.CodePathNotFound, "%q does not exist", h.path)
	case h.kind == "" && isFile && len(h.all) > 1:
		return errTwoKinds(h.path)
	case isFile && !found[0].fits(h.r.Size):
		return refuseForGood(wire.CodeChanged, "%q was changed since it was chosen, so it was not deleted", h.path)
	}
	if h.kind = wire.Folder; isFile {
		h.kind = wire.File
		if err := h.findFolder(ctx, h.all[0]); err != nil {
			return err
		}
		h.all[0].Beside = h.all[0].isTaken
	}
	if err := h.halted(ctx); err != nil {
		return err
	}
	for i := 0; i < len(h.all); i += manyKeys {
		h.changed[i/manyKeys] = true
	}
	if err := h.save(); err != nil {
		return err
	}
	return h.on.Counted(queue.Counted{Kind: h.kind, Objects: int64(len(h.all)), Bytes: h.bytes, Earlier: earlier.Count, EarlierBytes: earlier.Bytes})
}

// mayList names the right that is missing if nobody may list versions.
func (h *hiding) mayList(err error) error {
	switch {
	case errors.As(err, new(refusal)) || !isForbidden(err):
		return err
	case h.r.Begun:
		return wire.Errorf(wire.CodeRemoteDenied, "this key may not list the old versions any more (s3:ListBucketVersions), so nobody can see how far %q has got: %s", h.path, h.files.plain(err))
	case h.r.To != "":
		return refuseForGood(wire.CodeRemoteDenied, "the bucket does not let this key see %q any more (s3:ListBucketVersions); it stays in the trash, and nothing is lost: %s", h.path, h.files.plain(err))
	}
	return refuseForGood(wire.CodeRemoteDenied, "the bucket keeps old versions, but this key may not list them (s3:ListBucketVersions); without that nobody could put anything back, so nothing was deleted: %s", h.files.plain(err))
}

// check refuses an object for which the whole thing has to stay.
func (h *hiding) check(name string) error {
	parts := strings.Split(nameOf(h.key)+name, "/")
	for i, part := range parts {
		if queue.IsTrash(part) && i+1 < len(parts) && parts[i+1] != "" {
			// These entries would be hidden too, and nobody could put them back one by one.
			return refuseForGood(wire.CodeCannotMove, "%q holds things that were deleted before this bucket kept versions; put them back or delete them for good first", h.path)
		}
	}
	return checkKey(h.key+name, h.path+name, h.path)
}

// read calls each for the file, or for everything in the folder. For after see versionsAfter.
func (h *hiding) read(ctx context.Context, kind wire.EntryKind, after string, each func(all []stored) error) error {
	n, prefix := 0, h.key
	if kind == wire.Folder {
		prefix += "/"
	}
	err := h.s.versionsAfter(ctx, prefix, after, func(all []stored) error {
		if n++; n%manyKeys == 0 {
			h.goesOn(ctx)
		}
		if err := h.halted(ctx); err != nil {
			return err
		}
		if kind != wire.Folder && all[0].key != h.key {
			return errEnough // it would be the first one
		}
		return each(all)
	})
	if errors.Is(err, errEnough) {
		return nil
	}
	return err
}

// classify reads the versions and finds out about every object. left is how many others can be seen, and first is one.
func (h *hiding) classify(ctx context.Context, look func(o *hidden, all []stored)) (left int, first string, err error) {
	for _, o := range h.all {
		o.state = stateUnseen
		if o.Name != "" { // for a single file, show finds it out
			o.isTaken, o.isTwin = false, false
		}
	}
	h.over.begins()
	err = h.read(ctx, h.kind, "", func(all []stored) error {
		name := all[0].key[len(h.key):]
		h.over.shows(name)
		o := h.at[name]
		if o != nil {
			h.note(o, all, look)
		} else if !all[0].isMarker {
			h.above(name, func(o *hidden, isTwin bool) { o.isTaken, o.isTwin = !o.hadFolder, o.isTwin || isTwin })
		}
		if !all[0].isMarker && (o == nil || o.state != stateTodo) {
			if left++; left == 1 {
				first = name
			}
		}
		return nil
	})
	if err != nil {
		return 0, "", h.mayList(err)
	}
	isNew := false
	h.done, h.bytesDone = 0, 0
	for _, o := range h.all {
		if o.state == stateUnseen {
			h.note(o, nil, look)
		}
		if o.state == stateDone {
			h.markDone(o)
		}
		switch {
		case o.state == stateLost && !o.wasLost:
			o.wasLost, isNew = true, true
		case h.r.To == "" && o.state == stateTodo && o.Parts == isOpen && !o.wasOnTop:
			o.wasOnTop, isNew = true, true
		}
	}
	if isNew {
		// If somebody deletes the version with which a page of the list has ended, the next one can leave out the older ones of
		// that name. So one list is not enough to call something gone for good. It can also be late, so it is not enough to say that a
		// request has hidden nothing. Our marker in the next one would then look like that of a later deletion.
		return h.classify(ctx, look)
	}
	if lost, first := h.count(stateLost); lost > 0 {
		o := h.at[first]
		if err := h.over.find(ctx, h.s, h.kind, stored{key: h.key + first, etag: o.ETag, version: o.Version}); err != nil {
			return 0, "", h.mayList(h.isCovered(err))
		}
	}
	h.tell(ctx)
	return left, first, h.save()
}

// isCovered says what a covered error means here, and returns every other one as it is.
func (h *hiding) isCovered(err error) error {
	switch {
	case !errors.As(err, new(covered)):
		return err
	case h.r.To == "":
		return wire.Errorf(wire.CodeCannotMove, "nobody can see how far the deletion of %q has got, and nothing is lost: %w", h.path, err)
	case h.r.Begun:
		return wire.Errorf(wire.CodeCannotMove, "not all of %q is back, and the rest stays in the trash: %w", h.path, err)
	}
	return refuseForGood(wire.CodeCannotMove, "%q stays in the trash, and nothing is lost: %w", h.path, err)
}

// note asks about one object, and remembers whether that has changed what is known of it.
func (h *hiding) note(o *hidden, all []stored, look func(o *hidden, all []stored)) {
	before := o.Object
	look(o, all)
	if o.Object != before {
		h.bytes += o.Size - before.Size
		h.changed[o.number/manyKeys] = true
	}
}

// load reads what the deletion has written down.
func (h *hiding) load() error {
	h.kind = wire.Folder
	var names []string
	for i := 0; ; i++ {
		part, err := h.on.Known(i)
		if err != nil {
			return err
		}
		if len(part) == 0 && i == 0 {
			return wire.Errorf(wire.CodeInternal, "nobody has written down what the deletion of %q has hidden", h.path)
		}
		if len(part) == 0 {
			break
		}
		for _, o := range part {
			if o.Name == "" {
				h.kind = wire.File
			}
			if h.r.To == "" || !isNothing(o) || isFolderMark(o) { // what was not hidden cannot come back
				h.add(o)
			}
			names = append(names, o.Name)
		}
	}
	for _, name := range names { // after all of them, because in an encrypted folder a file can come after what is in the folder with its name
		h.above(name, func(o *hidden, _ bool) { o.hadFolder = true })
	}
	return nil
}

// above calls each for the files of the thing that have the name of a folder in which something is. isTwin says that they have it for the
// user, and not only at the server.
func (h *hiding) above(name string, each func(o *hidden, isTwin bool)) {
	for dir := folderOf(name); dir != ""; dir = folderOf(dir) {
		if o := h.at[dir]; o != nil && !strings.HasSuffix(dir, "/") {
			each(o, o.folder == "")
		}
		if o := h.folders[dir]; o != nil {
			each(o, true)
		}
	}
}

// findFolder asks whether a folder has the name of a single file. That of the user comes first, because people can find it.
func (h *hiding) findFolder(ctx context.Context, o *hidden) error {
	o.isTaken, o.isTwin = false, false
	for _, folder := range []string{o.folder, h.key} {
		if folder == "" || o.isTaken {
			continue
		}
		err := h.s.list(ctx, folder+"/", 1, func(stored) error {
			o.isTaken, o.isTwin = true, folder == o.folder || o.folder == ""
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// folderKey returns the key of a folder that the user sees with the name of a file, or "" if that is the key of the file.
func (h *hiding) folderKey(key string) string {
	if h.on.FolderOf == nil || strings.HasSuffix(key, "/") {
		return ""
	}
	name := nameOf(key)
	folder := h.on.FolderOf(h.s.shown(name))
	if folder == "" {
		return ""
	}
	return key[:len(key)-len(name)] + h.s.written(folder)
}

func (h *hiding) add(o queue.Object) {
	one := &hidden{Object: o, number: len(h.all), hadFolder: o.Beside}
	if h.r.To != "" || o.Name == "" { // a deletion only asks for it if it is about a single file
		one.folder = h.folderKey(h.key + o.Name)
	}
	if one.folder != "" && o.Name != "" {
		h.folders[one.folder[len(h.key):]] = one
	}
	h.all, h.at[o.Name], h.bytes = append(h.all, one), one, h.bytes+o.Size
	h.over.has(o.Name)
}

// save writes down the parts that have changed. The way back never changes one.
func (h *hiding) save() error {
	for _, i := range slices.Sorted(maps.Keys(h.changed)) {
		list := []queue.Object{}
		for _, o := range h.all[i*manyKeys : min(len(h.all), (i+1)*manyKeys)] {
			list = append(list, o.Object)
		}
		if err := h.on.Save(i, list); err != nil {
			return err
		}
		delete(h.changed, i)
	}
	return nil
}

// halted returns why nothing else may be sent.
func (h *hiding) halted(ctx context.Context) error {
	select {
	case <-h.on.Stop:
		return context.Canceled
	default:
		return context.Cause(ctx)
	}
}

// waits returns ErrAtWork as long as a request to hide something can still arrive. If somebody has put the thing back
// meanwhile, it would be hidden again, and be in no list.
func (h *hiding) waits(ctx context.Context) error {
	if h.item.isKnown && len(h.item.lost) == 0 {
		return nil
	}
	if _, err := h.s.keepsVersions(ctx); err != nil {
		return err
	}
	if h.files.canArrive(h.r.Connection, h.item) {
		return errCanArrive(whereAll(h.r))
	}
	return nil
}

// isLost notes that a request to delete something in an object store has no answer.
func (t *Files) isLost(i *item) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i.lost = map[string]time.Time{"": {}}
}

// canArrive reports whether such a request of an item can still arrive, right after the server has answered something else.
// Unless the item isKnown, that can also be one of the engine before this one.
func (t *Files) canArrive(connection string, i *item) bool {
	first := t.hear(connection, i).since
	t.mu.Lock()
	defer t.mu.Unlock()
	since := i.lost[""]
	if !i.isKnown && first.After(since) {
		since = first
	}
	if time.Since(since) < onItsWayFor {
		return true
	}
	i.isKnown, i.lost = true, nil
	return false
}

// shown is the name of an object for the user, from the chosen thing on.
func (h *hiding) shown(name string) string { return h.path + h.s.shown(name) }

// markDone notes that an object is done, and counts it: with many objects, nobody can go through all of them after each request.
func (h *hiding) markDone(o *hidden) {
	o.state = stateDone
	h.done++
	h.bytesDone += o.Size
}

// tell says how far the call is. A list can show less than the answers before it have said, because it is late, or because
// somebody has taken a marker away. The numbers of the user do not go back for that before the end, see tellEnd.
func (h *hiding) tell(ctx context.Context) {
	if h.r.Begun {
		h.told.Phase = wire.ObjectsRemoving
	}
	h.told.Done, h.told.BytesDone = max(h.told.Done, h.done), max(h.told.BytesDone, h.bytesDone)
	h.goesOn(ctx)
}

// tellEnd says what the last list has shown.
func (h *hiding) tellEnd(ctx context.Context) {
	h.told.Done, h.told.BytesDone = 0, 0
	h.tell(ctx)
}

// goesOn says in the middle of a list that the service answers. What is done is known only at its end.
func (h *hiding) goesOn(ctx context.Context) {
	rcl.Progress(ctx)
	h.told.Total, h.told.BytesTotal, h.told.BytesDone = int64(len(h.all)), h.bytes, min(h.told.BytesDone, h.bytes)
	h.on.Moved(h.told)
}

// back brings everything back. Nobody waits for a request of the way back without an answer: nothing else ever gets the id of
// a marker, and a late copy finds that its name is taken, unless the server does not look at that. See awaitCopy.
func (h *hiding) back(ctx context.Context) error {
	h.item.isKnown = h.item.isKnown || !h.r.Begun
	if err := h.load(); err != nil {
		return err
	}
	if len(h.all) == 0 {
		return refuseForGood(wire.CodePathNotFound, "%q is not in the trash, because its deletion has hidden nothing; you can take it off the list", h.path)
	}
	for _, o := range h.all {
		o.isTried = h.r.Begun
	}
	isOver := false // whether the deletion can hide nothing more
	for round, last := 0, len(h.all)+1; ; round++ {
		if _, _, err := h.classify(ctx, h.isBack); err != nil {
			return err
		}
		gone, first := h.count(stateLost)
		if !h.r.Begun {
			if gone > 0 && gone == len(h.all) {
				return refuseForGood(wire.CodePathNotFound, "%s", h.goneText(gone, first))
			}
			if err := h.on.Counted(queue.Counted{Kind: h.kind, Objects: int64(len(h.all)), Bytes: h.bytes}); err != nil {
				return err
			}
			h.r.Begun = true
		}
		h.told.Phase = wire.ObjectsRemoving
		ready := h.ready()
		if len(ready) == 0 && !isOver && slices.ContainsFunc(h.all, func(o *hidden) bool { return o.canGo }) {
			if err := h.files.awaitDeletion(ctx, h.r.Connection, h.path, "nothing is lost: all that can come back is there already"); err != nil {
				return err
			}
			isOver = true
			continue
		}
		if len(ready) == 0 {
			h.tellEnd(ctx)
			return h.isShown(gone, first)
		}
		if len(ready) < last {
			round, last = 0, len(ready)
		}
		if round == hideRounds {
			return wire.Errorf(wire.CodeChanged, "%q was changed again and again while it was put back; try again when no program writes there", h.shown(ready[0].Name))
		}
		if err := h.show(ctx, ready); err != nil {
			return err
		}
	}
}

// errNoCopy means that no list shows a copy. With a slow list, the next call can find it.
var errNoCopy = wire.Errorf(wire.CodeRemoteError, "the service says that it has brought it back, and does not show it")

// canHide reports whether the deletion of an object can still hide what is there to see, because no answer has named its marker.
// That can also be something newer, on a server that does not look which one it deletes.
func canHide(o queue.Object, all []stored) bool {
	return o.Marker == "" && o.Parts == isOpen && len(all) > 0 && !all[0].isMarker
}

// idOfDeletion is for Files.items. Nobody has a turn there for long.
func idOfDeletion(connection, path string) string { return "deletion\x00" + idOfName(connection, path) }

// awaitDeletion returns ErrAtWork as long as a deletion that was given up without an answer can still hide something. If its
// entry had gone by then, that would be in no list. Afterwards another look has to follow.
func (t *Files) awaitDeletion(ctx context.Context, connection, path, meanwhile string) error {
	last, leave, err := t.take(ctx, idOfDeletion(connection, path))
	if err != nil {
		return err
	}
	defer leave()
	if t.canArrive(connection, last) {
		return errCanArrive(meanwhile)
	}
	return nil
}

// idOfCopies is for Files.items, like idOfDeletion.
func idOfCopies(connection, path string) string { return "copies\x00" + idOfName(connection, path) }

// awaitCopy comes before a copy. It returns ErrAtWork as long as an earlier one without an answer can still arrive on a server that
// would put it above whatever has the name by then: that can be what somebody has saved after everything was back. The earlier one
// can be of another try, or of the engine before this one.
func (h *hiding) awaitCopy(ctx context.Context) error {
	if !h.s.hidesOthers() {
		return nil
	}
	last, leave, err := h.files.take(ctx, idOfCopies(h.r.Connection, h.path))
	if err != nil {
		return err
	}
	defer leave()
	last.isKnown = h.item.isKnown
	if h.files.canArrive(h.r.Connection, last) {
		return errCanArrive(whereAll(h.r))
	}
	return nil
}

// isShown ends the way back.
func (h *hiding) isShown(gone int, firstGone string) error {
	there, _ := h.count(stateDone)
	stays, first := h.count(stateTodo)
	if gone > 0 && (there > 0 || stays > 0) { // no error names these
		h.on.Warn(h.goneText(gone, firstGone) + ".")
	}
	others, firstOther := 0, ""
	for _, o := range h.all {
		if o.isOther && o.state == stateDone {
			if others++; others == 1 {
				firstOther = o.Name
			}
		}
	}
	if others > 0 {
		h.on.Warn(fmt.Sprintf("%s of %q came back in another version, because the one that was deleted is not in the bucket any more. The first one is %q.", some(others, "", ""), h.path, h.shown(firstOther)))
	}
	if stays > 0 {
		o, why := h.at[first], h.refused[first]
		code, text := wire.CodeRemoteError, fmt.Sprintf("%q stays in the trash, and nothing is lost", h.shown(first))
		switch {
		case serviceCode(why) == "InvalidObjectState":
			code, text = wire.CodeCannotMove, fmt.Sprintf("%q is archived and cannot be copied, so it stays in the trash; restore it first with the console of the service", h.shown(first))
		case isForbidden(why):
			right := "s3:DeleteObjectVersion"
			switch {
			case len(o.markers) > 0 && !o.isTaken:
			case o.from.key == "":
				right = "s3:PutObject"
			default:
				right = "s3:GetObjectVersion, s3:PutObject"
			}
			code, text = wire.CodeRemoteDenied, fmt.Sprintf("the bucket does not let this key bring %q back (%s); it stays in the trash, and nothing is lost", h.shown(first), right)
		case wire.CodeOf(why) == wire.CodeCannotMove:
			code = wire.CodeCannotMove
		}
		if o.isTaken && o.top.isMarker {
			has := "a folder has this name by now"
			if !o.isTwin {
				has = "at the server, a folder has the name of this file by now"
			}
			text += "; " + has + ", so it needs a copy; give that folder another name, and it comes back without one"
		}
		if there == 0 && !errors.Is(why, errNoCopy) {
			return refuseForGood(code, "%s: %s", text, h.files.plain(why))
		}
		return wire.Errorf(code, "%s: %s", text, h.files.plain(why))
	}
	if gone > 0 && there == 0 {
		return wire.Errorf(wire.CodeChanged, "%s", h.goneText(gone, firstGone))
	}
	return nil
}

// isBack finds out what brings an object back.
func (h *hiding) isBack(o *hidden, all []stored) {
	ours := o.Object
	if o.instead.key != "" { // once its marker is gone, nothing else tells
		ours.Version, ours.ETag = o.instead.version, o.instead.etag
	}
	own, marker := behind(ours, all, h.s.hidesOthers())
	if hidesNewer(ours, own, marker, all, h.s.hidesOthers()) {
		own = firstVersion(all)
	}
	if own >= 0 && all[own].version != ours.Version {
		at, _ := find(ours, all)
		o.instead, o.isOther = all[own], at < 0 && ours.Version != "" && !isTag(all[own].etag, ours.ETag)
	}
	canBeSeen := len(all) > 0 && !all[0].isMarker
	wasHidden := o.Marker != "" || o.from.key != ""
	if canBeSeen && (own == 0 || o.from.key != "" && all[0].version == o.from.version && all[0].etag == o.from.etag) {
		o.isSeen = true
	}
	o.markers, o.from, o.top = nil, stored{}, stored{}
	o.canGo = canHide(o.Object, all)
	switch {
	case o.newName != "", canBeSeen && (o.isCopied || isFolderMark(o.Object)):
		o.state = stateDone
	case isFolderMark(o.Object) && own < 0:
		o.state = stateTodo // it is made again
	case own < 0 && canBeSeen && isTag(all[0].etag, o.ETag): // somebody has written the same anew
		o.state = stateDone
	case own < 0:
		o.state = stateLost
	case marker < 0 && canBeSeen && (o.isSeen || !wasHidden): // perhaps somebody has written it anew after that
		o.state = stateDone
	default:
		o.state, o.from, o.top = stateTodo, all[own], all[0]
		// This is also for one without its marker, but with something newer above it. Somebody can have written that before the
		// marker went, and then nobody has seen ours.
		//
		// If only markers are above it, one of them can be of somebody else, who wanted the same. A marker without an id of
		// its own stays, because by now a new file could have that id.
		if above := all[:own]; !slices.ContainsFunc(above, func(v stored) bool { return !v.isMarker || v.version == noVersion }) {
			o.markers = slices.Clone(above)
		}
	}
}

// show does what is left for some objects.
func (h *hiding) show(ctx context.Context, ready []*hidden) error {
	var busy error
	isAny := false // whether anything has got an answer that helps
	// answered keeps an error for the end, unless it says that nobody knows what has happened.
	answered := func(o *hidden, err error) error {
		switch {
		case err == nil || errors.Is(err, queue.ErrExists): // then the next list says what is there
			isAny = true
		case o != nil && outcomeOf(err) == isMissing && o.missing != o.from.version: // the same, unless that has shown it once more
			o.missing, isAny = o.from.version, true
		case isAboutSignIn(err): // that says nothing about the object
			return err
		case errors.Is(err, errNoCopy): // the others can have more luck
			h.refused[o.Name] = err
		case errors.Is(err, errStopped), rcl.WasNotSent(err), isOnItsWay(err) && wire.CodeOf(err) != wire.CodeCannotMove:
			return err
		case o == nil || isPassing(err) && wire.CodeOf(err) != wire.CodeCannotMove:
			busy = err
		default:
			h.refused[o.Name] = err
		}
		return nil
	}
	markers := []stored{}
	last := map[string]*hidden{} // by the versionID of the last marker that is above it
	var old, others []*hidden    // those that get their old name back, and those whose name is taken
	for _, o := range ready {
		if o.Name == "" && o.top.isMarker && !o.hadFolder { // the list was only about the file
			if err := h.findFolder(ctx, o); err != nil {
				return err
			}
		}
		if o.isTaken && o.top.isMarker {
			o.markers = nil // they stay, and it gets another name
		}
		if n := len(o.markers); n > 0 {
			last[versionID(o.markers[n-1])] = o
		}
		switch markers = append(markers, o.markers...); {
		case len(o.markers) > 0:
		case o.from.key == "" || o.top.isMarker && !o.isTaken:
			old = append(old, o)
		default:
			others = append(others, o)
		}
	}
	step := manyKeys
	if len(markers) > 0 {
		step = h.s.step(markers[0])
	}
	for now := range slices.Chunk(markers, step) {
		if err := h.halted(ctx); err != nil {
			return err
		}
		_, refused, err := h.s.remove(ctx, now)
		err = cmp.Or(err, withoutSignIn(refused))
		for key, why := range refused {
			h.refused[key[len(h.key):]] = why
		}
		for _, m := range now {
			if o := last[versionID(m)]; o != nil && err == nil && h.refused[o.Name] == nil {
				h.markDone(o) // for the number, until the next list says how it is
			}
		}
		if err := answered(nil, err); err != nil {
			return err
		}
		h.tell(ctx)
	}
	// The others look for a free name, which could be an old one of the first.
	for _, group := range [][]*hidden{old, others} {
		for now := range slices.Chunk(group, atOnce) {
			if err := h.halted(ctx); err != nil {
				return err
			}
			var err error // somebody can switch the versions off at any time
			if h.keeps, err = h.s.keepsVersions(ctx); err != nil && !isForbidden(err) && !isUnknown(err) {
				return err
			}
			errs := make([]error, len(now))
			sideBySide(len(now), len(now), func(i int) { errs[i] = h.bring(ctx, now[i]) })
			var lost error
			for i, o := range now {
				if err := answered(o, errs[i]); err != nil {
					lost = err
				} else if errs[i] == nil {
					switch h.markDone(o); {
					case o.newName == "":
					case o.top.isMarker && !o.isTwin: // the user sees that folder with another name
						h.on.Warn(fmt.Sprintf("At the server, a folder has the name of %q, so the file came back as %q.", h.shown(o.Name), o.newName))
					case o.top.isMarker:
						h.on.Warn(fmt.Sprintf("A folder has the name %q, so the file came back as %q.", h.shown(o.Name), o.newName))
					default:
						h.on.Warn(fmt.Sprintf("%q exists again, so the old one came back as %q.", h.shown(o.Name), o.newName))
					}
				}
			}
			if lost != nil {
				return lost
			}
			h.tell(ctx)
		}
	}
	if isAny {
		return nil
	}
	return busy
}

// bring brings back an object whose marker is not on top any more, or that has none, or whose name a folder has.
func (h *hiding) bring(ctx context.Context, o *hidden) error {
	key := h.key + o.Name
	from := []stored{o.from}
	if err := h.s.measure(ctx, from); err != nil { // the size decides how it is copied
		return err
	}
	o.from = from[0]
	switch {
	case o.from.key == "":
		return h.s.putFolder(ctx, key)
	case o.top.isMarker && o.isCopied:
		return errNoCopy
	case o.isTaken && o.top.isMarker:
	case o.top.isMarker: // nothing is there to see, so it gets its old name
		if replaces, err := h.replaces(ctx, key, o.from); err != nil {
			return err
		} else if replaces {
			return wire.Errorf(wire.CodeCannotMove, "this bucket does not keep versions any more, and it would delete an older file with the same name for good; put that one back first, or switch the versions on again")
		}
		_, err := h.copy(ctx, o, key)
		o.isCopied = err == nil
		return err
	default: // something has the name, and that can be the copy that the last call has made
		if isSame, err := h.isSame(ctx, o, o.top); err != nil || isSame {
			return err
		}
	}
	return h.bringBeside(ctx, o, key)
}

// bringBeside gives an object a name beside its old one. Two names that are too long can become the same one there: the number takes the place
// of their ends, and only these can be different. So each object of this call begins behind the numbers of the others, and does not look at all
// of those again. One that can have its copy already looks at every number, because nobody has written down which one it got.
func (h *hiding) bringBeside(ctx context.Context, o *hidden, key string) error {
	alike, _, err := h.beside(key, 2)
	if err != nil {
		return err
	}
	isFirst := !o.isTried
	o.isTried = true
	for n := 2; ; n++ {
		if isFirst {
			n = h.nextNumber(alike)
		}
		if isDone, err := h.bringTo(ctx, o, key, n); isDone || err != nil {
			return err
		}
	}
}

// nextNumber returns a number that no other object of this call has got from it for the same name.
func (h *hiding) nextNumber(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.numbers == nil {
		h.numbers = map[string]int{}
	}
	h.numbers[name] = max(h.numbers[name]+1, 2)
	return h.numbers[name]
}

// bringTo gives an object the name with a number. isDone is false if something else has that.
func (h *hiding) bringTo(ctx context.Context, o *hidden, key string, n int) (isDone bool, err error) {
	name, folder, err := h.beside(key, n)
	if err != nil {
		return false, err
	}
	newName := below(folderOf(h.shown(o.Name)), h.s.shown(nameOf(name)))
	leave, err := h.files.reserve(ctx, h.r.Connection, newName) // before the look, because not every store refuses a name in use
	if err != nil {
		return false, err
	}
	defer leave()
	made := stored{}
	there, err := h.has(ctx, name)
	if err != nil {
		return false, err
	}
	if there == nil && folder != "" { // only what is in it counts: a file with this key is one of somebody else, whose name the user does not know
		isTaken := false
		if err := h.s.list(ctx, folder+"/", 1, func(stored) error { isTaken = true; return nil }); err != nil || isTaken {
			return false, err
		}
	}
	if there == nil {
		if replaces, err := h.replaces(ctx, name, o.from); err != nil || replaces {
			return false, err
		}
		// The answer that something has the name can also be about our version, if that has just gone. So the next look comes
		// first, and not the next name.
		if made, err = h.copy(ctx, o, name); err != nil {
			return false, err
		}
		if there, err = h.has(ctx, name); err != nil { // because the answer alone proves nothing
			return false, err
		}
		if there == nil {
			return false, errNoCopy
		}
	}
	if there.key != name { // a folder
		return false, nil
	}
	isSame := isTag(made.etag, there.etag)
	if !isSame {
		if isSame, err = h.isSame(ctx, o, *there); err != nil {
			return false, err
		}
	}
	if isSame {
		o.newName = newName
	}
	return isSame, nil
}

// beside returns the key with a number in its name, and that of a folder which the user would see with the same name, or "". See
// queue.Relocating.
func (h *hiding) beside(key string, n int) (file, folder string, err error) {
	if h.on.Beside == nil {
		return numberedKey(key, n), "", nil
	}
	name := nameOf(key)
	above := key[:len(key)-len(name)]
	file, folder, err = h.on.Beside(h.s.shown(name), n, func(name string) bool { return len(above)+len(h.s.written(name)) <= longestKey })
	switch {
	case err != nil:
		return "", "", err
	case file == "":
		return numberedKey(key, n), "", nil
	case folder != "":
		folder = above + h.s.written(folder)
	}
	return above + h.s.written(file), folder, nil
}

// replaces reports whether a new object would take the place of one that is hidden, for good. In a bucket that has stopped to
// keep versions, everything new has the same id as what is from the time before them. from is the one that is copied there.
func (h *hiding) replaces(ctx context.Context, key string, from stored) (found bool, err error) {
	if h.keeps {
		return false, nil
	}
	err = h.s.versions(ctx, key, func(all []stored) error {
		if all[0].key == key && !all[0].isMarker {
			return queue.ErrExists // somebody has just written it, and the next list shows that
		}
		found = all[0].key == key && slices.ContainsFunc(all, func(v stored) bool {
			return !v.isMarker && v.version == noVersion && (from.key != key || from.version != noVersion)
		})
		return errEnough // it would be the first one
	})
	if errors.Is(err, errEnough) {
		err = nil
	}
	return found, err
}

func (h *hiding) copy(ctx context.Context, o *hidden, to string) (stored, error) {
	if err := h.awaitCopy(ctx); err != nil {
		return stored{}, err
	}
	// Nobody can write down the id of a copy in parts, because the parts of an entry in the trash never change.
	made, err := h.s.copy(ctx, o.from, to, func(string) error { return nil })
	if isOnItsWay(err) && !errors.Is(err, queue.ErrExists) && !errors.As(err, new(notSent)) {
		if last, leave, err := h.files.take(context.WithoutCancel(ctx), idOfCopies(h.r.Connection, h.path)); err == nil {
			h.files.isLost(last)
			leave()
		}
	}
	return made, err
}

func (h *hiding) isSame(ctx context.Context, o *hidden, other stored) (bool, error) {
	if !other.canBeAsLarge(o.from) {
		return false, nil
	}
	isSame, err := h.s.isSame(ctx, o.from, other)
	o.isCopied = err == nil && isSame
	return isSame, err
}

// has returns what has a name, or nil if it is free. For a folder that is anything in it.
func (h *hiding) has(ctx context.Context, key string) (there *stored, err error) {
	for _, prefix := range []string{key, key + "/"} {
		err := h.s.list(ctx, prefix, 1, func(v stored) error {
			if prefix != key || v.key == key {
				there = &v
			}
			return nil
		})
		if err != nil || there != nil {
			return there, err
		}
	}
	return nil, nil
}

// numberedKey returns "photos/a (2).jpg" for "photos/a.jpg". See numbered in the queue.
func numberedKey(key string, n int) string {
	stem, ext := key, path.Ext(key)
	if ext == nameOf(key) || strings.Contains(ext, " ") {
		ext = ""
	}
	stem = strings.TrimSuffix(key, ext)
	for {
		name := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		if len(name) <= longestKey || nameOf(stem) == "" {
			return name
		}
		_, last := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-last]
	}
}
