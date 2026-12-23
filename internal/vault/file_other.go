//go:build !unix

package vault

import (
	"errors"
	"os"
)

// checkPrivate refuses every key file, because the mode of a file on Windows does not show who
// can read it. Windows gets its own source in phase 6.
func checkPrivate(*os.File, string) error {
	return errors.New("key files cannot be used on this system yet, because filebridge cannot check who can read them")
}
