//go:build unix

package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What the tests about moving, deleting and the trash have in common. They believe nothing that the
// engine says about files: they look at the disk, also at that of a server.

// place is a folder of the disk and the connection through which the engine gets there.
type place struct {
	*engine
	root       string
	connection string
	remote     bool        // the files are on a server
	untidy     bool        // whether the empty folder of an operation can stay, as over WebDAV or after a kill
	server     *diskServer // nil for this computer, and for servers of another kind
}

func onThisComputer(e *engine, root string) *place {
	e.t.Helper()
	return &place{engine: e, root: root, connection: throughLens(e, root, e.add("local", plain.at(root), nil))}
}

// overSFTP starts a server for the place, with the files in the hands of the given program.
func overSFTP(e *engine, root, program string) *place {
	e.t.Helper()
	server := startDiskServer(e.t, plain.at(root), program)
	return &place{engine: e, root: root, connection: throughLens(e, root, e.addTrustedWith(server.options())), remote: true, server: server}
}

// lensVariable puts a connection that is built on another one in front of every place, so that all tests about files go through it:
//
//	alias     a folder of another connection
//	chain     five of them, one behind the other
//	combine   a part of a connection that shows several folders side by side
//	crypt     an encrypted folder; what is in it already is encrypted before
//	readable  the same, with names that everybody can read
//
// Tests look at the disk through plain, which knows the key of the last two. What cannot pass with them is in notEncrypted.
const lensVariable = "FILEBRIDGE_LENS"

// throughLens returns the id of the connection through which a test uses another one, which shows the folder root.
func throughLens(e *engine, root, id string) string {
	e.t.Helper()
	builtOn := func(typ string, on ...wire.Reference) string {
		made, err := e.create(wire.NewConnection{Label: "through " + typ, Type: typ, BuildsOn: on})
		if err != nil {
			e.t.Fatal(err)
		}
		return made.ID
	}
	switch kind := os.Getenv(lensVariable); kind {
	case "":
		return id
	case "alias":
		return builtOn("alias", wire.Reference{Connection: id})
	case "chain":
		for range 5 {
			id = builtOn("alias", wire.Reference{Connection: id})
		}
		return id
	case "combine":
		all := builtOn("combine", wire.Reference{Connection: id, Name: "files"}, wire.Reference{Connection: wire.LocalID, Path: "nothing", Name: "other"})
		return builtOn("alias", wire.Reference{Connection: all, Path: "files"})
	case "crypt", "readable":
		skipIfNotEncrypted(e.t)
		settings := map[string]string{}
		if kind == "readable" {
			settings["filename_encryption"] = "off"
		}
		encryptFolder(e.t, root, vaultPassword, settings)
		options := maps.Clone(settings)
		options["password"] = vaultPassword
		n := wire.NewConnection{Label: "through crypt", Type: "crypt", Options: options, BuildsOn: []wire.Reference{{Connection: id}}}
		add := func() ([]byte, error) { // the only answer that may have the password
			return e.Raw(e.t.Context(), http.MethodPost, "/v1/connections", n)
		}
		answer, err := add()
		if wire.CodeOf(err) == wire.CodeExists { // another way to such a folder, or to one in it, is no new one if something there opens
			const name = "for a moment"
			put(e.t, root, map[string]string{name: "x"})
			answer, err = add()
			err = errors.Join(err, plain.Remove(filepath.Join(root, name)))
		}
		var made wire.Created
		if err := errors.Join(err, json.Unmarshal(answer, &made)); err != nil {
			e.t.Fatal(err)
		}
		e.secrets = append(e.secrets, vaultPassword)
		if kind == "crypt" {
			root := plain.at(root)
			e.t.Cleanup(func() { nothingPlain(e.t, root) })
		}
		return made.ID
	default:
		e.t.Fatalf("%s=%s is not known", lensVariable, kind)
		return ""
	}
}

