package testssh

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// NeedMounts skips a test that shows a volume where its mount would be one of the user. It may mount only in a namespace of its own, or in
// the CI, where a part runs without one, see scripts/test.sh.
func NeedMounts(t *testing.T) {
	t.Helper()
	users, _ := os.ReadFile("/proc/self/uid_map")
	ids := strings.Fields(string(users))
	isAlone := os.Getuid() == 0 && len(ids) == 3 && ids[2] == "1"
	if runtime.GOOS == "darwin" && os.Getenv("FILEBRIDGE_TEST_MOUNTS") == "" {
		t.Skip("this test mounts something for a moment. If you want that, set FILEBRIDGE_TEST_MOUNTS=1")
	}
	if !isAlone && os.Getenv("FILEBRIDGE_TEST_MOUNTS") == "" {
		t.Skip("this test mounts something. Run it with: go test -exec \"$PWD/scripts/alone.sh unshare -Urm\"")
	}
}
