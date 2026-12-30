package names

import (
	"io/fs"
	"os"
)

// IsLink reports whether something on this computer leads to another place: a symbolic link, or a junction of Windows, which every home folder
// there has. mode is what os.Lstat says of it. Go calls a junction irregular, as it does other things that are no links.
func IsLink(path string, mode fs.FileMode) bool {
	if mode&fs.ModeIrregular == 0 {
		return mode&fs.ModeSymlink != 0
	}
	target, err := os.Readlink(path)
	return err == nil && target != ""
}
