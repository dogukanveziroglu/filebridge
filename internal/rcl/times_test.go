package rcl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
)

// Somebody else puts a file of the same size there, right after the look and in the same second. The disk of this computer tells the two apart.
func TestSetTimeOfAnotherFileFromTheSameSecond(t *testing.T) {
	r, s := testRuntime(t, nil)
	name := filepath.Join(t.TempDir(), "a")
	saves := func(text string, at time.Time) {
		if err := errors.Join(os.WriteFile(name, []byte(text), 0o600), os.Chtimes(name, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Add(store.Connection{ID: "c_disk", Label: "disk", Type: "local", Root: filepath.Dir(name)}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2025, 6, 7, 8, 9, 10, 100_000_000, time.UTC)
	saves("text", at)
	err := r.UseSoon(t.Context(), "c_disk", func(ctx context.Context, b *Backend) error {
		is, err := b.Look(ctx, "a")
		if err != nil {
			return err
		}
		saves("next", at.Add(time.Second/2))
		return b.SetTime(ctx, "a", is, at.Add(-time.Hour))
	})
	if info, statErr := os.Stat(name); !errors.Is(err, ErrOther) || statErr != nil || !info.ModTime().Equal(at.Add(time.Second/2)) {
		t.Errorf("got %v, and the file of somebody else has %v, %v", err, info.ModTime(), statErr)
	}
}
