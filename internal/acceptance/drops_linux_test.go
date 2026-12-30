package acceptance

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The folder of the drops is on a disk of its own, which only the engine can see. It becomes full in the middle, and has room again later.
func TestDropsOnAFullDisk(t *testing.T) {
	t.Parallel()
	nsenter, err := exec.LookPath("nsenter")
	if err != nil {
		t.Skip("nobody can change the disk of the engine here")
	}
	e, target := prepare(t), t.TempDir()
	e.init()
	folder, disk := filepath.Join(e.dirs.Root, ".incoming"), t.TempDir()
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	withDisk := func(c *exec.Cmd) { // which has another folder too
		const mount = `mount -t tmpfs -o size=1100m,mode=700 tmpfs "$0" && mkdir "$0/drops" "$0/beside" && mount --bind "$0/drops" "$1" && shift && exec "$@"`
		c.Args = append([]string{"sh", "-c", mount, disk, folder, c.Path}, c.Args[1:]...)
		c.Path = "/bin/sh"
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
	e.wrap = withDisk
	e.launch()
	resize := func(size string) {
		t.Helper()
		// With "none", mount does not repeat the old options, and one of those is not allowed here.
		c := exec.Command(nsenter, "-t", fmt.Sprint(e.process.Process.Pid), "-U", "-m", "--preserve-credentials", "mount", "-i", "-o", "remount,size="+size, "none", disk)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("the disk of the engine does not change: %v %s", err, out)
		}
	}
	page, to := e.signIn(), wire.Location{Connection: wire.LocalID, Path: target[1:]}

	// 1,100 MiB are there, and 1 GiB of them stays for others.
	var refused wire.ErrorBody
	resp := page.do("POST", "/v1/drops", nil, wire.NewDrop{Target: to, Files: 1, Bytes: 80 << 20}, &refused)
	if resp.StatusCode != 507 || refused.Error.Code != wire.CodeNoRoom || !strings.Contains(refused.Error.Message, "These files have 80.0 MiB, and there is only room for 76.0 MiB") {
		t.Errorf("too much: %s %+v", resp.Status, refused.Error)
	}
	beside := wire.Location{Connection: wire.LocalID, Path: disk[1:] + "/beside"}
	resp = page.do("POST", "/v1/drops", nil, wire.NewDrop{Target: beside, Files: 1, Bytes: 40 << 20}, &refused)
	if resp.StatusCode != 507 || !strings.Contains(refused.Error.Message, "These files need 80.0 MiB, twice their size") {
		t.Errorf("too much for a folder on the same disk: %s %+v", resp.Status, refused.Error)
	}

	files := map[string]string{"a": strings.Repeat("a", 6<<20), "b": "b"}
	id := page.begin(to, "", files)
	if err := page.piece(id, 1, "a", files["a"], 0); err != nil {
		t.Fatal(err)
	}
	resize("5m")
	if err := page.piece(id, 1, "a", files["a"], pieceSize); wire.CodeOf(err) != wire.CodeNoRoom || !strings.Contains(err.Error(), folder+" is full") {
		t.Errorf("a piece on a full disk: %v", err)
	}
	if resp := page.do("POST", "/v1/drops/"+id+"/send", nil, wire.SendDrop{Files: 1}, nil); resp.StatusCode != 409 {
		t.Errorf("half a file was sent: %s", resp.Status)
	}
	resize("20m")
	if err := page.hand(id, files); err != nil {
		t.Fatal(err)
	}
	var sent wire.Transfer
	page.do("POST", "/v1/drops/"+id+"/send", nil, wire.SendDrop{Files: 2}, &sent)
	e.complete(sent.ID)
	compareTrees(t, "the target", readFiles(t, target), files)
}
