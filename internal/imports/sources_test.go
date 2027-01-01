package imports

import (
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// testdata returns a file as a program writes it, from the tests of its reader.
func testdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func encoded(text string) *string { return new(base64.StdEncoding.EncodeToString([]byte(text))) }

func (w *world) from(n wire.NewImport) wire.Import {
	w.t.Helper()
	i, err := w.NewImport(w.t.Context(), n)
	if err != nil {
		w.t.Fatal(err)
	}
	return i
}

func entryIn(t *testing.T, i wire.Import, key string) wire.ImportEntry {
	t.Helper()
	at := slices.IndexFunc(i.Entries, func(e wire.ImportEntry) bool { return e.Key == key })
	if at < 0 {
		t.Fatalf("there is no %q in %+v", key, i.Entries)
	}
	return i.Entries[at]
}

func TestPlacesOfThePrograms(t *testing.T) {
	home := t.TempDir()
	at := func(parts ...string) string { return filepath.Join(append([]string{home}, parts...)...) }
	env := map[string]string{"XDG_CONFIG_HOME": at("xdg"), "APPDATA": at("roaming"), "LOCALAPPDATA": at("local")}
	for _, test := range []struct {
		system, source string
		want           []string
	}{
		{"linux", wire.ImportFileZilla, []string{at("xdg", "filezilla", "sitemanager.xml"), at(".config", "filezilla", "sitemanager.xml"),
			at(".var", "app", "org.filezillaproject.Filezilla", "config", "filezilla", "sitemanager.xml"), at(".filezilla", "sitemanager.xml")}},
		{"darwin", wire.ImportFileZilla, []string{at("xdg", "filezilla", "sitemanager.xml"), at(".config", "filezilla", "sitemanager.xml"), at(".filezilla", "sitemanager.xml")}},
		{"windows", wire.ImportFileZilla, []string{at("roaming", "FileZilla", "sitemanager.xml")}},
		{"linux", wire.ImportCyberduck, []string{at(".duck", "Bookmarks")}},
		{"darwin", wire.ImportCyberduck, []string{at("Library", "Group Containers", "G69SCX94XU.duck", "Library", "Application Support", "duck", "Bookmarks"),
			at("Library", "Application Support", "Cyberduck", "Bookmarks")}},
		{"windows", wire.ImportCyberduck, []string{at("roaming", "Cyberduck", "Bookmarks"),
			at("local", "Packages", "iterate.37637C3DE32E5_gr99yradmgg3r", "LocalCache", "Roaming", "Cyberduck", "Bookmarks")}},
		{"linux", wire.ImportWinSCP, nil},
		{"windows", wire.ImportWinSCP, []string{at("roaming", "WinSCP.ini")}},
	} {
		c := computer{home: home, system: test.system, getenv: func(name string) string { return env[name] }}
		if got, err := c.places(test.source); err != nil || !slices.Equal(got, test.want) {
			t.Errorf("%s on %s:\ngot  %q, %v\nwant %q", test.source, test.system, got, err, test.want)
		}
	}
}

// What a person sees and gets from the sites of FileZilla, from its usual place to the store.
func TestImportFromFileZilla(t *testing.T) {
	w := newWorld(t)
	w.computer.system = "linux"
	path := w.write(".config/filezilla/sitemanager.xml", testdata(t, "filezilla/testdata/sitemanager.xml"))
	sources, err := w.ImportSources(t.Context())
	if want := (wire.ImportSource{Source: wire.ImportFileZilla, Path: path, Found: true}); err != nil || !slices.Contains(sources, want) {
		t.Fatalf("got %+v, %v", sources, err)
	}
	i := w.from(wire.NewImport{Source: wire.ImportFileZilla})
	shop, deploy, office, mirror := entryIn(t, i, "Clients/Müller & Söhne/Web shop"), entryIn(t, i, "Clients/Deploy"), entryIn(t, i, "Asks each time"), entryIn(t, i, "Mirror")
	wantState(t, "shop", shop, wire.ImportReady)
	if shop.Label != "Web shop" || !slices.Equal(shop.Groups, []string{"Clients", "Müller & Söhne"}) || shop.Root != "/" || shop.Start != "htdocs ü/www" || shop.Note != "Ask Ayşe first.\nSecond line" ||
		!shop.Options["pass"].Set || shop.Options["pass"].Value != "" || !shop.Suggested {
		t.Errorf("shop: %+v", shop)
	}
	// Its key is on the computer of somebody else. The server is still the same.
	wantState(t, "deploy", deploy, wire.ImportNeeds, "pass")
	wantNote(t, "deploy", deploy, "bad_key key_file")
	if deploy.Options["key_file"].Value != "" {
		t.Errorf("deploy has the key that is not there: %+v", deploy)
	}
	wantState(t, "office", office, wire.ImportNeeds, "pass")
	wantState(t, "mirror", mirror, wire.ImportReady)

	done, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: shop.Key}, {Key: deploy.Key, Secrets: map[string]string{"pass": "typed here"}}}})
	if err != nil || len(done.Connections) != 2 {
		t.Fatalf("got %+v, %v", done, err)
	}
	saved := w.stored()
	downloads := "/home/anna/shop"
	if names.HasDrives { // where this is no folder
		downloads = ""
	}
	c := saved[slices.IndexFunc(saved, func(c store.Connection) bool { return c.Label == "Web shop" })]
	if !w.hasPassword(c, "hunter2") || c.Start != "htdocs ü/www" || !slices.Equal(c.Groups, shop.Groups) || c.Note != shop.Note || c.DownloadTo != downloads {
		t.Errorf("saved %+v", c)
	}
	// The next time, everything is there.
	i = w.from(wire.NewImport{Source: wire.ImportFileZilla})
	wantState(t, "shop again", entryIn(t, i, shop.Key), wire.ImportKnown)
	wantState(t, "deploy again", entryIn(t, i, deploy.Key), wire.ImportKnown, "pass")
}

