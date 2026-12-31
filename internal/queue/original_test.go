package queue

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// other is the target of the moves here. Their sources are at there.
const other = "c_2"

// newBetween is a bench with two servers. The first one has things of every kind that can go.
func newBetween(t *testing.T) (b *bench, source, target *server) {
	b = newBench(t, here, there, other)
	source, target = b.fillBetween()
	return b, source, target
}

func (b *bench) fillBetween() (source, target *server) {
	source, target = b.files.servers[there], b.files.servers[other]
	for _, path := range []string{"docs/a", "docs/sub/b", "docs/sub/c", "x"} {
		source.put(path, "content of "+path)
	}
	source.put("docs/empty/", "")
	target.put("in/", "")
	return source, target
}

// take moves things from one server to the folder "in" of the other one.
func (b *bench) take(paths ...string) wire.Transfer {
	b.t.Helper()
	return b.request(newTake(paths...))
}

func newTake(paths ...string) wire.NewTransfer {
	n := wire.NewTransfer{Operation: wire.OperationMove, Target: new(at(other, "in"))}
	for _, path := range paths {
		n.Sources = append(n.Sources, wire.Source{Location: at(there, path)})
	}
	return n
}

// wantOriginals compares what a transfer says about its originals.
func wantOriginals(t *testing.T, what string, tr wire.Transfer, total, done, failed int64) {
	t.Helper()
	if got := tr.Originals; got == nil || got.Total != total || got.Done != done || got.Failed != failed {
		t.Errorf("%s: the originals are %+v, want %d, %d done, %d failed", what, got, total, done, failed)
	}
}

// failedOriginal returns the only item of a transfer that is about an original.
func (b *bench) failedOriginal(id string) wire.TransferItem {
	b.t.Helper()
	var found []wire.TransferItem
	for _, it := range b.items(id, wire.ItemFailed) {
		if it.Target == nil {
			found = append(found, it)
		}
	}
	return one(b.t, found)
}

// wantReason makes sure that an item has failed with a code and a text.
func wantReason(t *testing.T, what string, it wire.TransferItem, code wire.Code, text string) {
	t.Helper()
	if it.State != wire.ItemFailed || it.Error == nil || it.Error.Code != code || !strings.Contains(it.Error.Message, text) {
		t.Errorf("%s: got %+v, %+v, want %s and %q", what, it, it.Error, code, text)
	}
}

// Both halves: everything is at the target, and the originals are in the trash beside their old place.
func TestMoveAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, source, _ := newBetween(t)
		before := source.everything()
		tr := b.take("docs", "x")
		wantOriginals(t, "at once", tr, 2, 0, 0)
		if want := []wire.Location{at(there, ""), at(other, "in")}; !slices.Equal(tr.Folders, want) {
			t.Errorf("the folders are %v", tr.Folders)
		}
		tr = b.finish(tr.ID)
		size := int64(len("content of docs/a") + len("content of docs/sub/b")*2 + len("content of x"))
		if tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || tr.Bytes != (wire.ByteCounts{Total: size, Done: size}) || tr.InTrash != 2 || len(tr.Warnings) != 0 {
			t.Errorf("got %+v", tr)
		}
		if *tr.Originals != (wire.Originals{Total: 2, Done: 2, Bytes: size}) {
			t.Errorf("the originals are %+v", tr.Originals)
		}
		arrived := map[string]string{
			"in/": "", "in/docs/": "", "in/docs/a": "content of docs/a", "in/docs/sub/": "", "in/docs/sub/b": "content of docs/sub/b",
			"in/docs/sub/c": "content of docs/sub/c", "in/docs/empty/": "", "in/x": "content of x",
		}
		b.wantAll(other, arrived)
		want := map[string]string{".filebridge-trash/": "", ".filebridge-trash/op/": ""}
		for path, text := range before {
			want[".filebridge-trash/op/"+path] = text
		}
		b.wantAll(there, want)
		// The list of files has only the copies.
		for _, it := range b.items(tr.ID, "") {
			if it.Target == nil || it.State != wire.ItemDone || it.Verified != "readback" {
				t.Errorf("got %+v", it)
			}
		}
		id := tr.ID
		page, err := b.Trash(t.Context(), wire.TrashFilter{Transfer: &id}, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			if e.MovedTo == nil || *e.MovedTo != at(other, "in/"+e.Path) || e.Problem != nil || e.Replaced || e.Size == nil {
				t.Errorf("got %+v", e)
			}
		}
		if len(page.Entries) != 2 || page.Totals.Bytes != size || page.Totals.Things != 2 || page.Totals.Unsized != 0 || page.Totals.Left != 0 {
			t.Errorf("got %+v", page.Totals)
		}
		b.clean(t)

		// And back. The copies stay.
		b.finish(b.putBack(tr.ID).ID)
		if got := b.without(there); !maps.Equal(got, before) {
			t.Errorf("put back: %v", got)
		}
		b.wantAll(other, arrived)
		if tr = b.get(tr.ID); tr.InTrash != 0 || *tr.Originals != (wire.Originals{Total: 2, Done: 2}) {
			t.Errorf("put back: %+v, %+v", tr, tr.Originals)
		}
	})
}

// From and to this computer, and with a target that takes no marker or no temporary names, or that shows nothing for
// certain.
func TestMoveAwayEverywhere(t *testing.T) {
	for name, set := range map[string]func(b *bench, target *server) (from, to string){
		"to this computer": func(b *bench, _ *server) (string, string) {
			b.files.servers[here].mount = "/"
			b.files.servers[here].put("in/", "")
			return there, here
		},
		"no marker": func(_ *bench, target *server) (string, string) { target.noMark = true; return there, other },
		"direct":    func(_ *bench, target *server) (string, string) { target.direct = true; return there, other },
		"like FTP": func(_ *bench, target *server) (string, string) {
			target.noHas, target.vague = true, true
			return there, other
		},
		"object store": func(_ *bench, target *server) (string, string) {
			target.names.VirtualFolders = true
			return there, other
		},
		"ignoring case": func(_ *bench, target *server) (string, string) { target.names.IgnoreCase = true; return there, other },
	} {
		synctest.Test(t, func(t *testing.T) {
			b, _, target := newBetween(t)
			from, to := set(b, target)
			n := newTake("docs", "x")
			n.Target = new(at(to, "in"))
			tr := b.finish(b.request(n).ID)
			wantOriginals(t, name, tr, 2, 2, 0)
			if tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || len(b.outside(from)) != 0 || len(b.outside(to)) != 4 {
				t.Errorf("%s: got %+v, %v, %v", name, tr, b.outside(from), b.outside(to))
			}
			if isStore := name == "object store"; slices.Contains(tr.Warnings, noEmptyFolders) != isStore || len(tr.Warnings) > 1 {
				t.Errorf("%s: %q", name, tr.Warnings)
			}
			if len(b.files.temporary()) != 0 || target.marker() != "" {
				t.Errorf("%s: something is left at the target", name)
			}
			b.clean(t)
		})
	}
}

