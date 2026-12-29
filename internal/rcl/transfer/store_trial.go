package transfer

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// tryOut finds out whether the server keeps conditions, and what the key may do. It does that once in the life of the
// engine, beside a key, and once more before a deletion if the bucket keeps versions only since then, or if nobody could
// bring anything back at that time. sealed: nothing is refused any more.
func (s *bucket) tryOut(ctx context.Context, key string, sealed bool) error {
	state := s.shared()
	select {
	case state.turn <- struct{}{}:
		defer func() { <-state.turn }()
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	triesAgain := state.get(&state.triesAgain)
	if triesAgain && state.get(&state.noWayBack) {
		// A try-out would leave its objects behind their markers each time. So the first question is one that leaves nothing.
		may, err := s.mayShow(ctx, key)
		if err != nil && !sealed {
			return err
		}
		triesAgain = may
	}
	if !state.get(&state.isTried) || triesAgain {
		toItsEnd := *s // also after a pause, or what it has written would stay
		toItsEnd.stop = nil
		trial := &trial{s: &toItsEnd, beside: key, made: state.left}
		err := trial.run(ctx)
		if err != nil {
			_ = trial.clear(ctx)
		}
		state.left = trial.made
		if errors.As(err, new(refusal)) { // perhaps only the sign-in is over: not every answer says that, but one to a list does
			if why := toItsEnd.list(ctx, key, 1, func(stored) error { return nil }); isNoAnswer(why) {
				err = why
			}
		}
		if err != nil {
			switch {
			case sealed && !isPassing(err):
				s.ignores = true // the safest way to go on
				return nil
			case isFull(err):
				err = errFull
			}
			return s.naming(trial.made, err)
		}
		state.mu.Lock()
		state.isTried, state.triesAgain, state.hadVersions = true, false, trial.hadVersions
		state.ignores, state.noWayBack, state.noMarkers = trial.ignores, trial.noWayBack, trial.noMarkers
		state.mu.Unlock()
	}
	s.ignores, s.noWayBack = state.ignoresSome(), state.get(&state.noWayBack)
	return nil
}

// mayShow reports whether the key may delete a marker, as far as the service says that about a name that nobody has.
func (s *bucket) mayShow(ctx context.Context, key string) (bool, error) {
	nobodys := stored{key: trialName(key), version: noVersion}
	_, denied, err := s.remove(ctx, []stored{nobodys})
	return err == nil && !isForbidden(denied[nobodys.key]), err
}

// naming adds to a refusal what the try-out could not take away again.
func (s *bucket) naming(left []stored, err error) error {
	if len(left) == 0 || !errors.As(err, new(refusal)) {
		return err
	}
	return refuseForGood(wire.CodeOf(err), "%s; to find that out, filebridge has made %s that it cannot delete: %q", textOf(err), some(len(left), "", ""), s.shown(left[0].key))
}

// trial is one try-out, with empty objects that have random names.
type trial struct {
	s                  *bucket
	beside             string   // a key
	made               []stored // what can be there
	ignores, noWayBack bool
	// See bucketState.
	hadVersions, noMarkers bool
	isSuspended            bool // the bucket has kept versions before, and a new one replaces the last one now
}

func (t *trial) name() string { return trialName(t.beside) }

// trialName returns a name beside a key that nobody has. If it would be too long there, it is in a folder above.
func trialName(key string) string {
	above := func(key string) string { return key[:strings.LastIndex(strings.TrimSuffix(key, "/"), "/")+1] }
	folder, name := above(key), "fb-"+strings.ToLower(rand.Text())+".partial"
	for len(folder)+len(name) > longestKey {
		folder = above(folder)
	}
	return folder + name
}

// noTag is one that no object has.
const noTag = `"00000000000000000000000000000000"`

var (
	// errNoDelete is the answer if a key may not delete.
	errNoDelete = refuseForGood(wire.CodeRemoteDenied, "this key may not delete here (s3:DeleteObject), so nothing was moved or deleted")
	errFull     = refuseForGood(wire.CodeRemoteError, "this storage is full, and filebridge needs room there to move or delete something; delete something for good first, for example from the trash, and try again")
)

func (t *trial) run(ctx context.Context) error {
	s := t.s
	v, err := s.versioning(ctx)
	if isNoAnswer(err) {
		return err
	}
	state := s.shared()
	keepsNone := err == nil && v.Status == "" || isUnknown(err)
	if !keepsNone { // perhaps since the last try-out
		state.mu.Lock()
		state.noIDs = false
		state.mu.Unlock()
	}
	t.isSuspended = v.Status == string(types.BucketVersioningStatusSuspended)
	// Before anything is written: a key that may not delete could never take it away again.
	if _, err := t.keeps(ctx, stored{key: t.name(), etag: noTag}, false); err != nil {
		return err
	}
	name := t.name()
	one, err := s.put(ctx, name, "", nil, false)
	one.key = name // also if nobody knows whether it is there
	t.sent(one, err)
	switch {
	case isForbidden(err):
		return refuseForGood(wire.CodeRemoteDenied, "this key may not write here (s3:PutObject), so nothing was moved or deleted")
	case err != nil:
		return err
	}
	switch {
	case one.version == "":
	case keepsNone:
		state.set(&state.noIDs)
		one.version, t.made[len(t.made)-1].version = "", ""
	default:
		state.set(&state.hasVersions)
	}
	if strings.Trim(one.etag, `"`) == "" {
		return refuseForGood(wire.CodeCannotMove, "this server does not say which content a file has (ETag), so nothing can be moved or deleted here")
	}
	to := t.name()
	isThere, err := t.copies(ctx, one, to, s.ifNew())
	if isUnknown(err) && !state.get(&state.noNewIf) { // perhaps only the condition is
		if isThere, err = t.copies(ctx, one, to, nil); err == nil {
			state.set(&state.noNewIf)
		}
	}
	switch {
	case isForbidden(err):
		return refuseForGood(wire.CodeRemoteDenied, "this key may not copy here (s3:GetObject, s3:PutObject), so nothing was moved or deleted")
	case isUnknown(err):
		return refuseForGood(wire.CodeCannotMove, "this server cannot copy files by itself, so nothing can be moved or deleted here")
	case err != nil:
		return err
	case !isThere:
		return refuse(wire.CodeRemoteError, "the service does not copy a file that it has just got, so nothing was moved or deleted")
	}
	other := one
	other.etag = noTag
	for _, wrong := range []struct {
		from stored
		to   string
	}{{one, to}, {other, t.name()}} {
		isThere, err := t.copies(ctx, wrong.from, wrong.to, s.ifNew())
		if isNoAnswer(err) || outcomeOf(err) == isMissing {
			return err
		}
		if isThere || err != nil { // a refusal for another reason says nothing about the condition
			if t.ignores = true; wrong.from == other {
				state.set(&state.noSource)
			}
		}
	}
	hasKept, err := t.keeps(ctx, stored{key: to, etag: noTag}, true)
	if err != nil {
		return err
	}
	t.ignores = t.ignores || !hasKept
	s.ignores = t.ignores
	if t.hadVersions = v.hidesAll(); t.hadVersions {
		if err := t.marks(ctx, one); err != nil {
			return err
		}
	}
	return t.end(ctx)
}

// sent notes an object that the trial has asked for, also if nobody knows whether it is there.
func (t *trial) sent(o stored, err error) {
	if f := outcomeOf(err); f == isDone || f == isUnclear {
		t.made = append(t.made, o)
	}
}

// copies reports whether the server has made a copy.
func (t *trial) copies(ctx context.Context, from stored, to string, ifNew *string) (bool, error) {
	from.version = "" // the condition is about what can be seen
	out, err := t.s.copyOnce(ctx, from, to, ifNew)
	made := stored{key: to}
	if err == nil {
		made.version = t.s.versionOf(out.VersionId)
		if out.CopyObjectResult != nil {
			made.etag = aws.ToString(out.CopyObjectResult.ETag)
		}
	}
	t.sent(made, err)
	if outcomeOf(err) == isUnmet {
		return false, nil
	}
	return err == nil, err
}

// keeps finds out whether the key may delete, and whether the server keeps something that has another ETag than the request
// says. isThere is false if nobody has that name. Only a request that has worked says what the server does not know.
func (t *trial) keeps(ctx context.Context, o stored, isThere bool) (hasKept bool, err error) {
	s, state := t.s, t.s.shared()
	markers, denied := map[string]string{}, map[string]error{}
	isAlone := state.get(&state.oneByOne)
	if !isAlone {
		var kept map[string]bool
		kept, err = s.removeMany(ctx, []stored{o}, markers, denied)
		hasKept, isAlone = kept[o.key], isUnknown(err)
	}
	if isAlone {
		ifMatch := &o.etag
		if state.get(&state.noDeleteIf) {
			ifMatch = nil
		}
		markers[o.key], err = s.removeIf(ctx, o, ifMatch)
		if isUnknown(err) && ifMatch != nil {
			if markers[o.key], err = s.removeIf(ctx, o, nil); err == nil {
				state.set(&state.noDeleteIf)
			}
		}
		if f := outcomeOf(err); f == isDone || f == isUnmet || f == isMissing {
			state.set(&state.oneByOne)
			hasKept, err = f != isDone, nil
		}
	}
	if markers[o.key] != "" {
		t.made = append(t.made, stored{key: o.key, version: markers[o.key], isMarker: true})
	}
	if isForbidden(err) || isForbidden(denied[o.key]) {
		return false, errNoDelete
	}
	if why := denied[o.key]; why != nil && isThere { // for another reason, which says nothing about the condition
		return false, errKeeping(why)
	}
	return hasKept, err
}

// errKeeping is for a server that keeps an object although the request names its ETag.
func errKeeping(why error) error {
	switch {
	case isAboutSignIn(why):
		return why
	case isForbidden(why):
		return errNoDelete
	}
	return refuseForGood(wire.CodeCannotMove, "this server does not delete files in the way that filebridge needs (%s), so nothing can be moved or deleted here", cmp.Or(serviceCode(why), "DeleteObjects"))
}

// marks finds out how a bucket hides what is deleted: whether that sets a marker, and whether the marker can go again, like
// one that shall bring something back.
func (t *trial) marks(ctx context.Context, first stored) error {
	markers, denied, err := t.s.remove(ctx, []stored{{key: first.key, etag: first.etag}})
	if err != nil {
		return err
	}
	if why := denied[first.key]; why != nil {
		return errKeeping(why)
	}
	id := markers[first.key]
	if id == "" { // not every service names it in its answer
		err := t.s.versions(ctx, first.key, func(all []stored) error {
			if all[0].isMarker {
				id = all[0].version
			}
			return nil
		})
		switch {
		case isForbidden(err): // the deletion names the right that is missing
			return nil
		case isNoAnswer(err) && wire.CodeOf(err) != wire.CodeCannotMove:
			return err
		case id == "":
			t.noMarkers = true
			return nil
		}
	}
	marker := stored{key: first.key, version: id, isMarker: true}
	_, denied, err = t.s.remove(ctx, []stored{marker})
	if why := denied[first.key]; isAboutSignIn(why) {
		err = why
	} else {
		t.noWayBack = why != nil
	}
	if t.noWayBack || err != nil {
		t.made = append(t.made, marker)
	}
	return err
}

// end takes the objects of the trial away, those without a version by their ETag like all others later.
func (t *trial) end(ctx context.Context) error {
	some := slices.DeleteFunc(slices.Clone(t.made), func(o stored) bool { return o.version == "" && o.etag == "" })
	_, denied, err := t.s.remove(ctx, some)
	if err != nil {
		return err
	}
	for _, o := range some {
		if why := denied[o.key]; why != nil && o.version == "" {
			return errKeeping(why)
		}
	}
	t.made = slices.DeleteFunc(t.made, func(o stored) bool { return (o.version != "" || o.etag != "") && denied[o.key] == nil })
	for _, o := range some {
		// Not every server names a version while they are suspended. Then the object went by its ETag, and a marker has its place.
		if t.isSuspended && o.version == "" && denied[o.key] == nil {
			t.made = append(t.made, stored{key: o.key, version: noVersion, isMarker: true})
		}
	}
	if err = t.clear(ctx); err == nil && len(t.made) > 0 {
		return errNoDelete
	}
	return err
}

// clear takes away what is left of a trial, without a condition, because nobody else knows the names. What nobody may delete
// by its version gets a marker. Then made has only what stays there to see.
func (t *trial) clear(ctx context.Context) error {
	s, state := t.s, t.s.shared()
	var stay []stored
	defer func() { t.made = append(t.made, stay...) }()
	for len(t.made) > 0 {
		all, denied := t.made, map[string]error{}
		for i := range all {
			all[i].etag = ""
		}
		alone := all
		if !state.get(&state.oneByOne) {
			switch _, err := s.removeMany(ctx, all, map[string]string{}, denied); {
			case isPassing(err), isAboutSignIn(err): // so made keeps the ids of the versions for the next try-out
				return err
			case isUnknown(err): // perhaps it takes fewer at a time
			default:
				alone = nil
				for _, o := range all {
					denied[o.key] = cmp.Or(denied[o.key], err)
				}
			}
		}
		for _, o := range alone {
			if _, err := s.removeIf(ctx, o, nil); isPassing(err) || isAboutSignIn(err) {
				return err
			} else if err != nil && outcomeOf(err) != isMissing {
				denied[o.key] = err
			}
		}
		t.made = nil
		for _, o := range all {
			hides := func(other stored) bool { return other.isMarker && other.key == o.key }
			switch {
			case denied[o.key] == nil, slices.ContainsFunc(all, hides): // the marker stays like the version below it
			case o.version != "":
				t.made = append(t.made, stored{key: o.key})
			default:
				stay = append(stay, o)
			}
		}
	}
	return nil
}