// Somebody deletes the last bookmark while filebridge looks for them.
func TestBookmarksThatGoAway(t *testing.T) {
	w := newWorld(t)
	w.computer.system = "linux"
	w.write(".duck/Bookmarks/a.duck", testdata(t, "cyberduck/testdata/sftp.duck"))
	looks := 0
	defer func(usual func(string) ([]os.DirEntry, error)) { readDir = usual }(readDir)
	readDir = func(folder string) ([]os.DirEntry, error) {
		if looks++; looks > 1 {
			return nil, nil
		}
		return os.ReadDir(folder)
	}
	if _, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportCyberduck}); wire.CodeOf(err) != wire.CodePathNotFound || !strings.Contains(err.Error(), "no bookmarks any more") {
		t.Errorf("got %v", err)
	}
}

// hasPassword reports whether a saved connection has a password, in the form of rclone.
func (w *world) hasPassword(c store.Connection, plain string) bool {
	same := map[string]string{"pass": w.hidden(plain)}
	return c.Options["pass"] != "" && c.Options["pass"] != plain && len(w.runtime.OtherSecrets("sftp", c.Options, same)) == 0
}

// A file from somebody else cannot choose a folder of this computer, and its server keys and its folders are not trusted.
func TestSitesFromSomebodyElse(t *testing.T) {
	w := newWorld(t)
	i := w.from(wire.NewImport{Data: encoded(testdata(t, "filezilla/testdata/sitemanager.xml"))})
	shop := entryIn(t, i, "Clients/Müller & Söhne/Web shop")
	if i.Source != wire.ImportFileZilla || i.Path != "" || shop.DownloadTo != "" || !strings.Contains(noteOf(shop, "/home/anna/shop"), "only a file at its usual place") {
		t.Errorf("got %+v", shop)
	}
}

// noteOf returns the note that has a text in it.
func noteOf(e wire.ImportEntry, text string) string {
	for _, n := range e.Notes {
		if strings.Contains(n.Message, text) {
			return n.Message
		}
	}
	return ""
}

func TestTooMuchTogether(t *testing.T) {
	w := newWorld(t)
	large := wire.ImportFile{Name: "a.duck", Data: base64.StdEncoding.EncodeToString([]byte(strings.Repeat(" ", maxFile)))}
	if _, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportCyberduck, Files: slices.Repeat([]wire.ImportFile{large}, 5)}); wire.CodeOf(err) != wire.CodeFileInvalid || !strings.Contains(err.Error(), "4.19 MB together") {
		t.Errorf("got %v", err)
	}
}

