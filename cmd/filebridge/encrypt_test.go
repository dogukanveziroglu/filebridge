package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const madePassword = "K7QM2-XVA2F-ABCDE-FGHIJ-KLMNO"

func startWithVault(t *testing.T, looks ...wire.Look) *fakeEngine {
	t.Helper()
	f := startFake(t)
	f.lookAnswers, f.recovery = looks, &wire.Recovery{Password: madePassword, Sheet: "# Password: " + madePassword + "\n\n[vault]\n"}
	return f
}

var fits = wire.Look{State: wire.LookFits, Entries: 5, Foreign: 1, First: ".DS_Store\x1b[2J", Names: []wire.LookName{{Written: "abc", Shown: "letter.txt"}}, Options: map[string]string{"suffix": ".x"}}

// Without a terminal nobody would see the password of a new folder, so a file gets it.
func TestEncryptWithASheet(t *testing.T) {
	f := startWithVault(t, wire.Look{State: wire.LookMissing})
	sheet := filepath.Join(t.TempDir(), "vault.txt")
	r := f.run(t, "", "encrypt", "c_1:backup/vault/", "--sheet", sheet)
	if r.code != exitOK {
		t.Fatalf("%+v", r)
	}
	if want := (wire.NewConnection{Label: "vault", Type: "crypt", Options: map[string]string{}, MakePassword: true, BuildsOn: []wire.Reference{{Connection: "c_1", Path: "backup/vault"}}}); !reflect.DeepEqual(*f.created, want) {
		t.Errorf("created %+v", f.created)
	}
	if want := []wire.NewFolder{{Path: "c_1:backup/vault"}}; !reflect.DeepEqual(f.folders, want) { // and none above it
		t.Errorf("made the folders %+v", f.folders)
	}
	text, err := os.ReadFile(sheet)
	info, statErr := os.Stat(sheet)
	if err != nil || statErr != nil || string(text) != f.recovery.Sheet || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("the sheet: %q, %v, %v", text, info, err)
	}
	contains(t, "output", r.out+r.errOut, "Added c_new (vault)", sheet, "!"+madePassword)

	// It replaces nothing, and that is said before anything is made.
	f.created, f.folders = nil, nil
	r = f.run(t, "", "encrypt", "c_1:other", "--sheet", sheet)
	if now, _ := os.ReadFile(sheet); r.code != exitUsage || f.created != nil || f.folders != nil || string(now) != string(text) {
		t.Errorf("%+v, created %+v, the sheet is %q", r, f.created, now)
	}
	// If nothing was saved, no empty file stays.
	f.noCreate = wire.Errorf(wire.CodeExists, "There are files in “other”")
	other := filepath.Join(t.TempDir(), "other.txt")
	r = f.run(t, "", "encrypt", "c_1:other", "--sheet", other)
	if _, err := os.Stat(other); !os.IsNotExist(err) || r.code != exitError {
		t.Errorf("%+v, the file: %v", r, err)
	}
	contains(t, "refused", r.errOut, "There are files in “other” (exists)")

	// An FTP server cannot say that a folder is missing. If none can be made, that was not the reason.
	f.noCreate, f.folders, f.noLook, f.lookAnswers = nil, nil, wire.Errorf(wire.CodeRemoteError, "cannot tell whether it exists"), []wire.Look{{State: wire.LookEmpty}}
	if r := f.run(t, "", "encrypt", "c_1:ftp/vault", "--sheet", other); r.code != exitOK || !f.created.MakePassword || len(f.folders) != 1 || !strings.Contains(r.errOut, "Made the folder c_1:ftp/vault.") {
		t.Errorf("%+v, made the folders %+v", r, f.folders)
	}
	other = filepath.Join(t.TempDir(), "other.txt")
	f.refused = map[string]error{"c_1:ftp/vault": wire.Errorf(wire.CodePathNotFound, "there is no ftp")}
	for _, path := range []string{"ftp/vault", "ftp/.vault"} { // the second one can have been there, but the server does not show it
		f.created, f.folders = nil, nil
		r = f.run(t, "", "encrypt", "c_1:"+path, "--sheet", other)
		if contains(t, path, r.errOut, "cannot tell whether it exists (remote_error)", "!Made the folder"); r.code != exitError || f.created != nil {
			t.Errorf("%s: %+v, created %+v", path, r, f.created)
		}
	}
	f.noLook = nil
	f.noCreate = wire.Errorf(wire.CodeOptionInvalid, "Choose a bucket").WithField("builds_on") // which nobody has typed as an option
	contains(t, "at the top", f.run(t, "", "encrypt", "c_1:", "--sheet", other).errOut, "Choose a bucket (option_invalid)\n", "!option:")
}

