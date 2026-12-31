package engine

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

// connectLogin finds out about a sleep from two clocks: one of them stands still meanwhile.
func connectLogin(ctx context.Context) (loginManager, error) {
	n, err := noticeNaps(ctx, asleep)
	if err != nil {
		return nil, err // and no manager at all, not even one that is nil
	}
	return n, nil
}

// asleep is for how long this Mac has slept since its start.
func asleep() (time.Duration, error) {
	var all, awake unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_UPTIME_RAW, &awake); err != nil {
		return 0, err
	}
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &all); err != nil {
		return 0, err
	}
	return time.Duration(all.Nano() - awake.Nano()), nil
}
