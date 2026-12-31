package imports

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/exported"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found/foundtest"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The export is in internal/connection. Its tests are here, because an import has to understand what it writes.

func (w *world) export(n wire.NewExport) wire.Export {
	w.t.Helper()
	e, err := w.Connections.(*connection.Service).Export(n)
	if err != nil {
		w.t.Fatal(err)
	}
	return e
}

func (w *world) add(all ...store.Connection) {
	w.t.Helper()
	for _, c := range all {
		if err := w.store.Add(c); err != nil {
			w.t.Fatal(err)
		}
	}
}

// Every option of every provider has a text that says which one it is. What is secret, belongs to a session or is unknown must not be in
// the file. An option that a new version of rclone brings gets into this test by itself.
func TestNoSecretInAnExport(t *testing.T) {
	w := newWorld(t)
	secret, plain := 0, 0
	var ids []string
	for _, p := range (catalog.Catalog{}).Providers() {
		c := store.Connection{ID: "c_" + p.Type, Label: "label of " + p.Type, Type: p.Type, Root: "root", Options: map[string]string{
			"unknown_option": "SECRET unknown", "global.x": "SECRET global"},
			Details: store.Details{Note: "SECRET note", DownloadTo: "/SECRET/download"}}
		for name, class := range w.Connections.Classes(p.Type) {
			signIn, _ := policy.SignInOf(p.Type)
			switch value := "of " + name; {
			case class == policy.URL:
				c.Options[name] = "https://USERNAME:SECRET" + name + "@host.example/" + name + "?SECRET"
			case class == policy.Reference || class == policy.Through:
			case class == policy.Plain && policy.WrittenBack(p.Type, name) != policy.Passing && name != signIn.Option && !policy.RunsOnServer(p.Type, name) && !policy.NamesUser(name) && !policy.CanHaveSecret(name):
				c.Options[name] = value
				plain++
			case policy.NamesUser(name) && class == policy.Plain:
				c.Options[name] = "USERNAME of " + name
			default:
				c.Options[name] = "SECRET " + value
				secret++
			}
		}
		w.add(c)
		ids = append(ids, c.ID)
	}
	if secret < 200 || plain < 500 {
		t.Fatalf("only %d secrets and %d others were tried", secret, plain)
	}
	e := w.export(wire.NewExport{Connections: ids})
	for line := range strings.Lines(e.File) {
		if strings.Contains(line, "SECRET") || strings.Contains(line, "USERNAME") {
			t.Errorf("in the file: %s", line)
		}
	}
	if got := strings.Count(e.File, `"of `); got != plain {
		t.Errorf("%d options are in the file, want %d", got, plain)
	}
	if len(e.StillNamed) > 0 {
		t.Errorf("still named: %q", e.StillNamed)
	}
	// With the names and the notes, only these are there too.
	e = w.export(wire.NewExport{Connections: ids, Users: true, Notes: true})
	for line := range strings.Lines(e.File) {
		if strings.Contains(line, "SECRET") && !strings.Contains(line, `"note": "SECRET note"`) {
			t.Errorf("in the file: %s", line)
		}
	}
	if !strings.Contains(e.File, "USERNAME of user") || !strings.Contains(e.File, `"https://USERNAME@host.example/url"`) {
		t.Error("the names of the users are not in the file")
	}
	if _, _, err := exported.Read([]byte(e.File), "/home/me"); err != nil {
		t.Errorf("the own reader does not understand it: %v", err)
	}
}

