package acceptance

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	accessList  = "system.posix_acl_access"  // of a file
	defaultList = "system.posix_acl_default" // of a folder, for everything that is made in it
)

// accessFor returns an access list for one more user than the owner, as Linux stores it. The rights are 4
// to read, 2 to write and 1 to start, or to enter a folder.
func accessFor(user uint32, owner, other uint16) []byte {
	const nobody = ^uint32(0)
	list := binary.LittleEndian.AppendUint32(nil, 2) // the version
	for _, entry := range []struct {
		kind, rights uint16
		id           uint32
	}{{0x01, owner, nobody}, {0x02, other, user}, {0x04, 0, nobody}, {0x10, other, nobody}, {0x20, 0, nobody}} { // owner, user, group, mask, everybody
		list = binary.LittleEndian.AppendUint16(list, entry.kind)
		list = binary.LittleEndian.AppendUint16(list, entry.rights)
		list = binary.LittleEndian.AppendUint32(list, entry.id)
	}
	return list
}

// Permissions can also be in a list for single users. The new file has that of the old one, and not the
// one that its folder gives to every new file.
func TestAccessListOfAReplacedFile(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	source := onThisComputer(p.engine, t.TempDir())
	names := []string{"with a list.txt", "without one.txt"}
	for _, name := range names {
		put(t, p.root, map[string]string{"docs/" + name: "old"})
		put(t, source.root, map[string]string{"docs/" + name: "new"})
	}
	somebody := uint32(os.Getuid()) // where the tests have a world of their own, there is nobody else, see scripts/alone.sh
	err := syscall.Setxattr(plain.at(p.disk("docs/"+names[0])), accessList, accessFor(somebody, 6, 4), 0)
	if errors.Is(err, syscall.ENOTSUP) {
		t.Skip("this disk has no access lists")
	}
	if err := errors.Join(err, syscall.Setxattr(plain.atFolder(p.disk("docs")), defaultList, accessFor(somebody, 7, 5), 0)); err != nil {
		t.Fatal(err)
	}
	lists := func() (all []string) {
		t.Helper()
		for _, name := range names {
			list := make([]byte, 1000)
			n, err := syscall.Getxattr(plain.at(p.disk("docs/"+name)), accessList, list)
			if err != nil && !errors.Is(err, syscall.ENODATA) {
				t.Fatal(err)
			}
			info, err := plain.Stat(p.disk("docs/" + name))
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, fmt.Sprintf("%v %x", info.Mode(), list[:max(n, 0)]))
		}
		return all
	}
	before, files := inventory(t, p.root), readTree(t, source.root)
	old := lists()
	if old[0] == old[1] {
		t.Fatalf("the two files have the same rights, so this test proves nothing: %q", old)
	}
	id := p.copy(wire.Replace, p.at(""), source.at("docs"))
	p.ended(id, wire.FileCounts{Total: 2, Done: 2, Replaced: 2})
	p.wantVersions(id, before, files, nil)
	for i, list := range lists() {
		if list != old[i] {
			t.Errorf("%s has the rights %q, want %q", names[i], list, old[i])
		}
	}
}
