package engine

import (
	"bufio"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Another program can have the folders of the engine at other paths, as in a container, and /proc leads
// into its world.
func TestPlacesInTheWorldOfAnotherProgram(t *testing.T) {
	d := newDisk(t)
	base := filepath.Dir(d.folder)
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("/bin/sh", "-c", `mount --bind "$1" "$2" && echo ready && cat`, "sh", base, elsewhere)
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: syscall.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: syscall.Getgid(), Size: 1}},
	}
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Skipf("this system does not allow a program with disks of its own: %v", err)
	}
	t.Cleanup(func() { in.Close(); c.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
		t.Skip("this system does not allow a program with disks of its own")
	}

	world := fmt.Sprintf("/proc/%d/root", c.Process.Pid)
	there := func(path string) string { return world + elsewhere + strings.TrimPrefix(path, base) }
	sealed := there(d.places[0]) + "/connections.sealed"
	for what, call := range map[string]func() error{
		"copy the connections": func() error {
			_, err := d.files.Upload(t.Context(), queue.Upload{Source: at(sealed), Target: at(d.folder + "/docs/x")}, nil)
			return err
		},
		"copy a folder with everything": func() error { _, err := d.files.List(t.Context(), at(there(d.home))); return err },
		"copy to the engine": func() error {
			_, err := d.files.Upload(t.Context(), queue.Upload{Source: at(d.folder + "/docs/a.txt"), Target: at(there(d.places[1]) + "/x")}, nil)
			return err
		},
		"make a folder": func() error { return d.files.MakeFolder(t.Context(), at(there(d.places[3])+"/new")) },
		"take the key away": func() error {
			return d.files.Move(t.Context(), queue.Move{Item: "i", Connection: wire.LocalID, From: there(d.keyFile)[1:], To: d.folder[1:] + "/docs/y"})
		},
		"take the folder away": func() error {
			return d.files.Move(t.Context(), queue.Move{Item: "i", Connection: wire.LocalID, From: there(d.places[1])[1:], To: there(d.home)[1:] + "/other"})
		},
	} {
		if err := call(); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: got %v, want a refusal", what, err)
		}
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Errorf("let through: %q", calls)
	}
	// Where a folder has the same path there, nothing is wrong.
	if _, err := d.files.List(t.Context(), at(world+d.folder+"/docs")); err != nil {
		t.Errorf("a folder that has the same path there: %v", err)
	}
	if _, err := d.files.List(t.Context(), at(world+d.places[1])); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a folder of the engine that has the same path there: %v", err)
	}
}
