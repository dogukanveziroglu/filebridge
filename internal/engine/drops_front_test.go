//go:build unix

package engine

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var dropped = time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)

// drop hands files over. The ones that are refused are in the result.
func (n *shownNAS) drop(t *testing.T, target wire.Location, files map[string]string) (id string, refused map[string]error) {
	t.Helper()
	d, err := n.Drops().Create(t.Context(), wire.NewDrop{Target: target, Files: len(files), Bytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	refused = map[string]error{}
	number := 0
	for _, path := range slices.Sorted(maps.Keys(files)) {
		number++
		p := wire.DropPiece{N: number, Path: path, Size: int64(len(files[path])), MTime: dropped}
		if err := n.Drops().Write(t.Context(), d.ID, p, []byte(files[path])); err != nil {
			refused[path] = err
		}
	}
	return d.ID, refused
}

// send waits for the end of the transfer.
func (n *shownNAS) send(t *testing.T, id string, files int) wire.Transfer {
	t.Helper()
	sent, err := n.Drops().Send(t.Context(), id, files)
	if err != nil {
		t.Fatal(err)
	}
	return n.ended(t, sent.ID)
}

func (n *shownNAS) ended(t *testing.T, id string) wire.Transfer {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		now, err := n.Transfers().Get(t.Context(), id)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("no end: %+v %v", now, err)
		}
		if now.State == wire.TransferFinished {
			return now
		}
	}
}

// gone waits until the folder of a drop is deleted.
func (n *shownNAS) gone(t *testing.T, id string) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if _, err := os.Stat(filepath.Join(n.home, "filebridge", ".incoming", id)); errors.Is(err, os.ErrNotExist) {
			return
		}
	}
	t.Errorf("the folder of %s stays", id)
}

