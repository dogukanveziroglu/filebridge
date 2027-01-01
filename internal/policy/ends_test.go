package policy

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The library for SFTP says "connection lost: EOF" of a line that has broken, and that error has io.EOF in it. errors.Is takes it for the end of the file, and
// the half of a file for all of it. So whoever reads content compares with io.EOF itself, which is also all that io.Reader promises. Only whoever asks
// whether a connection has ended may look into an error for it.
func TestNobodyTakesABrokenLineForAnEnd(t *testing.T) {
	aboutConnections := []string{"internal/rcl/dead.go", "internal/rcl/do.go", "internal/rcl/errors.go", "internal/rcl/ftp_connection.go", "internal/rcl/plainly.go"}
	looks := regexp.MustCompile(`errors\.Is\([^()]*, io\.EOF\)`)
	files := 0
	for _, folder := range []string{"changes", "compare", "cryptomator", "engine", "jobs", "preview", "queue", "rcl", "spool", "volume", "walk"} {
		root := filepath.Join("..", folder)
		if _, err := os.Stat(root); err != nil {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files++
			text, err := os.ReadFile(path)
			name := "internal/" + strings.TrimPrefix(filepath.ToSlash(path), "../")
			if looks.Match(text) && !slices.Contains(aboutConnections, name) {
				t.Errorf("%s has %q: say err == io.EOF there, or name the file here if it asks about a connection", name, looks.Find(text))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Errorf("only %d files were read", files)
	}
}
