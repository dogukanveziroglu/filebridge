//go:build !unix && !windows

package vault

import (
	"errors"
	"os"
)

// checkPrivate refuses every key file, because nobody has looked at how this system says who can read one.
func checkPrivate(*os.File, string) error {
	return errors.New("key files cannot be used on this system yet, because filebridge cannot check who can read them")
}
