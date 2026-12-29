package transfer

import (
	"context"
	"errors"
	"math"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/sftp"
)

// Space implements volume.Files.
func (t *Files) Space(ctx context.Context, at wire.Location) (wire.Space, error) {
	var space wire.Space
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		return b.AskAgain(ctx, func() (err error) {
			space, err = spaceOf(ctx, b, at.Path)
			return err
		})
	})
	if err != nil {
		return wire.Space{}, err // fn may still be running
	}
	return space, nil
}

func spaceOf(ctx context.Context, b *rcl.Backend, path string) (space wire.Space, err error) {
	if _, ok := b.Fs.(*sftp.Fs); ok {
		// rclone asks about the root of the connection, and other folders can be on other disks.
		if isKnown, err := spaceOnSFTP(ctx, b, path, &space); isKnown || err != nil {
			return space, err
		}
	}
	about := b.Fs.Features().About
	if about == nil {
		return space, nil
	}
	usage, err := about(ctx)
	if err != nil {
		if b.HasAnswered(err) {
			return space, nil // most servers do not know it
		}
		return space, err
	}
	if usage.Total != nil && *usage.Total < 0 {
		usage.Total = nil // webdav adds two numbers of the server, and one that has no limit can send the largest that there is
	}
	space = wire.Space{Total: usage.Total, Free: usage.Free}
	if space.Free == nil && usage.Total != nil && usage.Used != nil {
		free := max(0, *usage.Total-*usage.Used) // a quota can have become smaller
		space.Free = &free
	}
	return space, nil
}

// spaceOnSFTP asks for the disk that has a folder. isKnown is false if the server has no such request.
func spaceOnSFTP(ctx context.Context, b *rcl.Backend, path string, space *wire.Space) (isKnown bool, err error) {
	err = b.WithOwnSFTP(ctx, func(c *pkgsftp.Client, at func(string) string) error {
		if _, isKnown = c.HasExtension("statvfs@openssh.com"); !isKnown {
			return nil
		}
		disk, err := c.StatVFS(at(path))
		if status := (*pkgsftp.StatusError)(nil); errors.As(err, &status) && status.FxCode() == pkgsftp.ErrSSHFxOpUnsupported {
			isKnown = false
			return nil
		} else if err != nil {
			return err
		}
		total, free := bytesIn(disk.Blocks, disk.Frsize), bytesIn(disk.Bavail, disk.Frsize)
		if total != nil && free != nil {
			*space = wire.Space{Total: total, Free: free}
		}
		return nil
	})
	return isKnown, err
}

// bytesIn returns nil if the blocks have no size, or if they are more bytes than fit into the number: a server can send anything.
func bytesIn(blocks, size uint64) *int64 {
	if size == 0 || blocks > math.MaxInt64/size {
		return nil
	}
	bytes := int64(blocks * size)
	return &bytes
}
