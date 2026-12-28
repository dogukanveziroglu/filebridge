package acceptance

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// The browser ends with the tests, and so does everything between it and them; ui/e2e/killed.spec.ts.
func TestKilledInBrowser(t *testing.T) {
	needBrowser(t)
	testssh.KillTests(t, func(kill func()) {
		startScreens(t).browse("killed", map[string]func() any{"kill": func() any { kill(); return nil }})
	})
}
