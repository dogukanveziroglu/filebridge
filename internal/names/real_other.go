//go:build !windows

package names

import "path/filepath"

// RealPath returns the path of something on this computer without links. It has to be there.
func RealPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
