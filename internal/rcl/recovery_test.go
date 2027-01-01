package rcl

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	system "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
)

const sheetPassword = "K7QM2-an-example-of-one"

func vaultOn(on, path string, options map[string]string) store.Connection {
	return store.Connection{ID: "c_vault", Label: "Vault", Type: "crypt", Options: options, BuildsOn: []wire.Reference{{Connection: on, Path: path}},
		CreatedAt: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC), Settled: true}
}

// The sheet is all that somebody has after years. So every change of it is one that somebody has looked at.
func TestRecoverySheet(t *testing.T) {
	r, s := testRuntime(t, nil)
	if err := errors.Join(
		s.Add(store.Connection{ID: "c_gate", Label: "Gate", Type: "ssh", Options: map[string]string{"host": "gate.example"}}),
		s.Add(store.Connection{ID: "c_nas", Label: "NAS", Type: "sftp", Root: "/srv/files/", Options: map[string]string{
			"host": "nas.example", "user": "me", "pass": obscure.MustObscure("that of the server"), "jump": "c_gate", "key_pem": "secret too", "subsystem": " spaces ", "shell_type": "unix"}}),
		s.Add(store.Connection{ID: "c_docs", Label: "docs", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_nas", Path: "docs"}}}),
	); err != nil {
		t.Fatal(err)
	}
	options := map[string]string{"password": obscure.MustObscure(sheetPassword), "password2": obscure.MustObscure("a second one"), "filename_encryption": "off", "suffix": ".enc"}
	got, err := r.Recovery(vaultOn("c_docs", "a b/vault", options))
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != sheetPassword || got.Password2 != "a second one" {
		t.Errorf("got %q and %q", got.Password, got.Password2)
	}
	untried := vaultOn("c_docs", "a b/vault", options)
	untried.Settled = false
	if other, err := r.Recovery(untried); err != nil || !strings.Contains(other.Sheet, "\n# NOT TRIED YET: ") || strings.Contains(got.Sheet, "NOT TRIED") {
		t.Errorf("a password that nothing has tried: %v\n%s", err, other.Sheet)
	}
	const file = "testdata/recovery-sheet.txt"
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got.Sheet = strings.NewReplacer(options["password"], "HIDDEN-1", options["password2"], "HIDDEN-2").Replace(got.Sheet) // others each time
	if got.Sheet != string(want) {
		t.Errorf("the sheet is not the one in %s:\n%s", file, got.Sheet)
	}
}

// rclone's own cipher reads with the lines of a sheet what was written with the options of the connection.
func TestRcloneReadsTheSheet(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	if err := s.Add(store.Connection{ID: "c_disk", Label: "disk", Type: "local", Root: root}); err != nil {
		t.Fatal(err)
	}
	read := rcloneReads(t)
	for name, options := range map[string]map[string]string{
		"only a password": {"password": obscure.MustObscure(sheetPassword)},
		"all settings": {"password": obscure.MustObscure("ğ ü # ; ` %(password)s # "), "password2": obscure.MustObscure(" 2 "), "filename_encryption": "obfuscate",
			"directory_name_encryption": "false", "filename_encoding": "base64", "suffix": "none"},
	} {
		c := vaultOn("c_disk", "x/"+name, options)
		got, err := r.Recovery(c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		file, err := read([]byte(got.Sheet))
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, got.Sheet)
		}
		values := configmap.Simple{}
		for _, key := range file.GetKeyList("vault") {
			values[key], _ = file.GetValue("vault", key)
		}
		if want := "server:" + filepath.ToSlash(root) + "/x/" + name; values["remote"] != want {
			t.Errorf("%s: it leads to %q, want %q", name, values["remote"], want)
		}
		theirs, ours := rclonesCipher(t, values), rclonesCipher(t, options)
		if !strings.Contains(got.Sheet, "\n# Password:         "+got.Password+"\n") || got.Password2 != "" && !strings.Contains(got.Sheet, "\n# Second password:  "+got.Password2+"\n") {
			t.Errorf("%s: the passwords are not as they were typed:\n%s", name, got.Sheet)
		}
		if written := ours.EncryptFileName("folder/file.txt"); theirs.EncryptFileName("folder/file.txt") != written {
			t.Errorf("%s: another name than %q", name, written)
		}
		if kind, _ := file.GetValue("server", "type"); kind != "local" {
			t.Errorf("%s: the server is %q", name, kind)
		}
	}
}

// Names of two kinds can have signs in them that rclone finds only with its own encoding of the server. With all others, or if the way to the
// folder has such signs itself, it needs that of the engine.
func TestSheetForNamesWithSigns(t *testing.T) {
	r, s := testRuntime(t, nil)
	if err := s.Add(store.Connection{ID: "c_disk", Label: "disk", Type: "local", Root: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		option, value, folder string
		isOurs                bool
	}{
		{"filename_encryption", "standard", "vault", true}, {"filename_encoding", "base64", "vault", true}, {"filename_encoding", "base32768", "vault", false},
		{"filename_encryption", "obfuscate", "vault", false}, {"filename_encoding", "base32768", "‛␀/vault", true},
	} {
		got, err := r.Recovery(vaultOn("c_disk", test.folder, map[string]string{"password": obscure.MustObscure(sheetPassword), test.option: test.value}))
		if err != nil || strings.Contains(got.Sheet, "\nencoding = ") != (test.isOurs && system.GOOS != "windows") { // where the engine writes names as rclone does
			t.Errorf("%+v: %v\n%s", test, err, got.Sheet)
		}
	}
}

// rclonesCipher is that of rclone for the options of a connection.
func rclonesCipher(t *testing.T, options map[string]string) *crypt.Cipher {
	t.Helper()
	all := configmap.Simple{}
	for _, o := range mustFind(t, "crypt").Options {
		all[o.Name] = cmp.Or(options[o.Name], byDefault(&o))
	}
	cipher, err := crypt.NewCipher(all)
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func mustFind(t *testing.T, provider string) *fs.RegInfo {
	t.Helper()
	ri, err := fs.Find(provider)
	if err != nil {
		t.Fatal(err)
	}
	return ri
}

// What rclone cannot write down would be a sheet that leads to another folder.
func TestSheetThatWouldNotWork(t *testing.T) {
	r, s := testRuntime(t, nil)
	if err := s.Add(store.Connection{ID: "c_nas", Label: "NAS", Type: "sftp", Options: map[string]string{"host": "nas.example"}}); err != nil {
		t.Fatal(err)
	}
	s.lensOn("c_all", "combine", wire.Reference{Connection: "c_nas", Name: "a"})
	password := map[string]string{"password": obscure.MustObscure(sheetPassword)}
	for _, path := range []string{"ends with a space ", "%(type)s", "two\nlines", "a\rb "} {
		_, err := r.Recovery(vaultOn("c_nas", path, password))
		if e := wantCode(t, err, wire.CodeBadRequest); !strings.Contains(e.Message, "Rename it first") {
			t.Errorf("%q: %v", path, e)
		}
	}
	for _, path := range []string{" begins with one", "`quoted`", "a: b = c # d ; e", `"""x"""`, "[brackets]", "%(half", "ş/ğ"} {
		if _, err := r.Recovery(vaultOn("c_nas", path, password)); err != nil {
			t.Errorf("%q: %v", path, err)
		}
	}
	_, err := r.Recovery(vaultOn("c_all", "", password))
	wantCode(t, err, wire.CodeBadRequest)
	_, err = r.Recovery(vaultOn("c_nas", "a", nil))
	wantCode(t, err, wire.CodeOptionInvalid)
	_, err = r.Recovery(vaultOn("c_nas", "a", map[string]string{"password": "not hidden"}))
	if e := wantCode(t, err, wire.CodeInternal); strings.Contains(e.Error(), "not hidden") {
		t.Errorf("got %v", e)
	}
}

// rclone knows nothing of the root of a connection, so the sheet has the whole path, written as rclone does it.
func TestSheetWithARoot(t *testing.T) {
	r, s := testRuntime(t, nil)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for i, test := range []struct{ typ, root, path, want string }{
		{"sftp", "", "a", "a"}, {"sftp", "/", "a", "/a"}, {"sftp", "/srv", "", "/srv"}, {"sftp", "srv/x/", "a/b", "srv/x/a/b"},
		{"sftp", "/srv/‛x／y", "‛‛z", "/srv/‛‛x‛／y/‛‛z"}, // the root is as the user has typed it, and the path as a list has shown it
		{"ftp", "/srv/‛x", "a", "/srv/‛x/a"},
		{"smb", "share/x", "a", "share/x/a"}, {"local", "x", "a", filepath.ToSlash(home) + "/x/a"},
	} {
		id := fmt.Sprint("c_", i)
		if err := s.Add(store.Connection{ID: id, Label: id, Type: test.typ, Root: test.root}); err != nil {
			t.Fatal(err)
		}
		got, err := r.Recovery(vaultOn(id, test.path, map[string]string{"password": obscure.MustObscure(sheetPassword)}))
		if err != nil || !strings.Contains(got.Sheet, "\nremote = server:"+test.want+"\n") {
			t.Errorf("%+v: %v\n%s", test, err, got.Sheet)
		}
	}
}

// The lines for rclone do not say where the files of these are, so the words have to. Without them, nobody finds the server after years, or the
// other password that the files need.
func TestSheetOverSeveralFolders(t *testing.T) {
	r, s := testRuntime(t, nil)
	for id, host := range map[string]string{"c_nas": "nas.example", "c_box": "box.example"} {
		if err := s.Add(store.Connection{ID: id, Label: id, Type: "sftp", Root: "/srv", Options: map[string]string{"host": host}}); err != nil {
			t.Fatal(err)
		}
	}
	vault := func(id string, on wire.Reference) {
		if err := s.Add(store.Connection{ID: id, Label: id, Type: "crypt", Options: map[string]string{"password": obscure.MustObscure("another one")}, BuildsOn: []wire.Reference{on}}); err != nil {
			t.Fatal(err)
		}
	}
	full, err := filepath.Abs("/home/x") // on Windows, it is on the current drive
	if err != nil {
		t.Fatal(err)
	}
	home := inBuiltIn(full)
	s.lensOn("c_docs", "alias", on("c_nas", "docs"))
	s.lensOn("c_union", "union", on("c_docs", "a"), on("c_box", ""), on(wire.LocalID, home))
	s.lensOn("c_chunks", "chunker", on("c_union", "parts"))
	s.lensOn("c_sides", "combine", wire.Reference{Connection: "c_nas", Path: "a", Name: "one"}, wire.Reference{Connection: "c_box", Path: "b", Name: "two"})
	s.lensOn("c_part", "union", on("c_sides", "two/x"), on("c_nas", ""))
	s.lensOn("c_parts", "union", on("c_sides", ""), on("c_nas", ""))
	s.lensOn("c_inner", "union", on("c_union", "in"), on("c_nas", ""))
	vault("c_outer", on("c_nas", "outer"))
	vault("c_deep", on("c_outer", "deep"))
	s.lensOn("c_sealed", "chunker", on("c_deep", "parts"))
	s.lensOn("c_both", "compress", on("c_sealed", ""))
	s.lensOn("c_twice", "union", on("c_outer", "a"), on("c_box", ""), on("c_outer", "b"))
	var (
		nas, box = "of “c_nas” (sftp, nas.example)", "of “c_box” (sftp, box.example)"
		union    = "“c_union” (union, built on “/srv/docs/a” " + nas + " and “/srv” " + box + " and “" + ourNames.OnThisComputer(home) + "” of the disk of the computer on which this sheet was made)"
		outer    = "“c_outer” (crypt, built on “/srv/outer” " + nas + ")"
		sealed   = "“c_sealed” (chunker, built on “parts” of “c_deep” (crypt, built on “deep” of " + outer + "))"
	)
	for id, test := range map[string]struct {
		server string
		sheets []string // of which other folders it needs
	}{
		"c_union":  {server: union},
		"c_chunks": {server: "“c_chunks” (chunker, built on “parts” of " + union + ")"},
		"c_part":   {server: "“c_part” (union, built on “/srv/b/x” " + box + " and “/srv” " + nas + ")"},
		"c_parts":  {server: "“c_parts” (union, built on everything of “c_sides” (combine, built on “/srv/a” " + nas + " as “one” and “/srv/b” " + box + " as “two”) and “/srv” " + nas + ")"},
		"c_inner":  {server: "“c_inner” (union, built on “in” of " + union + " and “/srv” " + nas + ")"},
		"c_sealed": {server: sealed, sheets: []string{"c_deep", "c_outer"}},
		"c_both":   {server: "“c_both” (compress, built on everything of " + sealed + ")", sheets: []string{"c_deep", "c_outer"}},
		"c_twice":  {server: "“c_twice” (union, built on “a” of " + outer + " and “/srv” " + box + " and “b” of " + outer + ")", sheets: []string{"c_outer"}},
	} {
		got, err := r.Recovery(vaultOn(id, "vault", map[string]string{"password": obscure.MustObscure(sheetPassword)}))
		if err != nil || !strings.Contains(got.Sheet, "\n# Server:           "+test.server+"\n") || !strings.Contains(got.Sheet, "\n# Before that, add what “server” is built on") {
			t.Errorf("%s: %v\n%s", id, err, got.Sheet)
		}
		var sheets []string
		for line := range strings.Lines(got.Sheet) {
			if label, isIt := strings.CutSuffix(line, "” is another encrypted folder, so its recovery sheet is needed too. Add its lines to these, with other names.\n"); isIt {
				sheets = append(sheets, strings.TrimPrefix(label, "# “"))
			}
		}
		if !slices.Equal(sheets, test.sheets) {
			t.Errorf("%s: it asks for the sheets of %q, want %q:\n%s", id, sheets, test.sheets, got.Sheet)
		}
	}
}

// The program itself takes the sheet of a folder of ours as its configuration, and two of them for a folder in another one.
func TestRecoveryWithoutFilebridge(t *testing.T) {
	if testing.Short() {
		t.Skip("it builds rclone")
	}
	source, scratch := sourceOfRclone(t), t.TempDir()
	program := filepath.Join(scratch, "rclone") + map[bool]string{true: ".exe"}[system.GOOS == "windows"]
	build := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", program, ".")
	build.Dir, build.Env = source, append(os.Environ(), "GOFLAGS=", "SSL_CERT_FILE=") // it can have to fetch something, and TestMain has set the second one
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("cannot build rclone: %v\n%s", err, out)
	}
	r, s := testRuntime(t, nil)
	folder := filepath.Join(scratch, "a ‛folder／x", "vault") // rclone alone would write this name in another way
	outer := vaultOn(wire.LocalID, PathFromDisk(inBuiltIn(folder)), map[string]string{"password": obscure.MustObscure(sheetPassword), "password2": obscure.MustObscure("ğ")})
	inner := vaultOn(outer.ID, "in/side", map[string]string{"password": obscure.MustObscure("another one")})
	inner.ID, inner.Label = "c_inner", "Inner"
	if err := errors.Join(s.Add(outer), s.Add(inner)); err != nil {
		t.Fatal(err)
	}
	write := func(id, path, content string) {
		t.Helper()
		p, err := r.Lenses().Below(t.Context(), wire.Location{Connection: id, Path: path}, wire.File)
		if err != nil {
			t.Fatal(err)
		}
		seal, err := p.NewSeal(nil)
		if err != nil {
			t.Fatal(err)
		}
		file := PathToDisk(ourNames.OnThisComputer(p.Path))
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), writeAll(file, seal(strings.NewReader(content)))); err != nil {
			t.Fatal(err)
		}
	}
	write("c_vault", "ş/letter.txt", "Dear")
	write("c_inner", "a.txt", "deeper")

	sheet := filepath.Join(scratch, "sheet.txt")
	reads := func(text, place, want string) {
		t.Helper()
		if err := os.WriteFile(sheet, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(program, "--config", sheet, "cat", place).CombinedOutput(); err != nil || string(out) != want {
			t.Errorf("rclone says %q, %v, with\n%s", out, err, text)
		}
	}
	first, err := r.Recovery(outer)
	second, secondErr := r.Recovery(inner)
	if err != nil || secondErr != nil {
		t.Fatal(err, secondErr)
	}
	reads(first.Sheet, "vault:ş/letter.txt", "Dear")
	if !strings.Contains(second.Sheet, "The folder is in another encrypted one, “Vault”") || strings.Contains(second.Sheet, sheetPassword) {
		t.Errorf("got\n%s", second.Sheet)
	}
	// As the second one says.
	reads(second.Sheet+strings.NewReplacer("[vault]", "[server]", "[server]", "[outside]", "= server:", "= outside:").Replace(first.Sheet), "vault:a.txt", "deeper")
}

func writeAll(file string, from io.Reader) error {
	content, err := io.ReadAll(from)
	if err != nil {
		return err
	}
	return os.WriteFile(file, content, 0o600)
}

// In a damaged store, two connections can be built on each other. Whoever needs a password most of all gets it then too.
func TestRecoveryOnACircle(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.lensOn("c_one", "union", wire.Reference{Connection: "c_two", Path: "a"}, wire.Reference{Connection: "c_two", Path: "b"})
	s.lensOn("c_two", "union", wire.Reference{Connection: "c_one", Path: "c"})
	c, err := s.Connection(s.addVault("c_vault", "right", wire.Reference{Connection: "c_one", Path: "v"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.Recovery(c); err != nil || got.Password != "right" || !strings.Contains(got.Sheet, "built on") {
		t.Errorf("got %+v, %v", got, err)
	}
}
