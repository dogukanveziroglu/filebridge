//go:build !windows

package rcl

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The key file of a service account can be on a disk that does not answer, such as a network mount. A pipe that nobody writes
// to stands for it.
func TestKeyFileOnADeadDisk(t *testing.T) {
	r, _ := testRuntime(t, nil)
	file := filepath.Join(t.TempDir(), "key.json")
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // ends the reads that go on behind the errors
		for range 20 {
			if fd, err := syscall.Open(file, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				syscall.Close(fd)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	options := map[string]string{"service_account_file": file}
	s := begin(t, r, nil, store.Connection{Type: "drive", Options: options}, false)
	s.answer("false")
	s.must(wire.DraftDone)
	r.limits.call = 200 * time.Millisecond
	_, err := s.Result()
	wantCode(t, err, wire.CodeRemoteTimeout)

	_, err = r.SetupAgain(t.Context(), store.Connection{ID: "c_1", Type: "drive", Options: options}, nil)
	wantCode(t, err, wire.CodeRemoteTimeout)
}