func TestRefusedBetween(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.servers[here].put("x", "x")
		change := func(do func(n *wire.NewTransfer)) wire.NewTransfer {
			n := newTake("docs")
			do(&n)
			return n
		}
		for _, test := range []struct {
			field, text string
			n           wire.NewTransfer
		}{
			{"sources", "has to come from one connection; use one transfer for each", change(func(n *wire.NewTransfer) { n.Sources = append(n.Sources, wire.Sources(at(here, "x"))...) })},
			{"sources", "has to come from one connection", change(func(n *wire.NewTransfer) { n.Sources = append(n.Sources, wire.Sources(at(other, "y"))...) })},
			{"sources", `"d/.filebridge-trash/op/x" is in a trash; put it back first, or copy it`, newTake("d/.filebridge-trash/op/x")},
			{"sources", `"filebridge-trash" is in a trash`, newTake("filebridge-trash")},
			{"sources", "a whole connection", newTake("")},
			{"name", "a move to another connection cannot give a new name", change(func(n *wire.NewTransfer) { n.Name = "new" })},
			{"on_conflict", "on_conflict must be one of keep_both, skip", change(func(n *wire.NewTransfer) { n.OnConflict = wire.Fail })},
			{"on_conflict", "on_conflict must be one of keep_both, skip", change(func(n *wire.NewTransfer) { n.OnConflict = wire.Replace })},
			{"on_conflict", "on_conflict must be one of keep_both, skip", change(func(n *wire.NewTransfer) { n.OnConflict = wire.Update })},
			{"target", "is in a trash", change(func(n *wire.NewTransfer) { n.Target.Path = ".filebridge-trash" })},
		} {
			_, err := b.Create(t.Context(), test.n)
			e := wantCode(t, err, wire.CodeBadRequest)
			if e.Details == nil || e.Details.Field != test.field || !strings.Contains(e.Message, test.text) {
				t.Errorf("got %v with %+v, want %s and %q", err, e.Details, test.field, test.text)
			}
		}
		if n := b.files.count(""); n != 0 {
			t.Errorf("%d calls", n)
		}
	})
}

// What certainly could not go is refused before anything is copied. The others in the transfer go.
func TestNothingIsCopiedOfWhatCannotGo(t *testing.T) {
	inUse := wire.Errorf(wire.CodeInUse, "a disk is mounted in it")
	for name, test := range map[string]struct {
		set   func(b *bench, v *server)
		code  wire.Code
		text  string
		undo  func(v *server) // after which another try works, if that is possible
		seen  wire.EntryKind
		alone bool // nothing else can go either
	}{
		"a link in it": {func(_ *bench, v *server) { v.others["docs/sub/l"] = "link" }, wire.CodeCannotMove,
			`nothing of "docs" was copied, because something in it cannot be: "docs/sub/l" is a symbolic link. Take it out of the folder, and try again`, func(v *server) { delete(v.others, "docs/sub/l") }, "", false},
		"a pipe in it": {func(_ *bench, v *server) { v.others["docs/p"] = "special" }, wire.CodeCannotMove,
			`"docs/p" is neither a file nor a folder`, func(v *server) { delete(v.others, "docs/p") }, "", false},
		"a list that is not complete": {func(_ *bench, v *server) { v.hidden["docs/sub"] = "something is missing" }, wire.CodeCannotMove,
			`nobody can be sure that all of "docs" would be copied, so nothing of it was: the folder "docs/sub" could not be read completely: something is missing. When that is solved, try again`, func(v *server) { delete(v.hidden, "docs/sub") }, "", false},
		"a folder that nobody can read": {func(b *bench, _ *server) { b.files.failing("list c_1:docs/sub", 3, errBadLuck) }, wire.CodeRemoteError,
			`nobody can be sure that all of "docs" would be copied, so nothing of it was: bad luck`, func(*server) {}, "", false},
		"a file without a time": {func(b *bench, v *server) { v.noTime = map[string]bool{"docs/sub/b": true} }, wire.CodeCannotMove,
			`the server does not say when "docs/sub/b" was changed, so nobody could tell later whether it is still what was copied; copy "docs"`, func(v *server) { v.noTime = nil }, "", false},
		"a name like that of a trash": {func(_ *bench, v *server) { v.put("docs/filebridge-trash-notes/n", "n") }, wire.CodeCannotMove,
			`"docs/filebridge-trash-notes" has a name that filebridge uses for its trash`, func(v *server) {
				delete(v.files, "docs/filebridge-trash-notes/n")
				delete(v.folders, "docs/filebridge-trash-notes")
			}, "", false},
		"it cannot be renamed": {func(_ *bench, v *server) { v.stays = map[string]error{"docs": ErrCannotMove} }, wire.CodeCannotMove,
			`"docs" cannot be taken away from there, so nothing of it was copied: `, func(v *server) { v.stays = nil }, "", false},
		"a mounted disk": {func(_ *bench, v *server) { v.stays = map[string]error{"docs": inUse} }, wire.CodeInUse,
			`"docs" cannot be taken away from there, so nothing of it was copied: a disk is mounted in it`, func(v *server) { v.stays = nil }, "", false},
		"no right for a trash": {func(_ *bench, v *server) { v.closed = map[string]bool{"": true} }, wire.CodeRemoteDenied,
			`cannot be taken away from there, so nothing of it was copied: nobody may write here`, func(v *server) { v.closed = nil }, "", true},
		"no trash": {func(_ *bench, v *server) { v.noMove = true }, wire.CodeCannotMove,
			`this connection cannot have a trash, so nothing can be taken away from it; copy it, and delete the original with another program`, func(v *server) { v.noMove = false }, "", true},
		"something else than was shown": {func(*bench, *server) {}, wire.CodeChanged, `"docs" is not the same any more`, nil, wire.File, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.files.servers[other].put("in/docs/old", "old") // so the copy of docs has another name, and a warning
			test.set(b, v)
			before := v.everything()
			n := newTake("docs", "x")
			n.Sources[0].Kind = test.seen
			tr := b.finish(b.request(n).ID)
			gone, files := int64(1), wire.FileCounts{Total: 2, Done: 1, Failed: 1}
			if test.alone {
				gone, files = 0, wire.FileCounts{Total: 2, Failed: 2}
			}
			wantOriginals(t, name, tr, 2, gone, 0)
			if tr.Files != files || tr.Bytes.Total != tr.Bytes.Done || len(tr.Warnings) != 0 {
				t.Errorf("%s: got %+v", name, tr)
			}
			for _, it := range b.items(tr.ID, wire.ItemFailed) {
				if it.Source.Path == "docs" {
					wantReason(t, name, it, test.code, test.text)
					// With this code, clients offer another try only if the answer says that it can help.
					if test.code == wire.CodeCannotMove && strings.Contains(it.Error.Message, "try again") && !it.Error.Retryable {
						t.Errorf("%s: another try is not offered: %q", name, it.Error.Message)
					}
				} else if !test.alone {
					t.Errorf("%s: got %+v", name, it)
				}
			}
			if got := b.outside(other); len(got) != int(gone)+1 {
				t.Errorf("%s: the target has %v", name, got)
			}
			if n := b.files.count("mkdir c_2"); n != 0 {
				t.Errorf("%s: %d folders were made at the target", name, n)
			}
			if n := b.count("SELECT count(*) FROM items WHERE place > 0"); n != 0 {
				t.Errorf("%s: %d rows are left", name, n)
			}
			if test.alone {
				if got := v.everything(); test.code == wire.CodeCannotMove && !maps.Equal(got, before) {
					t.Errorf("%s: the source has %v", name, got)
				}
			}
			if test.undo == nil {
				return
			}
			// A second refusal, and then a try that works.
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if again := b.finish(tr.ID); name != "a folder that nobody can read" && again.Files != files {
				t.Errorf("%s, the second time: %+v", name, again.Files)
			}
			b.files.set(func() { test.undo(v) })
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
			wantOriginals(t, name+", again", tr, 2, 2, 0)
			if tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || tr.Bytes.Total != tr.Bytes.Done || len(b.outside(there)) != 0 || len(b.outside(other)) != 5 || len(tr.Notes) != 1 || len(tr.Warnings) != 0 {
				t.Errorf("%s, again: got %+v; %v", name, tr, b.outside(other))
			}
			b.clean(t)
		})
	}
}

