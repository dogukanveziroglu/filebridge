package transfer

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A folder in which a program has a file open cannot be moved, and Windows only says that access is denied. People hear both reasons that this can have,
// and nothing has changed.
func TestMoveAFolderWithAnOpenFile(t *testing.T) {
	to := localDisk(t)
	to.write("folder/sub/a.txt", "a")
	open, err := os.Open(filepath.Join(to.root, "folder", "sub", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	files := New(runtime)
	move := queue.Move{Item: "withopenfile", Connection: to.id, From: "folder", To: "other", Kind: wire.Folder}
	err = files.Move(t.Context(), move)
	if wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), "perhaps a program has something in it open") {
		t.Errorf("while a program has it open: %v", err)
	}
	to.wantFile(t, "folder/sub/a.txt", "a")
	if err := open.Close(); err != nil {
		t.Fatal(err)
	}
	if err := files.Move(t.Context(), move); err != nil {
		t.Errorf("once it is closed: %v", err)
	}
	to.wantFile(t, "other/sub/a.txt", "a")
}

// What Go says about a number of Windows does not count where it means less: a server that does not answer can have renamed the thing.
func TestVerdictAboutADiskOfWindows(t *testing.T) {
	for number, want := range map[syscall.Errno]verdict{
		2: refused, 3: refused, 5: refused, // there is nothing, or nobody may
		32: busy, 80: taken, 183: taken, 145: taken, 17: impossible, 112: refused, 53: unclear, 64: unclear,
	} {
		if got := diskVerdict(&os.LinkError{Op: "rename", Err: &fs.PathError{Err: number}}); got != want {
			t.Errorf("%d (%v): got %v, want %v", number, number, got, want)
		}
	}
}
