//go:build !windows

package rcl

// longName is only for Windows. Nothing has a second name elsewhere.
func longName(string) string { return "" }