// Ten files have got other names at the target, so the note about the folder is only counted. It is refused, and then nothing has
// another name any more, however often somebody tries it.
func TestRefusedBesideManyNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		var paths []string
		for i := range mostNewNames {
			path := fmt.Sprint("f", i)
			v.put(path, path)
			target.put("in/"+path, "of somebody else")
			paths = append(paths, path)
		}
		target.put("in/docs/old", "old")
		v.others["docs/sub/l"] = "link"
		tr := b.finish(b.take(append(paths, "docs")...).ID)
		for try := range 3 {
			if tr.Files.Failed != 1 || len(tr.Warnings) != 0 || len(tr.Notes) != mostNewNames || strings.Contains(tr.Notes[mostNewNames-1], "not shown") {
				t.Errorf("try %d: got %+v", try, tr)
			}
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
		}
		b.files.set(func() { delete(v.others, "docs/sub/l") })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		tr = b.finish(tr.ID)
		if tr.Files.Failed != 0 || len(tr.Warnings) != 0 || len(tr.Notes) != mostNewNames+1 || !strings.Contains(tr.Notes[mostNewNames], "not shown here: 1.") {
			t.Errorf("at the end: got %+v", tr)
		}
		b.clean(t)
	})
}

// Another transfer works in the folder, by a way that nobody can see. What it has half-copied is not copied, so nothing is.
func TestUnfinishedCopyInTheSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		b.files.servers[here].put("film", "a long film")
		b.files.aliases = map[string]wire.Location{"c_3": at(there, "docs/sub")}
		b.files.before("upload", func() error { time.Sleep(time.Hour); return nil })
		copied := b.create("", at("c_3", ""), at(here, "film"))
		b.until(copied.ID, "copying", func(wire.Transfer) bool { return b.files.count("upload") > 0 })
		tr := b.finish(b.take("docs").ID)
		it := one(t, b.items(tr.ID, ""))
		wantReason(t, "docs", it, wire.CodeCannotMove, `nothing of "docs" was copied, because something in it cannot be: "docs/sub/fb-`)
		wantReason(t, "docs", it, wire.CodeCannotMove, "belongs to a copy that has not ended yet")
		wantOriginals(t, "docs", tr, 1, 0, 0)
		b.finish(copied.ID)
	})
}

// Nothing of the source changes before all copies are there, and a cancellation until then is that of a copy.
func TestCancelTheFirstHalf(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		before := v.everything()
		b.files.waiting("upload c_2")
		b.files.before("move", func() error { t.Error("an original was moved"); return nil })
		tr := b.take("docs", "x")
		b.until(tr.ID, "copying", func(tr wire.Transfer) bool { return tr.Files.Done > 0 })
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if got := b.without(there); !maps.Equal(got, before) {
			t.Errorf("the source has %v", got)
		}
		wantOriginals(t, "cancelled", b.get(tr.ID), 2, 0, 0)
		b.clean(t)
	})
}