func TestEncryptWithoutATerminal(t *testing.T) {
	sheet := func(t *testing.T) string { return filepath.Join(t.TempDir(), "sheet.txt") }
	encrypted := wire.Look{State: wire.LookEncrypted}
	for name, test := range map[string]struct {
		looks   []wire.Look
		input   string
		args    []string
		code    int
		options map[string]string // that are saved; nil: nothing is
		text    string            // on the standard error
	}{
		"nobody sees the password":        {[]wire.Look{{State: wire.LookEmpty}}, "", nil, exitUsage, nil, "add --sheet FILE or --secret password"},
		"one of my own":                   {[]wire.Look{{State: wire.LookEmpty}}, "one of my own\n", []string{"--secret", "password"}, exitOK, map[string]string{"password": "one of my own"}, ""},
		"readable names":                  {[]wire.Look{{State: wire.LookEmpty}}, "", []string{"--readable-names", "--sheet", sheet(t)}, exitOK, map[string]string{"filename_encryption": "off"}, ""},
		"files that are plain":            {[]wire.Look{{State: wire.LookPlain}}, "", []string{"--secret", "password"}, exitOK, map[string]string{"password": "-"}, ""}, // the real engine refuses it
		"files of a copy":                 {[]wire.Look{{State: wire.LookEmpty, Ours: true}}, "one of my own\n", []string{"--secret", "password"}, exitOK, map[string]string{"password": "-"}, ""},
		"no text":                         {[]wire.Look{{State: wire.LookEmpty}}, "m\xfcller and more\n", []string{"--secret", "password"}, exitError, nil, "password: this is no text in UTF-8"},
		"a name that is no text":          {[]wire.Look{{State: wire.LookEmpty}}, "one of my own\n", []string{"--secret", "password", "--label", "m\xfcller"}, exitUsage, nil, "--label: the label is not valid text"},
		"too large":                       {[]wire.Look{{State: wire.LookEmpty}}, strings.Repeat("x", 2<<20) + "\n", []string{"--secret", "password"}, exitError, nil, "the request is larger than the engine allows"},
		"another secret":                  {nil, "x\n", []string{"--secret", "pass"}, exitUsage, nil, "--secret can be password or password2"},
		"only the second one":             {nil, "x\n", []string{"--secret", "password2"}, exitUsage, nil, "only together"},
		"files, and nobody has said yes":  {[]wire.Look{encrypted}, "x\n", []string{"--secret", "password"}, exitUsage, nil, "--secret password and --yes"},
		"files, and no password":          {[]wire.Look{encrypted}, "", []string{"--sheet", sheet(t), "--yes"}, exitUsage, nil, "--secret password and --yes"},
		"files, and names for new ones":   {[]wire.Look{encrypted}, "x\n", []string{"--secret", "password", "--yes", "--readable-names"}, exitUsage, nil, "leave out --readable-names"},
		"files":                           {[]wire.Look{encrypted, fits}, "x\ny\n", []string{"--secret", "password", "--secret", "password2", "--yes"}, exitOK, map[string]string{"password": "x", "password2": "y", "suffix": ".x"}, "It fits: 4 names open, such as “letter.txt”.\n1 thing there is not encrypted with it, such as “.DS_Store\\x1b[2J”."},
		"files, the second one first":     {[]wire.Look{encrypted, fits}, "y\nx\n", []string{"--secret", "password2", "--secret", "password", "--yes"}, exitOK, map[string]string{"password": "x", "password2": "y", "suffix": ".x"}, ""},
		"a new one, the second one first": {[]wire.Look{{State: wire.LookEmpty}}, "y\nx\n", []string{"--secret", "password2", "--secret", "password"}, exitOK, map[string]string{"password": "x", "password2": "y"}, ""},
		"a sheet from an unset variable":  {[]wire.Look{{State: wire.LookEmpty}}, "x\n", []string{"--secret", "password", "--sheet", ""}, exitUsage, nil, "the name of the file for --sheet is empty"},
		"files, and a question with help": {[]wire.Look{encrypted, {State: wire.LookFits, Unsure: []string{"suffix", "directory_name_encryption"}, Options: map[string]string{"suffix": ".jpg"}}}, "x\n", []string{"--secret", "password", "--yes"}, exitOK, map[string]string{"password": "x", "suffix": ".jpg", "directory_name_encryption": "true"}, ""},
		"nobody knows":                    {[]wire.Look{{State: wire.LookUnknown}, {State: wire.LookUnknown}}, "x\n", []string{"--secret", "password", "--yes"}, exitOK, map[string]string{"password": "x"}, "looks further before it writes"},
		"empty folders, readable names":   {[]wire.Look{{State: wire.LookUnknown}, {State: wire.LookEmpty}}, "x\n", []string{"--secret", "password", "--yes", "--readable-names"}, exitOK, map[string]string{"password": "x", "filename_encryption": "off"}, "this becomes the password of a new encrypted one"},
		"files after all, and names":      {[]wire.Look{{State: wire.LookUnknown}, fits}, "x\n", []string{"--secret", "password", "--yes", "--readable-names"}, exitUsage, nil, "leave out --readable-names"},
		"nobody knows, readable names":    {[]wire.Look{{State: wire.LookUnknown}, {State: wire.LookUnknown}}, "x\n", []string{"--secret", "password", "--yes", "--readable-names"}, exitUsage, nil, "has not seen everything in this folder, so it can have encrypted files"},
		"plain files, and nobody knows":   {[]wire.Look{{State: wire.LookUnknown}}, "", []string{"--sheet", sheet(t)}, exitUsage, nil, "A new encrypted folder has to be empty, so for your own files make one beside it"},
	} {
		f := startWithVault(t, test.looks...)
		r := f.run(t, test.input, append([]string{"encrypt", "c_1:a/vault"}, test.args...)...)
		if r.code != test.code || !strings.Contains(r.errOut, test.text) {
			t.Errorf("%s: %+v", name, r)
		}
		contains(t, name, r.errOut, "!has not answered", "!ller")
		if test.options == nil {
			if f.created != nil {
				t.Errorf("%s: created %+v", name, f.created)
			}
			continue
		}
		if f.created == nil || !maps.Equal(f.created.Options, test.options) || f.created.MakePassword == (test.options["password"] != "") {
			t.Errorf("%s: created %+v", name, f.created)
		}
		if strings.Contains(r.out+r.errOut, madePassword) {
			t.Errorf("%s: the password is on the screen: %+v", name, r)
		}
	}
	// The engine says why a password is wrong, and what is typed stays off the screen.
	f := startWithVault(t, encrypted, wire.Look{State: wire.LookWrong})
	f.noCreate = wire.Errorf(wire.CodeWrongPassword, "This is not the password")
	r := f.run(t, "hunter2\n", "encrypt", "c_1:a", "--secret", "password", "--yes")
	if r.code != exitError {
		t.Errorf("%+v", r)
	}
	contains(t, "a wrong one", r.out+r.errOut, "This is not the password (wrong_password)", "!hunter2")

	// With --json, the answer has the password. Whoever asks for that has said where it goes.
	f = startWithVault(t, wire.Look{State: wire.LookEmpty})
	r = f.run(t, "", "encrypt", "c_1:a", "--json", "--sheet", sheet(t))
	var made wire.Created
	if err := json.Unmarshal([]byte(r.out), &made); err != nil || made.Recovery == nil || r.errOut != "" {
		t.Errorf("%+v, %v", r, err)
	}
}

