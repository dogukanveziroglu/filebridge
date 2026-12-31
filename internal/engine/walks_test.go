package engine

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/walk"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestWalksStayOut(t *testing.T) {
	d := newDisk(t)
	outside := map[string]string{"a place of the engine": d.places[0], "its real folder": filepath.Join(d.home, "dotfiles", "filebridge", "below"), "a link to it": filepath.Join(d.folder, "link to config")}
	if runtime.GOOS == "linux" {
		outside["the processes"] = "/proc"
		outside["one of them"] = "/proc/self/fd"
		link := filepath.Join(d.home, "link to the processes")
		if err := os.Symlink("/proc", link); err != nil {
			t.Fatal(err)
		}
		outside["a link to them"] = link
	}
	for name, path := range outside {
		if _, err := (walked{through: d.through()}).List(t.Context(), at(path)); !errors.As(err, new(walk.LeftOut)) || wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, path := range []string{d.home, filepath.Join(d.folder, "docs"), filepath.Dir(d.keyFile), "/"} {
		if _, err := (walked{through: d.through()}).List(t.Context(), at(path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	l := d.through()
	d.files.files = d.passed // nobody is behind that server
	if _, err := (walked{through: l}).List(t.Context(), wire.Location{Connection: "c_server", Path: "proc"}); err != nil {
		t.Errorf("a server: %v", err)
	}
}

// The server of a network drive is off. Each of its folders would hold one of the few lists of this computer.
func TestWalkAtADeadDisk(t *testing.T) {
	d := newDisk(t)
	docs := at(filepath.Join(d.folder, "docs"))
	if _, err := (walked{through: d.through()}).List(t.Context(), docs); err != nil {
		t.Fatal(err)
	}
	silence := make(chan struct{})
	t.Cleanup(func() { close(silence) })
	d.files.patience = time.Millisecond
	d.files.places = func() []string {
		<-silence
		return d.places
	}
	answer := make(chan error, 1)
	go func() {
		_, err := (walked{through: d.through()}).List(t.Context(), docs)
		answer <- err
	}()
	select {
	case err := <-answer:
		if wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("got %v", err)
		}
	case <-time.After(time.Minute):
		t.Error("the walk waits for the disk")
	}
}

// A walk ends if the connection leads to other files meanwhile, and goes on after everything else that somebody changes.
func TestWhereAWalkLeads(t *testing.T) {
	d := newDisk(t)
	for _, c := range []store.Connection{
		{ID: "c_gate", Type: "ssh", Options: map[string]string{"host": "gate"}},
		{ID: "c_nas", Type: "sftp", Root: "/srv", Options: map[string]string{"host": "nas.example.org", "user": "me", "pass": "x", "jump": "c_gate"}},
		{ID: "c_secret", Type: "crypt", Options: map[string]string{"remote": "c_nas:secret", "password": "y"}},
		{ID: "c_vault", Type: "crypt", BuildsOn: []wire.Reference{reference("", "c_nas", "vault")}, Options: map[string]string{"password": "y"}},
		{ID: "c_side", Type: "combine", BuildsOn: []wire.Reference{reference("home", wire.LocalID, "home"), reference("vault", "c_vault", "photos")}},
		{ID: "c_dav", Type: "webdav", Options: map[string]string{"url": "https://dav.example.org/files"}},
		{ID: "c_drive", Type: "onedrive", Options: map[string]string{"token": "{}"}},
		{ID: "c_jotta", Type: "jottacloud", Options: map[string]string{"device": "Jotta", "mountpoint": "Archive"}},
		{ID: "c_zoho", Type: "zoho", Options: map[string]string{"root_folder_id": "one"}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	files := walked{d.through(), connection.New(d.connections, runtimeOf{d.runtime}, catalog.Catalog{}, quiet{}), nil}
	const all = "c_secret c_dav c_drive c_jotta c_zoho"
	follow := func() (isSame func() bool) {
		var each []func() (bool, error)
		for id := range strings.FieldsSeq(all) {
			one, err := files.Follow(id)
			if err != nil {
				t.Fatal(err)
			}
			each = append(each, one)
		}
		return func() bool {
			same := true
			for _, one := range each {
				is, err := one()
				if err != nil {
					t.Fatal(err)
				}
				same = same && is
			}
			return same
		}
	}
	fromTheBeginning := follow()
	hasMoved := false
	for _, test := range []struct {
		connection, name, value string // without a name, the value is the root
		isMoved                 bool
	}{
		{"c_nas", "pass", "z", false}, {"c_nas", "key_file", "/home/me/key", false}, {"c_nas", "concurrency", "2", false}, {"c_gate", "pass", "z", false},
		// The same server in another way of writing.
		{"c_nas", "port", "22", false}, {"c_nas", "host", "NAS.example.org", false}, {"c_dav", "url", "https://DAV.example.org:443/files", false},
		{"c_drive", "drive_id", "written by rclone at the first list", false}, {"c_drive", "drive_id", "b!team", true},
		{"c_jotta", "mountpoint", "Sync", true}, {"c_zoho", "root_folder_id", "two", true},
		{"c_nas", "", "/other", true}, {"c_nas", "host", "nas2", true}, {"c_nas", "port", "2222", true}, {"c_nas", "port", "", true}, {"c_nas", "user", "you", true},
		{"c_gate", "host", "gate2", true}, {"c_secret", "", "docs", true}, {"c_drive", "root_folder_id", "a", true}, {"c_dav", "url", "https://dav.example.org/others", true},
	} {
		isSame := follow()
		isSameThroughLenses, err := files.Follow("c_side")
		if err != nil {
			t.Fatal(err)
		}
		err = d.connections.Edit(test.connection, nil, func(c *store.Connection) error {
			if test.name == "" {
				c.Root = test.value
			} else {
				c.Options[test.name] = test.value
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if isSame() == test.isMoved {
			t.Errorf("%+v: it counts as the same place: %v", test, test.isMoved)
		}
		isBelow := test.connection == "c_nas" || test.connection == "c_gate"
		if is, err := isSameThroughLenses(); err != nil || is == (test.isMoved && isBelow) {
			t.Errorf("%+v: through lenses, it counts as the same place: %v, %v", test, is, err)
		}
		// What rclone has written since the beginning of a walk counts for it too.
		if hasMoved = hasMoved || test.isMoved; fromTheBeginning() == hasMoved {
			t.Errorf("%+v: since the beginning, it counts as the same place: %v", test, hasMoved)
		}
	}
	if _, err := files.Follow("c_gone"); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that is gone: %v", err)
	}
	here, err := files.Follow(wire.LocalID)
	if err != nil {
		t.Fatal(err)
	}
	if is, err := here(); !is || err != nil {
		t.Errorf("this computer: %v, %v", is, err)
	}
}

func TestFileSystemsOfTheSystem(t *testing.T) {
	all := []mount{{at: "/", kind: "ext4"}, {at: "/proc", kind: "proc"}, {at: "/sys", kind: "sysfs"}, {at: "/data", kind: "proc"}, {at: "/data", kind: "xfs"}, {at: "/proc/disk", kind: "ext4"}}
	for path, want := range map[string]bool{"/": false, "/home": false, "/proc": true, "/proc/1/fd": true, "/processes": false, "/sys/fs": true, "/data/a": false, "/proc/disk/a": false} {
		if got := isOfSystem(all, path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	if isOfSystem(nil, "/proc") {
		t.Error("a computer without a table of mounts")
	}
	if runtime.GOOS == "linux" && !slices.ContainsFunc(mounts(), func(m mount) bool { return m.at == "/proc" && m.kind == "proc" }) {
		t.Errorf("/proc is not in %+v", mounts())
	}
}

// A walk through 100,000 folders does not read the table of the mounts 100,000 times, and still hears of a new one.
func TestMountTable(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("there is no such table")
	}
	table := &mountTable{}
	first, second := table.get(), table.get()
	if len(first) == 0 || &first[0] != &second[0] {
		t.Errorf("the table with %d mounts was read twice", len(first))
	}
	table.read = table.read.Add(-time.Second)
	if third := table.get(); len(third) == 0 || &third[0] == &first[0] {
		t.Errorf("after a second, the table with %d mounts is still the old one", len(third))
	}
}

func TestStoresOfWalks(t *testing.T) {
	d := newDisk(t)
	for _, c := range []store.Connection{
		{ID: "c_b2", Type: "b2"},
		{ID: "c_secret", Type: "crypt", Options: map[string]string{"remote": "c_b2:bucket/secret"}},
		{ID: "c_union", Type: "union", Options: map[string]string{"upstreams": "c_server:docs c_secret:"}},
		{ID: "c_combine", Type: "combine", Options: map[string]string{"upstreams": "home=c_server: cloud=c_secret:"}},
		{ID: "c_plain", Type: "union", Options: map[string]string{"upstreams": "c_server:a c_server:b"}},
		{ID: "c_circle", Type: "alias", Options: map[string]string{"remote": "c_back:a"}},
		{ID: "c_back", Type: "alias", Options: map[string]string{"remote": "c_circle:b"}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for at, want := range map[wire.Location]bool{
		{Connection: "c_b2"}: true, {Connection: "c_server"}: false, {Connection: wire.LocalID}: false, {Connection: "c_gone"}: false,
		{Connection: "c_secret", Path: "a"}: true, {Connection: "c_union"}: true, {Connection: "c_plain"}: false, {Connection: "c_circle"}: false,
		{Connection: "c_combine"}: true, {Connection: "c_combine", Path: "home/a"}: false, {Connection: "c_combine", Path: "cloud/a"}: true,
	} {
		if got := (walked{through: d.through()}).IsStore(at); got != want {
			t.Errorf("%+v: %v", at, got)
		}
	}
}
