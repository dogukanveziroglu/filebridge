package transfer

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

func TestFTPServersEndWithTheTests(t *testing.T) {
	for kind := range ftpKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			testssh.KillTests(t, func(kill func()) {
				realFTP(t, kind, "")
				kill()
			})
		})
	}
}

func TestApacheEndsWithTheTests(t *testing.T) {
	testssh.KillTests(t, func(kill func()) {
		realApache(t)
		kill()
	})
}