// skip is about what was chosen, and folders are never joined.
func TestSkipBetween(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		v.put("d/A", "1")
		v.put("d/a", "2")
		v.put("d/z", "3")
		v.put("y", "y")
		v.exact = true
		target.names.IgnoreCase = true
		target.put("in/docs/other", "of somebody else")
		// Somebody takes the name of y while it is uploaded, and one in a folder that was chosen.
		b.once("commit c_2:in/d/z", func() { target.put("in/d/z", "of somebody else") })
		b.once("commit c_2:in/y", func() { target.put("in/y", "of somebody else") })
		n := newTake("docs", "d", "y")
		n.OnConflict = wire.Skip
		tr := b.finish(b.request(n).ID)
		wantOriginals(t, "skip", tr, 3, 1, 0)
		if tr.Files != (wire.FileCounts{Total: 5, Done: 3, Skipped: 2}) {
			t.Errorf("got %+v, %v", tr.Files, b.reasons(tr.ID, wire.ItemSkipped))
		}
		got := b.outside(other)
		want := map[string]string{"in/docs/other": "of somebody else", "in/y": "of somebody else", "in/d/A": "1", "in/d/a (2)": "2", "in/d/z": "of somebody else", "in/d/z (2)": "3"}
		if !maps.Equal(got, want) {
			t.Errorf("the target has %v", got)
		}
		if got := b.outside(there); len(got) != 5 { // docs, x and y
			t.Errorf("the source has %v", got)
		}
		b.clean(t)
	})
}

// If a file of a folder is not copied, all of the folder stays. Another try copies it, and then the folder goes.
func TestFolderStaysWithoutAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		before := b.outside(there)
		b.files.failing("upload c_2:in/docs/sub/b", 3, wire.Errorf(wire.CodeRemoteDenied, "no"))
		tr := b.finish(b.take("docs", "x").ID)
		wantOriginals(t, "without b", tr, 2, 1, 1)
		if tr.Files != (wire.FileCounts{Total: 4, Done: 3, Failed: 1}) {
			t.Errorf("got %+v", tr.Files)
		}
		it := b.failedOriginal(tr.ID)
		wantReason(t, "without b", it, wire.CodeNotCopied, `1 of the 3 files in "docs" was not copied, "docs/sub/b", so all of "docs" stays where it is`)
		if it.Trashed != nil || *it.Kind != wire.Folder {
			t.Errorf("got %+v", it)
		}
		delete(before, "x")
		if got := b.outside(there); !maps.Equal(got, before) || !v.folders["docs/empty"] {
			t.Errorf("the source has %v", got)
		}
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		tr = b.finish(tr.ID)
		wantOriginals(t, "again", tr, 2, 2, 0)
		if tr.Files != (wire.FileCounts{Total: 4, Done: 4}) || b.files.count("upload c_2:in/docs/sub/c") != b.files.count("upload c_2:in/docs/a") {
			t.Errorf("got %+v", tr.Files)
		}
		b.clean(t)
	})
}

// Copies that somebody deletes or damages before the original has gone keep it at its place. Another try copies exactly
// these.
func TestCopyThatDisappears(t *testing.T) {
	for name, test := range map[string]struct {
		do    func(v *server)
		files int64 // that have failed; the folders come on top of them
		text  string
	}{
		"one file":          {func(v *server) { delete(v.files, "in/docs/sub/b") }, 1, `1 file of "docs" is not at the target any more, or has another size there, "docs/sub/b", so "docs" stays where it is. To copy it once more, try again`},
		"another size":      {func(v *server) { v.files["in/docs/a"].text = "short" }, 1, `1 file of "docs" is not at the target any more, or has another size there, "docs/a"`},
		"a folder":          {func(v *server) { v.drop("in/docs/sub") }, 2, `2 files of "docs" are not at the target any more, or have another size there, such as "docs/sub/b", so "docs" stays where it is. To copy them once more, try again`},
		"an empty folder":   {func(v *server) { v.drop("in/docs/empty") }, 0, `the copy of the folder "docs/empty" is not at the target any more`},
		"all of the folder": {func(v *server) { v.drop("in/docs") }, 3, `3 files of "docs" are not`},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, target := newBetween(t)
			before := v.everything()
			b.files.before("look c_1:docs", func() error { t.Errorf("%s: the original was looked at first", name); return nil })
			b.once("list c_2:in/docs", func() { test.do(target) })
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, name, tr, 1, 0, 1)
			wantReason(t, name, b.failedOriginal(tr.ID), wire.CodeNotCopied, test.text)
			if tr.Files.Done != 3-test.files || tr.Files.Failed < test.files || !maps.Equal(b.without(there), before) {
				t.Errorf("%s: got %+v, %v", name, tr.Files, b.without(there))
			}
			b.files.set(func() { b.files.hook, b.files.calls = nil, nil })
			if _, err := b.Retry(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
			wantOriginals(t, name+", again", tr, 1, 1, 0)
			if n := b.files.count("commit c_2"); tr.Files != (wire.FileCounts{Total: 3, Done: 3}) || int64(n) != test.files {
				t.Errorf("%s, again: got %+v with %d uploads, %q", name, tr.Files, n, b.files.calls)
			}
			if n := b.files.count("list c_1:docs/sub"); n != 1 { // right before the rename, and not to find new files
				t.Errorf("%s, again: the original was read %d times", name, n)
			}
			b.clean(t)
		})
	}
}

// The same while the disk of the target is away: nothing has failed, and the transfer waits.
func TestTargetGoesAwayBeforeTheOriginal(t *testing.T) {
	for _, isServer := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, _, _ := newBetween(t)
			b.files.servers[other] = newFake(other).servers[other]
			target := b.files.servers[other]
			target.mount = "/usb"
			target.below = newFake(other).servers[other]
			target.below.mount = "/"
			target.put("usb/in/", "")
			target.below.put("usb/in/", "")
			if isServer {
				target.sayNothing()
			}
			b.once("list c_2:usb/in/docs", target.swapDisk)
			n := newTake("docs")
			n.Target.Path = "usb/in"
			tr := b.request(n)
			b.until(tr.ID, "waiting", isWaiting)
			time.Sleep(time.Hour)
			tr = b.get(tr.ID)
			wantOriginals(t, "away", tr, 1, 0, 0)
			if !isWaiting(tr) || tr.Files.Failed != 0 || b.files.count("move") != 0 {
				t.Errorf("got %+v", tr)
			}
			b.files.set(target.swapDisk)
			wantOriginals(t, "back", b.finish(tr.ID), 1, 1, 0)
			b.clean(t)
		})
	}
}

