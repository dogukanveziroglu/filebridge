//go:build unix

package rcl

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// A list says which names it leaves out, but only if these are all. Otherwise somebody could take the rest for complete.
func TestDeadNames(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	write(t, root, "outside.txt", "complete/", "complete/a.txt", "empty/",
		"docs/", "docs/a.txt", "docs/sub/", "docs/sub/b.txt", "pipe/", "pipe/a.txt", "only/",
		"strange/", "strange/a.txt", `strange/..\x`, "twins/", "twins/a.txt", "twins/a‛b", "twins/a‛‛b", "trash/", "trash/op1/")
	for name, target := range map[string]string{
		"docs/leads out": "../outside.txt", "docs/dead": "nowhere", "only/dead": "nowhere", "strange/dead": "nowhere", "twins/dead": "nowhere",
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(syscall.Mkfifo(filepath.Join(root, "pipe/pipe"), 0o600),
		syscall.Mkfifo(filepath.Join(root, "docs/pipe"), 0o600)); err != nil {
		t.Fatal(err)
	}
	server := trustedServer(t, s, "c_ssh", testssh.Config{Dir: root, Program: testssh.OpenSSH(t)})
	options := server.Options()
	options["pass"], options["encoding"] = obscure.MustObscure(options["pass"]), "Slash"
	s.add("c_chosen", "sftp", options)
	want := func(id, path string, complete bool, shown []string, dead ...string) {
		t.Helper()
		l, err := r.List(t.Context(), id, path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			return
		}
		slices.Sort(l.Dead)
		if l.Complete != complete || !slices.Equal(names(l), shown) || !slices.Equal(l.Dead, dead) {
			t.Errorf("%s: complete %t, %q and dead %q, want %t, %q and dead %q; %q", path, l.Complete, names(l), l.Dead, complete, shown, dead, l.Warnings)
		}
	}
	want("c_ssh", "complete", true, []string{"a.txt"})
	want("c_ssh", "empty", true, nil)
	want("c_ssh", "docs", false, []string{"a.txt", "leads out", "sub"}, "dead", "pipe")
	want("c_ssh", "pipe", false, []string{"a.txt"}, "pipe")
	want("c_ssh", "only", false, nil, "dead")
	// Something else can be missing here.
	want("c_ssh", "strange", false, []string{"a.txt"})
	want("c_chosen", "twins", false, []string{"a.txt"})

	// The rename into the trash changes where a relative link leads to.
	if err := os.Rename(filepath.Join(root, "docs"), filepath.Join(root, "trash/op1/docs")); err != nil {
		t.Fatal(err)
	}
	want("c_ssh", "trash/op1/docs", false, []string{"a.txt", "sub"}, "dead", "leads out", "pipe")

	// On this computer such things are in the list.
	if err := s.Add(store.Connection{ID: "c_disk", Label: "c_disk", Type: "local", Root: root}); err != nil {
		t.Fatal(err)
	}
	l, err := r.List(t.Context(), "c_disk", "pipe")
	if err != nil || !l.Complete || l.Dead != nil || len(l.Entries) != 2 || l.Entries[1].Kind != wire.Special {
		t.Errorf("on the disk: %+v, %v", l, err)
	}
}
