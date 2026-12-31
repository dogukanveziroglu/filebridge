package transfer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A disk that is not mounted looks like an empty folder, and the job would take everything on it for deleted. So the table of mounts has to say it
// each time, for the folder itself and for each place below it, also if a link leads there.
func TestDisksThatComeAndGo(t *testing.T) {
	if !withDisks(t) {
		return
	}
	base := localDisk(t)
	for _, name := range []string{"usb/docs", "usb/docs/deep er/disk", "home", "other"} {
		folder(t, base.root, name)
	}
	link(t, base.root, "home/backup", "../usb/docs")
	files := New(runtime)
	usb := connect(t, "local", filepath.Join(base.root, "home/backup"), nil)
	asks := func(at wire.Location) []queue.Disk {
		t.Helper()
		disks, err := files.Disks(t.Context(), at)
		if err != nil || len(disks) == 0 {
			t.Fatalf("%v, %v", disks, err)
		}
		return disks
	}
	is := func(what string, got []queue.Disk, want ...queue.Disk) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %+v, want %+v", what, got, want)
		}
	}
	below := asks(wire.Location{Connection: usb})[0]
	is("before", asks(base.at("usb/docs")), below)
	if below.Inside != "" {
		t.Fatalf("%+v", below)
	}
	// A disk in memory is known by its own number, and each one has another. Whatever the system says of the source, it is no name of a disk.
	known := map[string]bool{below.ID: true}
	inMemory := func(inside string) queue.Disk {
		t.Helper()
		mount(t, "memory", filepath.Join(base.root, inside), "tmpfs", "")
		disk := asks(base.at(inside))[0]
		if known[disk.ID] || disk.Vague || disk.Inside != "" || !strings.HasPrefix(disk.ID, "tmpfs ") {
			t.Errorf("a new disk at %s is %+v, and these were there before: %v", inside, disk, known)
		}
		known[disk.ID] = true
		return disk
	}
	place := filepath.Join(base.root, "usb")
	unmount := func(at string) {
		t.Helper()
		if err := syscall.Unmount(at, 0); err != nil {
			t.Fatal(err)
		}
	}
	one := inMemory("usb")
	is("mounted, and without the folder", asks(wire.Location{Connection: usb}), one)
	unmount(place)
	is("gone", asks(wire.Location{Connection: usb}), below)
	is("gone, with a folder that is not there", asks(base.at("usb/docs/new/x")), below)
	two := inMemory("usb")
	is("another one in its place", asks(wire.Location{Connection: usb}), two)
	is("from above", asks(base.at("")), below, queue.Disk{Inside: "usb", ID: two.ID})
	folder(t, base.root, "usb/docs/deep er/disk")
	three := inMemory("usb/docs/deep er/disk")
	is("one in the other", asks(wire.Location{Connection: usb}), two, queue.Disk{Inside: "deep er/disk", ID: three.ID})
	four := inMemory("usb/docs")
	is("one that hides the last one", asks(wire.Location{Connection: usb}), four)
	is("the same from above", asks(base.at("")), below, queue.Disk{Inside: "usb", ID: two.ID}, queue.Disk{Inside: "usb/docs", ID: four.ID})
	unmount(filepath.Join(place, "docs"))

	// A part of the same disk: without it, one sees an empty folder of that disk.
	was := asks(base.at("other"))[0]
	mount(t, filepath.Join(base.root, "home"), filepath.Join(base.root, "other"), "", "")
	if now := asks(base.at("other"))[0]; now == was || !strings.HasPrefix(now.ID, strings.Fields(was.ID)[0]) {
		t.Errorf("a folder of the disk at another place: %+v, and before %+v", now, was)
	}

	// Nobody has to be able to look there.
	if err := os.Chmod(filepath.Join(base.root, "home"), 0); err == nil && os.Geteuid() != 0 {
		is("a closed folder", asks(base.at("home/x")), below)
	}
}

// Of a server nobody says what is mounted there, and nobody is asked for it.
func TestDisksOfAServer(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for _, id := range []string{connect(t, "sftp", "/", map[string]string{"host": "server.invalid"}), memory(t).id, service(t, nil).id} {
		if disks, err := files.Disks(t.Context(), wire.Location{Connection: id, Path: "docs"}); disks != nil || err != nil {
			t.Errorf("%v, %v", disks, err)
		}
	}
	disks, err := files.Disks(t.Context(), wire.Location{Connection: wire.LocalID, Path: "proc/self"})
	if err != nil || len(disks) == 0 || disks[0] != (queue.Disk{ID: "proc proc", Vague: true}) { // each of them is called that
		t.Errorf("%v, %v", disks, err)
	}
}
