package policy

import (
	"bufio"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestExecPackages compares every package in the program that imports os/exec with
// the reviewed list, so an upgrade cannot add a way to start programs unnoticed.
func TestExecPackages(t *testing.T) {
	reviewed := map[string]bool{}
	f, err := os.Open("testdata/exec_packages.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for lines := bufio.NewScanner(f); lines.Scan(); {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pkg, note, _ := strings.Cut(line, " ")
		if strings.TrimSpace(note) == "" {
			t.Errorf("%s: say how it can be reached", pkg)
		}
		reviewed[pkg] = false // not seen yet
	}

	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, pkg := range execPackages(t, goos) {
			if _, ok := reviewed[pkg]; !ok {
				t.Errorf("%s: %s imports os/exec and is not in testdata/exec_packages.txt", goos, pkg)
			}
			reviewed[pkg] = true
		}
	}
	for pkg, seen := range reviewed {
		if !seen {
			t.Errorf("%s no longer imports os/exec: remove it from testdata/exec_packages.txt", pkg)
		}
	}
}

func execPackages(t *testing.T, goos string) []string {
	const format = `{{if not .Standard}}{{.ImportPath}}{{range .Imports}} {{.}}{{end}}{{end}}`
	cmd := exec.Command("go", "list", "-deps", "-f", format, "../../cmd/filebridge")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0", "GOFLAGS=-mod=readonly")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list for %s: %v", goos, err)
	}
	var pkgs []string
	for line := range strings.Lines(string(out)) {
		if fields := strings.Fields(line); len(fields) > 0 && slices.Contains(fields[1:], "os/exec") {
			pkgs = append(pkgs, fields[0])
		}
	}
	return pkgs
}
