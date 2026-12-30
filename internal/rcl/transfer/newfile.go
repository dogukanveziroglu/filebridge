package transfer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/object"
)

// NewFile implements queue.Files. Nobody can see an empty file half-written, so it goes directly to its name where the disk or the
// server refuses a name that something has.
func (t *Files) NewFile(ctx context.Context, at wire.Location, content []byte) (wire.Entry, error) {
	if len(content) > 0 {
		return t.newFile(ctx, at, content, t.uploadNew(ctx, at, content))
	}
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		leave, err := t.reserve(ctx, at.Connection, at.Path)
		if err != nil {
			return err
		}
		defer leave()
		if err := mayBeNew(b, at.Path); err != nil {
			return err
		}
		if err = b.MakeEmpty(ctx, at.Path); errors.Is(err, os.ErrExist) {
			return queue.ErrExists
		}
		return err
	})
	if errors.Is(err, errors.ErrUnsupported) {
		err = t.inStore(ctx, at, func(ctx context.Context, s *bucket, key string) error {
			kind := fs.MimeTypeFromName(at.Path)
			s.class = s.s3.Class
			_, err := s.put(ctx, key, kind, nil, true)
			if isUnknown(err) { // some servers refuse the condition, and that can have taken a while
				if isTaken, err := s.isTaken(ctx, key); err != nil {
					return err
				} else if isTaken {
					return queue.ErrExists
				}
				_, err = s.put(ctx, key, kind, nil, false)
			}
			if outcomeOf(err) == isUnmet {
				return queue.ErrExists
			}
			return err
		})
	}
	if errors.Is(err, errors.ErrUnsupported) {
		err = t.uploadNew(ctx, at, nil)
	}
	return t.newFile(ctx, at, nil, err)
}

// isFolder reports whether something in a bucket is below a name. No condition says that, because a file and a folder have two keys, see
// inStore. For everything else it is false: there the server refuses such a name, or the caller of NewFile has seen the list.
func (t *Files) isFolder(ctx context.Context, b *rcl.Backend, path string) (bool, error) {
	s, key, err := t.bucketOf(ctx, b, path)
	switch {
	case err == nil:
		return s.hasFolder(ctx, key)
	case errors.Is(err, errors.ErrUnsupported):
		return false, nil
	case !errors.As(err, new(refusal)):
		return false, err
	}
	entries, err := b.List(ctx, path) // an option is in the way of what filebridge asks itself, and not of an upload
	if errors.Is(err, fs.ErrorDirNotFound) {
		return false, nil
	}
	return len(entries) > 0, err
}

// newFile returns what NewFile has made, or the error that it has got.
func (t *Files) newFile(ctx context.Context, at wire.Location, content []byte, err error) (wire.Entry, error) {
	if err != nil {
		return wire.Entry{}, plain(err)
	}
	var made wire.Entry
	err = t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		_, made, err = b.Find(ctx, at.Path)
		return err
	})
	switch {
	case err == nil:
		return made, nil
	case wire.CodeOf(err) == wire.CodePathNotFound:
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "the server has reported no problem, but the file %q is not there", at.Path)
	}
	// It is there, and only nobody knows its time.
	return wire.Entry{Name: at.Path[strings.LastIndex(at.Path, "/")+1:], Path: at.Path, Kind: wire.File, Size: new(int64(len(content)))}, nil
}

// cleansUpFor is how long uploadNew tries to delete what is left after a failure.
const cleansUpFor = 30 * time.Second

// uploadNew is NewFile where a server would replace what has the name, or the file could be seen half-written. It does what Upload and
// Commit do for a copy of a file with this content, with everything that keeps them from that.
func (t *Files) uploadNew(ctx context.Context, at wire.Location, content []byte) error {
	u := queue.Upload{Item: strings.ToLower(rand.Text()), Target: at}
	return t.runtime.Use(ctx, []string{at.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		defer func() { // nobody asks for this id again, also if the caller has given up
			t.mu.Lock()
			defer t.mu.Unlock()
			delete(t.items, u.Item)
		}()
		return t.alone(ctx, b[0], u, func(u queue.Upload, i *item) (err error) {
			to, name := b[0], u.Target.Path
			if !hasVirtualFolders(to) { // see upload
				if err := to.CheckFolder(ctx, folderOf(name)); err != nil {
					return err
				}
			}
			leave, err := t.reserve(ctx, at.Connection, name) // before the look, because not every store refuses a name in use
			if err != nil {
				return err
			}
			defer leave()
			if taken, err := holder(ctx, to, name); err != nil {
				return err
			} else if taken != nil {
				return queue.ErrExists
			}
			if isTaken, err := t.isFolder(ctx, to, name); err != nil {
				return err
			} else if isTaken {
				return queue.ErrExists
			}
			src := newSource(ctx, object.NewMemoryObject(name, time.Now(), content), to, u.Item)
			if len(content) > 0 { // that of an encrypted file, and its name can say what is in it
				src.hidden, src.kind = true, unknownKind
			}
			if to.IsDirect() {
				// Whatever happens after that, a file with the name and this content is what the caller wants.
				defer i.forget()
				_, err = put(ctx, to, src, name, "", 0, true, i, func(queue.Progress) {})
				return err
			}
			defer func() {
				i.settle()
				if err == nil {
					return
				}
				// The temporary file goes also if the caller does not wait any more.
				own, cancel := t.runtime.Outlive(ctx)
				defer cancel()
				own, end := context.WithTimeout(own, cleansUpFor)
				defer end()
				if err := discard(own, to, u, i, nil); err != nil {
					fs.Errorf(to.Fs, "Cannot delete the temporary file of a new one: %v", err)
				}
			}()
			if _, err = put(ctx, to, src, partial(u), "", 0, false, i, func(queue.Progress) {}); err != nil {
				return err
			}
			if err = to.Flush(partial(u)); err != nil { // half a head is a file that nobody can open
				return err
			}
			if i.isKnown = true; len(content) == 0 { // otherwise commit reads it back
				i.proven = wallClock()
			}
			err = t.commit(ctx, to, u, queue.Receipt{Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content))}, i)
			if wire.CodeOf(err) == wire.CodeChanged { // somebody has written into it, or it is theirs
				return queue.ErrExists
			}
			if err == nil {
				err = to.Flush(folderOf(name))
			}
			return err
		})
	})
}
