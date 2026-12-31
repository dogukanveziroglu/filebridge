//go:build !linux && !darwin && !windows

package vault

// System returns the vault of this system, or nil if it has none.
func System(string) Source { return nil }
