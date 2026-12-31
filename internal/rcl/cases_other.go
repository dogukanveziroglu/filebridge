//go:build !linux

package rcl

// isOnDiskWithoutCase is no: rclone knows it of macOS and Windows, and nobody has looked at the others.
func isOnDiskWithoutCase(string) bool { return false }
