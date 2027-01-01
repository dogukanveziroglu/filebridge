//go:build unix

package acceptance

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about moving to another connection: everything is copied, and then the originals go to the trash
// beside them. They look at both disks. Those about a server or an engine that fails in the middle are in
// betweenfaults_test.go, and those about mounted disks in betweenmounts_linux_test.go.

// road is a way from one connection to another.
type road struct {
	*engine
	from, to *place
	// hold keeps each file with this name from getting to its end at the target, until the test lets it go on. The
	// file has to have the content held.
	hold func(name string) (goOn func())
	held string
}

// onEveryRoad runs a test from this computer to a server, back, and between two servers, each time with an engine of
// its own. The files of one server of each road are in the hands of OpenSSH, if that is installed.
func onEveryRoad(t *testing.T, test func(t *testing.T, r *road)) {
	t.Helper()
	t.Parallel()
	for name, build := range map[string]func(e *engine) *road{
		"from this computer to a server": func(e *engine) *road {
			return ontoServer(e, onThisComputer(e, e.t.TempDir()), openSSH())
		},
		"from a server to this computer": fromServer,
		"between two servers": func(e *engine) *road {
			return ontoServer(e, overSFTP(e, e.t.TempDir(), openSSH()), "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, build(start(t)))
		})
	}
}

// ontoServer holds a file at the target, right before it gets its name there.
func ontoServer(e *engine, from *place, program string) *road {
	e.t.Helper()
	to := overSFTP(e, e.t.TempDir(), program)
	return &road{engine: e, from: from, to: to, held: "held", hold: func(name string) func() {
		wait, goOn := gate(e.t)
		to.server.watch(func(r request, _ func()) bool {
			if r.isRename() && path.Base(r.target) == name {
				waitFor(e.t, wait)
			}
			return true
		})
		return goOn
	}}
}

// fromServer holds a file at the source, which is very slow when somebody reads it. It must not stand still, because
// then all others that are read through the same connection would do so too.
func fromServer(e *engine) *road {
	e.t.Helper()
	root, h := e.t.TempDir(), &hooks{}
	server := testssh.Start(e.t, testssh.Config{Dir: root, Links: testssh.Honest, OnRead: func(at string, offset int64) error {
		h.mu.Lock()
		read := h.read
		h.mu.Unlock()
		if read == nil {
			return nil
		}
		return read(at, offset)
	}})
	from := &place{engine: e, root: root, connection: e.add("sftp", root, server.Options()), remote: true}
	_, err := e.list(from.connection, "")
	if err := e.trust(wantChallenge(e.t, err), wire.DecisionAccept); err != nil {
		e.t.Fatal(err)
	}
	return &road{engine: e, from: from, to: onThisComputer(e, e.t.TempDir()), held: large("held"), hold: func(name string) func() {
		var line slowLine
		line.slow.Store(true)
		goOn := func() { line.slow.Store(false) }
		e.t.Cleanup(goOn)
		h.set(func() {
			h.read = func(at string, offset int64) error {
				if path.Base(at) == name {
					line.pass(offset)
				}
				return nil
			}
		})
		return goOn
	}}
}

// moving is the request for a move to a folder at the other end of the road.
func (r *road) moving(folder string, sources ...wire.Source) wire.NewTransfer {
	return wire.NewTransfer{Operation: wire.OperationMove, Sources: sources, Target: r.to.to(folder)}
}

func (r *road) move(folder string, sources ...wire.Source) string {
	r.t.Helper()
	return r.begin(r.moving(folder, sources...))
}

// allButOne waits until only the file that is held is missing at the target.
func (r *road) allButOne(id string) {
	r.t.Helper()
	tr := r.await(id, "copied except for one file", func(t wire.Transfer) bool {
		return t.State == wire.TransferFinished || t.Scanned && t.Files.Done == t.Files.Total-1
	})
	if tr.State == wire.TransferFinished {
		r.t.Fatalf("nothing was held: %s", summary(tr))
	}
}

// went waits for the end of a move and compares its numbers: how many files were copied, and what has become of the
// originals.
func (r *road) went(id string, files wire.FileCounts, originals wire.Originals) wire.Transfer {
	r.t.Helper()
	t := r.finished(id)
	if t.Files != files || t.Originals == nil || *t.Originals != originals || t.Reason != nil || !t.Scanned || t.FinishedAt == nil {
		r.t.Errorf("%s; originals %s, want %+v and %s", summary(t), inJSON(t.Originals), files, inJSON(originals))
		for _, item := range append(r.items(id, wire.ItemFailed), r.items(id, wire.ItemSkipped)...) {
			r.t.Logf("%s %q: %s", item.State, item.Source.Path, inJSON(item.Error))
		}
	}
	return t
}

// stayed returns the reasons for originals that have not gone, by their paths.
func (e *engine) stayed(id string) map[string]wire.ErrorPayload {
	e.t.Helper()
	reasons := map[string]wire.ErrorPayload{}
	for _, item := range e.items(id, wire.ItemFailed) {
		if item.Target == nil && item.Error != nil {
			reasons[item.Source.Path] = *item.Error
		}
	}
	return reasons
}

// originals are the renames that a move does in one folder. made are the folders that are new for that.
func (p *place) originals(id, folder string, names ...string) (made []string, all []rename) {
	p.t.Helper()
	trash := p.trashOf(folder, id)
	for _, name := range names {
		all = append(all, rename{path.Join(folder, name), path.Join(trash, name)})
	}
	return []string{path.Dir(trash), trash}, all
}

// within returns the part of a tree of readTree that is in a folder, with the paths from there.
func (all tree) within(folder string) tree {
	part := tree{}
	for name, text := range all {
		if rest, ok := strings.CutPrefix(name, folder+"/"); ok && rest != "" {
			part[rest] = text
		}
	}
	return part
}

// only returns the part of a tree of readTree that belongs to some things in its root.
func (all tree) only(names ...string) tree {
	part := maps.Clone(all)
	maps.DeleteFunc(part, func(name, _ string) bool {
		first, _, _ := strings.Cut(name, "/")
		return !slices.Contains(names, first)
	})
	return part
}

// lose deletes something in a folder of the test, as another program does it.
func (p *place) lose(at string) {
	p.t.Helper()
	p.onlyOurs()
	if _, err := plain.Lstat(p.disk(at)); err != nil {
		p.t.Fatalf("this cannot disappear: %v", err)
	}
	if err := plain.RemoveAll(p.disk(at)); err != nil {
		p.t.Fatal(err)
	}
}

