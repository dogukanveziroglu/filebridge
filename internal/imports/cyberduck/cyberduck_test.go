package cyberduck

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found/foundtest"
)

func testFile(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// bookmarkOf is a file with the pairs of a key and a value.
func bookmarkOf(pairs ...string) []byte {
	text := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>`
	for i := 0; i < len(pairs); i += 2 {
		value := pairs[i+1]
		if !strings.HasPrefix(value, "<") {
			value = "<string>" + value + "</string>"
		}
		text += "<key>" + pairs[i] + "</key>" + value
	}
	return []byte(text + "</dict></plist>")
}

func read(t *testing.T, data []byte) found.Connection {
	t.Helper()
	all, warnings, err := Read([]File{{Data: data}}, true)
	if err != nil || len(all) != 1 || len(warnings) > 0 {
		t.Fatalf("got %+v, %q, %v", all, warnings, err)
	}
	return all[0]
}

func messages(c found.Connection) string {
	var all []string
	for _, n := range slices.Concat(c.Notes, c.Lacks) {
		all = append(all, n.Message)
	}
	return strings.Join(all, "\n")
}

// Version 9.7.0 has written the files sftp.duck and active.duck. old.duck is made up after what people have published.
func TestReadAsCyberduckWritesIt(t *testing.T) {
	c := read(t, testFile(t, "sftp.duck"))
	notes := messages(c)
	c.Notes = nil
	if want := (found.Connection{Key: "Müller & Söhne", Name: "Müller & Söhne", Folder: []string{"Clients", "Clients/2024"}, Type: "sftp", Root: "/", Start: "srv/www",
		DownloadTo: "~/Downloads/shop", Note: "Ask Ayşe first.\nSecond line",
		Options: map[string]string{"host": "sftp.example.com", "port": "2222", "user": "anna", "key_file": "~/.ssh/id_ed25519"}}); !reflect.DeepEqual(c, want) {
		t.Errorf("got  %+v\nwant %+v", c, want)
	}
	if !strings.Contains(notes, "Settings of its own are left out (1)") || !strings.Contains(notes, "can also change and delete") || strings.Contains(notes, "UTF-8") {
		t.Errorf("notes: %s", notes)
	}

	for name, label := range map[string]string{"active.duck": "Active", "old.duck": "From 2008"} {
		c = read(t, testFile(t, name))
		if want := map[string]string{"host": "ftp.example.com", "user": "anna", "explicit_tls": "true"}; !reflect.DeepEqual(c.Options, want) || c.Name != label || len(c.Lacks) != 1 {
			t.Errorf("%s: %+v", name, c)
		}
		for _, text := range []string{"does not insist on encryption", "Active mode", "ISO-8859-9", "key store of the system"} {
			if notes := messages(c); !strings.Contains(notes, text) {
				t.Errorf("%s: nothing about %q in:\n%s", name, text, notes)
			}
		}
	}
}

func TestKindsOfServers(t *testing.T) {
	for _, test := range []struct {
		pairs            []string
		typ, root, start string
		options          string
		asks, note       string
	}{
		{[]string{"Protocol", "ftps", "Hostname", "a.example", "Port", "21", "Username", "me"}, "ftp", "", "", "map[explicit_tls:true host:a.example user:me]", "pass", ""},
		{[]string{"Protocol", "ftps", "Hostname", "a.example", "Port", "990", "Username", "me"}, "ftp", "", "", "map[host:a.example port:990 tls:true user:me]", "pass", ""},
		{[]string{"Protocol", "ftp", "Hostname", "a.example", "Username", "anonymous", "Path", "/pub"}, "ftp", "/", "pub", "map[explicit_tls:true host:a.example user:anonymous]", "", "insist"},
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Port", "22", "Username", "me", "Path", "www/a"}, "sftp", "", "www/a", "map[host:a.example user:me]", "pass", ""},
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Path", "~/x"}, "sftp", "", "x", "map[host:a.example]", "user pass", ""},
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Username", "me", "Private Key File", "<dict><key>Path</key><string>/k</string></dict>"}, "sftp", "", "", "map[host:a.example key_file:/k user:me]", "", ""},
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Username", "me", "Private Key File Dictionary", "<dict><key>Path</key><string>/k</string></dict>"}, "sftp", "", "", "map[host:a.example key_file:/k user:me]", "", ""},
		{[]string{"Protocol", "davs", "Hostname", "dav.example", "Port", "443", "Username", "me", "Path", "/remote dav/"}, "webdav", "", "", "map[url:https://dav.example/remote%20dav user:me]", "pass", ""},
		{[]string{"Protocol", "dav", "Hostname", "dav.example", "Port", "80", "Username", "me"}, "webdav", "", "", "map[url:http://dav.example user:me]", "pass", ""},
		{[]string{"Protocol", "nextcloud", "Hostname", "cloud.example", "Username", "anna b", "Path", "/Photos/2024"}, "webdav", "", "Photos/2024", "map[url:https://cloud.example/remote.php/dav/files/anna%20b user:anna b vendor:nextcloud]", "pass", ""},
		{[]string{"Protocol", "nextcloud", "Hostname", "cloud.example", "Username", "anna", "Path", "/nc/remote.php/dav/files/anna/Photos"}, "webdav", "", "Photos", "map[url:https://cloud.example/nc/remote.php/dav/files/anna user:anna vendor:nextcloud]", "pass", ""},
		{[]string{"Protocol", "owncloud", "Hostname", "cloud.example", "Username", "anna", "Path", "/remote.php/webdav/a"}, "webdav", "", "a", "map[url:https://cloud.example/remote.php/webdav user:anna vendor:owncloud]", "pass", ""},
		{[]string{"Protocol", "s3", "Hostname", "s3.amazonaws.com", "Port", "443", "Username", "AKIA", "Path", "/photos/2024", "Region", "eu-west-1"}, "s3", "photos", "2024", "map[access_key_id:AKIA provider:AWS region:eu-west-1]", "secret_access_key", ""},
		{[]string{"Protocol", "s3", "Hostname", "photos.s3.amazonaws.com", "Username", "AKIA", "Path", "/2024"}, "s3", "photos", "2024", "map[access_key_id:AKIA provider:AWS]", "secret_access_key", ""},
		{[]string{"Protocol", "s3", "Hostname", "photos.s3-accelerate.amazonaws.com", "Username", "AKIA"}, "s3", "photos", "", "map[access_key_id:AKIA provider:AWS use_accelerate_endpoint:true]", "secret_access_key", ""},
		// Of a private network. For rclone, the region would be "vpce", and the connection would leave that network.
		{[]string{"Protocol", "s3", "Hostname", "bucket.vpce-1a2b-3c4d.s3.us-east-1.vpce.amazonaws.com", "Username", "AKIA", "Path", "/photos"}, "s3", "photos", "",
			"map[access_key_id:AKIA endpoint:https://bucket.vpce-1a2b-3c4d.s3.us-east-1.vpce.amazonaws.com provider:Other region:us-east-1]", "secret_access_key", ""},
		{[]string{"Protocol", "s3", "Hostname", "fra1.digitaloceanspaces.com", "Username", "DO", "Provider", "digitalocean"}, "s3", "", "", "map[access_key_id:DO endpoint:https://fra1.digitaloceanspaces.com provider:DigitalOcean]", "secret_access_key", ""},
		{[]string{"Protocol", "s3", "Hostname", "s3.nas.example", "Port", "9000", "Provider", "minio"}, "s3", "", "", "map[endpoint:https://s3.nas.example:9000 provider:Other]", "access_key_id secret_access_key", "connection profile minio"},
		{[]string{"Protocol", "s3", "Hostname", "s3.amazonaws.com.evil.example", "Username", "AKIA"}, "s3", "", "", "map[access_key_id:AKIA endpoint:https://s3.amazonaws.com.evil.example provider:Other]", "secret_access_key", ""},
		{[]string{"Protocol", "b2", "Hostname", "api.backblazeb2.com", "Username", "id", "Path", "/b/c"}, "b2", "b", "c", "map[account:id]", "key", ""},
		{[]string{"Protocol", "azure", "Hostname", "acme.blob.core.windows.net", "Username", "acme", "Path", "/c"}, "azureblob", "c", "", "map[account:acme]", "key", ""},
		{[]string{"Protocol", "azure", "Hostname", "acme.blob.core.windows.net", "Port", "443", "Username", "acme"}, "azureblob", "", "", "map[account:acme]", "key", ""},
		{[]string{"Protocol", "azure", "Hostname", "store.example", "Port", "10000", "Username", "acme"}, "azureblob", "", "", "map[account:acme endpoint:https://store.example:10000]", "key", ""},
		{[]string{"Protocol", "azure", "Hostname", "blob.example", "Username", "acme"}, "azureblob", "", "", "map[account:acme endpoint:https://blob.example]", "key", ""},
		{[]string{"Protocol", "smb", "Hostname", "nas.example", "Port", "445", "Username", `CORP\anna`, "Path", "/share/a"}, "smb", "", "share/a", "map[domain:CORP host:nas.example user:anna]", "pass", ""},
		{[]string{"Protocol", "googledrive", "Hostname", "www.googleapis.com", "Username", "anna@example.com", "Path", "/My Drive/a"}, "drive", "", "a", "map[]", "", "anna@example.com"},
		{[]string{"Protocol", "googledrive", "Hostname", "www.googleapis.com", "Path", "/Shared Drives/x"}, "drive", "", "", "map[]", "", "Shared Drives/x"},
		{[]string{"Protocol", "googlestorage", "Hostname", "storage.googleapis.com", "Username", "my-project", "Path", "/b"}, "google cloud storage", "b", "", "map[project_number:my-project]", "", ""},
		{[]string{"Protocol", "onedrive", "Path", "/My Files/a"}, "onedrive", "", "a", "map[]", "", ""},
		{[]string{"Protocol", "sharepoint"}, "onedrive", "", "", "map[]", "", "It is for SharePoint"},
		{[]string{"Protocol", "dropbox", "Path", "/a"}, "dropbox", "", "a", "map[]", "", ""},
		{[]string{"Protocol", "box"}, "box", "", "", "map[]", "", ""},
		// What does not come.
		{[]string{"Protocol", "nextcloud", "Hostname", "cloud.example"}, "webdav", "", "", "map[url:https://cloud.example vendor:nextcloud]", "", "no user name"},
		{[]string{"Protocol", "irods", "Hostname", "a.example"}, "", "", "", "map[]", "", "irods in Cyberduck"},
		{[]string{"Protocol", "dracoon", "Hostname", "a.example"}, "", "", "", "map[]", "", "dracoon in Cyberduck"},
		{[]string{"Protocol", "swift", "Hostname", "a.example", "Provider", "rackspace"}, "", "", "", "map[]", "", "OpenStack Swift"},
		{[]string{"Protocol", "brick", "Hostname", "a.example"}, "", "", "", "map[]", "", "Files.com"},
		{[]string{"Protocol", "azure-oauth", "Hostname", "a.example"}, "", "", "", "map[]", "", "sign-in in the browser"},
		{[]string{"Protocol", "s3-iam", "Hostname", "s3.amazonaws.com", "Username", "anna"}, "s3", "", "", "map[provider:AWS]", "access_key_id secret_access_key", "sign-in at Amazon"},
		{[]string{"Protocol", "file"}, "", "", "", "map[]", "", "folder of this computer"},
		{[]string{"Protocol", "sftp", "Username", "me"}, "sftp", "", "", "map[host: user:me]", "pass", "no name of a server"},
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Username", "me", "Path", "/a/../b"}, "sftp", "/", "", "map[host:a.example user:me]", "pass", "has .. in it"},
		{[]string{"Protocol", "davs", "Hostname", "dav.example", "Username", "me", "Path", "/a/../b"}, "webdav", "", "", "map[url:https://dav.example user:me]", "pass", "The path in its address"},
		// A setting that would keep files safe is not dropped without a word.
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Username", "me", "Readonly", "<true/>"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "can also change and delete"},
		{[]string{"Protocol", "sftp", "Hostname", "a.example", "Username", "me", "Read Only", "true"}, "sftp", "", "", "map[host:a.example user:me]", "pass", "can also change and delete"},
		// An empty name in a path is another place in a bucket.
		{[]string{"Protocol", "s3", "Hostname", "s3.amazonaws.com", "Username", "AKIA", "Path", "/photos//2024"}, "s3", "photos", "", "map[access_key_id:AKIA provider:AWS]", "secret_access_key", "an empty name in it"},
	} {
		c := read(t, bookmarkOf(test.pairs...))
		var asks []string
		for _, n := range c.Lacks {
			asks = append(asks, n.Field)
		}
		if c.Type != test.typ || c.Root != test.root || c.Start != test.start || c.Type != "" && fmt.Sprint(c.Options) != test.options || strings.Join(asks, " ") != test.asks ||
			!strings.Contains(messages(c), test.note) {
			t.Errorf("%s:\ngot %+v", test.pairs, c)
		}
	}
}

// A broken bookmark costs only itself, unless somebody has chosen this one file.
func TestBrokenBookmarks(t *testing.T) {
	good := bookmarkOf("Protocol", "sftp", "Hostname", "a.example", "Nickname", "a", "Username", "me")
	broken := map[string][]byte{
		"empty":     nil,
		"cut off":   good[:len(good)/2],
		"no plist":  []byte("<html></html>"),
		"an array":  []byte("<plist><array/></plist>"),
		"no server": bookmarkOf("Name", "Cyberduck", "TOPSECRET", "x"),
		"large":     append(slices.Clone(good), []byte(strings.Repeat(" ", 100<<10))...),
		"deep":      []byte(strings.Replace(string(good), "<dict>", "<dict><key>x</key>"+strings.Repeat("<array>", 200)+strings.Repeat("</array>", 200), 1)),
		"entity":    []byte("<!DOCTYPE a [<!ENTITY a SYSTEM \"file:///etc/passwd\">]><plist><dict><key>Protocol</key><string>&a;</string></dict></plist>"),
		"binary":    append([]byte("bplist00"), make([]byte, 100)...),
	}
	files := []File{{"first", good}}
	for name, data := range broken {
		files = append(files, File{name, data})
		all, warnings, err := Read([]File{{name, data}}, true)
		if isRight := errors.Is(err, found.ErrInvalid) || name == "binary" && err == nil && len(warnings) == 1; !isRight || all != nil {
			t.Errorf("%s alone: got %+v, %q, %v", name, all, warnings, err)
		}
	}
	files = append(files, File{"last", good})
	all, warnings, err := Read(files, false)
	if err != nil || len(all) != 2 || all[1].Key != "a (2)" || len(warnings) != len(broken) || strings.Contains(fmt.Sprint(warnings), "SECRET") {
		t.Errorf("got %+v, %q, %v", all, warnings, err)
	}
	for range 1100 {
		files = append(files, File{"x\x1b[2J", good}, File{"y\x1b[2J", nil})
	}
	all, warnings, err = Read(files, false)
	if err != nil || len(all) != 1000 || len(warnings) != 22 || !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "1102 bookmarks") }) {
		t.Errorf("%d bookmarks, %d warnings, %v", len(all), len(warnings), err)
	}
	for _, w := range warnings {
		if !found.Readable(w) {
			t.Errorf("a warning does something to a terminal: %q", w)
		}
	}
}

func TestWhatIsABookmark(t *testing.T) {
	for data, want := range map[string]bool{
		string(testFile(t, "sftp.duck")): true, string(testFile(t, "old.duck")): true, "bplist00": true,
		"<plist><dict><key>Name</key></dict></plist>": false, "": false, "[nas]\ntype = sftp": false,
	} {
		if got := Is([]byte(data)); got != want {
			t.Errorf("%.60q: %v", data, got)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add(testFile(f, "sftp.duck"))
	f.Add(testFile(f, "old.duck"))
	f.Add(bookmarkOf("Protocol", "nextcloud", "Hostname", "cloud.example", "Username", "a/../b", "Path", "/x/remote.php/dav/files/../../a", "Labels", "<array><string>a</string></array>"))
	f.Add(bookmarkOf("Protocol", "s3", "Hostname", "x.s3-eu-west-1.amazonaws.com", "Username", "a", "Path", "//a//b/"))
	f.Fuzz(func(t *testing.T, data []byte) {
		all, _, err := Read([]File{{"a", data}}, true)
		if err != nil && (!errors.Is(err, found.ErrInvalid) || all != nil) {
			t.Fatalf("%+v, %v", all, err)
		}
		foundtest.Check(t, all)
	})
}
