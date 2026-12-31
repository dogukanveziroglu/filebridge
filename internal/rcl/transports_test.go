package rcl

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rclone/rclone/fs/fshttp"
)

// sourceOf returns the Go files of a folder that are no tests, by their path below it.
func sourceOf(t *testing.T, folder string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(folder, func(at string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go") {
			return err
		}
		content, err := os.ReadFile(at)
		below, _ := filepath.Rel(folder, at)
		files[filepath.ToSlash(below)] = string(content)
		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("%s: %d files, %v", folder, len(files), err)
	}
	return files
}

// A provider that shares the transport and is not in sharesTransport would get that of another connection with its accepted certificate, or
// give its own to one. A new version of rclone can bring one.
func TestWhoSharesTheTransport(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone").Output()
	if err != nil {
		t.Fatal(err)
	}
	var folders []string
	for name, text := range sourceOf(t, filepath.Join(strings.TrimSpace(string(out)), "backend")) {
		if folder, _, _ := strings.Cut(name, "/"); strings.Contains(text, "fshttp.NewTransport(") || strings.Contains(text, "azureblob/auth\"") {
			folders = append(folders, folder)
		}
	}
	slices.Sort(folders)
	if folders = slices.Compact(folders); !slices.Equal(folders, sharesTransport) {
		t.Errorf("rclone has %v, and sharesTransport %v", folders, sharesTransport)
	}
}

// Many connections that take their transport at the same time never get that of another one.
func TestEveryTurnHasItsOwnTransport(t *testing.T) {
	testRuntime(t, nil)
	strict := fshttp.NewTransport(t.Context())
	var mu sync.Mutex
	all := map[*fshttp.Transport]int{strict: -1}
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			errOfOpening := errors.New("as if there were no server")
			err := withOwnTransport(t.Context(), func(ctx context.Context) error {
				own := fshttp.NewTransport(ctx)
				if i%2 == 0 {
					_ = ctx.Err() // as every backend asks before it connects; without that, the turn ends with the opening
				}
				mu.Lock()
				defer mu.Unlock()
				if other, isThere := all[own]; isThere {
					t.Errorf("%d has the transport of %d", i, other)
				}
				all[own] = i
				return errOfOpening
			})
			if err != errOfOpening {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	after := fshttp.NewTransport(t.Context())
	if _, isThere := all[after]; isThere || after.TLSClientConfig.InsecureSkipVerify {
		t.Error("whoever comes without a turn gets the transport of a connection")
	}
}
