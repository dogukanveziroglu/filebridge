package acceptance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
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

// Many functions of rclone replace or delete files by themselves, such as operations.Move and
// operations.Purge. So the engine uses only those that somebody has read. Before one is added here, look
// at what it does if the target exists, if it fails in the middle, and if there are symbolic links.
func TestOnlyKnownFunctionsOfRclone(t *testing.T) {
	known := []string{"Copy", "Mkdir", "Open"}
	const module = "github.com/rclone/rclone/fs/"
	seen := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(root, "internal", "rcl"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files := token.NewFileSet()
		f, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			switch imported {
			case module + "sync":
				t.Errorf("%s imports the sync of rclone, which moves and deletes files", path)
			case module + "operations":
				if spec.Name != nil {
					t.Errorf("%s gives the package operations another name, so nobody can see here what it uses", path)
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if used, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := used.X.(*ast.Ident); ok && pkg.Name == "operations" {
					seen[used.Sel.Name] = true
					if !slices.Contains(known, used.Sel.Name) {
						t.Errorf("%s uses operations.%s of rclone", files.Position(used.Pos()), used.Sel.Name)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 {
		t.Error("nobody uses the operations of rclone, so this test looks at the wrong files")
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
