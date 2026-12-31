package engine

import (
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/rcltest"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// foldersAsDrives has folders of this computer in place of drives.
type foldersAsDrives map[string]string

func (f foldersAsDrives) Names() (drives []string, err error) {
	for drive := range f {
		drives = append(drives, drive)
	}
	slices.Sort(drives)
	return drives, nil
}
func (foldersAsDrives) System() string             { return "C:" }
func (f foldersAsDrives) Root(drive string) string { return f[drive] }
func (f foldersAsDrives) Path(full string) (path string, ok bool) {
	for drive, folder := range f {
		if rest, isIn := strings.CutPrefix(full+"/", folder+"/"); isIn {
			return strings.TrimSuffix(drive+"/"+rest, "/"), true
		}
	}
	return "", false
}

// onTwoDrives is an engine on a computer with drives, and a folder on each of two. On Windows they are real, and elsewhere two folders are in
// their place, so that the same tests run everywhere.
type onTwoDrives struct {
	core
	files  servers
	put    func(connection, name, content string) error // makes a file at another connection
	folder [2]string                                    // in the built-in connection
	disk   [2]string                                    // the same folders for the system
}

// own returns a full path of this computer in the built-in connection.
func own(full string) string { return filepath.ToSlash(names.Usual(full)) }

func newOnTwoDrives(t *testing.T) *onTwoDrives { return newOnDrives(t, nil) }

// newOnDrives is newOnTwoDrives with another front, or nil. With one, S: and T: are drives too, without a folder in their place.
func newOnDrives(t *testing.T, front volume.Front) *onTwoDrives {
	t.Helper()
	d := &onTwoDrives{}
	connections := store.NewMemory()
	if err := connections.Add(store.Connection{ID: "c_objects", Type: "memory"}); err != nil {
		t.Fatal(err)
	}
	cfg := rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(), Logger: slog.New(slog.NewTextHandler(t.Output(), nil))}
	folder := func() string { // the way to those of the tests can have a link in it, or a short name
		real, err := names.RealPath(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return real
	}
	if names.HasDrives {
		first := folder()
		d.disk[0], d.folder[0] = first, own(first)
		for letter := 'C'; letter <= 'Z' && d.disk[1] == ""; letter++ {
			if drive := string(letter) + ":"; !strings.EqualFold(drive, filepath.VolumeName(first)) {
				if folder, err := os.MkdirTemp(drive+`\`, "filebridge-test-"); err == nil {
					t.Cleanup(func() { _ = os.RemoveAll(folder) })
					d.disk[1], d.folder[1] = folder, own(folder)
				}
			}
		}
		if d.disk[1] == "" {
			t.Skip("this computer has only one drive")
		}
	} else {
		drives := foldersAsDrives{"C:": folder(), "D:": folder(), "E:": filepath.Join(t.TempDir(), "no disk")}
		for i, drive := range []string{"C:", "D:"} {
			d.disk[i], d.folder[i] = filepath.Join(drives[drive], "Users", "me"), drive+"/Users/me"
			if err := os.MkdirAll(d.disk[i], 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if front != nil {
			drives["S:"], drives["T:"] = "S:", "T:"
		}
		cfg.Drives = drives
	}
	if front == nil {
		front = newFront(cfg.Logger)
	}
	c, err := startWithFront(front, cfg, "", t.TempDir(), "", func() []string { return []string{filepath.Join(d.disk[0], "engine")} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		if left := len(c.files.own.held); left > 0 {
			t.Errorf("%d folders are still open, so nobody could delete them on Windows", left)
		}
	})
	d.core, d.files = c, c.files
	d.put = func(connection, name, content string) error {
		return rcltest.Put(t.Context(), c.runtime, connection, name, content)
	}
	return d
}

func (d *onTwoDrives) write(t *testing.T, drive int, name, content string) {
	t.Helper()
	at := filepath.Join(d.disk[drive], filepath.FromSlash(name))
	if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// want makes sure that a folder has exactly these files, below any folders, with their content. What is in a trash does not count.
func (d *onTwoDrives) want(t *testing.T, when string, drive int, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(d.disk[drive], func(at string, entry os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && names.IsTrash(entry.Name()):
			return filepath.SkipDir
		case entry.IsDir():
			return nil
		}
		content, err := os.ReadFile(at)
		name, _ := filepath.Rel(d.disk[drive], at)
		got[filepath.ToSlash(name)] = string(content)
		return err
	})
	if err != nil || len(got) != len(want) {
		t.Errorf("%s: drive %d has %q, %v; want %q", when, drive, got, err, want)
		return
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("%s: %s on drive %d has %q, want %q", when, name, drive, got[name], content)
		}
	}
}

// here is a place in one of the folders. The letter of the drive is a small one now and then: both mean the same.
func (d *onTwoDrives) here(drive int, name string) wire.Location {
	folder := d.folder[drive]
	if len(name)%2 == 0 {
		folder = strings.ToLower(folder[:1]) + folder[1:]
	}
	return wire.Location{Connection: wire.LocalID, Path: strings.TrimSuffix(folder+"/"+name, "/")}
}

func (d *onTwoDrives) do(t *testing.T, n wire.NewTransfer) wire.Transfer {
	t.Helper()
	made, err := d.Transfers().Create(t.Context(), n)
	if err != nil {
		t.Fatalf("%+v: %v", n, err)
	}
	return d.end(t, made.ID)
}

// end waits for the end of a transfer, which has to do everything.
func (d *onTwoDrives) end(t *testing.T, id string) (now wire.Transfer) {
	t.Helper()
	for _, item := range d.items(t, id) {
		if item.Error != nil {
			t.Fatalf("%s: %+v", item.Source.Path, item.Error)
		}
	}
	now, err := d.Transfers().Get(t.Context(), id)
	if err != nil || now.Files.Failed > 0 {
		t.Fatalf("the transfer has not done everything: %+v, %v", now, err)
	}
	return now
}

// items returns the things of a transfer once that has ended.
func (d *onTwoDrives) items(t *testing.T, id string) []wire.TransferItem {
	t.Helper()
	for end := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		now, err := d.Transfers().Get(t.Context(), id)
		if err != nil || now.State != wire.TransferFinished && time.Now().After(end) {
			t.Fatalf("the transfer has not ended: %+v, %v", now, err)
		}
		if now.State == wire.TransferFinished {
			break
		}
	}
	items, err := d.Transfers().Items(t.Context(), id, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return items.Items
}

// The built-in connection begins with the drives, and below them are usual paths, in which c: and C: are one.
func TestDrivesAreListed(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "docs/a.txt", "a")
	root, err := d.Files(t.Context(), wire.LocalID, "")
	if err != nil || !root.Complete {
		t.Fatalf("got %+v, %v", root, err)
	}
	for _, folder := range d.folder {
		drive := folder[:2]
		if !slices.ContainsFunc(root.Entries, func(e wire.Entry) bool { return e.Name == drive && e.Path == drive && e.Kind == wire.Folder }) {
			t.Errorf("%s is not in %+v", drive, root.Entries)
		}
		if listing, err := d.Files(t.Context(), wire.LocalID, drive); err != nil || len(listing.Entries) == 0 || !strings.HasPrefix(listing.Entries[0].Path, drive+"/") {
			t.Errorf("in %s: got %+v, %v", drive, listing.Entries, err)
		}
	}
	for _, folder := range []string{d.folder[0], strings.ToLower(d.folder[0][:1]) + d.folder[0][1:]} {
		listing, err := d.Files(t.Context(), wire.LocalID, folder+"/docs")
		if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Path != folder+"/docs/a.txt" || listing.Entries[0].Name != "a.txt" {
			t.Errorf("in %s: got %+v, %v", folder, listing.Entries, err)
		}
		for _, stat := range []func() (wire.Entry, error){
			func() (wire.Entry, error) {
				return d.files.Stat(t.Context(), wire.Location{Connection: wire.LocalID, Path: folder + "/docs/a.txt"})
			},
			func() (wire.Entry, error) {
				return d.files.Look(t.Context(), wire.Location{Connection: wire.LocalID, Path: folder + "/docs/a.txt"})
			},
		} {
			if entry, err := stat(); err != nil || entry.Path != folder+"/docs/a.txt" || entry.Name != "a.txt" || entry.Size == nil || *entry.Size != 1 {
				t.Errorf("got %+v, %v", entry, err)
			}
		}
	}
	if !names.HasDrives { // see TestDrivesOfWindows for a letter that no drive has
		for _, path := range []string{"E:", "e:/folder"} {
			if _, err := d.Files(t.Context(), wire.LocalID, path); wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "no disk\" was not found; perhaps its disk") {
				t.Errorf("the list of %s, which has no disk: %v", path, err)
			}
		}
	}
	drive := wire.Location{Connection: wire.LocalID, Path: d.folder[0][:2]}
	if entry, err := d.files.Stat(t.Context(), drive); err != nil || entry.Name != drive.Path || entry.Path != drive.Path || entry.Kind != wire.Folder {
		t.Errorf("the drive itself: %+v, %v", entry, err)
	}
	if entry, err := d.files.Stat(t.Context(), wire.Location{Connection: wire.LocalID}); err != nil || entry.Kind != wire.Folder || entry.Path != "" {
		t.Errorf("the list of the drives: %+v, %v", entry, err)
	}
	if check, err := d.Check(t.Context(), wire.LocalID); err != nil || !check.Complete || check.Trash != wire.WayFolder {
		t.Errorf("the check: %+v, %v", check, err)
	}
	if known, err := d.Get(wire.LocalID); names.HasDrives && (err != nil || len(known.Home) < 3 || known.Home[1] != ':') {
		t.Errorf("the home folder: %+v, %v", known, err)
	}
	if entry, err := d.NewFolder(t.Context(), wire.LocalID, wire.NewFolder{Path: d.folder[0] + "/new"}); err != nil || entry.Path != d.folder[0]+"/new" {
		t.Errorf("a new folder: %+v, %v", entry, err)
	}
	if entry, err := d.NewFile(t.Context(), wire.LocalID, wire.NewFile{Path: d.folder[0] + "/new/x"}); err != nil || entry.Path != d.folder[0]+"/new/x" {
		t.Errorf("a new file: %+v, %v", entry, err)
	}
	d.want(t, "after the new file", 0, map[string]string{"docs/a.txt": "a", "new/x": ""})
}

// Copies, moves, deletions, replaced files and the way back, on one drive and between two.
func TestTransfersOnDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "docs/a.txt", "a")
	d.write(t, 0, "docs/deep/b.txt", "b")
	from := d.here(0, "docs")
	to := d.here(1, "")
	d.do(t, wire.NewTransfer{Sources: wire.Sources(from), Target: &to})
	d.want(t, "after the copy", 0, map[string]string{"docs/a.txt": "a", "docs/deep/b.txt": "b"})
	d.want(t, "after the copy", 1, map[string]string{"docs/a.txt": "a", "docs/deep/b.txt": "b"})

	d.write(t, 0, "docs/a.txt", "a new one")
	d.do(t, wire.NewTransfer{Sources: wire.Sources(from), Target: &to, OnConflict: wire.Replace})
	replaced := map[string]string{"docs/a.txt": "a new one", "docs/deep/b.txt": "b"}
	d.want(t, "after the copy that replaces", 1, replaced)

	inside := d.here(1, "docs")
	deep := d.here(1, "docs/deep/b.txt")
	d.do(t, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(deep), Target: &inside, Name: "c.txt"})
	d.want(t, "after the move on one drive", 1, map[string]string{"docs/a.txt": "a new one", "docs/c.txt": "b"})

	// As between two disks everywhere, nothing can be renamed to another drive, and the reason says so. See "Not yet" in docs/design/engine.md.
	there := map[string]string{"docs/a.txt": "a new one", "docs/deep/b.txt": "b"}
	made, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(d.here(0, "docs/deep")), Target: &to})
	if err != nil {
		t.Fatal(err)
	}
	if items := d.items(t, made.ID); len(items) != 1 || items[0].Error == nil || items[0].Error.Code != wire.CodeCannotMove || !strings.Contains(items[0].Error.Message, "different disks") {
		t.Errorf("the move to another drive: %+v", items)
	}
	d.want(t, "after the move to another drive", 0, there)
	d.want(t, "after the move to another drive", 1, map[string]string{"docs/a.txt": "a new one", "docs/c.txt": "b"})

	deleted := d.do(t, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(inside)})
	d.want(t, "after the deletion", 1, nil)
	trash, err := d.Transfers().Trash(t.Context(), wire.TrashFilter{}, "")
	if err != nil || !slices.ContainsFunc(trash.Entries, func(e wire.TrashEntry) bool {
		return strings.EqualFold(e.Path, inside.Path) && strings.HasPrefix(e.Place, inside.Path[:2]+"/") && e.Connection == wire.LocalID
	}) {
		t.Errorf("the trash has %+v, %v", trash.Entries, err)
	}
	back, err := d.Transfers().Restore(t.Context(), deleted.ID)
	if err != nil {
		t.Fatal(err)
	}
	d.end(t, back.ID)
	d.want(t, "after the way back", 1, map[string]string{"docs/a.txt": "a new one", "docs/c.txt": "b"})
}

// What is on no drive is refused before anything happens, in words that say what to do.
func TestWhatIsOnNoDrive(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "a.txt", "a")
	at := func(path string) wire.Location { return wire.Location{Connection: wire.LocalID, Path: path} }
	file, drive, root, share := d.here(0, "a.txt"), at(d.folder[0][:2]), at(""), at(`\\server\share\x`)
	other, folder := at("Users/me"), d.here(1, "")
	for what, test := range map[string]struct {
		n           wire.NewTransfer
		field, text string
	}{
		"a copy beside the drives":       {wire.NewTransfer{Sources: wire.Sources(file), Target: &root}, "target", "only drives can be there"},
		"a move beside the drives":       {wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(file), Target: &root}, "target", "only drives can be there"},
		"a drive that is deleted":        {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(drive)}, "sources", "is a drive"},
		"a drive that is moved":          {wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(drive), Target: &folder}, "sources", "is a drive"},
		"all drives":                     {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(root)}, "sources", "whole connection"},
		"from a shared folder":           {wire.NewTransfer{Sources: wire.Sources(share), Target: &folder}, "sources", "a connection of the type SMB"},
		"into a shared folder":           {wire.NewTransfer{Sources: wire.Sources(file), Target: &share}, "target", "a connection of the type SMB"},
		"a path that begins in a folder": {wire.NewTransfer{Sources: wire.Sources(other), Target: &folder}, "sources", "does not begin with a drive"},
	} {
		_, err := d.Transfers().Create(t.Context(), test.n)
		wantField(t, what, err, wire.CodeBadRequest, test.field, test.text)
	}
	for _, path := range []string{"new", "new/below", `\\server\share\new`} {
		_, err := d.NewFolder(t.Context(), wire.LocalID, wire.NewFolder{Path: path, Parents: true})
		wantField(t, "a new folder "+path, err, wire.CodeBadRequest, "path", "drive")
		_, err = d.NewFile(t.Context(), wire.LocalID, wire.NewFile{Path: path})
		wantField(t, "a new file "+path, err, wire.CodeBadRequest, "path", "drive")
	}
	for path, want := range map[string]wire.Code{"Users": wire.CodeBadRequest, "C:Users": wire.CodeBadRequest, d.folder[0] + "/none": wire.CodePathNotFound} {
		if _, err := d.Files(t.Context(), wire.LocalID, path); wire.CodeOf(err) != want {
			t.Errorf("the list of %q: %v, want %s", path, err, want)
		}
	}
	// The queue asks before everything, but what it holds can be older than a rule.
	move := queue.Move{Item: "0123456789abcdefghijklmnop", Connection: wire.LocalID, From: drive.Path, To: d.folder[1] + "/x", Kind: wire.Folder}
	wantRefused(t, "the move of a drive", d.files.Move(t.Context(), move))
	move.From, move.To = file.Path, d.folder[1]+"/x"
	if err := d.files.Move(t.Context(), move); !errors.Is(err, queue.ErrCannotMove) || wire.CodeOf(err) != wire.CodeCannotMove {
		t.Errorf("the move to another drive: %v, want ErrCannotMove", err)
	}
	d.want(t, "at the end", 0, map[string]string{"a.txt": "a"})
	d.want(t, "at the end", 1, nil)
}

// The folder of the engine is on a drive too, and stays out of everything there.
func TestOwnFilesOnDrives(t *testing.T) {
	d := newOnTwoDrives(t)
	d.write(t, 0, "engine/store", "all passwords")
	d.write(t, 0, "a.txt", "a")
	to := d.here(1, "")
	for _, path := range []string{"engine", "engine/store"} {
		_, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(d.here(0, path))})
		wantField(t, "the deletion of "+path, err, wire.CodeBadRequest, "sources", "belongs to the engine")
		made, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(d.here(0, path)), Target: &to})
		if err != nil {
			t.Fatal(err)
		}
		if items := d.items(t, made.ID); len(items) != 1 || items[0].Error == nil || !strings.Contains(items[0].Error.Message, "belongs to the engine") {
			t.Errorf("the copy of %s: %+v", path, items)
		}
	}
	// Each of several things is looked for on its own drive.
	d.write(t, 1, "engine", "a file that is only called so")
	_, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(d.here(1, "engine"), d.here(0, "engine"))})
	wantField(t, "the deletion of two things on two drives", err, wire.CodeBadRequest, "sources", "belongs to the engine")
	d.write(t, 0, "b.txt", "b")
	d.do(t, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(d.here(1, "engine"), d.here(0, "b.txt"))})
	inside := d.here(0, "engine")
	_, err = d.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(d.here(0, "a.txt")), Target: &inside})
	wantField(t, "a move into it", err, wire.CodeBadRequest, "target", "belongs to the engine")
	// A list goes by the same rules.
	if _, err := d.files.List(t.Context(), inside); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the list for a transfer: %v", err)
	}
	d.want(t, "at the end", 0, map[string]string{"engine/store": "all passwords", "a.txt": "a"})
	d.want(t, "at the end", 1, nil)
}

// A name that Windows cannot have gets there with the characters that rclone takes for it, and has its own ones again at the next place. One
// that Windows keeps for a device has no replacement, so that file is refused, and all others arrive.
func TestNamesFromAnotherSystem(t *testing.T) {
	d := newOnTwoDrives(t)
	bucket := rand.Text() // rclone keeps what is in memory until the program ends
	usual := []string{
		"plain.txt", "a?b*c.txt", "12:30", `"quoted" <b> | c`, "a dot at the end.", "a space at the end ", "folder with a dot./in it.txt", "ü ？ ＊ ：", ".hidden",
		strings.Repeat("long ", 40) + "/" + strings.Repeat("path ", 40) + "/" + strings.Repeat("of names", 20) + ".txt", // about 560 characters
	}
	devices := []string{"aux.c", "deep/nul", "con/in a folder.txt"}
	for _, name := range append(slices.Clone(usual), devices...) {
		if err := d.put("c_objects", bucket+"/from/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	to := d.here(0, "")
	made, err := d.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: "c_objects", Path: bucket + "/from"}), Target: &to})
	if err != nil {
		t.Fatal(err)
	}
	refused := 0
	for _, item := range d.items(t, made.ID) {
		if item.Error == nil {
			continue
		}
		refused++
		if !names.HasDrives || !strings.Contains(item.Error.Message, "keeps that name for a device") {
			t.Errorf("%s: %+v", item.Source.Path, item.Error)
		}
	}
	if names.HasDrives && refused == 0 {
		t.Error("nobody says that some files did not arrive")
	}
	back := wire.Location{Connection: "c_objects", Path: bucket}
	d.do(t, wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: wire.LocalID, Path: d.folder[0] + "/from"}), Target: &back})
	// The bucket has that folder already, so the one that comes back has another name.
	want := usual
	if !names.HasDrives {
		want = append(want, devices...)
	}
	for _, name := range want {
		at := wire.Location{Connection: "c_objects", Path: bucket + "/from (2)/" + name}
		if content, entry, err := d.files.Whole(t.Context(), at, 1000); err != nil || string(content) != name {
			t.Errorf("%q did not come back: %+v, %q, %v", name, entry, content, err)
		}
	}
	if names.HasDrives {
		if _, err := os.Lstat(filepath.Join(d.disk[0], "from", "a？b＊c.txt")); err != nil {
			t.Error(err)
		}
	}
	for _, name := range []string{"aux", "new/NUL.txt"} {
		_, err := d.NewFolder(t.Context(), wire.LocalID, wire.NewFolder{Path: d.folder[0] + "/" + name, Parents: true})
		if (err != nil) != names.HasDrives {
			t.Errorf("a new folder %s: %v", name, err)
		}
	}
}
