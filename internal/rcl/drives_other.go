//go:build !windows

package rcl

// drivesOfSystem returns nil: everything on this computer is below one root folder.
func drivesOfSystem() Drives { return nil }
