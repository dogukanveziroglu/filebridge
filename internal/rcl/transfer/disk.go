package transfer

import (
	"context"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Folder implements queue.Files.
func (t *Files) Folder(ctx context.Context, at wire.Location) (string, error) {
	mount := ""
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		if mount, err = b.Mount(at.Path); err != nil {
			return err
		}
		if s, key, err := t.bucketOf(ctx, b, at.Path); err == nil { // it can say so without reading the folder
			if found, err := s.hasFolder(ctx, key); found || err != nil {
				return err
			}
		}
		return b.CheckFolder(ctx, at.Path)
	})
	// After any other error, fn may still be running.
	if code := wire.CodeOf(err); err != nil && code != wire.CodePathNotFound && code != wire.CodeNotAFolder {
		return "", err
	}
	return mount, err
}

// HasFolder reports whether there is a folder at a path of an object store: a marker, or anything below the name. For
// everything else the error is errors.ErrUnsupported. Folder finds one at every free name there, because a copy can go to it.
func (t *Files) HasFolder(ctx context.Context, at wire.Location) (bool, error) {
	found := false
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		s, key, err := t.bucketOf(ctx, b, at.Path)
		if err == nil {
			found, err = s.hasFolder(ctx, key)
		} else if wire.CodeOf(err) == wire.CodeBadRequest && at.Path != "" { // a bucket, or the name of none
			if s, _, err = t.bucketOf(ctx, b, at.Path+"/x"); err == nil {
				err = s.list(ctx, "", 1, func(stored) error { return nil })
			}
			if found = err == nil || isForbidden(err); found {
				err = nil
			}
		}
		if serviceCode(err) == "NoSuchBucket" { // every other 404 can be of a gateway whose service is away
			err = nil
		}
		return err
	})
	if errors.As(err, new(refusal)) { // the root of the connection is there, and Relocate says what is in the way
		return true, nil
	}
	if err != nil {
		return false, err // fn may still be running
	}
	return found, nil
}

// IsLocal implements queue.Files.
func (t *Files) IsLocal(at wire.Location) bool { return t.runtime.IsLocal(at.Connection) }

// Has implements queue.Files.
func (t *Files) Has(ctx context.Context, at wire.Location) (bool, error) {
	found := false
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		found, err = b.Has(ctx, at.Path)
		return err
	})
	if err != nil {
		return false, err // fn may still be running
	}
	return found, nil
}
