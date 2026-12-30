//go:build !windows

package testaccess

import "os"

func shut(folder string) error { return os.Chmod(folder, 0o500) }

func unshut(folder string) error { return os.Chmod(folder, 0o700) }
