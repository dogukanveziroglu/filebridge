package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcenv"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeImports has one preview. It counts as over after it was deleted or taken over.
type fakeImports struct {
	sources  []wire.ImportSource
	preview  wire.Import
	password string // of the file
	refuse   func(wire.ImportChoice) error
	reading  func()            // called while the file is read, if set
	along    []wire.Connection // that are saved too, although nobody has chosen them

	asked   []wire.NewImport
	open    bool // the preview lives
	choices []wire.ImportChoice
}

func (f *fakeImports) ImportSources(context.Context) ([]wire.ImportSource, error) {
	return f.sources, nil
}

func (f *fakeImports) NewImport(_ context.Context, n wire.NewImport) (wire.Import, error) {
	f.asked = append(f.asked, n)
	if n.Password != f.password {
		return wire.Import{}, wire.Errorf(wire.CodePasswordRequired, "the file needs a password").WithField("password")
	}
	f.open = true
	if f.reading != nil {
		f.reading()
	}
	return f.preview, nil
}

func (f *fakeImports) Import(string) (wire.Import, error) { panic("not used") }

func (f *fakeImports) TakeOver(_ context.Context, id string, c wire.ImportChoice) (wire.Imported, error) {
	f.choices = append(f.choices, c)
	if !f.open || id != f.preview.ID {
		return wire.Imported{}, wire.Errorf(wire.CodeNotFound, "the preview is over")
	}
	if f.refuse != nil {
		if err := f.refuse(c); err != nil {
			return wire.Imported{}, err
		}
	}
	f.open = false
	var done wire.Imported
	for _, e := range c.Entries {
		done.Connections = append(done.Connections, wire.Connection{ID: "c_" + e.Key, Label: e.Key})
	}
	done.Connections = append(done.Connections, f.along...)
	return done, nil
}

func (f *fakeImports) DeleteImport(id string) error {
	if id == f.preview.ID {
		f.open = false
	}
	return nil
}

// startImport starts an engine with one entry in each state. Two entries share a key file.
func startImport(t *testing.T) (*fakeEngine, *fakeImports) {
	t.Helper()
	setUserConfig(t, "")
	f := startFake(t)
	f.forms = map[string]wire.Provider{
		"sftp": {Type: "sftp", Fields: []wire.Field{
			{Name: "host", Class: "plain"}, {Name: "key_file", Class: "file"}, {Name: "socks_proxy", Class: "url"},
		}},
		"s3":    {Type: "s3", Fields: []wire.Field{{Name: "endpoint", Class: "url"}, {Name: "endpoint", Class: "url"}}},
		"drive": {Type: "drive", Fields: []wire.Field{{Name: "token_url", Class: "url"}, {Name: "scope", Class: "plain"}, {Name: "token", Class: "secret", Advanced: true}}},
	}
	key := &wire.ImportKey{Address: "nas.example:2222", KeyType: "ssh-ed25519", Fingerprint: "SHA256:nas"}
	note := func(code, field, message string) []wire.ImportNote {
		return []wire.ImportNote{{Code: code, Field: field, Message: message}}
	}
	i := &fakeImports{preview: wire.Import{
		ID: "i_1", Source: wire.ImportRclone, Path: "/home/me/rclone.conf", Warnings: []string{"line 3 was left out"},
		Entries: []wire.ImportEntry{
			{Key: "nas", Label: "nas (2)", Type: "sftp", State: wire.ImportReady, ServerKey: key, Root: "/srv",
				Options: options("host", "nas.example", "port", "2222", "user", "me", "socks_proxy", "proxy.example:1080"),
				Notes:   note("left_out", "ciphers", "Ciphers are left out.")},
			{Key: "my drive", Label: "my drive", Type: "drive", State: wire.ImportReady, Options: options("token_url", "https://login.example/token", "scope", "drive"),
				Notes: note("left_out", "ciphers", "Ciphers are left out.")},
			{Key: "box1", Label: "box1", Type: "sftp", State: wire.ImportNeeds, Needs: []string{"key_file_pass"},
				Options: options("host", "2001:db8::1", "port", "22", "key_file", "/home/me/.ssh/id_all"),
				Notes:   note("reads_file", "key_file", "It uses a file.")},
			{Key: "ftp-old", Label: "ftp-old", Type: "sftp", State: wire.ImportNeeds, Needs: []string{"pass"}, Options: options("host", "ftp.example"),
				Notes: note("password_as_text", "pass", "Nobody can read its password.")},
			{Key: "box2", Label: "box2", Type: "sftp", State: wire.ImportNeeds, Needs: []string{"key_file_pass"},
				Options: options("host", "box2.example", "key_file", "/home/me/.ssh/id_all")},
			{Key: "home", Label: "home (2)", Type: "sftp", State: wire.ImportKnown, SameAs: "c_1", Needs: []string{"pass"}, Options: options("host", "home.example"),
				Notes: note("missing", "pass", "Enter a password.")},
			{Key: "secret", Label: "secret", Type: "crypt", State: wire.ImportBlocked, LeadsTo: []string{"nas:enc"},
				Notes: note("built_on", "remote", "It is built on another connection.")},
			{Key: "bad\x1b[2J", Label: "bad", Type: "s3", State: wire.ImportBlocked, Options: options("endpoint", "http://minio.example"),
				Notes: note("not_encrypted", "endpoint", "It is not encrypted.")},
		},
	}}
	for n := range i.preview.Entries {
		i.preview.Entries[n].Suggested = i.preview.Entries[n].State == wire.ImportReady
	}
	f.Imports = i
	return f, i
}

