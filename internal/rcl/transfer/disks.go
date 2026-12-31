package transfer

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Disks implements queue.Files.
func (t *Files) Disks(ctx context.Context, at wire.Location) ([]queue.Disk, error) {
	if !t.IsLocal(at) {
		return nil, nil
	}
	var found []rcl.Disk
	err := t.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		found, err = b.Disks(ctx, at.Path)
		return err
	})
	if err != nil {
		return nil, err // fn may still be running
	}
	disks := make([]queue.Disk, len(found))
	for i, disk := range found {
		disks[i] = queue.Disk{Inside: disk.Inside, ID: disk.ID, Vague: disk.Vague}
	}
	return disks, nil
}
