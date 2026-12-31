//go:build !linux

package fusefront

import (
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Problem implements volume.Front.
func (f *front) Problem() error {
	return wire.Errorf(wire.CodeMountUnavailable, "filebridge can show servers as folders only on Linux and on a Mac so far")
}

// Mount implements volume.Front.
func (f *front) Mount(volume.View, volume.Mount) (volume.Mounted, error) { return nil, f.Problem() }

// CleanUp implements volume.Front. No engine has ever mounted anything here.
func (f *front) CleanUp(string, uint32) error { return nil }

// Abort implements volume.Front.
func (f *front) Abort([]uint32) {}