// A name that the connection cannot have is refused before the folder is made, which would stay at the server alone.
func TestEncryptWithANameThatNobodyCanHave(t *testing.T) {
	long := strings.Repeat("x", 101)
	for name, test := range map[string]struct {
		args []string
		text string
	}{
		"a long folder":        {[]string{"c_1:backup/" + long}, "is too long; it can have 100 characters; choose another name with --label"},
		"a damaged folder":     {[]string{"c_1:a\uFFFDb"}, "is not valid text; choose another name with --label"},
		"a label with a tab":   {[]string{"c_1:vault", "--label", "a\tb"}, "--label: the label contains a control character"},
		"a long label":         {[]string{"c_1:vault", "--label", long}, "--label: the label is too long"},
		"a label with a space": {[]string{"c_1:vault", "--label", " "}, "--label: a connection needs a label"},
	} {
		f := startWithVault(t, wire.Look{State: wire.LookMissing})
		sheet := filepath.Join(t.TempDir(), "sheet.txt")
		r := f.run(t, "", append([]string{"encrypt", "--sheet", sheet}, test.args...)...)
		if r.code != exitUsage || !strings.Contains(r.errOut, test.text) || f.folders != nil || f.created != nil {
			t.Errorf("%s: %+v, made the folders %+v, created %+v", name, r, f.folders, f.created)
		}
		if _, err := os.Stat(sheet); !os.IsNotExist(err) {
			t.Errorf("%s: there is a sheet: %v", name, err)
		}
	}
	// With another label, the folder can have any name. An emoji is one character.
	f := startWithVault(t, wire.Look{State: wire.LookMissing})
	label := strings.Repeat("🌱", 100)
	r := f.run(t, "", "encrypt", "c_1:"+long, "--label", " "+label, "--sheet", filepath.Join(t.TempDir(), "sheet.txt"))
	if r.code != exitOK || f.created.Label != label || len(f.folders) != 1 {
		t.Errorf("%+v, created %+v", r, f.created)
	}
}

