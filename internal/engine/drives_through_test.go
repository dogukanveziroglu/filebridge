package engine

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the tests for places on a drive that are seen through a connection which is built on another one. Such a place is turned twice:
// through finds the one on this computer, and onDrives the drive.

// make adds a connection as a client does it.
func (d *onTwoDrives) make(t *testing.T, label, typ string, on ...wire.Reference) string {
	t.Helper()
	made, err := d.Create(t.Context(), wire.NewConnection{Label: label, Type: typ, MakePassword: typ == "crypt", BuildsOn: on})
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	return made.ID
}

// on is a folder on one of the drives on which something is built.
func (d *onTwoDrives) on(drive int, name string) wire.Reference {
	return reference("", wire.LocalID, strings.TrimSuffix(d.folder[drive]+"/"+name, "/"))
}

func (d *onTwoDrives) mkdir(t *testing.T, drive int, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(d.disk[drive], filepath.FromSlash(name)), 0o700); err != nil {
		t.Fatal(err)
	}
}

// shows makes sure that a folder of a connection has exactly these paths.
func (d *onTwoDrives) shows(t *testing.T, what, id, folder string, want ...string) {
	t.Helper()
	listing, err := d.Files(t.Context(), id, folder)
	var got []string
	for _, e := range listing.Entries {
		if !names.IsTrash(e.Name) {
			got = append(got, e.Path)
		}
	}
	slices.Sort(got)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%s: %s:%s has %q, %v; want %q", what, id, folder, got, err, want)
	}
}

func (d *onTwoDrives) content(t *testing.T, at wire.Location, want string) {
	t.Helper()
	if content, e, err := d.files.Whole(t.Context(), at, 1000); err != nil || string(content) != want || e.Path != at.Path {
		t.Errorf("%+v has %q as %+v, %v; want %q", at, content, e, err, want)
	}
}

