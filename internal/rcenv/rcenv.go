// Package rcenv removes rclone's variables from the environment before rclone is
// initialised. Import it for this side effect first in every program and test
// binary that links rclone. See docs/design/engine.md, section 4, "Environment".
//
// It must import nothing but os and strings. Go initialises packages that are ready in
// the order of their import paths, and this one sorts before github.com/rclone, so with
// these two imports it always runs first. A test in internal/rcl protects this.
package rcenv

import (
	"os"
	"strings"
)

// UserConfig is what the user has set RCLONE_CONFIG to: the path of a configuration of rclone, or
// "". It is only for the command that takes connections over from there. The rclone inside of this
// program never reads that file.
var UserConfig string

func init() {
	UserConfig = os.Getenv("RCLONE_CONFIG")
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if unwanted(name) {
			_ = os.Unsetenv(name)
		}
	}
	// Without this, rclone creates ~/.config/rclone as soon as it is imported.
	_ = os.Setenv("RCLONE_CONFIG", os.DevNull)
}

// unwanted ignores case because Windows does.
func unwanted(name string) bool {
	name = strings.ToUpper(name)
	return strings.HasPrefix(name, "RCLONE_") ||
		strings.HasPrefix(name, "_RCLONE_") ||
		// Allows a Google credential file to run a program.
		name == "GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES"
}