// The sheet of a folder that nobody can open without it must not be in there, whichever way leads there. And in a folder of this computer that
// shows the encrypted one, only who has the password could read it.
func TestSheetInItsFolder(t *testing.T) {
	f, folder := startWithVault(t, wire.Look{State: wire.LookEmpty}), t.TempDir()
	shown, beside, part, inner := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "vault"), 0o700); err != nil {
		t.Fatal(err)
	}
	here := func(path string) []wire.Reference {
		return []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.ToSlash(path), "/")}}
	}
	named := func(name string, on ...wire.Reference) []wire.Reference {
		on[0].Name = name
		return on
	}
	f.listed = []wire.Connection{
		{ID: "c_disk", Label: "disk", Type: "local", Root: folder, BuildsOn: []wire.Reference{}},
		{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: here(folder)},
		{ID: "c_twice", Label: "twice", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_disk", Path: "vault"}}},
		{ID: "c_vault", Label: "Vault", Type: "crypt", BuildsOn: here(filepath.Join(folder, "vault"))},
		{ID: "c_nas", Label: "NAS", Type: "sftp", BuildsOn: []wire.Reference{}},
		{ID: "c_all", Label: "all", Type: "combine", BuildsOn: append(named("disk", here(folder)...), named("nas", wire.Reference{Connection: "c_nas"})...)},
		{ID: "c_both", Label: "both", Type: "union", BuildsOn: append(here(folder), wire.Reference{Connection: "c_nas", Path: "a"})},
		{ID: "c_far", Label: "Far", Type: "crypt", BuildsOn: []wire.Reference{{Connection: "c_all", Path: "nas/far"}}},
		{ID: "c_part", Label: "part", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_far", Path: "docs"}}},
		{ID: "c_inner", Label: "Inner", Type: "crypt", BuildsOn: []wire.Reference{{Connection: "c_far", Path: "inner"}}},
	}
	f.volumes.all = []wire.Volume{{ID: "v_1", Connection: "c_vault", Name: "Vault", Place: shown}, {ID: "v_2", Connection: "c_nas", Name: "NAS", Place: beside},
		{ID: "v_3", Connection: "c_part", Path: "x", Name: "part", Place: part}, {ID: "v_4", Connection: "c_inner", Name: "Inner", Place: inner}}
	in := filepath.Join(folder, "vault", "sheet.txt")
	if err := os.Mkdir(filepath.Join(beside, "far"), 0o700); err != nil {
		t.Fatal(err)
	}
	refused := map[string][]string{
		"the folder itself":           {"encrypt", filepath.Join(folder, "vault"), "--sheet", in},
		"a folder of a connection":    {"encrypt", "c_disk:vault", "--sheet", in},
		"in other letters":            {"encrypt", "c_disk:Vault", "--sheet", in},
		"through another one":         {"encrypt", "c_alias:vault", "--sheet", in},
		"through two others":          {"encrypt", "c_twice:", "--sheet", in},
		"later":                       {"connections", "recovery", "Vault", "--sheet", in},
		"in the folder that shows it": {"connections", "recovery", "Vault", "--sheet", filepath.Join(shown, "sheet.txt")},
		"in a part of a combine":      {"encrypt", "c_all:disk/vault", "--sheet", in},
		"in a part of a union":        {"encrypt", "c_both:vault", "--sheet", in},
		"a volume of what is on it":   {"connections", "recovery", "Far", "--sheet", filepath.Join(part, "sheet.txt")},
		"a volume of one in it":       {"connections", "recovery", "Far", "--sheet", filepath.Join(inner, "sheet.txt")},
		"a volume of the server":      {"connections", "recovery", "Far", "--sheet", filepath.Join(beside, "far", "sheet.txt")},
	}
	if link := filepath.Join(beside, "link"); os.Symlink(filepath.Join(folder, "vault"), link) == nil {
		refused["behind a link"] = []string{"connections", "recovery", "Vault", "--sheet", filepath.Join(link, "sheet.txt")}
	}
	for what, args := range refused {
		r := f.run(t, "", args...)
		if _, err := os.Stat(args[len(args)-1]); r.code != exitUsage || !os.IsNotExist(err) || f.created != nil {
			t.Errorf("%s: %+v, the file: %v, created %+v", what, r, err, f.created)
		}
		contains(t, what, r.errOut, "choose another place")
	}
	f.volumes.noList = wire.Errorf(wire.CodeInternal, "nobody knows what they show")
	unknown := filepath.Join(shown, "sheet.txt")
	if r := f.run(t, "", "connections", "recovery", "Vault", "--sheet", unknown); r.code != exitError {
		t.Errorf("without a list of volumes: %+v", r)
	}
	if _, err := os.Stat(unknown); !os.IsNotExist(err) {
		t.Errorf("the sheet is there: %v", err)
	}
	f.volumes.noList = nil
	for what, args := range map[string][]string{
		"beside it":                    {"connections", "recovery", "Vault", "--sheet", filepath.Join(folder, "sheet.txt")},
		"in the folder of another one": {"connections", "recovery", "Vault", "--sheet", filepath.Join(beside, "sheet.txt")},
		"with almost the same name":    {"encrypt", "c_disk:va", "--sheet", in},
		"in the encrypted one above":   {"connections", "recovery", "Inner", "--sheet", filepath.Join(part, "sheet.txt")},
		"beside a part of a combine":   {"encrypt", "c_all:disk/other", "--sheet", filepath.Join(folder, "sheet of other.txt")},
		"for a folder at a server":     {"encrypt", "c_nas:vault", "--sheet", filepath.Join(folder, "vault", "of the NAS.txt")},
	} {
		if r := f.run(t, "", args...); r.code != exitOK {
			t.Errorf("%s: %+v", what, r)
		}
	}
}

func TestRecoveryCommand(t *testing.T) {
	f := startWithVault(t)
	f.listed = []wire.Connection{{ID: "c_vault", Label: "Vault", Type: "crypt"}}
	if r := f.run(t, "", "connections", "recovery", "Vault"); r.code != exitOK || r.out != f.recovery.Sheet {
		t.Errorf("%+v", r)
	}
	// Somebody keeps what it prints, so rclone has to find the folder with it.
	f.recovery.Sheet = "# Password: a\tb\n\n[vault]\nremote = nas:\u200eصور\n"
	if r := f.run(t, "", "connections", "recovery", "Vault"); r.out != f.recovery.Sheet {
		t.Errorf("%+v", r)
	}
	if r := f.run(t, "", "connections", "recovery", "Vault", "--sheet", ""); r.code != exitUsage || r.out != "" { // a variable that is not set
		t.Errorf("%+v", r)
	}
	sheet := filepath.Join(t.TempDir(), "sheet.txt")
	r := f.run(t, "", "connections", "recovery", "Vault", "--sheet", sheet)
	if text, err := os.ReadFile(sheet); r.code != exitOK || err != nil || string(text) != f.recovery.Sheet {
		t.Errorf("%+v, %q, %v", r, text, err)
	}
	contains(t, "output", r.out, sheet, "!"+madePassword)
	if r := f.run(t, "", "connections", "recovery", "Vault", "--sheet", sheet); r.code != exitUsage {
		t.Errorf("%+v", r)
	}
	f.recovery.Sheet, f.recovery.Password2 = "", "two"
	contains(t, "without a sheet", f.run(t, "", "connections", "recovery", "Vault").out, "Password:         "+madePassword+"\nSecond password:  two\n")
	missing := filepath.Join(t.TempDir(), "missing.txt")
	r = f.run(t, "", "connections", "recovery", "Vault", "--sheet", missing)
	if _, err := os.Stat(missing); r.code != exitError || !os.IsNotExist(err) {
		t.Errorf("%+v, %v", r, err)
	}
	f.recovery = nil
	contains(t, "no encrypted one", f.run(t, "", "connections", "recovery", "Vault").errOut, "c_vault is no encrypted folder")
}

// On a stick, a file has the mode of the disk, whatever somebody has asked for.
func TestSheetThatOthersCanRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a mode says nothing there")
	}
	for mode, isTold := range map[os.FileMode]bool{0o600: false, 0o640: true, 0o604: true} {
		file, err := newSheet(filepath.Join(t.TempDir(), "sheet.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Chmod(file.Name(), mode), file.save("sheet")); err != nil {
			t.Fatal(err)
		}
		var said strings.Builder
		if (&app{errOut: &said}).sayWhoReads(file); strings.Contains(said.String(), "NOTICE: ") != isTold {
			t.Errorf("mode %o: %q", mode, said.String())
		}
	}
	(&app{}).sayWhoReads(nil)
}

