package winscp

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found/foundtest"
)

func testFile(t testing.TB) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/WinSCP.ini")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func messages(c found.Connection) string {
	var all []string
	for _, n := range slices.Concat(c.Notes, c.Lacks) {
		all = append(all, n.Message)
	}
	return strings.Join(all, "\n")
}

// scrambled is a password as WinSCP saves it, with some bytes in front that mean nothing. form is the number of the form, or -1 for the
// one of very old versions.
func scrambled(form int, account, password string) string {
	text, data := account+password, []byte(nil)
	switch form {
	case -1:
		data = []byte{byte(len(password))}
		text = password
	case 2:
		data = []byte{withName, 2, byte(len(text) >> 8), byte(len(text))}
	default:
		data = []byte{withName, byte(form), byte(len(text))}
	}
	data = append(append(data, 3, 7, 8, 9), text...)
	for i := range data {
		data[i] = ^data[i] ^ turn
	}
	return strings.ToUpper(hex.EncodeToString(data)) + "0123" // and some behind it
}

// Version 6.5.5 has saved the sites "Web shop", "Long" and "Behind a gate". The first one is a site that somebody has published with its
// password.
func TestReadAsWinSCPWritesIt(t *testing.T) {
	data := testFile(t)
	utf16le := []byte{0xFF, 0xFE}
	for _, unit := range utf16.Encode([]rune(string(data))) {
		utf16le = append(utf16le, byte(unit), byte(unit>>8))
	}
	for name, data := range map[string][]byte{
		"as it is": data, "with a mark": append([]byte(mark), data...), "from Windows": []byte(strings.ReplaceAll(string(data), "\n", "\r\n")), "in UTF-16": utf16le,
	} {
		all, warnings, err := Read(data)
		if err != nil || len(all) != 5 || len(warnings) != 1 || !strings.Contains(warnings[0], "Workspaces") || !Is(data) {
			t.Fatalf("%s: got %+v, %q, %v", name, all, warnings, err)
		}
		if want := (found.Connection{Key: "username@server.feralhosting.com", Name: "username@server.feralhosting.com", Folder: []string{}, Type: "sftp",
			Options: map[string]string{"host": "server.feralhosting.com", "user": "username"}, Typed: map[string]string{"pass": "sdfsdfgsggg"}}); !reflect.DeepEqual(all[0], want) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", name, all[0], want)
		}
		shop := all[1]
		notes := messages(shop)
		shop.Notes = nil
		if want := (found.Connection{Key: "Clients/Müller & Söhne/Web shop", Name: "Web shop", Folder: []string{"Clients", "Müller & Söhne"}, Type: "ftp", Root: "/", Start: "htdocs ü",
			Note: "Ask Ayşe first.\r\nSecond line", DownloadTo: `C:\Users\anna\shop`,
			Options: map[string]string{"host": "ftp.example.com", "user": "anna", "explicit_tls": "true"}, Typed: map[string]string{"pass": "hunter2"}}); !reflect.DeepEqual(shop, want) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", name, shop, want)
		}
		if !strings.Contains(notes, "Active mode") {
			t.Errorf("%s: notes %s", name, notes)
		}
		if got, want := all[2].Typed["pass"], strings.Repeat("long-", 50); got != want {
			t.Errorf("%s: the long password is %q", name, got)
		}
		gate, inner := all[3], all[4]
		if want := map[string]string{"host": "gate.example.com", "port": "2200", "user": "root", "socks_proxy": "proxy.example.com:1080"}; gate.Type != onlyAWay ||
			!reflect.DeepEqual(gate.Options, want) || gate.Typed["pass"] != "over there" {
			t.Errorf("%s: %+v", name, gate)
		}
		if inner.Through != gate.Key || inner.Typed["pass"] != "päss wörd" || inner.Options["key_file"] != `C:\keys\id.ppk` || inner.Start != "srv/www" {
			t.Errorf("%s: %+v", name, inner)
		}
	}
}

