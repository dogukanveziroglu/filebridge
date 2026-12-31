package rcl

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// watchedFile notes the mode of a file on the disk after each step.
type watchedFile struct {
	openedOnDisk
	t    *testing.T
	seen fs.FileMode // all bits that it ever had
}

func (w *watchedFile) mode() fs.FileMode {
	info, err := w.Stat()
	if err != nil {
		w.t.Fatal(err)
	}
	return info.Mode()
}

func (w *watchedFile) chmod(mode fs.FileMode) error {
	err := w.openedOnDisk.chmod(mode)
	w.seen |= w.mode()
	return err
}

func (w *watchedFile) setList(list []byte) error {
	err := w.openedOnDisk.setList(list)
	w.seen |= w.mode()
	return err
}

// A program shuts somebody out who could read the old file. The access list of that has the old bits too, and nobody may use them, not for a
// moment. In the end all is as after a chmod.
func TestTakeRightsWithAListAndOtherBits(t *testing.T) {
	list := []byte{2, 0, 0, 0}
	for _, e := range []struct {
		kind, bits uint16
		id         uint32
	}{{0x01, 6, 1<<32 - 1}, {0x02, 6, uint32(os.Getuid())}, {0x04, 4, 1<<32 - 1}, {0x10, 6, 1<<32 - 1}, {0x20, 4, 1<<32 - 1}} { // the owner, a user, the group, the most, others
		list = binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint16(list, e.kind), e.bits), e.id)
	}
	for _, mode := range []fs.FileMode{0o600, 0o640, 0o664, 0o400, 0o755} {
		file := func(name string) *watchedFile {
			f, err := os.OpenFile(filepath.Join(t.TempDir(), name), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			return &watchedFile{openedOnDisk: openedOnDisk{f}, t: t}
		}
		old, made := file("old"), file("new")
		if err := old.openedOnDisk.setList(list); errors.Is(err, unix.EOPNOTSUPP) {
			t.Skip("this disk has no access lists")
		} else if err != nil {
			t.Fatal(err)
		}
		was, err := old.rights()
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // it can be called again
			if warning, err := takeRights(*was.With(func(fs.FileMode) fs.FileMode { return mode }), made); warning != "" || err != nil {
				t.Errorf("%o: %q, %v", mode, warning, err)
			}
			if more := made.seen &^ mode & forOthers; more != 0 {
				t.Errorf("%o: others had the bits %o too", mode, more)
			}
		}
		if err := old.Chmod(mode); err != nil {
			t.Fatal(err)
		}
		want, _ := old.rights()
		if got, err := made.rights(); err != nil || got.mode != mode || !bytes.Equal(got.list, want.list) {
			t.Errorf("%o: got %o with the list %x (%v), want %x", mode, got.mode, got.list, err, want.list)
		}
	}
}
