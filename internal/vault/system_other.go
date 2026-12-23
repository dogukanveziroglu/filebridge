//go:build !linux && !darwin

package vault

// System returns the vault of this system, or nil if it has none. Windows gets one in phase 6.
func System() Source { return nil }