// From one computer to another: what comes out leads to the same place, and only what is secret is asked for.
func TestExportAndImport(t *testing.T) {
	from := newWorld(t)
	from.Connections = connection.New(from.store, withoutDrafts{from.runtime}, catalog.Catalog{}, quiet{})
	home := filepath.ToSlash(from.computer.home)
	from.add(
		store.Connection{ID: "c_gate", Label: "Gate", Type: "ssh", Options: map[string]string{"host": "gate.example", "user": "anna", "pass": from.hidden("one")}},
		store.Connection{ID: "c_nas", Label: "NAS", Type: "sftp", Root: "/srv", Options: map[string]string{"host": "nas.example", "port": "2222", "user": "me", "key_file": home + "/.ssh/id", "jump": "c_gate"},
			Details: store.Details{Note: "Ask Ayşe", Groups: []string{"Home", "Büro"}, Start: "photos/2024", DownloadTo: "/home/anna/Downloads"}},
		store.Connection{ID: "c_vault", Label: "Vault", Type: "crypt", Options: map[string]string{"password": from.hidden("two"), "password2": from.hidden("three"), "filename_encryption": "off"},
			BuildsOn: []wire.Reference{{Connection: "c_nas", Path: "backup/vault"}}},
		store.Connection{ID: "c_here", Label: "Here", Type: "crypt", Options: map[string]string{"password": from.hidden("two")},
			BuildsOn: []wire.Reference{{Connection: wire.LocalID, Path: strings.TrimPrefix(home, "/") + "/vault"}}},
		store.Connection{ID: "c_drive", Label: "Files", Type: "onedrive", Options: map[string]string{"token": `{"access_token":"ACCESS","refresh_token":"REFRESH"}`, "drive_id": "b!1", "drive_type": "business"}},
		store.Connection{ID: "c_s3", Label: "Photos", Type: "s3", Root: "bucket", Options: map[string]string{"provider": "Minio", "endpoint": "https://s3.example", "access_key_id": "AKIA-ID", "secret_access_key": "WJALR-KEY"}},
		store.Connection{ID: "c_two", Label: "NAS", Type: "sftp", Options: map[string]string{"host": "other.example", "user": "me", "pass": from.hidden("four"), "socks_proxy": "me:SOCKS@proxy.example:1080"}},
	)
	ids := []string{"c_vault", "c_here", "c_drive", "c_s3", "c_two"}
	e := from.export(wire.NewExport{Connections: ids, Users: true, Notes: true})
	if !slices.Equal(e.Added, []string{"NAS", "Gate"}) || len(e.Names) != 7 || len(e.StillNamed) != 0 {
		t.Errorf("got %q, added %q, still named %q", e.Names, e.Added, e.StillNamed)
	}
	for _, text := range []string{"ACCESS", "REFRESH", "AKIA", "WJALR", "SOCKS", "c_", home, "/home/anna"} {
		if strings.Contains(e.File, text) {
			t.Errorf("%q is in the file:\n%s", text, e.File)
		}
	}
	before := from.shape()
	to := from.onAnotherComputer()
	to.write(".ssh/id", newKey(t, "").private)
	i := to.from(wire.NewImport{Data: encoded(e.File)})
	wants := map[string][]string{"Vault": {"password", "password2"}, "Here": {"password"}, "Photos": {"access_key_id", "secret_access_key"}, "NAS": {"pass", "socks_proxy"}, "Gate": {"pass"}, "Files": nil, "NAS (2)": nil}
	for _, entry := range i.Entries {
		needs, ok := wants[entry.Key]
		state := wire.ImportNeeds
		if needs == nil {
			state = wire.ImportReady
		}
		if slices.Sort(entry.Needs); !ok || entry.State != state || !slices.Equal(entry.Needs, needs) {
			t.Errorf("%s: %s, needs %q, want %q; %+v", entry.Key, entry.State, entry.Needs, needs, entry.Notes)
		}
	}
	if len(i.Entries) != len(wants) || i.Source != wire.ImportFilebridge {
		t.Fatalf("got %+v", i)
	}
	wantNote(t, "Files", entryIn(t, i, "Files"), "sign_in_later token")
	if text := noteOf(entryIn(t, i, "NAS"), "Enter the whole address"); !strings.Contains(text, "me@proxy.example:1080") {
		t.Errorf("nothing says which address it was: %q", text)
	}
	_, err := to.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{
		{Key: "Vault", Secrets: map[string]string{"password": "two", "password2": "three"}}, {Key: "Here", Secrets: map[string]string{"password": "two"}},
		{Key: "Photos", Secrets: map[string]string{"access_key_id": "AKIA-ID", "secret_access_key": "WJALR-KEY"}}, {Key: "Files"},
		{Key: "NAS", Secrets: map[string]string{"pass": "four", "socks_proxy": "me:SOCKS@proxy.example:1080"}}, {Key: "NAS (2)"}, {Key: "Gate", Secrets: map[string]string{"pass": "one"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	after := to.shape()
	for label, was := range before {
		if got := after[label]; got != was {
			t.Errorf("%s:\ngot  %s\nwant %s", label, got, was)
		}
	}
	if len(after) != len(before) {
		t.Errorf("%d connections, want %d", len(after), len(before))
	}
}

// onAnotherComputer empties the store and gives the user another home folder. There can be only one rclone in a process.
func (w *world) onAnotherComputer() *world {
	w.store.Memory, w.computer.home = store.NewMemory(), w.t.TempDir()
	w.t.Setenv("HOME", w.computer.home)
	w.t.Setenv("USERPROFILE", w.computer.home)
	return w
}

// shape returns what connections are, without what is another one on each computer: the ids, the times and the forms of the passwords.
func (w *world) shape() map[string]string {
	w.t.Helper()
	all := w.stored()
	names := map[string]string{wire.LocalID: "here"}
	for _, c := range all {
		label := c.Label
		if label = strings.TrimSuffix(label, " (2)"); label == "NAS" {
			label += " at " + c.Options["host"]
		}
		names[c.ID] = label
	}
	shapes := map[string]string{}
	for _, c := range all {
		options := maps.Clone(c.Options)
		delete(options, "token")
		for name, value := range options {
			switch {
			case name == "jump":
				options[name] = names[value]
			case name == "key_file":
				options[name] = "~" + strings.TrimPrefix(strings.TrimPrefix(value, "~"), filepath.ToSlash(w.computer.home))
			case strings.HasPrefix(name, "pass"):
				options[name] = "is there"
			}
		}
		var on []string
		for _, r := range c.BuildsOn {
			on = append(on, names[r.Connection]+": "+strings.TrimPrefix(r.Path, strings.TrimPrefix(filepath.ToSlash(w.computer.home), "/")))
		}
		text, err := json.Marshal([]any{c.Type, c.Root, c.Start, c.Groups, c.Note, options, on})
		if err != nil {
			w.t.Fatal(err)
		}
		shapes[names[c.ID]] = string(text)
	}
	return shapes
}

func TestExportOfUsersAndPaths(t *testing.T) {
	w := newWorld(t)
	w.add(
		store.Connection{ID: "c_a", Label: "a", Type: "sftp", Root: "/home/anna", Options: map[string]string{"host": "a.example", "user": "anna", "key_file": "/etc/keys/id", "server_command": "sudo x"}},
		store.Connection{ID: "c_b", Label: "b", Type: "webdav", Options: map[string]string{"url": "https://b.example/dav/files/Anna", "user": "anna", "pass": w.hidden("x")}, Details: store.Details{Note: "secret"}},
		store.Connection{ID: "c_c", Label: "c", Type: "sftp", Options: map[string]string{"host": "c.example", "user": "anna", "pass": w.hidden("x")}},
	)
	e := w.export(wire.NewExport{Connections: []string{"c_a", "c_b", "c_c"}})
	if !slices.Equal(e.StillNamed, []string{"a", "b"}) || strings.Contains(e.File, `"user": "anna"`) || strings.Contains(e.File, "secret") {
		t.Errorf("still named %q in\n%s", e.StillNamed, e.File)
	}
	var left []string
	for _, n := range e.LeftOut {
		left = append(left, n.Connection+" "+n.Field)
	}
	if !slices.Equal(left, []string{"a key_file", "a server_command", "b "}) || strings.Contains(e.File, "/etc/keys") || strings.Contains(e.File, "sudo") {
		t.Errorf("left out %q of\n%s", left, e.File)
	}
	// Whose files are shown, and what stands in the variables for the commands at a server.
	w.add(store.Connection{ID: "c_box", Label: "box", Type: "box", Options: map[string]string{"owned_by": "anna@example.com"}},
		store.Connection{ID: "c_env", Label: "env", Type: "sftp", Options: map[string]string{"host": "e.example", "set_env": "VAULT_TOKEN=hvs.TOPSECRET"}})
	if e := w.export(wire.NewExport{Connections: []string{"c_box", "c_env"}}); strings.Contains(e.File, "anna@") || strings.Contains(e.File, "TOPSECRET") || len(e.LeftOut) != 1 || e.LeftOut[0].Field != "set_env" {
		t.Errorf("left out %+v of\n%s", e.LeftOut, e.File)
	}
	// The name can also stand in an address only, and then in a folder of the same one.
	w.add(store.Connection{ID: "c_web", Label: "web", Type: "http", Options: map[string]string{"url": "https://anna:x@h.example/home/anna"}},
		store.Connection{ID: "c_web2", Label: "web2", Type: "http", Options: map[string]string{"url": "https://anna:x@h.example/home"}})
	if e := w.export(wire.NewExport{Connections: []string{"c_web", "c_web2"}}); !slices.Equal(e.StillNamed, []string{"web"}) {
		t.Errorf("still named %q in\n%s", e.StillNamed, e.File)
	} else if text := noteOf(entryIn(t, w.from(wire.NewImport{Data: encoded(e.File)}), "web"), "the whole address"); !strings.Contains(text, "a user name") {
		t.Errorf("it says only %q about the address", text)
	}
	// If nobody can tell where a password ends, nothing of the address is there, and nothing behind a mark that can begin a signature.
	// Nothing says whether the word in front of a server is a name or a token.
	for value, want := range map[string]string{"https://SECRET@h.example/x": "https://h.example/x", "https://anna:TOP/SECRET@h.example/x": "", "https://h.example/x#SECRET": "https://h.example/x", "https://h.example/x?SECRET": "https://h.example/x"} {
		c := store.Connection{ID: "c_url " + value, Label: "url", Type: "webdav", Options: map[string]string{"url": value}}
		w.add(c)
		if e := w.export(wire.NewExport{Connections: []string{c.ID}, Users: true}); strings.Contains(e.File, "SECRET") || !strings.Contains(e.File, fmt.Sprintf(`"url": %q`, want)) || !strings.Contains(e.File, `"asks"`) {
			t.Errorf("%s is there as\n%s", value, e.File)
		}
	}
	i := w.from(wire.NewImport{Data: encoded("\xEF\xBB\xBF" + e.File)}) // as an editor of Windows saves it
	// It is there already, as far as anybody can tell without the name of the user.
	if c := entryIn(t, i, "c"); !slices.Equal(c.Needs, []string{"pass", "user"}) || c.State != wire.ImportKnown || c.SameAs != "c_c" {
		t.Errorf("got %+v", c)
	}

	service := w.Connections.(*connection.Service)
	for name, test := range map[string]struct {
		ids  []string
		code wire.Code
	}{"none": {nil, wire.CodeBadRequest}, "the built-in one": {[]string{wire.LocalID}, wire.CodeBadRequest}, "one that is not there": {[]string{"c_a", "c_x"}, wire.CodeNotFound}} {
		if e, err := service.Export(wire.NewExport{Connections: test.ids}); wire.CodeOf(err) != test.code || e.File != "" {
			t.Errorf("%s: %+v, %v", name, e, err)
		}
	}
	if e := w.export(wire.NewExport{Connections: []string{"c_c", "c_c"}}); len(e.Names) != 1 {
		t.Errorf("one that is named twice is there %d times", len(e.Names))
	}
}

// A server that only leads to others can be all that a file has.
func TestFileWithOnlyAWay(t *testing.T) {
	w := newWorld(t)
	w.add(store.Connection{ID: "c_gate", Label: "Gate", Type: "ssh", Options: map[string]string{"host": "gate.example", "user": "anna", "pass": w.hidden("one")}})
	e := w.export(wire.NewExport{Connections: []string{"c_gate"}, Users: true})
	wantState(t, "Gate", entryIn(t, w.onAnotherComputer().from(wire.NewImport{Data: encoded(e.File)}), "Gate"), wire.ImportNeeds, "pass")
}

// Two people have two folders at one server. In a file without their names, their connections look alike, and what is built on one of them
// must not end up on the other one.
func TestTwoPeopleWithoutTheirNames(t *testing.T) {
	w := newWorld(t)
	w.Connections = connection.New(w.store, withoutDrafts{w.runtime}, catalog.Catalog{}, quiet{})
	at := func(id, label, user string) store.Connection {
		return store.Connection{ID: id, Label: label, Type: "sftp", Options: map[string]string{"host": "nas.example", "user": user, "pass": w.hidden("one")}}
	}
	inner := at("c_inner", "Inner", "root")
	inner.Options["host"], inner.Options["jump"] = "inner.example", "c_b"
	w.add(at("c_a", "Anna", "anna"), at("c_b", "Bob", "bob"), inner,
		store.Connection{ID: "c_v", Label: "Vault", Type: "crypt", Options: map[string]string{"password": w.hidden("two")}, BuildsOn: []wire.Reference{{Connection: "c_b", Path: "vault"}}})
	e := w.export(wire.NewExport{Connections: []string{"c_a", "c_b", "c_v", "c_inner"}})
	for _, isThere := range []bool{false, true} { // the connection of Anna, on the other computer
		w.onAnotherComputer()
		if isThere {
			w.add(at("c_a", "Anna", "anna"))
		}
		i := w.from(wire.NewImport{Data: encoded(e.File)})
		if bob := entryIn(t, i, "Bob"); bob.State != wire.ImportNeeds || noteOf(bob, "It is the same as") != "" {
			t.Errorf("Bob: %+v", bob)
		}
		saved, err := w.take(i, wire.ChosenEntry{Key: "Vault", Secrets: map[string]string{"password": "two"}}, wire.ChosenEntry{Key: "Inner", Secrets: map[string]string{"user": "root", "pass": "x"}},
			wire.ChosenEntry{Key: "Bob", Secrets: map[string]string{"user": "bob", "pass": "one"}})
		if err != nil {
			t.Fatal(err)
		}
		if on, over := saved["Vault"].BuildsOn, saved["Inner"].Jump(); len(on) != 1 || on[0].Connection != saved["Bob"].ID || over != saved["Bob"].ID {
			t.Errorf("Anna is there: %v. The folder is on %+v and the server behind %s, and Bob is %s", isThere, on, over, saved["Bob"].ID)
		}
	}
}

// Nobody knows where an address leads that somebody has to enter.
func TestMissingAddressIsNoOther(t *testing.T) {
	w := newWorld(t)
	w.add(store.Connection{ID: "c_a", Label: "Files", Type: "webdav", Options: map[string]string{"url": "https://a.example/x", "user": "me", "pass": w.hidden("one")}})
	i := w.from(wire.NewImport{Data: encoded(`{"filebridge": "connections", "version": 1, "connections": [
		{"key": "b", "label": "Files", "type": "webdav", "options": {"url": "https://b.example/x", "user": "me"}, "asks": ["pass", "url"]}]}`)})
	wantState(t, "b", entryIn(t, i, "b"), wire.ImportNeeds, "pass", "url")
}

// A file can name anything as the way to a server. What filebridge refuses is said before somebody chooses it, or nothing at all could be saved.
func TestWaysInAnExportedFile(t *testing.T) {
	w := newWorld(t)
	entry := func(key, typ, through, options string) string {
		return fmt.Sprintf(`{"key": %q, "label": %q, "type": %q, "through": %q, "options": {"host": "%s.example", "user": "me", "tls": "true"%s}, "asks": ["pass"]}`,
			key, key, typ, through, strings.ReplaceAll(key, " ", "-"), options)
	}
	all := []string{entry("ftp", "ftp", "", ""), entry("over ftp", "sftp", "ftp", ""), entry("s1", "ssh", "", ""), entry("ftp over s1", "ftp", "s1", ""), entry("proxy", "sftp", "s1", `, "socks_proxy": "p.example:1"`),
		`{"key": "asks", "label": "asks", "type": "sftp", "through": "s1", "options": {"host": "a.example", "user": "me"}, "asks": ["pass", "http_proxy"]}`,
		`{"key": "odd", "label": "odd", "type": "sftp", "options": {"host": "o.example", "user": "me"}, "asks": ["pass", "jump", "ssh", "server_command", "known_hosts_file", "key_file"]}`}
	for n := 2; n <= 12; n++ {
		all = append(all, entry(fmt.Sprintf("s%d", n), "ssh", fmt.Sprintf("s%d", n-1), ""))
	}
	i := w.from(wire.NewImport{Data: encoded(`{"filebridge": "connections", "version": 1, "connections": [` + strings.Join(all, ",") + `]}`)})
	var blocked []string
	var chosen []wire.ChosenEntry
	for _, e := range i.Entries {
		if e.State == wire.ImportBlocked {
			blocked = append(blocked, e.Key)
			continue
		}
		wantState(t, e.Key, e, wire.ImportNeeds, "pass")
		chosen = append(chosen, wire.ChosenEntry{Key: e.Key, Secrets: map[string]string{"pass": "x"}})
	}
	if want := []string{"over ftp", "ftp over s1", "proxy", "asks", "s12"}; !slices.Equal(blocked, want) {
		t.Errorf("blocked %q, want %q", blocked, want)
	}
	if saved, err := w.take(i, chosen...); err != nil || len(saved) != len(chosen) {
		t.Errorf("%d of %d were saved, %v", len(saved), len(chosen), err)
	}
}

// Each entry keeps the servers on its way and their users. A file of 1 MiB with long ones had 500 MB of them, for as long as its preview lived.
func TestLongWays(t *testing.T) {
	w := newWorld(t)
	const all = 1000
	for name, test := range map[string]struct {
		host, user string
		isChain    bool
	}{"one behind the other": {"a.example", strings.Repeat("u", 900), true}, "a user": {"a.example", strings.Repeat("u", 500_000), false}, "a server": {strings.Repeat("h", 500_000), "u", false}} {
		file := exported.File{Filebridge: "connections", Version: exported.Version}
		for i := range all {
			c := exported.Connection{Key: fmt.Sprint(i), Type: "ssh", Options: map[string]string{"host": test.host, "user": test.user}, Asks: []string{"pass"}}
			if i > 0 {
				if c.Through = "0"; test.isChain {
					c.Through = fmt.Sprint(i - 1)
				} else {
					c.Options = map[string]string{"host": "b.example", "user": "me"}
				}
			}
			file.Connections = append(file.Connections, c)
		}
		text, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		i := w.from(wire.NewImport{Data: encoded(string(text))})
		p, err := w.find(i.ID)
		if err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, e := range p.entries {
			size += len(e.at.address) + len(e.at.account)
		}
		if len(i.Entries) != all || size > 8<<20 {
			t.Errorf("%s: %d entries have %d bytes of ways", name, len(i.Entries), size)
		}
	}
}

// A thousand sites can be in one folder with a very long name. Each of them went through all of it several times, for many seconds.
func TestLongFolder(t *testing.T) {
	w := newWorld(t)
	var b strings.Builder
	b.WriteString("<FileZilla3><Servers>")
	for range 19 {
		b.WriteString("<Folder>" + strings.Repeat("ü", 22_500))
	}
	for i := range 1000 {
		fmt.Fprintf(&b, "<Server><Host>a%d.example</Host><Protocol>1</Protocol><User>u</User></Server>", i)
	}
	b.WriteString(strings.Repeat("</Folder>", 19) + "</Servers></FileZilla3>")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	i := w.from(wire.NewImport{Data: encoded(b.String())})
	runtime.ReadMemStats(&after)
	if made := (after.TotalAlloc - before.TotalAlloc) >> 20; len(i.Entries) != 1000 || made > 1000 {
		t.Errorf("%d entries, and %d MiB were made for them", len(i.Entries), made)
	}
}

// Such a file can come from a stranger, or from a newer version.
func TestReadOfExportedFiles(t *testing.T) {
	file := func(version int, connections string) string {
		return fmt.Sprintf(`{"filebridge": "connections", "version": %d, "connections": [%s]}`, version, connections)
	}
	w := newWorld(t)
	for name, test := range map[string]struct{ data, message string }{
		"a newer version": {file(2, ""), "a newer version of filebridge"},
		"cut off":         {file(1, `{"key": "TOPSECRET`), "line 1"},
		"another type":    {file(1, "\n\n7"), "line 3"},
		"something else":  {`{"filebridge": "settings", "version": 1}`, "this is not a file of filebridge"},
		"no version":      {`{"filebridge": "connections"}`, "this is not a file of filebridge"},
	} {
		if _, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportFilebridge, Data: encoded(test.data)}); wire.CodeOf(err) != wire.CodeFileInvalid ||
			!strings.Contains(err.Error(), test.message) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// What would run something, trust a server or be public stays out, as from any other file.
	i := w.from(wire.NewImport{Data: encoded(file(1, `
		{"key": "runs", "label": "runs", "type": "sftp", "options": {"host": "a.example", "user": "me", "ssh": "touch /tmp/x"}, "asks": ["pass"]},
		{"key": "left", "label": "left", "type": "sftp", "options": {"host": "a.example", "user": "me", "server_command": "rm -rf ~", "host_keys": "x", "known_hosts_file": "/x", "jump": "c_nas"}, "asks": ["pass"]},
		{"key": "public", "label": "public", "type": "s3", "options": {"provider": "AWS", "acl": "public-read"}},
		{"key": "circle", "label": "circle", "type": "alias", "built_on": [{"connection": "circle", "path": "a"}]},
		{"key": "lost", "label": "lost", "type": "sftp", "options": {"host": "a.example", "user": "me"}, "through": "nobody"},
		{"key": "open", "label": "open", "type": "webdav", "options": {"url": "http://a.example"}},
		{"key": "start", "label": "start", "type": "sftp", "root": "/", "start": "../../etc", "options": {"host": "a.example", "user": "me"}, "asks": ["pass"]},
		{"key": "left", "label": "twice", "type": "sftp"},
		{"key": "", "label": "no key", "type": "sftp"}`))})
	for key, want := range map[string]wire.ImportState{"runs": wire.ImportBlocked, "left": wire.ImportNeeds, "public": wire.ImportReady, "circle": wire.ImportBlocked, "lost": wire.ImportBlocked, "open": wire.ImportBlocked, "start": wire.ImportNeeds} {
		e := entryIn(t, i, key)
		if e.State != want {
			t.Errorf("%s: %s, want %s; %+v", key, e.State, want, e.Notes)
		}
		if e.Start != "" {
			t.Errorf("%s begins in %q", key, e.Start)
		}
		for _, name := range []string{"server_command", "host_keys", "known_hosts_file", "jump", "acl"} {
			if _, isThere := e.Options[name]; isThere {
				t.Errorf("%s has %s", key, name)
			}
		}
	}
	if len(i.Entries) != 7 || len(i.Warnings) != 2 {
		t.Errorf("%d entries, warnings %q", len(i.Entries), i.Warnings)
	}
}

func FuzzReadExported(f *testing.F) {
	f.Add([]byte(`{"filebridge": "connections", "version": 1, "connections": [{"key": "a", "type": "sftp", "options": {"host": "a", "socks_proxy": "a@b"}, "asks": ["pass", "socks_proxy"], "through": "b", "built_on": [{"connection": "b", "path": "~/x"}]}]}`))
	f.Add([]byte("\xef\xbb\xbf{\"filebridge\":\"connections\",\"version\":1}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		all, _, err := exported.Read(data, "/home/me")
		if err != nil && all != nil {
			t.Fatalf("%+v, %v", all, err)
		}
		for i := range all {
			all[i].Start = "" // the service looks at it, because there it can say why it does not come
		}
		foundtest.Check(t, all)
	})
}
