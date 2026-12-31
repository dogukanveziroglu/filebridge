package engine

import (
	"crypto/rand"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (d *disk) compared() compared {
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	return compared{through: d.through(), connections: connection.New(d.connections, runtimeOf{d.runtime}, catalog.Catalog{}, nil), table: nil}
}

// asSide says what MayBeSide has answered for a place as the original and as the target: "" if it can be one, or a part of the reason.
type asSide struct {
	at               wire.Location
	original, target string
}

func (test asSide) check(t *testing.T, c compared) {
	t.Helper()
	for isChanged, want := range map[bool]string{false: test.original, true: test.target} {
		err := c.MayBeSide(t.Context(), test.at, isChanged)
		if want == "" && err != nil || want != "" && (wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), want)) {
			t.Errorf("%+v, changed %v: got %v, want %q", test.at, isChanged, err, want)
		}
	}
}

// Each of these places can be written in many ways, and the answer is that of the place and not of the path.
func TestSidesOfAJob(t *testing.T) {
	d := newDisk(t).withLenses(t)
	bin := filepath.Join(d.folder, "docs", ".filebridge-trash", "2026-12-23_140322_x", "docs")
	half := filepath.Join(d.folder, "fb-abcdefghijklmnopqrstuvwxyz.partial")
	homeOnly := filepath.Join(filepath.Dir(d.home), "you")
	if err := errors.Join(os.MkdirAll(bin, 0o700), os.Mkdir(half, 0o700), os.Mkdir(homeOnly, 0o700), os.Symlink(bin, filepath.Join(d.home, "link to bin"))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []store.Connection{
		{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(d.home))}},
		{ID: "c_engine", Label: "engine", Type: "local", Root: d.places[1]},
		{ID: "c_bin", Label: "bin", Type: "local", Root: bin},
		{ID: "c_farbin", Label: "far bin", Type: "sftp", Root: "/srv/filebridge-trash/x"},
		{ID: "c_bucket", Label: "bucket", Type: "s3", Root: "photos"},
		{ID: "c_buckets", Label: "buckets", Type: "s3"},
		{ID: "c_all", Label: "all", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_shares", "")}},
		{ID: "c_many", Label: "many", Type: "union", BuildsOn: []wire.Reference{reference("", "c_home", "docs"), reference("", "c_me", ".local")}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	c := d.compared()
	const engine, around, trash = "belongs to the engine", "a job cannot change", "in a trash of filebridge"
	in := func(connection, path string) wire.Location {
		return wire.Location{Connection: connection, Path: path}
	}
	for _, test := range []asSide{
		{at(filepath.Join(d.home, "docs")), "", ""},
		{at(filepath.Join(d.folder, "docs")), "", ""},
		{at(filepath.Join(d.home, "not there yet")), "", ""},
		{at(filepath.Join(d.home, "link to other", "docs")), "", ""},
		{in("c_home", "docs"), "", ""},
		{in("c_me", "docs"), "", ""},
		{in("c_server", "docs"), "", ""},
		{in("c_docs", ""), "", ""},
		{in("c_side", "here/docs"), "", ""},
		{in("c_side", "music"), "", ""},
		{in("c_share", ""), "", ""},
		{in("c_shares", "music"), "", ""},
		{in("c_bucket", ""), "", ""},
		{in("c_buckets", "photos"), "", ""},

		{at(d.places[0]), engine, engine},
		{at(filepath.Join(d.home, "dotfiles", "filebridge")), engine, engine},
		{at(filepath.Join(d.folder, "link to config")), engine, engine},
		{at(filepath.Join(d.places[1], "not", "there")), engine, engine},
		{in("c_home", ".config/filebridge"), engine, engine},
		{in("c_me", ".config/filebridge/below"), engine, engine},
		{in("c_side", "here/run"), engine, engine},
		{in("c_engine", ""), engine, engine},
		{in("c_many", "state/filebridge"), engine, engine},

		{at(d.home), "", around},
		{at(filepath.Join(d.folder, "link to home")), "", around},
		{at(filepath.Join(d.home, ".config")), "", around},
		{at(filepath.Join(d.home, "dotfiles")), "", around},
		{at(filepath.Dir(d.home)), "", around},
		{at(filepath.Dir(d.keyFile)), "", around},
		{at(d.folder), "", around},
		{in("c_home", ""), "", around},
		{in("c_me", ".local"), "", around},
		{in("c_side", "here"), "", around},
		{at(homeOnly), "", ""},

		{at(bin), trash, trash},
		{at(filepath.Dir(bin)), trash, trash},
		{at(filepath.Join(d.home, "link to bin")), trash, trash},
		{in("c_bin", ""), trash, trash},
		{in("c_bin", "a"), trash, trash},
		{in("c_server", "docs/.FILEBRIDGE-TRASH-x"), trash, trash},
		{in("c_farbin", "docs"), trash, trash},
		{in("c_server", "docs/fb-abc.partial"), trash, trash},
		{at(half), trash, trash},

		{in("c_side", ""), "several folders side by side", "several folders side by side"},
		{in("c_shares", ""), "", "all shares or buckets"},
		{in("c_buckets", ""), "", "all shares or buckets"},
		{in("c_all", ""), "", "all shares or buckets"},
		{in("c_server", "backup/vault"), "", "This folder is encrypted. Use “Vault”"},
		{in("c_server", "backup/vault/x"), "", "This folder is encrypted"},
		{in("c_way", ""), "only leads to", "only leads to"},
		{in("c_server", "a/../b"), "path", "path"},
	} {
		test.check(t, c)
	}
	if err := c.MayBeSide(t.Context(), in("c_gone", "x"), false); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that is gone: %v", err)
	}
}

func kept(t *testing.T, c compared, at wire.Location, names ...string) []string {
	t.Helper()
	out, err := c.KeepsOut(t.Context(), at, names)
	if err != nil {
		t.Errorf("%+v: %v", at, err)
	}
	for name, why := range out {
		if why == "" {
			t.Errorf("%+v: nobody says why %s is left out", at, name)
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// The home folder can be the original of a job. The folders of the engine and its key are in it, and not one of them is read, whatever leads there.
func TestWhatNoRunReads(t *testing.T) {
	d := newDisk(t)
	for _, c := range []store.Connection{
		{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, inBuiltIn(d.home))}},
		{ID: "c_side", Label: "side", Type: "combine", BuildsOn: []wire.Reference{reference("mine", "c_me", ".config"), reference("run", wire.LocalID, inBuiltIn(d.places[3])), reference("far", "c_server", "")}},
		{ID: "c_many", Label: "many", Type: "union", BuildsOn: []wire.Reference{reference("", "c_home", "docs"), reference("", "c_me", ".cache")}},
		encrypted("c_vault", "first", reference("", wire.LocalID, inBuiltIn(d.home)+"/.cache")),
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	c := d.compared()
	in := func(connection, path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	for _, test := range []struct {
		at    wire.Location
		names []string
		want  []string
	}{
		{at(d.home), []string{".config", ".cache", "docs", "dotfiles", "filebridge"}, nil},
		{at(filepath.Join(d.home, ".config")), []string{"filebridge", "other", "Filebridge2"}, []string{"filebridge"}},
		{at(filepath.Join(d.home, "dotfiles")), []string{"filebridge", "vim"}, []string{"filebridge"}},
		{at(filepath.Join(d.folder, "link to home", ".cache")), []string{"filebridge", "x"}, []string{"filebridge"}},
		{at(filepath.Dir(d.keyFile)), []string{"key", "key.pub"}, []string{"key"}},
		{at(d.folder), []string{"docs", "keys", "run"}, []string{"run"}},
		{at(filepath.Join(d.folder, "docs")), []string{"filebridge", "key", "run"}, nil},
		{at(filepath.Join(d.home, ".cache")), []string{"FileBridge"}, []string{"FileBridge"}}, // a disk can have it so, and nobody can say whether that is another folder
		{at(filepath.Join(d.home, ".cache")), []string{"FileBridge", "filebridge"}, []string{"filebridge"}},
		{in("c_me", ".config"), []string{"filebridge", "other"}, []string{"filebridge"}},
		{in("c_home", ".local/state"), []string{"filebridge"}, []string{"filebridge"}},
		{in("c_side", ""), []string{"far", "mine", "run"}, []string{"run"}},
		{in("c_side", "mine"), []string{"filebridge", "x"}, []string{"filebridge"}},
		{in("c_many", ""), []string{"filebridge", "a.txt"}, []string{"filebridge"}},
		{in("c_vault", ""), []string{"filebridge", "a.txt"}, []string{"filebridge"}}, // it does not open with the key, so the list has it as it is
		{in("c_server", ".config"), []string{"filebridge"}, nil},
	} {
		if got := kept(t, c, test.at, test.names...); !slices.Equal(got, test.want) {
			t.Errorf("in %+v of %q are kept out %q, want %q", test.at, test.names, got, test.want)
		}
	}
}

// Another program has given a place of the engine another name while the engine runs. It is that of the engine all the same.
func TestMovedPlaceIsKeptOut(t *testing.T) {
	d := newDisk(t)
	notOnWindows(t, heldOpen)
	c := d.compared()
	if err := os.Rename(d.places[1], filepath.Join(d.home, "docs", "old state")); err != nil {
		t.Fatal(err)
	}
	if got := kept(t, c, at(filepath.Join(d.home, "docs")), "old state", "a.txt"); !slices.Equal(got, []string{"old state"}) {
		t.Errorf("kept out: %q", got)
	}
	if got := kept(t, c, at(filepath.Dir(d.places[1])), "filebridge"); !slices.Equal(got, []string{"filebridge"}) { // the next engine would take what comes there for its own
		t.Errorf("kept out at the old place: %q", got)
	}
}

// Who signs in decides what the paths of a server mean. A secret is no name, and the server on the way sees no files.
func TestUserOfASide(t *testing.T) {
	d := newDisk(t)
	for _, c := range []store.Connection{
		{ID: "c_nas", Label: "NAS", Type: "sftp", Options: map[string]string{"host": "nas.example", "user": "ada", "pass": "secret", "ssh": "c_way"}},
		{ID: "c_web", Label: "Web", Type: "webdav", Options: map[string]string{"url": "https://bob:secret@dav.example/files", "user": "carol"}},
		{ID: "c_objects", Label: "Objects", Type: "s3", Options: map[string]string{"access_key_id": "AKIA", "secret_access_key": "secret"}},
		{ID: "c_docs", Label: "docs", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_nas", "docs")}},
		{ID: "c_side", Label: "side", Type: "combine", BuildsOn: []wire.Reference{reference("one", "c_docs", ""), reference("two", "c_web", "")}},
		{ID: "c_many", Label: "many", Type: "union", BuildsOn: []wire.Reference{reference("", "c_docs", ""), reference("", "c_web", "")}},
		encrypted("c_vault", "first", reference("", "c_docs", "vault")),
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	c := d.compared()
	for place, want := range map[wire.Location]string{
		at(d.home):                                "",
		{Connection: "c_nas"}:                     "ada",
		{Connection: "c_docs"}:                    "ada",
		{Connection: "c_vault"}:                   "ada",
		{Connection: "c_objects", Path: "photos"}: "",
		{Connection: "c_side", Path: "one/x"}:     "ada",
		{Connection: "c_side", Path: "two/x"}:     "bob, carol",
		{Connection: "c_many"}:                    "ada, bob, carol",
	} {
		if got, err := c.User(place); err != nil || got != want {
			t.Errorf("%+v: got %q, %v; want %q", place, got, err, want)
		}
	}
	if _, err := c.User(wire.Location{Connection: "c_gone"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that is gone: %v", err)
	}
}

// In some addresses a password stands beside the name, and what rclone finds out at the first sign-in is no news.
func TestUserOfAConnection(t *testing.T) {
	providers := catalog.Catalog{}
	s := connection.New(store.NewMemory(), nil, providers, nil)
	type options = map[string]string
	for _, test := range []struct {
		typ     string
		options options
		want    string
	}{
		{"b2", options{"account": "k1", "key": "secret"}, "k1"},
		{"azureblob", options{"account": "store", "key": "secret"}, ""},
		{"sugarsync", options{"user": "https://api.sugarsync.com/user/123"}, ""},
		{"filefabric", options{"permanent_token": "secret"}, ""},
		{"gone", options{"user": "x"}, ""},
	} {
		if got := s.User(store.Connection{Type: test.typ, Options: test.options}); got != test.want {
			t.Errorf("%s %v: got %q, want %q", test.typ, test.options, got, test.want)
		}
	}
	// If nobody has said who, it is the user of this computer. To write down the same name is no other user.
	form, err := providers.Provider("sftp")
	i := slices.IndexFunc(form.Fields, func(f wire.Field) bool { return f.Name == "user" })
	if err != nil || i < 0 {
		t.Fatalf("got %+v, %v", form, err)
	}
	if got := s.User(store.Connection{Type: "sftp"}); got != form.Fields[i].Default {
		t.Errorf("without a name it is %q, and the default is %q", got, form.Fields[i].Default)
	}
}

// On a computer with drives, a volume can be one of them, and so can a folder in a volume. The list of the drives is no folder at all.
func TestSidesOnDrives(t *testing.T) {
	d := newOnDrives(t, letterFront{})
	bucket := rand.Text()
	if err := d.put("c_objects", bucket+"/more/a.txt", "a"); err != nil {
		t.Fatal(err)
	}
	d.mkdir(t, 0, "engine")
	d.mkdir(t, 1, "docs")
	v, err := d.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_objects", Path: bucket, Name: "NAS", Place: `S:\`, ReadOnly: true})
	if err == nil {
		_, err = d.Volumes().Mount(t.Context(), v.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	alias := d.make(t, "drives", "alias", reference("", wire.LocalID, "D:"))
	of := d.core.(*realCore)
	c := compared{through: of.files, connections: of.Service}
	at := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path} }
	const shows, onlyDrives = "This drive shows “NAS”", "only drives can be there"
	for _, test := range []asSide{
		{at("S:"), shows, shows},
		{at("s:/more"), shows, shows},
		{at("T:"), shows, shows},
		{at(""), onlyDrives, onlyDrives},
		{at("D:"), "", ""},
		{d.here(1, "docs"), "", ""},
		{wire.Location{Connection: alias, Path: strings.TrimPrefix(d.folder[1], "D:/")}, "", ""},
		{d.here(0, "engine"), "belongs to the engine", "belongs to the engine"},
		{at(d.folder[0]), "", "a job cannot change"},
	} {
		if names.HasDrives && (test.at.Path == "D:" || test.at.Connection == alias) {
			continue // the second drive of a real computer can have another letter
		}
		test.check(t, c)
	}
	if got := kept(t, c, at(d.folder[0]), "docs", "engine"); !slices.Equal(got, []string{"engine"}) {
		t.Errorf("kept out: %q", got)
	}
}