func TestAddOnOthers(t *testing.T) {
	f := startFake(t)
	f.forms = map[string]wire.Provider{"alias": {Type: "alias", BuildsOn: &wire.Bases{Least: 1, Most: 1}}, "combine": {Type: "combine", BuildsOn: &wire.Bases{Least: 1, Named: true}}}
	for name, test := range map[string]struct {
		args []string
		want []wire.Reference // nil: it is a mistake
		text string
	}{
		"an alias":                  {[]string{"alias", "--on", "c_1:a=b/c/"}, []wire.Reference{{Connection: "c_1", Path: "a=b/c"}}, "Added c_new (x)"},
		"side by side":              {[]string{"combine", "--on", "a=c_1:", "--on", "b=c_2:x=y"}, []wire.Reference{{Connection: "c_1", Name: "a"}, {Connection: "c_2", Path: "x=y", Name: "b"}}, "Added c_new (x)"},
		"on nothing":                {[]string{"alias"}, nil, "name it with --on ID:PATH"},
		"without a name":            {[]string{"combine", "--on", "c_1:a"}, nil, "write --on NAME=ID:PATH"},
		"a server":                  {[]string{"sftp", "--on", "c_1:a", "-o", "host=h"}, nil, "leave out --on"},
		"an encrypted one":          {[]string{"crypt", "--on", "c_1:a"}, nil, "encrypt ID:PATH"},
		"a folder of this computer": {[]string{"alias", "--on", "/srv"}, []wire.Reference{{Connection: "local", Path: ours("/srv")}}, "Added c_new (x)"},
	} {
		f.created, f.recovery = nil, nil
		r := f.run(t, "", append([]string{"connections", "add", "--label", "x"}, test.args...)...)
		contains(t, name, r.out+r.errOut, test.text)
		if test.want == nil {
			if r.code != exitUsage || f.created != nil {
				t.Errorf("%s: %+v, created %+v", name, r, f.created)
			}
		} else if r.code != exitOK || f.created == nil || !reflect.DeepEqual(f.created.BuildsOn, test.want) || f.begun != nil {
			t.Errorf("%s: %+v, created %+v", name, r, f.created)
		}
	}
	contains(t, "form", f.run(t, "", "providers", "combine").out, "--on NAME=ID:PATH")
}

