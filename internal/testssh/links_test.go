package testssh

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// What each habit says about a link to an empty folder and does with it.
func TestLinks(t *testing.T) {
	made := "made \xff"
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		made = "made" // its disks do not take the other one
	}
	for habit, want := range map[Links]struct {
		isListed, isDescribed, hasTarget bool // as a link
		movesLink, removesTarget         bool
	}{
		Honest:       {isListed: true, isDescribed: true, hasTarget: true, movesLink: true},
		LikeProFTPD:  {isListed: true, hasTarget: true, removesTarget: true},
		ListsTargets: {isDescribed: true, hasTarget: true, movesLink: true},
		NoLstat:      {hasTarget: true, movesLink: true},
		NoReadlink:   {movesLink: true},
	} {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		at := func(name string) string { return filepath.Join(dir, name) }
		isLink := func(name string) bool {
			info, err := os.Lstat(at(name))
			return err == nil && info.Mode()&os.ModeSymlink != 0
		}
		for _, name := range []string{"moved", "removed"} {
			if err := errors.Join(os.Mkdir(at(name), 0o700), os.Symlink(name, at("to "+name))); err != nil {
				t.Fatal(err)
			}
		}
		key := NewKey(t, ssh.KeyAlgoED25519)
		s := Start(t, Config{
			Dir: dir, Links: habit, HostKeys: []ssh.Signer{key},
			OnDisk: func(string) uint64 { return 7 }, Owner: func(string) uint32 { return 4711 }, Garbles: true,
		})
		conn, err := dial(s, ssh.Password(Password), key.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		client, err := sftp.NewClient(conn)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := client.ReadDir(dir)
		if err != nil || len(entries) != 4 {
			t.Fatalf("habit %d: %d entries, %v", habit, len(entries), err)
		}
		for _, entry := range entries {
			if entry.Name() == "to moved" && entry.Mode()&os.ModeSymlink != 0 != want.isListed {
				t.Errorf("habit %d: a list says %v", habit, entry.Mode())
			}
		}
		if info, err := client.Lstat(at("to moved")); err != nil || info.Mode()&os.ModeSymlink != 0 != want.isDescribed {
			t.Errorf("habit %d: LSTAT says %v, %v", habit, info, err)
		}
		if _, err := client.ReadLink(at("to moved")); err == nil != want.hasTarget {
			t.Errorf("habit %d: READLINK says %v", habit, err)
		}
		if info, err := client.Lstat(dir); err != nil || info.Sys().(*sftp.FileStat).UID != 4711 {
			t.Errorf("habit %d: LSTAT says %v, %v", habit, info, err)
		}
		if _, err := client.ReadLink(at("moved")); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("habit %d: READLINK of a folder says %v", habit, err)
		}
		if err := client.Symlink(".", at(made)); err != nil || !isLink(made) {
			t.Errorf("habit %d: SYMLINK says %v", habit, err)
		}
		if err := client.Symlink(at("other"), "."); err == nil || isLink("other") {
			t.Errorf("habit %d: SYMLINK takes the names in the other order", habit)
		}
		if entries, err := client.ReadDir(dir); err != nil || !slices.ContainsFunc(entries, func(entry os.FileInfo) bool { return entry.Name() == strings.ToValidUTF8(made, "\ufffd") }) {
			t.Errorf("habit %d: the garbled name is missing: %v, %v", habit, entries, err)
		}
		if disk, err := client.StatVFS(dir); err != nil || disk.Fsid != 7 {
			t.Errorf("habit %d: %v, %v", habit, disk, err)
		}
		if err := client.Rename(at("to moved"), at("new")); err != nil || isLink("new") != want.movesLink {
			t.Errorf("habit %d: RENAME moves the link: %t, %v", habit, isLink("new"), err)
		}
		_ = client.RemoveDirectory(at("to removed"))
		if _, err := os.Lstat(at("removed")); errors.Is(err, os.ErrNotExist) != want.removesTarget || !isLink("to removed") {
			t.Errorf("habit %d: RMDIR has left the folder with %v, and the link: %t", habit, err, isLink("to removed"))
		}
		if err := client.Remove(at("to removed")); err != nil || isLink("to removed") {
			t.Errorf("habit %d: REMOVE says %v", habit, err)
		}
		_ = conn.Close()
	}
}
