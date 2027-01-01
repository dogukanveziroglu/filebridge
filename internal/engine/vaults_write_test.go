//go:build unix

package engine

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/text/unicode/norm"
)

// inVaultNow reads a vault with the package cryptomator alone, out of what the connection below has. It also fails for everything in it that no app would
// have written, and for anything of ours that is left.
func inVaultNow(t *testing.T, l *through, base wire.Location, passphrase string) map[string]string {
	t.Helper()
	tr := testvault.Tree{}
	if base.Connection == wire.LocalID {
		root := "/" + base.Path
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if name, _ := filepath.Rel(root, path); err == nil && name != "." {
				if tr[name] = nil; !d.IsDir() {
					var content []byte
					content, err = os.ReadFile(path)
					tr[name] = append([]byte{}, content...)
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return opensAs(t, tr, passphrase)
	}
	var read func(at wire.Location, path string)
	read = func(at wire.Location, path string) {
		listing, err := l.List(t.Context(), at)
		if err != nil || !listing.Complete {
			t.Fatalf("%+v: %+v, %v", at, listing, err)
		}
		for _, e := range listing.Entries {
			in, name := wire.Location{Connection: at.Connection, Path: e.Path}, strings.Trim(path+"/"+e.Name, "/")
			if e.Kind == wire.Folder {
				tr[name] = nil
				read(in, name)
				continue
			}
			content, _, err := l.Whole(t.Context(), in, 1<<22)
			if err != nil {
				t.Fatalf("%+v: %v", in, err)
			}
			tr[name] = append([]byte{}, content...)
		}
	}
	read(base, "")
	return opensAs(t, tr, passphrase)
}

func opensAs(t *testing.T, tr testvault.Tree, passphrase string) map[string]string {
	t.Helper()
	plain, err := tr.Plain(passphrase)
	if err != nil {
		t.Fatalf("no app would open this: %v", err)
	}
	return plain
}

// model is what has to be in a vault, in the words of testvault.Tree.Plain.
type model map[string]string

func (m model) moves(from, to string) {
	for path, is := range maps.Clone(m) {
		if rest, isIn := strings.CutPrefix(path, from); isIn && (rest == "" || rest[0] == '/') {
			delete(m, path)
			m[to+rest] = is
		}
	}
}

func (m model) diff(now map[string]string) string {
	var all []string
	show := func(s string) string { return fmt.Sprintf("%.60q", s) }
	for path, is := range m {
		if now[path] != is {
			all = append(all, fmt.Sprintf("%s is %s and has to be %s", show(path), show(now[path]), show(is)))
		}
	}
	for path, is := range now {
		if _, known := m[path]; !known {
			all = append(all, fmt.Sprintf("%s is %s and has to be nowhere", show(path), show(is)))
		}
	}
	slices.Sort(all)
	return strings.Join(all, "\n")
}

// long is a name with so many bytes.
func long(size int, end string) string { return strings.Repeat("long name ", 30)[:size-len(end)] + end }

// TestWritingInVaults changes things in each place in which a vault can be, in every way that the queue knows, and reads the vault after each change
// with the package cryptomator alone.
func TestWritingInVaults(t *testing.T) {
	f := newInFolders(t)
	bases := map[string]wire.Location{
		"c_disk":   {Connection: wire.LocalID, Path: inBuiltIn(f.folder) + "/v"},
		"c_hidden": {Connection: "c_vault", Path: "v"}, "c_shown": {Connection: "c_readable", Path: "v"},
		"c_parts": {Connection: wire.LocalID, Path: inBuiltIn(f.folder) + "/v"},
	}
	for _, root := range f.at {
		if root.Connection == "c_twice" { // see TestNothingIsWrittenInAVault
			continue
		}
		t.Run(root.Connection, func(t *testing.T) { f.writesIn(t, root, bases[root.Connection]) })
	}
}

func (f *inFolders) writesIn(t *testing.T, root, base wire.Location) {
	middle := 146
	if root.Connection == "c_hidden" { // a name that is not shortened has 220 bytes there, and an encrypted folder takes 143, which are 140 of ours
		middle = 82
	}
	l, ctx := f.l, t.Context()
	in := func(path string) wire.Location {
		return wire.Location{Connection: root.Connection, Path: strings.Trim(root.Path+"/"+path, "/")}
	}
	m := model{}
	for path, is := range inVaultNow(t, l, base, "inner") {
		m[path] = is
	}
	checks := func(what string) {
		t.Helper()
		if diff := m.diff(inVaultNow(t, l, base, "inner")); diff != "" {
			t.Fatalf("after %s:\n%s", what, diff)
		}
		shop := base
		shop.Path += "/.filebridge-trash"
		if left, err := l.List(ctx, shop); err == nil {
			for _, e := range left.Entries {
				if !strings.HasPrefix(e.Name, "2027-") && e.Name != "steps" {
					t.Fatalf("after %s, %s is left", what, e.Path)
				}
			}
		}
	}
	checks("nothing")
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	items := 0
	item := func() string { items++; return fmt.Sprintf("i%025d", items) }
	source := func(content string) wire.Location {
		at := filepath.Join(f.folder, "docs", "source")
		must("a source", os.WriteFile(at, []byte(content), 0o600))
		return wire.Location{Connection: wire.LocalID, Path: inBuiltIn(at)}
	}
	operations := []string{"2027-01-02_030405_abcdefghijkl", "2027-01-02_030406_abcdefghijkl"}
	if root.Connection != "c_disk" { // the others are about the way there
		operations = operations[1:]
	}
	for _, operation := range operations {
		folder := root.Connection + " " + operation
		names := []string{"short", long(middle, ".txt"), long(147, ".txt"), long(255, ".txt"), "u\u0308 " + long(200, "")}
		must("MakeFolder", l.MakeFolder(ctx, in(folder+"/deep/er/"+names[3])))
		for path := folder + "/deep/er/" + names[3]; path != ""; path = path[:max(strings.LastIndexByte(path, '/'), 0)] {
			m[path] = "folder"
		}
		checks("new folders")
		must("MakeFolder once more", l.MakeFolder(ctx, in(folder+"/deep")))
		for _, name := range names {
			path := folder + "/" + name
			plain := norm.NFC.String(path)
			if _, err := l.NewFile(ctx, in(folder+"/deep/"+name), nil); err != nil {
				t.Fatalf("NewFile: %v", err)
			}
			m[norm.NFC.String(folder+"/deep/"+name)] = "file "
			if _, err := l.NewFile(ctx, in(folder+"/deep/"+name), nil); !errors.Is(err, queue.ErrExists) {
				t.Fatalf("a second new file: %v", err)
			}
			checks("a new file")
			content := textOf(33_000 + len(name))
			r, err := copies(t, l, source(content), in(path))
			must("a copy", err)
			if r.Size != int64(len(content)) || r.Content() != hashOf(content) {
				t.Errorf("the receipt is %+v", r)
			}
			m[plain] = "file " + content
			checks("a copy")
			if _, err := copies(t, l, source("other"), in(path)); !errors.Is(err, queue.ErrExists) {
				t.Fatalf("a second copy: %v", err)
			}
			checks("a copy to a name that is taken")
			if e, err := l.Look(ctx, in(path)); err != nil || *e.Size != int64(len(content)) {
				t.Fatalf("Look: %+v, %v", e, err)
			}

			// It is replaced, and the old one is in the trash.
			trash, err := l.TrashFolder(ctx, in(folder), operation)
			must("TrashFolder", err)
			u := queue.Upload{Item: item(), Source: source("new " + content), Target: in(path), Replaces: true}
			u.Seen, err = l.Stat(ctx, u.Source)
			must("Stat", err)
			if r, err = l.Upload(ctx, u, func(queue.Progress) {}); err != nil {
				t.Fatalf("Upload: %v", err)
			}
			seen, err := l.Look(ctx, in(path))
			must("Look", err)
			old := trash + "/old " + name
			if len("old "+name) > 255 {
				old = trash + "/old"
			}
			kept, err := l.Replace(ctx, u, r, queue.Old{Place: old, Seen: &seen})
			if err != nil || kept.Old == nil || *kept.Old.Size != int64(len(content)) || kept.Old.Path != old {
				t.Fatalf("Replace: %+v, %v", kept.Old, err)
			}
			m[plain] = "file new " + content
			checks("a replacement")
			if got, _, err := l.Whole(ctx, wire.Location{Connection: root.Connection, Path: old}, 1<<20); err != nil || string(got) != content {
				t.Fatalf("the old one has %d bytes, %v", len(got), err)
			}

			// Another name of each length, in the same folder and in another one, and back.
			for _, other := range names {
				from, to := path, folder+"/deep/er/"+names[3]+"/"+other
				must("Move", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(from).Path, To: in(to).Path, Kind: wire.File}))
				m.moves(norm.NFC.String(from), norm.NFC.String(to))
				checks("a move from " + from + " to " + to)
				must("Move back", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(to).Path, To: in(from).Path, Kind: wire.File}))
				m.moves(norm.NFC.String(to), norm.NFC.String(from))
				checks("a move back")
			}
			if err := l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(path).Path, To: in(folder + "/deep/" + name).Path, Kind: wire.File}); !errors.Is(err, queue.ErrExists) {
				t.Fatalf("a move to a name that is taken: %v", err)
			}
			checks("a move that was refused")

			// Into the trash, back, and there again for good.
			place := trash + "/" + name
			must("delete", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(path).Path, To: place, Kind: wire.File}))
			delete(m, plain)
			checks("a deletion")
			must("put back", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: place, To: in(path).Path, Kind: wire.File}))
			m[plain] = "file new " + content
			checks("the way back")
			must("delete", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(path).Path, To: place, Kind: wire.File}))
			delete(m, plain)
			gone, err := l.Look(ctx, wire.Location{Connection: root.Connection, Path: place})
			must("Look in the trash", err)
			was, err := l.Look(ctx, wire.Location{Connection: root.Connection, Path: old})
			must("Look in the trash", err)
			wrong := *gone.Size + 1
			if ends := erases(t, l, root.Connection, trash, queue.Erased{ID: item(), Name: name, Kind: wire.File, Size: &wrong}); wire.CodeOf(ends[name]) != wire.CodeChanged {
				t.Fatalf("another file was deleted for good: %v", ends)
			}
			ends := erases(t, l, root.Connection, trash, queue.Erased{ID: item(), Name: name, Kind: wire.File, Size: gone.Size, MTime: gone.MTime},
				queue.Erased{ID: item(), Name: lastName(old), Kind: wire.File, Size: was.Size, MTime: was.MTime})
			if len(ends) != 2 || ends[name] != nil || ends[lastName(old)] != nil {
				t.Fatalf("Erase: %v", ends)
			}
			checks("a deletion for good")
			l.Tidy(ctx, wire.Location{Connection: root.Connection, Path: trash})
			if _, err := l.Folder(ctx, wire.Location{Connection: root.Connection, Path: trash}); wire.CodeOf(err) != wire.CodePathNotFound || err == nil {
				t.Fatalf("the folder in the trash is still there: %v", err)
			}
		}

		// The same with a folder that has something in it, and with a link.
		_, err := copies(t, l, source("in a folder"), in(folder+"/deep/er/file"))
		must("a copy", err)
		m[folder+"/deep/er/file"] = "file in a folder"
		for kind, first := range map[wire.EntryKind]string{wire.Folder: folder + "/deep", wire.Link: "work/link"} {
			if _, isThere := m[first]; !isThere { // the same vault has come through another connection before
				continue
			}
			at := first
			for _, other := range append(names, lastName(first)) {
				to := folder + " " + other
				if len(to) > 255 || middle < 146 && len(to) > middle && len(to) < 147 {
					to = other
				}
				must("Move", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(at).Path, To: in(to).Path, Kind: kind}))
				m.moves(norm.NFC.String(at), norm.NFC.String(to))
				checks("a move of a folder or link")
				at = to
			}
			if err := l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(at).Path, To: in(at + "/er/into itself").Path, Kind: kind}); err == nil {
				t.Fatalf("%q went into itself", at)
			}
			checks("a move into itself")
			trash, err := l.TrashFolder(ctx, in(""), operation)
			must("TrashFolder", err)
			must("delete", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(at).Path, To: trash + "/" + lastName(at), Kind: kind}))
			was := maps.Clone(m)
			for path := range was {
				if path == at || strings.HasPrefix(path, at+"/") {
					delete(m, path)
				}
			}
			checks("a deletion of a folder or link")
			if operation != operations[len(operations)-1] {
				must("put back", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: trash + "/" + lastName(at), To: in(at).Path, Kind: kind}))
				m = was
				checks("the way back of a folder or link")
				if kind == wire.Link {
					must("Move", l.Move(ctx, queue.Move{Item: item(), Connection: root.Connection, From: in(at).Path, To: in("work/link").Path, Kind: kind}))
					m.moves(at, "work/link")
				}
				l.Tidy(ctx, wire.Location{Connection: root.Connection, Path: trash})
				continue
			}
			if ends := erases(t, l, root.Connection, trash, queue.Erased{ID: item(), Name: lastName(at), Kind: kind}); len(ends) != 1 || ends[lastName(at)] != nil {
				t.Fatalf("Erase: %v", ends)
			}
			checks("a deletion of a folder or link for good")
			l.Tidy(ctx, wire.Location{Connection: root.Connection, Path: trash})
		}
	}
	// Nothing but what belongs to the folders that are still there is at the server.
	places, folders := 0, 1
	halves, err := l.List(ctx, wire.Location{Connection: base.Connection, Path: base.Path + "/d"})
	must("List", err)
	for _, half := range halves.Entries {
		rest, err := l.List(ctx, wire.Location{Connection: base.Connection, Path: half.Path})
		must("List", err)
		places += len(rest.Entries)
	}
	for _, is := range m {
		if is == "folder" {
			folders++
		}
	}
	if places != folders {
		t.Errorf("there are %d places for %d folders", places, folders)
	}
}

