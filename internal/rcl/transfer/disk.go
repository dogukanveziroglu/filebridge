package transfer

import (
	"context"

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
		return b.CheckFolder(ctx, at.Path)
	})
	// After any other error, fn may still be running.
	if code := wire.CodeOf(err); err != nil && code != wire.CodePathNotFound && code != wire.CodeNotAFolder {
		return "", err
	}
	return mount, err
}

// IsLocal implements queue.Files.
func (t *Files) IsLocal(connection string) bool { return t.runtime.IsLocal(connection) }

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