// Everything that people do with files works through each of them as it does on the drive itself, and what they see has the paths of the
// connection in it.
func TestThroughLensesOnDrives(t *testing.T) {
	for _, typ := range []string{"alias", "crypt", "combine"} {
		t.Run(typ, func(t *testing.T) {
			d := newOnTwoDrives(t)
			d.mkdir(t, 0, "vault")
			d.write(t, 1, "from/docs/a.txt", "a")
			d.write(t, 1, "from/docs/deep/b.txt", "b")
			on, top := d.on(0, "vault"), ""
			if typ == "combine" {
				d.mkdir(t, 1, "other")
				on.Name, top = "one", "one/"
				other := d.on(1, "other")
				other.Name = "two"
				on = d.combined(t, on, other)
			}
			id := d.lensOn(t, typ, on)
			in := func(path string) wire.Location {
				return wire.Location{Connection: id, Path: strings.TrimSuffix(top+path, "/")}
			}

			if check, err := d.Check(t.Context(), id); err != nil || typ != "combine" && check.Trash != wire.WayFolder {
				t.Errorf("the check: %+v, %v", check, err)
			}
			to := in("")
			d.do(t, wire.NewTransfer{Sources: wire.Sources(d.here(1, "from/docs")), Target: &to})
			d.shows(t, "after the copy", id, top+"docs", top+"docs/a.txt", top+"docs/deep")
			d.content(t, in("docs/deep/b.txt"), "b")
			if e, err := d.files.Stat(t.Context(), in("docs/a.txt")); err != nil || e.Path != top+"docs/a.txt" || *e.Size != 1 {
				t.Errorf("got %+v, %v", e, err)
			}

			d.write(t, 1, "from/docs/a.txt", "a new one")
			d.do(t, wire.NewTransfer{Sources: wire.Sources(d.here(1, "from/docs")), Target: &to, OnConflict: wire.Replace})
			d.content(t, in("docs/a.txt"), "a new one")
			versions, err := d.Services().Versions(t.Context(), in("docs/a.txt"))
			if typ == "crypt" && wire.CodeOf(err) != wire.CodeNotSupported || typ != "crypt" && (err != nil || len(versions.Versions) != 1) {
				t.Errorf("the old versions: %+v, %v", versions, err)
			} else if typ != "crypt" {
				folder := "/" + d.folder[1] // see wire.Connection.DownloadTo
				saved, err := d.Services().SaveVersion(t.Context(), id, wire.SaveVersion{Path: top + "docs/a.txt", Version: versions.Versions[0].ID, Folder: folder, Name: "old.txt"})
				if content, _ := os.ReadFile(filepath.Join(d.disk[1], "old.txt")); err != nil || string(content) != "a" || saved.File != folder+"/old.txt" {
					t.Errorf("saved %+v, %v; it has %q", saved, err, content)
				}
			}

			deep, docs := in("docs/deep"), in("docs")
			d.do(t, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(deep), Target: &to, Name: "up"})
			d.content(t, in("up/b.txt"), "b")
			if e, err := d.NewFolder(t.Context(), id, wire.NewFolder{Path: top + "new/more", Parents: true}); err != nil || e.Path != top+"new/more" {
				t.Errorf("a new folder: %+v, %v", e, err)
			}
			if e, err := d.NewFile(t.Context(), id, wire.NewFile{Path: top + "new/more/x"}); err != nil || e.Path != top+"new/more/x" || *e.Size != 0 {
				t.Errorf("a new file: %+v, %v", e, err)
			}

			deleted := d.do(t, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(docs)})
			if trash, err := d.Transfers().Trash(t.Context(), wire.TrashFilter{Connection: &id}, ""); err != nil || !slices.ContainsFunc(trash.Entries, func(e wire.TrashEntry) bool {
				return e.Path == docs.Path && e.Connection == id && strings.HasPrefix(e.Place, top) && names.IsTrash(strings.Split(strings.TrimPrefix(e.Place, top), "/")[0])
			}) {
				t.Errorf("the trash has %+v, %v", trash.Entries, err)
			}
			d.shows(t, "after the deletion", id, strings.TrimSuffix(top, "/"), top+"new", top+"up")
			back, err := d.Transfers().Restore(t.Context(), deleted.ID)
			if err != nil {
				t.Fatal(err)
			}
			d.end(t, back.ID)
			d.content(t, in("docs/a.txt"), "a new one")

			if hits := d.found(t, in("")); !slices.Contains(hits, id+":"+top+"up/b.txt") || !slices.Contains(hits, id+":"+top+"docs/a.txt") {
				t.Errorf("a search has found %q", hits)
			}
			if size, err := d.Size(t.Context(), id, top+"up", wire.Folder, wire.OperationMove); err != nil || size.Way != wire.WayFolder || size.Refused != nil {
				t.Errorf("the size: %+v, %v", size, err)
			}
			if !names.HasDrives { // where nothing is deleted for good yet
				d.do(t, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("new"))})
				which := wire.TrashFilter{Connection: &id}
				before, err := d.Transfers().Trash(t.Context(), which, "")
				if err != nil || before.Totals == nil {
					t.Fatalf("%+v, %v", before, err)
				}
				erased, err := d.Transfers().EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: before.Totals.Seen}})
				if err != nil {
					t.Fatal(err)
				}
				d.end(t, erased.ID)
				if trash, err := d.Transfers().Trash(t.Context(), which, ""); err != nil || len(trash.Entries) > 0 {
					t.Errorf("after that the trash has %+v, %v", trash.Entries, err)
				}
			}

			out := d.here(1, "")
			d.do(t, wire.NewTransfer{Sources: wire.Sources(in("up")), Target: &out})
			if content, err := os.ReadFile(filepath.Join(d.disk[1], "up", "b.txt")); err != nil || string(content) != "b" {
				t.Errorf("the copy out of it has %q, %v", content, err)
			}

			// No sentence says how a name is at the drive.
			_, _, readErr := d.files.Whole(t.Context(), in("docs/none"), 10)
			_, folderErr := d.files.Folder(t.Context(), in("docs/a.txt"))
			_, listErr := d.Files(t.Context(), id, top+"docs/none")
			_, sumErr := d.files.SHA256(t.Context(), in("docs/none"), wire.Entry{})
			for what, err := range map[string]error{"docs/none": readErr, "docs/a.txt": folderErr, "docs/none ": listErr, " docs/none": sumErr} {
				if want := `"` + top + strings.TrimSpace(what) + `"`; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "vault") {
					t.Errorf("%s: the error is %v, want one with %s", what, err, want)
				}
			}
			move := queue.Move{Item: strings.ToLower(rand.Text()), Connection: id, From: top + "none", To: top + "else", Kind: wire.File}
			if err := d.files.Move(t.Context(), move); err == nil || strings.Contains(err.Error(), "vault") {
				t.Errorf("a move of nothing: %v", err)
			}
		})
	}
}

