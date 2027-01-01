package engine

import (
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testaccess"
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
	files := newOwnFiles(nil, nil, &rcl.Runtime{}, func() []string { return []string{own} })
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

// A server can have a file whose name is the short one of something else in the target folder. Nothing goes over that, or into it.
func TestShortNamesOnDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "long name.txt", "mine")
	d.write(t, 0, "long folder/a.txt", "mine")
	if _, err := os.Stat(filepath.Join(d.disk[0], "LONGNA~1.TXT")); err != nil {
		t.Skip("this disk makes no short names")
	}
	there := map[string]string{"long name.txt": "mine", "long folder/a.txt": "mine"}
	bucket := rand.Text()
	for name, content := range map[string]string{"LONGNA~1.TXT": "other", "LONGFO~1/a.txt": "other", "LONGFO~1/sub/b.txt": "other"} {
		if err := d.put("c_objects", bucket+"/"+name, content); err != nil {
			t.Fatal(err)
		}
	}
	to := d.here(0, "")
	in := func(name string) wire.Location {
		return wire.Location{Connection: "c_objects", Path: bucket + "/" + name}
	}
	refused := func(when string, n wire.NewTransfer) {
		t.Helper()
		made, err := d.Transfers().Create(t.Context(), n)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if items := d.items(t, made.ID); !slices.ContainsFunc(items, func(i wire.TransferItem) bool {
			return i.Error != nil && strings.Contains(i.Error.Message, "is the short name that Windows")
		}) {
			t.Errorf("%s: nobody says why: %+v", when, items)
		}
		d.want(t, when, 0, there)
	}
	refused("a copy that replaces", wire.NewTransfer{Sources: wire.Sources(in("LONGNA~1.TXT")), Target: &to, OnConflict: wire.Replace})
	refused("a copy of a folder", wire.NewTransfer{Sources: wire.Sources(in("LONGFO~1")), Target: &to})
	refused("a copy of a folder that replaces", wire.NewTransfer{Sources: wire.Sources(in("LONGFO~1")), Target: &to, OnConflict: wire.Replace})
	refused("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(d.here(0, "LONGNA~1.TXT"))})
	d.do(t, wire.NewTransfer{Sources: wire.Sources(in("LONGNA~1.TXT")), Target: &to})
	there["LONGNA~1 (2).TXT"] = "other"
	d.want(t, "a copy that keeps both", 0, there)

	d.write(t, 0, "other/LONGNA~1.TXT", "moved")
	d.write(t, 0, "other/x.txt", "renamed")
	other := d.here(0, "other")
	d.do(t, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(d.here(0, "other/LONGNA~1.TXT")), Target: &to})
	there["LONGNA~1 (3).TXT"], there["other/x.txt"] = "moved", "renamed"
	d.want(t, "a move", 0, there)
	d.write(t, 0, "other/long name.txt", "beside it")
	there["other/long name.txt"] = "beside it"
	made, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(d.here(0, "other/x.txt")), Target: &other, Name: "LONGNA~1.TXT", OnConflict: wire.Fail})
	if err != nil {
		t.Fatal(err)
	}
	if items := d.items(t, made.ID); len(items) != 1 || items[0].Error == nil || items[0].Error.Code != wire.CodeExists {
		t.Errorf("a new name: %+v", items)
	}
	d.want(t, "a new name", 0, there)
}

// Whoever may only read a file can replace it all the same if the folder is theirs, and the new one is for the same people.
func TestReplaceWhatMayOnlyBeRead(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "docs/a.txt", "old")
	old := filepath.Join(d.disk[0], "docs", "a.txt")
	if err := errors.Join(testaccess.LikePeople(), testaccess.Icacls(old, "/inheritance:r", "/grant:r", testaccess.Me()+":R"),
		testaccess.Icacls(old, "/remove:g", "*S-1-5-32-544")); err != nil { // the administrators
		t.Fatal(err)
	}
	mayWrite := func() bool {
		f, err := os.OpenFile(old, os.O_RDWR, 0)
		if err == nil {
			_ = f.Close()
		}
		return err == nil
	}
	if mayWrite() {
		t.Fatal("the file can still be written")
	}
	bucket := rand.Text()
	if err := d.put("c_objects", bucket+"/a.txt", "new"); err != nil {
		t.Fatal(err)
	}
	to := d.here(0, "docs")
	d.do(t, wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: "c_objects", Path: bucket + "/a.txt"}), Target: &to, OnConflict: wire.Replace})
	d.want(t, "after the copy", 0, map[string]string{"docs/a.txt": "new"})
	if mayWrite() {
		t.Error("the new file is open for more than the old one")
	}
}