// startWithLenses has a chain: this computer, a server, a folder of it, and an encrypted one in that.
func startWithLenses(t *testing.T) *fakeEngine {
	t.Helper()
	f := startWithVault(t)
	lens := func(id, label, typ string, on ...wire.Reference) wire.Connection {
		return wire.Connection{ID: id, Label: label, Type: typ, BuildsOn: on, Servers: []string{"c_nas"}}
	}
	f.listed = []wire.Connection{
		{ID: "local", Label: "This computer", Type: "local", Root: "/", BuiltIn: true},
		{ID: "c_nas", Label: "NAS", Type: "sftp"}, {ID: "c_zoo", Label: "AAA", Type: "sftp", Root: "/srv"},
		lens("c_vault", "Vault", "crypt", wire.Reference{Connection: "c_docs", Path: "vault"}),
		lens("c_docs", "docs", "alias", wire.Reference{Connection: "c_nas", Path: "docs"}),
		lens("c_all", "all", "combine", wire.Reference{Connection: "c_zoo", Name: "zoo"}, wire.Reference{Connection: "c_vault", Path: "a", Name: "secret"}),
	}
	return f
}

// inACircle are connections that a damaged store can have.
var inACircle = []wire.Connection{
	{ID: "c_one", Label: "one", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_two"}}}, {ID: "c_two", Label: "two", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_one"}}},
	{ID: "c_self", Label: "self", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_self", Path: "a"}}}, {ID: "c_on", Label: "on it", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_two", Path: "b"}}},
}

