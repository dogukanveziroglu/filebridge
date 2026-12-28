package acceptance

import (
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A folder with a mounted disk in it cannot go to the trash, so nothing of it is copied to another connection. That is
// true for a folder of the same disk too, which nobody can tell from others by the number of the disk.
func TestMoveBetweenConnectionsWithAMountedDisk(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	put(t, base, map[string]string{
		"box/photos/a.jpg": "a", "box/photos/deep/usb/": "", "box/bound/b.txt": "b", "box/bound/here/": "", "elsewhere/c.txt": "c",
		"box/usb/": "", "box/fine/d.txt": "d", "box/good.txt": "good",
	})
	from := startWithDisks(t, base, `
		mount -t tmpfs tmpfs "$0/box/photos/deep/usb" && mount -t tmpfs tmpfs "$0/box/usb" && mount --bind "$0/elsewhere" "$0/box/bound/here" || exit 1`)
	put(t, from.root, map[string]string{"box/photos/deep/usb/film.mkv": "film", "box/usb/song.mp3": "song"})
	to := overSFTP(from.engine, t.TempDir(), "")
	put(t, to.root, map[string]string{"there/": ""})
	r := &road{engine: from.engine, from: from, to: to}
	before, all := inventory(t, from.root), readTree(t, from.disk("box"))

	disks := map[string]string{"box/photos": "box/photos/deep/usb", "box/bound": "box/bound/here", "box/usb": "box/usb"}
	id := r.move("there", from.shown("box")...)
	r.went(id, wire.FileCounts{Total: 5, Done: 2, Failed: 3}, wire.Originals{Total: 5, Done: 2, Bytes: 5})
	for _, item := range r.items(id, wire.ItemFailed) {
		disk := disks[item.Source.Path]
		if item.Error == nil || item.Error.Code != wire.CodeInUse || disk == "" || !strings.Contains(item.Error.Message, disk) ||
			!strings.Contains(item.Error.Message, "so nothing of it was copied") {
			t.Errorf("%q: %s, want a reason that names the disk at %q", item.Source.Path, inJSON(item.Error), disk)
		}
	}
	want := all.only("fine", "good.txt").under("there")
	want["there/"] = ""
	wantTree(t, to.root, want)
	made, gone := from.originals(id, "box", "fine", "good.txt")
	from.want(before.after(t, made, gone...))
}
