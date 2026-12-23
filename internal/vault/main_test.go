package vault

import (
	"os"
	"testing"
)

// insideBus is set in the process that runs on a private bus with a real keyring.
const insideBus = "FILEBRIDGE_TEST_INSIDE_BUS"

func TestMain(m *testing.M) {
	if os.Getenv(insideBus) == "" {
		// No test may reach the vault of the user, not even by mistake. Without any address,
		// the bus of the user would be found in another way.
		os.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/filebridge-test")
	}
	os.Exit(m.Run())
}
