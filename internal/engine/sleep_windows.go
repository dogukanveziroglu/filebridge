package engine

import (
	"context"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// connectLogin only notices sleep. Windows does not wait for programs before it, and a program that waits for the engine does not keep it awake.
func connectLogin(ctx context.Context) (loginManager, error) {
	n, err := noticeNaps(ctx, asleep)
	if err != nil {
		return nil, err // and no manager at all, not even one that is nil
	}
	return n, nil
}

var awakeTime = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryUnbiasedInterruptTime")

// asleep returns how long the computer has slept since its start: one clock goes on meanwhile, and the other one does not.
func asleep() (time.Duration, error) {
	if err := awakeTime.Find(); err != nil {
		return 0, err
	}
	var awake uint64 // in steps of 100 nanoseconds
	if ok, _, err := awakeTime.Call(uintptr(unsafe.Pointer(&awake))); ok == 0 {
		return 0, err
	}
	return windows.DurationSinceBoot() - time.Duration(awake)*100, nil
}