// Files, folders with content and names of every kind arrive at the other connection as they are, and the originals are
// the same things of the disk in the trash. They can come back, and the copies stay.
func TestMoveBetweenConnections(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		// Everything is there twice: chosen one by one, and in a folder that is chosen.
		want := tree{}
		for _, folder := range []string{"box", "box/whole"} {
			copied, others := makeTree(t, from.disk(folder), 40, 1<<20), slices.Clone(strangeNames)
			if folder != "box" { // it can only go with a folder, because it has no path in the API
				const name = "not \xff UTF-8"
				if err := plain.WriteFile(filepath.Join(from.disk(folder), name), nil, 0o600); err != nil { // as on macOS
					t.Logf("this disk refuses names that are not UTF-8: %v", err)
				} else {
					others = append(others, name)
				}
			}
			for _, name := range others {
				if err := plain.WriteFile(filepath.Join(from.disk(folder), name), fmt.Appendf(nil, "this is %q", name), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			there := readTree(t, from.disk(folder))
			for _, name := range others {
				copied[name] = there[name]
			}
			prefix := strings.TrimPrefix(strings.TrimPrefix(folder, "box"), "/")
			for name, text := range copied {
				want[path.Join("there", prefix)+"/"+name] = text
			}
		}
		want["there/"], want["there/whole/"], want["bystander.txt"] = "", "", ""
		put(t, from.root, map[string]string{"bystander.txt": "nobody has asked for this", "other/x.txt": "x"})
		put(t, to.root, map[string]string{"there/": "", "bystander.txt": "somebody else"})
		want["bystander.txt"] = readTree(t, to.root)["bystander.txt"]

		before, chosen := inventory(t, from.root), from.shown("box")
		files, size := int64(0), int64(0)
		for name, text := range want {
			var hash string
			var length, changed int64
			if strings.HasPrefix(name, "there/") && !strings.HasSuffix(name, "/") {
				if _, err := fmt.Sscan(text, &hash, &length, &changed); err != nil {
					t.Fatal(err)
				}
				files, size = files+1, size+length
			}
		}
		if n := len(from.everything("box", "")); n != len(chosen) {
			t.Fatalf("the engine shows %d things, but there are %d", len(chosen), n)
		}

		id := r.move("there", chosen...)
		things := int64(len(chosen))
		tr := r.went(id, wire.FileCounts{Total: files, Done: files}, wire.Originals{Total: things, Done: things, Bytes: size})
		if tr.Bytes != (wire.ByteCounts{Total: size, Done: size}) || tr.InTrash != things {
			t.Errorf("%+v, %d in the trash, want %d bytes and %d things", tr.Bytes, tr.InTrash, size, things)
		}
		if !slices.Contains(tr.Folders, from.at("box")) || !slices.Contains(tr.Folders, to.at("there")) || len(tr.Folders) != 2 {
			t.Errorf("clients are told to read these folders again: %+v", tr.Folders)
		}
		goals := map[string]wire.Location{}
		items := r.items(id, "")
		for _, item := range items {
			if item.State != wire.ItemDone || item.Verified == "" || item.Verified == "moved" || item.Error != nil || item.Attempts != 0 || item.Target == nil {
				t.Errorf("%q: %s", item.Source.Path, inJSON(item))
				continue
			}
			goals[item.Source.Path] = *item.Target
		}
		if len(items) != int(files) {
			t.Errorf("the list has %d items, want one for each of %d files", len(items), files)
		}
		wantTree(t, to.root, want)

		trash := from.trashOf("box", id)
		gone, places := from.everything("box", trash), map[string]string{}
		gone = slices.DeleteFunc(gone, func(r rename) bool { return path.Base(r.from) == ".filebridge-trash" })
		if len(gone) != 0 {
			t.Errorf("these are still at their old place: %q", gone)
		}
		for _, source := range chosen {
			places[source.Path] = path.Join(trash, path.Base(source.Path))
			gone = append(gone, rename{onDisk(source.Path), onDisk(places[source.Path])})
		}
		now := from.want(before.after(t, []string{path.Dir(trash), trash}, gone...))
		for at, entry := range from.wantTrash(places) {
			goal, isFile := goals[at]
			if !isFile { // a folder has no item
				goal = to.at("there/" + path.Base(at))
			}
			if entry.MovedTo == nil || isFile && *entry.MovedTo != goal || !isFile && entry.MovedTo.Connection != to.connection ||
				entry.Problem != nil || entry.Unclear || entry.Replaced || entry.Transfer != id {
				t.Errorf("%q: %s, want a copy at %+v", at, inJSON(entry), goal)
			}
		}
		if len(tr.Notes) != len(newNames(want)) || len(tr.Warnings) != 0 {
			t.Errorf("the notes are %q, want one for each of %q; the warnings are %q", tr.Notes, newNames(want), tr.Warnings)
		}

		r.whole(r.restore(id), len(chosen))
		from.tidyTrash("box")
		from.want(now.after(t, nil, from.everythingBack(gone)...).withoutTrash())
		from.wantTrash(nil)
		wantTree(t, to.root, want)
		if tr := r.transfer(http.MethodGet, id, ""); tr.InTrash != 0 || tr.Originals.Bytes != 0 {
			t.Errorf("when everything is back, there are still %d things with %d bytes in the trash", tr.InTrash, tr.Originals.Bytes)
		}
	})
}

// newNames returns the chosen things of makeTree that get another name at the target.
func newNames(want tree) (names []string) {
	for name := range want.within("there") {
		if first := strings.TrimSuffix(name, "/"); !strings.Contains(first, "/") && strings.Contains(first, " (2)") {
			names = append(names, first)
		}
	}
	return names
}

// What certainly cannot go is not even copied, and nothing of it is at the target. The others in the same transfer go.
// When the reason is gone, another try moves it.
func TestNothingIsCopiedOfWhatCannotGo(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{
			"box/linked/a.txt": "a", "box/linked/deep/b.txt": "b", "box/linked/deep/link": "-> b.txt", "box/linked/z/c.txt": "c",
			"box/dead/a.txt": "a", "box/dead/link": "-> nowhere", "box/pipe/a.txt": "a", "box/link": "-> good.txt",
			"box/notes/a.txt": "a", "box/notes/deep/filebridge-trash-notes/b.txt": "my notes about it",
			"locked/docs/a.txt": "a", "locked/letter.txt": "a letter",
			"box/fine/a.txt": "a", "box/fine/sub/b.txt": "b", "box/fine/empty/": "", "box/good.txt": "good",
		})
		put(t, to.root, map[string]string{"there/": ""})
		if err := plain.Mkfifo(from.disk("box/pipe/pipe"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := plain.Chmod(from.disk("locked"), 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { plain.Chmod(from.disk("locked"), 0o700) })
		if err := plain.Mkdir(from.disk("locked/try"), 0o700); err == nil {
			t.Fatal("this user may write everywhere, so this test proves nothing")
		}
		before, all := inventory(t, from.root), readTree(t, from.disk("box"))

		stay := map[string]string{ // and what the reason names
			"box/linked": `box/linked/deep/link" is a symbolic link`, "box/dead": "box/dead", "box/pipe": "box/pipe",
			"box/link": `box/link" is a symbolic link`, "box/notes": "filebridge-trash-notes",
			"locked/docs": "locked", "locked/letter.txt": "locked",
		}
		if from.remote { // SFTP shows a link as what it leads to, so that is copied; only a dead one is in the way
			from.lose("box/link")
			from.lose("box/linked/deep/link")
			put(t, from.root, map[string]string{"box/linked/deep/link": "-> nowhere"})
			delete(stay, "box/link")
			stay["box/linked"] = "box/linked/deep"
			before, all = inventory(t, from.root), readTree(t, from.disk("box"))
		}
		paths := append(slices.Sorted(maps.Keys(stay)), "box/fine", "box/good.txt")
		id := r.move("there", from.sources(paths...)...)
		refused := int64(len(stay))
		tr := r.went(id, wire.FileCounts{Total: refused + 3, Done: 3, Failed: refused}, wire.Originals{Total: refused + 2, Done: 2, Bytes: 6})
		if len(tr.Warnings) != 0 || tr.InTrash != 2 || tr.Bytes.Done != tr.Bytes.Total {
			t.Errorf("%s, %+v", summary(tr), tr.Bytes)
		}
		failed := r.items(id, wire.ItemFailed)
		for _, item := range failed {
			name, isKnown := stay[item.Source.Path]
			wants := wire.CodeCannotMove
			if strings.HasPrefix(item.Source.Path, "locked/") {
				wants = wire.CodeRemoteDenied
			}
			if !isKnown || item.Error == nil || item.Error.Code != wants || !strings.Contains(item.Error.Message, name) ||
				!strings.Contains(item.Error.Message, "copied") && !strings.Contains(item.Error.Message, "only files and folders can go") {
				t.Errorf("%q: %s, want a reason that names %q", item.Source.Path, inJSON(item.Error), name)
			}
		}
		if len(failed) != len(stay) {
			t.Errorf("%d reasons for %d things", len(failed), len(stay))
		}
		want := all.only("fine", "good.txt").under("there")
		want["there/"] = ""
		wantTree(t, to.root, want)
		made, gone := from.originals(id, "box", "fine", "good.txt")
		now := from.want(before.after(t, made, gone...))

		// Somebody takes the link away, and tries again.
		from.lose("box/linked/deep/link")
		now = now.without(t, "box/linked/deep/link")
		r.transfer(http.MethodPost, id, "/retry")
		r.went(id, wire.FileCounts{Total: refused - 1 + 6, Done: 6, Failed: refused - 1}, wire.Originals{Total: refused + 2, Done: 3, Bytes: 9})
		delete(all, "linked/deep/link")
		want = all.only("fine", "good.txt", "linked").under("there")
		want["there/"] = ""
		wantTree(t, to.root, want)
		_, gone = from.originals(id, "box", "linked")
		now.anyTime(path.Dir(gone[0].to))
		from.want(now.after(t, nil, gone...))
	})
}

