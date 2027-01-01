//go:build unix

package acceptance

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// A real browser opens a file in a program, which this test is; ui/e2e/edit.spec.ts.
func TestEditInBrowser(t *testing.T) {
	s := startScreens(t)
	dir := t.TempDir()
	put(t, dir, map[string]string{"notes.txt": "first", "photo.jpg": "MZ\x90\x00\x03\x00", "beside": "b"})
	id := s.addTrusted(testssh.Start(t, testssh.Config{Dir: dir}))
	file := ""
	s.browse("edit", map[string]func() any{
		"ui": func() any { return s.open(id + ":") },
		"opened": func() any {
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if name, err := os.ReadFile(s.opened); err == nil {
					file = string(name)
					_ = os.Remove(s.opened)
					return file
				}
			}
			return "nothing was opened"
		},
		"save":   func() any { save(t, file, "second"); return nil },
		"backup": func() any { save(t, file+".bak", "first"); return file + ".bak" },
		"tidy": func() any { // the program has shown the folder of it before
			if err := os.Remove(filepath.Join(file, "notes.txt.bak")); err != nil {
				t.Error(err)
			}
			return nil
		},
		"conflict": func() any {
			put(t, dir, map[string]string{"notes.txt": "by somebody else"})
			save(t, file, "third")
			return nil
		},
	})
	if text, err := os.ReadFile(filepath.Join(dir, "notes.txt")); err != nil || string(text) != "third" {
		t.Errorf("the server has %q, %v", text, err)
	}
	if old := trashed(t, dir); !slices.Contains(old, "by somebody else") || !slices.Contains(old, "first") {
		t.Errorf("the trash has %q", old)
	}
	if name, err := os.ReadFile(s.opened); err == nil {
		t.Errorf("a program was opened: %s", name)
	}
}
