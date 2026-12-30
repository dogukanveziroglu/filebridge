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
func (t *Files) NewFile(ctx context.Context, at wire.Location) (wire.Entry, error) {
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		leave, err := t.reserve(ctx, at.Connection, at.Path)
		if err != nil {
			return err
		}
		defer leave()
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
		err = t.uploadEmpty(ctx, at)
	}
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
	return wire.Entry{Name: at.Path[strings.LastIndex(at.Path, "/")+1:], Path: at.Path, Kind: wire.File, Size: new(int64)}, nil
}

// cleansUpFor is how long uploadEmpty tries to delete what is left after a failure.
const cleansUpFor = 30 * time.Second

// uploadEmpty is NewFile where a server would replace what has the name. It does what Upload and Commit do for a copy of an
// empty file, with everything that keeps them from that.
func (t *Files) uploadEmpty(ctx context.Context, at wire.Location) error {
	u := queue.Upload{Item: rand.Text(), Target: at}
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
			src := newSource(ctx, object.NewMemoryObject(name, time.Now(), nil), to, u.Item)
			if to.IsDirect() {
				// Whatever happens after that, an empty file with the name is what the caller wants.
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
			i.proven, i.isKnown = wallClock(), true
			err = t.commit(ctx, to, u, queue.Receipt{SHA256: emptyProof}, i)
			if wire.CodeOf(err) == wire.CodeChanged { // no server can damage an empty file, so somebody has written into it, or it is theirs
				return queue.ErrExists
			}
			return err
		})
	})
}

// emptyProof is the proof of a file without content.
var emptyProof = fmt.Sprintf("%x", sha256.Sum256(nil))