// found returns everything that a search finds in a folder.
func (d *onTwoDrives) found(t *testing.T, at wire.Location) (hits []string) {
	t.Helper()
	w, err := d.Walks().Start(t.Context(), wire.NewWalk{At: []wire.Location{at}, Find: &wire.Find{}})
	for deadline := time.Now().Add(time.Minute); err == nil && w.State != wire.WalkDone; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no end: %+v", w)
		}
		w, err = d.Walks().Get(w.ID, "")
	}
	if err != nil || len(w.Problems) > 0 {
		t.Fatalf("%+v, %v", w, err)
	}
	for _, hit := range w.Hits {
		hits = append(hits, hit.Connection+":"+hit.Path)
	}
	return hits
}

// lensOn makes the connection of a type on a folder, or takes the combine that is there.
func (d *onTwoDrives) lensOn(t *testing.T, typ string, on wire.Reference) string {
	if typ == "combine" {
		return on.Connection
	}
	return d.make(t, typ, typ, on)
}

func (d *onTwoDrives) combined(t *testing.T, parts ...wire.Reference) wire.Reference {
	return wire.Reference{Connection: d.make(t, "both", "combine", parts...)}
}

// Of two places, also the one that is not the target is named as people know it.
func TestSourceOnADriveInAnError(t *testing.T) {
	d := newOnTwoDrives(t)
	d.mkdir(t, 0, "docs")
	u := queue.Upload{Item: strings.ToLower(rand.Text()), Source: d.here(0, "docs/none.txt"), Target: wire.Location{Connection: "c_objects", Path: rand.Text() + "/x"}, Seen: wire.Entry{Size: new(int64(1))}}
	_, err := d.files.Upload(t.Context(), u, func(queue.Progress) {})
	if wire.CodeOf(err) != wire.CodePathNotFound || !strings.Contains(err.Error(), `"`+u.Source.Path+`"`) {
		t.Errorf("the source is missing: %v, want an error with %q", err, u.Source.Path)
	}
}

// Between two parts on two drives, nothing can be renamed. The reason has the paths that the user knows.
func TestPartsOnTwoDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "one/a.txt", "a")
	d.mkdir(t, 1, "two")
	one, two := d.on(0, "one"), d.on(1, "two")
	one.Name, two.Name = "left", "right"
	id := d.make(t, "both", "combine", one, two)
	d.shows(t, "the parts", id, "", "left", "right")
	d.shows(t, "one of them", id, "left", "left/a.txt")
	to := wire.Location{Connection: id, Path: "right"}
	made, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(wire.Location{Connection: id, Path: "left/a.txt"}), Target: &to})
	if err != nil {
		t.Fatal(err)
	}
	if items := d.items(t, made.ID); len(items) != 1 || items[0].Error == nil || items[0].Error.Code != wire.CodeCannotMove || !strings.Contains(items[0].Error.Message, "different disks") {
		t.Errorf("the move to another part: %+v", items)
	}
	d.want(t, "after the move", 0, map[string]string{"one/a.txt": "a"})
	d.want(t, "after the move", 1, nil)
}

