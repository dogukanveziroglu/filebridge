// Package fusefront shows volumes with FUSE. It exists on every system, and works on Linux. See docs/design/volumes.md, section 5.
package fusefront

import (
	"log/slog"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// front implements volume.Front.
type front struct {
	log *slog.Logger

	// Tests change these.
	limit  time.Duration // for a mount, an unmount and everything else that asks the system
	every  time.Duration // between two looks into the table of mounts
	quiet  time.Duration // for so long nobody has asked about a folder whose names the kernel is told to forget
	atMost int64         // how many names the kernel remembers of one volume
	pause  time.Duration // after one count of these, which costs time

	mu    sync.Mutex
	found string // the program that mounts, once somebody has found it
}

// New returns the front of this system.
func New(logger *slog.Logger) volume.Front { return newFront(logger) }

func newFront(logger *slog.Logger) *front {
	return &front{log: logger, limit: 10 * time.Second, every: 5 * time.Second, quiet: time.Minute, atMost: 200_000, pause: 15 * time.Second}
}