// atEveryPlace runs a test on this computer and over SFTP, each time with an engine of its own.
func atEveryPlace(t *testing.T, test func(t *testing.T, p *place)) {
	t.Helper()
	t.Parallel()
	t.Run("on this computer", func(t *testing.T) {
		t.Parallel()
		test(t, onThisComputer(start(t), t.TempDir()))
	})
	overEverySFTP(t, test)
}

// overEverySFTP runs a test with each program that can have the files.
func overEverySFTP(t *testing.T, test func(t *testing.T, p *place)) {
	t.Helper()
	t.Run("over SFTP", func(t *testing.T) {
		t.Parallel()
		test(t, overSFTP(start(t), t.TempDir(), ""))
	})
	t.Run("over SFTP with OpenSSH", func(t *testing.T) {
		t.Parallel()
		program := openSSH()
		if program == "" {
			t.Skip("the program of OpenSSH for files is not installed")
		}
		test(t, overSFTP(start(t), t.TempDir(), program))
	})
}

func (p *place) at(path string) wire.Location {
	return wire.Location{Connection: p.connection, Path: path}
}

func (p *place) to(path string) *wire.Location {
	at := p.at(path)
	return &at
}

func (p *place) disk(path string) string { return filepath.Join(p.root, path) }

// put writes files. The content of a file is its value, a path that ends with / is a folder, and a
// value that begins with -> makes a link. Every file gets a time in the past.
func put(t *testing.T, root string, things map[string]string) {
	t.Helper()
	var all, links []string // the links come last, because their names can depend on what they lead to
	for _, name := range slices.Sorted(maps.Keys(things)) {
		if strings.HasPrefix(things[name], "-> ") {
			links = append(links, name)
		} else {
			all = append(all, name)
		}
	}
	for _, name := range append(all, links...) {
		full, content := filepath.Join(root, name), things[name]
		if err := plain.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		var err error
		if target, ok := strings.CutPrefix(content, "-> "); ok {
			err = plain.Symlink(target, full)
		} else if strings.HasSuffix(name, "/") {
			err = plain.MkdirAll(full, 0o700)
		} else if err = plain.WriteFile(full, []byte(content), 0o600); err == nil {
			err = plain.Chtimes(full, past, past)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// past is long enough ago that no program makes up this time by itself.
var past = time.Date(2019, 5, 17, 8, 30, 21, 123456000, time.UTC)

const changedAt = " changed "

// inventory describes everything below a folder: kind, rights, content, time, and the number that
// the disk has given it. A rename leaves all of that as it is, and a copy does not. What is in the
// folders busy is left out, because it changes all the time.
func inventory(t *testing.T, root string, busy ...string) tree {
	t.Helper()
	all := tree{}
	err := plain.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil || full == root {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		if mode.IsDir() && operationFolder.MatchString(d.Name()) {
			mode &^= 0o077 // an erase over SFTP takes the rights of all others there, because it works in it
		}
		text := fmt.Sprintf("%s number %d", mode, info.Sys().(*syscall.Stat_t).Ino)
		switch {
		case info.Mode().IsRegular():
			content, err := describe(full)
			if err != nil {
				return err
			}
			text += " " + content
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := plain.Readlink(full)
			if err != nil {
				return err
			}
			text += " -> " + target
		}
		name := full[len(root)+1:]
		all[name] = text + changedAt + info.ModTime().UTC().Format(time.RFC3339Nano)
		if slices.Contains(busy, name) {
			all.anyTime(name)
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func isFolder(text string) bool { return strings.HasPrefix(text, "d") }

// anyTime takes the time out of what inventory says about a folder. It changes whenever something
// in the folder gets another name.
func (all tree) anyTime(folder string) {
	if text, ok := all[folder]; ok {
		all[folder], _, _ = strings.Cut(text, changedAt)
	}
}

// rename is what a test expects to have happened to one thing.
type rename struct{ from, to string }

// after returns what is there when the renames have been done, one after the other, and when the
// folders made are new. Nobody can know the number of a new folder.
func (all tree) after(t *testing.T, made []string, renames ...rename) tree {
	t.Helper()
	want := maps.Clone(all)
	for _, folder := range made {
		want[folder] = newFolder
		want.anyTime(path.Dir(folder))
	}
	for _, r := range renames {
		moved, below := tree{}, r.from+"/"
		for name, text := range want {
			if name == r.from || strings.HasPrefix(name, below) {
				moved[r.to+name[len(r.from):]] = text
				delete(want, name)
			}
		}
		if len(moved) == 0 {
			t.Fatalf("%q was never there, so this test is wrong", r.from)
		}
		if _, ok := want[r.to]; ok {
			t.Fatalf("%q is there already, so this test is wrong", r.to)
		}
		maps.Copy(want, moved)
		want.anyTime(path.Dir(r.from))
		want.anyTime(path.Dir(r.to))
	}
	return want
}

const newFolder = "d a new folder"

// want compares the disk with what a test expects, and returns what is there.
func (p *place) want(want tree) tree {
	p.t.Helper()
	return wantInventory(p.t, p.root, want)
}

func wantInventory(t *testing.T, root string, want tree, busy ...string) tree {
	t.Helper()
	got := inventory(t, root, busy...)
	compared := maps.Clone(got)
	for name, text := range want {
		if text == newFolder && isFolder(got[name]) {
			compared[name] = newFolder
		} else if isFolder(text) && !strings.Contains(text, changedAt) {
			compared.anyTime(name)
		}
	}
	compareTrees(t, "the disk", compared, want)
	return got
}

// ask sends a request for a transfer.
func (e *engine) ask(n wire.NewTransfer) (wire.Transfer, error) {
	var t wire.Transfer
	err := e.do(http.MethodPost, "/v1/transfers", n, &t)
	return t, err
}

// begin sends a request that has to be accepted, and returns the id of the transfer.
func (e *engine) begin(n wire.NewTransfer) string {
	e.t.Helper()
	t, err := e.ask(n)
	if err != nil {
		e.t.Fatalf("%s: %v", n.Operation, err)
	}
	if t.Operation != n.Operation {
		e.t.Errorf("the transfer says that it is a %q, not a %q", t.Operation, n.Operation)
	}
	return t.ID
}

func (p *place) move(folder string, sources ...wire.Source) string {
	p.t.Helper()
	return p.begin(wire.NewTransfer{Operation: wire.OperationMove, Sources: sources, Target: p.to(folder)})
}

// rename gives something a new name in its folder.
func (p *place) rename(source wire.Source, name string) string {
	p.t.Helper()
	return p.begin(p.renaming(source, name))
}

func (p *place) renaming(source wire.Source, name string) wire.NewTransfer {
	return wire.NewTransfer{Operation: wire.OperationMove, Sources: []wire.Source{source}, Target: p.to(folderOf(source.Path)), Name: name}
}

func (p *place) remove(sources ...wire.Source) string {
	p.t.Helper()
	return p.begin(wire.NewTransfer{Operation: wire.OperationDelete, Sources: sources})
}

// folderOf returns the path of the folder that something is in, which is empty for the root.
func folderOf(at string) string {
	if folder := path.Dir(at); folder != "." {
		return folder
	}
	return ""
}

// restore brings back what a transfer has put into the trash.
func (e *engine) restore(id string) string {
	e.t.Helper()
	return e.transfer(http.MethodPost, id, "/restore").ID
}

// restoreEntries brings back some things from the trash.
func (e *engine) restoreEntries(ids ...string) (wire.Transfer, error) {
	var t wire.Transfer
	err := e.do(http.MethodPost, "/v1/trash/restore", wire.RestoreTrash{IDs: ids}, &t)
	return t, err
}

// sources names things without anything that was seen of them.
func (p *place) sources(paths ...string) []wire.Source {
	var all []wire.Location
	for _, at := range paths {
		all = append(all, p.at(at))
	}
	return wire.Sources(all...)
}

// shown returns the content of a folder in the way in which a client sends it: with everything
// that the engine has shown of it. The list has to be complete.
func (p *place) shown(folder string) (all []wire.Source) {
	p.t.Helper()
	l, err := p.list(p.connection, folder)
	if err != nil || !l.Complete {
		p.t.Fatalf("the list of %q: %v, %q", folder, err, l.Warnings)
	}
	for _, entry := range l.Entries {
		all = append(all, wire.Source{Location: p.at(entry.Path), Kind: entry.Kind, Size: entry.Size, MTime: entry.MTime})
	}
	return all
}

// trash returns everything that the engine says about the trash of the place, the newest first.
func (p *place) trash() (all []wire.TrashEntry) {
	p.t.Helper()
	query := url.Values{"connection": {p.connection}}
	for {
		var page wire.Trash
		if err := p.do(http.MethodGet, "/v1/trash?"+query.Encode(), nil, &page); err != nil {
			p.t.Fatal(err)
		}
		all = append(all, page.Entries...)
		if page.Next == nil {
			return all
		}
		query.Set("cursor", *page.Next)
	}
}

// whole waits for the end of a transfer that has to do everything it was asked for, by renames. It
// returns the items by the paths of their sources.
func (e *engine) whole(id string, things int) map[string]wire.TransferItem {
	e.t.Helper()
	items := e.wholeWithWarnings(id, things)
	if t := e.transfer(http.MethodGet, id, ""); len(t.Warnings) != 0 {
		e.t.Errorf("there are warnings: %s", summary(t))
	}
	return items
}

// summary describes a transfer that can have thousands of sources.
func summary(t wire.Transfer) string {
	text := fmt.Sprintf("%s %s is %s, %+v, %d in the trash, warnings %q", t.Operation, t.ID, t.State, t.Files, t.InTrash, t.Warnings)
	if t.Reason != nil {
		text += fmt.Sprintf(", because of %s: %s", t.Reason.Code, t.Reason.Message)
	}
	if len(t.Sources) > 0 {
		text += fmt.Sprintf(", %q and %d more", t.Sources[0].Path, len(t.Sources)-1)
	}
	return text
}

// wholeWithWarnings is whole for things that a server does not show at their new place.
func (e *engine) wholeWithWarnings(id string, things int) map[string]wire.TransferItem {
	e.t.Helper()
	t := e.finished(id)
	if t.Files != (wire.FileCounts{Total: int64(things), Done: int64(things)}) || t.Bytes != (wire.ByteCounts{}) || t.Speed != 0 || t.ETA != nil || t.Reason != nil || !t.Scanned || t.FinishedAt == nil {
		e.t.Errorf("not all of %d things are done: %s; %+v, speed %d, ETA %v, scanned %t, ended %v", things, summary(t), t.Bytes, t.Speed, t.ETA, t.Scanned, t.FinishedAt)
	}
	items, problems := map[string]wire.TransferItem{}, 0
	for _, item := range e.items(id, "") {
		if item.State != wire.ItemDone || item.Verified != "moved" || item.Error != nil {
			if problems++; problems <= 5 {
				e.t.Errorf("%q: %+v, %+v", item.Source.Path, item, item.Error)
			}
		}
		items[item.Source.Path] = item
	}
	if len(items) != things {
		e.t.Errorf("the transfer has %d items, want %d", len(items), things)
	}
	return items
}

// leftAlone waits for the end of a transfer that must not touch its only thing, and returns the
// reason.
func (e *engine) leftAlone(id string) wire.ErrorPayload {
	e.t.Helper()
	t := e.finished(id)
	failed := e.items(id, wire.ItemFailed)
	if t.Files != (wire.FileCounts{Total: 1, Failed: 1}) || len(failed) != 1 || failed[0].Error == nil {
		e.t.Fatalf("not one failure with a reason: %s, %+v", summary(t), e.items(id, ""))
	}
	return *failed[0].Error
}

var operationFolder = regexp.MustCompile(`^(\d{4}-\d\d-\d\d_\d{6})_([a-z0-9]{8,})$`)

// trashOf returns the folder in which the things are that a transfer has deleted in a folder. Only
// the disk is asked. The names have to be those of the design, because people and other programs
// find out from them what was where and when.
func (p *place) trashOf(folder, id string) string {
	p.t.Helper()
	t, trash := p.transfer(http.MethodGet, id, ""), path.Join(folder, ".filebridge-trash")
	entries, err := plain.ReadDir(p.disk(trash))
	if err != nil {
		p.t.Fatalf("there is no trash: %v", err)
	}
	for _, entry := range entries {
		parts := operationFolder.FindStringSubmatch(entry.Name())
		if parts == nil {
			p.t.Errorf("a folder in the trash is called %q", entry.Name())
		} else if strings.HasSuffix(id, parts[2]) {
			if want := t.CreatedAt.UTC().Format("2006-01-02_150405"); parts[1] != want {
				p.t.Errorf("the folder in the trash has the time %s, want %s", parts[1], want)
			}
			return path.Join(trash, entry.Name())
		}
	}
	p.t.Fatalf("nothing in %s belongs to the transfer %s: %v", trash, id, entries)
	return ""
}

// tidyTrash looks at what is left of the trash of a folder when everything is back. On this
// computer that is nothing. On a server empty folders may stay, and then they are deleted here.
func (p *place) tidyTrash(folder string) {
	p.t.Helper()
	trash := p.disk(path.Join(folder, ".filebridge-trash"))
	left, err := plain.ReadDir(trash)
	// The engine removes them right after the transfer has ended.
	for deadline := time.Now().Add(20 * time.Second); err == nil && !p.untidy && (len(left) != 0 || !p.remote) && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		left, err = plain.ReadDir(trash)
	}
	if os.IsNotExist(err) {
		return
	}
	if p.untidy {
		left = slices.DeleteFunc(left, func(operation fs.DirEntry) bool {
			at := filepath.Join(trash, operation.Name())
			err := plain.Remove(at)
			if err == nil || os.IsNotExist(err) { // the engine can be just at it
				return true
			}
			in, listErr := plain.ReadDir(at)
			p.t.Logf("%v; in it are %v, %v", err, in, listErr)
			return false
		})
	}
	if err != nil || len(left) != 0 || !p.remote && !p.untidy {
		p.t.Errorf("the trash of %q is still there, with %v, %v", folder, left, err)
		return
	}
	if err := plain.Remove(trash); err != nil && !os.IsNotExist(err) {
		p.t.Error(err)
	}
}

// wantTrash compares the list of the trash with what a test knows from the disk: the place of every
// thing by its old path. It returns the entries by their old paths.
func (p *place) wantTrash(want map[string]string) map[string]wire.TrashEntry {
	p.t.Helper()
	return p.wantEntries(p.trash(), want)
}

func (p *place) wantEntries(all []wire.TrashEntry, want map[string]string) map[string]wire.TrashEntry {
	p.t.Helper()
	got, entries := map[string]string{}, map[string]wire.TrashEntry{}
	for _, entry := range all {
		if _, twice := got[entry.Path]; twice || entry.ID == "" || entry.Connection != p.connection || entry.Restoring ||
			time.Since(entry.DeletedAt).Abs() > time.Hour {
			p.t.Errorf("an entry of the trash: %+v", entry)
		}
		got[entry.Path], entries[entry.Path] = entry.Place, entry
	}
	compareTrees(p.t, "the list of the trash", got, want)
	return entries
}
