package rcl

import (
	"context"
	"errors"
	"fmt"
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

// TestSmallFilesOverABrokenLine breaks the connection while a file is read, alone or as the last of many. Nobody may take that for a file without content.
func TestSmallFilesOverABrokenLine(t *testing.T) {
	var server *testssh.Server
	r, s := testRuntime(t, nil)
	server = trustedServer(t, s, "c_ssh", testssh.Config{OnRead: func(path string, _ int64) error {
		if path == "/last" {
			server.DropConnections()
			return errors.New("nobody hears this")
		}
		return nil
	}})
	server.WriteFile("/last", "content")
	var paths []string
	for i := range 100 {
		paths = append(paths, fmt.Sprint(i))
		server.WriteFile("/"+paths[i], "content")
	}
	for _, some := range [][]string{{"last"}, append(paths, "last")} {
		var got [][]byte
		err := r.UseSoon(t.Context(), "c_ssh", func(ctx context.Context, b *Backend) (err error) {
			got, err = b.SmallFiles(ctx, some, 99)
			return err
		})
		if wire.CodeOf(err) != wire.CodeRemoteUnreachable || got != nil {
			t.Errorf("of %d files, got %q, %v", len(some), got, err)
		}
	}
}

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
	var isRefused atomic.Bool
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1); isRefused.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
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
	isRefused.Store(true)
	before := requests.Load()
	if err := r.UseSoon(t.Context(), "c_dav", func(ctx context.Context, b *Backend) error {
		_, err := b.SmallFiles(ctx, paths, 99)
		return err
	}); wire.CodeOf(err) != wire.CodeRemoteAuthFailed || requests.Load()-before > 2*smallOnDAV {
		t.Errorf("a password that is wrong by now was sent %d times: %v", requests.Load()-before, err)
	}
	web.Close()
	if err := r.UseSoon(t.Context(), "c_dav", func(ctx context.Context, b *Backend) error {
		_, err := b.SmallFiles(ctx, paths, 99)
		return err
	}); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("a server that is away: %v", err)
	}
}
