package queue

import (
	"context"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (f *fakeFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return f.Stat(ctx, at)
}

func (f *fakeFiles) Move(ctx context.Context, m Move) error { return ErrCannotMove }

func (f *fakeFiles) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	return "", errors.ErrUnsupported
}

func (f *fakeFiles) Tidy(ctx context.Context, at wire.Location) {}
