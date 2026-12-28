package acceptance

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

func TestRealServersEndWithTheTests(t *testing.T) {
	for name, s := range realServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testssh.KillTests(t, func(kill func()) {
				s.start(start(t))
				kill()
			})
		})
	}
}