func TestDropsArrive(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/in")
	files := map[string]string{
		"İş/Özet – 1.txt": "one", "İş/deep/er/x": "two", ".hidden": "three", "a slash ／ that is none": "four", "a quote ‛": "five", `back\slash`: "six",
		"a line\nbreak": "seven", " space ": "eight", norm.NFD.String("é"): "nine", "empty": "", "C:": "ten", "%41": "eleven",
	}
	id, refused := n.drop(t, wire.Location{Connection: "c_nas", Path: "in"}, files)
	if len(refused) > 0 {
		t.Fatalf("refused: %v", refused)
	}
	if err := n.Drops().MakeFolder(t.Context(), id, "none/at all"); err != nil {
		t.Fatal(err)
	}
	// What has failed stays if both have the same path for it: the drops, and the queue, which has it from the list of the folder.
	folder := filepath.Join(n.home, "filebridge", ".incoming", id)
	listed, err := n.Files(t.Context(), wire.LocalID, n.drops.At(folder).Path)
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadDir(folder)
	for _, entry := range onDisk {
		at := n.drops.At(filepath.Join(folder, entry.Name()))
		if !slices.ContainsFunc(listed.Entries, func(e wire.Entry) bool { return e.Path == at.Path }) {
			t.Errorf("no list has %q", at.Path)
		}
	}
	if err != nil || len(onDisk) != len(listed.Entries) {
		t.Errorf("%d things are listed, and there are %d: %v", len(listed.Entries), len(onDisk), err)
	}
	done := n.send(t, id, len(files))
	if done.Files != (wire.FileCounts{Total: 12, Done: 12}) || done.Origin != "drop:"+id || len(done.Warnings) > 0 {
		t.Errorf("the transfer is %+v", done)
	}
	want := maps.Clone(files)
	for _, folder := range []string{"İş/", "İş/deep/", "İş/deep/er/", "none/", "none/at all/"} {
		want[folder] = ""
	}
	if got := n.server.Tree("/in"); !maps.Equal(got, want) {
		t.Errorf("the server has\n%q, want\n%q", got, want)
	}
	listing, err := n.Files(t.Context(), "c_nas", "in")
	for _, entry := range listing.Entries {
		if entry.Kind == wire.File && (entry.MTime == nil || !entry.MTime.Equal(dropped)) {
			t.Errorf("%q has the time %v", entry.Name, entry.MTime)
		}
	}
	if err != nil || len(listing.Entries) != 12 {
		t.Errorf("the list is %+v %v", listing, err)
	}
	n.gone(t, id)

	// To a folder of this computer. The files are like all others there.
	if err := os.Mkdir(filepath.Join(n.home, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	id, _ = n.drop(t, n.here("docs"), map[string]string{"a": "content", "b/c": "more"})
	n.send(t, id, 2)
	plain := filepath.Join(n.home, "plain")
	if err := os.WriteFile(plain, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	usual, _ := os.Stat(plain)
	for _, name := range []string{"docs/a", "docs/b/c"} {
		if info, err := os.Stat(filepath.Join(n.home, name)); err != nil || info.Mode() != usual.Mode() || !info.ModTime().Equal(dropped) {
			t.Errorf("%s: %v %v, and others have %v", name, info, err, usual.Mode())
		}
	}
	n.gone(t, id)
}

// The home folder has the drops in it, in "filebridge/.incoming". A folder with that name can be dropped there like every other.
func TestDropOverTheFolderOfTheDrops(t *testing.T) {
	n := newShownNAS(t)
	own := filepath.Join(n.home, "filebridge", "readme.txt")
	if err := os.WriteFile(own, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	for hours, rule := range []string{wire.Replace, wire.Update} {
		d, err := n.Drops().Create(t.Context(), wire.NewDrop{Target: n.here(""), OnConflict: rule, Files: 2, Bytes: 10})
		if err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Duration(hours+1) * time.Hour)
		for i, path := range []string{"filebridge/readme.txt", rule + ".txt"} {
			if err := n.Drops().Write(t.Context(), d.ID, wire.DropPiece{N: i + 1, Path: path, Size: int64(len(rule)), MTime: later}, []byte(rule)); err != nil {
				t.Fatal(err)
			}
		}
		if done := n.send(t, d.ID, 2); done.Files != (wire.FileCounts{Total: 2, Done: 2, Replaced: 1}) {
			t.Errorf("%s: %+v", rule, done.Files)
		}
		for _, name := range []string{own, filepath.Join(n.home, rule+".txt")} {
			if content, err := os.ReadFile(name); err != nil || string(content) != rule {
				t.Errorf("%s: %s has %q, %v", rule, name, content, err)
			}
		}
		n.gone(t, d.ID)
	}
}

// The time of a file decides here, so it must not become a later one on the way.
func TestVeryOldFileReplacesNothing(t *testing.T) {
	n := newShownNAS(t)
	d, err := n.Drops().Create(t.Context(), wire.NewDrop{Target: wire.Location{Connection: "c_nas", Path: "docs"}, OnConflict: wire.Update, Files: 1, Bytes: 3})
	if err != nil {
		t.Fatal(err)
	}
	p := wire.DropPiece{N: 1, Path: "a.txt", Size: 3, MTime: time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC)} // what Windows says for none
	if err := n.Drops().Write(t.Context(), d.ID, p, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if done := n.send(t, d.ID, 1); done.Files.Skipped != 1 || done.Files.Replaced != 0 {
		t.Errorf("the transfer is %+v", done.Files)
	}
	if got := n.server.Tree("/docs")["a.txt"]; got != "from the server" {
		t.Errorf("the server has %q", got)
	}
}

// What is copied to the disk on which the drops are needs its room twice.
func TestTargetsBesideTheDrops(t *testing.T) {
	n := newShownNAS(t)
	incoming := filepath.Join(n.home, "filebridge", ".incoming")
	if err := os.Mkdir(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[wire.Location]bool{
		n.here(""): true, n.here("gone"): false, {Connection: "c_nas", Path: "docs"}: false, {Connection: "c_gone"}: false,
		n.here("filebridge/NAS"): false, // a volume, in which nobody may look
	} {
		if got := n.isBeside(at, incoming); got != want {
			t.Errorf("%v: %t", at, got)
		}
	}
	if text := n.log.text.String(); strings.Contains(text, "trap") {
		t.Errorf("somebody has looked into the volume: %s", text)
	}
}

func TestDropsAreChecked(t *testing.T) {
	n := newShownNAS(t)
	create := func(at wire.Location) error {
		_, err := n.Drops().Create(t.Context(), wire.NewDrop{Target: at, OnConflict: wire.Replace})
		return err
	}
	for name, at := range map[string]wire.Location{
		"a path that leads out": {Connection: "c_nas", Path: "../x"}, "a slash at the end": {Connection: "c_nas", Path: "docs/"}, "a trash": {Connection: "c_nas", Path: ".filebridge-trash/op"},
		"a folder that shows a server": n.here("filebridge/NAS/more"), "the folder of the engine": at(n.state),
	} {
		wantField(t, name, create(at), wire.CodeBadRequest, "target")
	}
	if err := create(wire.Location{Connection: "c_gone"}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a connection that does not exist: %v", err)
	}
	// What is copied to where the drops are would be deleted with one of them.
	if err := os.Symlink("filebridge/.incoming", filepath.Join(n.home, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"filebridge/.incoming", "filebridge/.incoming/d_1", "link", "link/d_1/more"} {
		wantField(t, path, create(n.here(path)), wire.CodeBadRequest, "target")
		target := n.here(path)
		_, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: "c_nas", Path: "docs"}), Target: &target})
		wantField(t, "a transfer to "+path, err, wire.CodeBadRequest, "target")
	}
	if err := os.Remove(filepath.Join(n.home, "link")); err != nil {
		t.Fatal(err)
	}
	if all, err := os.ReadDir(filepath.Join(n.home, "filebridge")); err != nil || len(all) != 1 {
		t.Errorf("there is %v %v", all, err)
	}

	names := []string{"", "/a", "a/", "a//b", ".", "../a", "a/../../b", `a\..\b`, "．．", "nul\x00", ".filebridge-trash/a", "x/.filebridge-trash-1", "fb-" + strings.Repeat("a", 26) + ".partial"}
	files := map[string]string{}
	for _, name := range names {
		files[name] = "x"
	}
	id, refused := n.drop(t, wire.Location{Connection: "c_nas"}, files)
	for _, name := range names {
		if name == "．．" { // a name like all others here, and the queue decides
			continue
		}
		wantField(t, name, refused[name], wire.CodeBadRequest, "path")
		wantField(t, name+", as a folder", n.Drops().MakeFolder(t.Context(), id, name), wire.CodeBadRequest, "path")
	}
	if err := n.Drops().Delete(t.Context(), id); err != nil {
		t.Error(err)
	}
	n.gone(t, id)
}

// Nothing is shown where the files are.
func TestNoVolumeAmongDrops(t *testing.T) {
	n := newShownNAS(t)
	incoming := filepath.Join(n.home, "filebridge", ".incoming")
	link := filepath.Join(n.home, "link")
	if err := os.Symlink("filebridge", link); err != nil {
		t.Fatal(err)
	}
	for _, exists := range []bool{false, true} {
		for _, place := range []string{incoming, filepath.Join(incoming, "NAS"), filepath.Join(link, ".incoming")} {
			_, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Path: "docs", Name: "other", Place: place, ReadOnly: true})
			wantField(t, place, err, wire.CodeBadRequest, "place")
		}
		if !exists {
			id, _ := n.drop(t, wire.Location{Connection: "c_nas"}, nil)
			if err := n.Drops().Delete(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}
	}

}

