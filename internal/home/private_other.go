//go:build !unix

package home

import "os"

// On Windows, access rules come from the parent folder, and the bits of a file mode do not
// show them.

func checkOwner(path string) error {
	_, err := os.Stat(path)
	return err
}

func checkPlace(string) error { return nil }