func TestMasterPasswordOfFileZilla(t *testing.T) {
	const lock = "uksjQjIp2GBf7ZHr3T5IcF/iujlui+17g+eRCeS+0AwBCA8WHSQrMjlAR05VXGNqcXh/ho2Um6KpsLe+xczT2g=="
	const locked = "25nXmGB8AYDm3HFv1cLiDg/qXHQRMAwcGS2HlFhrKV70YD3NS31vZwTAYrX+j9IJam7VDumL+fq0IWSZfwySS2Sxw2GqTuK7ReUwTpcaCrf9CeKZ0iYI"
	w := newWorld(t)
	w.computer.system = "linux"
	path := w.write(".config/filezilla/sitemanager.xml", `<FileZilla3><Servers><Server><Host>a.example</Host><Protocol>1</Protocol><User>me</User><Pass encoding="crypt" pubkey="`+lock+`">`+locked+
		`</Pass><Logontype>1</Logontype><Name>a</Name></Server></Servers></FileZilla3>`)
	if sources, err := w.ImportSources(t.Context()); err != nil || !slices.Contains(sources, wire.ImportSource{Source: wire.ImportFileZilla, Path: path, Found: true, Encrypted: true}) {
		t.Errorf("got %+v, %v", sources, err)
	}
	for password, message := range map[string]string{"": "are locked", "wrong": "is not the master password"} {
		_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportFileZilla, Password: password})
		if wantError(t, err, wire.CodePasswordRequired, wire.Details{Field: "password", Source: wire.ImportFileZilla}); !strings.Contains(err.Error(), message) {
			t.Errorf("%q: got %v", password, err)
		}
	}
	// A password that nobody can type is asked for, and not left out without a word.
	i := w.from(wire.NewImport{Data: encoded(strings.Replace(testdata(t, "filezilla/testdata/sitemanager.xml"), base64.StdEncoding.EncodeToString([]byte("hunter2")), base64.StdEncoding.EncodeToString([]byte("hun\nter2")), 1))})
	wantState(t, "a line break in the password", entryIn(t, i, "Clients/Müller & Söhne/Web shop"), wire.ImportNeeds, "pass")
	e := w.from(wire.NewImport{Source: wire.ImportFileZilla, Password: "open sesame"}).Entries[0]
	wantState(t, "with the master password", e, wire.ImportReady)
	i = w.from(wire.NewImport{Source: wire.ImportFileZilla, WithoutPassword: true})
	wantState(t, "without it", i.Entries[0], wire.ImportNeeds, "pass")
	if strings.Contains(w.log.String(), "hunter2") {
		t.Error("the password is in the log")
	}
}

func TestImportFromCyberduck(t *testing.T) {
	w := newWorld(t)
	w.computer.system = "darwin"
	const folder = "Library/Application Support/Cyberduck/Bookmarks/"
	key := newKey(t, "")
	w.write(".ssh/id_ed25519", key.private)
	w.write(folder+"b.duck", testdata(t, "cyberduck/testdata/sftp.duck"))
	w.write(folder+"a.duck", testdata(t, "cyberduck/testdata/old.duck"))
	w.write(folder+"broken.duck", "<plist><dict>TOPSECRET")
	w.write(folder+".hidden.duck", "x")
	w.write(folder+"notes.txt", "x")
	path := filepath.Join(w.computer.home, filepath.FromSlash(folder))
	if sources, err := w.ImportSources(t.Context()); err != nil || !slices.Contains(sources, wire.ImportSource{Source: wire.ImportCyberduck, Path: path, Found: true}) {
		t.Fatalf("got %+v, %v", sources, err)
	}
	i := w.from(wire.NewImport{Source: wire.ImportCyberduck})
	if len(i.Entries) != 2 || i.Path != path || len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "broken.duck") {
		t.Fatalf("got %+v", i)
	}
	sftp, ftp := entryIn(t, i, "Müller & Söhne"), entryIn(t, i, "From 2008")
	wantState(t, "with a key", sftp, wire.ImportReady)
	if want := "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(w.computer.home, "Downloads", "shop")), "/"); sftp.DownloadTo != want || sftp.Start != "srv/www" || sftp.Root != "/" ||
		sftp.Options["key_file"].Value != "~/.ssh/id_ed25519" || !slices.Equal(sftp.Groups, []string{"Clients", "Clients/2024"}) {
		t.Errorf("got %+v", sftp)
	}
	wantState(t, "without a password", ftp, wire.ImportNeeds, "pass")

	// Somebody adds a bookmark, or changes one, while the user looks at the others.
	for name, change := range map[string]func(){
		"another bookmark": func() { w.write(folder+"new.duck", testdata(t, "cyberduck/testdata/old.duck")) },
		"a changed one":    func() { w.write(folder+"new.duck", testdata(t, "cyberduck/testdata/sftp.duck")) },
	} {
		i := w.from(wire.NewImport{Source: wire.ImportCyberduck})
		change()
		_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "Müller & Söhne"}}})
		if wire.CodeOf(err) != wire.CodeChanged || len(w.stored()) > 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	i = w.from(wire.NewImport{Source: wire.ImportCyberduck})
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "Müller & Söhne"}}}); err != nil {
		t.Fatal(err)
	}
	if all := w.stored(); len(all) != 1 || all[0].DownloadTo != sftp.DownloadTo {
		t.Errorf("saved %+v", all)
	}
}