// rclone opens a union by itself, and has to find each of its folders on the right drive.
func TestUnionOnTwoDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "one/docs/a.txt", "a")
	d.write(t, 1, "two/docs/b.txt", "b")
	d.write(t, 0, "engine/store", "all passwords")
	below := d.make(t, "two", "alias", d.on(1, "two"))
	id := d.make(t, "all", "union", d.on(0, "one"), reference("", below, ""))
	d.shows(t, "a union", id, "docs", "docs/a.txt", "docs/b.txt")
	to := d.here(1, "copy")
	d.mkdir(t, 1, "copy")
	d.do(t, wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: id, Path: "docs"}), Target: &to})
	d.want(t, "after the copy", 1, map[string]string{"two/docs/b.txt": "b", "copy/docs/a.txt": "a", "copy/docs/b.txt": "b"})
	_, err := d.NewFile(t.Context(), id, wire.NewFile{Path: "docs/new"})
	if wire.CodeOf(err) != wire.CodeCannotWrite {
		t.Errorf("a new file in a union: %v", err)
	}
	// The whole drive is not the folder in which it was left.
	all := d.make(t, "a drive", "union", reference("", wire.LocalID, d.folder[0][:2]), d.on(1, "two"))
	rest := d.folder[0][3:]
	d.shows(t, "a union over a whole drive", all, rest+"/one/docs", rest+"/one/docs/a.txt")
	// Nobody gets to the engine through one of them.
	inEngine := wire.Location{Connection: all, Path: rest + "/engine/store"}
	if _, err := d.files.SHA256(t.Context(), inEngine, wire.Entry{}); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the key of the engine through a union: %v", err)
	}
}

// An alias can lead to a whole drive, and to the list of all of them.
func TestAliasOfDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "docs/a.txt", "a")
	drive, rest := d.folder[0][:2], d.folder[0][3:]
	one, all := d.make(t, "one", "alias", reference("", wire.LocalID, drive)), d.make(t, "all", "alias", reference("", wire.LocalID, ""))
	d.shows(t, "a drive", one, rest+"/docs", rest+"/docs/a.txt")
	d.shows(t, "all drives", all, d.folder[0]+"/docs", d.folder[0]+"/docs/a.txt")
	if root, err := d.Files(t.Context(), all, ""); err != nil || !slices.ContainsFunc(root.Entries, func(e wire.Entry) bool { return e.Name == drive && e.Path == drive && e.Kind == wire.Folder }) {
		t.Errorf("the list of the drives: %+v, %v", root, err)
	}
	for _, id := range []string{one, all} {
		if check, err := d.Check(t.Context(), id); err != nil || !check.Complete || check.Trash != wire.WayFolder {
			t.Errorf("%s: the check: %+v, %v", id, check, err)
		}
		if root, err := d.files.Stat(t.Context(), wire.Location{Connection: id}); err != nil || root.Kind != wire.Folder {
			t.Errorf("%s: the root: %+v, %v", id, root, err)
		}
	}
	// What cannot be done with a drive cannot be done through the alias either.
	in := func(id, path string) wire.Location { return wire.Location{Connection: id, Path: path} }
	file, root, folder := d.here(0, "docs/a.txt"), in(all, ""), d.here(1, "")
	for what, test := range map[string]struct {
		n           wire.NewTransfer
		field, text string
	}{
		"a copy beside the drives": {wire.NewTransfer{Sources: wire.Sources(file), Target: &root}, "target", "only drives can be there"},
		"a drive that is deleted":  {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in(all, drive))}, "sources", "is a drive"},
		"a drive that is moved":    {wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in(all, drive)), Target: &folder}, "sources", "is a drive"},
		"from no drive":            {wire.NewTransfer{Sources: wire.Sources(in(all, "Users/me")), Target: &folder}, "sources", "does not begin with a drive"},
	} {
		_, err := d.Transfers().Create(t.Context(), test.n)
		wantField(t, what, err, wire.CodeBadRequest, test.field, test.text)
	}
	_, err := d.NewFolder(t.Context(), all, wire.NewFolder{Path: "new"})
	wantField(t, "a new folder beside the drives", err, wire.CodeBadRequest, "path", "drive")
	_, err = d.Create(t.Context(), wire.NewConnection{Label: "new", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", wire.LocalID, "")}})
	wantField(t, "an encrypted folder over all drives", err, wire.CodeOptionInvalid, "builds_on", "drive")
	d.want(t, "at the end", 0, map[string]string{"docs/a.txt": "a"})
}

// The folder of the engine stays out of everything, whichever way leads there.
func TestOwnFilesThroughLensesOnDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "engine/store", "all passwords")
	d.write(t, 0, "a.txt", "a")
	rest := d.folder[0][3:]
	drive := d.make(t, "drive", "alias", reference("", wire.LocalID, d.folder[0][:2]))
	home := d.on(0, "")
	home.Name = "home"
	both := d.make(t, "both", "combine", home, reference("rest", drive, rest))
	for id, folder := range map[string]string{drive: rest + "/engine", both: "home/engine"} {
		for _, path := range []string{folder, folder + "/store"} {
			_, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(wire.Location{Connection: id, Path: path})})
			wantField(t, "the deletion of "+path, err, wire.CodeBadRequest, "sources", "belongs to the engine")
			_, _, err = d.files.Whole(t.Context(), wire.Location{Connection: id, Path: path}, 100)
			if wire.CodeOf(err) != wire.CodeBadRequest {
				t.Errorf("the content of %s: %v", path, err)
			}
		}
		to := wire.Location{Connection: id, Path: folder}
		_, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(d.here(0, "a.txt")), Target: &to})
		wantField(t, "a move into it", err, wire.CodeBadRequest, "target", "belongs to the engine")
	}
	for _, typ := range []string{"alias", "crypt"} {
		_, err := d.Create(t.Context(), wire.NewConnection{Label: "new", Type: typ, MakePassword: typ == "crypt", BuildsOn: []wire.Reference{reference("", drive, rest+"/engine")}})
		wantField(t, "a connection on it", err, wire.CodeOptionInvalid, "builds_on", "belongs to the engine")
	}
	d.want(t, "at the end", 0, map[string]string{"engine/store": "all passwords", "a.txt": "a"})
}

