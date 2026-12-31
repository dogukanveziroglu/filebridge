package jobs

import (
	"context"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// working is what the work of all runs shares, such as who waits for the end of a part.
type working struct{}

// work gives the open entries of a plan to the queue, in the order of the design, and takes the results of each part, until nothing is left to do.
// A part is made in the transaction that marks its rows as given.
func (s *Service) work(ctx context.Context, run int64) error {
	return errors.ErrUnsupported
}

// takeBack cancels the parts of a run, waits until nothing of them is at work any more, and puts what was not done back into the plan.
func (s *Service) takeBack(ctx context.Context, run int64) error {
	return errors.ErrUnsupported
}

// partChanged is called after a transfer of the queue has changed, also for those that are no part. It must not wait. Open subscribes it.
func (s *Service) partChanged(t wire.Transfer) {}