// erases deletes things in the trash for good, and returns what has become of each.
func erases(t *testing.T, l *through, connection, folder string, things ...queue.Erased) map[string]error {
	t.Helper()
	ends := map[string]error{}
	err := l.Erase(t.Context(), queue.Erase{Folder: wire.Location{Connection: connection, Path: folder}, Operation: lastName(folder), Things: things}, queue.Erasing{
		Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { ends[name] = err }, Link: func(string, string) error { return nil },
	})
	if err != nil {
		t.Errorf("Erase: %v", err)
	}
	return ends
}

// TestChangesInAVaultOverServers does everything in the vault of their program that people can do there, over a disk, SFTP and WebDAV. After each step, the
// package cryptomator finds in the folder of the server what has to be there, and no request has anything plain in it.
// A saved copy job writes through the unlocked vault connection. The next
// comparison sees the new file, and a copy leaves other entries intact.
func TestVaultAsJobTarget(t *testing.T) {
	const passphrase = "a job writes into a vault"
	v, err := testvault.New(passphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put("docs/other.txt", "leave me here"); err != nil {
		t.Fatal(err)
	}
	s, source := newTroubled(t, v, passphrase), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "report.txt"), []byte("new content"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := wire.NewJob{Name: "Reports", A: at(source), B: wire.Location{Connection: s.id, Path: "docs"}, Mode: wire.ModeCopy}
	var made wire.Job
	s.wants("save the job", s.ask("POST", "/v1/jobs", job, &made, false), "")
	compare := func() wire.Run {
		t.Helper()
		var run wire.Run
		s.wants("compare", s.ask("POST", "/v1/jobs/"+made.ID+"/compare", wire.NewRun{}, &run, false), "")
		return s.run(run.ID, isPlanned)
	}
	plan := compare()
	if plan.State != wire.RunReady || plan.Steps.Total != 1 || len(plan.Brakes) != 0 {
		t.Fatalf("expected one copy: %+v, %v, %v", plan.Steps, plan.Brakes, plan.Reason)
	}
	s.wants("run", s.ask("POST", "/v1/runs/"+plan.ID+"/start", wire.StartRun{Seen: plan.Seen}, nil, false), "")
	done := s.run(plan.ID, func(r wire.Run) bool { return r.State == wire.RunEnded })
	if done.Steps.Done != 1 || done.Steps.Failed != 0 {
		t.Fatalf("job did not finish the copy: %+v, %v", done.Steps, done.Reason)
	}
	plain := inVaultNow(t, nil, at(s.folder), passphrase)
	if plain["docs/report.txt"] != "file new content" || plain["docs/other.txt"] != "file leave me here" {
		t.Fatalf("wrong vault contents after the job: %v", plain)
	}
	if again := compare(); again.Steps.Total != 0 || again.Reason != nil {
		t.Errorf("unexpected work on the second comparison: %+v, %v", again.Steps, again.Reason)
	}
}

func TestChangesInAVaultOverServers(t *testing.T) {
	for _, typ := range []string{"local", "sftp", "webdav"} {
		t.Run(typ, func(t *testing.T) { changesOver(t, typ) })
	}
}

func changesOver(t *testing.T, typ string) {
	c, s := newClientOf(t), &vaultServer{folder: t.TempDir()}
	folder := filepath.Join(s.folder, "backup", "vault")
	m := model(theirVault(t, folder))
	nas := s.connect(t, c, typ)
	var made wire.Created
	c.wants("the vault", c.ask("POST", "/v1/connections", wire.NewConnection{Label: "Photos", Type: "cryptomator", BuildsOn: []wire.Reference{{Connection: nas, Path: "backup/vault"}},
		Options: map[string]string{"password": testvault.TheirPassphrase}}, &made, false), "")
	if !slices.Contains(made.Can, wire.CanVaultWrite) {
		t.Fatalf("no write capability for a vault over %s: %v", typ, made.Can)
	}
	at := "/v1/connections/" + made.ID
	in := func(path string) wire.Location { return wire.Location{Connection: made.ID, Path: path} }
	checks := func(what string) {
		t.Helper()
		if diff := m.diff(inVaultNow(t, nil, wire.Location{Connection: wire.LocalID, Path: inBuiltIn(folder)}, testvault.TheirPassphrase)); diff != "" {
			t.Fatalf("after %s:\n%s", what, diff)
		}
	}
	checks("nothing")
	does := func(what string, n wire.NewTransfer) wire.Transfer {
		t.Helper()
		done := c.finished(what, n)
		if done.Files.Failed > 0 || done.Files.Skipped > 0 {
			var items wire.TransferItems
			c.ask("GET", "/v1/transfers/"+done.ID+"/items", nil, &items, false)
			t.Fatalf("%s: %+v, %+v", what, done.Files, items)
		}
		return done
	}
	moves := func(what, from, to string) {
		t.Helper()
		kind, _, _ := strings.Cut(m[from], " ")
		target := in(to[:max(strings.LastIndexByte(to, '/'), 0)])
		does(what, wire.NewTransfer{Operation: wire.OperationMove, Sources: []wire.Source{{Location: in(from), Kind: wire.EntryKind(kind)}}, Target: &target, Name: lastName(to)})
		m.moves(from, to)
		checks(what)
	}

	c.wants("a new folder", c.ask("POST", at+"/folders", wire.NewFolder{Path: "new/" + long(200, ""), Parents: true}, nil, false), "")
	m["new"], m["new/"+long(200, "")] = "folder", "folder"
	checks("a new folder")
	c.wants("a new file", c.ask("POST", at+"/files", wire.NewFile{Path: "new/" + long(190, ".txt")}, nil, false), "")
	m["new/"+long(190, ".txt")] = "file "
	c.wants("a new file", c.ask("POST", at+"/files", wire.NewFile{Path: "new/a.txt"}, nil, false), "")
	m["new/a.txt"] = "file "
	checks("new files")

	// A folder comes in, and comes once more with other content.
	here := filepath.Join(t.TempDir(), "secret plans")
	files := map[string]string{"one": textOf(100), "deep/two": textOf(100_000), "deep/er/three": "", "deep/" + long(180, ".bin"): textOf(70_000), "deep/" + long(147, "") + "/four": "4"}
	comes := func(onConflict string) wire.Transfer {
		t.Helper()
		for path, content := range files {
			if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(here, path)), 0o755), os.WriteFile(filepath.Join(here, path), []byte(content), 0o644)); err != nil {
				t.Fatal(err)
			}
			m["new/secret plans/"+path] = "file " + content
			for folder := "new/secret plans/" + path; folder != "new"; {
				if folder = folder[:strings.LastIndexByte(folder, '/')]; folder != "new" {
					m[folder] = "folder"
				}
			}
		}
		target := in("new")
		return does("a copy", wire.NewTransfer{Operation: wire.OperationCopy, Sources: []wire.Source{{Location: wire.Location{Connection: wire.LocalID, Path: inBuiltIn(here)}, Kind: wire.Folder}}, Target: &target, OnConflict: onConflict})
	}
	comes("")
	checks("a copy of a folder")
	for path, content := range files {
		files[path] = content + " changed"
	}
	replaced := comes(wire.Replace)
	checks("a copy that replaces everything")
	var trash wire.Trash
	c.wants("the trash", c.ask("GET", "/v1/trash?transfer="+replaced.ID, nil, &trash, false), "")
	if len(trash.Entries) != len(files) {
		t.Errorf("%d old files are in the trash, want %d", len(trash.Entries), len(files))
	}

	moves("another name", "new/a.txt", "new/b.txt")
	moves("a longer name", "new/b.txt", "new/"+long(150, ".txt"))
	moves("another folder", "new/"+long(150, ".txt"), "new/secret plans/deep/c.txt")
	moves("a folder", "new/secret plans/deep", "new/"+long(255, ""))
	moves("a shorter name", "new/"+long(255, ""), "deep/down")

	// Into the trash and back, and for good.
	deletes := func(path string) wire.Transfer {
		t.Helper()
		kind, _, _ := strings.Cut(m[path], " ")
		done := does("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{{Location: in(path), Kind: wire.EntryKind(kind)}}})
		for one := range maps.Clone(m) {
			if one == path || strings.HasPrefix(one, path+"/") {
				delete(m, one)
			}
		}
		checks("a deletion of " + path)
		return done
	}
	waits := func(what string, one wire.Transfer) {
		t.Helper()
		for deadline := 2000; one.State != wire.TransferFinished && deadline > 0; deadline-- {
			c.ask("GET", "/v1/transfers/"+one.ID, nil, &one, false)
			sleepABit()
		}
		if one.State != wire.TransferFinished || one.Files.Failed > 0 {
			var items wire.TransferItems
			c.ask("GET", "/v1/transfers/"+one.ID+"/items", nil, &items, false)
			for _, it := range items.Items {
				t.Errorf("%s: %s: %+v", what, it.Source.Path, it.Error)
			}
			t.Fatalf("%s: %+v", what, one)
		}
	}
	was := maps.Clone(m)
	for _, path := range []string{"deep/down", "one byte", "link", long(190, ".txt")} {
		if path == long(190, ".txt") {
			path = "new/" + path
		}
		done := deletes(path)
		var back wire.Transfer
		c.wants("the way back", c.ask("POST", "/v1/transfers/"+done.ID+"/restore", nil, &back, false), "")
		waits("the way back", back)
		m = maps.Clone(was)
		checks("the way back of " + path)
	}
	deletes("deep/down/" + long(147, ""))
	deletes("deep")
	deletes("a part and a byte")
	trash = wire.Trash{}
	c.wants("the trash", c.ask("GET", "/v1/trash?connection="+made.ID, nil, &trash, false), "")
	var erase wire.Transfer
	c.wants("the end of it", c.ask("POST", "/v1/trash/erase", wire.EraseTrash{All: &wire.AllTrash{Seen: trash.Totals.Seen}}, &erase, false), "")
	if typ == "webdav" { // nobody knows what such a server does with a link, so nothing goes, and everything can come back
		for erase.State != wire.TransferFinished {
			c.ask("GET", "/v1/transfers/"+erase.ID, nil, &erase, false)
			sleepABit()
		}
		if erase.Files.Done > 0 || erase.Files.Failed == 0 {
			t.Errorf("over WebDAV: %+v", erase.Files)
		}
		ids := []string{}
		for _, one := range trash.Entries {
			if !one.Replaced {
				ids = append(ids, one.ID)
			}
		}
		var back wire.Transfer
		c.wants("the way back", c.ask("POST", "/v1/trash/restore", map[string]any{"ids": ids}, &back, false), "")
		waits("the way back", back)
		m = was
		checks("the way back of everything")
		return
	}
	waits("the end of it", erase)
	checks("a deletion for good")
	for _, path := range []string{".filebridge-trash", "filebridge-trash"} {
		if left, err := os.ReadDir(filepath.Join(folder, path)); err == nil && (len(left) > 1 || len(left) == 1 && left[0].Name() != "steps") {
			t.Errorf("%s has %v", path, left)
		}
	}
	folders := 1
	for _, is := range m {
		if is == "folder" {
			folders++
		}
	}
	if places, err := filepath.Glob(filepath.Join(folder, "d", "*", "*")); err != nil || len(places) != folders {
		t.Errorf("there are %d places for %d folders, %v", len(places), folders, err)
	}

	for _, asked := range s.all() {
		for _, plain := range []string{"secret", "plans", "deep", "long", ".txt", "down"} {
			if strings.Contains(asked, plain) {
				t.Errorf("a plain name has got to the server: %q", asked)
			}
		}
	}
	t.Logf("%d requests", len(s.all()))
	c.keepsSecrets(testvault.TheirPassphrase)
}

func sleepABit() { time.Sleep(10 * time.Millisecond) }
