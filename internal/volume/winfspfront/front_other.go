//go:build !windows

package winfspfront

import (
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Problem implements volume.Front.
func (f *front) Problem() error {
	return wire.Errorf(wire.CodeMountUnavailable, "WinFsp exists only on Windows")
}

// Mount implements volume.Front.
func (f *front) Mount(volume.View, volume.Mount) (volume.Mounted, error) { return nil, f.Problem() }

// CleanUp implements volume.Front. No engine has ever mounted anything here.
func (f *front) CleanUp(string, uint32) error { return nil }

// Drives implements volume.Lettered.
func (f *front) Drives() (map[string]volume.Drive, error) { return nil, f.Problem() }

// Leads implements volume.Lettered.
func (f *front) Leads(string) string { return "" }

// Notes implements volume.Lettered.
func (f *front) Notes(string) []string { return nil }

// OnNetwork implements volume.Lettered.
func (f *front) OnNetwork(volume.Mounted) string { return "" }

// Abort implements volume.Front.
func (f *front) Abort([]uint32) {}
