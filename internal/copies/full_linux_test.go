package copies

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A disk on which not one byte more can be written, also not that something has gone. What has to go goes all the same, and then everything works again. This needs
// the right to mount, see scripts/alone.sh.
func TestFullDiskOfTheSystem(t *testing.T) {
	disk := t.TempDir()
	if err := unix.Mount("tmpfs", disk, "tmpfs", 0, "size=8m"); err != nil {
		t.Skipf("cannot mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(disk, unix.MNT_DETACH) })
	id, _, err := Make(filepath.Join(disk, "kept"))
	if err != nil {
		t.Fatal(err)
	}
	b := &bench{T: t, cfg: Config{Folder: filepath.Join(disk, "kept"), ID: id, IsPlain: isPlainForTests, leave: 1, Spool: disk}, generation: 1}
	b.opens()
	t.Cleanup(func() { b.Store.Close() })
	b.saw("docs", "", list(file("docs/a", "a")))
	for i := range 5 {
		b.caught(fmt.Sprintf("docs/%d", i), sizedText(1_000_000))
	}
	// Somebody else takes all that is left.
	other, err := os.Create(filepath.Join(disk, "other"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for size := 1 << 20; size > 0; {
		if _, err := other.Write(make([]byte, size)); err != nil {
			size /= 2
		}
	}
	isRefused := false
	for i := range 100 { // in the log of the database there can be some room
		if err := b.Saw(nas(fmt.Sprint("new/", i)), "", manyEntries(50), time.Now(), 1); err != nil {
			if isRefused = true; !isFull(err) {
				t.Errorf("a list on a full disk: %v", err)
			}
			b.wantNoList("after that", fmt.Sprint("new/", i), "")
			break
		}
	}
	if !isRefused {
		t.Error("the disk was not full")
	}
	b.caught("docs/new", sizedText(100_000)) // for which something has to go
	if freed := b.Frees(1_500_000); freed < 1_500_000 {
		t.Errorf("only %d bytes were freed", freed)
	}
	b.wantSum()
	b.wantCopy("which was used last", "docs/new", sizedText(100_000))
	b.saw("docs", "", list(file("docs/b", "b")))
	b.wantList("after there was room again", "docs", "", list(file("docs/b", "b")))
	if is, err := b.Sums(wire.Location{Connection: "c_nas"}); err != nil || is.Files < 2 || is.Files > 4 {
		t.Errorf("%d files are left: %v", is.Files, err)
	}
	b.again()
	b.wantCopy("for the next engine", "docs/new", sizedText(100_000))
	if left := b.files(); int64(len(left)) != 1+b.countOf("docs", 5) {
		t.Errorf("the files %v", left)
	}
}

func (b *bench) countOf(folder string, most int) (n int64) {
	for i := range most {
		if _, ok := b.Find(nas(fmt.Sprintf("%s/%d", folder, i)), b.generation); ok {
			n++
		}
	}
	return n
}
