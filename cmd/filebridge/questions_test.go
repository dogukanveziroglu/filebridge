package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestWording(t *testing.T) {
	for _, test := range []struct{ provider, name, title string }{
		{"onedrive", "config_type", "Which files?"},
		{"jottacloud", "config_type", "How do you want to sign in?"},
		{"another", "config_type", "Title of config_type"},
		{"onedrive", "config_site", "Which site?"},
		{"another", "config_site", "Which site?"},
	} {
		if title, _ := wording(test.provider, question(test.name, wire.QuestionText, "").Question); title != test.title {
			t.Errorf("%s asks %q, want %q", test.provider, title, test.title)
		}
	}
	if title, _ := wording("another", &wire.Question{Name: "config_new"}); title != "config_new" {
		t.Errorf("a question without a text is %q", title)
	}
}

// The words here belong to names that rclone can change.
func TestNamesOfQuestions(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone").Output()
	folder := strings.TrimSpace(string(out))
	if err != nil || folder == "" {
		t.Skipf("the source of rclone is not here: %v", err)
	}
	var source strings.Builder
	for _, part := range []string{"backend", "lib/oauthutil", "fs/config"} {
		err := filepath.WalkDir(filepath.Join(folder, part), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := os.ReadFile(path)
			source.Write(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	all := source.String()
	for key := range questions {
		name := key[strings.Index(key, "/")+1:]
		if !strings.Contains(all, `"`+name+`"`) {
			t.Errorf("rclone does not ask for %s", name)
		}
	}
}
