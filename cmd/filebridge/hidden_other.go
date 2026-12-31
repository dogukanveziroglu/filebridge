//go:build !windows

package main

import "io/fs"

// isHidden is only for Windows. Everywhere else, the shell looks for the names.
func isHidden(fs.FileInfo) bool { return false }
