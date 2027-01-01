package transfer

import (
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/sys/windows"
)

// On a disk with FAT, a file that was deleted keeps its name until the last program closes it. Nobody can even look at it then. The things beside
// it go all the same.
func TestEraseBesideWhatIsAboutToGo(t *testing.T) {
	to := localDisk(t)
	for _, name := range []string{"a", "b", "c"} {
		to.write(inTrash+"/"+name, name)
	}
	e := to.things(t, "a", "b", "c")
	open := func(access uint32) windows.Handle {
		t.Helper()
		path, err := windows.UTF16PtrFromString(filepath.Join(to.root, inTrash, "b"))
		if err != nil {
			t.Fatal(err)
		}
		const all = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
		h, err := windows.CreateFile(path, access, all, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	program, h := open(windows.GENERIC_READ), open(windows.DELETE)
	yes := uint32(1)
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, (*byte)(unsafe.Pointer(&yes)), 1); err != nil {
		t.Fatal(err)
	}
	_ = windows.CloseHandle(h)

	n, err := to.erase(t, e)
	n.wantStays(t, "b", wire.CodeInUse)
	delete(n.ended, "b")
	n.wantGone(t, err, "a", "c")
	e.Ask = true
	n, err = to.erase(t, e)
	n.wantGone(t, err, "a", "c")
	if err := windows.CloseHandle(program); err != nil {
		t.Fatal(err)
	}
	e.Ask = false
	n, err = to.erase(t, e)
	n.wantGone(t, err, "a", "b", "c")
}
