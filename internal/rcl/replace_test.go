package rcl

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Whoever reads a file in a call that would end soon gets more time, for each part of it. Afterwards the short
// limit counts again.
func TestReading(t *testing.T) {
	withMoreTime(t, 100*time.Millisecond, func(t *testing.T, limit time.Duration) error { // to begin with the file needs a part of it
		r, s := testRuntime(t, func(l *limits) { l.call, l.transfer = limit, time.Hour })
		trustedServer(t, s, "c_1", testssh.Config{})
		openInTime(t, r, "c_1")
		if err := r.UseSoon(t.Context(), "c_1", func(ctx context.Context, _ *Backend) error {
			long := r.Reading(ctx)
			for range 3 {
				time.Sleep(3 * limit)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				Progress(long)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("while a file is read: %w", err)
		}
		err := r.UseSoon(t.Context(), "c_1", func(ctx context.Context, _ *Backend) error {
			Progress(r.Reading(ctx))
			Progress(ctx)
			<-ctx.Done()
			return ctx.Err()
		})
		wantCode(t, err, wire.CodeRemoteTimeout)
		return nil
	})
}
