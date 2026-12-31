package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// writeFiles makes files in a folder of their own and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	folder := t.TempDir()
	for name, content := range files {
		path := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return folder
}

// A file without the name of its program goes to the engine, which finds that out. A folder and several files are the bookmarks of Cyberduck.
func TestImportOfFilesFromAnyProgram(t *testing.T) {
	f, i := startImport(t)
	folder := writeFiles(t, map[string]string{"site.xml": "xml", "b.duck": "second", "a.DUCK": "first", ".hidden.duck": "x", "notes.txt": "x", "none/x.txt": "x", "usual/sitemanager.xml": "usual"})
	at := func(name string) string { return filepath.Join(folder, name) }
	i.sources = []wire.ImportSource{{Source: "rclone", Path: at("x")}, {Source: "filezilla", Path: at("usual/sitemanager.xml"), Found: true}}
	data := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	for _, test := range []struct {
		name  string
		args  []string
		want  wire.NewImport // that the engine is asked for; without a source and a content, it is not asked
		code  int
		shown string
	}{
		{"a file", []string{at("site.xml")}, wire.NewImport{Data: new(data("xml"))}, exitOK, "From " + at("site.xml") + "\n"},
		{"at its usual place", []string{at("usual/sitemanager.xml")}, wire.NewImport{Source: "filezilla"}, exitOK, "From /home/me/rclone.conf\n"},
		{"a folder", []string{folder}, wire.NewImport{Files: []wire.ImportFile{{Name: "a.DUCK", Data: data("first")}, {Name: "b.duck", Data: data("second")}}}, exitOK, "From " + folder + "\n"},
		{"two files", []string{"cyberduck", at("b.duck"), at("a.DUCK")}, wire.NewImport{Source: "cyberduck", Files: []wire.ImportFile{{Name: "b.duck", Data: data("second")}, {Name: "a.DUCK", Data: data("first")}}},
			exitOK, "From " + at("b.duck") + ", " + at("a.DUCK") + "\n"},
		{"one bookmark", []string{"cyberduck", at("b.duck")}, wire.NewImport{Source: "cyberduck", Data: new(data("second"))}, exitOK, "ready"},
		{"the usual one", []string{"winscp"}, wire.NewImport{Source: "winscp"}, exitOK, "ready"},
		{"a folder without any", []string{at("none")}, wire.NewImport{}, exitError, "has no bookmarks of Cyberduck or Mountain Duck"},
		{"a program that is not known", []string{"transmit"}, wire.NewImport{}, exitUsage, `there is no program "transmit" that filebridge knows`},
		{"a file that is not there", []string{at("none.xml")}, wire.NewImport{}, exitError, "cannot read the file"},
		{"a file of filebridge without its name", []string{"filebridge"}, wire.NewImport{}, exitUsage, ""},
	} {
		i.asked = nil
		r := f.run(t, "", append(append([]string{"import"}, test.args...), "--preview")...)
		contains(t, test.name, r.out+r.errOut, test.shown)
		if isAsked := test.want.Source != "" || test.want.Data != nil || test.want.Files != nil; r.code != test.code || len(i.asked) != map[bool]int{true: 1}[isAsked] || isAsked && !reflect.DeepEqual(i.asked[0], test.want) {
			t.Errorf("%s: %+v, the engine was asked for %+v", test.name, r, i.asked)
		}
	}
	if r := f.run(t, "", "import", "--all"); r.code != exitUsage || !strings.Contains(r.errOut, "name a program or a file") {
		t.Errorf("a flag without a file: %+v", r)
	}
}

// lockedPasswords is an engine with a file of which only the passwords are locked.
type lockedPasswords struct{ *fakeImports }

func (f lockedPasswords) NewImport(ctx context.Context, n wire.NewImport) (wire.Import, error) {
	if n.Password != "open sesame" && !n.WithoutPassword {
		f.asked = append(f.asked, n)
		return wire.Import{}, &wire.Error{Code: wire.CodePasswordRequired, Message: "the passwords are locked", Details: &wire.Details{Field: "password", Source: "filezilla"}}
	}
	n.Password = f.password
	return f.fakeImports.NewImport(ctx, n)
}

// Without the master password, a script gets everything else, and hears how to give it.
func TestImportWithAMasterPassword(t *testing.T) {
	f, i := startImport(t)
	f.Imports = lockedPasswords{i}
	i.preview.Source = "filezilla"
	r := f.run(t, "", "import", "filezilla", "--only", "nas")
	if r.code != exitOK || len(i.asked) != 2 || !i.asked[1].WithoutPassword || len(i.choices) != 1 {
		t.Errorf("without it: %+v, asked %+v", r, i.asked)
	}
	contains(t, "without it", r.errOut, "locked with the master password of FileZilla", "add: --file-password\n")
	i.asked, i.choices = nil, nil
	r = f.run(t, "open sesame\n", "import", "filezilla", "--only", "nas", "--file-password")
	if r.code != exitOK || len(i.asked) != 2 || i.asked[1].WithoutPassword || len(i.choices) != 1 {
		t.Errorf("with it: %+v, asked %+v", r, i.asked)
	}
	contains(t, "with it", r.out+r.errOut, "!sesame", "!locked")
	i.asked, i.choices = nil, nil
	r = f.run(t, "wrong\n", "import", "filezilla", "--only", "nas", "--file-password")
	if r.code != exitError || len(i.choices) != 0 {
		t.Errorf("a wrong one: %+v, chosen %+v", r, i.choices)
	}
	contains(t, "a wrong one", r.out+r.errOut, "!wrong\n")
}

// What a site says beside its server is in the preview too: a folder for downloads is one of this computer.
func TestPreviewOfASite(t *testing.T) {
	f, i := startImport(t)
	i.preview.Entries = []wire.ImportEntry{
		{Key: "Clients/shop", Label: "shop", Type: "ftp", State: wire.ImportNeeds, Needs: []string{"user", "pass"}, Root: "/", Start: "www", DownloadTo: "/home/me/shop", Groups: []string{"Clients", "2024"},
			Options: options("host", "shop.example")},
		{Key: "six", Label: "six", Type: "ftp", State: wire.ImportReady, Options: options("host", "[2001:db8::5]", "port", "990")},
		{Key: "photos", Label: "photos", Type: "s3", State: wire.ImportNeeds, Needs: []string{"access_key_id", "secret_access_key"}},
	}
	r := f.run(t, "", "import", "filezilla", "--preview")
	contains(t, "preview", r.out, "needs the user name and the password", "begins in: www\n", "downloads to: /home/me/shop\n", "groups: Clients, 2024\n", " [2001:db8::5]:990\n", "needs the access key and the secret key", "!SSH agent")
}
