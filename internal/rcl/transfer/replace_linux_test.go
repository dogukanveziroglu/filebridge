package transfer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// aclEntry is one line of an access list: whom it is about, what they may do, and their number.
type aclEntry struct {
	kind, rights uint16
	id           uint32
}

const (
	aclOwner, aclUser, aclGroup, aclLimit, aclOthers = 0x01, 0x02, 0x04, 0x10, 0x20

	noID = 0xffffffff
)

func accessList(entries ...aclEntry) []byte {
	list := binary.LittleEndian.AppendUint32(nil, 2) // the version
	for _, e := range entries {
		list = binary.LittleEndian.AppendUint16(list, e.kind)
		list = binary.LittleEndian.AppendUint16(list, e.rights)
		list = binary.LittleEndian.AppendUint32(list, e.id)
	}
	return list
}

func setList(t testing.TB, path, name string, list []byte) {
	t.Helper()
	err := unix.Setxattr(path, name, list, 0)
	if errors.Is(err, unix.EOPNOTSUPP) {
		t.Skip("this disk has no access lists")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func listOf(t testing.TB, path string) []byte {
	t.Helper()
	list := make([]byte, 4096)
	n, err := unix.Getxattr(path, "system.posix_acl_access", list)
	if errors.Is(err, unix.ENODATA) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return list[:n]
}

// With an access list, the bits of the group are only its limit. Who copies the bits alone gives the group more
// than it had. And a folder can have a list that every new file gets, for people who could not read the old one.
func TestReplaceKeepsTheAccessList(t *testing.T) {
	t.Parallel()
	me := uint32(os.Getuid()) // the only user that exists everywhere
	own := accessList(aclEntry{aclOwner, 6, noID}, aclEntry{aclUser, 6, me}, aclEntry{aclGroup, 0, noID}, aclEntry{aclLimit, 6, noID}, aclEntry{aclOthers, 0, noID})
	ofFolder := accessList(aclEntry{aclOwner, 7, noID}, aclEntry{aclUser, 7, me}, aclEntry{aclGroup, 7, noID}, aclEntry{aclLimit, 7, noID}, aclEntry{aclOthers, 5, noID})
	for _, hasList := range []bool{true, false} {
		for _, inherits := range []bool{true, false} {
			s := newScene(t, localDisk(t))
			old := s.onDisk("a.txt")
			want, mode := []byte(nil), uint32(0o640)
			if hasList {
				want, mode = own, 0o660
				setList(t, old, "system.posix_acl_access", own)
			} else if err := os.Chmod(old, 0o640); err != nil {
				t.Fatal(err)
			}
			if inherits {
				setList(t, s.onDisk(""), "system.posix_acl_default", ofFolder)
				// The next upload finds it.
				if err := s.files.Discard(t.Context(), s.u); err != nil {
					t.Fatal(err)
				}
				s.u.Item += "b"
				var err error
				if s.r, err = s.files.Upload(t.Context(), s.u, ignore); err != nil {
					t.Fatal(err)
				}
				if mode := modeOf(t, s.onDisk(s.temp())); mode != 0o600 || listOf(t, s.onDisk(s.temp())) == nil {
					t.Errorf("the temporary file has the mode %o and the list %x", mode, listOf(t, s.onDisk(s.temp())))
				}
			}
			kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
			s.wantReplaced(t, kept, err)
			if got := listOf(t, old); !bytes.Equal(got, want) {
				t.Errorf("list %v, inherits %v: got the list %x, want %x", hasList, inherits, got, want)
			}
			if got := modeOf(t, old); got != mode {
				t.Errorf("list %v, inherits %v: got the mode %o, want %o", hasList, inherits, got, mode)
			}
			if got := listOf(t, s.onDisk(s.place())); !bytes.Equal(got, want) {
				t.Errorf("the old file has the list %x in the trash", got)
			}
		}
	}
}

// A new file in such a folder has the list, and gets it back if it replaces nothing.
func TestReplaceNothingWithAnAccessList(t *testing.T) {
	t.Parallel()
	s := newScene(t, localDisk(t))
	setList(t, s.onDisk(""), "system.posix_acl_default",
		accessList(aclEntry{aclOwner, 7, noID}, aclEntry{aclUser, 6, uint32(os.Getuid())}, aclEntry{aclGroup, 5, noID}, aclEntry{aclLimit, 7, noID}, aclEntry{aclOthers, 0, noID}))
	f, err := os.Create(s.onDisk("usual"))
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := s.files.Discard(t.Context(), s.u); err != nil {
		t.Fatal(err)
	}
	s.u.Item += "b"
	if s.r, err = s.files.Upload(t.Context(), s.u, ignore); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.onDisk("a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := s.files.Commit(t.Context(), s.u, s.r); err != nil {
		t.Fatal(err)
	}
	if got, want := listOf(t, s.onDisk("a.txt")), listOf(t, s.onDisk("usual")); !bytes.Equal(got, want) || want == nil {
		t.Errorf("got the list %x, want %x", got, want)
	}
	if got, want := modeOf(t, s.onDisk("a.txt")), modeOf(t, s.onDisk("usual")); got != want {
		t.Errorf("got the mode %o, want %o", got, want)
	}
}