// The servers that people have. A folder on an FTP server is never copied, because such a server does not say whether its
// list is complete. A single file can go.
func TestMoveFromRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, s realServer) {
		r := &road{engine: p.engine, from: p, to: onThisComputer(p.engine, t.TempDir())}
		put(t, p.root, map[string]string{"box/docs/a.txt": "a", "box/docs/sub/b.txt": "b", "box/letter.txt": "a letter"})
		put(t, r.to.root, map[string]string{"there/": ""})
		before, all := inventory(t, p.root), readTree(t, p.disk("box"))
		id, chosen := r.move("there", p.sources("box/docs", "box/letter.txt")...), []string{"docs", "letter.txt"}
		if s.typ == "ftp" {
			r.went(id, wire.FileCounts{Total: 2, Done: 1, Failed: 1}, wire.Originals{Total: 2, Done: 1, Bytes: 8})
			failed := r.items(id, wire.ItemFailed)
			if len(failed) != 1 || failed[0].Source.Path != "box/docs" || failed[0].Error.Code != wire.CodeCannotMove ||
				!strings.Contains(failed[0].Error.Message, "nobody can be sure") && !strings.Contains(failed[0].Error.Message, "nobody could tell later") {
				t.Errorf("the reason is %s", inJSON(failed))
			}
			chosen = chosen[1:]
		} else {
			r.went(id, wire.FileCounts{Total: 3, Done: 3}, wire.Originals{Total: 2, Done: 2, Bytes: 10})
		}
		want := all.only(chosen...).under("there")
		want["there/"] = ""
		wantTree(t, r.to.root, want)
		var gone []rename
		for _, name := range chosen {
			gone = append(gone, rename{"box/" + name, p.inTrash("box/" + name)[0].Place})
		}
		folder := path.Dir(gone[0].to) // whose name goes by the server
		if !strings.HasSuffix(path.Dir(folder), "filebridge-trash") && !strings.HasPrefix(path.Base(folder), "filebridge-trash-") {
			t.Errorf("the original is in %q", folder)
		}
		made := slices.DeleteFunc([]string{path.Dir(folder), folder}, func(made string) bool { return made == "box" })
		p.want(before.after(t, made, gone...))

		p.onlyOurs()
		if out, errOut, code := r.run("", "trash", "empty", "--transfer", id, "--yes"); code != 0 {
			t.Errorf("deleting it for good: code %d, %s%s", code, out, errOut)
		}
		p.wantTrash(nil)
		var old []string
		for _, name := range chosen {
			old = append(old, "box/"+name)
		}
		left := inventory(t, p.root)
		maps.DeleteFunc(left, func(name, text string) bool { // the server can keep the empty folders of the trash
			return isFolder(text) && strings.Contains(name, "filebridge-trash")
		})
		left.anyTime("box")
		compareTrees(t, "the server", left, before.without(t, old...))
		wantTree(t, r.to.root, want)
	})
}

// Such a server as the target. What it does with the times of the files does not matter, because an original is compared
// with itself.
func TestMoveToRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) {
		r := &road{engine: p.engine, from: onThisComputer(p.engine, t.TempDir()), to: p}
		things := map[string]string{"docs/a.txt": "a", "docs/Çalışma/ığdır.txt": "b", "docs/empty": "", "letter.txt": "a letter"}
		put(t, r.from.root, things)
		put(t, r.from.root, map[string]string{"docs/none/": ""})
		put(t, p.root, map[string]string{"there/": ""})
		before := inventory(t, r.from.root)
		id := r.move("there", r.from.shown("")...)
		r.went(id, wire.FileCounts{Total: 4, Done: 4}, wire.Originals{Total: 2, Done: 2, Bytes: 10})
		want := map[string]string{"there/": "", "there/docs/": "", "there/docs/Çalışma/": "", "there/docs/none/": ""}
		for name, content := range things {
			want["there/"+name] = content
		}
		got := map[string]string{}
		for name := range readTree(t, p.root) {
			if got[name] = ""; !strings.HasSuffix(name, "/") {
				got[name] = readFile(t, p.disk(name))
			}
		}
		compareTrees(t, "the server", got, want)
		made, gone := r.from.originals(id, "", "docs", "letter.txt")
		now := r.from.want(before.after(t, made, gone...))
		r.whole(r.restore(id), 2)
		r.from.tidyTrash("")
		r.from.want(now.after(t, nil, r.from.everythingBack(gone)...).withoutTrash())
	})
}

// Somebody deletes copies before the originals have gone. These originals stay, and all others go. Another try copies
// what is missing, and nothing else, and then the originals go too.
func TestCopyIsGoneBeforeItsOriginal(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{
			"docs/a.txt": "a", "docs/sub/b.txt": "b", "docs/sub/c.txt": "c", "photos/x.jpg": "x", "photos/y.jpg": "y", "single.txt": "single",
			"short/s.txt": "the whole text", "fine/z.txt": "z", "last.bin": r.held,
		})
		put(t, to.root, map[string]string{"there/": ""})
		before, all := inventory(t, from.root), readTree(t, from.root)
		goOn := r.hold("last.bin")
		id := r.move("there", from.sources("docs", "photos", "single.txt", "short", "fine", "last.bin")...)
		r.allButOne(id)
		for _, at := range []string{"there/docs/sub", "there/photos/x.jpg", "there/single.txt"} {
			to.lose(at)
		}
		put(t, to.root, map[string]string{"there/short/s.txt": "the who"}) // somebody else has written into it
		goOn()

		tr := r.finished(id)
		if tr.Originals == nil || *tr.Originals != (wire.Originals{Total: 6, Done: 2, Failed: 4, Bytes: 1 + int64(len(r.held))}) || tr.InTrash != 2 {
			t.Errorf("%s, %s", summary(tr), inJSON(tr.Originals))
		}
		reasons := r.stayed(id)
		for at, name := range map[string]string{"docs": "docs/sub", "photos": "photos/x.jpg", "single.txt": "single.txt", "short": "short/s.txt"} {
			reason := reasons[at]
			if reason.Code != wire.CodeNotCopied || !strings.Contains(reason.Message, name) || !strings.Contains(reason.Message, "stays where it is") {
				t.Errorf("%q: %s, want a reason that names %q", at, inJSON(reason), name)
			}
		}
		made, gone := from.originals(id, "", "fine", "last.bin")
		now := from.want(before.after(t, made, gone...))

		there := inventory(t, to.root)
		r.transfer(http.MethodPost, id, "/retry")
		tr = r.finished(id)
		if *tr.Originals != (wire.Originals{Total: 6, Done: 6, Bytes: 26 + int64(len(r.held))}) || tr.Files.Failed != 0 || tr.Files.Done != tr.Files.Total {
			t.Errorf("after another try: %s, %s, %s", summary(tr), inJSON(tr.Originals), inJSON(r.stayed(id)))
		}
		made, gone = from.originals(id, "", "docs", "photos", "single.txt", "short")
		now.anyTime(made[1])
		from.want(now.after(t, nil, gone...))
		// What somebody else has written keeps its name, so the new copy has another one.
		want := all.under("there")
		want["there/"], want["there/short/s (2).txt"] = "", want["there/short/s.txt"]
		want["there/short/s.txt"] = readTree(t, to.root)["there/short/s.txt"]
		wantTree(t, to.root, want)
		if text := readFile(t, to.disk("there/short/s.txt")); text != "the who" {
			t.Errorf("the file of somebody else has %q", text)
		}
		for name, text := range inventory(t, to.root) {
			if was, ok := there[name]; ok && !isFolder(text) && was != text {
				t.Errorf("%q was copied again: %s, %s", name, was, text)
			}
		}
	})
}

