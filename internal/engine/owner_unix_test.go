//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Only the owner can open a closed folder, so an erase leaves what is in one of somebody else, and nobody has to know
// what that is.
func TestEraseWithAClosedFolderOfOthers(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("for root there are no closed folders")
	}
	d := newDisk(t)
	thing := filepath.Join(d.folder, "thing")
	closed := filepath.Join(thing, "closed")
	if err := os.MkdirAll(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		euid = os.Geteuid
		_ = os.Chmod(closed, 0o700)
	})
	now, err := d.files.look()
	if err != nil {
		t.Fatal(err)
	}
	for _, isOwn := range []bool{true, false} {
		if !isOwn {
			euid = func() int { return os.Geteuid() + 1 }
		}
		if isOfOthers(closed) == isOwn {
			t.Fatalf("own %t: the folder has the wrong owner, so the test tests nothing", isOwn)
		}
		if err := now.mayErase(t.Context(), thing); (wire.CodeOf(err) == wire.CodeBadRequest) != isOwn || err == nil == isOwn {
			t.Errorf("own %t: %v", isOwn, err)
		}
	}
}
