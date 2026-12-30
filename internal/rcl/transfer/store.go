package transfer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is what the engine asks an object store. See docs/design/objects.md.

// Store implements queue.Files.
func (t *Files) Store(ctx context.Context, at wire.Location) (queue.Store, error) {
	var store queue.Store
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		s, key, err := t.bucketOf(ctx, b, at.Path)
		if err != nil {
			return err
		}
		if store.Way, err = s.way(ctx); err != nil {
			return err
		}
		isHidden := store.Way == wire.WayVersions
		if !isHidden { // it gets a copy in the trash beside it
			key = key[:strings.LastIndex(key, "/")+1] + queue.TrashName
		}
		store.Days, store.Date, err = s.days(ctx, key, isHidden)
		return err
	})
	if err != nil {
		return queue.Store{}, asRefused(err) // fn may still be running
	}
	return store, nil
}

// way returns how the bucket keeps what is deleted. A bucket that does not say it is one that keeps nothing.
func (s *bucket) way(ctx context.Context) (wire.Way, error) {
	keeps, err := s.keepsVersions(ctx)
	switch {
	case err == nil && keeps:
		state := s.shared()
		state.mu.Lock()
		defer state.mu.Unlock()
		state.triesAgain = state.isTried && (!state.hadVersions || state.noWayBack)
		return wire.WayVersions, nil
	case err == nil, isForbidden(err), isUnknown(err), outcomeOf(err) == isMissing:
		return wire.WayCopy, nil
	}
	return "", err
}

// asRefused makes a queue.Refused of an error after which nothing has happened for certain.
func asRefused(err error) error {
	var mark refusal
	if errors.As(err, &mark) {
		return &queue.Refused{Err: err, Lasting: mark.lasting}
	}
	return err
}

// countsFor is how long Size counts. Tests use less.
var countsFor = 10 * time.Second

// Size counts for at most ten seconds, for the question before a deletion or a move. The error is errors.ErrUnsupported
// where Store has it, and then the engine answers without a number.
func (t *Files) Size(ctx context.Context, at wire.Location, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	var size wire.Size
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		s, key, err := t.bucketOf(ctx, b, at.Path)
		if errors.As(err, new(refusal)) {
			size = wire.Size{Way: wire.WayNone, Complete: true, Refused: t.payloadOf(err)}
		}
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeoutCause(ctx, countsFor, errEnough) // also for a list without an end
		defer cancel()
		size = wire.Size{Way: wire.WayCopy}
		if operation == wire.OperationDelete {
			switch size.Way, err = s.way(ctx); {
			case errors.Is(err, errEnough):
				return errSilent
			case err != nil:
				return err
			}
			if size.Way == wire.WayVersions {
				size.Complete, size.Requests = true, 7 // of a file; for each 1,000 of a folder there are three more
				return nil
			}
		}
		kind, err := s.kindOf(ctx, key, at.Path, kind)
		if errors.As(err, new(refusal)) && wire.CodeOf(err) == wire.CodeChanged {
			size.Refused = t.payloadOf(err)
			return nil
		}
		if errors.Is(err, errEnough) {
			return errSilent
		}
		if err != nil {
			return err
		}
		c := &counting{s: s, path: at.Path, prefix: prefixOf(key, kind)}
		err = c.run(ctx)
		switch {
		case errors.Is(err, errEnough) && len(c.found) == 0: // which is not the same as a folder without files
			return errSilent
		case errors.Is(err, errEnough):
		case errors.As(err, new(refusal)):
			size.Refused = t.payloadOf(err)
		case err != nil:
			return err
		default:
			size.Complete = true
		}
		size.Objects, size.Bytes, size.Requests = int64(len(c.found)), c.bytes, c.requests()
		return nil
	})
	if errors.As(err, new(refusal)) && size.Way == wire.WayNone { // which is no answer of the server, see useSoon
		return size, nil
	}
	if err != nil {
		return wire.Size{}, err // fn may still be running
	}
	return size, nil
}

// payloadOf is for an error that is a part of an answer. Nobody else takes the secrets out of that one.
func (t *Files) payloadOf(err error) *wire.ErrorPayload {
	return &wire.ErrorPayload{Code: wire.CodeOf(err), Message: textOf(t.runtime.Clean(err))}
}

// kindOf finds out whether a file or a folder has a name, unless somebody has said it.
func (s *bucket) kindOf(ctx context.Context, key, path string, kind wire.EntryKind) (wire.EntryKind, error) {
	isFile, isFolder := kind == wire.File, kind == wire.Folder
	var err error
	if kind != wire.Folder {
		if isFile, err = s.hasObject(ctx, key); err != nil {
			return "", err
		}
	}
	if kind != wire.File {
		if isFolder, err = s.hasFolder(ctx, key); err != nil {
			return "", err
		}
	}
	switch {
	case isFile && isFolder:
		return "", errTwoKinds(path)
	case isFile:
		return wire.File, nil
	case isFolder:
		return wire.Folder, nil
	}
	return "", refuse(wire.CodePathNotFound, "%q does not exist", path)
}