// What somebody has changed since it was copied stays at its place with the change, and everything else goes. Another try
// does not help, and the way that the reason names does.
func TestOriginalsThatChangeMeanwhileStay(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{
			"new/a.txt": "a", "changed/deep/b.txt": "b", "changed/c.txt": "c", "gone/d.txt": "d", "gone/e.txt": "e", "kind/f/g.txt": "g",
			"single.txt": "single", "missing/h.txt": "h", "same/i.txt": "i", "last.bin": r.held,
		})
		put(t, to.root, map[string]string{"there/": ""})
		copied := readTree(t, from.root)
		goOn := r.hold("last.bin")
		id := r.move("there", from.sources("new", "changed", "gone", "kind", "single.txt", "missing", "same", "last.bin")...)
		r.allButOne(id)
		for _, name := range []string{"gone/d.txt", "kind/f", "missing"} {
			from.lose(name)
		}
		put(t, from.root, map[string]string{"new/deep/new.txt": "new", "kind/f": "a file has the name"})
		// One has another size, and the other one only another time.
		for name, content := range map[string]string{"changed/deep/b.txt": "a longer text", "single.txt": "SINGLE"} {
			if err := plain.WriteFile(from.disk(name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := inventory(t, from.root)
		goOn()

		size := int64(1 + len(r.held))
		check := func() {
			t.Helper()
			r.went(id, wire.FileCounts{Total: 10, Done: 10}, wire.Originals{Total: 8, Done: 2, Failed: 6, Bytes: size})
			reasons := r.stayed(id)
			for at, name := range map[string]string{
				"new": "new/deep", "changed": "changed/deep/b.txt", "gone": "gone/d.txt", "kind": "kind/f", "single.txt": "single.txt", "missing": "missing",
			} {
				wants := wire.CodeChanged
				if at == "missing" {
					wants = wire.CodePathNotFound
				}
				if reason := reasons[at]; reason.Code != wants || !strings.HasPrefix(reason.Message, fmt.Sprintf("%q ", name)) {
					t.Errorf("%q: %s, want a reason that begins with %q", at, inJSON(reason), name)
				}
			}
			want := copied.under("there")
			want["there/"] = ""
			wantTree(t, to.root, want)
		}
		check()
		made, gone := from.originals(id, "", "same", "last.bin")
		now := from.want(before.after(t, made, gone...))
		r.transfer(http.MethodPost, id, "/retry")
		check()
		from.want(now)

		// Whoever clears the list keeps the reasons.
		if out, errOut, code := r.run("", "transfers", "clear"); code != 0 {
			t.Errorf("clear: code %d, %s%s", code, out, errOut)
		}
		check()
		for _, name := range []string{"new", "changed", "kind"} {
			if message := r.stayed(id)[name].Message; !strings.Contains(message, "--update") {
				t.Errorf("%q: the reason names no way out: %s", name, message)
			}
		}
		if out, errOut, code := r.run("", "cp", "--update", from.connection+":new", from.connection+":changed", to.connection+":there"); code != 0 {
			t.Errorf("the way out: code %d\n%s%s", code, out, errOut)
		}
		for _, name := range []string{"new", "changed"} {
			copied := readTree(t, to.disk("there/"+name))
			maps.DeleteFunc(copied, func(at, _ string) bool { return strings.Contains(at, ".filebridge-trash/") }) // the old version
			compareTrees(t, "the copy of "+name, copied, readTree(t, from.disk(name)))
		}
		from.want(now)
	})
}

// A folder can have a trash of its own. What is in there is not copied. It goes along with the folder, the user hears
// that, and the list has its new place.
func TestMoveOfAFolderWithATrash(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "docs/old.txt": "old", "docs/sub/older.txt": "older"})
		put(t, to.root, map[string]string{"there/": ""})
		all := readTree(t, from.root)
		from.whole(from.remove(from.sources("docs/old.txt", "docs/sub/older.txt")...), 2)
		inside := map[string]string{}
		for _, entry := range from.trash() {
			inside[entry.Path] = entry.Place
		}
		before := inventory(t, from.root)

		id := r.move("there", from.sources("docs")...)
		tr := r.went(id, wire.FileCounts{Total: 2, Done: 2}, wire.Originals{Total: 1, Done: 1, Bytes: 2})
		if len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], `"docs" went to the trash with 2 things in it that were there already. They were not copied.`) {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
		wantTree(t, to.root, tree{
			"there/": "", "there/docs/": "", "there/docs/sub/": "", "there/docs/a.txt": all["docs/a.txt"], "there/docs/sub/b.txt": all["docs/sub/b.txt"],
		})
		made, gone := from.originals(id, "", "docs")
		now := from.want(before.after(t, made, gone...))
		places := map[string]string{"docs": gone[0].to}
		for at, place := range inside {
			places[at] = path.Join(path.Dir(gone[0].to), place)
		}
		if entry := from.wantTrash(places)["docs"]; entry.Holds != 2 {
			t.Errorf("the entry does not say what else would go with it: %s", inJSON(entry))
		}

		// Everything can come back, one after the other.
		r.whole(r.restore(id), 1)
		from.tidyTrash("")
		now = from.want(now.after(t, nil, from.everythingBack(gone)...).withoutTrashAt(""))
		from.wantTrash(inside)
		var back []string
		for _, entry := range from.trash() {
			back = append(back, entry.ID)
		}
		restored, err := r.restoreEntries(back...)
		if err != nil {
			t.Fatal(err)
		}
		r.whole(restored.ID, 2)
		from.tidyTrash("docs")
		from.tidyTrash("docs/sub")
		wantTree(t, from.root, all)
	})
}

// withoutTrashAt leaves out the folders of the trash of one folder. There must be nothing in them.
func (all tree) withoutTrashAt(folder string) tree {
	rest, trash := tree{}, path.Join(folder, ".filebridge-trash")
	for name, text := range all {
		if name != trash && !strings.HasPrefix(name, trash+"/") || !isFolder(text) {
			rest[name] = text
		}
	}
	return rest
}

// If a name is taken at the target, the thing gets another one, or stays with everything in it. A folder never joins
// another one.
func TestMoveToANameThatIsTakenElsewhere(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{
			"photos/new.jpg": "new", "a.txt": "a", "notes.txt": "notes", "free/b.txt": "b",
			"again/photos/new.jpg": "new too", "again/a.txt": "a too",
		})
		put(t, to.root, map[string]string{"there/photos/old.jpg": "old", "there/a.txt": "taken", "there/notes.txt/": ""})
		before, there, all := inventory(t, from.root), readTree(t, to.root), readTree(t, from.root)

		skip := r.moving("there", from.sources("photos", "a.txt", "notes.txt", "free")...)
		skip.OnConflict = wire.Skip
		id := r.begin(skip)
		r.went(id, wire.FileCounts{Total: 4, Done: 1, Skipped: 3}, wire.Originals{Total: 4, Done: 1, Bytes: 1})
		for _, item := range r.items(id, wire.ItemSkipped) {
			if item.Error == nil || !strings.Contains(item.Error.Message, "exists already at the target") {
				t.Errorf("%q: %s", item.Source.Path, inJSON(item))
			}
		}
		there["there/free/"], there["there/free/b.txt"] = "", all["free/b.txt"]
		wantTree(t, to.root, there)
		made, gone := from.originals(id, "", "free")
		now := from.want(before.after(t, made, gone...))

		id = r.move("there", from.sources("photos", "a.txt", "notes.txt")...)
		tr := r.went(id, wire.FileCounts{Total: 3, Done: 3}, wire.Originals{Total: 3, Done: 3, Bytes: 9})
		notes := strings.Join(tr.Notes, "\n")
		for from, to := range map[string]string{
			"photos/": "photos (2)/", "photos/new.jpg": "photos (2)/new.jpg", "a.txt": "a (2).txt", "notes.txt": "notes (2).txt",
		} {
			there["there/"+to] = all[from]
			if !strings.Contains(notes, strings.Split(to, "/")[0]) {
				t.Errorf("nobody says that %q has another name: %q", from, tr.Notes)
			}
		}
		wantTree(t, to.root, there)
		made, gone = from.originals(id, "", "photos", "a.txt", "notes.txt")
		from.want(now.after(t, made[1:], gone...))
	})
}

// Over SFTP, a link is shown as what it leads to, so that is what the target gets. The link itself goes to the trash as a
// link, and later for good. What it leads to is never touched, although two of them lead nowhere from the trash.
func TestLinksOnAServerGoWithoutWhatTheyLeadTo(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		r := &road{engine: p.engine, from: p, to: onThisComputer(p.engine, t.TempDir())}
		put(t, p.root, map[string]string{
			"docs/a.txt": "a", "docs/near": "-> a.txt", "docs/far": "-> ../other", "docs/whole": "-> " + p.disk("other/precious.txt"),
			"alias": "-> other/precious.txt", "other/precious.txt": "precious", "other/sub/b.txt": "b",
		})
		put(t, r.to.root, map[string]string{"there/": ""})
		before, all := inventory(t, p.root), readTree(t, p.root)
		id := r.move("there", p.sources("docs", "alias")...)
		tr := r.finished(id)
		if tr.Files != (wire.FileCounts{Total: 6, Done: 6}) || tr.Originals == nil || tr.Originals.Done != 2 || tr.Originals.Failed != 0 || len(tr.Warnings) != 0 {
			t.Errorf("%s, %s, %s", summary(tr), inJSON(tr.Originals), inJSON(r.stayed(id)))
		}
		wantTree(t, r.to.root, tree{
			"there/": "", "there/docs/": "", "there/docs/a.txt": all["docs/a.txt"], "there/docs/near": all["docs/a.txt"],
			"there/docs/whole": all["other/precious.txt"], "there/docs/far/": "", "there/docs/far/precious.txt": all["other/precious.txt"],
			"there/docs/far/sub/": "", "there/docs/far/sub/b.txt": all["other/sub/b.txt"], "there/alias": all["other/precious.txt"],
		})
		made, gone := p.originals(id, "", "docs", "alias")
		now := p.want(before.after(t, made, gone...))
		p.onlyOurs()
		if out, errOut, code := r.run("", "trash", "empty", "--transfer", id, "--yes"); code != 0 {
			t.Errorf("code %d, %s%s", code, out, errOut)
		}
		p.wantTrash(nil)
		p.tidyTrash("")
		p.want(now.without(t, gone[0].to, gone[1].to).withoutTrash())
	})
}

