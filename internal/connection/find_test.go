package connection

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// upper is a rclone that writes all names in capitals, so that a test sees where paths are turned.
type upper struct{}

func (upper) FromServer(typ, path string) string { return typ + "<" + path }
func (upper) ToServer(_, path string) string     { return strings.ToLower(path) }

// forms knows who signs in to an SSH server if a connection does not say so.
type forms struct{ *fake }

func (forms) Provider(typ string) (wire.Provider, error) {
	if typ != "sftp" {
		return wire.Provider{}, wire.Errorf(wire.CodeNotFound, "no provider %q", typ)
	}
	return wire.Provider{Type: typ, Fields: []wire.Field{
		{Name: "host", Class: "plain"}, {Name: "user", Class: "plain", Default: "me"}, {Name: "pass", Class: "secret"},
	}}, nil
}

func withSaved(t *testing.T, saved ...store.Connection) (*Service, *fake) {
	t.Helper()
	s, f := newService()
	s.catalog = forms{f}
	for _, c := range saved {
		if err := f.Store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	return s, f
}

func sftpAt(id, label, user, root string) store.Connection {
	return store.Connection{ID: id, Label: label, Type: "sftp", Root: root, Options: map[string]string{"host": "nas.example", "user": user, "pass": secret}}
}

func TestAddress(t *testing.T) {
	jumping := sftpAt("c_gate", "Gate", "", "")
	jumping.Type = onlyAWay
	s, f := withSaved(t,
		sftpAt("c_anna", "NAS", "anna", "/"), sftpAt("c_photos", "Photos", "anna", "/srv/photos"), sftpAt("c_bob", "Bob", "bob", "/srv"),
		sftpAt("c_me", "Mine", "", "docs"), sftpAt("c_two", "nas", "bob", "music"), sftpAt("c_two2", "nas", "bob", "films"),
		sftpAt("c_colon", "nas: music", "x", "/x"), sftpAt("c_host", "nas.example", "y", "/y"), jumping,
		sftpAt("c_umlaut", "Bücher", "z", "/z"),
	)
	s.Names = upper{}
	home, _ := s.homeFolder()
	for _, test := range []struct {
		text    string
		matches string // or the code of an error
		others  string
		new     string // the types, the root and the folder
	}{
		{"sftp://anna@nas.example/srv/photos/2026", "c_photos:sftp<2026", "", "sftp / sftp<srv/photos/2026"},
		{"sftp://anna@nas.example/srv/music", "c_anna:sftp<srv/music", "", "sftp / sftp<srv/music"},
		{"sftp://nas.example/srv/music", "c_bob:sftp<music c_anna:sftp<srv/music", "", "sftp / sftp<srv/music"}, // two users can see two places
		{"sftp://bob@nas.example/etc", "", "c_bob c_two c_two2", "sftp / sftp<etc"},
		{"sftp://me@nas.example/~/docs/x", "c_me:sftp<x", "", "sftp  sftp<docs/x"},
		{"sftp://carl@nas.example/x", "", "", "sftp / sftp<x"},
		{"sftp://nas.example:2222/x", "", "", "sftp / sftp<x"},
		// A name comes first where no scheme is.
		{"NAS:srv/x/", "c_anna:srv/x", "", ""},
		{"c_photos:x", "c_photos:x", "", ""},
		{"c_photos", "c_photos:", "", "sftp  sftp<"},
		{"nas:x", "c_two:x c_two2:x", "", ""},
		{"nas: music:x", "c_two: music:x c_two2: music:x c_colon:x", "", ""},
		{"nas.example:2222", "c_host:2222", "", "sftp  sftp<"},
		{"nas.example", "c_host:", "", "sftp  sftp<"},
		{"Bu\u0308cher:Größe", "c_umlaut:Größe", "", ""},
		{"NAS:../x", "c_anna:../x", "", ""}, // no other place is refused for it, and this one is refused when it opens
		{"Gate:x", string(wire.CodeBadRequest), "", ""},
		{"Nobody:x", string(wire.CodeNotFound), "", ""},
		// What stands behind the name can be a password, and the name that of a user. An ID is none.
		{"Bob:geheim@other.example", string(wire.CodeOptionInvalid), "", ""}, {"Bob:ge/heim@other.example", string(wire.CodeOptionInvalid), "", ""},
		{"Bob:geheim@other.example/x", string(wire.CodeOptionInvalid), "", ""}, {"local:geheim@other.example", string(wire.CodeOptionInvalid), "", ""},
		{"c_bob:docs/a@b", "c_bob:docs/a@b", "", ""}, {"Bob:geheim/@other.example", string(wire.CodeOptionInvalid), "", ""},
		{"Bob:@home", "c_bob:@home", "", "sftp  sftp<"}, {"Bob:docs", "c_bob:docs", "", ""},
		// This computer.
		{"local:etc", "local:etc", "", ""}, {"file:///etc/x", "local:local<etc/x", "", ""}, {"/etc", "local:local<etc", "", ""},
		{"~/x", "local:local<" + home + "/x", "", ""}, {"~", "local:local<" + home, "", ""},
		// Nobody could save this one.
		{"http://nas.example/x", string(wire.CodeOptionDenied), "", ""}, {"dav://localhost:8080/x", "", "", "webdav  webdav<"},
		{"sftp://nas.example/../x", string(wire.CodeOptionInvalid), "", ""},
	} {
		if strings.HasPrefix(test.text, "~") && runtime.GOOS == "windows" {
			continue // the home folder is on a drive there, see TestAddressOnADrive
		}
		got, err := s.Address(wire.TypedAddress{Address: test.text})
		var matches []string
		for _, m := range got.Matches {
			matches = append(matches, m.Connection+":"+m.Path)
		}
		what, others, now := strings.Join(matches, " "), strings.Join(got.OtherRoot, " "), ""
		if err != nil {
			what = string(wire.CodeOf(err))
		}
		if strings.Contains(fmt.Sprint(got, err), "heim") {
			t.Errorf("%q: the password is in the answer: %+v, %v", test.text, got, err)
		}
		if len(got.Types) > 0 {
			now = strings.Join(got.Types, "|") + " " + got.Root + " " + got.Start
		}
		if what != test.matches || others != test.others || now != test.new {
			t.Errorf("%q: got %q, %q, %q, %v; want %q, %q, %q", test.text, what, others, now, err, test.matches, test.others, test.new)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("reading an address has done more than reading: %q", f.calls)
	}
}

// A command needs the connection in which the place is a folder, also if somebody has added one that begins there.
func TestAddressForACommand(t *testing.T) {
	jump := sftpAt("c_jump", "Inner", "anna", "/srv")
	jump.Options[jumpOption] = "c_bob"
	bucket := func(id, key, root string) store.Connection {
		return store.Connection{ID: id, Label: id, Type: "s3", Root: root, Options: map[string]string{"provider": "Other", "endpoint": "https://s3.example", "access_key_id": key}}
	}
	s, _ := withSaved(t,
		sftpAt("c_photos", "Photos", "anna", "/srv/photos"), sftpAt("c_anna", "NAS", "anna", "/"), sftpAt("c_srv", "Srv", "anna", "/srv"), sftpAt("c_bob", "Bob", "bob", "/srv"), jump,
		bucket("c_one", "K1", ""), bucket("c_one2", "K1", "photos"), bucket("c_two", "K2", "photos/2026"),
	)
	for text, want := range map[string][2]string{ // the highest, and the closest
		"sftp://anna@nas.example/srv/photos": {"c_jump:photos c_anna:srv/photos", "c_jump:photos c_photos:"},
		"sftp://nas.example/srv/photos/x":    {"c_bob:photos/x c_jump:photos/x c_anna:srv/photos/x", "c_bob:photos/x c_jump:photos/x c_photos:x"},
		// The bucket of another customer can have the same name, and only the key tells them apart.
		"s3://s3.example:443/photos/2026/x": {"c_one:photos/2026/x c_two:x", "c_one2:2026/x c_two:x"},
	} {
		for i, highest := range []bool{true, false} {
			got, err := s.Address(wire.TypedAddress{Address: text, Highest: highest})
			var matches []string
			for _, m := range got.Matches {
				matches = append(matches, m.Connection+":"+m.Path)
			}
			if all := strings.Join(matches, " "); err != nil || all != want[i] {
				t.Errorf("%s, %t: got %q, %v; want %q", text, highest, all, err, want[i])
			}
		}
	}
}

// Whoever types an address again gets the connection that it has made, although that has the name of its server.
func TestAddressLeadsBack(t *testing.T) {
	for _, text := range []string{"nas.example", "nas.example:22", "nas.example:2222", "192.0.2.10:2222", "anna@nas.example:2222", "anna@nas.example:x", "sftp://nas.example:2222/x"} {
		s, _ := withSaved(t)
		first, err := s.Address(wire.TypedAddress{Address: text})
		if err != nil {
			t.Fatal(err)
		}
		c := store.Connection{ID: "c_new", Label: first.Label, Type: first.Types[0], Root: first.Root, Start: first.Start, Options: first.Options}
		s, _ = withSaved(t, c)
		got, err := s.Address(wire.TypedAddress{Address: text})
		if err != nil || len(got.Matches) != 1 || got.Matches[0] != (wire.Match{Connection: "c_new", Path: first.Start}) {
			t.Errorf("%s: got %+v, %v", text, got, err)
		}
	}
	// It begins at another folder, which is still no reason to open a folder called 2222.
	c := sftpAt("c_new", "nas.example", "", "/srv")
	c.Options["port"] = "2222"
	s, _ := withSaved(t, c)
	if got, err := s.Address(wire.TypedAddress{Address: "nas.example:2222"}); err != nil || len(got.Matches) != 0 || len(got.OtherRoot) != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

// What a new connection gets from an address, and that no secret comes back.
func TestAddressOfANewConnection(t *testing.T) {
	s, _ := withSaved(t, sftpAt("c_1", "nas.example", "anna", "/"), sftpAt("c_2", "nas.example 2", "anna", "/"))
	for text, want := range map[string]string{
		"sftp://bob:" + secret + "@nas.example:2222/x": "{[] [] [sftp] nas.example 3 / x map[host:nas.example port:2222 user:bob] [password] []}",
		"s3://KEY:" + secret + "@s3.example/photos/a":  "{[] [] [s3] s3.example photos a map[endpoint:https://s3.example provider:Other] [access_key_id password] []}",
		"file://bob:" + secret + "@localhost/x":        "{[{local x}] [] []    map[] [password] []}",
		"s3://photos/a":                                "{[] [] [s3] photos photos a map[provider:AWS] [] []}",
		"davs://[2001:db8::1]:8443/dav/a b/":           "{[] [] [webdav] 2001:db8::1   map[url:https://[2001:db8::1]:8443/dav/a%20b] [] []}",
	} {
		got, err := s.Address(wire.TypedAddress{Address: text})
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%s:\n got %v, %v\nwant %s", text, got, err, want)
		}
	}
	long, err := s.Address(wire.TypedAddress{Address: "sftp://" + strings.Repeat(strings.Repeat("a", 60)+".", 4) + "example"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cleanLabel(long.Label); err != nil {
		t.Errorf("a long name: %v", err)
	}
}

func TestAddressWithoutTheStore(t *testing.T) {
	s, f := newService()
	f.storeErr = errors.New("locked")
	if got, err := s.Address(wire.TypedAddress{Address: "sftp://nas.example"}); err != f.storeErr {
		t.Errorf("got %+v, %v", got, err)
	}
	// Nobody needs a password for this computer.
	if got, err := s.Address(wire.TypedAddress{Address: "file:///etc/x"}); err != nil || len(got.Matches) != 1 || got.Matches[0] != (wire.Match{Connection: wire.LocalID, Path: "etc/x"}) {
		t.Errorf("a folder of this computer: got %+v, %v", got, err)
	}
}

// The address in the view of a connection leads back to the folder where it starts.
func TestAddressOfAConnection(t *testing.T) {
	c := sftpAt("c_1", "NAS", "anna", "/srv")
	c.Start = "Photos"
	inner := sftpAt("c_2", "Inner", "anna", "/srv/Photos")
	inner.Options[jumpOption] = "c_1"
	s, _ := withSaved(t, c, inner)
	s.Names = upper{}
	got, err := s.Get("c_1")
	if err != nil || got.Address != "sftp://anna@nas.example/srv/photos" {
		t.Errorf("got %q, %v", got.Address, err)
	}
	if got, err := s.Get("c_2"); err != nil || got.Address != "" {
		t.Errorf("over another server: got %q, %v", got.Address, err)
	}
	// Behind that one can be another server with the same name, so its deeper root says nothing about the first one.
	if got, err := s.Address(wire.TypedAddress{Address: "sftp://nas.example/srv/Photos/x"}); err != nil || len(got.Matches) != 2 {
		t.Errorf("a server on two ways: got %+v, %v", got, err)
	}
}

// The folder that is shown first can come with a new connection.
func TestCreateWithAStartFolder(t *testing.T) {
	s, f := newService()
	n := wire.NewConnection{Label: "NAS", Type: "test", Root: "/", Start: "srv/photos", Options: map[string]string{"host": "nas.example"}}
	if got, err := s.Create(t.Context(), n); err != nil || got.Start != n.Start {
		t.Errorf("got %+v, %v", got, err)
	}
	n.Type, n.Root = onlyAWay, ""
	_, err := s.Create(t.Context(), n)
	if e := wantCode(t, err, wire.CodeBadRequest); e.Details.Field != "start" {
		t.Errorf("a server without folders: %+v", e)
	}
	f.setup = func(c store.Connection, _ bool) (Setup, error) {
		if c.Start != n.Start {
			t.Errorf("the draft has the folder %q", c.Start)
		}
		return nil, os.ErrClosed
	}
	if _, err := s.CreateDraft(t.Context(), wire.NewDraft{Label: "NAS", Type: "test", Start: n.Start, Options: n.Options}); !errors.Is(err, os.ErrClosed) {
		t.Error(err)
	}
	all, _ := f.Store.Connections()
	_, err = s.CreateDraft(t.Context(), wire.NewDraft{Connection: all[0].ID, Start: "x"})
	wantCode(t, err, wire.CodeBadRequest)
}

// On Windows, a folder of this computer begins with a drive, however somebody writes it. As in a command, that is so also if a connection has
// the name of the drive.
func TestAddressOnADrive(t *testing.T) {
	s, _ := withSaved(t, sftpAt("c_letter", "C", "anna", "/"))
	for _, test := range []struct{ text, withDrives, without string }{
		{`C:\Users\me`, "local:C:/Users/me", `c_letter:\Users\me`},
		{"c:/Users//me/", "local:C:/Users/me", ""},
		{"D:", "local:D:", ""},
		{"file:///D:/a%20b", "local:D:/a b", "local:D:/a b"},
		{`\\?\C:\Users`, "local:C:/Users", ""},
	} {
		for hasDrives, want := range map[bool]string{true: test.withDrives, false: test.without} {
			if s.HasDrives = hasDrives; want == "" {
				continue
			}
			found, err := s.Address(wire.TypedAddress{Address: test.text})
			if err != nil || len(found.Matches) != 1 || found.Matches[0].Connection+":"+found.Matches[0].Path != want {
				t.Errorf("%s with drives %v: got %+v, %v; want %s", test.text, hasDrives, found.Matches, err, want)
			}
		}
	}
	s.HasDrives = true
	for home, isKnown := range map[string]bool{"": false, `\\server\homes\me`: false, "/C:/Users/me": true, `C:\Users\me`: true} { // the last one is for Windows
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		for text, want := range map[string]string{"~": "C:/Users/me", "~/docs": "C:/Users/me/docs"} {
			found, err := s.Address(wire.TypedAddress{Address: text})
			switch {
			case isKnown && filepath.IsAbs(home) && (err != nil || len(found.Matches) != 1 || found.Matches[0].Path != want):
				t.Errorf("%s with the home folder %s: %+v, %v", text, home, found, err)
			case !isKnown && (wire.CodeOf(err) != wire.CodeNotFound || !strings.Contains(err.Error(), "leads nowhere")):
				t.Errorf("%s with the home folder %q: %+v, %v; want an error", text, home, found, err)
			}
		}
	}
	if found, err := s.Address(wire.TypedAddress{Address: `C:\Users\..\me`}); wire.CodeOf(err) != wire.CodeOptionInvalid {
		t.Errorf("the folder above: %+v, %v", found, err)
	}
}