func sessionOf(lines ...string) []byte {
	return []byte("[Sessions\\a]\nHostName=a.example\nUserName=me\n" + strings.Join(lines, "\n") + "\n")
}

func TestKindsOfServers(t *testing.T) {
	for _, test := range []struct {
		lines            []string
		typ, root, start string
		options          string
		asks, note       string
	}{
		{nil, "sftp", "", "", "map[host:a.example user:me]", "pass", ""},
		{[]string{"FSProtocol=2"}, "sftp", "", "", "map[host:a.example user:me]", "pass", ""},
		{[]string{"FSProtocol=0", "PortNumber=22"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "WinSCP uses SCP"},
		{[]string{"FSProtocol=5", "PortNumber=21"}, "ftp", "", "", "map[explicit_tls:true host:a.example user:me]", "pass", "does not insist on encryption"},
		{[]string{"FSProtocol=5", "PortNumber=990", "Ftps=1"}, "ftp", "", "", "map[host:a.example port:990 tls:true user:me]", "pass", ""},
		{[]string{"FSProtocol=5", "PortNumber=21", "Ftps=2"}, "ftp", "", "", "map[explicit_tls:true host:a.example user:me]", "pass", ""},
		{[]string{"FSProtocol=6", "PortNumber=443", "Ftps=1", "RemoteDirectory=/dav/me%20x/"}, "webdav", "", "", "map[url:https://a.example/dav/me%20x user:me]", "pass", ""},
		{[]string{"FSProtocol=6", "PortNumber=80", "RemoteDirectory=/dav"}, "webdav", "", "", "map[url:http://a.example/dav user:me]", "pass", ""},
		{[]string{"FSProtocol=7", "PortNumber=443", "Ftps=1", "HostName=ignored", "RemoteDirectory=/b/c", "S3DefaultRegion=eu-west-1", "S3UrlStyle=1"}, "s3", "b", "c",
			"map[access_key_id:me endpoint:https://a.example force_path_style:true provider:Other region:eu-west-1]", "secret_access_key", ""},
		{[]string{"FSProtocol=7", "PortNumber=443", "Ftps=1", "S3CredentialsEnv=1"}, "s3", "", "", "map[endpoint:https://a.example provider:Other]", "access_key_id secret_access_key", "settings of AWS"},
		{[]string{"ProxyMethod=2", "ProxyHost=proxy.example", "ProxyPort=1080"}, "sftp", "", "", "map[host:a.example socks_proxy:proxy.example:1080 user:me]", "pass", ""},
		{[]string{"ProxyMethod=3", "ProxyHost=proxy.example", "ProxyUsername=p", "ProxyPasswordPlain=a@b"}, "sftp", "", "", "map[host:a.example http_proxy:http://p:a%40b@proxy.example:80 user:me]", "pass", ""},
		{[]string{"ProxyMethod=2", "ProxyHost=2001:db8::1", "ProxyPort=1080"}, "sftp", "", "", "map[host:a.example socks_proxy:[2001:db8::1]:1080 user:me]", "pass", ""},
		{[]string{"ProxyMethod=2", "ProxyHost=[2001:db8::1]", "ProxyPort=1080"}, "sftp", "", "", "map[host:a.example socks_proxy:[2001:db8::1]:1080 user:me]", "pass", ""},
		// What does not come. Without the proxy or the key, it would be another connection.
		{[]string{"ProxyMethod=5", "ProxyLocalCommand=nc"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "! through a proxy"},
		{[]string{"ProxyMethod=2", "ProxyHost=proxy.example", "ProxyUsername=p"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "! signs in at a proxy"},
		// The address of a SOCKS proxy ends the user at the first colon. The rest of the name would be sent as a part of the password.
		{[]string{"ProxyMethod=2", "ProxyHost=proxy.example", "ProxyUsername=corp:p", "ProxyPasswordPlain=x"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "! a colon in the name"},
		{[]string{"ProxyMethod=3", "ProxyHost=proxy.example", "ProxyPort=70000"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "! does not say where"},
		{[]string{"FSProtocol=6", "Ftps=1", "ProxyMethod=2", "ProxyHost=proxy.example"}, "webdav", "", "", "map[url:https://a.example user:me]", "pass", "! through a proxy"},
		{[]string{"FSProtocol=5", "PortNumber=21", "Ftps=3", "ProxyHost=proxy.example", "ProxyPort=2121", "FtpProxyLogonType=5"}, "ftp", "", "", "map[explicit_tls:true host:a.example user:me]", "pass", "! a proxy for FTP"},
		{[]string{"FtpProxyLogonType=5"}, "sftp", "", "", "map[host:a.example user:me]", "pass", ""}, // left from before it was a site with SFTP
		{[]string{"EncryptKey=A35C"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "! encrypts the files"},
		{[]string{"FSProtocol=5", "Tunnel=1", "TunnelHostName=b.example"}, "ftp", "", "", "map[explicit_tls:true host:a.example user:me]", "pass", "! through a tunnel"},
		{[]string{"FSProtocol=42"}, "", "", "", "map[]", "", "! number 42"},
		{[]string{"SftpServer=sudo%20/usr/lib/sftp-server", "PostLoginCommands=umask%200"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "sudo /usr/lib/sftp-server"},
	} {
		all, _, err := Read(sessionOf(test.lines...))
		if err != nil || len(all) != 1 {
			t.Errorf("%s: got %+v, %v", test.lines, all, err)
			continue
		}
		c := all[0]
		var asks []string
		for _, n := range c.Lacks {
			asks = append(asks, n.Field)
		}
		note, blocks := strings.CutPrefix(test.note, "! ")
		if c.Type != test.typ || c.Root != test.root || c.Start != test.start || c.Type != "" && fmt.Sprint(c.Options) != test.options || strings.Join(asks, " ") != test.asks ||
			!strings.Contains(messages(c), note) || blocks != slices.ContainsFunc(c.Notes, func(n found.Note) bool { return n.Blocks }) {
			t.Errorf("%s:\ngot %+v", test.lines, c)
		}
	}
}

// A tunnel becomes a connection of its own, and a proxy leads to that one.
func TestTunnel(t *testing.T) {
	all, _, err := Read(sessionOf("Tunnel=1", "TunnelHostName=gate.example", "TunnelPortNumber=2200", "TunnelUserName=anna", "TunnelPassword="+scrambled(2, "annagate.example", "over"),
		"Password="+scrambled(0, "mea.example", "there"), "ProxyMethod=2", "ProxyHost=proxy.example", "TunnelHostKey=ssh-ed25519%20255%20vS31"))
	if err != nil || len(all) != 2 {
		t.Fatalf("got %+v, %v", all, err)
	}
	gate, inner := all[0], all[1]
	if want := map[string]string{"host": "gate.example", "port": "2200", "user": "anna", "socks_proxy": "proxy.example:80"}; gate.Type != "ssh" || !reflect.DeepEqual(gate.Options, want) ||
		gate.Typed["pass"] != "over" || gate.Key != "a (tunnel)" {
		t.Errorf("the server on the way: %+v", gate)
	}
	if inner.Through != gate.Key || inner.Options["socks_proxy"] != "" || inner.Typed["pass"] != "there" {
		t.Errorf("the server behind it: %+v", inner)
	}
	if text := messages(gate); !strings.Contains(text, "only one key for this server: ssh-ed25519 255 vS31.") {
		t.Errorf("nobody hears of the key that WinSCP insists on: %q", text)
	}
}

func TestPasswords(t *testing.T) {
	const account = "mea.example"
	long := strings.Repeat("long ü ", 40)
	for _, form := range []int{0, 2} {
		for _, password := range []string{"x", "with ü and 名", long[:60]} {
			if got, ok := unscramble(scrambled(form, account, password), account); !ok || got != password {
				t.Errorf("form %d: got %q, %v, want %q", form, got, ok, password)
			}
		}
	}
	if got, ok := unscramble(scrambled(2, account, long), account); !ok || got != long {
		t.Errorf("a long one: %q, %v", got, ok)
	}
	if got, ok := unscramble(scrambled(-1, "", "old"), account); !ok || got != "old" {
		t.Errorf("a very old one: %q, %v", got, ok)
	}
	// A wrong password would go to the server and count as a failed try.
	for name, stored := range map[string]string{
		"of another server": scrambled(0, "meb.example", "x"), "no digits": "XYZ", "odd": "A35", "short": "A35C", "only the mark": "5C", "": "",
		"cut off": scrambled(0, account, "a password")[:30],
	} {
		if got, ok := unscramble(stored, account); ok {
			t.Errorf("%s: got %q", name, got)
		}
	}
	locked := append([]byte("[Configuration\\Security]\nUseMasterPassword=1\n"), sessionOf("Password="+scrambled(0, account, "x"))...)
	all, _, err := Read(locked)
	if err != nil || len(all) != 1 || all[0].Typed != nil || !strings.Contains(messages(all[0]), "master password of WinSCP") {
		t.Errorf("with a master password: %+v, %v", all, err)
	}
}

// Version 6.5.5 shows "M%FCller M%C3%BCller" as "Müller MÃ¼ller".
func TestLettersOfOldAndNewVersions(t *testing.T) {
	for text, want := range map[string]string{
		"%EF%BB%BFM%C3%BCller": "Müller", "M%FCller": "Müller", "M%C3%BCller": "MÃ¼ller", "%EF%BB%BFA/%C3%BC": "A/ü", "ü%20ü": "ü ü", "%80": "€", "100%": "100%", "a%2": "a%2", "a%zz": "a%zz", "%25": "%", "%EF%BB%BF%FF": "", "": "",
	} {
		if got := plain(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestReadOfWhatIsNoSuchFile(t *testing.T) {
	for name, data := range map[string]string{"empty": "", "a text": "TOPSECRET", "XML": "<a/>"} {
		if all, _, err := Read([]byte(data)); !errors.Is(err, found.ErrInvalid) || all != nil || strings.Contains(fmt.Sprint(err), "SECRET") || Is([]byte(data)) {
			t.Errorf("%s: got %+v, %v", name, all, err)
		}
	}
	if Is([]byte("[nas]\ntype = sftp\n")) || Is([]byte("Host a\n  HostName b\n")) {
		t.Error("a file of another program looks like one of WinSCP")
	}
	many, warnings, err := Read([]byte(strings.Repeat("[Sessions\\a]\nHostName=a.example\nTunnel=1\n", 1200)))
	if err != nil || len(many) < 1000 || len(many) > 1001 || len(warnings) != 1 {
		t.Errorf("%d sites, %q, %v", len(many), warnings, err)
	}
}

func FuzzRead(f *testing.F) {
	f.Add(testFile(f))
	f.Add(sessionOf("Tunnel=1", "TunnelHostName=b", "ProxyMethod=3", "ProxyHost=p", "ProxyUsername=u", "ProxyPassword="+scrambled(2, "up", "secret one")))
	f.Add(sessionOf("Password="+scrambled(-1, "", "a"), "FSProtocol=7", "Ftps=1", "RemoteDirectory=//a/../b"))
	f.Fuzz(func(t *testing.T, data []byte) {
		all, _, err := Read(data)
		if err != nil && (!errors.Is(err, found.ErrInvalid) || all != nil) {
			t.Fatalf("%+v, %v", all, err)
		}
		foundtest.Check(t, all)
	})
}