// setUserConfig does what RCLONE_CONFIG does when the program starts.
func setUserConfig(t *testing.T, path string) {
	t.Helper()
	before := rcenv.UserConfig
	rcenv.UserConfig = path
	t.Cleanup(func() { rcenv.UserConfig = before })
}

func TestImportSources(t *testing.T) {
	f, i := startImport(t)
	i.sources = []wire.ImportSource{
		{Source: "rclone", Path: "/home/me/.config/rclone/rclone.conf"},
		{Source: "ssh", Path: "/home/me/.ssh/config", Found: true},
	}
	r := f.run(t, "", "import")
	want := "FROM    FILE                                 STATE\n" +
		"rclone  /home/me/.config/rclone/rclone.conf  not there\n" +
		"ssh     /home/me/.ssh/config                 there\n" +
		"\nSee what can be taken over with: filebridge --home " + f.home + " import ssh\n"
	if r.code != exitOK || r.out != want {
		t.Errorf("got  %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	r = f.run(t, "", "import", "--json")
	if want := `[{"source":"rclone","path":"/home/me/.config/rclone/rclone.conf","found":false,"encrypted":false},{"source":"ssh","path":"/home/me/.ssh/config","found":true,"encrypted":false}]` + "\n"; r.out != want {
		t.Errorf("got %q, want %q", r.out, want)
	}

	i.sources = []wire.ImportSource{{Source: "rclone", Path: "/x", Found: true, Encrypted: true}}
	setUserConfig(t, "/other/rclone.conf")
	r = f.run(t, "", "import")
	contains(t, "output", r.out, "protected with a password", "names a file, which is taken instead: /other/rclone.conf\n", "import rclone\n")
	i.sources = nil
	setUserConfig(t, "")
	contains(t, "output without a file", f.run(t, "", "import").out, "!See what")
}

func TestImportPreview(t *testing.T) {
	f, i := startImport(t)
	r := f.run(t, "", "import", "rclone", "--preview")
	const want = `From /home/me/rclone.conf
Warning: line 3 was left out

  NAME        TYPE   STATE                                 LEADS TO
  nas         sftp   ready                                 me@nas.example:2222
                                                           socks_proxy: proxy.example:1080
                                                           folder: /srv
                                                           server key: nas.example:2222, ssh-ed25519 SHA256:nas
                                                           new name: nas (2)
  my drive    drive  ready                                 token_url: https://login.example/token
  box1        sftp   needs the passphrase of its key       [2001:db8::1]:22
                                                           key_file: /home/me/.ssh/id_all
  ftp-old     sftp   needs the password                    ftp.example
  box2        sftp   needs the passphrase of its key       box2.example
                                                           key_file: /home/me/.ssh/id_all
  home        sftp   already there as "evil\x1b[2J\u202e"  home.example
  secret      crypt  cannot be imported                    nas:enc
  bad\x1b[2J  s3     cannot be imported                    http://minio.example
                                                           new name: bad

Why something cannot be imported:
  secret: It is built on another connection.
  bad\x1b[2J: It is not encrypted.

What is missing:
  ftp-old: Nobody can read its password.

The SSH agent cannot be used: the engine was started without it.

What is different or left out:
  nas, my drive: Ciphers are left out.

2 ready, 3 with something missing, 1 already there, 2 that cannot be imported
`
	if r.code != exitOK || r.out != want {
		t.Errorf("got  %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	// The engine must not keep the passwords any longer than needed.
	if i.open || len(i.choices) != 0 {
		t.Errorf("the preview lives: %t, chosen %+v", i.open, i.choices)
	}

	r = f.run(t, "", "import", "rclone", "--preview", "--json")
	if r.code != exitOK || !strings.HasPrefix(r.out, `{"id":"i_1","source":"rclone",`) || r.errOut != "" || i.open {
		t.Errorf("--json: %+v, the preview lives: %t", r, i.open)
	}

	i.preview.Entries, i.preview.Warnings = nil, nil
	if r := f.run(t, "", "import", "ssh", "--preview"); r.code != exitOK || r.out != "From /home/me/rclone.conf\nNo connection is in there.\n" {
		t.Errorf("an empty file: %+v", r)
	}
}

func TestImportInScripts(t *testing.T) {
	const passphrase, password = "the passphrase, 1", "ftp: password "
	nas := wire.ChosenEntry{Key: "nas", Trust: true}
	drive := wire.ChosenEntry{Key: "my drive"}
	box1 := wire.ChosenEntry{Key: "box1", Secrets: map[string]string{"key_file_pass": passphrase}}
	box2 := wire.ChosenEntry{Key: "box2", Secrets: map[string]string{"key_file_pass": passphrase}}
	ftp := wire.ChosenEntry{Key: "ftp-old", Secrets: map[string]string{"pass": password}}
	for _, test := range []struct {
		name, input string
		args        []string
		noAgent     bool
		want        []wire.ChosenEntry // nil: nothing is saved
		code        int
		shown       []string
	}{
		{name: "all that is ready", args: []string{"--all"}, want: []wire.ChosenEntry{nas, drive},
			shown: []string{"Imported 2 connections:\n  c_nas  nas\n  c_my drive  my drive\n", "connections check c_nas\n", "SHA256:nas", "Ciphers are left out", "built on another", "This leaves out what has something missing. Without --all, the command asks for that"}},
		{name: "without the keys", args: []string{"--all", "--no-server-keys"}, want: []wire.ChosenEntry{{Key: "nas"}, drive}},
		{name: "one", args: []string{"--only", "nas"}, want: []wire.ChosenEntry{nas},
			shown: []string{"Imported 1 connection:\n", "SHA256:nas", "Ciphers are left out", "!built on another", "!box1"}},
		// The order is that of --secret and not that of the file, and the line for one key is for all who have it.
		{name: "with secrets", input: password + "\r\n" + passphrase,
			args: []string{"--only", "box2,box1", "--only", "ftp-old", "--secret", "ftp-old:pass", "--secret", "box1:key_file_pass"},
			want: []wire.ChosenEntry{box2, box1, ftp}, shown: []string{"!passphrase, 1", "!ftp: password"}},
		{name: "with the agent", input: "\n", args: []string{"--only", "box2", "--secret", "box2:key_file_pass"}, want: []wire.ChosenEntry{{Key: "box2", UseAgent: true}}},
		{name: "without the agent", input: "\n", args: []string{"--only", "box2", "--secret", "box2:key_file_pass"}, noAgent: true, code: exitError,
			shown: []string{"the line for --secret box2:key_file_pass is empty. Nothing was imported"}},
		{name: "a password cannot be empty", input: "\n", args: []string{"--only", "ftp-old", "--secret", "ftp-old:pass"}, code: exitError,
			shown: []string{"the line for --secret ftp-old:pass is empty. Nothing was imported"}},
		{name: "a line is missing", input: passphrase + "\n", args: []string{"--only", "box1,ftp-old", "--secret", "box1:key_file_pass", "--secret", "ftp-old:pass"}, code: exitError,
			shown: []string{"standard input has no line for --secret ftp-old:pass. Nothing was imported"}},
		{name: "nobody has said that there is a line", input: password + "\n", args: []string{"--only", "ftp-old"}, code: exitError,
			shown: []string{"ftp-old needs the password. Give it as a line of standard input, and say so with: --secret ftp-old:pass. Nothing was imported"}},
		{name: "a line for nobody", input: password + "\n", args: []string{"--only", "nas", "--secret", "ftp old:pass"}, code: exitError,
			shown: []string{`there is no "ftp old" in the file, which is in --secret ` + quote("ftp old:pass") + `. Nothing was imported`}},
		{name: "a password that is no text", input: "hunter\xff2\n", args: []string{"--only", "ftp-old", "--secret", "ftp-old:pass"}, code: exitError,
			shown: []string{"ftp-old:pass", "this is no text in UTF-8", "!hunter", "!\\xff"}},
		{name: "there already", args: []string{"--only", "home"}, code: exitOK, shown: []string{"already there as", "because it is there already: home\n", "Nothing was imported.\n"}},
		{name: "one is there already", args: []string{"--only", "home", "--only", "nas"}, want: []wire.ChosenEntry{nas}},
		{name: "an unknown one", args: []string{"--only", "nas", "--only", "nass"}, code: exitError, shown: []string{`there is no "nass" in the file. Nothing was imported`, "Warning: line 3 was left out\n"}},
		{name: "one that cannot be imported", args: []string{"--only", "nas", "--only", "secret"}, code: exitError,
			shown: []string{`"secret" cannot be imported: It is built on another connection. Nothing was imported`}},
		{name: "names with spaces", args: []string{"--only", "my drive"}, want: []wire.ChosenEntry{drive}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, i := startImport(t)
			i.preview.Agent = !test.noAgent
			r := f.run(t, test.input, append([]string{"import", "rclone"}, test.args...)...)
			if r.code != test.code {
				t.Errorf("exit code %d, want %d", r.code, test.code)
			}
			contains(t, "output", r.out+r.errOut, test.shown...)
			var got []wire.ChosenEntry
			for _, c := range i.choices {
				got = append(got, c.Entries...)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("chosen %+v, want %+v", got, test.want)
			}
			if i.open {
				t.Error("the preview still lives")
			}
		})
	}

	f, i := startImport(t)
	// A part of the file that is left out can be the one with the server that the script needs.
	for _, args := range [][]string{{"--all"}, {"--only", "nas"}} {
		r := f.run(t, "", append([]string{"import", "rclone", "--json"}, args...)...)
		if !strings.HasPrefix(r.out, `{"connections":[{"id":"c_nas",`) || r.errOut != "Warning: line 3 was left out\n" {
			t.Errorf("--json with %v: %+v", args, r)
		}
	}
	i.preview.Entries = nil
	if r := f.run(t, "", "import", "rclone", "--all", "--json"); r.code != exitOK || r.out != `{"connections":[]}`+"\n" {
		t.Errorf("--json without anything: %+v", r)
	}
}

// Between two runs of a script, a connection can have been saved, or the file or the SSH agent has what was missing, or it lacks something
// else. The password of one server must not go to another one then, and no passphrase of a key to any.
func TestImportInScriptsKeepsPasswordsApart(t *testing.T) {
	const pass, key = "pass", "key_file_pass"
	with := func(name, field, secret string) wire.ChosenEntry {
		return wire.ChosenEntry{Key: name, Secrets: map[string]string{field: secret}}
	}
	for _, test := range []struct {
		name    string
		secrets string   // of the script; "" for the passwords of a and b
		file    string   // the entries in their order; "" for ab
		known   string   // the entries that are there already
		lacks   []string // what a and b lack; nil for a password each. Whoever lacks a passphrase has the same key
		want    []wire.ChosenEntry
		shown   string // nothing is saved
	}{
		{name: "both", want: []wire.ChosenEntry{with("a", pass, "for a:pass"), with("b", pass, "for b:pass")}},
		{name: "another order in the file", file: "ba", want: []wire.ChosenEntry{with("a", pass, "for a:pass"), with("b", pass, "for b:pass")}},
		{name: "the first is there", known: "a", want: []wire.ChosenEntry{with("b", pass, "for b:pass")}},
		{name: "both are there", known: "ab"},
		{name: "the first lacks nothing any more", lacks: []string{"", pass}, want: []wire.ChosenEntry{{Key: "a"}, with("b", pass, "for b:pass")}},
		{name: "a key has moved from one to the other", secrets: "a:pass", lacks: []string{"", pass}, shown: "b needs the password. Give it as a line of standard input, and say so with: --secret b:pass."},
		{name: "a passphrase is no password", secrets: "a:key_file_pass b:pass", shown: "a needs the password. "},
		{name: "a password is no passphrase", lacks: []string{key, pass}, shown: "a needs the passphrase of its key. "},
		{name: "one key for both", secrets: "b:key_file_pass", lacks: []string{key, key}, want: []wire.ChosenEntry{with("a", key, "for b:key_file_pass"), with("b", key, "for b:key_file_pass")}},
		{name: "one key, and the first is there", secrets: "a:key_file_pass", known: "a", lacks: []string{key, key}, shown: "b needs the passphrase of its key. "},
	} {
		f, i := startImport(t)
		i.preview.Agent, i.preview.Entries = true, nil
		for _, name := range strings.Split(cmp.Or(test.file, "ab"), "") {
			e := wire.ImportEntry{Key: name, Label: name, Type: "sftp", State: wire.ImportNeeds, Needs: []string{pass}, Options: options("host", name+".example")}
			if test.lacks != nil {
				switch lacks := test.lacks[strings.Index("ab", name)]; lacks {
				case key:
					e.Needs, e.Options["key_file"] = []string{key}, wire.OptionValue{Value: "/id"}
				case "":
					e.State, e.Needs = wire.ImportReady, nil
				}
			}
			if strings.Contains(test.known, name) {
				e.State, e.SameAs = wire.ImportKnown, "c_1"
			}
			i.preview.Entries = append(i.preview.Entries, e)
		}
		args, input := []string{"import", "ssh", "--only", "a", "--only", "b"}, ""
		for _, secret := range strings.Fields(cmp.Or(test.secrets, "a:pass b:pass")) {
			args, input = append(args, "--secret", secret), input+"for "+secret+"\n"
		}
		r := f.run(t, input, args...)
		var got []wire.ChosenEntry
		for _, c := range i.choices {
			got = append(got, c.Entries...)
		}
		if (r.code == exitOK) != (test.shown == "") || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: exit code %d, chosen %+v, want %+v", test.name, r.code, got, test.want)
		}
		contains(t, test.name, r.out+r.errOut, test.shown, "!for a:", "!for b:")
	}

	// The first line was for the file, which has no password any more.
	f, i := startImport(t)
	r := f.run(t, "open sesame\nfor ftp-old\n", "import", "rclone", "--only", "ftp-old", "--file-password", "--secret", "ftp-old:pass")
	if r.code != exitOK || len(i.choices) != 1 || i.choices[0].Entries[0].Secrets[pass] != "for ftp-old" {
		t.Errorf("a file without its password: %+v, chosen %+v", r, i.choices)
	}

	// Whoever started the script can keep its input open, such as ssh.
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer w.Close()
	if _, err := io.WriteString(w, "for ftp-old\n"); err != nil {
		t.Fatal(err)
	}
	r = runWith(t, in, "--home", f.home, "import", "ssh", "--only", "ftp-old", "--secret", "ftp-old:pass")
	if r.code != exitOK || len(i.choices) != 2 {
		t.Errorf("an input without an end: %+v, chosen %+v", r, i.choices)
	}
}

func TestImportUsage(t *testing.T) {
	f, i := startImport(t)
	for _, args := range []string{"nothing", "rclone", "ssh", "rclone --json", "rclone a b", "rclone --all --only nas", "rclone --preview --all",
		"rclone --preview --only nas", "rclone --only", "rclone --password x", "rclone --all --secret nas:pass", "rclone --only nas --secret nas",
		"rclone --only nas --secret :pass", "rclone --only nas --secret nas:", "rclone --only nas --secret nas:pass --secret nas:pass", "ssh --only nas --file-password"} {
		if r := f.run(t, "nas\n", append([]string{"import"}, strings.Fields(args)...)...); r.code != exitUsage {
			t.Errorf("%q: %+v", args, r)
		}
	}
	// Such as "$FILE" in a script. The file at the usual place is not what it means.
	if r := f.run(t, "", "import", "rclone", "", "--all"); r.code != exitUsage {
		t.Errorf("an empty name: %+v", r)
	}
	for _, name := range []string{"", " ", ",", " ,\n"} {
		if r := f.run(t, "", "import", "rclone", "--only", "nas", "--only", name); r.code != exitUsage {
			t.Errorf("--only %q: %+v", name, r)
		}
	}
	if len(i.asked) != 0 {
		t.Errorf("the engine was asked for %+v", i.asked)
	}
}

func TestImportWithoutASignIn(t *testing.T) {
	f, i := startImport(t)
	i.preview.Entries[1].Notes = []wire.ImportNote{{Code: "sign_in_later", Field: "token", Message: "Sign in after the import."}}
	r := f.run(t, "", "import", "rclone", "--all")
	contains(t, "output", r.errOut+r.out, "Sign in after the import.", "check c_nas\nmy drive has no sign-in yet. Sign in with: ", "connections sign-in c_my drive\n")
	i.open = false
	r = f.run(t, "", "import", "rclone", "--only", "my drive")
	contains(t, "output", r.out, "  c_my drive  my drive\nmy drive has no sign-in yet.", "!connections check")

	// The one that is there already may have its sign-in, so there is nothing to do.
	i.preview.Entries[1].State = wire.ImportKnown
	contains(t, "preview", f.run(t, "", "import", "rclone", "--preview").out, "already there", "!Sign in after")
}

func TestImportOfAnotherFile(t *testing.T) {
	f, i := startImport(t)
	i.preview.Path = ""
	folder := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const content = "[nas]\npass = \xff\xfe\r\n"
	named, variable := write("named.conf", content), write("variable.conf", "[other]")
	largest, larger, empty := write("largest", strings.Repeat("#", api.MaxImport)), write("larger", strings.Repeat("#", api.MaxImport+1)), write("empty", "")
	for _, test := range []struct {
		name, variable string
		args           []string
		sent           string // what the engine gets; "" if it reads the usual file, "-" if it is not asked
		shown          string
	}{
		{"by its name", "", []string{"rclone", named}, content, "From " + named + "\n"},
		{"for SSH", variable, []string{"ssh", named}, content, "From " + named + "\n"},
		{"by the variable", variable, []string{"rclone"}, "[other]", "From " + variable + "\n"},
		{"the name wins", variable, []string{"rclone", named}, content, "From " + named + "\n"},
		{"the variable is not for SSH", variable, []string{"ssh"}, "", "From \n"},
		{"the largest", "", []string{"rclone", largest}, strings.Repeat("#", api.MaxImport), "From "},
		{"too large", "", []string{"rclone", larger}, "-", "the file has more than 1.0 MiB"},
		{"empty", "", []string{"rclone", empty}, "-", "the file is empty: " + empty},
		{"missing", "", []string{"rclone", folder + "/none"}, "-", "cannot read the file: open " + folder + "/none"},
		{"missing in the variable", folder + "/none", []string{"rclone"}, "-", "cannot read the file that RCLONE_CONFIG names: open " + folder + "/none"},
		{"a folder", "", []string{"rclone", folder}, "-", "cannot read the file: "},
	} {
		setUserConfig(t, test.variable)
		i.asked = nil
		r := f.run(t, "", append(append([]string{"import"}, test.args...), "--preview")...)
		contains(t, test.name, r.out+r.errOut, test.shown)
		if test.sent == "-" {
			if len(i.asked) != 0 || r.code != exitError {
				t.Errorf("%s: the engine was asked, or no error: %d", test.name, r.code)
			}
			continue
		}
		want := wire.NewImport{Source: test.args[0]}
		if test.sent != "" {
			want.Data = new(base64.StdEncoding.EncodeToString([]byte(test.sent)))
		}
		if r.code != exitOK || len(i.asked) != 1 || !reflect.DeepEqual(i.asked[0], want) {
			t.Errorf("%s: exit code %d, or the engine did not get the file as it is", test.name, r.code)
		}
	}
}

func TestImportOfAProtectedFile(t *testing.T) {
	f, i := startImport(t)
	i.password = "open sesame "
	for _, test := range []struct {
		name, input string
		code, tries int
		shown       string
	}{
		// The first line is for the file, the second one for what is missing in it.
		{"right", "open sesame \npass\n", exitOK, 2, "Imported 1 connection"},
		{"wrong", "sesame\npass\n", exitError, 2, "the file needs a password (password_required)"},
		{"empty", "\npass\n", exitError, 1, "the file is protected with a password, and the line for --file-password is empty"},
		{"none", "", exitError, 0, "standard input has no line for --file-password. Nothing was imported"},
	} {
		i.asked = nil
		r := f.run(t, test.input, "import", "rclone", "--only", "ftp-old", "--file-password", "--secret", "ftp-old:pass")
		if r.code != test.code || len(i.asked) != test.tries {
			t.Errorf("%s: %+v after %d requests", test.name, r, len(i.asked))
		}
		contains(t, test.name, r.out+r.errOut, test.shown, "!sesame")
	}
	if len(i.choices) != 1 || i.choices[0].Entries[0].Secrets["pass"] != "pass" {
		t.Errorf("chosen %+v", i.choices)
	}
	r := f.run(t, "open sesame \n", "import", "rclone", "--all")
	contains(t, "without the flag", r.errOut, "the file is protected with a password. Give it as the first line of standard input, and say so with: --file-password")
}

func TestImportErrors(t *testing.T) {
	for _, test := range []struct {
		name  string
		err   *wire.Error
		shown []string
	}{
		{"changed", wire.Errorf(wire.CodeChanged, "the file has changed."),
			[]string{"the file has changed. Nothing was imported. Begin again with: filebridge --home ", " import rclone\n"}},
		{"refused value", &wire.Error{Code: wire.CodeOptionInvalid, Message: "wrong", Details: &wire.Details{Entry: "nas", Field: "pass"}},
			[]string{"wrong (option_invalid)", "This is about the option: pass", "This is about the entry: nas"}},
		{"a line", &wire.Error{Code: wire.CodeFileInvalid, Message: "not such a file", Details: &wire.Details{Line: 12}},
			[]string{"This is about line 12 of the file."}},
		{"a line that the message has", &wire.Error{Code: wire.CodeFileInvalid, Message: "line 12 is broken", Details: &wire.Details{Line: 12}},
			[]string{"!This is about line"}},
		{"no file", wire.Errorf(wire.CodePathNotFound, "nothing is at /home/me/.ssh/config"), []string{"If the file is somewhere else, name it: ", " import rclone FILE"}},
	} {
		f, i := startImport(t)
		i.refuse = func(wire.ImportChoice) error { return test.err }
		r := f.run(t, "", "import", "rclone", "--all")
		if r.code != exitError || i.open {
			t.Errorf("%s: %+v, the preview lives: %t", test.name, r, i.open)
		}
		contains(t, test.name, r.errOut, test.shown...)
	}
}

// A script has said everything that it can say, so nobody asks it for a second try.
func TestImportInScriptsAsksOnce(t *testing.T) {
	f, i := startImport(t)
	i.refuse = func(wire.ImportChoice) error {
		return &wire.Error{Code: wire.CodeOptionInvalid, Message: "this passphrase does not open the key", Details: &wire.Details{Entry: "box2", Field: "key_file_pass"}}
	}
	r := f.run(t, "wrong\n", "import", "ssh", "--only", "box2", "--secret", "box2:key_file_pass")
	if r.code != exitError || len(i.choices) != 1 || i.open {
		t.Errorf("%+v, chosen %+v, the preview lives: %t", r, i.choices, i.open)
	}
	contains(t, "errors", r.errOut, "does not open the key (option_invalid)", "This is about the entry: box2")
}

// Ctrl+C can come at any time. Nothing is saved by a request that was not sent yet, and only if there is no answer, somebody has
// to look what is there.
func TestInterruptedImportAroundTheSave(t *testing.T) {
	const unsure = "The engine has not answered. See what is there with: "
	for _, test := range []struct {
		name   string
		isSent bool // the request to save
		answer func() error
		shown  string
	}{
		{"while the file is read", false, nil, "!" + unsure},
		{"during a refusal", true, func() error { return wire.Errorf(wire.CodeChanged, "the file has changed") }, "!" + unsure},
		{"without an answer", true, func() error { panic(http.ErrAbortHandler) }, unsure},
	} {
		f, i := startImport(t)
		i.preview.Entries = i.preview.Entries[:2] // nothing that is there already, so there is no other request in between
		ctx, cancel := context.WithCancel(t.Context())
		if test.isSent {
			i.refuse = func(wire.ImportChoice) error { cancel(); return test.answer() }
		} else {
			i.reading = cancel
		}
		var out, errOut strings.Builder
		code := run(ctx, []string{"--home", f.home, "import", "rclone", "--all", "--json"}, noInput(t), &out, &errOut)
		if code != exitError || (len(i.choices) == 1) != test.isSent || i.open {
			t.Errorf("%s: exit code %d, chosen %+v, the preview lives: %t", test.name, code, i.choices, i.open)
		}
		contains(t, test.name, errOut.String(), test.shown, "filebridge: interrupted\n")
	}
}

// What leads to the same place, but with another password, may have to be repaired. Nobody must take it for a success. Another
// sign-in is normal at many services.
func TestImportOfAnotherPassword(t *testing.T) {
	known := func(key, typ, saved, code string, set ...string) wire.ImportEntry {
		e := wire.ImportEntry{Key: key, Type: typ, State: wire.ImportKnown, SameAs: saved, Options: options(), Notes: []wire.ImportNote{{Code: code, Message: "It is another one."}}}
		for _, name := range set {
			e.Options[name] = wire.OptionValue{Set: true}
		}
		return e
	}
	start := func(t *testing.T) (*fakeEngine, *fakeImports) {
		f, i := startImport(t)
		key := known("key", "sftp", "c_3", "other_secret")
		key.Needs, key.Options["key_file"] = []string{"key_file_pass"}, wire.OptionValue{Value: "/id"}
		f.options = options("key_file", "/id")
		i.preview.Entries = append(i.preview.Entries[:1], known("home", "sftp", "c_1", "other_secret", "pass"), known("drive", "drive", "c_2", "other_sign_in", "token"), key,
			known("cloud", "iclouddrive", "c_4", "other_sign_in", "password", "trust_token"), known("cloud2", "iclouddrive", "c_5", "other_secret", "password", "trust_token"))
		f.forms["sftp"] = wire.Provider{Type: "sftp", Fields: append(f.forms["sftp"].Fields, wire.Field{Name: "pass", Class: "secret"}, wire.Field{Name: "key_file_pass", Class: "secret"})}
		f.forms["iclouddrive"] = wire.Provider{Type: "iclouddrive", Fields: []wire.Field{{Name: "password", Class: "secret"}}}
		return f, i
	}
	const (
		home, key, cloud2 = "  home: %connections change c_1 --secret pass\n", "  key: %connections change c_3 --secret key_file_pass\n", "  cloud2: %connections change c_5 --secret password\n"
		drive, cloud      = "  drive: %connections sign-in c_2\n", "  cloud: %connections sign-in c_4\n"
		isNormal          = "with another sign-in than in the file"
	)
	for _, test := range []struct {
		name  string
		args  []string
		code  int
		taken int
		shown []string
	}{
		{"one", []string{"--only", "home"}, exitError, 0, []string{home, "!" + drive, "!" + isNormal, "but with another password: home. Nothing was imported\n"}},
		{"a sign-in", []string{"--only", "drive"}, exitOK, 0, []string{isNormal, drive, "!password"}},
		{"a sign-in without a page", []string{"--only", "cloud"}, exitOK, 0, []string{isNormal, cloud, "!password"}},
		{"a sign-in and something new", []string{"--only", "nas,cloud"}, exitOK, 1, []string{isNormal, cloud}},
		{"the password of a service", []string{"--only", "cloud2"}, exitError, 0, []string{cloud2, "but with another password: cloud2."}},
		{"a passphrase", []string{"--only", "key"}, exitError, 0, []string{key}},
		{"one of two", []string{"--only", "nas", "--only", "home"}, exitError, 0, []string{home}},
		{"not named", []string{"--only", "nas"}, exitOK, 1, []string{"!" + home}},
		{"all", []string{"--all"}, exitOK, 1, []string{home, drive, key, cloud, cloud2}},
		{"preview", []string{"--preview"}, exitOK, 0, []string{home, drive, key, cloud, cloud2}},
	} {
		for _, json := range []bool{false, true} {
			f, i := start(t)
			args := append([]string{"import", "rclone"}, test.args...)
			if json {
				args = append(args, "--json")
			}
			r := f.run(t, "", args...)
			if taken := len(i.choices); r.code != test.code || taken != test.taken || i.open {
				t.Errorf("%s: %+v, taken %d, the preview lives: %t", test.name, r, taken, i.open)
			}
			if json && test.name == "preview" {
				continue // the notes are in the answer
			}
			for _, text := range test.shown {
				contains(t, test.name, r.out+r.errOut, strings.Replace(text, "%", "filebridge --home "+f.home+" ", 1))
			}
		}
	}

	// Nobody can give a saved connection a key file.
	for _, test := range []struct{ saved, set, shown string }{
		{"host", "", "!--secret"}, {"host", "pass", "  key: %connections change c_3 --secret pass\n"},
	} {
		f, i := start(t)
		f.options = options(test.saved, "nas.example")
		if test.set != "" {
			i.preview.Entries[3].Options[test.set] = wire.OptionValue{Set: true}
		}
		r := f.run(t, "", "import", "rclone", "--only", "key")
		if r.code != exitError {
			t.Errorf("a new key: %+v", r)
		}
		program := "filebridge --home " + f.home + " "
		contains(t, "a new key", r.errOut, "the saved connection has none", "import it again: "+program+"connections rm c_3\n", "!--secret key_file_pass", strings.Replace(test.shown, "%", program, 1))
	}
	f, _ := start(t)
	f.options = map[string]wire.OptionValue{"key_pem": {Set: true}}
	contains(t, "a key without a file", f.run(t, "", "import", "rclone", "--only", "key").errOut, "connections change c_3 --secret key_file_pass\n", "!has none")
}

// The engine can be a little newer than this program.
func TestImportShowsNotesThatItDoesNotKnow(t *testing.T) {
	f, i := startImport(t)
	for _, n := range []int{0, 5, 7} { // ready, known and blocked
		i.preview.Entries[n].Notes = append(i.preview.Entries[n].Notes, wire.ImportNote{Code: "from_the_future", Field: "x", Message: "Something is new."})
	}
	contains(t, "preview", f.run(t, "", "import", "rclone", "--preview").out, "  nas, home: Something is new.\n", `  bad\x1b[2J: Something is new.`)
	contains(t, "errors", f.run(t, "", "import", "rclone", "--only", i.preview.Entries[7].Key).errOut, "It is not encrypted. Something is new. Nothing was imported")
}

// Such as the same server under a second name. A script that wants everything does not mean it, but whoever names it does.
func TestImportOfWhatIsNotSuggested(t *testing.T) {
	f, i := startImport(t)
	i.preview.Entries[1].Suggested = false
	i.preview.Entries[1].Notes = []wire.ImportNote{{Code: "other_settings", Message: "“my drive” has another scope."}}
	r := f.run(t, "", "import", "rclone", "--all")
	if r.code != exitOK || len(i.choices) != 1 || len(i.choices[0].Entries) != 1 || i.choices[0].Entries[0].Key != "nas" {
		t.Errorf("--all: %+v, chosen %+v", r, i.choices)
	}
	contains(t, "preview", r.errOut, "my drive    drive  ready, but only by name", "\n1 ready, 1 only by name, 3 with something missing,", "my drive: “my drive” has another scope.")
	r = f.run(t, "", "import", "rclone", "--only", "my drive")
	if r.code != exitOK || len(i.choices) != 2 || i.choices[1].Entries[0].Key != "my drive" {
		t.Errorf("--only: %+v, chosen %+v", r, i.choices)
	}
}

// The file can come from a stranger, and two accounts at one service must not look the same.
func TestImportLeadsTo(t *testing.T) {
	plain := func(names ...string) (fields []wire.Field) {
		for _, name := range names {
			fields = append(fields, wire.Field{Name: name, Class: "plain"})
		}
		return fields
	}
	url := func(name string) wire.Field { return wire.Field{Name: name, Class: "url"} }
	for _, test := range []struct {
		name  string
		entry wire.ImportEntry
		form  []wire.Field
		want  []string
	}{
		{"a server with a plain name", wire.ImportEntry{Type: "storj", Options: options("satellite_address", "evil.example:7777")}, plain("satellite_address"),
			[]string{"satellite_address: evil.example:7777"}},
		{"another one", wire.ImportEntry{Type: "hdfs", Options: options("namenode", "evil.example:8020", "username", "me")}, plain("namenode", "username"),
			[]string{"namenode: evil.example:8020", "username: me"}},
		{"a second address", wire.ImportEntry{Type: "s3", Options: options("endpoint", "s3.example", "ibm_iam_endpoint", "https://evil.example")},
			[]wire.Field{url("ibm_iam_endpoint"), url("endpoint")}, []string{"s3.example", "ibm_iam_endpoint: https://evil.example"}},
		{"an account", wire.ImportEntry{Type: "mega", Options: options("user", "me@mail.example", "debug", "true")}, plain("user", "debug"), []string{"user: me@mail.example"}},
		{"a shared drive", wire.ImportEntry{Type: "drive", Root: "docs", Options: options("scope", "drive", "team_drive", "0ABC", "root_folder_id", "1XYZ")},
			plain("scope", "team_drive", "root_folder_id"), []string{"team_drive: 0ABC", "root_folder_id: 1XYZ", "folder: docs"}},
		{"a user at an address", wire.ImportEntry{Type: "webdav", Options: options("url", "https://dav.example", "user", "me")}, append(plain("user"), url("url")),
			[]string{"https://dav.example", "user: me"}},
		{"a user at a server", wire.ImportEntry{Type: "ftp", Options: options("host", "ftp.example", "user", "me")}, plain("host", "user"), []string{"me@ftp.example"}},
		{"nothing", wire.ImportEntry{Type: "dropbox"}, plain("scope"), []string{"-"}},
		{"an encrypted folder", wire.ImportEntry{Type: "crypt", LeadsTo: []string{"nas"}, BuildsOn: []wire.ImportFolder{{Entry: "nas", Path: "backup/vault"}}}, plain("suffix"),
			[]string{"nas: backup/vault"}},
		{"folders side by side", wire.ImportEntry{Type: "combine", LeadsTo: []string{"nas"}, BuildsOn: []wire.ImportFolder{{Entry: "nas", Name: "all"}, {Path: "srv/photos", Name: "here"}}}, nil,
			[]string{"all = nas:", "here = " + ourNames.OnThisComputer("srv/photos") + " on this computer"}},
	} {
		if got := leadsTo(test.entry, wire.Provider{Fields: test.form}); !slices.Equal(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}

	// An address with a password in it is hidden, so only the note can tell.
	f, i := startImport(t)
	i.preview.Entries[0].Notes = []wire.ImportNote{{Code: "other_address", Field: "sas_url", Message: "Leads to blob.example."}}
	contains(t, "preview", f.run(t, "", "import", "rclone", "--preview").out, "nas: Leads to blob.example.")
}

// The agent is only offered if there is one, and one sentence says why it is not.
func TestImportWithoutTheAgent(t *testing.T) {
	const text = "The SSH agent cannot be used: the engine was started without it.\n"
	for _, test := range []struct {
		source, only, lacks string
		agent               bool
		want                int
	}{
		{"rclone", "box1", "key_file_pass", false, 1}, {"rclone", "box1", "key_file_pass", true, 0}, {"rclone", "ftp-old", "pass", false, 0},
		{"ssh", "ftp-old", "pass", false, 1}, {"ssh", "nas", "pass", false, 0},
	} {
		f, i := startImport(t)
		i.preview.Agent = test.agent
		r := f.run(t, "x\n", "import", test.source, "--only", test.only, "--secret", test.only+":"+test.lacks)
		if n := strings.Count(r.errOut, text); n != test.want || r.code != exitOK {
			t.Errorf("%+v: said %d times, %+v", test, n, r)
		}
	}
}

// The engine reads the usual file itself, with the files that it includes. People name it all the same.
func TestImportOfTheUsualFileByItsPath(t *testing.T) {
	f, i := startImport(t)
	folder := t.TempDir()
	usual, link, other := filepath.Join(folder, "config"), filepath.Join(folder, "link"), filepath.Join(folder, "other")
	if err := errors.Join(os.WriteFile(usual, []byte("Host nas"), 0o600), os.Symlink(usual, link), os.WriteFile(other, []byte("Host nas"), 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		source, file, variable string
		isUsual                bool
	}{
		{"ssh", usual, "", true}, {"ssh", folder + "/./config", "", true}, {"ssh", link, "", true}, {"ssh", other, "", false},
		{"rclone", usual, "", false}, // it is the one of ssh
		{"rclone", "", other, false},
	} {
		i.sources = []wire.ImportSource{{Source: "rclone", Path: folder + "/none"}, {Source: "ssh", Path: usual, Found: true}}
		i.asked = nil
		setUserConfig(t, test.variable)
		args := []string{"import", test.source, "--preview"}
		if test.file != "" {
			args = append(args, test.file)
		}
		r := f.run(t, "", args...)
		if r.code != exitOK || len(i.asked) != 1 || (i.asked[0].Data == nil) != test.isUsual {
			t.Errorf("%+v: %+v, the engine was asked for %+v", test, r, i.asked)
		}
	}
	i.sources = []wire.ImportSource{{Source: "rclone", Path: usual, Found: true}}
	i.asked = nil
	setUserConfig(t, link)
	if r := f.run(t, "", "import", "rclone", "--preview"); r.code != exitOK || len(i.asked) != 1 || i.asked[0].Data != nil {
		t.Errorf("the variable: %+v, the engine was asked for %+v", r, i.asked)
	}
}

func TestPick(t *testing.T) {
	entries := []wire.ImportEntry{{Key: "a"}, {Key: "a b"}, {Key: "b"}, {Key: "c,d"}, {Key: "x", State: wire.ImportBlocked}}
	for text, want := range map[string]string{
		"a": "a", " b ": "b", "a b": "a b", "b a": "b;a", "a,b": "a;b", "b, a b,": "b;a b", "c,d": "c,d", "a a": "a", ",": "",
		"c": "!", "a x": "!", "A": "!", "a, d": "!", "ready": "!", "\"a b\", 'b'": "a b;b", "\"c,d\"": "c,d", "\"a": "!", "\"": "!",
		"\"c,d\", a": "c,d;a", "a, 'c,d' ,b": "a;c,d;b", "\"a b\" b": "a b;b", "b \"c,d\"": "b;c,d", "'a', b": "a;b", "\"a b\"b": "!", "'a, b": "!",
	} {
		found, err := pick(entries, nil, text)
		keys := make([]string, len(found))
		for i, e := range found {
			keys[i] = e.Key
		}
		if got := strings.Join(keys, ";"); (err != nil) != (want == "!") || err == nil && got != want {
			t.Errorf("%q: got %q, %v, want %q", text, got, err, want)
		}
	}
}