// On a Mac, a look into the folder of another program brings up a question of the system. It must not come before somebody asks for the
// bookmarks.
func TestNobodyLooksIntoTheFolderOfAnotherProgramTooEarly(t *testing.T) {
	w := newWorld(t)
	w.computer.system = "darwin"
	const program = "Library/Group Containers/G69SCX94XU.duck"
	folder := filepath.Join(w.computer.home, filepath.FromSlash(program+"/Library/Application Support/duck/Bookmarks"))
	var looked []string
	t.Cleanup(func(usual func(string) ([]os.DirEntry, error)) func() { return func() { readDir = usual } }(readDir))
	readDir = func(path string) ([]os.DirEntry, error) {
		looked = append(looked, path)
		return os.ReadDir(path)
	}
	isThere := func() bool {
		t.Helper()
		sources, err := w.ImportSources(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(sources, wire.ImportSource{Source: wire.ImportCyberduck, Path: folder, Found: true})
	}
	if isThere() {
		t.Error("it is there without the folder of the program")
	}
	w.write(program+"/Library/Application Support/duck/Bookmarks/a.duck", testdata(t, "cyberduck/testdata/old.duck"))
	if !isThere() || slices.Contains(looked, folder) {
		t.Errorf("it is not there, or somebody has looked into it: %q", looked)
	}
	if i := w.from(wire.NewImport{Source: wire.ImportCyberduck}); len(i.Entries) != 1 || !slices.Contains(looked, folder) {
		t.Errorf("got %+v after a look into %q", i, looked)
	}
}

// Somebody has told the other program not to change anything there. filebridge has no such setting, so he has to say that he wants it.
func TestBookmarkThatIsOnlyRead(t *testing.T) {
	w := newWorld(t)
	key := w.write(".ssh/id", newKey(t, "").private)
	for _, isRead := range []bool{false, true} {
		text := "<plist><dict><key>Protocol</key><string>sftp</string><key>Hostname</key><string>a.example</string><key>Username</key><string>me</string><key>Private Key File</key><string>" + key + "</string>"
		if isRead {
			text += "<key>Readonly</key><true/>"
		}
		e := entryIn(t, w.from(wire.NewImport{Data: encoded(text + "</dict></plist>")}), "a.example")
		wantState(t, "a bookmark", e, wire.ImportReady)
		if e.Suggested == isRead {
			t.Errorf("the other program only reads there: %t, and it comes without a word of the user: %t", isRead, e.Suggested)
		}
	}
}

// Several bookmarks at once, as somebody chooses them on a page.
func TestSeveralFiles(t *testing.T) {
	w := newWorld(t)
	duck := func(name string) wire.ImportFile {
		return wire.ImportFile{Name: name, Data: *encoded(testdata(t, "cyberduck/testdata/"+name))}
	}
	i := w.from(wire.NewImport{Files: []wire.ImportFile{duck("sftp.duck"), {Name: "x.duck", Data: *encoded("<plist><dict><key>Protocol</key></dict></plist>")}, duck("old.duck")}})
	if i.Source != wire.ImportCyberduck || len(i.Entries) != 2 || len(i.Warnings) != 1 || !strings.Contains(i.Warnings[0], "x.duck") {
		t.Errorf("got %+v", i)
	}
	for name, test := range map[string]struct {
		n    wire.NewImport
		code wire.Code
	}{
		"nothing at all":         {wire.NewImport{}, wire.CodeBadRequest},
		"an unknown source":      {wire.NewImport{Source: "x"}, wire.CodeBadRequest},
		"both":                   {wire.NewImport{Data: new(""), Files: []wire.ImportFile{duck("old.duck")}}, wire.CodeBadRequest},
		"no base64":              {wire.NewImport{Files: []wire.ImportFile{{Data: "!"}}}, wire.CodeBadRequest},
		"several of another one": {wire.NewImport{Source: wire.ImportSSH, Files: []wire.ImportFile{duck("old.duck"), duck("old.duck")}}, wire.CodeBadRequest},
		"one is something else":  {wire.NewImport{Files: []wire.ImportFile{duck("old.duck"), {Name: "a", Data: *encoded("[a]\ntype = sftp")}}}, wire.CodeFileInvalid},
		"no usual place":         {wire.NewImport{Source: wire.ImportFilebridge}, wire.CodeBadRequest},
		"no usual place here":    {wire.NewImport{Source: wire.ImportWinSCP}, wire.CodePathNotFound},
		"no such file":           {wire.NewImport{Source: wire.ImportCyberduck}, wire.CodePathNotFound},
		"broken and alone":       {wire.NewImport{Source: wire.ImportCyberduck, Files: []wire.ImportFile{{Name: "a", Data: *encoded("TOPSECRET")}}}, wire.CodeFileInvalid},
		"too large":              {wire.NewImport{Data: encoded(strings.Repeat("x", maxFile+1))}, wire.CodeFileInvalid},
		"too large together":     {wire.NewImport{Files: slices.Repeat([]wire.ImportFile{{Data: *encoded(strings.Repeat("x", maxFile))}}, 5)}, wire.CodeFileInvalid},
	} {
		w.computer.system = "linux"
		if _, err := w.NewImport(t.Context(), test.n); wire.CodeOf(err) != test.code || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: got %v, want %s", name, err, test.code)
		}
	}
}

