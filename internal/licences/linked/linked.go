// Package linked finds out which modules of others are in the program for a system, and under which licences. Only the test of the
// list and scripts/release.sh use it. See docs/design/engine.md, section 1. The list is no legal advice.
package linked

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
)

const (
	program = "github.com/dogukanveziroglu/filebridge/cmd/filebridge"
	// Go is the name of what is in every program that Go builds: its runtime and its standard library.
	Go = "go"
)

// Targets are the systems the program is built for. Each one links some modules
// that the others do not.
var Targets = []string{"linux/amd64", "linux/arm64", "darwin/arm64", "darwin/amd64", "windows/amd64", "windows/arm64"}

// permissive lists the licences a new module may have.
var permissive = map[string]bool{
	"0BSD": true, "Apache-2.0": true, "BSD-2-Clause": true, "BSD-3-Clause": true,
	"CC0-1.0": true, "ISC": true, "MIT": true,
	"blessing": true, // the public domain, as SQLite puts it
}

// exceptions are the known modules with another licence. They come with full
// provider coverage; what they ask for is in docs/release.md.
var exceptions = map[string]string{
	"github.com/cloudsoda/sddl":             "LGPL-3.0",
	"github.com/hashicorp/go-cleanhttp":     "MPL-2.0",
	"github.com/hashicorp/go-retryablehttp": "MPL-2.0",
	"github.com/hashicorp/go-uuid":          "MPL-2.0",
	"golang.org/x/net":                      "MPL-2.0", // the Public Suffix List in its package publicsuffix, for the cookies of rclone
}

// Module is one linked module.
type Module struct {
	Version string
	Files   []string // the full paths of its licences and notices, sorted
	hash    string   // of all of them
}

// Modules returns the modules of some targets by path. It asks for builds with cgo too if both is set, because a
// developer's own build on a Mac links one more module.
func Modules(targets []string, both bool) (map[string]Module, error) {
	builds := make([][2]string, 0, 2*len(targets))
	for _, target := range targets {
		builds = append(builds, [2]string{target, "0"})
		if both {
			builds = append(builds, [2]string{target, "1"})
		}
	}
	files, versions := make(map[string]map[string]bool), make(map[string]string)
	errs := make([]error, len(builds))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, build := range builds {
		wg.Go(func() {
			found, versionOf, err := licenceFiles(build[0], build[1])
			errs[i] = err
			mu.Lock()
			defer mu.Unlock()
			maps.Copy(versions, versionOf)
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

	modules := make(map[string]Module, len(files))
	for path, names := range files {
		m := Module{Version: versions[path], Files: slices.Sorted(maps.Keys(names))}
		h := sha256.New()
		for _, name := range m.Files {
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
func licenceFiles(target, cgo string) (map[string]map[string]bool, map[string]string, error) {
	goos, goarch, _ := strings.Cut(target, "/")
	env := append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED="+cgo)
	out, err := goCommand(env, "list", "-deps",
		"-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}\t{{$.Dir}}{{end}}{{end}}", program)
	if err != nil {
		return nil, nil, err
	}
	about, err := goCommand(env, "env", "GOROOT", "GOVERSION")
	if err != nil {
		return nil, nil, err
	}
	// Folders below have licences of code that is only in special builds, such as BoringCrypto.
	root, version, _ := strings.Cut(strings.TrimSpace(about), "\n")
	found := map[string]map[string]bool{Go: {filepath.Join(strings.TrimSpace(root), "LICENSE"): true}}
	versions := map[string]string{Go: strings.TrimPrefix(version, "go")}
	for line := range strings.Lines(out) {
		parts := strings.Split(strings.TrimSpace(line), "\t")
		if len(parts) != 4 {
			continue // a package of the standard library or of this module
		}
		path, top, dir := parts[0], parts[2], parts[3]
		versions[path] = parts[1]
		if found[path] == nil {
			found[path] = make(map[string]bool)
		}
		for ; strings.HasPrefix(dir, top); dir = filepath.Dir(dir) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil, nil, err
			}
			for _, e := range entries {
				if !e.IsDir() && licenceName.MatchString(e.Name()) {
					found[path][filepath.Join(dir, e.Name())] = true
				}
			}
		}
	}
	return found, versions, nil
}

func goCommand(env []string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", args[0], err, stderr.String())
	}
	return string(out), nil
}

// licenceName is also for notices, because Apache-2.0 wants them beside every copy.
var licenceName = regexp.MustCompile(`(?i)licen[cs]e|^copying|^copyright|^notice`)

// Entry is one line of the reviewed list.
type Entry struct {
	Licences []string
	hash     string
}

// Parse reads the reviewed list.
func Parse(data []byte) (map[string]Entry, error) {
	reviewed := make(map[string]Entry)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; scanner.Scan(); n++ {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("line %d: want module, licences and hash", n)
		}
		if _, ok := reviewed[fields[0]]; ok {
			return nil, fmt.Errorf("line %d: %s is listed twice", n, fields[0])
		}
		reviewed[fields[0]] = Entry{strings.Split(fields[1], ","), fields[2]}
	}
	return reviewed, scanner.Err()
}

// Compare returns every difference between the program and the list. Lines without a module are none if the modules are only
// those of some systems.
func Compare(modules map[string]Module, reviewed map[string]Entry, isAll bool) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, path := range slices.Sorted(maps.Keys(modules)) {
		m := modules[path]
		files := strings.Join(m.Files, "\n\t")
		e, ok := reviewed[path]
		switch {
		case len(m.Files) == 0:
			report("%s has no licence file, so it must not be linked", path)
		case !ok:
			report("%s is not reviewed. Read its licence and add a line to reviewed.txt:\n\t%s LICENCE %s\nFiles:\n\t%s",
				path, path, m.hash, files)
		case e.hash != m.hash:
			report("the licence text of %s has changed. Read it again and set the hash to %s. Files:\n\t%s",
				path, m.hash, files)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(reviewed)) {
		if _, ok := modules[path]; !ok && isAll {
			report("%s is not linked any more. Remove its line from reviewed.txt", path)
		}
		for _, licence := range reviewed[path].Licences {
			if !permissive[licence] && exceptions[path] != licence {
				report("%s has the licence %s, which is not permissive. The project owner has to decide", path, licence)
			}
		}
	}
	return problems
}
