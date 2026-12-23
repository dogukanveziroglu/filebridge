package transfer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"

	"github.com/rclone/rclone/fs/object"
)

// markText is for a user who opens the file. It is not empty because some services refuse that.
const markText = "filebridge copies into this folder and knows it again by this file. It deletes the file at the end.\n"

// Mark implements queue.Files.
func (t *Files) Mark(ctx context.Context, u queue.Upload) error {
	return t.runtime.Use(ctx, []string{u.Target.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
		return t.alone(ctx, b[0], u, func(u queue.Upload, _ *item) error {
			to, name := b[0], partial(u)
			if ctx.Err() != nil {
				return context.Cause(ctx) // Discard may have been here already
			}
			if to.IsDirect() {
				return errors.ErrUnsupported
			}
			// Otherwise rclone would make it, also on the disk below one that is not mounted.
			if err := to.CheckFolder(ctx, folderOf(name)); err != nil {
				return err
			}
			info := object.NewStaticObjectInfo(name, time.Now(), int64(len(markText)), true, nil, nil)
			if _, err := to.Fs.Put(ctx, strings.NewReader(markText), info); err != nil {
				return err
			}
			// Without it after a power failure, the queue would take the disk for another one.
			return errors.Join(to.Flush(name), to.Flush(folderOf(name)))
		})
	})
}
