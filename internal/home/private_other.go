//go:build !unix && !windows

package home

import "os"

// Nobody has looked at how this system says who can use a folder.

// closeAround is only for Windows. Elsewhere, checkPlace refuses a folder that every user can change.
func closeAround(string) error { return nil }

func shut(dir string) error { return os.Chmod(dir, 0o700) }

func isClosed(string) bool { return false }

func isOpen(string) bool { return false }

func keepsNoModes(string, error) bool { return false }

func checkOwner(path string) error {
	_, err := os.Stat(path)
	return err
}

func checkPlace(string) error { return nil }

func isBusy(error) bool { return false }