// Links on a server: the list shows what they lead to.
func TestLinksThatGoAway(t *testing.T) {
	// A relative link in the folder leads nowhere from the trash. Some servers say so, and others say nothing.
	for _, lists := range []string{"dead", "silent"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.lists, v.relative = lists, map[string]string{"docs/sub/b": "docs/sub"}
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, lists, tr, 1, 1, 0)
			if e := b.entry("docs"); e.Problem != nil {
				t.Errorf("%s: %+v", lists, e.Problem)
			}
			b.clean(t)
		})
	}
	// What one of the chosen things leads to goes before it, or after it.
	for _, order := range [][]string{{"docs", "links"}, {"links", "docs"}} {
		for _, lists := range []string{"dead", "silent"} {
			synctest.Test(t, func(t *testing.T) {
				b, v, _ := newBetween(t)
				v.lists = lists
				v.put("links/l", "content of docs/a")
				v.put("links/z", "z")
				b.files.before("after move c_1:docs", func() error {
					b.files.set(func() { // from here on, the link leads nowhere
						for path := range v.files {
							if name := plainPath(path); strings.HasSuffix(name, "links/l") {
								delete(v.files, path)
								v.others[path] = "link"
								v.relative = map[string]string{path: "nowhere"}
								v.asLink = map[string]bool{path: true}
							}
						}
					})
					return nil
				})
				tr := b.finish(b.take(order...).ID)
				wantOriginals(t, fmt.Sprint(order, lists), tr, 2, 2, 0)
				b.clean(t)
			})
		}
	}
}

// A chosen link beside its target: when that has gone, only the link itself is left.
func TestChosenLinkGoesAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("link", "content of x")
		b.once("list c_2:in/docs", func() {
			delete(v.files, "link")
			v.others["link"] = "link"
		})
		b.files.before("look c_1:link", func() error {
			b.files.set(func() { delete(v.files, "link"); v.others["link"] = "link" })
			return nil
		})
		tr := b.finish(b.take("link").ID)
		wantOriginals(t, "link", tr, 1, 1, 0)
		if e := b.entry("link"); *e.Kind != wire.Link || e.Problem != nil {
			t.Errorf("got %+v", e)
		}
		if n := b.count("SELECT count(*) FROM trash WHERE seal IS NULL"); n != 1 {
			t.Error("it has a seal")
		}
		if it := b.eraseOne(b.entry("link").ID); it.State != wire.ItemDone {
			t.Errorf("got %+v", it.Error)
		}
	})
}

// The target is in the source, by a way that nobody can see.
func TestTargetInsideOfTheSource(t *testing.T) {
	for _, isHidden := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.files.aliases = map[string]wire.Location{"c_3": at(there, "docs/sub")}
			if isHidden { // the source does not show the folder with the target
				v.put("docs/in/", "")
				b.files.aliases["c_3"] = at(there, "docs/in")
				v.secret = "docs/in"
			}
			n := newTake("docs")
			n.Target = new(at("c_3", ""))
			tr := b.request(n)
			if !isHidden {
				tr = b.finish(tr.ID)
				wantOriginals(t, "inside", tr, 1, 0, 1)
				wantReason(t, "inside", b.failedOriginal(tr.ID), wire.CodeCannotMove, `the target folder is inside of "docs", by another way, so "docs" stays where it is. Whoever deletes "docs" deletes its copy too`)
				if n := b.files.count("move"); n != 0 {
					t.Errorf("%d moves", n)
				}
				return
			}
			// The copy has gone with the original, so the target folder is missing. Only the user can end that.
			tr = b.until(tr.ID, "waiting", isWaiting)
			if len(b.trash("")) != 0 {
				t.Error("it is in the list before anybody knows how that has ended")
			}
			if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			wantOriginals(t, "hidden", b.get(tr.ID), 1, 0, 1)
			it := b.failedOriginal(tr.ID)
			wantReason(t, "hidden", it, wire.CodeChanged, `"docs" went to the trash, and its copy cannot be seen any more; the two connections may lead to the same place. Put "docs" back`)
			if e := b.entry("docs"); it.Trashed == nil || it.Trashed.Path != e.Place || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
				t.Errorf("got %+v, %+v", it, e)
			}
			b.finish(b.putBack(tr.ID).ID)
			if got := b.outside(there); got["docs/a"] == "" || got["docs/in/docs/a"] == "" {
				t.Errorf("put back: %v", got)
			}
			b.clean(t)
		})
	}
}

// Both connections lead to the same folder. The copy gets another name beside the original, and nothing is lost.
func TestTwoConnectionsToOneFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, _ := newBetween(t)
		before := b.outside(there)
		b.files.aliases = map[string]wire.Location{"c_3": at(there, "")}
		n := newTake("docs")
		n.Target = new(at("c_3", ""))
		tr := b.finish(b.request(n).ID)
		wantOriginals(t, "one folder", tr, 1, 1, 0)
		got := b.outside(there)
		if len(got) != len(before) || got["docs (2)/sub/b"] != before["docs/sub/b"] || got["docs/a"] != "" {
			t.Errorf("the server has %v", got)
		}
		b.finish(b.putBack(tr.ID).ID)
		if got := b.outside(there); len(got) != 2*len(before)-1 || got["docs/a"] != before["docs/a"] {
			t.Errorf("put back: %v", got)
		}
		b.clean(t)
	})
}

