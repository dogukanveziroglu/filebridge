//go:build !linux && !darwin && !windows

package rcl

import (
	"context"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func chmodItself(string, uint32) error { return errors.ErrUnsupported }

// TrashOnDisk does not exist here: nobody has looked at how this system tells links and disks from folders.
type TrashOnDisk struct{}

// OpenTrash always returns errors.ErrUnsupported.
func (b *Backend) OpenTrash(string, int) (*TrashOnDisk, error) { return nil, errors.ErrUnsupported }

// Close does nothing.
func (*TrashOnDisk) Close() {}

// Look always returns errors.ErrUnsupported.
func (*TrashOnDisk) Look(string) (wire.Entry, error) { return wire.Entry{}, errors.ErrUnsupported }

// IsLink always returns errors.ErrUnsupported.
func (*TrashOnDisk) IsLink(string) (bool, error) { return false, errors.ErrUnsupported }

// Check always returns errors.ErrUnsupported.
func (*TrashOnDisk) Check() error { return errors.ErrUnsupported }

// Flush always returns errors.ErrUnsupported.
func (*TrashOnDisk) Flush() error { return errors.ErrUnsupported }

// Erase always returns errors.ErrUnsupported.
func (*TrashOnDisk) Erase(context.Context, string, func() bool, func(int64)) (partly bool, stays, err error) {
	return false, nil, errors.ErrUnsupported
}
