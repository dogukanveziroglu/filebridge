package rcl

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
	"github.com/rclone/rclone/backend/local"
)

// The neighbours of a mount have the same names, types and attributes as in an ordinary local listing.
func TestEntriesBesideAMount(t *testing.T) {
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "docs/", "docs/Notes/", "docs/name\n.txt", "docs/1／2", "docs/bad\xff")
	if err := syscall.Mkfifo(filepath.Join(root, "docs/pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "docs/link")); err != nil {
		t.Fatal(err)
	}
	f := open(t, ctx, local.NewFs, root, nil)
	want, err := listFolder(ctx, f, "docs")
	if err != nil || !want.Complete {
		t.Fatalf("ordinary list: %+v, %v", want, err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "docs/NAS")); err != nil {
		t.Fatal(err)
	}
	var l contents
	if err := besideMounts(ctx, f.(*local.Fs), "docs", map[string]bool{"NAS": true}, &l); err != nil {
		t.Fatal(err)
	}
	others := slices.DeleteFunc(l.Entries, func(e wire.Entry) bool { return e.Name == "NAS" && e.Kind == wire.Folder })
	slices.SortFunc(others, func(a, b wire.Entry) int { return strings.Compare(a.Name, b.Name) })
	if len(l.Entries) != len(others)+1 || !reflect.DeepEqual(others, want.Entries) {
		t.Errorf("beside a mount: %+v, ordinary list: %+v", others, want.Entries)
	}
}

// Programs make and delete files beside a mount all the time. One that has gone since its name was read is no error of the folder.
func TestEntriesThatGoBesideAMount(t *testing.T) {
	ctx, root := listingContext(t), t.TempDir()
	write(t, root, "docs/", "docs/a.txt", "docs/b.txt")
	f := open(t, ctx, local.NewFs, root, nil)
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-stop:
				return
			default:
				_ = os.WriteFile(filepath.Join(root, "docs/c.lock"), nil, 0o600)
				_ = os.Remove(filepath.Join(root, "docs/c.lock"))
			}
		}
	}()
	defer func() { close(stop); <-ended }()
	for range 2000 {
		var l contents
		if err := besideMounts(ctx, f.(*local.Fs), "docs", map[string]bool{"NAS": true}, &l); err != nil {
			t.Fatal(err)
		}
		if others := slices.DeleteFunc(l.Entries, func(e wire.Entry) bool { return e.Name == "c.lock" }); len(others) != 2 {
			t.Fatalf("there is %+v", others)
		}
	}
}
