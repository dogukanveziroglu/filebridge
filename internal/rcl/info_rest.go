//go:build unix && !darwin

package rcl

import (
	"syscall"
	"time"
)

func readAt(s *syscall.Stat_t) time.Time { return time.Unix(s.Atim.Unix()) }
