package transfer

import (
	"context"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Look implements queue.Files.
func (t *Files) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return t.Stat(ctx, at)
}

// Move implements queue.Files.
func (t *Files) Move(ctx context.Context, m queue.Move) error {
	return queue.ErrCannotMove
}

// TrashFolder implements queue.Files.
func (t *Files) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	return "", errors.ErrUnsupported
}

// Tidy implements queue.Files.
func (t *Files) Tidy(ctx context.Context, at wire.Location) {}