// What is in the trash of the folder goes along, and the list has its new place, however the last look ends.
func TestTrashInsideOfAnOriginal(t *testing.T) {
	// Without the transfer, nobody can compare anything, and the places are right all the same.
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("docs/old", "old")
		b.finish(b.remove(at(there, "docs/old")).ID)
		b.files.before("has c_2:in/docs", func() error { time.Sleep(time.Hour); return nil })
		tr := b.take("docs")
		b.until(tr.ID, "in the trash", func(wire.Transfer) bool { return b.files.count("has c_2:in/docs") > 0 })
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if err := b.Remove(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Hour)
		if e := b.entry("docs"); e.Problem == nil || !strings.Contains(e.Problem.Message, "its transfer was taken off the list before anybody could look at it there") {
			t.Errorf("got %+v", e.Problem)
		}
		if e := b.entry("docs/old"); plainPath(e.Place) != ".filebridge-trash/op/docs/.filebridge-trash/op/old" {
			t.Errorf("got %+v", e)
		}
		if got := b.totals(wire.TrashFilter{}); got.Things != 1 || got.Left != 1 { // only the old file can go
			t.Errorf("got %+v", got)
		}
		if back := b.finish(b.restoreOne("docs/old").ID); back.Files.Done != 1 || b.outside(there)["docs/old"] != "old" {
			t.Errorf("got %+v, %v", back, b.outside(there))
		}
		b.clean(t)
	})
	for _, isChanged := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.put("docs/old", "old")
			v.put("docs/older", "older")
			b.finish(b.remove(at(there, "docs/old"), at(there, "docs/older")).ID)
			if isChanged {
				b.once("after move c_1:docs", func() {
					for path := range v.folders {
						if strings.HasSuffix(path, "/docs/sub") && isInTrash(path) {
							v.put(path+"/new", "new")
						}
					}
				})
			}
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, "docs", tr, 1, map[bool]int64{false: 1}[isChanged], map[bool]int64{true: 1}[isChanged])
			if want := []string{`"docs" went to the trash with 2 things in it that were there already. They were not copied.`}; !slices.Equal(tr.Warnings, want) {
				t.Errorf("the warnings are %q", tr.Warnings)
			}
			if got := b.outside(other); len(got) != 3 {
				t.Errorf("the target has %v", got)
			}
			e := b.entry("docs/old")
			if plainPath(e.Place) != ".filebridge-trash/op/docs/.filebridge-trash/op/old" || e.MovedTo != nil {
				t.Errorf("got %+v", e)
			}
			if back := b.finish(b.restoreOne("docs/old").ID); back.Files.Done != 1 || b.outside(there)["docs/old"] != "old" {
				t.Errorf("got %+v, %v", back, b.outside(there))
			}
			b.clean(t)
		})
	}
}

// If only the user says that the folder is the right one, the copy goes on, but the originals stay. On this computer the
// disk itself proves it.
func TestMarkerOfAMoveIsGone(t *testing.T) {
	for _, isLocal := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, _, target := newBetween(t)
			n := newTake("docs", "x")
			if isLocal {
				target = b.files.servers[here]
				target.mount = "/"
				target.put("in/", "")
				n.Target.Connection = here
			}
			b.once(fmt.Sprintf("commit %s:in/x", n.Target.Connection), func() { delete(target.files, target.marker()) })
			tr := b.until(b.request(n).ID, "waiting", isWaiting)
			if hasHint := strings.HasSuffix(tr.Reason.Message, "; the originals stay where they are then"); hasHint == isLocal {
				t.Errorf("the reason is %q", tr.Reason.Message)
			}
			if _, err := b.Pause(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Resume(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			tr = b.finish(tr.ID)
			if tr.Files != (wire.FileCounts{Total: 4, Done: 4}) {
				t.Errorf("got %+v", tr.Files)
			}
			if isLocal {
				wantOriginals(t, "here", tr, 2, 2, 0)
				return
			}
			wantOriginals(t, "at a server", tr, 2, 0, 2)
			for _, it := range b.items(tr.ID, wire.ItemFailed) {
				wantReason(t, "at a server", it, wire.CodeCannotMove, "the target folder has lost its marker, so nobody can prove that the copy of")
			}
			b.clean(t)
		})
	}
}

// The marker goes with the end of the transfer, so another try knows the target folder by the files that were copied. The
// names of the originals say nothing about it.
func TestOriginalsAreNoTraces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, target := newBetween(t)
		target.put("x", "of somebody else, and not in the target folder")
		b.files.failing("move c_1:docs", 3, &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")})
		tr := b.finish(b.take("docs", "x").ID)
		wantOriginals(t, "first", tr, 2, 1, 1)
		b.files.set(func() { target.rename("in", "elsewhere"); target.put("in/", "") })
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		tr = b.until(tr.ID, "waiting", isWaiting)
		if tr.Files.Failed != 0 || !strings.HasPrefix(tr.Reason.Message, "nothing that was copied before is in the target folder any more") {
			t.Errorf("got %+v, %+v", tr.Files, tr.Reason)
		}
		b.files.set(func() { target.drop("in"); target.rename("elsewhere", "in") })
		wantOriginals(t, "back", b.finish(tr.ID), 2, 2, 0)
		b.clean(t)
	})
}

// What the client has seen in the target folder is gone. A copy asks the user, and such a move does not.
func TestTargetOfAMoveIsAnotherOne(t *testing.T) {
	for _, connection := range []string{other, here} {
		synctest.Test(t, func(t *testing.T) {
			b, _, _ := newBetween(t)
			v := b.files.servers[connection]
			v.put("in/", "")
			if connection == here {
				v.mount = "/"
			}
			n := newTake("x")
			n.Target.Connection, n.TargetHas = connection, "photos"
			tr := b.until(b.request(n).ID, "waiting", isWaiting)
			const text = `"photos" is not in the target folder any more, so another disk or none may be mounted; if the folder is the right one, cancel the move and ask for it again`
			for range 2 {
				if tr.Reason.Message != text || tr.Reason.Code != wire.CodePathNotFound {
					t.Errorf("%s: it waits for %+v", connection, tr.Reason)
				}
				if _, err := b.Pause(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := b.Resume(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Hour)
				tr = b.until(tr.ID, "waiting", isWaiting)
			}
			if len(b.outside(connection)) != 0 {
				t.Errorf("%s: something was copied", connection)
			}
			b.files.set(func() { v.put("in/photos/", "") })
			wantOriginals(t, connection, b.finish(tr.ID), 1, 1, 0)
			b.clean(t)
		})
	}
}

// The disk of the target is written down with the request, also if the transfer begins much later.
func TestDiskOfAMoveIsNoted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, source, _ := newBetween(t)
		v := b.files.servers[here]
		v.mount, v.below = "/usb", newFake(here).servers[here]
		v.below.mount = "/"
		v.put("usb/in/", "")
		v.below.put("usb/in/", "")
		source.down = errUnreachable
		n := newTake("x")
		n.Target = new(at(here, "usb/in"))
		tr := b.request(n)
		b.files.set(func() { v.swapDisk(); source.down = nil })
		b.until(tr.ID, "waiting for the disk", func(tr wire.Transfer) bool { return isWaiting(tr) && strings.Contains(tr.Reason.Message, "/usb") })
		b.files.set(v.swapDisk)
		wantOriginals(t, "back", b.finish(tr.ID), 1, 1, 0)
	})
}