// Nothing is kept in a folder that shows a server: the engine would wait for itself.
func TestNoDropsInAVolume(t *testing.T) {
	n := newShownNAS(t)
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := n.Volumes().Remove(t.Context(), n.volume.ID); err != nil {
		t.Fatal(err)
	}
	all, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Path: "docs", Name: "all", Place: filepath.Join(n.home, "filebridge"), ReadOnly: true})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), all.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	_, err = n.Drops().Create(t.Context(), wire.NewDrop{Target: wire.Location{Connection: "c_nas"}})
	if wire.CodeOf(err) != wire.CodeCannotWrite || !strings.Contains(err.Error(), "“all” is shown there") {
		t.Errorf("the folder of the drops is in a volume: %v", err)
	}
	if err := n.realCore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	if text := n.log.text.String(); strings.Contains(text, "trap") {
		t.Errorf("somebody has looked into the volume: %s", text)
	}
}

// The files of a page wait as they are, so they do not wait in an encrypted folder. What waits there already is copied, and goes.
func TestNoDropsInAnEncryptedFolder(t *testing.T) {
	n := newShownNAS(t)
	files, target := map[string]string{"a.txt": "a"}, wire.Location{Connection: "c_nas", Path: "docs"}
	id, _ := n.drop(t, target, files)
	if err := n.store.Add(encrypted("c_vault", "a password", reference("", wire.LocalID, n.here("filebridge").Path))); err != nil {
		t.Fatal(err)
	}
	_, err := n.Drops().Create(t.Context(), wire.NewDrop{Target: target})
	if wire.CodeOf(err) != wire.CodeCannotWrite || !strings.Contains(err.Error(), "in the encrypted folder “c_vault”") {
		t.Errorf("files would wait in an encrypted folder: %v", err)
	}
	if done := n.send(t, id, len(files)); done.Files.Done != 1 {
		t.Errorf("got %+v", done)
	}
	n.gone(t, id)
}

