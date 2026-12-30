//go:build !unix && !windows

package home

import "os"

// Nobody has looked at how this system says who can use a folder.

func shut(dir string) error { return os.Chmod(dir, 0o700) }

func isClosed(string) bool { return false }

func checkOwner(path string) error {
	_, err := os.Stat(path)
	return err
}

func checkPlace(string) error { return nil }