// An original that was changed since it was copied stays, and another try does not help.
func TestChangedOriginal(t *testing.T) {
	later := time.Unix(90000, 0)
	for name, test := range map[string]struct {
		path string
		do   func(v *server)
		code wire.Code
		text string
	}{
		"a new file":   {"docs", func(v *server) { v.put("docs/sub/bb", "new") }, wire.CodeChanged, `"docs/sub/bb" is new, or was changed, since "docs" was copied, so "docs" stays where it is. Copy it again with the rule that replaces older files (--update)`},
		"another time": {"docs", func(v *server) { v.files["docs/a"].mtime = later }, wire.CodeChanged, `"docs/a" is new, or was changed`},
		"another size": {"docs", func(v *server) { v.files["docs/sub/c"].text = "short" }, wire.CodeChanged, `"docs/sub/c" is new, or was changed`},
		"another kind": {"docs", func(v *server) { v.drop("docs/sub"); v.put("docs/sub", "x") }, wire.CodeChanged, `"docs/sub" is new, or was changed`},
		"a new link":   {"docs", func(v *server) { v.others["docs/l"] = "link" }, wire.CodeChanged, `"docs/l" is new, or was changed`},
		"a new link that leads nowhere": {"docs", func(v *server) {
			v.lists, v.relative = "dead", map[string]string{"docs/l": "nowhere"}
			v.put("docs/l", "l")
		}, wire.CodeChanged, `"docs/l" is new, or was changed`},
		"a file is gone":   {"docs", func(v *server) { delete(v.files, "docs/sub/b") }, wire.CodeChanged, `"docs/sub/b" is not there any more since "docs" was copied, so "docs" stays where it is. The target still has it`},
		"a folder is gone": {"docs", func(v *server) { v.drop("docs/empty") }, wire.CodeChanged, `"docs/empty" is not there any more since "docs" was copied, so "docs" stays where it is. The target still has it`},
		"it is gone":       {"docs", func(v *server) { v.drop("docs") }, wire.CodePathNotFound, `"docs" is not at its place any more, so nothing was taken away. Its copy is at "in/docs"`},
		"a chosen file":    {"x", func(v *server) { v.files["x"].mtime = later }, wire.CodeChanged, `"x" was changed since it was copied, so it stays where it is. Copy it again`},
		"not complete": {"docs", func(v *server) { v.hidden["docs/sub"] = "something is missing" }, wire.CodeRemoteError,
			`the folder "docs/sub" could not be read completely: something is missing`},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.once("trash c_1:", func() {}) // the first one is only a trial
			trials := 0
			b.files.before("trash c_1:", func() error {
				b.files.set(func() {
					if trials++; trials == 2 {
						test.do(v)
					}
				})
				return nil
			})
			tr := b.finish(b.take(test.path).ID)
			for range 2 {
				wantOriginals(t, name, tr, 1, 0, 1)
				it := b.failedOriginal(tr.ID)
				wantReason(t, name, it, test.code, test.text)
				if it.Trashed != nil || b.files.count("move") != 0 || len(b.trash("")) != 0 {
					t.Errorf("%s: it was moved", name)
				}
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				tr = b.finish(tr.ID)
			}
			if tr.Files.Failed != 0 {
				t.Errorf("%s: got %+v", name, tr.Files)
			}
			b.clean(t)
		})
	}
}

// If the copy has another name, an update would go into a folder of somebody else.
func TestWayOutForACopyWithAnotherName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		target.put("in/docs/x", "of somebody else")
		b.once("list c_2:in/docs (2)", func() { v.put("docs/new", "new") })
		tr := b.finish(b.take("docs").ID)
		wantReason(t, "docs (2)", b.failedOriginal(tr.ID), wire.CodeChanged, `Copy it once more, look at the new copy, and then delete the original`)
	})
}

// A move within one connection that the server cannot do names the way out. A delete does not.
func TestWayOutWithinOneConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, cannot := range []error{ErrCannotMove, wire.Errorf(wire.CodeCannotMove, "it is on another disk: %w", ErrCannotMove)} {
			b := newBench(t)
			b.kinds()
			b.files.failing("move", 2, cannot)
			tr := b.finish(b.move(at(there, "t"), at(there, "d")).ID)
			if it := one(t, b.items(tr.ID, "")); !strings.HasSuffix(it.Error.Message, "; you can copy it there, and then delete the original") {
				t.Errorf("got %q", it.Error.Message)
			}
			tr = b.finish(b.remove(at(there, "d")).ID)
			if it := one(t, b.items(tr.ID, "")); it.Error.Code != wire.CodeCannotMove || strings.Contains(it.Error.Message, "copy it") {
				t.Errorf("got %+v", it.Error)
			}
		}
	})
}

// The numbers, step by step.
func TestNumbersOfAMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("docs/big", "a large file")
		var seen []string
		b.files.before("", func() error {
			var tr wire.Transfer
			all, err := b.List(context.Background())
			if err != nil || len(all) == 0 {
				return nil
			}
			tr = all[0]
			line := fmt.Sprintf("%d of %d files, %d of %d originals", tr.Files.Done, tr.Files.Total, tr.Originals.Done, tr.Originals.Total)
			b.files.set(func() { seen = append(seen, line) })
			if tr.Originals.Done > 0 && tr.Files.Done != tr.Files.Total {
				t.Errorf("an original has gone too early: %s", line)
			}
			return nil
		})
		b.finish(b.take("docs", "x").ID)
		b.files.set(func() { b.files.hook = nil })
		seen = slices.Compact(seen)
		for _, line := range []string{"0 of 5 files, 0 of 2 originals", "5 of 5 files, 0 of 2 originals"} {
			if !slices.Contains(seen, line) {
				t.Errorf("%q was never so: %q", line, seen)
			}
		}
	})
}

