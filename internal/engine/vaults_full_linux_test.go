package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The trash is mostly emptied because a disk is full. An erase writes down what it has seen before it begins, and can do without that where there is no room.
func TestEmptyTheTrashOnAFullDisk(t *testing.T) {
	if !withDisks(t) {
		return
	}
	c, root := newClientOf(t), t.TempDir()
	if err := syscall.Mount("tmpfs", root, "tmpfs", 0, "size=4m"); err != nil {
		t.Skipf("no disk can be mounted: %v", err)
	}
	t.Cleanup(func() { syscall.Unmount(root, syscall.MNT_DETACH) })
	at := c.vaultIn(root, map[string]string{"big/film": strings.Repeat("x", 1<<20), "big/deep/file": "x", "stays": "x"})
	c.finished("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at("big"))})
	f, err := os.Create(filepath.Join(root, "other"))
	if err != nil {
		t.Fatal(err)
	}
	for err == nil {
		_, err = f.Write(make([]byte, 4096))
	}
	if err := f.Close(); err != nil && !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	if tr := c.waitsFor(c.emptiesTrash(at("").Connection), "the erase", isOver); tr.Files.Done != 1 {
		var trash wire.Trash
		c.wants("the trash", c.ask("GET", "/v1/trash?connection="+at("").Connection, nil, &trash, false), "")
		t.Errorf("on a full disk, it ends with %+v, %+v", tr.Files, trash.Entries)
	}
	if places, _ := filepath.Glob(filepath.Join(root, "d", "*", "*")); len(places) != 1 {
		t.Errorf("there are %d places", len(places))
	}
}