// Two connections can lead to one folder, as with a server whose disk is mounted here too. Then a move only gives the
// thing another name, and nothing is lost. If the target is in the thing itself, the copy would go to the trash with it,
// so it stays.
func TestMoveBetweenTwoWaysToOneFolder(t *testing.T) {
	t.Parallel()
	for name, connect := range map[string]func(e *engine, root string) *place{
		"both on this computer": onThisComputer,
		"one over SFTP":         func(e *engine, root string) *place { return overSFTP(e, root, openSSH()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, root := start(t), t.TempDir()
			r := &road{engine: e, from: connect(e, root), to: onThisComputer(e, root)}
			put(t, root, map[string]string{"photos/a.jpg": "a", "photos/2025/b.jpg": "b", "docs/c.txt": "c", "docs/deep/in/d.txt": "d", "single.txt": "single"})
			before, all := inventory(t, root), readTree(t, root)

			id := r.move("", r.from.sources("photos", "single.txt")...)
			r.went(id, wire.FileCounts{Total: 3, Done: 3}, wire.Originals{Total: 2, Done: 2, Bytes: 8})
			made, gone := r.from.originals(id, "", "photos", "single.txt")
			now := readTree(t, root)
			for old, text := range all {
				first, rest, isFolder := strings.Cut(old, "/")
				copied := map[string]string{"photos": "photos (2)", "single.txt": "single (2).txt"}[first]
				if copied == "" {
					continue
				}
				if isFolder {
					copied += "/" + rest
				}
				if now[copied] != text || now[path.Dir(gone[0].to)+"/"+old] != text {
					t.Errorf("%q was %q; its copy %q is %q, and in the trash is %q", old, text, copied, now[copied], now[path.Dir(gone[0].to)+"/"+old])
				}
			}
			r.whole(r.restore(id), 2)
			after := inventory(t, root)
			for name, text := range before {
				if was, is := strings.SplitN(text, changedAt, 2)[0], strings.SplitN(after[name], changedAt, 2)[0]; was != is {
					t.Errorf("%q is not back: %s, %s", name, was, is)
				}
			}
			if len(made) != 2 {
				t.Error("no trash was made")
			}

			before = inventory(t, r.from.disk("docs"))
			id = r.move("docs/deep/in", r.from.sources("docs")...)
			tr := r.finished(id)
			if tr.Originals == nil || tr.Originals.Done != 0 || tr.InTrash != 0 {
				t.Errorf("into itself: %s, %s", summary(tr), inJSON(tr.Originals))
			}
			after = inventory(t, r.from.disk("docs"))
			for name, text := range before {
				if was, is := strings.SplitN(text, changedAt, 2)[0], strings.SplitN(after[name], changedAt, 2)[0]; was != is {
					t.Errorf("%q is not as before: %s, %s", name, was, is)
				}
			}
			if reason := r.stayed(id)["docs"]; reason.Code != wire.CodeCannotMove || !strings.Contains(reason.Message, `the target folder is inside of "docs"`) {
				t.Errorf("into itself: the reason is %s", inJSON(reason))
			}
		})
	}
}

// mv runs "filebridge mv" as a script does.
func (r *road) mv(args ...string) (out, errOut string, code int) {
	r.t.Helper()
	return r.run("", append([]string{"mv"}, args...)...)
}

// startMv is mv for a test that does something meanwhile. It returns the transfer as soon as there is one.
func (r *road) startMv(args ...string) (id string, c *exec.Cmd, printed, problems *output) {
	r.t.Helper()
	known := map[string]bool{}
	list := func() (all []wire.Transfer) {
		if err := r.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil {
			r.t.Fatal(err)
		}
		return all
	}
	for _, t := range list() {
		known[t.ID] = true
	}
	c, printed, problems = r.command(append([]string{"mv"}, args...)...), &output{}, &output{}
	c.Stdout, c.Stderr = printed, problems
	if err := c.Start(); err != nil {
		r.t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		for _, t := range list() {
			if !known[t.ID] {
				return t.ID, c, printed, problems
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the command has asked for nothing: %s%s", printed, problems)
		}
	}
}

// endOf waits for the end of a command and returns its exit code.
func (e *engine) endOf(c *exec.Cmd) int {
	e.t.Helper()
	if err := c.Wait(); c.ProcessState == nil {
		e.t.Fatal(err)
	}
	return c.ProcessState.ExitCode()
}

// newest returns the transfer that was asked for last.
func (e *engine) newest() wire.Transfer {
	e.t.Helper()
	var all []wire.Transfer
	if err := e.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || len(all) == 0 {
		e.t.Fatalf("%d transfers, %v", len(all), err)
	}
	return all[0]
}

func wantLines(t *testing.T, what, text string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains("\n"+text, "\n"+line) {
			t.Errorf("%s: no line begins with %q:\n%s", what, line, text)
		}
	}
}

// A script goes by the exit code: 0 only if every original is in the trash, 4 only because of --skip-existing, and
// otherwise 1, with a reason for each thing.
func TestExitCodesOfMovesBetweenConnections(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{
			"docs/a.txt": "a", "docs/sub/b.txt": "bb", "single.txt": "single", "taken.txt": "mine", "free.txt": "free",
			"linked/a.txt": "a", "linked/link": "-> nowhere", "busy/a.txt": "a", "busy/last.bin": r.held, "other.txt": "other", "empty/none/": "",
		})
		put(t, to.root, map[string]string{"there/taken.txt": "of somebody else", "elsewhere/": ""})
		at := func(name string) string { return from.connection + ":" + name }
		target := to.connection + ":there"
		check := func(what string, code, want int, out, errOut string, originals wire.Originals) wire.Transfer {
			t.Helper()
			tr := r.newest()
			if code != want || tr.Originals == nil || *tr.Originals != originals {
				t.Errorf("%s: code %d, want %d; %s, originals %s\n%s%s", what, code, want, summary(tr), inJSON(tr.Originals), out, errOut)
			}
			return tr
		}
		isThere := func(name string, want bool) {
			t.Helper()
			if _, err := plain.Lstat(from.disk(name)); (err == nil) != want {
				t.Errorf("%q is at its old place: %t, want %t", name, err == nil, want)
			}
		}

		out, errOut, code := r.mv(at("docs"), at("single.txt"), target)
		tr := check("everything goes", code, 0, out, errOut, wire.Originals{Total: 2, Done: 2, Bytes: 9})
		wantLines(t, "everything goes", out, "Moved to "+target+": 2", "In the trash: "+at(from.trashOf("", tr.ID)),
			"The originals still take up 9 B. Delete them for good with: filebridge trash empty --transfer "+tr.ID,
			"Put them back with: filebridge transfers restore "+tr.ID)
		isThere("docs", false)

		out, errOut, code = r.mv("--skip-existing", at("taken.txt"), at("free.txt"), target)
		check("one is skipped", code, 4, out, errOut, wire.Originals{Total: 2, Done: 1, Bytes: 4})
		wantLines(t, "one is skipped", out, "skipped: "+at("taken.txt")+": ")
		isThere("taken.txt", true)
		isThere("free.txt", false)

		out, errOut, code = r.mv("--skip-existing", at("taken.txt"), at("linked"), target)
		tr = check("one is skipped and one is refused", code, 1, out, errOut, wire.Originals{Total: 2})
		wantLines(t, "one is skipped and one is refused", out, "skipped: "+at("taken.txt")+": ", "failed: "+at("linked")+": no")
		for _, text := range []string{"Moved to", "Delete them", "back with"} {
			if strings.Contains(out, text) {
				t.Errorf("nothing has gone, and the end says %q:\n%s", text, out)
			}
		}
		// Only the engine knows whether somebody can do something about it, such as take the link out of the folder.
		canHelp := slices.ContainsFunc(r.items(tr.ID, wire.ItemFailed), func(item wire.TransferItem) bool { return item.Error.Retryable })
		if strings.Contains(out, "Try the failed files again with: filebridge transfers retry "+tr.ID) != canHelp {
			t.Errorf("another try can help: %t, and the end says\n%s", canHelp, out)
		}

		out, errOut, code = r.mv(at("linked"), at("missing.txt"), at("other.txt"), target)
		tr = check("one is refused and one is missing", code, 1, out, errOut, wire.Originals{Total: 3, Done: 1, Bytes: 5})
		wantLines(t, "one is refused and one is missing", out, "failed: "+at("linked")+": ", "failed: "+at("missing.txt")+": ", "Moved to "+target+": 1")
		isThere("linked/a.txt", true)
		isThere("other.txt", false)

		// Everything is copied, but somebody works in the folder.
		goOn := r.hold("last.bin")
		id, c, printed, problems := r.startMv(at("busy"), target)
		r.allButOne(id)
		put(t, from.root, map[string]string{"busy/new.txt": "written meanwhile"})
		goOn()
		tr = check("one has stayed", r.endOf(c), 1, printed.String(), problems.String(), wire.Originals{Total: 1, Failed: 1})
		if tr.Files != (wire.FileCounts{Total: 2, Done: 2}) {
			t.Errorf("not everything was copied, so this test proves nothing: %s", summary(tr))
		}
		wantLines(t, "one has stayed", printed.String(),
			"failed: "+at("busy")+`: "busy/new.txt" is new, or was changed, since "busy" was copied, so "busy" stays where it is.`)
		for _, text := range []string{"Moved to", "Delete them", "Try the failed", "back with"} {
			if strings.Contains(printed.String(), text) {
				t.Errorf("another try does not help, nothing is in the trash, and the end says %q:\n%s", text, printed)
			}
		}
		isThere("busy/new.txt", true)

		out, errOut, code = r.mv("--json", at("empty"), target)
		tr = check("an empty folder", code, 0, out, errOut, wire.Originals{Total: 1, Done: 1})
		var shown wire.Transfer
		if err := json.Unmarshal([]byte(out), &shown); err != nil {
			t.Errorf("a script gets %v:\n%s", err, out)
		}
		if info, err := plain.Stat(to.disk("there/empty/none")); err != nil || !info.IsDir() {
			t.Errorf("the empty folder has not arrived: %v", err)
		}

		// What was put back is where it was, and the copy too.
		out, errOut, code = r.run("", "transfers", "restore", tr.ID)
		if code != 0 {
			t.Errorf("restore: code %d, %s%s", code, out, errOut)
		}
		wantLines(t, "restore", out, "The copies stay at "+target)
		isThere("empty/none", true)
		if text := readFile(t, to.disk("there/taken.txt")); text != "of somebody else" {
			t.Errorf("the file of somebody else has %q", text)
		}

		// This cannot be one transfer.
		known := r.newest().ID
		out, errOut, code = r.mv(at("taken.txt"), to.connection+":there/free.txt", to.connection+":elsewhere")
		if code != 1 || !strings.Contains(errOut, "one connection") {
			t.Errorf("sources in two connections: code %d, %s%s", code, out, errOut)
		}
		if last := r.newest().ID; last != known {
			t.Errorf("a transfer was made: %s", last)
		}
	})
}

