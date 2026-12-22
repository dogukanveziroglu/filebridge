package acceptance

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const root = "../.."

// The import rule of section 3. It reads the files, not the packages, so that files for
// other systems and tests count too. The licence list, also a part of criterion 2, is
// checked in internal/licences.
func TestCriterion2OnlyRclImportsRclone(t *testing.T) {
	seen := false
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(imported, "github.com/rclone/") {
				continue
			}
			if strings.HasPrefix(path, filepath.Join(root, "internal", "rcl")+string(filepath.Separator)) {
				seen = true
			} else {
				t.Errorf("%s imports %s", path, imported)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Error("nobody imports rclone, so this test looks at the wrong files")
	}
}

// Clients of the engine must not carry rclone with them, not even through another package.
func TestCriterion2ClientsAreFreeOfRclone(t *testing.T) {
	const module = "github.com/dogukanveziroglu/filebridge/internal/"
	cmd := exec.Command("go", "list", "-deps", module+"wire", module+"home", module+"rcenv", module+"policy", module+"api", module+"client")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for pkg := range strings.Lines(string(out)) {
		if strings.HasPrefix(pkg, "github.com/rclone/") {
			t.Errorf("a client imports %s", strings.TrimSpace(pkg))
		}
	}
}
