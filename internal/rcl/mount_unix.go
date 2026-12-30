//go:build unix

package rcl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// mountPoint goes up from a folder as long as it stays on the same device.
func mountPoint(name string) (string, error) {
	device, err := deviceOf(name)
	if err != nil {
		return "", err
	}
	for {
		above := filepath.Dir(name)
		if above == name {
			return name, nil
		}
		other, err := deviceOf(above)
		if err != nil {
			return "", err
		}
		if other != device {
			return name, nil
		}
		name = above
	}
}

// OnOneDisk reports whether two folders of this computer are on the same disk. It is false if nobody can tell.
func OnOneDisk(one, other string) bool {
	first, err := deviceOf(one)
	second, otherErr := deviceOf(other)
	return err == nil && otherErr == nil && first == second
}

// deviceOf looks at a folder from the inside. A disk that is mounted when somebody needs it is
// unmounted after a while, and a question about the path alone does not bring it back: the answer
// is then about the empty place. To get to the dot, the system has to go into the folder, as if
// it was opened, but it need not be allowed to read it. That is often so for the folders above.
func deviceOf(name string) (uint64, error) {
	info, err := os.Stat(name + "/.")
	if errors.Is(err, syscall.ENOTDIR) {
		info, err = os.Stat(name)
	}
	if err != nil {
		return 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("the system does not say on which device %q is", name)
	}
	return uint64(stat.Dev), nil // its type differs from system to system
}