func TestFromWhichProgram(t *testing.T) {
	for text, want := range map[string]string{
		testdata(t, "filezilla/testdata/sitemanager.xml"):                     wire.ImportFileZilla,
		testdata(t, "filezilla/testdata/old.xml"):                             wire.ImportFileZilla,
		testdata(t, "cyberduck/testdata/sftp.duck"):                           wire.ImportCyberduck,
		testdata(t, "winscp/testdata/WinSCP.ini"):                             wire.ImportWinSCP,
		testdata(t, "rcloneconf/testdata/rclone.conf"):                        wire.ImportRclone,
		"# a comment\n[nas]\ntype = sftp\nhost = nas\n":                       wire.ImportRclone,
		"# Encrypted rclone configuration File\n\nRCLONE_ENCRYPT_V0:\nAAAA\n": wire.ImportRclone,
		"RCLONE_ENCRYPT_V9:\nAAAA\n":                                          wire.ImportRclone,
		"# mine\nHost nas\n  HostName nas.example\n":                          wire.ImportSSH,
		"host=nas\n": wire.ImportSSH,
		"{\n  \"filebridge\": \"connections\",\n  \"version\": 1\n}\n": wire.ImportFilebridge,
		"":                                  "",
		"TOPSECRET":                         "",
		"[Unit]\nDescription=x\n":           "",
		"<html><FileZilla></html>":          "",
		"{\"connections\": []}":             "",
		"\x00\x01\x02":                      "",
		"nas.example ssh-ed25519 AAAAC3Nz.": "",
	} {
		got, err := sourceOf([]file{{data: []byte(text)}})
		if got != want || (err == nil) != (want != "") || err != nil && (wire.CodeOf(err) != wire.CodeFileInvalid || strings.Contains(err.Error(), "SECRET")) {
			t.Errorf("%.60q: got %q, %v, want %q", text, got, err, want)
		}
	}
}

