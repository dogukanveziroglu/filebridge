package policy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// All tests run in a world in which they can only read what is on this computer, also other disks and what it has mounted from a network. They write
// everywhere that they are told to, and a mistake in one of them is enough: one has given "/" to a function that encrypts all files of a folder.
func TestTestsOnlyReadThisComputer(t *testing.T) {
	alone, err := filepath.Abs("../../scripts/alone.sh")
	if err != nil {
		t.Fatal(err)
	}
	if said, err := exec.Command(alone, "true").CombinedOutput(); err != nil {
		t.Skipf("this computer does not allow it: %v, %s", err, said)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	copy, mine := filepath.Dir(filepath.Dir(alone)), []string{"/tmp", "/dev/shm", "/run/user", filepath.Join(home, ".cache")}
	if modules, err := exec.Command("go", "env", "GOMODCACHE").Output(); err == nil {
		mine = append(mine, strings.TrimSpace(string(modules)))
	}
	// It names all places that can be written: every mount, the folder with this copy, and what a test begins with.
	said, err := exec.Command(alone, "sh", "-c", `
		while read -r _ _ _ _ at rest; do at=$(printf %b "$at"); [ ! -w "$at" ] || echo "$at"; done </proc/self/mountinfo
		for at in "$HOME" "$1" "$1/.." "$TMPDIR"; do [ ! -w "$at" ] || echo "$at"; done`, "sh", copy).Output()
	if err != nil {
		t.Fatal(err)
	}
	places := map[string]bool{}
	for place := range strings.Lines(string(said)) {
		places[strings.TrimSuffix(place, "\n")] = true
	}
	if !places[copy] || !places["/tmp"] {
		t.Errorf("only %v can be written, and that is too little", places)
	}
	for place := range places {
		isOurs := place == copy
		for _, folder := range mine {
			below, err := filepath.Rel(folder, place)
			isOurs = isOurs || err == nil && filepath.IsLocal(below)
		}
		if !isOurs {
			t.Errorf("a test could write to %s", place)
		}
	}
}