// Nothing plain gets into an encrypted folder on a drive, and nobody takes that away, whatever the way is called on which somebody comes there: by
// the built-in connection, by another one that begins in a folder of this computer, and with another letter for the drive.
func TestEncryptedFolderOnADriveIsKnown(t *testing.T) {
	d := newOnTwoDrives(t)
	d.mkdir(t, 0, "docs/vault")
	d.write(t, 1, "a.txt", "a")
	vault := d.make(t, "Vault", "crypt", d.on(0, "docs/vault"))
	disk := store.Connection{ID: "c_disk", Label: "disk", Type: "local", Root: filepath.Join(d.disk[0], "docs")}
	if err := d.core.(*realCore).files.own.store.Add(disk); err != nil {
		t.Fatal(err)
	}
	drive := d.make(t, "drive", "alias", reference("", wire.LocalID, d.folder[0][:2]))
	lower := strings.ToLower(d.folder[0][:1]) + d.folder[0][1:]
	for _, folder := range []wire.Location{
		{Connection: wire.LocalID, Path: d.folder[0] + "/docs/vault"}, {Connection: wire.LocalID, Path: lower + "/docs/vault"},
		{Connection: "c_disk", Path: "vault"}, {Connection: drive, Path: d.folder[0][3:] + "/docs/vault"},
	} {
		_, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(d.here(1, "a.txt")), Target: &folder})
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "This folder is encrypted") {
			t.Errorf("a plain copy into %+v: %v", folder, err)
		}
		_, err = d.NewFile(t.Context(), folder.Connection, wire.NewFile{Path: folder.Path + "/plain"})
		if wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "This folder is encrypted") {
			t.Errorf("a plain file in %+v: %v", folder, err)
		}
		_, err = d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(folder)})
		if err == nil || !strings.Contains(err.Error(), "Vault") {
			t.Errorf("the deletion of %+v: %v", folder, err)
		}
		_, err = d.Create(t.Context(), wire.NewConnection{Label: "second", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{{Connection: folder.Connection, Path: folder.Path}}})
		if wire.CodeOf(err) != wire.CodeExists {
			t.Errorf("a second one at %+v: %v", folder, err)
		}
	}
	if recovery, err := d.Recovery(vault); err != nil || !strings.Contains(recovery.Sheet, "\nremote = server:"+d.recovered(d.folder[0]+"/docs/vault")+"\n") {
		t.Errorf("the recovery sheet: %v\n%s", err, recovery.Sheet)
	}
	d.want(t, "at the end", 0, nil)
}

// recovered is a folder in the built-in connection as rclone has to open it: with folders in the place of drives, that is the folder.
func (d *onTwoDrives) recovered(path string) string {
	if names.HasDrives {
		return path
	}
	return strings.TrimSuffix(d.disk[0], "/Users/me") + strings.TrimPrefix(path, d.folder[0][:2])
}