// Ctrl+C pauses a move and says where the originals are. When somebody goes on with it, everything arrives.
func TestInterruptedMoveBetweenConnections(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "last.bin": r.held})
		put(t, to.root, map[string]string{"there/": ""})
		before, all := inventory(t, from.root), readTree(t, from.root)
		goOn := r.hold("last.bin")
		id, c, printed, problems := r.startMv(from.connection+":docs", from.connection+":last.bin", to.connection+":there")
		r.allButOne(id)
		if err := c.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		if code := r.endOf(c); code != 1 {
			t.Errorf("code %d, want 1\n%s%s", code, printed, problems)
		}
		wantLines(t, "after Ctrl+C", problems.String(), "The transfer is paused. Go on with: filebridge transfers resume "+id,
			"The originals are all where they were. Files that were only half copied go on where they were, or begin anew if the server cannot do that.")
		if tr := r.transfer(http.MethodGet, id, ""); tr.State != wire.TransferPaused || tr.Originals.Done+tr.Originals.Failed != 0 {
			t.Errorf("%s, %s", summary(tr), inJSON(tr.Originals))
		}
		from.want(before)
		goOn()
		r.transfer(http.MethodPost, id, "/resume")
		r.went(id, wire.FileCounts{Total: 3, Done: 3}, wire.Originals{Total: 2, Done: 2, Bytes: 2 + int64(len(r.held))})
		want := all.under("there")
		want["there/"] = ""
		wantTree(t, to.root, want)
		made, gone := from.originals(id, "", "docs", "last.bin")
		from.want(before.after(t, made, gone...))
	})
}

// A move frees no space. That comes when somebody empties the trash of this one move, and then nothing else goes, not
// even what is in the same folder.
func TestEmptyTheTrashOfOneMove(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		large := strings.Repeat("0123456789abcdef", 1<<16)
		put(t, from.root, map[string]string{
			"docs/film.mov": large, "docs/sub/b.txt": "b", "docs/none/": "", "single.txt": "single",
			"first/a.txt": "of another move", "deleted.txt": "deleted", "box/deleted.txt": "deleted there", "stays.txt": "stays",
		})
		put(t, to.root, map[string]string{"there/": ""})
		r.whole(from.remove(from.sources("deleted.txt", "box/deleted.txt")...), 2)
		first := r.move("there", from.sources("first")...)
		r.went(first, wire.FileCounts{Total: 1, Done: 1}, wire.Originals{Total: 1, Done: 1, Bytes: 15})

		before, size := inventory(t, from.root), int64(len(large)+1+6)
		id := r.move("there", from.sources("docs", "single.txt")...)
		r.went(id, wire.FileCounts{Total: 3, Done: 3}, wire.Originals{Total: 2, Done: 2, Bytes: size})
		made, gone := from.originals(id, "", "docs", "single.txt")
		now := from.want(before.after(t, made, gone...)) // as the same things of the disk, so the space is still used
		there := inventory(t, to.root)

		if totals := r.counted(url.Values{"transfer": {id}}); totals.Things != 2 || totals.Bytes != size || totals.Left != 0 {
			t.Errorf("the question before the deletion has the numbers %+v, want 2 things with %d bytes", totals, size)
		}
		from.onlyOurs()
		if out, errOut, code := r.run("", "trash", "empty", "--transfer", "", "--yes"); code != 2 {
			t.Errorf("with the empty variable of a script: code %d, %s%s", code, out, errOut)
		}
		from.want(now)
		out, errOut, code := r.run("", "trash", "empty", "--transfer", id, "--yes")
		if code != 0 {
			t.Errorf("code %d, %s%s", code, out, errOut)
		}
		from.awaitGone(from.folderOfMove(gone))
		now.anyTime(path.Dir(path.Dir(gone[0].to)))
		from.want(now.without(t, path.Dir(gone[0].to)))
		to.want(there)
		var left []string
		for _, entry := range from.trash() {
			left = append(left, entry.Path)
		}
		if slices.Sort(left); !slices.Equal(left, []string{"box/deleted.txt", "deleted.txt", "first"}) {
			t.Errorf("the list of the trash has %q", left)
		}
		if tr := r.transfer(http.MethodGet, id, ""); tr.InTrash != 0 || tr.Originals.Bytes != 0 || tr.Originals.Done != 2 {
			t.Errorf("after the deletion: %s, %s", summary(tr), inJSON(tr.Originals))
		}
		// Now nothing is left to put back, and somebody who tries hears it.
		if err := r.do(http.MethodPost, "/v1/transfers/"+id+"/restore", nil, nil); err == nil {
			t.Error("the originals come back from nowhere")
		}
	})
}

// folderOfMove is the folder in the trash that some renames go to.
func (p *place) folderOfMove(gone []rename) string { return path.Dir(gone[0].to) }

// A program that has a file open goes on writing into it in the trash, all the time. Whoever names the thing by its id hears
// that twice, with what he can do, and then it goes.
func TestProgramNeverStopsWritingIntoAnOriginal(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		put(t, r.from.root, map[string]string{"docs/a.txt": "a", "docs/log": "the first line\n"})
		put(t, r.to.root, map[string]string{"there/": ""})
		id := r.move("there", r.from.sources("docs")...)
		r.went(id, wire.FileCounts{Total: 2, Done: 2}, wire.Originals{Total: 1, Done: 1, Bytes: 16})
		log, err := plain.OpenToWrite(r.from.disk(r.from.trashOf("", id) + "/docs/log"))
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		entry := r.from.trash()[0]
		for _, want := range []string{"may have been written after it was copied", `something writes into "docs" again and again, so nothing was deleted. End that program, or choose "docs" once more`, ""} {
			if _, err := log.WriteString("one more line\n"); err != nil {
				t.Fatal(err)
			}
			out, errOut, code := r.run("", "trash", "delete", entry.ID, "--yes")
			if (code == 0) != (want == "") || !strings.Contains(out+errOut, want) {
				t.Errorf("code %d, want %q in\n%s%s", code, want, out, errOut)
			}
		}
		if left := r.from.trash(); len(left) != 0 {
			t.Errorf("the list has %s", inJSON(left))
		}
	})
}

