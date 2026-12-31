package volume

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// topped are the files for the core of the volumes. They say that something does not exist only if a folder above it is certainly there.
//
// Otherwise most likely a disk is missing at the server, for example after it was started again: the one with the whole volume, or one to
// which a link in it leads. A program that mirrors the volume takes "no such file" for "deleted", and deletes its copies. After every other
// error it keeps them.
type topped struct {
	Files
	service *Service
}

// Sure returns the files that the core of a Service has if these folders are shown. The tests of the queue use it, so that their servers answer as
// in the program.
func Sure(files Files, tops ...wire.Location) Files {
	s := &Service{tops: map[wire.Location]int{}}
	for _, top := range tops {
		s.tops[top]++
	}
	return topped{files, s}
}

// List implements Files.
func (t topped) List(ctx context.Context, at wire.Location) (listing wire.Listing, err error) {
	err = t.asks(ctx, at, func() (err error) {
		listing, err = t.Files.List(ctx, at)
		return err
	})
	return listing, err
}

// Look implements Files.
func (t topped) Look(ctx context.Context, at wire.Location) (e wire.Entry, err error) {
	err = t.asks(ctx, at, func() (err error) {
		e, err = t.Files.Look(ctx, at)
		return err
	})
	return e, err
}

// Open implements Files.
func (t topped) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (s Stream, now wire.Entry, err error) {
	err = t.asks(ctx, at, func() (err error) {
		s, now, err = t.Files.Open(ctx, at, seen, from)
		return err
	})
	return s, now, err
}

// Whole implements Files.
func (t topped) Whole(ctx context.Context, at wire.Location, most int64) (data []byte, now wire.Entry, err error) {
	err = t.asks(ctx, at, func() (err error) {
		data, now, err = t.Files.Whole(ctx, at, most)
		return err
	})
	return data, now, err
}

// mostAnswers is how often a call is made for something that is gone each time, and is there again right after that.
const mostAnswers = 3

var errIsBack = errors.New("was gone for a moment, and is there again")

// asks makes a call for a place. If that was only gone for a moment, it makes it again, and the new answer counts: while the queue gives a new version its
// name, or a program at another computer saves, the server has nothing there between two renames. The core remembers each error for a while, so
// everybody who does something with that name would hear for two seconds that the file has changed.
func (t topped) asks(ctx context.Context, at wire.Location, call func() error) (err error) {
	for range mostAnswers {
		if err = t.isSure(ctx, at, call()); !errors.Is(err, errIsBack) {
			break
		}
	}
	return err
}

// isSure returns the error of a call for a place. After path_not_found it looks for the folders above, one after the other, until one of
// them is there, and then once more for the place itself: its disk can have come back since the first answer. While a program goes through a
// volume the disk can go too, so this is about everything in it.
func (t topped) isSure(ctx context.Context, at wire.Location, err error) error {
	if wire.CodeOf(err) != wire.CodePathNotFound {
		return err
	}
	tops := t.service.topsOf(at)
	if len(tops) == 0 {
		return err
	}
	for place := at; !slices.Contains(tops, place); place = folderOf(place) {
		if t.isPart(place) { // it is always there, unless its disk is missing
			tops = append(tops, place)
		}
	}
	for place := at; !slices.Contains(tops, place); {
		place = folderOf(place)
		if isThere, problem := t.isThere(ctx, at, place); problem != nil {
			return problem // nobody can say it
		} else if isThere {
			break
		} else if slices.Contains(tops, place) {
			return wire.Errorf(wire.CodeRemoteError, noTop, err)
		}
	}
	switch isThere, problem := t.isThere(ctx, at, at); {
	case problem != nil:
		return problem
	case isThere:
		return wire.Errorf(wire.CodeChanged, "%q %w", at.Path, errIsBack)
	case slices.Contains(tops, at):
		return wire.Errorf(wire.CodeRemoteError, noTop, err)
	}
	return err
}

const noTop = "the server does not have the folder that this volume shows: %w"

// isThere looks for a place, to find out whether something at it or below it is gone.
func (t topped) isThere(ctx context.Context, at, place wire.Location) (bool, error) {
	is, err := t.Files.Look(ctx, place)
	if code := wire.CodeOf(err); place != at && (code == wire.CodeRemoteDenied || code == wire.CodeRemoteError) || err == nil && t.isPart(place) {
		// Many servers can only be asked for a list of the folder above, and that can be one that this user may not read. And about a part,
		// only a list asks its server.
		is.Kind = wire.Folder
		_, err = t.Files.List(ctx, place)
	}
	switch {
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return false, nil
	case err != nil:
		return false, err
	case is.Kind != wire.File && is.Kind != wire.Folder:
		return false, wire.Errorf(wire.CodeRemoteError, "nobody can say whether %q is gone, because %q is a link that can lead nowhere", at.Path, place.Path)
	}
	return true, nil
}

// isPart reports whether a folder is one of those that a connection shows side by side. A look at such a one asks no server.
func (t topped) isPart(at wire.Location) bool {
	way := t.Files.Room(at).Way
	return way != "" && at.Path != "" && way != t.Files.Room(folderOf(at)).Way
}

// topsOf returns the folders with a place in them that a front shows. Its volume can be off or removed since: a container can still use its
// copy of the mount.
func (s *Service) topsOf(at wire.Location) (tops []wire.Location) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for top := range s.tops {
		if top.Connection == at.Connection && (top.Path == "" || strings.HasPrefix(at.Path+"/", top.Path+"/")) {
			tops = append(tops, top)
		}
	}
	return tops
}

// countsTop counts a front that begins to show a folder, or with -1 one that has ended.
func (s *Service) countsTop(top wire.Location, more int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tops[top] += more; s.tops[top] == 0 {
		delete(s.tops, top)
	}
}
