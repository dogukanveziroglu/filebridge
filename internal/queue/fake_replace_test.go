package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// replacing is what a server does with the files that are replaced, and with their times.
type replacing struct {
	// timeStep is how exactly a copy keeps the time of its source. Without it, a copy has the time of the
	// upload.
	timeStep time.Duration
	// warning is what Replace says after it was successful.
	warning string
	// isRefusing says that the server lets nobody look at a link that leads nowhere, although it shows links.
	isRefusing bool
	// lateStep says how long the server goes on with one of the two renames after the engine has given it
	// up.
	lateStep func(step string) time.Duration
	swaps    int // how often swapDisk was called
	// stick is a folder in which another disk is mounted, and stickStep the timeStep of that.
	stick     string
	stickStep time.Duration
}

// stepAt is the timeStep of the disk that has a path.
func (v *server) stepAt(path string) time.Duration {
	if v.stick != "" && within(path, v.stick, false) {
		return v.stickStep
	}
	return v.timeStep
}

// timeFor is the time of the copy that gets a path.
func (v *server) timeFor(path string, source time.Time) time.Time {
	step := v.stepAt(path)
	if step == 0 {
		return time.Now()
	}
	return time.Unix(0, source.UnixNano()).UTC().Truncate(step) // no real one can keep more, see keptAs
}

// TimeStep implements Files.
func (f *fakeFiles) TimeStep(ctx context.Context, marker Upload) (time.Duration, error) {
	marker.Target = f.real(marker.Target)
	v, err := f.begin(ctx, "times", marker.Target)
	if err != nil {
		return 0, err
	}
	defer f.mu.Unlock()
	_, name := v.places(marker)
	if v.files[name] == nil {
		return 0, v.missing(name)
	}
	return v.stepAt(name), nil
}

