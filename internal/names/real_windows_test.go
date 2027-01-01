package names

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRealPathOnWindows(t *testing.T) {
	base, err := RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(base, "People", strings.Repeat("a", 150), strings.Repeat("b", 150))
	if err := errors.Join(os.MkdirAll(deep, 0o700), os.WriteFile(filepath.Join(deep, "file.txt"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(base, "junction")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, filepath.Join(base, "People")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	file := filepath.Join(deep, "file.txt")
	below, err := filepath.Rel(filepath.Join(base, "People"), file)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, `\\?\` + file, strings.ToUpper(file), filepath.ToSlash(file), filepath.Join(junction, below), `\\?\` + filepath.Join(junction, below)} {
		if got, err := RealPath(path); err != nil || got != file {
			t.Errorf("%s: got %s, %v", path, got, err)
		}
	}
	if got, err := RealPath(junction); err != nil || got != filepath.Join(base, "People") {
		t.Errorf("the junction: got %s, %v", got, err)
	}
	for _, path := range []string{filepath.Join(base, "none"), filepath.Join(base, "none", "below")} {
		if got, err := RealPath(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: got %s, %v; want fs.ErrNotExist", path, got, err)
		}
	}
}

// Both marks work wherever the system takes a path, so whoever asks where one leads has to know both.
func TestBothMarksOfWindows(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{`\\?\`, `\??\`} {
		if got, err := os.Stat(mark + file); err != nil || !os.SameFile(got, want) || Usual(mark+file) != file {
			t.Errorf("%s: %v, and it means %s", mark, err, Usual(mark+file))
		}
	}
}
