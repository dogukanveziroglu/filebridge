package rcl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// theTable has what a computer can have: disks at two places, over each other and in each other, a part of a disk, a server, an image, a disk that
// comes only when somebody needs it, and what only shows the system.
const theTable = `22 28 0:21 / /proc rw - proc proc rw
23 22 0:40 / /proc/sys/fs/binfmt_misc rw - autofs systemd-1 rw
28 1 8:1 / / rw shared:1 - ext4 /dev/sda1 rw
30 28 0:33 /@home /home rw - btrfs /dev/sdb1 rw,subvol=/@home
31 30 8:33 / /home/me/usb\040stick rw master:3 propagate_from:2 - vfat /dev/sdc1 rw
32 31 0:50 / /home/me/usb\040stick/box rw - tmpfs scratch rw
33 28 0:51 / /mnt/nas rw - autofs systemd-1 rw
34 33 0:52 / /mnt/nas rw - cifs //nas/files rw
35 28 8:49 / /srv/data/old rw - xfs /dev/sdd1 rw
36 28 8:65 / /srv/data rw - xfs /dev/sde1 rw
37 36 8:65 /deep/er /srv/data/bound rw - xfs /dev/sde1 rw
38 28 7:3 / /mnt/image ro - squashfs /dev/loop3 ro
39 28 0:53 / /mnt/two rw - btrfs /dev/sdg rw
40 36 8:97 / /srv/data/other rw - ext4 /dev/unknown rw
41 40 8:33 / /srv/data/other/usb rw - vfat /dev/sdc1 rw
42 40 0:21 / /srv/data/other/proc rw - proc proc rw
43 42 8:33 / /srv/data/other/proc/x rw - vfat /dev/sdc1 rw
44 30 0:60 / /home/me/NAS rw - fuse.sshfs filebridge:NAS rw
45 30 0:61 / /home/me/other rw - fuse.sshfs somebody@nas:/files rw
`

// devices makes the folders in which the system says what it knows about the disks of theTable.
func devices(t *testing.T) deviceFolders {
	t.Helper()
	base := t.TempDir()
	d := deviceFolders{filepath.Join(base, "by-uuid"), filepath.Join(base, "block"), filepath.Join(base, "btrfs")}
	for link, to := range map[string]string{
		"by-uuid/1111-root": "../../sda1", "by-uuid/2222-home": "../../sdb1", "by-uuid/AB-CD": "../../sdc1", "by-uuid/4444-old": "../../sdd1", "by-uuid/5555-data": "../../sde1",
		"by-uuid/6666-two": "../../sdf", "block/8:1": "../../devices/pci/sda/sda1", "block/8:33": "../../devices/usb/sdc/sdc1", "block/8:49": "../../devices/pci/sdd/sdd1",
		"block/8:65": "../../devices/pci/sde/sde1", "btrfs/6666-two/devices/sdf": "../../../x/sdf", "btrfs/6666-two/devices/sdg": "../../../x/sdg",
	} {
		link = filepath.Join(base, link)
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	image := filepath.Join(d.blocks, "7:3", "loop")
	if err := os.MkdirAll(image, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(image, "backing_file"), []byte("/srv/image.squashfs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTableOfMounts(t *testing.T) {
	table, known := parseMountTable(theTable+"no line\n"), devices(t)
	if len(table) != strings.Count(theTable, "\n") {
		t.Fatalf("%d of the lines count", len(table))
	}
	const data = "5555-data"
	for folder, want := range map[string]string{
		"/":                       "1111-root",
		"/etc/x":                  "1111-root",
		"/home":                   "2222-home /@home", // and not the empty folder of the same disk, if there is one
		"/home/me":                "2222-home /@home",
		"/home/me/usb stick":      "AB-CD",
		"/home/me/usb stick/box":  "tmpfs scratch",
		"/home/me/usb stick2":     "2222-home /@home",
		"/mnt/nas/photos":         "cifs //nas/files",
		"/srv/data/old":           data, // the one that was there is hidden
		"/srv/data/bound/x":       data + " /deep/er",
		"/srv/data/other/x":       "ext4 /dev/unknown",
		"/mnt/image/a":            "squashfs /srv/image.squashfs",
		"/mnt/two":                "6666-two", // of two disks, and the name in by-uuid is that of the other one
		"/proc/self":              "proc proc",
		"/mnt/somewhere/not/here": "1111-root",
	} {
		if on, ok := table.on(folder); !ok || known.idOf(on) != want {
			t.Errorf("%s is on %q, %v, want %q", folder, known.idOf(on), ok, want)
		}
	}
	for folder, want := range map[string]string{
		"/home/me":           "/home/me/other=fuse.sshfs somebody@nas:/files, /home/me/usb stick=AB-CD, /home/me/usb stick/box=tmpfs scratch", // without the volume
		"/home/me/usb":       "",
		"/home/me/usb stick": "/home/me/usb stick/box=tmpfs scratch",
		"/mnt":               "/mnt/image=squashfs /srv/image.squashfs, /mnt/nas=cifs //nas/files, /mnt/two=6666-two",
		"/mnt/nas":           "",
		"/srv":               "/srv/data=" + data + ", /srv/data/bound=" + data + " /deep/er, /srv/data/other=ext4 /dev/unknown, /srv/data/other/usb=AB-CD",
		"/proc":              "/proc/sys/fs/binfmt_misc=autofs systemd-1",
		"/etc":               "",
	} {
		on, _ := table.on(folder)
		all := table.below(on, folder)
		slices.SortFunc(all, func(a, b placed) int { return strings.Compare(a.at, b.at) })
		var got []string
		for _, m := range all {
			got = append(got, m.at+"="+known.idOf(m))
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("in %s: %q, want %q", folder, got, want)
		}
	}
	// In a jail, the table lacks the disk of its root folder.
	jail := parseMountTable("50 49 8:33 / /data rw - vfat /dev/sdc1 rw\n51 50 0:9 / /data/x rw - tmpfs t rw\n")
	if on, ok := jail.on("/data/a"); !ok || known.idOf(on) != "AB-CD" {
		t.Errorf("in a jail: %+v, %v", on, ok)
	}
	if on, ok := jail.on("/other"); ok {
		t.Errorf("in a jail, somebody knows %+v", on)
	}
}

func TestPathWithoutLinks(t *testing.T) {
	links := map[string]string{
		"/home/me/backup": "/mnt/usb/backup", "/mnt/usb/backup/new": "../2026/", "/a": "b/./c", "/b/c": "/d", "/loop": "/loop2/x", "/loop2": "loop",
		"/mnt/usb": "/never", // nobody asks for a place at which a disk is mounted
	}
	read := func(name string) (string, error) {
		if target, ok := links[name]; ok {
			return target, nil
		}
		return "", os.ErrInvalid
	}
	for name, want := range map[string]string{
		"/": "/", "/home/me/docs": "/home/me/docs", "/home/me/backup/new/x": "/mnt/usb/2026/x", "/a/x": "/d/x", "/gone/x/../y": "/gone/y", "/loop/y": "",
	} {
		if got := withoutLinks(name, func(at string) bool { return at == "/mnt/usb" }, read); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