func errTwoKinds(path string) error {
	return refuseForGood(wire.CodeChanged, "there is a file and a folder with the name %q, and nobody has said which one is meant; give one of them another name with another program first", path)
}

// prefixOf returns what the keys of a thing begin with. For a file, that is its key.
func prefixOf(key string, kind wire.EntryKind) string {
	if kind == wire.File {
		return key
	}
	return key + "/"
}

// hasObject reports whether there is an object with a key.
func (s *bucket) hasObject(ctx context.Context, key string) (found bool, err error) {
	err = s.list(ctx, key, 1, func(o stored) error {
		found = o.key == key // it comes before all others that begin like it
		return nil
	})
	return found, err
}

// hasFolder reports whether there is anything below a key.
func (s *bucket) hasFolder(ctx context.Context, key string) (found bool, err error) {
	err = s.list(ctx, key+"/", 1, func(stored) error {
		found = true
		return nil
	})
	return found, err
}

// isTaken reports whether something has a name.
func (s *bucket) isTaken(ctx context.Context, key string) (bool, error) {
	found, err := s.hasObject(ctx, key)
	if found || err != nil {
		return found, err
	}
	return s.hasFolder(ctx, key)
}

// mostObjects is how many objects one thing can have, because their lists are in memory. Tests use less.
var mostObjects = queue.MostObjects

// counting reads all objects of a thing, and refuses what cannot be moved.
type counting struct {
	s      *bucket
	path   string                     // for the texts
	prefix string                     // see prefixOf
	to     string                     // the same for the new place, or empty if nobody knows it yet
	moved  func(objects, bytes int64) // can be nil

	found        []stored
	bytes, parts int64
}

// errEnough ends a list before its end.
var errEnough = errors.New("nobody needs the rest")

func (c *counting) run(ctx context.Context) error {
	if !fitsXML(c.to) {
		return refuseForGood(wire.CodeCannotMove, "its new name has a character that cannot be sent to the service, so %q stays; choose another name", c.path)
	}
	isFile, most := !strings.HasSuffix(c.prefix, "/"), 0
	if isFile {
		most = 1
	}
	err := c.s.sized(ctx, c.prefix, most, func(o stored) error {
		if isFile && o.key != c.prefix {
			return nil
		}
		if err := c.check(o); err != nil {
			return err
		}
		c.found = append(c.found, o)
		c.bytes += o.size
		if from := c.s.s3.PartsFrom; from > 0 && o.size >= from {
			_, parts := c.s.partsOf(o.size)
			c.parts += parts + 5 // with those before the first one and after the last one
		}
		if o.isUnsized { // so both places are asked for the size, see measure
			c.parts += 2
		}
		if len(c.found)%manyKeys == 0 && c.moved != nil {
			c.moved(int64(len(c.found)), c.bytes)
		}
		return nil
	})
	if wire.CodeOf(err) == wire.CodeCannotMove && !errors.As(err, new(refusal)) { // the server has no second page
		return certain(err)
	}
	return err
}

// requests returns about how many requests a copy with everything around it takes. For one file that are 15, most of them
// lists.
func (c *counting) requests() int64 {
	n, each := int64(len(c.found)), int64(1)
	if c.s.shared().ignoresSome() {
		each = 4 // a look before each copy and each deletion, and no deletion of many
	}
	return n*each + 7*((n+manyKeys-1)/manyKeys) + c.parts + 7
}

// check returns why an object cannot be moved, and so nothing of the thing.
func (c *counting) check(o stored) error {
	name := o.key[len(c.prefix):]
	path, asStored := c.path, c.path
	if name != "" {
		path, asStored = below(path, c.s.shown(name)), below(path, name)
	}
	if len(c.found) == mostObjects {
		return errTooMany(c.path)
	}
	if err := checkKey(o.key, asStored, c.path); err != nil {
		return err
	}
	switch {
	case len(c.to)+len(name) > longestKey:
		return refuseForGood(wire.CodeCannotMove, "at its new place, %q would have a name of more than the 1,024 bytes that object stores allow, so nothing was moved or deleted; give it or its folder a shorter name", path)
	case o.isArchived():
		return errArchived(path, o.class)
	case strings.Trim(o.etag, `"`) == "":
		return refuseForGood(wire.CodeCannotMove, "this server does not say which content %q has (ETag), so nothing can be moved or deleted here", path)
	}
	return nil
}

