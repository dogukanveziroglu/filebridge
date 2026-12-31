//go:build unix

package acceptance

import (
	"testing"
)

// An FTP server never says for certain that something is missing. Programs can make new files and folders there all the same, and the server
// gets what a disk would have.
func TestVolumeOnAnFTPServer(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"vsftpd", "ProFTPD"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := startToSave(t)
			p, disk := realServers[name].start(e), t.TempDir()
			for _, root := range []string{p.root, disk} {
				put(t, root, map[string]string{"there.txt": "old\n", "docs/one.txt": "1\n", "old/two.txt": "2\n"})
			}
			v := e.mounted(p.connection, "--name", "NAS", "--write")
			run := func(script string) {
				t.Helper()
				onDisk := v
				onDisk.Place = disk
				if got, want := sh(t, v, script), sh(t, onDisk, script); got != want {
					t.Errorf("%s\nsays: %s\nand on a disk: %s", script, got, want)
				}
			}
			run(`cd "$M"; echo more >>there.txt; echo $?; echo new >new.txt; echo $?; echo in >docs/in.txt; echo $?; mkdir folder folder/deep; echo $?; cat new.txt docs/in.txt`)
			run(`cd "$M"; echo draft >draft.tmp && mv draft.tmp folder/deep/saved.txt; echo $?; cp -p docs/one.txt folder/copy.txt; echo $?; mkdir docs 2>/dev/null; echo $?; cat folder/*.txt`)
			if left := e.sent(); len(left) > 0 {
				t.Fatalf("not sent: %+v", left)
			}
			run(`cd "$M"; mv new.txt docs/moved.txt; echo $?; rm -r old; echo $?; ls`)
			if left := e.sent(); len(left) > 0 {
				t.Fatalf("not sent: %+v", left)
			}
			compareTrees(t, "the server", texts(t, p.root), texts(t, disk))
		})
	}
}