func TestListOfConnectionsOnOthers(t *testing.T) {
	f := startWithLenses(t)
	want := "ID           TYPE     ROOT                            LABEL\n" +
		"local        local    /                               This computer\n" +
		"c_zoo        sftp     /srv                            AAA\n" +
		"  c_all      combine  zoo=c_zoo:, secret=c_vault:a    all\n" +
		"c_nas        sftp                                     NAS\n" +
		"  c_docs     alias    c_nas:docs                      docs\n" +
		"    c_vault  crypt    c_docs:vault                    Vault\n"
	if r := f.run(t, "", "connections"); strings.ReplaceAll(r.out, " ", "") != strings.ReplaceAll(want, " ", "") || !strings.Contains(r.out, "\n    c_vault  ") {
		t.Errorf("got\n%s\nwant\n%s", r.out, want)
	}
	contains(t, "another order", f.run(t, "", "connections", "list", "--sort", "type").out, "\nc_vault")
	f.listed = append(f.listed, inACircle...)
	r := f.run(t, "", "connections")
	for _, c := range f.listed {
		if strings.Count(r.out, "  "+c.Label+"\n") != 1 {
			t.Errorf("with a circle, %q is not there once: %s", c.Label, r.out)
		}
	}
}

// Removing takes the only key away that filebridge has.
func TestRemoveAnEncryptedFolder(t *testing.T) {
	f := startWithLenses(t)
	if r := f.run(t, "", "connections", "rm", "Vault"); r.code != exitUsage || f.deleted != "" {
		t.Errorf("%+v, deleted %q", r, f.deleted)
	}
	f.lost = wire.Errorf(wire.CodeInternal, "nobody knows what it is")
	if r := f.run(t, "", "connections", "rm", "Vault"); r.code != exitError || f.deleted != "" {
		t.Errorf("without an answer: %+v, deleted %q", r, f.deleted)
	}
	f.lost = nil
	if r := f.run(t, "", "connections", "rm", "Vault", "--yes"); r.code != exitOK || f.deleted != "c_vault" {
		t.Errorf("%+v, deleted %q", r, f.deleted)
	}
	f.deleted = ""
	if r := f.run(t, "", "connections", "rm", "docs"); r.code != exitOK || f.deleted != "c_docs" { // nothing is lost with that
		t.Errorf("%+v, deleted %q", r, f.deleted)
	}
	// What is built on others goes first.
	f.noDelete = &wire.Error{Code: wire.CodeInUse, Message: "it is needed", Details: &wire.Details{Connections: []string{"c_docs", "c_vault", "c_all"}}}
	rm := "filebridge --home " + f.home + " connections rm "
	contains(t, "order", f.run(t, "", "connections", "rm", "NAS").errOut, "in this order:\n  all: "+rm+"c_all\n  Vault: "+rm+"c_vault\n  docs: "+rm+"c_docs\n")
	// Everywhere else the same details do not mean that a connection should go: it can be the only place with a password.
	f.noList = f.noDelete
	contains(t, "another command", f.run(t, "", "ls", "c_nas").errOut, "it is needed (in_use)\n", "  Vault: c_vault\n", "!connections rm")
}

