//go:build !darwin

package nfsfront

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// other is a computer without the client of macOS. The package is there all the same, so that its tests run everywhere.
type other struct{}

func thisComputer() computer { return other{} }

func (other) problem() error {
	return wire.Errorf(wire.CodeMountUnavailable, "filebridge shows servers as folders with NFS only on a Mac")
}

func (other) table() ([]line, error) { return nil, nil }

func (other) mount(context.Context, string, string, string) (string, error) {
	return "", errors.ErrUnsupported
}

func (other) unmount(string, bool) error { return errors.ErrUnsupported }

func (other) isAlive(int) bool { return false }

func (other) isMine(fs.FileInfo) bool { return false }

func (other) isCovered(*volume.Own) (bool, error) { return false, nil }

func (other) users(string) []wire.Program { return nil }

func (other) isWritten(string) bool { return false }

func (other) hasOpen(writer) bool { return false }

func (other) watch() (wait func(time.Duration), end func()) { return time.Sleep, func() {} }