// A link on a drive can lead to the other one. A connection that is built behind it stays where it was when the link changes.
func TestBuiltBehindALinkToAnotherDrive(t *testing.T) {
	d := newOnTwoDrives(t)
	const real = "real␊one" // which has another name on some disks
	d.write(t, 1, withLineBreaks(real)+"/a.txt", "a")
	if err := os.Symlink(filepath.Join(d.disk[1], withLineBreaks(real)), filepath.Join(d.disk[0], "link")); err != nil {
		if errors.Is(err, os.ErrPermission) || names.HasDrives {
			t.Skipf("this user cannot make links: %v", err)
		}
		t.Fatal(err)
	}
	id := d.make(t, "behind", "alias", d.on(0, "link"))
	if known, err := d.Get(id); err != nil || !strings.EqualFold(known.BuildsOn[0].Path, d.folder[1]+"/"+real) {
		t.Errorf("it is built on %+v, %v; want %s", known.BuildsOn, err, d.folder[1]+"/"+real)
	}
	d.shows(t, "behind the link", id, "", "a.txt")
}

// What nobody does with files every day has to find its drive too, or say why there is none.
func TestRestOfDrivesThroughLenses(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "docs/a.txt", "a")
	d.mkdir(t, 1, "vault")
	alias, vault := d.make(t, "docs", "alias", d.on(0, "docs")), d.make(t, "Vault", "crypt", d.on(1, "vault"))
	file := wire.Location{Connection: alias, Path: "a.txt"}
	if _, err := d.files.SetMode(t.Context(), file, changes.Mode{Bits: 0o600, From: changes.ModeSet}); err != nil && !names.HasDrives {
		t.Errorf("another mode: %v", err)
	}
	if space, err := d.files.Space(t.Context(), wire.Location{Connection: vault}); err != nil || space.Total == nil || *space.Total == 0 {
		t.Errorf("the room: %+v, %v", space, err)
	}
	seen, err := d.files.Stat(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	stream, now, err := d.files.Open(t.Context(), file, seen, 0)
	if err == nil {
		err = stream.Close()
	}
	if err != nil || now.Path != file.Path {
		t.Errorf("the file is opened as %+v, %v", now, err)
	}
	_, err = d.Services().SaveVersion(t.Context(), alias, wire.SaveVersion{Path: "a.txt", Version: "x", Folder: "docs"})
	wantField(t, "half a path", err, wire.CodeBadRequest, "folder", "a drive, such as C:/Users")
	all := d.make(t, "all", "union", reference("", wire.LocalID, ""), d.on(0, "docs")) // as it can come with an import
	if _, err := d.Files(t.Context(), all, ""); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "choose one of them") {
		t.Errorf("the list of a union over all drives: %v", err)
	}

	// Before anything is written with a password that nobody has tried, the folder has to be there.
	if err := d.core.(*realCore).files.own.store.Add(encrypted("c_missing", "one that nobody has tried", d.on(1, "gone"))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.NewFile(t.Context(), "c_missing", wire.NewFile{Path: "x"}); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a new file in a folder that is not there: %v", err)
	}

	// The disk of an encrypted folder is not there. Nobody makes the folder anew somewhere else.
	if err := os.Remove(filepath.Join(d.disk[1], "vault")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.NewFile(t.Context(), vault, wire.NewFile{Path: "x"}); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a new file where the folder is missing: %v", err)
	}
	d.want(t, "at the end", 1, nil)
}

// A file that a page hands over waits on this computer. If that is on a shared folder, whoever copies it hears why that does not work.
func TestPlaceOfAFileThatWaits(t *testing.T) {
	d := newOnTwoDrives(t)
	c := d.core.(*realCore)
	if at := c.onThisComputer(filepath.Join(d.disk[1], "in", "x")); at != (wire.Location{Connection: wire.LocalID, Path: d.folder[1] + "/in/x"}) {
		t.Errorf("got %+v", at)
	}
	at := c.onThisComputer(`\\server\homes\me\x`)
	if _, err := c.runtime.OnDrive(at); err == nil || !strings.Contains(err.Error(), "not on a drive of this computer") {
		t.Errorf("a shared folder: %+v, %v", at, err)
	}
}
