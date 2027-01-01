package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// trapFront puts a symbolic link at the mount point. A list obtained from the volume table sees a folder there.
func TestListAboveAMount(t *testing.T) {
	n := newShownNAS(t)
	folder := filepath.Join(n.home, "filebridge")
	if err := os.WriteFile(filepath.Join(folder, "report"), []byte("2027"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("NAS/a.txt", filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("filebridge", filepath.Join(n.home, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, parent := range []string{"filebridge", "alias"} {
		at := n.here(parent).Path
		l, err := n.Files(t.Context(), wire.LocalID, at)
		if err != nil || !l.Complete || len(l.Entries) != 3 {
			t.Fatalf("the folder above the volume: %+v, %v", l, err)
		}
		mount, link, file := l.Entries[0], l.Entries[1], l.Entries[2]
		if mount.Name != "NAS" || mount.Kind != wire.Folder || mount.Path != at+"/NAS" || mount.MTime != nil {
			t.Errorf("the engine asked its own mount: %+v", mount)
		}
		if link.Name != "link" || link.Kind != wire.Link || file.Name != "report" || file.Kind != wire.File ||
			file.Size == nil || *file.Size != 4 || file.MTime == nil || file.Mode != 0o600 {
			t.Errorf("the neighbours of the mount changed: %+v, %+v", link, file)
		}
	}
}
