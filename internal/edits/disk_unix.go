//go:build unix

package edits

import "os"

// openToRead is for Windows, where whoever reads a file can be in the way of a program.
func openToRead(file string) (*os.File, error) { return os.Open(file) }
