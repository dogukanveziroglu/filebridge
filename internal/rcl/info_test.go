package rcl

import (
	"context"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// No file is read for the details. A disk would have to do that for a hash, as an SFTP server would, and rclone says so of both. But it does not say it
// of everything that is built on them.
func TestDetailsReadNoFile(t *testing.T) {
	r, s := testRuntime(t, nil)
	one, two := t.TempDir(), t.TempDir()
	write(t, one, "film")
	s.addDisk(t, "c_one", one)
	s.addDisk(t, "c_two", two)
	s.lensOn("c_hash", "hasher", on("c_two", ""))
	s.lensOn("c_union", "union", on("c_one", ""), on("c_hash", ""))
	s.lensOn("c_hashes", "union", on("c_hash", ""), on("c_hash", "docs"))
	write(t, two, "film")
	s.lensOn("c_parts", "chunker", on("c_two", ""))
	for _, id := range []string{"c_one", "c_union", "c_hashes", "c_parts"} {
		if err := r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
			i, err := b[0].Info(ctx, "film", wire.File)
			if err == nil && len(i.Hashes) != 0 {
				t.Errorf("%s: somebody has read the file: %v", id, i.Hashes)
			}
			return err
		}); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}