// The list of vsftpd has no exact times. A file with a fixed size, such as the disk of a virtual machine, is written after
// its move, by a program that still has it open. Only the time tells that, so the erase has to ask for it.
func TestFileOfTheSameSizeIsWrittenAfterItsMove(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, s realServer) {
		r := &road{engine: p.engine, from: p, to: onThisComputer(p.engine, t.TempDir())}
		put(t, p.root, map[string]string{"box/disk.img": "version 1"})
		put(t, r.to.root, map[string]string{"there/": ""})
		past := time.Now().Add(-72 * time.Hour)
		if err := plain.Chtimes(p.disk("box/disk.img"), past, past); err != nil {
			t.Fatal(err)
		}
		image, err := plain.OpenToWrite(p.disk("box/disk.img"))
		if err != nil {
			t.Fatal(err)
		}
		defer image.Close()
		r.went(r.move("there", p.sources("box/disk.img")...), wire.FileCounts{Total: 1, Done: 1}, wire.Originals{Total: 1, Done: 1, Bytes: 9})
		if _, err := image.WriteAt([]byte("version 2"), 0); err != nil {
			t.Fatal(err)
		}
		out, errOut, code := r.run("", "trash", "empty", "--yes")
		if code != 1 || !strings.Contains(out+errOut, `something in "box/disk.img" may have been written after it was copied`) {
			t.Errorf("code %d\n%s%s", code, out, errOut)
		}
		if entries := p.trash(); len(entries) != 1 || !entries[0].Unproven || readFile(t, p.disk(entries[0].Place)) != "version 2" {
			t.Errorf("the list has %s", inJSON(entries))
		}
	})
}

// filebridge cannot delete for good on every WebDAV server. Before somebody does that by hand, he has to hear what was
// written into the originals.
func TestWrittenIntoAnOriginalOverWebDAV(t *testing.T) {
	t.Parallel()
	e, root := start(t), t.TempDir()
	id := e.add("webdav", "", map[string]string{"url": startDavServer(t, root).URL, "user": "me", "pass": "dav-pass-1"})
	from := &place{engine: e, root: root, connection: id, remote: true, untidy: true}
	r := &road{engine: e, from: from, to: onThisComputer(e, t.TempDir())}
	put(t, from.root, map[string]string{"docs/a.txt": "a", "single.txt": "single"})
	put(t, r.to.root, map[string]string{"there/": ""})
	move := r.move("there", from.sources("docs", "single.txt")...)
	r.went(move, wire.FileCounts{Total: 2, Done: 2}, wire.Originals{Total: 2, Done: 2, Bytes: 7})
	put(t, from.disk(from.trashOf("", move)), map[string]string{"docs/new.txt": "new", "single.txt": "a longer text"})
	out, errOut, code := e.run("", "trash", "empty", "--transfer", move, "--yes")
	if code != 1 {
		t.Errorf("code %d", code)
	}
	for _, name := range []string{"docs", "single.txt"} {
		if !strings.Contains(out+errOut, `something in "`+name+`" may have been written after it was copied`) {
			t.Errorf("nobody says that something was written into %q:\n%s%s", name, out, errOut)
		}
	}
	for _, entry := range from.trash() {
		if !entry.Unproven || entry.Problem == nil || entry.Problem.Code != wire.CodeChanged {
			t.Errorf("the list has %s", inJSON(entry))
		}
	}
}

// The disk with the copy goes away in the moment in which the original goes. The move waits for it, perhaps for days, and
// the old place is empty. So the command says where the original is.
func TestOriginalIsNamedWhileTheMoveWaitsForItsTarget(t *testing.T) {
	t.Parallel()
	e := start(t)
	r := &road{engine: e, from: overSFTP(e, t.TempDir(), openSSH()), to: onThisComputer(e, t.TempDir())}
	put(t, r.from.root, map[string]string{"docs/a.txt": "a"})
	put(t, r.to.root, map[string]string{"there/": ""})
	away := sync.OnceFunc(func() {
		if err := plain.Rename(r.to.disk("there"), r.to.disk("away")); err != nil {
			t.Error(err)
		}
	})
	r.from.server.watch(func(q request, _ func()) bool {
		if q.isRename() && strings.Contains(q.target, "filebridge-trash") {
			away()
		}
		return true
	})
	id := r.move("there", r.from.sources("docs")...)
	r.await(id, "waiting for the target", func(t wire.Transfer) bool {
		return t.State == wire.TransferFinished || t.State == wire.TransferWaiting && t.Reason.Code == wire.CodePathNotFound
	})
	if _, err := plain.Lstat(r.from.disk("docs")); !os.IsNotExist(err) {
		t.Fatalf("the original has not gone: %v", err)
	}
	out, errOut, _ := e.run("", "transfers", id)
	if !strings.Contains(out+errOut, "filebridge-trash") || !strings.Contains(out+errOut, "at its old place and at") {
		t.Errorf("nobody says where the original is:\n%s%s", out, errOut)
	}
	if err := plain.Rename(r.to.disk("away"), r.to.disk("there")); err != nil {
		t.Fatal(err)
	}
	r.finished(id)
}

// A program can have a file open while its folder goes to the trash, and write into it there. The target does not have
// that, so no script that empties the trash deletes it, however often. Whoever names the thing by its id hears it once.
func TestWrittenIntoAnOriginalInTheTrash(t *testing.T) {
	onEveryRoad(t, func(t *testing.T, r *road) {
		from, to := r.from, r.to
		put(t, from.root, map[string]string{
			"docs/a.txt": "a", "docs/deep/b.txt": "b", "papers/c.txt": "c", "single.txt": "single", "back/d.txt": "d", "proven/e.txt": "e",
		})
		put(t, to.root, map[string]string{"there/": ""})
		id := r.move("there", from.sources("docs", "papers", "single.txt", "back", "proven")...)
		r.went(id, wire.FileCounts{Total: 6, Done: 6}, wire.Originals{Total: 5, Done: 5, Bytes: 11})
		there, trash, entries := inventory(t, to.root), from.trashOf("", id), map[string]wire.TrashEntry{}
		for _, entry := range from.trash() {
			entries[entry.Path] = entry
		}
		put(t, from.disk(trash), map[string]string{"docs/deep/new.txt": "new", "single.txt": "a longer text", "back/d.txt": "D, and more"})
		if err := plain.WriteFile(from.disk(trash+"/papers/c.txt"), []byte("C"), 0o600); err != nil { // the size is the same
			t.Fatal(err)
		}
		now := inventory(t, from.root)
		// run deletes for good, and compares the disk afterwards.
		run := func(what string, want int, args ...string) string {
			t.Helper()
			from.onlyOurs()
			out, errOut, code := r.run("", append([]string{"trash"}, args...)...)
			if code != want {
				t.Errorf("%s: code %d, want %d\n%s%s", what, code, want, out, errOut)
			}
			now.anyTime(trash)
			now = from.want(now)
			return out + errOut
		}

		text := run("the first try by the id", 1, "delete", entries["papers"].ID, "--yes")
		if !strings.Contains(text, `something in "papers" may have been written after it was copied, so nothing was deleted`) {
			t.Errorf("the reason is\n%s", text)
		}
		now = now.without(t, trash+"/proven") // the only one that is still as it was copied
		text = run("everything of the move", 1, "empty", "--transfer", id, "--yes")
		for _, name := range []string{"docs", "back"} {
			if !strings.Contains(text, fmt.Sprintf("something in %q may have been written after it was copied", name)) {
				t.Errorf("the reasons do not name %q:\n%s", name, text)
			}
		}
		for night := range 2 {
			if night == 1 { // the engine does not run all the time
				if code := r.stop(syscall.SIGTERM); code != 0 {
					t.Errorf("the engine ended with code %d", code)
				}
				r.launch()
			}
			// Nothing has failed, but all of it stays until somebody has looked at it.
			run("everything of the move once more", 4, "empty", "--transfer", id, "--yes")
			run("everything of the connection", 4, "empty", from.connection, "--yes")
			run("everything", 4, "empty", "--yes")
		}
		left := map[string]string{}
		for _, name := range []string{"docs", "papers", "single.txt", "back"} {
			left[name] = trash + "/" + name
		}
		for at, entry := range from.wantTrash(left) {
			if entry.Problem == nil || entry.Problem.Code != wire.CodeChanged {
				t.Errorf("the list does not say why %q is still there: %s", at, inJSON(entry))
			}
		}

		// It comes back with what was written. The others go, because somebody has named them after the refusal. If
		// something is written again, he hears that once more.
		restored, err := r.restoreEntries(entries["back"].ID)
		if err != nil {
			t.Fatal(err)
		}
		r.whole(restored.ID, 1)
		now = from.want(now.after(t, nil, rename{trash + "/back", "back"}))
		put(t, from.disk(trash), map[string]string{"docs/deep/newer.txt": "newer"})
		now = inventory(t, from.root)
		run("written once more", 1, "delete", entries["docs"].ID, "--yes")
		now = now.without(t, trash+"/docs", trash+"/papers", trash+"/single.txt")
		from.onlyOurs()
		for _, name := range []string{"docs", "papers", "single.txt"} {
			if out, errOut, code := r.run("", "trash", "delete", entries[name].ID, "--yes"); code != 0 {
				t.Errorf("%q, after the refusal: code %d\n%s%s", name, code, out, errOut)
			}
		}
		from.wantTrash(nil)
		from.tidyTrash("")
		from.want(now.withoutTrash())
		to.want(there)
	})
}