func TestWrongPasswordSaysWhatHelps(t *testing.T) {
	f := startWithLenses(t)
	f.noList = &wire.Error{Code: wire.CodeWrongPassword, Message: "This is not the password of “Vault”", Details: &wire.Details{Connection: "c_vault"}}
	change := "To enter the password of \"Vault\", use: filebridge --home " + f.home + " connections change c_vault --secret password\nIf it has a second one, add: --secret password2\n"
	contains(t, "through another one", f.run(t, "", "ls", "c_all:secret").errOut, change)
	f.noList = wire.Errorf(wire.CodeWrongPassword, "This is not the password of “Vault”")
	contains(t, "itself", f.run(t, "", "ls", "c_vault").errOut, change)

	// For one that somebody has just typed, the connection below is no help. It can be an encrypted folder too.
	f.lookAnswers, f.noCreate = []wire.Look{{State: wire.LookEncrypted}, {State: wire.LookWrong}}, wire.Errorf(wire.CodeWrongPassword, "This is not the password of the files").WithField("password")
	contains(t, "typed", f.run(t, "x\n", "encrypt", "c_vault:inner", "--secret", "password", "--yes").errOut, "This is not the password of the files (wrong_password)", "!To enter the password")
	f.noList = &wire.Error{Code: wire.CodeWrongPassword, Message: "no", Details: &wire.Details{Connection: "c_vault", Field: "target"}}
	contains(t, "in a request", f.run(t, "", "ls", "c_all:secret").errOut, change)

	f.forms = map[string]wire.Provider{"crypt": {Type: "crypt", Fields: []wire.Field{{Name: "password", Class: "secret"}, {Name: "password2", Class: "secret"}}}}
	if r := f.run(t, "right\n\n", "connections", "change", "Vault", "--secret", "password", "--secret", "password2"); r.code != exitOK || !maps.Equal(f.changed, map[string]string{"password": "right", "password2": ""}) {
		t.Errorf("%+v, changed %q", r, f.changed)
	}

	f.noList = nil
	for state, want := range map[wire.LookState]struct {
		code int
		text string
	}{
		wire.LookFits: {exitOK, "Its password opens the files there."}, wire.LookUnknown: {exitOK, "Another check looks further"}, "": {exitOK, "The connection works."},
		wire.LookWrong: {exitError, "nothing in this folder opens"}, wire.LookOther: {exitError, "written with other settings"},
	} {
		f.kept.Encryption = state
		r := f.run(t, "", "connections", "check", "Vault")
		if r.code != want.code || strings.Contains(r.out, "The connection works.") != (want.code == exitOK) {
			t.Errorf("%q: %+v", state, r)
		}
		contains(t, string(state), r.out+r.errOut, want.text)
	}
}

// What was moved into an encrypted folder is plain in the trash beside its old place.
func TestMoveIntoAnEncryptedFolder(t *testing.T) {
	const plain = "The originals are not encrypted, and can still be read in the trash.\n"
	for name, test := range map[string]struct {
		from, to string
		isPlain  bool
	}{
		"into one":           {"c_nas", "c_vault", true},
		"through a combine":  {"c_nas", "c_all:secret", true},
		"beside it":          {"c_nas", "c_all:zoo", false},
		"from one":           {"c_vault", "c_nas", false},
		"out of another one": {"c_vault", "c_all:secret", false},
		"in a circle":        {"c_nas", "c_on", false},
	} {
		f := startWithLenses(t)
		f.listed = append(f.listed, inACircle...)
		moved := between(wire.TransferFinished, 120, 3)
		id, path, _ := strings.Cut(test.to, ":")
		moved.Target = &wire.Location{Connection: id, Path: path}
		f.queue.set(moved)
		entry := movedAway("e_1", "docs", "a", wire.File)
		entry.Connection = test.from
		f.queue.trash = map[string]wire.Trash{" of t_1": {Entries: []wire.TrashEntry{entry}}}
		r := f.run(t, "", "transfers", "t_1")
		if strings.Contains(r.out, plain) != test.isPlain || !strings.Contains(r.out, "Delete them for good with") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// A foreign entry has the name of the server, and no command can do anything with it.
func TestListWithForeignEntries(t *testing.T) {
	f := startFake(t)
	size := int64(7)
	f.listing = wire.Listing{Complete: true, Entries: []wire.Entry{{Name: "a.txt", Path: "a.txt", Kind: wire.File, Size: &size}, {Name: ".DS_Store", Kind: wire.Foreign, Size: &size}}}
	contains(t, "ls", f.run(t, "", "ls", "c_1").out, "             7  -                    a.txt\n", " not encrypted  -                    ! .DS_Store\n")
}

func TestCopyPastAnEncryptedFolder(t *testing.T) {
	f := startWithLenses(t)
	f.queue.fail = map[string]error{"create": &wire.Error{Code: wire.CodeBadRequest, Message: "This folder is encrypted", Details: &wire.Details{Field: "target", Connection: "c_vault"}}}
	r := f.run(t, "", "cp", "c_zoo:a", "c_nas:docs/vault")
	contains(t, "refused", r.errOut, "This folder is encrypted (bad_request)", "use c_vault: as the target", "add: --unencrypted\n")
	f.queue.fail = nil
	f.queue.set(wire.Transfer{ID: "t_1"})
	for _, command := range []string{"cp", "mv"} {
		for _, isMeant := range []bool{false, true} { // nobody says it for the user
			args := []string{command, "--detach", "c_zoo:a", "c_nas:docs/vault"}
			if isMeant {
				args = append(args, "--unencrypted")
			}
			if f.run(t, "", args...); f.queue.created.Unencrypted != isMeant {
				t.Errorf("%s: sent %+v", command, f.queue.created)
			}
		}
	}
}
