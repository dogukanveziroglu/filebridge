package rcl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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
46 28 0:70 / /mem rw - tmpfs tmpfs rw,uid=1000
47 28 0:71 / /ram rw - ramfs none rw
48 28 0:72 / /over rw - overlay overlay rw,lowerdir=/l,upperdir=/srv/up\040per,workdir=/w
49 28 0:73 / /live rw - overlay overlay ro,lowerdir=/l:/m
50 28 0:74 / /bucket rw - fuse.s3fs s3fs rw
51 28 8:113 / /stick rw - xfs /dev/sdh1 rw
52 28 8:129 /srv/data /data rw - ext4 /dev/sdi1 rw
53 28 7:4 / /mnt/disk\040image rw - ext4 /dev/loop4 rw
54 28 0:75 / /export rw - nfs4 nas:/export rw
55 28 0:76 / /pool rw - zfs tank rw
56 28 0:77 / /cipher rw - fuse.gocryptfs /home/me/cipher rw
`

// devices makes the folders in which the system says what it knows about the disks of theTable.
func devices(t *testing.T) deviceFolders {
	t.Helper()
	base := t.TempDir()
	numbers := map[string]string{"/mem": "51565ccd", "/data": "a1b2c3d4", "/stick": "00000871"}
	d := deviceFolders{filepath.Join(base, "by-uuid"), filepath.Join(base, "block"), filepath.Join(base, "btrfs"), func(place string) string { return numbers[place] }}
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
	for device, image := range map[string]string{"7:3": "/srv/image.squashfs", "7:4": "/srv/one.img"} {
		folder := filepath.Join(d.blocks, device, "loop")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "backing_file"), []byte(image+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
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
		if on, ok := table.on(folder); !ok || known.disk(on).ID != want {
			t.Errorf("%s is on %q, %v, want %q", folder, known.disk(on).ID, ok, want)
		}
	}
	// What has no UUID is known by something else that no other disk has, or it is vague.
	for folder, want := range map[string]Disk{
		"/mnt/nas":               {ID: "cifs //nas/files"},
		"/export":                {ID: "nfs4 nas:/export"},
		"/pool":                  {ID: "zfs tank"},
		"/home/me/other":         {ID: "fuse.sshfs somebody@nas:/files"},
		"/cipher":                {ID: "fuse.gocryptfs /home/me/cipher"},
		"/mem":                   {ID: "tmpfs 51565ccd"}, // each one in memory has the source "tmpfs", and the next one gets even the number of its device
		"/home/me/usb stick/box": {ID: "tmpfs scratch", Vague: true},
		"/ram":                   {ID: "ramfs none", Vague: true},
		"/over":                  {ID: "overlay /srv/up per"},
		"/live":                  {ID: "overlay /l:/m"},
		"/bucket":                {ID: "fuse.s3fs s3fs", Vague: true}, // which does not say what bucket
		"/stick":                 {ID: "xfs /dev/sdh1", Vague: true},  // the next stick gets this name, and for xfs the number is that of the device
		"/data":                  {ID: "ext4 a1b2c3d4 /srv/data"},     // so it is in a container, where nobody tells the UUID
		"/mnt/disk image":        {ID: "ext4 /srv/one.img"},
		"/srv/data/other":        {ID: "ext4 /dev/unknown", Vague: true},
	} {
		if on, ok := table.on(folder); !ok || known.disk(on) != want {
			t.Errorf("%s is on %+v, %v, want %+v", folder, known.disk(on), ok, want)
		}
	}
	for folder, want := range map[string]string{
		"/home/me":           "/home/me/other=fuse.sshfs somebody@nas:/files, /home/me/usb stick=AB-CD, /home/me/usb stick/box=tmpfs scratch", // without the volume
		"/home/me/usb":       "",
		"/home/me/usb stick": "/home/me/usb stick/box=tmpfs scratch",
		"/mnt":               "/mnt/disk image=ext4 /srv/one.img, /mnt/image=squashfs /srv/image.squashfs, /mnt/nas=cifs //nas/files, /mnt/two=6666-two",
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
			got = append(got, m.at+"="+known.disk(m).ID)
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("in %s: %q, want %q", folder, got, want)
		}
	}
	// In a jail, the table lacks the disk of its root folder.
	jail := parseMountTable("50 49 8:33 / /data rw - vfat /dev/sdc1 rw\n51 50 0:9 / /data/x rw - tmpfs t rw\n")
	if on, ok := jail.on("/data/a"); !ok || known.disk(on).ID != "AB-CD" {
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

// Two disks in memory, one after the other at the same place, are two disks, although the table of mounts has the same line for both. And it says nothing of
// one that its program does not name.
func TestTwoDisksWithOneName(t *testing.T) {
	at := t.TempDir()
	mount := func(options string) (undo func()) {
		if err := unix.Mount("tmpfs", at, "tmpfs", 0, options); err != nil {
			t.Skip("nothing can be mounted here: ", err)
		}
		return func() { _ = unix.Unmount(at, unix.MNT_DETACH) }
	}
	var seen []Disk
	for range 2 {
		undo := mount("size=1m")
		disks, err := disksOf(at)
		undo()
		if err != nil || len(disks) != 1 || disks[0].Vague {
			t.Fatalf("the disk in memory is %+v, %v", disks, err)
		}
		seen = append(seen, disks[0])
	}
	if seen[0] == seen[1] {
		t.Errorf("both are %+v", seen[0])
	}
	if disks, err := disksOf(at); err != nil || len(disks) != 1 || slices.Contains(seen, disks[0]) {
		t.Errorf("without them, it is %+v, %v", disks, err)
	}
}
