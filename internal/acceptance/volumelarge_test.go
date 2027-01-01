//go:build unix

package acceptance

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// Of a large file, nobody waits for the copy that a change of it needs. Programs that write to it, cut it and read it at the same moment
// find what a disk would have, and the server gets that in the end.
func TestVolumeWithALargeFile(t *testing.T) {
	t.Parallel()
	e, _ := startToSave(t)
	dir, disk := t.TempDir(), t.TempDir()
	v := e.mounted(e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir})), "--name", "NAS", "--write")
	run := func(script string) {
		t.Helper()
		onDisk, all := v, t.TempDir()
		onDisk.Place = disk
		// What a program has read at the end goes into the file that $1 names.
		here, there := filepath.Join(all, "here"), filepath.Join(all, "there")
		if got, want := sh(t, v, script, here), sh(t, onDisk, script, there); got != want || got == "" {
			t.Errorf("%s\nsays something else than on a disk: %s\nand has read %s", script, firstOther(got, want), firstOtherByte(here, there))
		}
	}
	// 40 MB, in which each line is another one.
	const makes = `cd "$M"; python3 -c '
import sys
with open("image", "wb") as f:
    for block in range(40): f.write(b"".join(b"%09d\n" % (block * 100000 + line) for line in range(100000)))'; cksum <image`
	// The shell has all of what tail reads before it goes on. Some programs give pages away without a copy, and what is cut then is zeros in them
	// for whoever is slow to take them, also on a disk.
	const changes = `cd "$M"; echo more >>image; echo "$(tail -c 25 image)"; exec python3 -c '
import hashlib, os, sys
f = os.open("image", os.O_RDWR)
for n in range(200):
    at = n * 7919 * 37 % 39000000
    if n % 3: os.pwrite(f, b"change %d" % n, at)
    else:
        got = os.pread(f, 20, at)
        print("read", n, "at", at, "has", got, "" if len(got) == 20 else "and the file %d bytes" % os.fstat(f).st_size)
os.ftruncate(f, 35000001)
os.pwrite(f, b"the end", 36000000)
os.fsync(f)
os.close(f)
os.truncate("image", 34000002)
with open("image", "rb") as f: all = f.read(); size = os.fstat(f.fileno()).st_size
with open(sys.argv[1], "wb") as f: f.write(all)
print("all of it has", len(all), "bytes, and the file", size, hashlib.sha256(all).hexdigest())' "$1"`
	run(makes)
	run(changes)
	for round := range 3 {
		if left := e.sent(); len(left) > 0 {
			t.Fatalf("not sent: %+v", left)
		}
		compareTrees(t, "the server", texts(t, dir), texts(t, disk))
		if round < 2 {
			run(changes) // the server has it already, so it has to come back first
		}
	}
}

// firstOther returns the first line that differs, with its number.
func firstOther(got, want string) string {
	here, there := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(here), len(there)) {
		a, b := "(nothing)", "(nothing)"
		if i < len(here) {
			a = here[i]
		}
		if i < len(there) {
			b = there[i]
		}
		if a != b {
			return fmt.Sprintf("line %d of %d is %q in place of %q", i+1, len(there), a, b)
		}
	}
	return fmt.Sprintf("nothing, both have %d bytes", len(want))
}

// firstOtherByte compares two files, and says where they begin to differ, up to where they do, and what is there.
func firstOtherByte(here, there string) string {
	got, err := os.ReadFile(here)
	if err != nil {
		return err.Error()
	}
	want, err := os.ReadFile(there)
	if err != nil {
		return err.Error()
	}
	if bytes.Equal(got, want) {
		return fmt.Sprintf("the same %d bytes", len(want))
	}
	most := min(len(got), len(want))
	first, last := most, most
	for i := range most {
		if got[i] != want[i] {
			if first == most {
				first = i
			}
			last = i
		}
	}
	return fmt.Sprintf("%d bytes in place of %d, other ones from %d to %d: %q in place of %q", len(got), len(want), first, last,
		got[first:min(first+40, len(got))], want[first:min(first+40, len(want))])
}
