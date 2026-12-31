package rcl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/net/webdav"
)

// TestSmallFiles reads many of them together, and what is no small file is left to whoever asks for it alone.
func TestSmallFiles(t *testing.T) {
	folder := t.TempDir()
	if err := os.MkdirAll(filepath.Join(folder, "a/folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	var paths []string
	want := map[int]string{}
	for i := range 200 {
		name := "a/" + strings.Repeat("x", i+1)
		paths = append(paths, name)
		if i%10 == 3 {
			continue // it is not there
		}
		if want[i] = strings.Repeat("y", i%50); i == 70 {
			want[i] = strings.Repeat("y", 100)
		}
		if err := os.WriteFile(filepath.Join(folder, name), []byte(want[i]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths[5] = "a/folder"
	delete(want, 5)
	delete(want, 70) // it is too long
	r, s := testRuntime(t, nil)
	trustedServer(t, s, "c_ssh", testssh.Config{Dir: folder})
	var requests atomic.Int64
	files := &webdav.Handler{FileSystem: webdav.Dir(folder), LockSystem: webdav.NewMemLS()}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		files.ServeHTTP(w, r)
	}))
	defer web.Close()
	s.add("c_dav", "webdav", map[string]string{"url": web.URL, "vendor": "other"})
	if err := s.Add(store.Connection{ID: "c_disk", Type: "local", Root: folder}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c_ssh", "c_dav"} {
		var got [][]byte
		read := func(ctx context.Context, b *Backend) (err error) {
			before := requests.Load()
			got, err = b.SmallFiles(ctx, paths, 99)
			if n := requests.Load() - before; n > int64(len(paths)) {
				t.Errorf("%s: %d requests for %d files", id, n, len(paths))
			}
			return err
		}
		if err := r.UseSoon(t.Context(), id, read); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		for i := range paths {
			if text, is := want[i]; is != (got[i] != nil) || string(got[i]) != text {
				t.Errorf("%s: %s is %q, want %q", id, paths[i], got[i], text)
			}
		}
	}
	err := r.UseSoon(t.Context(), "c_disk", func(ctx context.Context, b *Backend) error {
		_, err := b.SmallFiles(ctx, paths, 99)
		return err
	})
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("on a disk: %v", err)
	}
	web.Close()
	if err := r.UseSoon(t.Context(), "c_dav", func(ctx context.Context, b *Backend) error {
		_, err := b.SmallFiles(ctx, paths, 99)
		return err
	}); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("a server that is away: %v", err)
	}
}
