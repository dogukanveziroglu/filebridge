package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestParsePlaceOnWindows(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Chdir(folder)
	a := &app{connections: []wire.Connection{{ID: "c_hhhhhhhhhhhh", Label: "NAS"}}} // no place here needs the engine
	drive, here := folder[:2], filepath.ToSlash(folder)
	for arg, want := range map[string]string{
		".":                             here,
		"report.txt":                    here + "/report.txt",
		`.\sub\\x\`:                     here + "/sub/x",
		folder:                          here,
		folder + `\`:                    here,
		here + "/a/b":                   here + "/a/b",
		`\\?\` + folder + `\a`:          here + "/a",
		drive + `\`:                     drive,
		drive + "/":                     drive,
		`..\x`:                          filepath.ToSlash(filepath.Dir(folder)) + "/x",
		drive + `\Users`:                drive + "/Users",
		`\Users`:                        drive + "/Users", // on the current drive
		`\`:                             drive,
		drive + "name":                  here + "/name", // in the current folder of the drive
		"~":                             filepath.ToSlash(home),
		`~\x`:                           filepath.ToSlash(home) + "/x",
		"~/x":                           filepath.ToSlash(home) + "/x",
		"local:" + drive + "/x":         drive + "/x",
		"local:":                        "",
		strings.ToLower(drive) + `\a b`: strings.ToLower(drive) + "/a b",
	} {
		got, err := a.parsePlace(t.Context(), arg)
		if err != nil || got.Connection != wire.LocalID || got.Path != want {
			t.Errorf("%q: got %+v, %v; want %q", arg, got, err, want)
			continue
		}
		if again, err := a.parsePlace(t.Context(), printPlace(got)); want != "" && (err != nil || again != got) {
			t.Errorf("%q: printed as %q, which is %+v, %v", arg, printPlace(got), again, err)
		}
	}
	for arg, want := range map[string]string{"S:": "S:", `s:\`: "S:", "S:/": "S:", drive + `\none\x`: drive + `\none\x`} { // the place of a volume, and nobody looks for the drive
		if got, err := placeHere(arg); err != nil || got != want {
			t.Errorf("%q as a place: %q, %v", arg, got, err)
		}
	}
	for arg, text := range map[string]string{
		`\\filebridge\NAS\x`: "Choose its connection, or the letter of its drive", `\\server\share\x`: "a connection of the type SMB", "//server/share": "a connection of the type SMB", `\\?\UNC\server\share`: "a connection of the type SMB",
		`\\.\NUL`: "not on a drive", "": "empty",
	} {
		if got, err := a.parsePlace(t.Context(), arg); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%q: got %+v, %v; want an error with %q", arg, got, err, text)
		}
	}
	if got, err := a.parsePlace(t.Context(), "c_aaaaaaaaaaaa:docs/x"); err != nil || got.Connection != "c_aaaaaaaaaaaa" || got.Path != "docs/x" {
		t.Errorf("a place of a connection: %+v, %v", got, err)
	}
	if got, err := a.parseTarget(t.Context(), drive+`\`); err != nil || got.Path != drive {
		t.Errorf("a drive as the target: %+v, %v", got, err)
	}
}

// The letter of a drive can be the name of a connection too. Without a slash behind it, nobody can say which of the two somebody means.
func TestConnectionWithTheNameOfADrive(t *testing.T) {
	t.Chdir(t.TempDir())
	current, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	drive := filepath.VolumeName(current)
	a := &app{connections: []wire.Connection{{ID: "c_hhhhhhhhhhhh", Label: drive[:1]}}}
	for _, arg := range []string{drive + "docs", drive, strings.ToLower(drive) + `docs\x`} {
		if got, err := a.parsePlace(t.Context(), arg); err == nil || !strings.Contains(err.Error(), "can mean two things") || !strings.Contains(err.Error(), "c_hhhhhhhhhhhh") {
			t.Errorf("%q: got %+v, %v", arg, got, err)
		}
	}
	for arg, want := range map[string]string{drive + "/docs": drive + "/docs", drive + `\docs`: drive + "/docs", drive + `\`: drive} {
		if got, err := a.parsePlace(t.Context(), arg); err != nil || got.Connection != wire.LocalID || got.Path != want {
			t.Errorf("%q: got %+v, %v; want %s", arg, got, err, want)
		}
	}
	if got, err := a.parsePlace(t.Context(), "c_hhhhhhhhhhhh:docs"); err != nil || got.Connection != "c_hhhhhhhhhhhh" {
		t.Errorf("by its ID: %+v, %v", got, err)
	}
}

// A junction is a link: with a slash at its end, it is what it leads to for a copy, and for a deletion nobody has said which of the two is meant.
func TestJunctionWithASlash(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	junction, real := filepath.Join(folder, "junction"), filepath.Join(folder, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, real).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Chdir(folder)
	a, drive := &app{connections: []wire.Connection{{ID: "c_hhhhhhhhhhhh", Label: "NAS"}}}, folder[:2] // no place here needs the engine
	for arg, want := range map[string]string{
		junction: junction, junction + `\`: real, junction + "/": real, junction + `\.`: real, real + `\`: real,
		// The same from the folder in which the drive was left, and from the current drive.
		drive + "junction": junction, drive + "junction/": real, drive + "junction/.": real, junction[2:]: junction, junction[2:] + `\.`: real,
		drive + `real\..\junction\.`: real, drive + ".": folder, drive: folder,
	} {
		if got, err := a.parsePlace(t.Context(), arg); err != nil || got.Path != filepath.ToSlash(want) {
			t.Errorf("%q: got %+v, %v; want %s", arg, got, err, want)
		}
	}
	t.Chdir(junction)
	for _, arg := range []string{".", drive + ".", drive} {
		if got, err := a.parsePlace(t.Context(), arg); err != nil || got.Path != filepath.ToSlash(real) {
			t.Errorf("%q in a junction: got %+v, %v; want %s", arg, got, err, real)
		}
	}
	if got, err := a.parseThing(t.Context(), junction+`\`); err == nil || !strings.Contains(err.Error(), "for the link itself, or "+real) {
		t.Errorf("a junction with a slash as a thing: %+v, %v", got, err)
	}
	if got, err := a.parseThing(t.Context(), junction); err != nil || got.Path != filepath.ToSlash(junction) {
		t.Errorf("the junction itself: %+v, %v", got, err)
	}
}

// Without its slash, C: is the folder in which the drive was left. Whoever deletes C:\ does not mean that one.
func TestDriveAsAThing(t *testing.T) {
	t.Chdir(t.TempDir())
	current, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	a, drive := &app{}, filepath.VolumeName(current)
	for _, arg := range []string{drive + `\`, drive + "/"} {
		if got, err := a.parseThing(t.Context(), arg); err != nil || got.Path != drive {
			t.Errorf("%q: got %+v, %v; want the drive, which the engine refuses", arg, got, err)
		}
	}
	for _, arg := range []string{drive, drive + ".", drive + "..", drive + `x\..`, strings.ToLower(drive)} {
		if got, err := a.parseThing(t.Context(), arg); err == nil || !strings.Contains(err.Error(), "does not name") {
			t.Errorf("%q: got %+v, %v; want an error, because nobody has named that folder", arg, got, err)
		}
	}
	if got, err := a.parseThing(t.Context(), "local:"+drive); err != nil || got.Path != drive {
		t.Errorf("the drive in the built-in connection: %+v, %v", got, err)
	}
}

// D:*.jpg is on the drive or in the connection D, and rm must not guess. And what is hidden stays, as with del and Remove-Item.
func TestFilesForASignOnWindows(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(folder)
	drive := folder[:2]
	for _, name := range []string{"a.txt", "hidden.txt", "of the system.txt", ".gitignore"} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("attrib", "+h", "hidden.txt").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if out, err := exec.Command("attrib", "+s", "of the system.txt").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for label, isRefused := range map[string]bool{"NAS": false, strings.ToLower(drive[:1]): true} {
		a := &app{connections: []wire.Connection{{ID: "c_hhhhhhhhhhhh", Label: label}}} // no place here needs the engine
		got, err := a.matching(t.Context(), []string{drive + "*"})
		if isRefused {
			if err == nil || !strings.Contains(err.Error(), "can mean two things") {
				t.Errorf("beside a connection %s, %s* is %q, %v", label, drive, got, err)
			}
			continue
		}
		if want := []string{folder + `\.gitignore`, folder + `\a.txt`}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s* is %q, %v, and not %q", drive, got, err, want)
		}
		if _, err := a.matching(t.Context(), []string{"hid*"}); err == nil || !strings.Contains(err.Error(), "but what is hidden") {
			t.Errorf("only something hidden: %v", err)
		}
		if got, err := a.matching(t.Context(), []string{`\\server\share\*.txt`}); err != nil || len(got) != 1 {
			t.Errorf("a folder of another computer: %q, %v", got, err)
		}
	}
}
