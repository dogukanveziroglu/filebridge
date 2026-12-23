package acceptance

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The disk is really full: it is a small one in memory, which only the engine can see.
func TestNoSpaceOnTheDisk(t *testing.T) {
	t.Parallel()
	disk := t.TempDir()
	withDisk := func(c *exec.Cmd) {
		c.Args = append([]string{"sh", "-c", `mount -t tmpfs -o size=1m tmpfs "$0" && exec "$@"`, disk, c.Path}, c.Args[1:]...)
		c.Path = "/bin/sh"
		// As root of its own small world, a process may mount something.
		c.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
		}
	}
	try := exec.Command("true")
	withDisk(try)
	if out, err := try.CombinedOutput(); err != nil {
		t.Skipf("this system does not allow a process with a disk of its own: %v %s", err, out)
	}

	e := prepare(t)
	e.init()
	e.wrap = withDisk
	e.launch()
	source, _ := folder(t, 10)
	want := readTree(t, source)
	from, to := e.add("local", source, nil), e.add("local", disk, nil)
	id := e.copy("", wire.Location{Connection: to}, wire.Location{Connection: from})
	got := e.finished(id)
	if got.Files.Done == 0 || got.Files.Failed == 0 || got.Files.Done+got.Files.Failed != 10 {
		t.Errorf("got %+v", got)
	}
	for _, item := range e.items(id, wire.ItemFailed) {
		// rclone looks for room before it writes, and the system tells when there is none left.
		if item.Error == nil || !strings.Contains(item.Error.Message, "disk space") && !strings.Contains(item.Error.Message, "no space left") {
			t.Errorf("the reason does not help: %+v", item.Error)
		}
	}
	arrived := tree{"files/": ""}
	for _, item := range e.items(id, wire.ItemDone) {
		arrived[item.Target.Path] = want[item.Source.Path]
	}
	inside := filepath.Join(fmt.Sprintf("/proc/%d/root", e.process.Process.Pid), disk)
	wantTree(t, inside, arrived)

	// One has to stay: if nothing of a transfer is at its target any more, the transfer takes the disk
	// for another one and waits for the user.
	for _, item := range e.items(id, wire.ItemDone)[1:] {
		if err := os.Remove(filepath.Join(inside, item.Target.Path)); err != nil {
			t.Fatal(err)
		}
	}
	e.transfer(http.MethodPost, id, "/retry")
	if again := e.finished(id); again.Files.Done <= got.Files.Done {
		t.Errorf("with some room again: %+v", again)
	}
}
