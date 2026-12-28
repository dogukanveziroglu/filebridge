//go:build unix

package acceptance

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// Of a large file, nobody waits for the copy that a change of it needs. Programs that write to it, cut it and read it at the same moment
// find what a disk would have, and the server gets that in the end.
func TestVolumeWithALargeFile(t *testing.T) {
	t.Parallel()
	e, _ := startAtHome(t)
	dir, disk := t.TempDir(), t.TempDir()
	v := e.mounted(e.addTrusted(testssh.Start(t, testssh.Config{Dir: dir})), "--name", "NAS", "--write")
	run := func(script string) {
		t.Helper()
		onDisk := v
		onDisk.Place = disk
		if got, want := sh(t, v, script), sh(t, onDisk, script); got != want || got == "" {
			t.Errorf("%s\nsays: %s\nand on a disk: %s", script, got, want)
		}
	}
	// 40 MB, in which each line is another one.
	const makes = `cd "$M"; python3 -c '
import sys
with open("image", "wb") as f:
    for block in range(40): f.write(b"".join(b"%09d\n" % (block * 100000 + line) for line in range(100000)))'; cksum <image`
	const changes = `cd "$M"; echo more >>image; tail -c 25 image; exec python3 -c '
import hashlib, os
f = os.open("image", os.O_RDWR)
for n in range(200):
    at = n * 7919 * 37 % 39000000
    if n % 3: os.pwrite(f, b"change %d" % n, at)
    else: print(os.pread(f, 20, at))
os.ftruncate(f, 35000001)
os.pwrite(f, b"the end", 36000000)
os.fsync(f)
os.close(f)
os.truncate("image", 34000002)
print(hashlib.sha256(open("image", "rb").read()).hexdigest())'`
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
