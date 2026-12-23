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
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The disk of the target is really unmounted in the middle of a copy, in a world that only the
// engine can see. Its folder is still there, and empty. Nothing may go there.
func TestUnmountedDisk(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{"", "/backup"} {
		t.Run("target usb"+folder, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			usb := filepath.Join(base, "usb")
			if err := os.Mkdir(usb, 0o700); err != nil {
				t.Fatal(err)
			}
			// The disk goes away when the file "pull" appears, also in the middle of a write, as if
			// somebody had pulled it out. The loop also ends with the engine, which takes the place of
			// the shell.
			script := `mount -t tmpfs tmpfs "$0" && mkdir "$0/backup" || exit 1
				(while [ ! -e "$0/../pull" ]; do kill -0 $$ || exit; sleep 0.02; done; umount -l "$0" && : > "$0/../pulled") &
				exec "$@"`
			withDisk := func(c *exec.Cmd) {
				c.Args = append([]string{"sh", "-c", script, usb, c.Path}, c.Args[1:]...)
				c.Path = "/bin/sh"
				c.SysProcAttr = &syscall.SysProcAttr{
					Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
					UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
					GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
				}
			}
			try := exec.Command("true")
			withDisk(try)
			try.Args[2] = `mount -t tmpfs tmpfs "$0" && umount "$0" && exec "$@"`
			if out, err := try.CombinedOutput(); err != nil {
				t.Skipf("this system does not allow a process with a disk of its own: %v %s", err, out)
			}

			e := prepare(t)
			e.init()
			e.wrap = withDisk
			e.launch()
			server := testssh.Start(t, testssh.Config{OnRead: func(string, int64) error { time.Sleep(20 * time.Millisecond); return nil }})
			for i := range 60 {
				server.WriteFile(fmt.Sprintf("/%02d.jpg", i), "picture")
			}
			var pictures []wire.Location
			from := e.addTrusted(server)
			for i := range 60 {
				pictures = append(pictures, wire.Location{Connection: from, Path: fmt.Sprintf("%02d.jpg", i)})
			}
			id := e.copy("", wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(usb+folder, "/")}, pictures...)
			e.halfWay(id, 5)
			if err := os.WriteFile(filepath.Join(base, "pull"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			got := e.await(id, "waiting", func(tr wire.Transfer) bool {
				return tr.State == wire.TransferWaiting || tr.State == wire.TransferFinished
			})
			if _, err := os.Stat(filepath.Join(base, "pulled")); err != nil {
				t.Fatalf("the disk is still there: %v", err)
			}
			if got.State != wire.TransferWaiting || got.Reason.Code != wire.CodePathNotFound || got.Files.Failed != 0 {
				t.Errorf("got %+v, %+v", got, got.Reason)
			}
			for _, action := range []string{"/pause", "/resume"} {
				e.transfer(http.MethodPost, id, action)
			}
			time.Sleep(time.Second)
			if again := e.transfer(http.MethodGet, id, ""); again.Files.Done != got.Files.Done {
				t.Errorf("without the disk, %d more files are done", again.Files.Done-got.Files.Done)
			}
			// Outside of its world nothing was ever mounted there, so this is the disk below. What
			// has begun just after the disk had gone is deleted with the next try. rclone may have
			// made a folder for it.
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
				below := readTree(t, usb)
				delete(below, "backup/")
				if len(below) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("on the disk below there are %v", below)
				}
			}
		})
	}
}
