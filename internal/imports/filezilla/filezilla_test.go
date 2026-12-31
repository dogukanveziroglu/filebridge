package filezilla

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found/foundtest"
)

func read(t *testing.T, data string) []found.Connection {
	t.Helper()
	all, warnings, err := Read([]byte(data), "", false)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("%v, warnings %q", err, warnings)
	}
	return all
}

func testFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// server is a file with one site.
func server(elements string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><FileZilla3 version="3.68.1" platform="windows"><Servers><Server>` + elements + `</Server></Servers></FileZilla3>`
}

func messages(c found.Connection) string {
	var all []string
	for _, n := range slices.Concat(c.Notes, c.Lacks) {
		all = append(all, n.Message)
	}
	return strings.Join(all, "\n")
}

// Both files are as version 3.69.6 on Linux has saved them, once without a master password and once with one.
func TestReadAsFileZillaWritesIt(t *testing.T) {
	all := read(t, testFile(t, "sitemanager.xml"))
	locked, warnings, err := Read([]byte(testFile(t, "locked.xml")), "open sesame", false)
	if err != nil || len(warnings) > 0 || !reflect.DeepEqual(locked, all) {
		t.Errorf("with a master password:\ngot  %+v, %q, %v\nwant %+v", locked, warnings, err, all)
	}
	if len(all) != 4 {
		t.Fatalf("got %d sites: %+v", len(all), all)
	}
	office, deploy, shop, mirror := all[0], all[1], all[2], all[3]
	want := found.Connection{
		Key: "Clients/Müller & Söhne/Web shop", Name: "Web shop", Folder: []string{"Clients", "Müller & Söhne"}, Type: "ftp",
		Root: "/", Start: "htdocs ü/www", DownloadTo: "/home/anna/shop", Note: "Ask Ayşe first.\nSecond line",
		Options: map[string]string{"host": "ftp.example.com", "user": "anna", "explicit_tls": "true"}, Typed: map[string]string{"pass": "hunter2"},
	}
	notes := messages(shop)
	if shop.Notes = nil; !reflect.DeepEqual(shop, want) {
		t.Errorf("got  %+v\nwant %+v", shop, want)
	}
	for _, text := range []string{"does not insist on encryption", "Active mode", "ISO-8859-9", "-60 minutes", "limit of 2 connections", "bookmarks of folders are left out (1)"} {
		if !strings.Contains(notes, text) {
			t.Errorf("nothing about %q in:\n%s", text, notes)
		}
	}
	if want := map[string]string{"host": "sftp.example.com", "port": "2222", "user": "deploy", "key_file": "/home/anna/.ssh/deploy.ppk"}; !reflect.DeepEqual(deploy.Options, want) ||
		deploy.Lacks != nil || deploy.Start != "srv/www" || deploy.Key != "Clients/Deploy" {
		t.Errorf("a site with a key: %+v", deploy)
	}
	if want := map[string]string{"host": "[2001:db8::5]", "port": "990", "user": "office", "tls": "true"}; !reflect.DeepEqual(office.Options, want) ||
		len(office.Lacks) != 1 || office.Lacks[0].Field != "pass" || !strings.Contains(office.Lacks[0].Message, "asks for the password each time") {
		t.Errorf("a site without a password: %+v", office)
	}
	if want := map[string]string{"host": "mirror.example.org", "user": "anonymous", "explicit_tls": "true"}; !reflect.DeepEqual(mirror.Options, want) ||
		mirror.Lacks != nil || mirror.Notes != nil || mirror.Typed["pass"] == "" {
		t.Errorf("a site for everybody: %+v", mirror)
	}
}

// Before version 3.13, passwords had no encoding. Even older ones have the name behind the elements.
func TestReadOfOldVersions(t *testing.T) {
	all := read(t, testFile(t, "old.xml"))
	if len(all) != 2 || all[0].Typed["pass"] != "plain <&> text " || all[0].Name != "From 2008" || all[1].Name != "Only behind the elements" {
		t.Errorf("got %+v", all)
	}
	if len(all) == 2 && (len(all[1].Lacks) != 1 || all[1].Lacks[0].Field != "pass") {
		t.Errorf("nobody asks for the password that is not there: %+v", all[1])
	}
}

func TestKindsOfServers(t *testing.T) {
	const login = `<User>me</User><Pass encoding="base64">c2VjcmV0</Pass><Logontype>1</Logontype><Name>x</Name>`
	for _, test := range []struct {
		elements   string
		typ        string
		root       string
		start      string
		options    string // as Go prints a map
		typed      string
		note, asks string
	}{
		{"<Protocol>0</Protocol><Host>a.example</Host><Port>990</Port>" + login, "ftp", "", "", "map[explicit_tls:true host:a.example port:990 user:me]", "pass", "does not insist", ""},
		{"<Protocol>6</Protocol><Host>a.example</Host>" + login, "ftp", "", "", "map[explicit_tls:true host:a.example user:me]", "pass", "does not insist", ""},
		{"<Protocol>4</Protocol><Host>a.example</Host><Port>2121</Port>" + login, "ftp", "", "", "map[explicit_tls:true host:a.example port:2121 user:me]", "pass", "", ""},
		{"<Protocol>3</Protocol><Host>a.example</Host>" + login, "ftp", "", "", "map[host:a.example port:990 tls:true user:me]", "pass", "", ""},
		{"<Protocol>1</Protocol><Host>a.example</Host><Port>22</Port>" + login, "sftp", "", "", "map[host:a.example user:me]", "pass", "", ""},
		{"<Protocol>9</Protocol><Host>dav.example</Host><Port>443</Port><RemoteDir>1 0 6 my dav 1 #</RemoteDir>" + login, "webdav", "", "", "map[url:https://dav.example/my%20dav/%23 user:me]", "pass", "", ""},
		{"<Protocol>19</Protocol><Host>dav.example</Host><Port>8080</Port>" + login, "webdav", "", "", "map[url:http://dav.example:8080 user:me]", "pass", "", ""},
		{"<Protocol>7</Protocol><Host>s3.amazonaws.com</Host><RemoteDir>1 0 6 photos 4 2024</RemoteDir>" + login, "s3", "photos", "2024", "map[access_key_id:me provider:AWS]", "secret_access_key", "", ""},
		{"<Protocol>7</Protocol><Host>s3.eu-west-1.amazonaws.com</Host>" + login, "s3", "", "", "map[access_key_id:me provider:AWS region:eu-west-1]", "secret_access_key", "", ""},
		{"<Protocol>7</Protocol><Host>minio.example</Host><Port>9000</Port>" + login, "s3", "", "", "map[access_key_id:me endpoint:https://minio.example:9000 provider:Other]", "secret_access_key", "", ""},
		{"<Protocol>17</Protocol><Host>api.backblazeb2.com</Host><RemoteDir>1 0 4 mine</RemoteDir>" + login, "b2", "mine", "", "map[account:me]", "key", "", ""},
		{"<Protocol>11</Protocol><Host>blob.core.windows.net</Host>" + login, "azureblob", "", "", "map[account:me]", "key", "", ""},
		{"<Protocol>10</Protocol><Host>file.core.windows.net</Host><RemoteDir>1 0 5 share 1 a</RemoteDir>" + login, "azurefiles", "", "a", "map[account:me share_name:share]", "key", "", ""},
		{"<Protocol>10</Protocol><Host>file.core.windows.net</Host>" + login, "azurefiles", "", "", "map[account:me]", "key", "", "share_name"},
		{"<Protocol>14</Protocol><Host>drive.google.com</Host>" + login, "drive", "", "", "map[]", "", "belongs to the account me", ""},
		{"<Protocol>15</Protocol><Host>dropbox.com</Host><RemoteDir>1 0 1 a</RemoteDir>" + login, "dropbox", "", "a", "map[]", "", "belongs to the account me", ""},
		{"<Protocol>16</Protocol><Host>x</Host>" + login, "onedrive", "", "", "map[]", "", "belongs to the account me", ""},
		{"<Protocol>18</Protocol><Host>x</Host>" + login, "box", "", "", "map[]", "", "belongs to the account me", ""},
		{"<Protocol>13</Protocol><Host>storage.googleapis.com</Host><User>12345</User><RemoteDir>1 0 1 b</RemoteDir>", "google cloud storage", "b", "", "map[project_number:12345]", "", "", ""},
		// What filebridge does not have, or what the file does not say.
		{"<Protocol>5</Protocol><Host>x</Host>" + login, "", "", "", "map[]", "", "a web page", ""},
		{"<Protocol>8</Protocol><Host>x</Host>" + login, "", "", "", "map[]", "", "Storj", ""},
		{"<Protocol>12</Protocol><Host>x</Host>" + login, "", "", "", "map[]", "", "OpenStack Swift", ""},
		{"<Protocol>99</Protocol><Host>x</Host>" + login, "", "", "", "map[]", "", "number 99", ""},
		{"<Protocol>one</Protocol><Host>x</Host>" + login, "", "", "", "map[]", "", "what kind", ""},
		{"<Protocol>1</Protocol><Host>a b/c</Host>" + login, "sftp", "", "", "map[host: user:me]", "pass", "no name of a server", ""},
		{"<Protocol>1</Protocol><Host>a.example</Host><Port>70000</Port>" + login, "sftp", "", "", "map[host:a.example user:me]", "pass", "The port is not a number", ""},
		{"<Protocol>1</Protocol><Host>a.example</Host><Pass encoding=\"base64\">c2VjcmV0</Pass><Logontype>1</Logontype>", "sftp", "", "", "map[host:a.example]", "pass", "", "user"},
	} {
		c := read(t, server(test.elements))[0]
		var typed, asks string
		for name := range c.Typed {
			typed = name
		}
		for _, n := range c.Lacks {
			asks += n.Field
		}
		if c.Type != test.typ || c.Root != test.root || c.Start != test.start || fmt.Sprint(c.Options) != test.options || typed != test.typed || asks != test.asks ||
			!strings.Contains(messages(c), test.note) || test.note == "" && len(c.Notes) > 0 {
			t.Errorf("%s:\ngot %+v", test.elements, c)
		}
	}
}

// The lengths count characters on Linux and units of UTF-16 on Windows. The one place where that differs is behind the basic letters.
func TestRemoteFolders(t *testing.T) {
	for text, want := range map[string]string{
		"1 0 4 home 4 anna": "/home/anna", "0 0 4 home": "/home", "1 0": "/", "1 0 ": "/", "": "",
		"1 0 8 a 4 b cd 1 e": "/a 4 b cd/e", // a name can look like the rest
		"1 0 3 a😀b 1 c":      "/a😀b/c",      // from Linux
		"1 0 4 a😀b 1 c":      "/a😀b/c",      // from Windows
		"1 0 5 ab cd 2 ef":   "/ab cd/ef",
		"1 0 3 a/b":          "", // no name has a slash
		"1 0 9 home":         "",
		"1 0 -1 home":        "",
		"1 0 0 ":             "",
		"1 3 abc 4 home":     "", // with a prefix
		"2 0 4 HOME":         "", // VMS
		"3 0 2 C: 4 data":    "", // Windows as a server
		"/home/anna":         "",
		"1 0 99999999999 a":  "",
	} {
		var c found.Connection
		if got := remoteDir(text, &c); got != want || (len(c.Notes) == 1) != (want == "" && text != "") {
			t.Errorf("%q: got %q and %+v, want %q", text, got, c.Notes, want)
		}
	}
}

// The passwords were locked by the library of FileZilla itself, version 0.54.1, with the master password "open sesame".
const (
	lock   = "uksjQjIp2GBf7ZHr3T5IcF/iujlui+17g+eRCeS+0AwBCA8WHSQrMjlAR05VXGNqcXh/ho2Um6KpsLe+xczT2g=="
	locked = "25nXmGB8AYDm3HFv1cLiDg/qXHQRMAwcGS2HlFhrKV70YD3NS31vZwTAYrX+j9IJam7VDumL+fq0IWSZfwySS2Sxw2GqTuK7ReUwTpcaCrf9CeKZ0iYI"
	longer = "nUcemkMnoEbXKh0W2pb68IGmiISfL9RAA/w9rGKEZxE8F+b2nnm0ytzGobxAZ7gMivThqQrK64KJYmpHfLKfJAZRA3+PiMeh+vnHh9iGS+omOkupdNLUHaqDPOkDvbVNMa7sCxwF9r9SO5plZvyb"
)

func lockedSite(name, lock, text string) string {
	return `<Server><Host>a.example</Host><Protocol>1</Protocol><User>me</User><Pass encoding="crypt" pubkey="` + lock + `">` + text + `</Pass><Logontype>1</Logontype><Name>` + name + `</Name></Server>`
}

func TestMasterPassword(t *testing.T) {
	damaged := []byte(locked)
	damaged[100] ^= 1
	other := base64.StdEncoding.EncodeToString(make([]byte, 64))
	file := []byte(`<FileZilla3><Servers><Folder>f` + lockedSite("one", lock, locked) + `</Folder>` + lockedSite("two", lock, longer) + lockedSite("damaged", lock, string(damaged)) +
		lockedSite("other", other, locked) + lockedSite("short", lock, "AAAA") +
		`<Server><Host>b.example</Host><Protocol>1</Protocol><User>me</User><Pass encoding="base64">b3Blbg==</Pass><Logontype>1</Logontype><Name>open</Name></Server></Servers></FileZilla3>`)
	if !IsLocked(file) || IsLocked([]byte(testFile(t, "sitemanager.xml"))) || IsLocked([]byte("no xml")) {
		t.Error("nobody can see that there is a master password")
	}
	for _, master := range []string{"", "wrong"} {
		if all, _, err := Read(file, master, false); !errors.Is(err, found.ErrPassword) || all != nil {
			t.Errorf("%q: got %+v, %v", master, all, err)
		}
	}
	all, _, err := Read(file, "open sesame", false)
	if err != nil || len(all) != 6 {
		t.Fatalf("got %+v, %v", all, err)
	}
	for i, want := range []string{"hunter2", "a longer password with ü in it", "", "", "", "open"} {
		if got := all[i].Typed["pass"]; got != want || (want == "") != (len(all[i].Lacks) == 1) {
			t.Errorf("%s: got %q and %+v, want %q", all[i].Name, got, all[i].Lacks, want)
		}
	}
	// Each try takes long on purpose, so a file with thousands of keys gets only a few.
	many := []string{base64.StdEncoding.EncodeToString(make([]byte, 64)), "AA", "AB", "AC", lock}
	if openAny(many[1:], "open sesame") == nil || openAny(many, "open sesame") != nil {
		t.Error("not the first four keys are tried")
	}
	all, _, err = Read(file, "", true)
	if err != nil || len(all) != 6 || all[0].Typed != nil || !strings.Contains(messages(all[0]), "locked with the master password") || all[5].Typed["pass"] != "open" {
		t.Errorf("without the master password: %+v, %v", all, err)
	}
}

func TestReadOfWhatIsNoSuchFile(t *testing.T) {
	for name, test := range map[string]struct {
		data string
		line int
	}{
		"empty":                  {"", 1},
		"no XML":                 {"[nas]\ntype = sftp\n", 3},
		"cut off":                {"<FileZilla3>\n<Servers>\n<Server>\n<Pass>TOPSECRET", 4},
		"another program":        {"<plist></plist>", 0},
		"an entity of its own":   {"<!DOCTYPE a [<!ENTITY a \"TOPSECRET\">]>\n<FileZilla3>\n&a;</FileZilla3>", 3},
		"two at the top":         {"<FileZilla3></FileZilla3>\n<FileZilla3></FileZilla3>", 2},
		"elements in each other": {"<FileZilla3>" + strings.Repeat("<Folder>", 5000), 1},
		"unknown letters":        {"<?xml version=\"1.0\" encoding=\"EBCDIC\"?>\n<FileZilla3></FileZilla3>", 1},
	} {
		all, _, err := Read([]byte(test.data), "", false)
		var line found.LineError
		if !errors.Is(err, found.ErrInvalid) || all != nil || errors.As(err, &line) && line.Line != test.line || strings.Contains(fmt.Sprint(err), "SECRET") {
			t.Errorf("%s: got %+v, %v in line %d, want %d", name, all, err, line.Line, test.line)
		}
	}
	if all, _, err := Read([]byte("<FileZilla3><Settings/></FileZilla3>"), "", false); err != nil || len(all) != 0 {
		t.Errorf("a file without sites: %+v, %v", all, err)
	}
}

// Names of every kind, and many of them.
func TestNamesOfSites(t *testing.T) {
	site := func(name string) string {
		return "<Server><Host>a.example</Host><Protocol>1</Protocol><User>me</User><Name>" + name + "</Name></Server>"
	}
	all := read(t, "<FileZilla3><Servers>"+site("a")+site("a")+site("a (2)")+site("  ")+site("名前/ü")+site("a\x7fb")+site(strings.Repeat("ü", 5000))+"</Servers></FileZilla3>")
	seen := map[string]bool{}
	for _, c := range all {
		if seen[c.Key] || c.Key == "" || !utf8.ValidString(c.Key) || !found.Readable(c.Key) || len(c.Key) > 1100 {
			t.Errorf("the key %.50q", c.Key)
		}
		seen[c.Key] = true
	}
	if all[3].Name != "a.example" { // which is what FileZilla shows of it
		t.Errorf("a site without a name is called %q", all[3].Name)
	}
	many, warnings, err := Read([]byte("<FileZilla3><Servers>"+strings.Repeat(site("a"), 1200)+"</Servers></FileZilla3>"), "", false)
	if err != nil || len(many) != 1000 || len(warnings) != 1 || !strings.Contains(warnings[0], "1200") {
		t.Errorf("%d sites, %q, %v", len(many), warnings, err)
	}
	deep, warnings, err := Read([]byte("<FileZilla3><Servers>"+strings.Repeat("<Folder>f", 30)+site("a")+strings.Repeat("</Folder>", 30)+site("b")+"</Servers></FileZilla3>"), "", false)
	if err != nil || len(deep) != 1 || len(warnings) != 1 {
		t.Errorf("%d sites, %q, %v", len(deep), warnings, err)
	}
}

// Such a file has as many bytes as the largest one that comes here. A reader that copies everything before it once more for each piece would
// copy 15 GB, and the engine reads for everybody.
func TestLargestFiles(t *testing.T) {
	for name, piece := range map[string]string{
		"texts between elements":  "a<b/>",
		"texts between comments":  "a<!---->",
		"elements":                "<b/>",
		"servers without a thing": "<Server/>",
		"servers with one name":   "<Server><Name>a</Name></Server>",
		"folders":                 "<Folder>a</Folder>",
		"locked passwords":        `<Server><Pass encoding="crypt" pubkey="` + lock + `">AAAA</Pass></Server>`,
	} {
		begin, end := "<FileZilla3><Servers>", "</Servers></FileZilla3>"
		if !strings.HasPrefix(piece, "<Server") && !strings.HasPrefix(piece, "<Folder") {
			begin, end = begin+"<Server>", "</Server>"+end
		}
		text := []byte(begin + strings.Repeat(piece, (1<<20-100)/len(piece)) + end)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, _, err := Read(text, "a", true)
		runtime.ReadMemStats(&after)
		if made := (after.TotalAlloc - before.TotalAlloc) >> 20; err != nil || made > 1000 {
			t.Errorf("%s: %d MiB, %v", name, made, err)
		}
	}
}

// Whatever is in a file, the reader ends, and what it gives can be shown and saved.
func FuzzRead(f *testing.F) {
	for _, name := range []string{"sitemanager.xml", "locked.xml", "old.xml"} {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte(server("<Protocol>7</Protocol><Host>photos.s3.amazonaws.com</Host><RemoteDir>1 0 1 a</RemoteDir>")))
	f.Add([]byte("<FileZilla3><Servers>" + lockedSite("a", lock, locked) + "</Servers></FileZilla3>"))
	f.Fuzz(func(t *testing.T, data []byte) {
		all, _, err := Read(data, "", true)
		if err != nil && (!errors.Is(err, found.ErrInvalid) || all != nil) {
			t.Fatalf("%+v, %v", all, err)
		}
		foundtest.Check(t, all)
	})
}
