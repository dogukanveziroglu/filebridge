package transfer

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for a program in a volume that gives a file the name of another one, see queue.Upload.Renames. The file is in the place of the
// temporary copy of replace.go, which has the whole order of things. What is different is here: nobody has read the file, somebody else can use
// its name too, and it is the only one there is.

// mayRename returns why nobody can give the file the name, before the first request that changes something.
func (x *replacing) mayRename(ctx context.Context) error {
	if err := mayMove(x.b, x.temp, x.name); err != nil {
		return err
	}
	if err := onOneServer(x.b, x.temp, x.name); err != nil || x.u.Again {
		return err
	}
	x.item.isKnown = true // so nobody has asked for it before
	r := &renaming{step: &step{Move: queue.Move{Kind: wire.File}}, b: x.b, from: x.temp}
	_, err := r.checkLink(ctx)
	return err
}

// lookAtFile is lookAtTemp for the file that gets the name. It is good if it is still the one that somebody has seen.
func (x *replacing) lookAtFile(ctx context.Context) (tempState, error) {
	found, _, err := x.b.LookAtSelf(ctx, x.temp, false)
	switch {
	case wire.CodeOf(err) == wire.CodePathNotFound && err != nil, isFTP(x.b) && rcl.IsUnseen(err):
		return tempGone, nil
	case err != nil:
		return tempGone, err
	case found.Kind == wire.File && isSame(x.b.Fs, x.u.Seen, found):
		return tempGood, nil
	}
	return tempBad, nil
}

// isRenamed reports whether what has the name is the file that was to get it. The old one can look exactly like it.
func (x *replacing) isRenamed(name wire.Entry, p places) bool {
	seen := x.u.Seen
	switch {
	case name.Kind != wire.File:
		return false
	case isSame(x.b.Fs, seen, name):
		if p.isAway() || x.old.Seen == nil {
			return p.temp == tempGone || x.inTrash == nil || !isSame(x.b.Fs, *x.inTrash, name)
		}
		return x.item.isNamed || !isSame(x.b.Fs, *x.old.Seen, name)
	}
	// A server that copies a file to rename it can give it another time.
	return !isAtOnce(x.b) && p.temp == tempGone && p.place == placeOld && isSame(x.b.Fs, wire.Entry{Size: seen.Size}, name)
}

// dropTwin takes the old name from a file that has two: a server that gives it the new one as a second name was ended before it could take the old one
// away, or one that copies it. It is false if they are two files: only the content says that.
func (x *replacing) dropTwin(ctx context.Context) (isOne bool, err error) {
	is := [2]content{}
	reading := x.files.runtime.Reading(ctx)
	for i, path := range []string{x.temp, x.name} {
		o, err := lookAt(ctx, x.b, path)
		if err != nil || o == nil && i == 0 {
			return err == nil, err // it has gone just now
		} else if o == nil {
			return false, wire.Errorf(wire.CodeRemoteError, "%q has just gone", x.b.Shown(path))
		}
		if is[i], err = readBack(reading, x.b, o, nil); err != nil {
			return false, err
		}
	}
	if is[0].size != is[1].size || is[0].sums[proof] != is[1].sums[proof] {
		return false, nil
	}
	o, err := lookAt(ctx, x.b, x.temp)
	if err != nil || o == nil {
		return err == nil, err
	}
	if is, err := x.lookAtFile(ctx); err != nil || is == tempBad { // to read them can take a while, and somebody has written to it
		return false, err
	}
	return true, remove(ctx, x.b, o)
}