// An empty id is no filter, and the id of a transfer that is off the list still is one.
func TestTrashOfOneTransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("y", "y")
		first := b.finish(b.take("docs", "x").ID)
		b.finish(b.remove(at(there, "y")).ID)
		if err := b.Remove(t.Context(), first.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Trash(t.Context(), wire.TrashFilter{Transfer: new("")}, ""); wantCode(t, err, wire.CodeBadRequest).Details.Field != "transfer" {
			t.Errorf("got %v", err)
		}
		if _, err := b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: wire.TrashFilter{Transfer: new("")}, Seen: "0-0-0"}}); wantCode(t, err, wire.CodeBadRequest).Details.Field != "transfer" {
			t.Errorf("got %v", err)
		}
		which := wire.TrashFilter{Transfer: &first.ID}
		page, err := b.Trash(t.Context(), which, "")
		if err != nil || len(page.Entries) != 2 || page.Totals.Things != 2 {
			t.Fatalf("got %+v, %v", page, err)
		}
		tr, err := b.EraseTrash(t.Context(), b.all(which))
		if err != nil {
			t.Fatal(err)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 2 {
			t.Errorf("got %+v", tr)
		}
		if left := b.trash(""); len(left) != 1 || left[0].Path != "y" {
			t.Errorf("left: %+v", left)
		}
	})
}

// atTrash returns the place at which the server has something of an operation, for changes in it.
func (v *server) atTrash(path string) string {
	for _, paths := range []func(func(string) bool){keys(v.folders), keys(v.files)} {
		for at := range paths {
			if isInTrash(at) && strings.HasSuffix(at, "/"+path) {
				return at
			}
		}
	}
	panic("nothing is in the trash at " + path)
}

// drop takes a folder away with everything in it.
func (v *server) drop(path string) {
	for _, at := range v.inside(path) {
		delete(v.files, at)
		delete(v.folders, at)
		delete(v.others, at)
	}
}

// The server loses a part of a copy after it has got its name. What has the name is not the original, so that one stays where it is,
// with everything that was chosen together with it. If the move leaves out what has a name that is taken, another try would take the
// damaged file for one that is there already, and so it does nothing.
func TestOriginalOfADamagedCopyStays(t *testing.T) {
	for _, rule := range []string{wire.KeepBoth, wire.Skip} {
		for _, isRestarted := range []bool{false, true} {
			t.Run(fmt.Sprint(rule, ", restart: ", isRestarted), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b, source, target := newBetween(t)
					call := "after commit " + other + ":in/docs/a"
					b.files.failing(call, 1, errUnreachable)
					b.once(call, func() { target.files["in/docs/a"].text = "damaged" })
					n := newTake("docs", "x")
					n.OnConflict = rule
					before, tr := b.outside(there), b.request(n)
					b.until(tr.ID, "x has gone", func(tr wire.Transfer) bool { return tr.Originals.Done == 1 })
					if isRestarted {
						b.crash()
					}
					tr = b.finish(tr.ID)
					if tr.Files != (wire.FileCounts{Total: 4, Done: 3, Failed: 1}) {
						t.Errorf("got %+v", tr.Files)
					}
					wantReason(t, "the original", b.failedOriginal(tr.ID), wire.CodeNotCopied, `so all of "docs" stays where it is`)
					copies := slices.DeleteFunc(b.items(tr.ID, wire.ItemFailed), func(it wire.TransferItem) bool { return it.Target == nil })
					wantReason(t, "the copy", one(t, copies), wire.CodeChanged, `"in/docs/a" is not the copy`)
					delete(before, "x")
					if got := b.outside(there); !maps.Equal(got, before) || b.outside(other)["in/docs/a"] != "damaged" {
						t.Errorf("%v is there, want %v", got, before)
					}

					if rule == wire.Skip {
						_, err := b.Retry(t.Context(), tr.ID)
						if wantCode(t, err, wire.CodeChanged); b.get(tr.ID).Files != tr.Files || !maps.Equal(b.outside(there), before) {
							t.Errorf("another try has made %+v", b.get(tr.ID).Files)
						}
						return
					}
					tr = b.again(tr.ID)
					wantOriginals(t, "after another try", tr, 2, 2, 0)
					if got := b.outside(other); got["in/docs/a"] != "damaged" || got["in/docs/a (2)"] != "content of docs/a" || len(b.outside(there)) != 0 {
						t.Errorf("after another try: %v, and %v", got, b.outside(there))
					}
					if source.files[b.entry("docs").Place+"/a"] == nil {
						t.Error("the original is not in the trash")
					}
				})
			})
		}
	}
}

// Somebody deletes many files of one folder while the copies are made. Many servers read the whole folder for each name that is
// asked for, so only a few of them are.
func TestManyFilesAreGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		for i := range 60 {
			v.put(fmt.Sprintf("docs/many/%02d", i), "x")
		}
		b.once("trash c_1:", func() {}) // the first one is only a trial
		trials := 0
		b.files.before("trash c_1:", func() error {
			b.files.set(func() {
				if trials++; trials == 2 {
					for i := range 60 {
						delete(v.files, fmt.Sprintf("docs/many/%02d", i))
					}
				}
			})
			return nil
		})
		tr := b.finish(b.take("docs").ID)
		wantOriginals(t, "docs", tr, 1, 0, 1)
		wantReason(t, "docs", b.failedOriginal(tr.ID), wire.CodeChanged, `"docs/many/00" is not there any more since "docs" was copied`)
		if n := b.files.count("look c_1:docs/many/"); n > 2*(mostLooks+1) {
			t.Errorf("%d names were looked for", n)
		}
		b.clean(t)
	})
}
