package transfer

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
)

// hasDevices says that this computer keeps some names for devices, see names.IsDevice. Tests change it.
var hasDevices = names.HasDrives

// mayBeNew refuses the last name of a path if this computer keeps that for a device. rclone could make such a file, but hardly any other
// program could open or delete it. There is no replacement for these names, as there is for a ?, so nobody would find the file again.
// What is there already can be read, copied and moved.
func mayBeNew(b *rcl.Backend, path string) error {
	if _, isLocal := b.Fs.(*local.Fs); !isLocal || !hasDevices || !names.IsDevice(nameOf(path)) {
		return nil
	}
	return refuse(wire.CodeBadRequest, "nothing on this computer can be called %q, because Windows keeps that name for a device", nameOf(path))
}

// mayBePut is mayBeNew for a file and for the folders above it that are not there. Nobody could make those, and otherwise the file would only
// say that its folder is gone.
func mayBePut(ctx context.Context, b *rcl.Backend, path string) error {
	err := mayBeNew(b, path)
	for dir := folderOf(path); err == nil && dir != ""; dir = folderOf(dir) {
		if err = mayBeNew(b, dir); err != nil {
			if _, lookErr := b.Look(ctx, dir); wire.CodeOf(lookErr) != wire.CodePathNotFound {
				err = nil
			}
		}
	}
	return err
}

// hasShortNames is true for a disk of Windows, see rcl.Backend.CheckShort.
func hasShortNames(b *rcl.Backend) bool {
	_, isLocal := b.Fs.(*local.Fs)
	return isLocal && names.HasDrives
}
