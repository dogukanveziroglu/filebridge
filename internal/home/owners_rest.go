//go:build !darwin

package home

// ignoresOwners is only for macOS. Tests change it.
var ignoresOwners = func(string) bool { return false }