func errTooMany(path string) error {
	return refuseForGood(wire.CodeCannotMove, "%q has more than %s files, which is too much for one step; move or delete its folders one after the other", path, queue.Grouped(int64(mostObjects)))
}

// checkKey refuses the key of an object for which all of a thing has to stay. path is that of the object with the name as
// the service has it, because the user needs another program there, and thing that of the thing.
func checkKey(key, path, thing string) error {
	switch {
	case slices.ContainsFunc(strings.Split(key, "/"), func(part string) bool { return part == "." || part == ".." }):
		return refuseForGood(wire.CodeCannotMove, "%q has a name that some programs read as another folder, so %q stays; rename or delete it with another program first", path, thing)
	case !fitsXML(key):
		return refuseForGood(wire.CodeCannotMove, "%q has a name that cannot be sent to the service, so %q stays; rename or delete it with another program first", path, thing)
	}
	return nil
}

func errArchived(path, class string) error {
	return refuseForGood(wire.CodeCannotMove, "%q is archived (%s) and cannot be copied; restore it first with the console of the service", path, class)
}

// fitsXML reports whether a name can be in the body of a request. The library writes others in the place of some
// characters, and would delete something else.
func fitsXML(name string) bool {
	return utf8.ValidString(name) && !strings.ContainsFunc(name, func(c rune) bool {
		return c < ' ' && c != '\t' && c != '\n' && c != '\r' || c == '\uFFFE' || c == '\uFFFF'
	})
}

// some returns "1 file" with one, or "12 files" with many. After that comes how it goes on for each of the two.
func some(count int, one, many string) string {
	return queue.Grouped(int64(count)) + oneOr(count, " file"+one, " files"+many)
}

// oneOr returns the words for one thing or for several.
func oneOr(n int, one, several string) string {
	if n == 1 {
		return one
	}
	return several
}

// CanBeFolder returns why NewFolder can never make a folder with such a name.
func (t *Files) CanBeFolder(ctx context.Context, at wire.Location) error {
	return asRefused(t.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		_, _, err := t.folderAt(ctx, b, at.Path)
		return err
	}))
}

// folderAt is bucketOf for a new folder. The marker has one more character.
func (t *Files) folderAt(ctx context.Context, b *rcl.Backend, path string) (*bucket, string, error) {
	s, key, err := t.bucketOf(ctx, b, path)
	switch {
	case err != nil:
	case len(key) >= longestKey:
		err = refuseForGood(wire.CodeBadRequest, "%q is too long: object stores allow no names of more than 1,024 bytes", path)
	case !fitsXML(key):
		err = refuseForGood(wire.CodeBadRequest, "%q has a character that cannot be sent to the service; choose another name", path)
	}
	return s, key, err
}

// NewFolder makes the marker of a folder in an object store. queue.ErrExists: something has the name.
func (t *Files) NewFolder(ctx context.Context, at wire.Location) error {
	return t.inStore(ctx, at, func(ctx context.Context, s *bucket, key string) error { return s.putFolder(ctx, key+"/") })
}

// inStore makes something new in an object store, if nothing has the name: otherwise the error is queue.ErrExists. What fails before
// put is a queue.Refused, also if nobody waits for the call any more: its context has ended then, and nothing is sent with that. The error is
// errors.ErrUnsupported if the connection is no object store that filebridge can change.
func (t *Files) inStore(ctx context.Context, at wire.Location, put func(ctx context.Context, s *bucket, key string) error) error {
	var isSent atomic.Bool
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		s, key, err := t.folderAt(ctx, b, at.Path)
		if err != nil {
			return err
		}
		// A file and a folder have two keys, so no condition keeps them apart, and not every server keeps one.
		leave, err := t.reserve(ctx, at.Connection, at.Path)
		if err != nil {
			return err
		}
		defer leave()
		isTaken, err := s.isTaken(ctx, key)
		if err != nil {
			return err
		}
		if isTaken {
			return queue.ErrExists
		}
		isSent.Store(true)
		return put(ctx, s, key)
	})
	if errors.Is(err, queue.ErrExists) {
		return queue.ErrExists
	}
	if err = asRefused(err); err != nil && !isSent.Load() && !errors.As(err, new(*queue.Refused)) {
		return &queue.Refused{Err: err}
	}
	return err
}

// Conditions says what the try-out in the bucket of a path has found, and nil if there was none yet.
func (t *Files) Conditions(connection, path string) *bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	store := t.stores[connection]
	if store == nil {
		return nil
	}
	state := store.buckets[store.place(path)]
	if state == nil || !state.get(&state.isTried) {
		return nil
	}
	keeps := !state.ignoresSome()
	return &keeps
}