// A move takes its sources away from the beginning, and brings new things to the target until it has ended. Whatever is
// in the way of that is refused, in both orders, and the other one is named.
func TestMovesBetweenConnectionsInTheWay(t *testing.T) {
	t.Parallel()
	e := start(t)
	from, to := overSFTP(e, t.TempDir(), ""), overSFTP(e, t.TempDir(), "")
	r := &road{engine: e, from: from, to: to}
	put(t, from.root, map[string]string{
		"docs/a/x.txt": "x", "docs/a/old.txt": "old", "docs/a/older.txt": "older", "docs/ab": "not in a", "other/z.txt": "z", "target/": "",
	})
	put(t, to.root, map[string]string{"up/target/": "", "other/z.txt": "z", "docs/a/x.txt": "the same path elsewhere"})
	from.whole(from.remove(from.sources("docs/a/old.txt", "docs/a/older.txt")...), 2)
	entries := from.inTrash("docs/a/old.txt", "docs/a/older.txt")
	before, there := inventory(t, from.root), inventory(t, to.root)
	from.server.setAway(true)
	to.server.setAway(true)

	// ask is one of the requests of this test.
	type ask func() (wire.Transfer, error)
	send := func(n wire.NewTransfer) ask { return func() (wire.Transfer, error) { return r.ask(n) } }
	remove := func(p *place, at string) ask {
		return send(wire.NewTransfer{Operation: wire.OperationDelete, Sources: p.sources(at)})
	}
	moves := func(p *place, at string, to *place, folder string) ask {
		return send(wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources(at), Target: to.to(folder)})
	}
	copies := func(p *place, at string, to *place, folder string) ask {
		return send(wire.NewTransfer{Sources: p.sources(at), Target: to.to(folder)})
	}
	renames := func(p *place, at, name string) ask { return send(p.renaming(p.sources(at)[0], name)) }
	this := moves(from, "docs/a", to, "up/target")
	for _, test := range []struct {
		name     string
		other    ask
		together bool
	}{
		{"the same once more", this, false},
		{"a delete of it", remove(from, "docs/a"), false},
		{"a delete of something in it", remove(from, "docs/a/x.txt"), false},
		{"a new name for it", renames(from, "docs/a", "b"), false},
		{"a new name for the folder around it", renames(from, "docs", "papers"), false},
		{"a move within the connection", moves(from, "docs/a", from, "target"), false},
		{"a move of something in it to the other connection", moves(from, "docs/a/x.txt", to, "other"), false},
		{"a move of the folder around it to the other connection", moves(from, "docs", to, "other"), false},
		{"a copy of it", copies(from, "docs/a", to, "other"), false},
		{"a copy of something in it", copies(from, "docs/a/x.txt", from, "other"), false},
		{"a copy that goes there", copies(from, "other/z.txt", from, "docs/a"), false},
		{"a move that goes there from the other connection", moves(to, "other/z.txt", from, "docs/a"), false},
		{"a restore of what is in a trash in it", func() (wire.Transfer, error) { return r.restoreEntries(entries[0].ID) }, false},
		{"an erase of what is in a trash in it", func() (wire.Transfer, error) { return from.askErase(wire.EraseTrash{IDs: []string{entries[1].ID}}) }, false},
		{"a delete of the target", remove(to, "up/target"), false},
		{"a new name for the target", renames(to, "up/target", "goal"), false},
		{"a move of the folder around the target", moves(to, "up", from, "other"), false},
		{"another thing that begins in the same way", remove(from, "docs/ab"), true},
		{"the same path in the other connection", remove(to, "docs/a"), true},
		{"a copy to the same target", copies(from, "other/z.txt", to, "up/target"), true},
		{"a move to the same target", moves(from, "other/z.txt", to, "up/target"), true},
	} {
		for i, order := range [][2]ask{{this, test.other}, {test.other, this}} {
			name := test.name + []string{", second", ", first"}[i]
			first, err := order[0]()
			if err != nil {
				t.Errorf("%s: the first one is refused: %v", name, err)
				continue
			}
			known := r.newest().ID
			inTheWay := func(when string) {
				t.Helper()
				second, err := order[1]()
				if err == nil {
					t.Errorf("%s%s: both are accepted", name, when)
					r.transfer(http.MethodPost, second.ID, "/cancel")
				} else if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
					t.Errorf("%s%s: the answer names %+v, not %s", name, when, e.Details, first.ID)
				} else if r.newest().ID != known {
					t.Errorf("%s%s: the transfer that was refused is in the list", name, when)
				}
			}
			if !test.together {
				inTheWay("")
				if first.Operation != wire.OperationErase { // which knows no pause
					r.transfer(http.MethodPost, first.ID, "/pause")
					inTheWay(", with a pause")
				}
			}
			var second wire.Transfer
			if test.together {
				if second, err = order[1](); err != nil {
					t.Errorf("%s: %v", name, err)
				} else {
					r.transfer(http.MethodPost, second.ID, "/cancel")
				}
			}
			r.transfer(http.MethodPost, first.ID, "/cancel")
			r.await(first.ID, "cancelled", func(tr wire.Transfer) bool { return tr.State == wire.TransferCancelled })
			if !test.together {
				if second, err = order[1](); err != nil {
					t.Errorf("%s, after the first one was cancelled: %v", name, err)
				} else {
					r.transfer(http.MethodPost, second.ID, "/cancel")
				}
			}
		}
	}
	from.want(before)
	to.want(there)

	// As long as originals are on their way to the trash, nobody puts the others back, and the copies stay.
	from.server.setAway(false)
	to.server.setAway(false)
	wait, goOn := gate(t)
	arrived, once := make(chan struct{}), sync.Once{}
	from.server.watch(func(q request, _ func()) bool {
		if q.isRename() && q.path == "docs/a" {
			once.Do(func() { close(arrived) })
			waitFor(t, wait)
		}
		return true
	})
	id := r.move("up/target", from.sources("docs/ab", "docs/a")...)
	r.happens("the original goes to the trash", arrived)
	r.await(id, "with one original in the trash", func(tr wire.Transfer) bool { return tr.Originals.Done == 1 })
	refused := func(what string, err error) {
		t.Helper()
		if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != id {
			t.Errorf("%s: the answer names %+v, not %s", what, e.Details, id)
		}
	}
	refused("a restore of the move", r.do(http.MethodPost, "/v1/transfers/"+id+"/restore", nil, nil))
	_, err := r.restoreEntries(from.inTrash("docs/ab")[0].ID)
	refused("a restore of the one that is there", err)
	_, err = remove(to, "up/target/ab")()
	refused("a delete of its copy", err)
	_, err = remove(from, "docs/a")()
	refused("a delete of the other one", err)
	goOn()
	r.went(id, wire.FileCounts{Total: 2, Done: 2}, wire.Originals{Total: 2, Done: 2, Bytes: 9})
	r.whole(r.restore(id), 2)
	for at, want := range map[string]string{
		from.disk("docs/a/x.txt"): "x", from.disk("docs/ab"): "not in a", to.disk("up/target/a/x.txt"): "x", to.disk("up/target/ab"): "not in a",
	} {
		if text := readFile(t, at); text != want {
			t.Errorf("%s has %q", filepath.Base(at), text)
		}
	}
}
