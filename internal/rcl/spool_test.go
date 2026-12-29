package rcl

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
)

// The spool is a connection of its own, also in a folder whose name has everything that rclone writes in another way. The store does not
// know it, and without a spool there is none.
func TestSpool(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("such names are not possible here")
	}
	folder := filepath.Join(t.TempDir(), "a:b", "x／y‛z", "\x01 ␀ ", "spool")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "7"), []byte("saved"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, s := runtimeWithSpool(t, folder, t.Output(), nil)
	err := r.Use(t.Context(), []string{wire.SpoolID}, func(ctx context.Context, b []*Backend) error {
		_, entry, err := b[0].Find(ctx, "7")
		if err == nil && (entry.Size == nil || *entry.Size != 5) {
			t.Errorf("found %+v", entry)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
	if !r.IsLocal(wire.SpoolID) {
		t.Error("the spool is at a server")
	}
	if _, err := s.Connection(wire.SpoolID); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("the store knows it: %v", err)
	}
}

func TestNoSpool(t *testing.T) {
	r, _ := testRuntime(t, nil)
	wantCode(t, r.use(t.Context(), wire.SpoolID, func(context.Context, fs.Fs) error { return nil }), wire.CodeNotFound)
	if r.IsLocal(wire.SpoolID) {
		t.Error("there is a spool")
	}
}
