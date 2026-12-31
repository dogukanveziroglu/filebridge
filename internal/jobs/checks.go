package jobs

import (
	"context"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Before implements queue.Checks: "What is looked at right before a step" in the design. The queue calls it behind its gates, so it asks the files
// directly.
func (s *Service) Before(ctx context.Context, key int64) error {
	return errors.ErrUnsupported
}

// After implements queue.Checks. It reads a folder that has just got to the trash.
func (s *Service) After(ctx context.Context, key int64, place wire.Location) error {
	return errors.ErrUnsupported
}
