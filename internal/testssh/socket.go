package testssh

import (
	"os"
	"path/filepath"
	"testing"
)

// Socket returns a path for a socket of a test, such as that of an SSH agent. It is short: the path of a socket has room for only 103
// bytes on macOS, and the folder that a test gets for itself has its name in it.
func Socket(t testing.TB) string {
	t.Helper()
	folder, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	return filepath.Join(folder, "s")
}