func TestImportFromWinSCP(t *testing.T) {
	w := newWorld(t)
	key := newKey(t, "")
	path := w.write("keys/id", key.private)
	putty := w.write("keys/id.ppk", "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none\n")
	site := func(name string, lines ...string) string {
		return "[Sessions\\" + name + "]\nHostName=" + strings.ToLower(name) + ".example\nUserName=me\n" + strings.Join(lines, "\n") + "\n\n"
	}
	escape := func(path string) string { return strings.ReplaceAll(strings.ReplaceAll(path, "%", "%25"), `\`, "%5C") }
	i := w.from(wire.NewImport{Data: encoded(testdata(t, "winscp/testdata/WinSCP.ini") +
		site("Usual", "PublicKeyFile="+escape(path)) + site("Putty", "PublicKeyFile="+escape(putty)) + site("Both", "PublicKeyFile="+escape(putty), "PasswordPlain=typed") +
		site("Inner", "PasswordPlain=typed", "Tunnel=1", "TunnelHostName=gate.example", "TunnelUserName=anna", "TunnelPasswordPlain=over") + site("Plain", "FSProtocol=6", "PasswordPlain=typed"))})
	wantState(t, "published", entryIn(t, i, "username@server.feralhosting.com"), wire.ImportReady)
	wantState(t, "a usual key", entryIn(t, i, "Usual"), wire.ImportReady)
	wantState(t, "a key of PuTTY", entryIn(t, i, "Putty"), wire.ImportNeeds, "pass")
	if text := noteOf(entryIn(t, i, "Putty"), "in the form of PuTTY"); !strings.Contains(text, connection.FromPuTTY(runtime.GOOS)) {
		t.Errorf("nothing says what helps: %q", text)
	}
	wantState(t, "a key of PuTTY and a password", entryIn(t, i, "Both"), wire.ImportReady)
	plain := entryIn(t, i, "Plain")
	wantState(t, "without encryption", plain, wire.ImportBlocked)
	wantNote(t, "without encryption", plain, "not_encrypted url")
	// The password never goes out without encryption, also if WinSCP did that.
	shop := entryIn(t, i, "Clients/Müller & Söhne/Web shop")
	if shop.Options["explicit_tls"].Value != "true" || !slices.Equal(shop.Groups, []string{"Clients", "Müller & Söhne"}) {
		t.Errorf("got %+v", shop)
	}

	inner := entryIn(t, i, "Inner")
	if !slices.Equal(inner.LeadsTo, []string{"Inner (tunnel)"}) || inner.State != wire.ImportReady || entryIn(t, i, "Inner (tunnel)").Type != onlyAWay {
		t.Errorf("behind a tunnel: %+v", inner)
	}
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "Inner"}}}); err != nil {
		t.Fatal(err)
	}
	all := w.stored()
	if len(all) != 2 {
		t.Fatalf("saved %+v", all)
	}
	at := slices.IndexFunc(all, func(c store.Connection) bool { return c.Type == onlyAWay })
	if way, c := all[at], all[1-at]; c.Options["jump"] != way.ID || !w.hasPassword(way, "over") || !w.hasPassword(c, "typed") {
		t.Errorf("saved %+v", all)
	}
}

// Many clouds have users with a mail address, which is in the path of their files. Behind a port, an @ in a path looks like the end of a
// password.
func TestCloudOfAUserWithAMailAddress(t *testing.T) {
	w := newWorld(t)
	e := w.from(wire.NewImport{Data: encoded("<plist><dict><key>Protocol</key><string>nextcloud</string><key>Hostname</key><string>cloud.example</string><key>Port</key><string>8443</string>" +
		"<key>Username</key><string>anna@example.com</string></dict></plist>")}).Entries[0]
	wantState(t, "the cloud", e, wire.ImportNeeds, "pass")
	if got := e.Options["url"].Value; got != "https://cloud.example:8443/remote.php/dav/files/anna%40example.com" {
		t.Errorf("got %q", got)
	}
}

// Nobody asks for something that is no option, and only SSH has an agent.
func TestWhatIsMissing(t *testing.T) {
	w := newWorld(t)
	i := w.from(wire.NewImport{Data: encoded(`{"filebridge": "connections", "version": 1, "connections": [
		{"key": "a", "label": "a", "type": "ftp", "options": {"host": "a.example", "user": "me", "explicit_tls": "true"}, "asks": ["pass", "your credit card"]}]}`)})
	e := i.Entries[0]
	wantState(t, "a", e, wire.ImportNeeds, "pass")
	_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "a", UseAgent: true}}})
	wantError(t, err, wire.CodeOptionInvalid, wire.Details{Entry: "a", Field: "use_agent"})
	if !strings.Contains(err.Error(), "only a server with SSH") {
		t.Errorf("got %v", err)
	}
}

// The names of groups that are there already stay as they are, also between the new connections.
func TestGroupsOfAnImport(t *testing.T) {
	w := newWorld(t)
	if err := w.store.Add(store.Connection{ID: "c_a", Label: "old", Type: "sftp", Options: map[string]string{"host": "old.example"}, Details: store.Details{Groups: []string{"Clients"}}}); err != nil {
		t.Fatal(err)
	}
	names := []string{"CLIENTS", "clients ", "", "a\nb", strings.Repeat("ü", 60), "1", "2", "3", "4", "5", "6", "7", "8", "9"}
	first, second := one("sftp", nas, map[string]string{"pass": w.hidden("x")}), one("sftp", nas, map[string]string{"pass": w.hidden("x"), "host": "b.example"})
	first.Folder, second.Folder, second.Key, second.Name = names, []string{"AB"}, "two", "two"
	i, _, err := w.choose(wire.ImportRclone, []found.Connection{first, second}, wire.ChosenEntry{Key: "one"}, wire.ChosenEntry{Key: "two"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Clients", "ab", strings.Repeat("ü", 50), "1", "2", "3", "4", "5", "6", "7"}
	if e := i.Entries[0]; noteOf(e, "2 of them are left out") == "" {
		t.Errorf("nothing says that there are more: %+v", e.Notes)
	}
	groups := map[string][]string{}
	for _, c := range w.stored() {
		groups[c.Label] = c.Groups
	}
	if !maps.EqualFunc(groups, map[string][]string{"old": {"Clients"}, "one": want, "two": {"ab"}}, func(a, b []string) bool { return reflect.DeepEqual(a, b) }) {
		t.Errorf("got %q", groups)
	}
}

// The redactor of the engine never forgets, so it learns only the passwords that are taken over. That of the preview knows all of them.
func TestTheEngineLearnsOnlyPasswordsOfSitesThatAreTaken(t *testing.T) {
	w := newWorld(t)
	site := func(name, password, comment string) string {
		return `<Server><Host>` + name + `.example</Host><Protocol>1</Protocol><User>me</User><Pass encoding="base64">` + *encoded(password) + `</Pass><Logontype>1</Logontype><Name>` + name + `</Name><CustomEncoding>` +
			comment + `</CustomEncoding><EncodingType>Custom</EncodingType></Server>`
	}
	// Also not a half of it, where a long text ends.
	for before := range 120 {
		i := w.from(wire.NewImport{Data: encoded(`<FileZilla3><Servers>` + site("a", "first-password", "x") + site("b", "second-password", strings.Repeat("x", before*10)+"first-password"+strings.Repeat("y", 2000)) +
			`</Servers></FileZilla3>`)})
		if text := noteOf(i.Entries[1], "The letters"); text == "" || strings.Contains(text, "first") {
			t.Fatalf("a text about one site has the password of another one: %q", text)
		}
	}
	i := w.from(wire.NewImport{Data: encoded(`<FileZilla3><Servers>` + site("a", "first-password", "x") + site("b", "second-password", "first-password") + `</Servers></FileZilla3>`)})
	if got := w.Redactor.String("first-password second-password"); got != "first-password second-password" {
		t.Errorf("before the choice, the engine knows a password: %q", got)
	}
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "a"}}}); err != nil {
		t.Fatal(err)
	}
	if got := w.Redactor.String("first-password second-password"); got != "[redacted] second-password" {
		t.Errorf("after the choice, the engine knows %q", got)
	}
}