// Replace implements Files. Each of the two renames, and the way back, is a point of its own for the hook.
// What the hook returns before a rename is an answer that says nothing, unless it is a Refused error.
func (f *fakeFiles) Replace(ctx context.Context, u Upload, r Receipt, old Old) (Kept, error) {
	f.hasMode("replacement", u)
	leave, err := f.alone(ctx, u.Item)
	if err != nil {
		return Kept{}, err
	}
	isLate := false
	defer func() {
		if !isLate {
			leave()
		}
	}()
	place := old.Place
	u.Target, place = f.real(u.Target), f.real(wire.Location{Connection: u.Target.Connection, Path: place}).Path
	v, err := f.begin(ctx, "replace", u.Target)
	if err != nil {
		return Kept{}, err
	}
	// Only a file with a name that nothing else ever has can prove that something is gone.
	if folder, _ := split(place); !randomOperation.MatchString(folder) || isInTrash(u.Target.Path) {
		f.broken = append(f.broken, fmt.Sprintf("%s was to go to %s", u.Target.Path, place))
	}
	final, partial := v.places(u)
	isIt := func(d *data) bool { return d != nil && f.hash(d.text) == r.SHA256 }
	if u.Renames { // the file itself, and nobody knows its hash
		partial = f.real(u.Source).Path
		isIt = func(d *data) bool {
			return d != nil && (u.Seen.Size == nil || *u.Seen.Size == int64(len(d.text))) && (u.Seen.MTime == nil || u.Seen.MTime.Equal(d.mtime))
		}
	}
	folder, _ := split(place)

	kept := func() (k Kept) {
		if e, found := v.entry(place); found && v.isShown(place) {
			k.Old = &e
		}
		return k
	}
	// rename gives something another place, between two calls of the hook.
	rename := func(step, from, to string) error {
		call := fmt.Sprintf("%s %s:%s", step, u.Target.Connection, u.Target.Path)
		var late time.Duration
		swaps := v.swaps // no server goes on with a request on another disk
		if v.lateStep != nil {
			late = v.lateStep(step)
		}
		f.mu.Unlock()
		if _, err := f.goOn(ctx, call, u.Target); err != nil {
			f.mu.Lock()
			return err
		}
		do := func() {
			if _, found := v.entry(from); found && v.swaps == swaps && v.holder(to) == "" {
				v.rename(from, to)
			}
		}
		if late > 0 {
			isLate = true
			era := f.era
			go func() {
				defer leave()
				time.Sleep(late)
				f.mu.Lock()
				defer f.mu.Unlock()
				if f.era == era { // the connection of an engine that has crashed is closed
					do()
				}
			}()
			return wire.Errorf(wire.CodeRemoteTimeout, "no answer in time")
		}
		do()
		f.mu.Unlock()
		if _, err := f.goOn(ctx, "after "+call, u.Target); err != nil {
			f.mu.Lock()
			return err
		}
		return nil
	}
	defer f.mu.Unlock()
	back := func(because error) (Kept, error) {
		if err := rename("back", place, final); err != nil {
			return Kept{}, unclearly(err)
		}
		return kept(), because
	}
	damaged := wire.Errorf(wire.CodeRemoteError, "the temporary file is not right: %w", ErrDamaged)
	for {
		holder, temporary, isKept := v.holder(final), v.files[partial], kept().Old != nil
		isGood := isIt(temporary)
		isNew := holder != "" && isIt(v.files[holder])
		_, isThere := v.entry(place)
		isUnseen := isThere && !isKept && v.names.HidesLinks // so nobody can take it back
		switch {
		case temporary == nil && !v.folders[folder]:
			return Kept{}, wire.Errorf(wire.CodeRemoteError, "neither the temporary file nor the folder in the trash is there")
		case isNew && (temporary == nil || u.Renames && !isGood && isKept): // or somebody else has used the old name again
			done := kept()
			done.Warning = v.warning
			done.Unseen = (v.names.HidesLinks || v.isRefusing) && isThere && done.Old == nil
			f.mu.Unlock()
			err := f.pass(ctx, "after replace "+u.Target.Connection+":"+u.Target.Path)
			f.mu.Lock()
			return done, err
		case temporary == nil && !isKept && holder == "":
			return Kept{}, wire.Errorf(wire.CodeRemoteError, "neither the old file nor the new one is there")
		case isUnseen && (!isGood || holder != ""):
			return Kept{}, wire.Errorf(wire.CodeRemoteError, "the copy was damaged, or something else has the name, and the server does not show the old file")
		case !isGood && isKept && holder == "":
			return back(damaged)
		case !isGood && isKept && u.Renames && temporary != nil:
			return kept(), ErrExists
		case !isGood && isKept:
			return kept(), wire.Errorf(wire.CodeChanged, "somebody has changed the new file")
		case !isGood:
			return Kept{}, damaged
		case isKept && holder != "":
			return kept(), ErrExists
		case !isKept && old.Ask && !isUnseen:
			return Kept{}, ErrNotMoved
		case !isKept && holder != "":
			d := v.files[holder]
			if d == nil || old.Seen != nil && (old.Seen.Size != nil && *old.Seen.Size != int64(len(d.text)) || old.Seen.MTime != nil && !old.Seen.MTime.Equal(d.mtime)) {
				return Kept{}, wire.Errorf(wire.CodeChanged, "it is not what was seen")
			}
			if !v.folders[folder] {
				return Kept{}, missing(folder)
			}
			if err := rename("first", holder, place); err != nil {
				return Kept{}, unclearly(err)
			}
		default: // the name is free
			if old := v.files[place]; old != nil && !u.Renames {
				temporary.mode = u.allows(cmp.Or(old.mode, newMode))
			}
			err := rename("second", partial, final)
			if refused := (*Refused)(nil); errors.As(err, &refused) && kept().Old != nil {
				return back(err)
			} else if err != nil {
				return Kept{}, unclearly(err)
			}
		}
	}
}

// unclearly takes the meaning out of an error that Replace would only return if it knew more.
func unclearly(err error) error {
	if errors.As(err, new(*Refused)) || errors.Is(err, ErrCannotMove) {
		return err
	}
	return wire.Errorf(cmp.Or(wire.CodeOf(err), wire.CodeRemoteError), "%s", strings.TrimSpace(err.Error()))
}
