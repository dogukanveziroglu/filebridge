package connection

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/exported"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Most tests of the export are in internal/imports, which can read what it writes.

func TestAddressesInAnExport(t *testing.T) {
	const cloud = "https://cloud.example/remote.php/dav/files/anna@example.com"
	for _, test := range []struct {
		name, value       string
		with, without     string // the names of the users
		isWhole, isStable bool   // whether nothing is missing with the names, and without them
	}{
		{"url", "https://nas.example/dav", "https://nas.example/dav", "https://nas.example/dav", true, true},
		{"url", cloud, cloud, cloud, true, true}, // the name is in the path, and the answer says that
		{"url", cloud + "/a@b", cloud + "/a@b", cloud + "/a@b", true, true},
		{"url", "https://anna:SECRET@nas.example:8443/dav", "https://anna@nas.example:8443/dav", "https://nas.example:8443/dav", false, false},
		{"url", "https://TOKEN@nas.example/a@b", "https://nas.example/a@b", "https://nas.example/a@b", false, false}, // it can also be a name
		{"url", "https://nas.example/list?key=SECRET", "https://nas.example/list", "https://nas.example/list", false, false},
		{"url", "https://anna:SECRET/x@nas.example/", "", "", false, false}, // nobody can tell where the password ends
		{"endpoint", "s3.example:9000", "s3.example:9000", "s3.example:9000", true, true},
		{"socks_proxy", "anna:SECRET@proxy.example:1080", "anna@proxy.example:1080", "proxy.example:1080", false, false},
		{"socks_proxy", "anna:SE@CRET@proxy.example:1080", "", "", false, false},
		{"socks_proxy", "anna@proxy.example:1080", "anna@proxy.example:1080", "proxy.example:1080", true, false},
	} {
		for users, want := range map[bool]string{true: test.with, false: test.without} {
			got, whole := bareAddress(test.name, test.value, users)
			if got != want || whole != map[bool]bool{true: test.isWhole, false: test.isStable}[users] {
				t.Errorf("%s, with the users %t: got %q, %t, want %q", test.value, users, got, whole, want)
			}
		}
	}
}

// Nobody has to read about a command that rclone has found out by itself, only about one that somebody has chosen.
func TestCommandsInAnExport(t *testing.T) {
	s, _ := newService()
	for value, isNamed := range map[string]bool{"none": false, "md5sum": false, "/opt/mine --md5": true} {
		e := exporting{Service: s}
		got := e.connection(store.Connection{Label: "NAS", Type: "sftp", Options: map[string]string{"md5sum_command": value}})
		if _, has := got.Options["md5sum_command"]; has || len(e.answer.LeftOut) == 1 != isNamed {
			t.Errorf("%s: %v, left out: %+v", value, got.Options, e.answer.LeftOut)
		}
	}
}

func TestWhoIsStillNamed(t *testing.T) {
	s, _ := newService()
	for user, places := range map[string]map[string]bool{
		"anna": {"/home/anna": true, "/srv/Annas files": true, "/srv": false},
		"me":   {"/home": false, "/home/me/x": true, "ME": true}, // a short name is a part of many words
	} {
		for place, want := range places {
			e := exporting{Service: s}
			e.look(store.Connection{Label: "x", Options: map[string]string{"user": user}}, exported.Connection{Root: place})
			if got := len(e.answer.StillNamed) == 1; got != want {
				t.Errorf("%s in %s: %t", user, place, got)
			}
		}
	}
	if _, err := s.Export(wire.NewExport{}); err == nil {
		t.Error("nothing was exported")
	}
}
