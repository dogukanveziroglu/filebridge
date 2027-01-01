//go:build unix

package edits

import "os"

// isHeld is for Windows, where a program that only reads a file can keep everybody from deleting it.
func isHeld(string) bool { return false }

// openToRead is for Windows, where whoever reads a file can be in the way of a program.
func openToRead(file string) (*os.File, error) { return os.Open(file) }
