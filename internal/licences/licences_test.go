// Package licences holds a test only. It compares the licence of every module that
// is linked into the program with the reviewed list in reviewed.txt. See
// docs/design/engine.md, section 1. The list is not legal advice.
package licences

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	program  = "github.com/dogukanveziroglu/filebridge/cmd/filebridge"
	listName = "reviewed.txt"
)

// targets are the systems the program is built for. Each one links some modules
// that the others do not.
var targets = []string{"linux/amd64", "linux/arm64", "darwin/arm64", "darwin/amd64", "windows/amd64"}

// permissive lists the licences a new module may have.
var permissive = map[string]bool{
	"0BSD": true, "Apache-2.0": true, "BSD-2-Clause": true, "BSD-3-Clause": true,
	"CC0-1.0": true, "ISC": true, "MIT": true,
	"blessing": true, // the public domain, as SQLite puts it
}

// exceptions are the known modules with another licence. They come with full
// provider coverage; whether to keep them is question 5 in section 15.
var exceptions = map[string]string{
	"github.com/cloudsoda/sddl":             "LGPL-3.0",
	"github.com/hashicorp/go-cleanhttp":     "MPL-2.0",
	"github.com/hashicorp/go-retryablehttp": "MPL-2.0",
	"github.com/hashicorp/go-uuid":          "MPL-2.0",
}

func TestEveryLinkedModuleIsReviewed(t *testing.T) {
	// Reading go.mod here makes the test cache notice a changed dependency. It does
	// not see what the go command reads.
	if _, err := os.ReadFile("../../go.mod"); err != nil {
		t.Fatal(err)
	}
	linked, err := linkedModules()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(listName)
	if err != nil {
		t.Fatal(err)
	}
	reviewed, err := parse(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range compare(linked, reviewed) {
		t.Error(problem)
	}
}

// module is one linked module.
type module struct {
	hash  string   // of all licence files
	files []string // full paths, sorted
}

// linkedModules returns the modules of all targets by path. It asks for builds with
// and without cgo, because a developer's own build on a Mac links one more module.
func linkedModules() (map[string]module, error) {
	files := make(map[string]map[string]bool)
	errs := make([]error, 2*len(targets))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			found, err := licenceFiles(targets[i/2], fmt.Sprint(i%2))
			errs[i] = err
			mu.Lock()
			defer mu.Unlock()
			for path, names := range found {
				if files[path] == nil {
					files[path] = make(map[string]bool)
				}
				maps.Copy(files[path], names)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	modules := make(map[string]module, len(files))
	for path, names := range files {
		m := module{files: slices.Sorted(maps.Keys(names))}
		h := sha256.New()
		for _, name := range m.files {
			data, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(h, "%x\n", sha256.Sum256(data))
		}
		m.hash = hex.EncodeToString(h.Sum(nil))[:16]
		modules[path] = m
	}
	return modules, nil
}

// licenceFiles returns the licence files that apply to the linked packages of each
// module: those in the folder of a package and in every folder above it, up to the
// top of the module. Copied code often has its own licence further down.
func licenceFiles(target, cgo string) (map[string]map[string]bool, error) {
	goos, goarch, _ := strings.Cut(target, "/")
	cmd := exec.Command("go", "list", "-deps",
		"-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Dir}}\t{{$.Dir}}{{end}}{{end}}", program)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED="+cgo)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list for %s: %w\n%s", target, err, stderr.String())
	}

	found := make(map[string]map[string]bool)
	for line := range strings.Lines(string(out)) {
		parts := strings.Split(strings.TrimSpace(line), "\t")
		if len(parts) != 3 {
			continue // a package of the standard library or of this module
		}
		path, top, dir := parts[0], parts[1], parts[2]
		if found[path] == nil {
			found[path] = make(map[string]bool)
		}
		for ; strings.HasPrefix(dir, top); dir = filepath.Dir(dir) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				if !e.IsDir() && licenceName.MatchString(e.Name()) {
					found[path][filepath.Join(dir, e.Name())] = true
				}
			}
		}
	}
	return found, nil
}

var licenceName = regexp.MustCompile(`(?i)licen[cs]e|^copying|^copyright`)

// entry is one line of the reviewed list.
type entry struct {
	licences []string
	hash     string
}

func parse(data []byte) (map[string]entry, error) {
	reviewed := make(map[string]entry)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; scanner.Scan(); n++ {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s:%d: want module, licences and hash", listName, n)
		}
		if _, ok := reviewed[fields[0]]; ok {
			return nil, fmt.Errorf("%s:%d: %s is listed twice", listName, n, fields[0])
		}
		reviewed[fields[0]] = entry{strings.Split(fields[1], ","), fields[2]}
	}
	return reviewed, scanner.Err()
}

// compare returns every difference between the program and the list.
func compare(linked map[string]module, reviewed map[string]entry) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, path := range slices.Sorted(maps.Keys(linked)) {
		m := linked[path]
		files := strings.Join(m.files, "\n\t")
		e, ok := reviewed[path]
		switch {
		case len(m.files) == 0:
			report("%s has no licence file, so it must not be linked", path)
		case !ok:
			report("%s is not reviewed. Read its licence and add a line to %s:\n\t%s LICENCE %s\nFiles:\n\t%s",
				path, listName, path, m.hash, files)
		case e.hash != m.hash:
			report("the licence text of %s has changed. Read it again and set the hash to %s. Files:\n\t%s",
				path, m.hash, files)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(reviewed)) {
		if _, ok := linked[path]; !ok {
			report("%s is not linked any more. Remove its line from %s", path, listName)
		}
		for _, licence := range reviewed[path].licences {
			if !permissive[licence] && exceptions[path] != licence {
				report("%s has the licence %s, which is not permissive. The project owner has to decide", path, licence)
			}
		}
	}
	return problems
}

func TestCompare(t *testing.T) {
	linked := map[string]module{"example.org/a": {hash: "1", files: []string{"LICENSE"}}}
	tests := []struct {
		name string
		list string
		want string // part of the only problem; empty for none
	}{
		{"reviewed", "# a comment\n\nexample.org/a MIT,ISC 1\n", ""},
		{"missing", "", "is not reviewed"},
		{"changed", "example.org/a MIT 2", "has changed"},
		{"not linked", "example.org/a MIT 1\nexample.org/b MIT 1", "example.org/b is not linked"},
		{"not permissive", "example.org/a MIT,GPL-3.0 1", "GPL-3.0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reviewed, err := parse([]byte(test.list))
			if err != nil {
				t.Fatal(err)
			}
			problems := compare(linked, reviewed)
			if test.want == "" {
				if len(problems) != 0 {
					t.Errorf("got %q, want no problem", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], test.want) {
				t.Errorf("got %q, want one problem with %q", problems, test.want)
			}
		})
	}

	reviewed := map[string]entry{"example.org/a": {[]string{"MIT"}, "1"}}
	if problems := compare(map[string]module{"example.org/a": {hash: "1"}}, reviewed); len(problems) != 1 {
		t.Errorf("a module without a licence file: got %q, want one problem", problems)
	}
	for _, list := range []string{"example.org/a MIT", "example.org/a MIT 1\nexample.org/a MIT 1"} {
		if _, err := parse([]byte(list)); err == nil {
			t.Errorf("parse accepted %q", list)
		}
	}
}
