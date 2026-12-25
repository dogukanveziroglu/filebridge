package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Disks are mounted in a thing: another one, and a folder of the same one, of which no number tells. Others are
// things themselves, and nothing is on one of them. What is on them stays, and the user hears where.
func TestEraseOnFTPWithDisks(t *testing.T) {
	if !withDisks(t) {
		return
	}
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		files := New(runtime)
		// The folders with the disks get other places, so what mount has noted leads nowhere, and the end of the
		// test would delete what is on them.
		t.Cleanup(func() {
			table, err := os.ReadFile("/proc/self/mountinfo")
			if err != nil {
				t.Error(err)
			}
			for line := range strings.Lines(string(table)) {
				if fields := strings.Fields(line); len(fields) > 4 && strings.HasPrefix(fields[4], to.root+"/") {
					if err := syscall.Unmount(fields[4], syscall.MNT_DETACH); err != nil {
						t.Error(err)
					}
				}
			}
		})
		to.write("precious/a", "A")
		to.write(ftpTrash+"/thing/b", "x")
		to.write(ftpTrash+"/thing/sub/c", "x")
		for _, name := range []string{"thing/usb", "thing/sub/same", "disk", "empty disk"} {
			folder(t, to.root, ftpTrash+"/"+name)
		}
		mount(t, "tmpfs", filepath.Join(to.root, ftpTrash, "thing/usb"), "tmpfs", "")
		mount(t, filepath.Join(to.root, "precious"), filepath.Join(to.root, ftpTrash, "thing/sub/same"), "", "")
		mount(t, filepath.Join(to.root, "precious"), filepath.Join(to.root, ftpTrash, "disk"), "", "")
		mount(t, "tmpfs", filepath.Join(to.root, ftpTrash, "empty disk"), "tmpfs", "")
		to.write(ftpTrash+"/thing/usb/folder/d", "D")
		for range 2 {
			news, err := eraseOnFTP(t.Context(), t, files, to, false, "thing", "disk", "empty disk")
			if err != nil {
				t.Fatal(err)
			}
			for name, isPartly := range map[string]bool{"thing": true, "disk": false, "empty disk": false} {
				if wantCode(t, news.ended[name], wire.CodeInUse); news.partly[name] != isPartly {
					t.Errorf("%s: partly %v", name, news.partly[name])
				}
			}
			to.wantFile(t, ftpTrash+"/disk/a", "A")
			if text := news.ended["thing"].Error(); !strings.Contains(text, "/usb") && !strings.Contains(text, "/same") {
				t.Errorf("the user cannot know where: %s", text)
			}
			to.wantFile(t, "precious/a", "A")
			found := 0
			for path, content := range tree(t, to.root) {
				if strings.HasSuffix(path, "/usb/folder/d") && content == "D" || strings.HasSuffix(path, "/same/a") {
					found++
				}
			}
			if found != 2 {
				t.Errorf("%d of 2 disks have their file", found)
			}
		}
	})
}