func TestIncomingFolder(t *testing.T) {
	t.Setenv("HOME", "/home/ada")
	for home, want := range map[string]string{"": "/home/ada/filebridge/.incoming", "/tmp/trial": "/tmp/trial/.incoming"} {
		if got := incomingFolder(home); got != want {
			t.Errorf("%q: %s", home, got)
		}
	}
	t.Setenv("HOME", "")
	if got := incomingFolder(""); got != "" {
		t.Errorf("without a home folder: %s", got)
	}
}

// Files that a page is still handing over wait for a connection as a transfer does, so they end up at no other place without a question.
func TestDropWhileItsConnectionChanges(t *testing.T) {
	n := newShownNAS(t)
	id, _ := n.drop(t, wire.Location{Connection: "c_nas", Path: "docs"}, map[string]string{"new.txt": "one"})
	asked := func() wire.Uses {
		t.Helper()
		_, err := n.Update(t.Context(), "c_nas", wire.ConnectionChange{Root: new("/docs")})
		e, _ := err.(*wire.Error)
		if e == nil || e.Code != wire.CodeInUse || !e.Details.SameFiles { // also about the volume
			t.Fatalf("got %v, want the question about the files", err)
		}
		return *e.Details.Uses
	}
	if got := asked(); got != (wire.Uses{Transfers: 1}) {
		t.Errorf("while the files are handed over: %+v", got)
	}
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{false, true} { // all that was handed over would be lost
		err := n.Delete("c_nas", force)
		if e, _ := err.(*wire.Error); e == nil || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Uses == nil || *e.Details.Uses != (wire.Uses{Transfers: 1}) {
			t.Errorf("the connection can be deleted: %v", err)
		}
	}
	if err := n.Drops().Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if got := asked(); got != (wire.Uses{}) {
		t.Errorf("without them: %+v", got)
	}
	if err := n.Delete("c_nas", false); err != nil {
		t.Error(err)
	}
}

// The folders of the user can have two paths, and the next engine is started with the other one. It knows its drops all the same: what a page
// has not sent goes, and what has failed stays.
func TestDropsAfterAnotherPathToTheSameFolders(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read everything")
	}
	n := newShownNAS(t)
	target := wire.Location{Connection: "c_nas", Path: "docs"}
	unsent, _ := n.drop(t, target, map[string]string{"private.txt": "one"})
	id, _ := n.drop(t, target, map[string]string{"good": "good"})
	folder := filepath.Join(n.home, "filebridge", ".incoming", id)
	closed := filepath.Join(folder, "closed") // nobody tries a second time to read such a folder, so this is quick
	if err := errors.Join(os.Mkdir(closed, 0o700), os.WriteFile(filepath.Join(closed, "bad"), []byte("bad"), 0o600), os.Chmod(closed, 0)); err != nil {
		t.Fatal(err)
	}
	if done := n.send(t, id, 1); done.Files.Done != 1 || done.Files.Failed != 1 {
		t.Fatalf("the first try: %+v", done.Files)
	}
	// The next engine deletes the other file when it has looked at the drop.
	if err := errors.Join(n.realCore.Close(), os.Chmod(closed, 0o700), os.WriteFile(filepath.Join(folder, "other"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	if err := errors.Join(os.Symlink(n.home, filepath.Join(links, "home")), os.Symlink(n.state, filepath.Join(links, "state"))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(links, "home"))
	n.state = filepath.Join(links, "state")
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	n.gone(t, unsent)
	n.gone(t, id+"/other")
	if _, err := os.Stat(filepath.Join(closed, "bad")); err != nil {
		t.Fatalf("what has failed is gone: %v", err)
	}
	sent, err := n.Drops().Send(t.Context(), id, 1)
	if err == nil {
		_, err = n.Transfers().Retry(t.Context(), sent.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	if done := n.ended(t, sent.ID); done.Files.Done != 2 || done.Files.Failed != 0 {
		t.Errorf("the second try: %+v", done.Files)
	}
	n.gone(t, id)
}
