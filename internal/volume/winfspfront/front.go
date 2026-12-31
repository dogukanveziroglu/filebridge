// Package winfspfront shows volumes as drives of Windows, with the driver WinFsp. It exists on every system, and works on Windows. See
// docs/design/volumes.md, section 13.
//
// WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos, https://github.com/winfsp/winfsp
package winfspfront

import (
	"log/slog"
	"os"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// front implements volume.Front.
type front struct {
	log *slog.Logger

	// Tests change these.
	every   time.Duration // between two looks at whether the drive is still there
	busyFor time.Duration // for so long an unmount waits for programs that are just about to end
	self    uint32        // the process of the engine, which must never wait for its own drive
}

var (
	_ volume.Front    = (*front)(nil)
	_ volume.Limited  = (*front)(nil)
	_ volume.Lettered = (*front)(nil)
)

// MayWrite implements volume.Limited.
func (f *front) MayWrite() error {
	return wire.Errorf(wire.CodeCannotWrite, "On Windows, programs can only read in such a drive so far, and not save there")
}

// ClosesFiles implements volume.Limited.
func (f *front) ClosesFiles() bool { return true }

// MakesFolders implements volume.Limited. There are none.
func (f *front) MakesFolders() bool { return false }

// New returns the front of this system.
func New(logger *slog.Logger) volume.Front { return newFront(logger) }

func newFront(logger *slog.Logger) *front {
	return &front{log: logger, every: 5 * time.Second, busyFor: time.Second, self: uint32(os.Getpid())}
}
