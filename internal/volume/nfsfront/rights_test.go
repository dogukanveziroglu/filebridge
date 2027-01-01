package nfsfront

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// Every procedure that the server knows is asked by this user, by root, by another user and by somebody without a name, with handles that this user has got. A
// new one fails here until somebody has decided who may use it. The server itself says no, so a method of the handler that forgets to look does no harm.
func TestWhoMayAskForWhat(t *testing.T) {
	const all, andRoot, alone = "user root another", "user root", "user"
	want := map[string]string{
		"GETATTR": all, "ACCESS": all, "READ": all, "WRITE": all, "COMMIT": all, "FSSTAT": all, "FSINFO": all, "PATHCONF": all, "LOOKUP": andRoot,
		"SETATTR": alone, "READLINK": alone, "CREATE": alone, "MKDIR": alone, "SYMLINK": alone, "MKNOD": alone, "REMOVE": alone, "RMDIR": alone, "RENAME": alone,
		"LINK": alone, "READDIR": alone, "READDIRPLUS": alone,
	}
	if names := slices.Sorted(maps.Keys(want)); !slices.Equal(names, slices.Sorted(slices.Values(nfs3.Procedures()))) {
		t.Fatalf("the server knows %q, and this test %q", nfs3.Procedures(), names)
	}
	files := map[string]string{"docs/a.txt": "one", "docs/empty/b.txt": "two"}
	s := newSaving(t, testssh.Config{}, files)
	before := filesIn(t, s.root)
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	server := nfs3.Serve(l, s.h, slog.New(slog.DiscardHandler))
	defer server.Close()
	c := nfs3test.Dial(t, l.Addr().String())
	c.By = ours
	ctx := t.Context()
	folder, err := c.Lookup(ctx, s.h.root.handle, "docs")
	if err != nil {
		t.Fatal(err)
	}
	file, err := c.Lookup(ctx, folder.Handle, "a.txt")
	if err != nil {
		t.Fatal(err)
	}

	asks := map[string]func(ctx context.Context, h nfs3.Handle) error{
		"GETATTR": func(ctx context.Context, h nfs3.Handle) error { _, err := c.GetAttr(ctx, h); return err },
		"SETATTR": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.SetAttr(ctx, c.By, h, nfs3.SetAttr{Size: new(uint64)}, nil)
			return err
		},
		"LOOKUP": func(ctx context.Context, h nfs3.Handle) error { _, err := c.Lookup(ctx, h, "a.txt"); return err },
		"ACCESS": func(ctx context.Context, h nfs3.Handle) error {
			_, _, err := c.Access(ctx, c.By, h, nfs3.AccessRead)
			return err
		},
		"READLINK": func(ctx context.Context, h nfs3.Handle) error { _, _, err := c.ReadLink(ctx, h); return err },
		"READ":     func(ctx context.Context, h nfs3.Handle) error { _, err := c.Read(ctx, h, 0, 3); return err },
		"WRITE": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.Write(ctx, h, 0, []byte("o"), nfs3.Unstable)
			return err
		},
		"CREATE": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.Create(ctx, c.By, h, "new", nfs3.Create{})
			return err
		},
		"MKDIR": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.MkDir(ctx, c.By, h, "new folder", nfs3.SetAttr{})
			return err
		},
		"SYMLINK": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.SymLink(ctx, c.By, h, "link", "a.txt", nfs3.SetAttr{})
			return err
		},
		"MKNOD":  func(ctx context.Context, h nfs3.Handle) error { _, err := c.MkPipe(ctx, h, "pipe"); return err },
		"REMOVE": func(ctx context.Context, h nfs3.Handle) error { _, err := c.Remove(ctx, h, "a.txt"); return err },
		"RMDIR":  func(ctx context.Context, h nfs3.Handle) error { _, err := c.RmDir(ctx, h, "empty"); return err },
		// Two handles: that of this user in the second place gives no right either.
		"RENAME": func(ctx context.Context, h nfs3.Handle) error {
			_, _, err := c.Rename(ctx, h, "a.txt", folder.Handle, "c.txt")
			return err
		},
		"LINK": func(ctx context.Context, h nfs3.Handle) error {
			_, _, err := c.Link(ctx, h, folder.Handle, "hard")
			return err
		},
		"READDIR": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.ReadDir(ctx, h, 0, nfs3.Verifier{}, false, 100)
			return err
		},
		"READDIRPLUS": func(ctx context.Context, h nfs3.Handle) error {
			_, err := c.ReadDir(ctx, h, 0, nfs3.Verifier{}, true, 100)
			return err
		},
		"FSSTAT":   func(ctx context.Context, h nfs3.Handle) error { _, err := c.FSStat(ctx, h); return err },
		"FSINFO":   func(ctx context.Context, h nfs3.Handle) error { _, err := c.FSInfo(ctx, h); return err },
		"PATHCONF": func(ctx context.Context, h nfs3.Handle) error { _, err := c.PathConf(ctx, h); return err },
		"COMMIT":   func(ctx context.Context, h nfs3.Handle) error { _, _, err := c.Commit(ctx, h, 0, 0); return err },
	}
	callers := []struct {
		name string
		by   *nfs3.Caller
	}{
		{"nobody", nil},
		{"another", &nfs3.Caller{UID: ours.UID + 1, GID: ours.GID, Groups: []uint32{0, ours.GID}}},
		{"root", &nfs3.Caller{}},
		{"user", ours}, // the last one, because it changes things
	}
	for _, caller := range callers {
		if caller.name == "user" {
			if after := filesIn(t, s.root); !maps.Equal(after, before) {
				t.Fatalf("somebody else has changed the server: %q", after)
			}
		}
		c.By = caller.by
		for _, name := range nfs3.Procedures() {
			may := slices.Contains(strings.Fields(want[name]), caller.name)
			for what, h := range map[string]nfs3.Handle{"a folder": folder.Handle, "a file": file.Handle} {
				ctx, end := context.WithTimeout(ctx, 30*time.Second)
				err := asks[name](ctx, h)
				end()
				if isRefused := errors.Is(err, nfs3.ErrAcces); isRefused == may {
					t.Errorf("%s of %s by %s: %v", name, what, caller.name, err)
				}
			}
		}
	}
}
