package engine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A link can leave out the drive, and then its target begins at the root of the one that it is on itself. If the home folder is such a link, people can
// use what is below it, and neither the link nor what it leads to goes away.
func TestHomeFolderBehindALinkWithoutADrive(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir()) // without a short name
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(base, "data", "me"), filepath.Join(base, "users", "me")
	if err := errors.Join(os.MkdirAll(filepath.Join(real, "docs"), 0o700), os.Mkdir(filepath.Dir(link), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(strings.TrimPrefix(real, filepath.VolumeName(real)), link); err != nil {
		t.Skip(err)
	}
	now, err := (&ownFiles{home: link, places: func() []string { return nil }, shown: &shown{}}).look()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, real, filepath.Dir(real), base} {
		if err := now.mayLeave(`\\?\` + path); err == nil || !strings.Contains(err.Error(), "your home folder") {
			t.Errorf("away with %s: %v", path, err)
		}
	}
	for _, path := range []string{filepath.Join(link, "docs"), filepath.Join(real, "docs"), filepath.Join(link, "new")} {
		if err := now.mayLeave(`\\?\` + path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// The folder of the engine stays out of every transfer, by whatever path somebody comes to it: with \\?\ in front, as rclone writes it, in
// small letters, or through a junction.
func TestOwnFilesOnWindows(t *testing.T) {
	base := t.TempDir()
	home, own := filepath.Join(base, "me"), filepath.Join(base, "me", "AppData", "filebridge")
	if err := errors.Join(
		os.MkdirAll(filepath.Join(own, "store"), 0o700), os.MkdirAll(filepath.Join(home, "docs"), 0o700), os.Mkdir(filepath.Join(base, "other"), 0o700),
		os.WriteFile(filepath.Join(own, "store", "connections.sealed"), nil, 0o600), os.WriteFile(filepath.Join(home, "docs", "a.txt"), nil, 0o600),
	); err != nil {
		t.Fatal(err)
	}
	junction := func(name, target string) string {
		name = filepath.Join(base, "other", name)
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return name
	}
	whole, inside, fine := junction("to the folder", own), junction("into the folder", filepath.Join(own, "store")), junction("to docs", filepath.Join(home, "docs"))
	t.Setenv("USERPROFILE", home)
	files := newOwnFiles(nil, nil, nil, func() []string { return []string{own} })
	now, err := files.look()
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
			t.Errorf("%s: %v, want a refusal", what, err)
		} else if strings.Contains(err.Error(), `\\`) {
			t.Errorf("%s: nobody writes a path like that: %v", what, err)
		}
	}
	for _, path := range []string{
		own, filepath.Join(own, "store", "connections.sealed"), filepath.Join(own, "not", "there"), whole, filepath.Join(whole, "store"),
		inside, filepath.Join(inside, "connections.sealed"), filepath.Join(inside, "new"), strings.ToUpper(own), strings.ToLower(own),
	} {
		refused(path, now.mayUse(path))
		refused(path+" as rclone writes it", now.mayUse(`\\?\`+path))
	}
	for _, path := range []string{home, filepath.Join(home, "docs", "a.txt"), filepath.Join(home, "docs", "new"), fine, filepath.Join(fine, "a.txt")} {
		for _, path := range []string{path, `\\?\` + path} {
			if err := now.mayUse(path); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
	}
	for _, path := range []string{home, filepath.Join(home, "AppData"), base} {
		refused("away with "+path, now.mayLeave(`\\?\`+path))
	}
	for _, path := range []string{filepath.Join(home, "docs"), fine} {
		if err := now.mayLeave(`\\?\` + path); err != nil {
			t.Errorf("away with %s: %v", path, err)
		}
	}
	// What gets the place of a folder that is gone would be the place of the next engine.
	if err := errors.Join(files.held[0].Close(), os.RemoveAll(own)); err != nil {
		t.Fatal(err)
	}
	if now, err = files.look(); err != nil {
		t.Fatal(err)
	}
	refused("the place of a folder that is gone", now.mayUse(`\\?\`+own))
}
