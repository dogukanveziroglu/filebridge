package rcl

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestParseMountInfo(t *testing.T) {
	table := `22 28 0:21 / /proc rw,nosuid shared:5 - proc proc rw
31 28 8:1 /a\040b /mnt/two\040words\011and\012more\134x rw - ext4 /dev/sda1 rw
short line
`
	want := []mount{{"22", "28", "0:21", "/", "/proc"}, {"31", "28", "8:1", "/a b", "/mnt/two words\tand\nmore\\x"}}
	if got := parseMountInfo(table); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// The same disk can be mounted at several places, as for an NFS export. What is mounted in a folder of
// it has the path of only one of them.
func TestFindMount(t *testing.T) {
	mounts := []mount{
		{"1", "0", "8:1", "/", "/"},
		{"2", "1", "8:2", "/", "/data"},
		{"3", "2", "8:3", "/", "/data/project/usb"},
		{"4", "1", "8:2", "/", "/share"},
		{"5", "1", "8:2", "/project/deep", "/deep"},
		{"6", "1", "8:4", "/@home", "/home"}, // a part of a disk
		{"7", "6", "8:5", "/", "/home/me/usb"},
		{"8", "1", "8:2", "/", "/covered"},
		{"9", "8", "8:6", "/", "/covered"},   // the disk below cannot be seen any more
		{"10", "99", "8:7", "/", "/mnt/usb"}, // of the disk above it, this process sees nothing
	}
	for folder, want := range map[string]string{
		"/data": "/data", "/data/project": "/data/project/usb", "/data/project/usb": "/data/project/usb",
		"/share/project": "/data/project/usb", "/share/project/usb": "/data/project/usb", "/share": "/share",
		"/home/me": "/home/me/usb", "/covered/project": "", "/mnt": "/mnt/usb",
		"/share/project/us": "", "/share/proj": "", "/data/project/usb/x": "", "/share/other": "", "/deep/x": "", "/project": "",
	} {
		if got := findMount(mounts, folder); got != want {
			t.Errorf("%s: %q, want %q", folder, got, want)
		}
	}
}

func TestMountIn(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_memory", "memory", nil)
	if _, err := os.Stat("/proc/self/mountinfo"); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	write(t, dir, "folder/")
	if err := os.Symlink("/", dir+"/link"); err != nil {
		t.Fatal(err)
	}
	in := func(id, path string) string {
		t.Helper()
		var mount string
		if err := r.Use(t.Context(), []string{id}, func(_ context.Context, b []*Backend) (err error) {
			mount, err = b[0].MountIn(path)
			return err
		}); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		return mount
	}
	below := strings.TrimPrefix(dir, "/")
	for path, want := range map[string]string{
		"proc": "/proc", below + "/link/proc": "/proc", // the way to it leads through a link
		below + "/folder": "", below + "/link": "", // only the link itself would be moved
		"pro": "", "proc/sys/kernel/random": "",
	} {
		if got := in(wire.LocalID, path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if got := in("c_memory", "bucket"); got != "" {
		t.Errorf("an object store: %q", got)
	}
}
