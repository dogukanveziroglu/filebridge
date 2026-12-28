//go:build unix

package acceptance

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about emptying the trash, about the transfers that an erase must not disturb, and about
// the commands.

// Only the chosen connection is emptied, and without one all of them.
func TestEmptyTheTrashOfOneConnection(t *testing.T) {
	t.Parallel()
	e := start(t)
	here, there := onThisComputer(e, t.TempDir()), overSFTP(e, t.TempDir(), "")
	before := map[*place]tree{}
	fill := func(p *place) []wire.TrashEntry {
		t.Helper()
		put(t, p.root, map[string]string{"docs/a.txt": "123", "docs/b.txt": "4567", "docs/sub/c.txt": "c", "stays.txt": "stays"})
		before[p] = inventory(t, p.root).without(t, "docs/a.txt", "docs/b.txt", "docs/sub")
		p.deletedNow("docs/a.txt", "docs/b.txt", "docs/sub")
		got := p.totals()
		if want := (wire.TrashTotals{Things: 3, Bytes: 7, Unsized: 1, Seen: got.Seen}); got != want || got.Seen == "" {
			t.Errorf("the engine counts %+v, want %+v", got, want)
		}
		return p.inTrash("docs/a.txt", "docs/b.txt", "docs/sub")
	}
	inHere, inThere := fill(here), fill(there)
	now := inventory(t, there.root)
	here.gone(here.empty(), inHere...)
	here.awaitGone("docs/.filebridge-trash")
	here.want(before[here])
	here.wantTrash(nil)
	there.want(now)
	if n := there.totals().Things; n != 3 {
		t.Errorf("of the other connection, %d things are left", n)
	}

	inHere = fill(here)
	here.onlyOurs() // the request is sent through the other place, and takes these too
	all := e.counted(url.Values{})
	if all.Things != 6 || all.Bytes != 14 || all.Unsized != 2 {
		t.Errorf("of both connections, the engine counts %+v", all)
	}
	both, err := there.askErase(wire.EraseTrash{All: &wire.AllTrash{Seen: all.Seen}})
	if err != nil {
		t.Fatal(err)
	}
	e.gone(both.ID, append(inHere, inThere...)...)
	for _, p := range []*place{here, there} {
		p.awaitGone("docs/.filebridge-trash")
		p.want(before[p])
		p.wantTrash(nil)
	}
}

// More things than fit into one page or into one event.
func TestEmptyATrashWithManyThings(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	things := map[string]string{"docs/stays.txt": "stays"}
	var paths []string
	for i := range 1200 {
		paths = append(paths, fmt.Sprintf("docs/%04d.txt", i))
		things[paths[i]] = "x"
	}
	put(t, p.root, things)
	before := inventory(t, p.root)
	p.deletedNow(paths...)
	var first, second wire.Trash
	query := url.Values{"connection": {p.connection}}
	if err := p.do(http.MethodGet, "/v1/trash?"+query.Encode(), nil, &first); err != nil || first.Next == nil || first.Totals == nil {
		t.Fatalf("the first page: %+v, %v", first.Totals, err)
	}
	query.Set("cursor", *first.Next)
	if err := p.do(http.MethodGet, "/v1/trash?"+query.Encode(), nil, &second); err != nil || second.Totals != nil {
		t.Errorf("the second page: %+v, %v", second.Totals, err)
	}
	if n := *first.Totals; n.Things != int64(len(paths)) || n.Bytes != int64(len(paths)) || n.Unsized != 0 {
		t.Errorf("the engine counts %+v", n)
	}
	entries := p.trash()
	p.gone(p.empty(), entries...)
	p.awaitGone("docs/.filebridge-trash")
	p.want(before.without(t, paths...))
	p.wantTrash(nil)
}

// Between the question and the answer of the user, more can get into the trash. He has not seen that, so
// it stays, or the engine asks again.
func TestWhatNobodyHasCountedStays(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"a/x.txt": "x", "b/x.txt": "x", "c/x.txt": "x", "d/x.txt": "x"})
		p.deletedNow("a/x.txt")
		p.deletedNow("b/x.txt")
		seen := p.totals()
		_, trash := p.deletedNow("c/x.txt")
		p.askAgainOrLeave(seen, trash+"/x.txt")

		// What has gone from the list meanwhile is no reason to ask again.
		p.finished(p.empty())
		put(t, p.root, map[string]string{"a/x.txt": "x", "b/x.txt": "x"})
		p.deletedNow("a/x.txt")
		p.deletedNow("b/x.txt")
		seen = p.totals()
		p.putBack(p.inTrash("a/x.txt")...)
		rest := p.inTrash("b/x.txt")
		tr, err := p.askErase(p.all(seen))
		if err != nil {
			t.Fatal(err)
		}
		p.gone(tr.ID, rest...)
		for _, name := range []string{"a/x.txt", "d/x.txt"} {
			if text := readFile(t, p.disk(name)); text != "x" {
				t.Errorf("%s has %q", name, text)
			}
		}
	})
}

// askAgainOrLeave sends a request for everything with an old count. Something precious has come since then.
func (p *place) askAgainOrLeave(seen wire.TrashTotals, precious string) {
	p.t.Helper()
	before := inventory(p.t, p.root)
	if t, err := p.askErase(p.all(seen)); err != nil {
		wantCode(p.t, err, wire.CodeChanged)
		p.want(before)
	} else {
		p.finished(t.ID)
	}
	if _, err := plain.Lstat(p.disk(precious)); err != nil {
		p.t.Errorf("something is gone that nobody has seen counted: %v", err)
	}
	if !slices.ContainsFunc(p.trash(), func(entry wire.TrashEntry) bool { return entry.Place == precious }) {
		p.t.Errorf("%q is not in the list any more", precious)
	}
}

// A thing can arrive in the trash long after the user has deleted it, and others that were deleted later
// have been counted already. It is not even enough to compare the numbers, because one of those can be back.
func TestWhatArrivesLateStays(t *testing.T) {
	t.Parallel()
	for _, oneIsBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("one of the others is back %t", oneIsBack), func(t *testing.T) {
			t.Parallel()
			p := overSFTP(start(t), t.TempDir(), "")
			put(t, p.root, map[string]string{"late/precious.txt": "the only one", "a/x.txt": "x", "b/x.txt": "x"})
			arrives := make(chan struct{})
			p.server.watch(func(r request, do func()) bool {
				if r.isRename() && r.path == "late/precious.txt" {
					select {
					case <-arrives:
					case <-t.Context().Done():
					}
				}
				return true
			})
			late := p.remove(p.sources("late/precious.txt")...)
			p.deletedNow("a/x.txt")
			p.deletedNow("b/x.txt")
			seen := p.totals()
			if seen.Things != 2 {
				t.Errorf("two things are in the trash, and the engine counts %+v", seen)
			}
			close(arrives)
			p.whole(late, 1)
			if oneIsBack {
				p.putBack(p.inTrash("a/x.txt")...)
			}
			p.askAgainOrLeave(seen, p.trashOf("late", late)+"/precious.txt")
		})
	}
}

// Another transfer works with some things. They stay, and it goes on.
func TestEmptyingLeavesWhatIsInUse(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{"a/x.txt": "back", "b/x.txt": "x", "b/sub/y.txt": "y"})
	p.deletedNow("a/x.txt")
	p.deletedNow("b/x.txt", "b/sub")
	entries := p.inTrash("b/x.txt", "b/sub")
	p.server.setAway(true)
	back, err := p.restoreEntries(p.inTrash("a/x.txt")[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	p.await(back.ID, "waiting", isWaiting)
	if n := p.totals(); n.Things != 2 || n.Left != 1 {
		t.Errorf("one of three things is on its way back, and the engine counts %+v", n)
	}
	id := p.empty()
	for _, entry := range p.trash() {
		if entry.Restoring != (entry.Path == "a/x.txt") || entry.Erasing != (entry.Path != "a/x.txt") {
			t.Errorf("the list says %+v", entry)
		}
	}
	// Everything is on its way now, so there is nothing to do, but the trash is not empty.
	seen := p.totals()
	if seen.Things != 0 || seen.Left != 3 {
		t.Errorf("all three things are on their way, and the engine counts %+v", seen)
	}
	_, err = p.askErase(p.all(seen))
	wantCode(t, err, wire.CodeInUse)
	p.server.setAway(false)
	p.gone(id, entries...)
	p.whole(back.ID, 1)
	if text := readFile(t, p.disk("a/x.txt")); text != "back" {
		t.Errorf("what is back has %q", text)
	}
	p.wantTrash(nil)
	p.awaitGone("b/.filebridge-trash")
}

// Things that are younger than the user has said stay.
func TestEmptyingLeavesWhatIsYounger(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"old/x.txt": "x", "young/x.txt": "x"})
		_, old := p.deletedNow("old/x.txt")
		first := p.inTrash("old/x.txt")[0]
		for time.Now().Unix() <= first.DeletedAt.Unix()+1 {
			time.Sleep(20 * time.Millisecond)
		}
		_, young := p.deletedNow("young/x.txt")
		second := p.inTrash("young/x.txt")[0]
		if !first.DeletedAt.Before(second.DeletedAt) {
			t.Fatalf("the times are %v and %v", first.DeletedAt, second.DeletedAt)
		}
		now := inventory(t, p.root)
		filter := func(before time.Time) wire.EraseTrash {
			t.Helper()
			n := p.counted(url.Values{"connection": {p.connection}, "before": {before.Format(time.RFC3339Nano)}})
			request := p.all(n)
			request.All.Before = &before
			return request
		}
		// Nothing is that old.
		_, err := p.askErase(filter(first.DeletedAt))
		wantCode(t, err, wire.CodeBadRequest)
		p.want(now)
		tr, err := p.askErase(filter(second.DeletedAt))
		if err != nil {
			t.Fatal(err)
		}
		p.gone(tr.ID, first)
		p.awaitGone(path.Dir(old))
		p.want(now.without(t, path.Dir(old)))
		p.wantTrash(map[string]string{"young/x.txt": young + "/x.txt"})
	})
}

// A request that is wrong, or that names something unknown, deletes nothing at all.
func TestErasesThatAreRefused(t *testing.T) {
	t.Parallel()
	e := start(t)
	p, other := onThisComputer(e, t.TempDir()), onThisComputer(e, t.TempDir())
	put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/b.txt": "b"})
	p.deletedNow("docs/a.txt", "docs/b.txt")
	entries, now := p.inTrash("docs/a.txt", "docs/b.txt"), inventory(t, p.root)
	seen := p.totals().Seen
	filter := func(connection string) wire.TrashFilter { return wire.TrashFilter{Connection: &connection} }
	for what, test := range map[string]struct {
		request wire.EraseTrash
		code    wire.Code
	}{
		"nothing":                       {wire.EraseTrash{}, wire.CodeBadRequest},
		"no ids":                        {wire.EraseTrash{IDs: []string{}}, wire.CodeBadRequest},
		"both":                          {wire.EraseTrash{IDs: idsOf(entries), All: &wire.AllTrash{Seen: seen}}, wire.CodeBadRequest},
		"an unknown id":                 {wire.EraseTrash{IDs: []string{entries[0].ID, "unknown"}}, wire.CodeNotFound},
		"all, but nobody has counted":   {wire.EraseTrash{All: &wire.AllTrash{}}, wire.CodeBadRequest},
		"all of one, the same":          {wire.EraseTrash{All: &wire.AllTrash{TrashFilter: filter(p.connection)}}, wire.CodeBadRequest},
		"a variable that was not set":   {wire.EraseTrash{All: &wire.AllTrash{TrashFilter: filter(""), Seen: seen}}, wire.CodeBadRequest},
		"an unknown connection":         {wire.EraseTrash{All: &wire.AllTrash{TrashFilter: filter("unknown"), Seen: seen}}, wire.CodeNotFound},
		"a connection without anything": {wire.EraseTrash{All: &wire.AllTrash{TrashFilter: filter(other.connection), Seen: seen}}, wire.CodeBadRequest},
	} {
		_, err := p.askErase(test.request)
		// Whoever has counted something else has to count again; that comes first or not.
		if code := wire.CodeOf(err); code != test.code && (what != "a connection without anything" || code != wire.CodeChanged) {
			t.Errorf("%s: %v, want %s", what, err, test.code)
		}
		p.want(now)
	}
	// Only the route for that makes such a transfer, and only for what is in the list.
	for _, at := range []string{"docs", entries[0].Place} {
		_, err := p.ask(wire.NewTransfer{Operation: wire.OperationErase, Sources: p.sources(at)})
		wantCode(t, err, wire.CodeBadRequest)
	}
	var all []wire.Transfer
	if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || len(all) != 1 {
		t.Errorf("the list has %d transfers, %v", len(all), err)
	}
	for _, query := range []string{"connection=unknown", "before=yesterday", "before="} {
		if err := p.do(http.MethodGet, "/v1/trash?"+query, nil, nil); err == nil {
			t.Errorf("the trash with %q has no error", query)
		}
	}
	p.want(now)
	p.wantTrash(map[string]string{"docs/a.txt": entries[0].Place, "docs/b.txt": entries[1].Place})
}

// While a server is away, an erase and another transfer meet, in both orders. A copy leaves out every
// trash, so the two are in the way of each other only if the copy has chosen something in it.
func TestErasesInTheWayOfOthers(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{
		"docs/a.txt": "a", "docs/sub/b.txt": "b", "docs/c.txt": "c", "docs/d.txt": "d", "other/z.txt": "z", "target/": "",
	})
	deleted := p.remove(p.sources("docs/a.txt", "docs/sub")...)
	p.whole(deleted, 2)
	trash := p.trashOf("docs", deleted)
	entries, now := p.inTrash("docs/a.txt", "docs/sub"), inventory(t, p.root)
	p.server.setAway(true)
	erase := func() (wire.Transfer, error) { return p.askErase(wire.EraseTrash{IDs: idsOf(entries[:1])}) }
	transfer := func(n wire.NewTransfer) func() (wire.Transfer, error) {
		return func() (wire.Transfer, error) { return p.ask(n) }
	}
	copies := func(from, to string) func() (wire.Transfer, error) {
		return transfer(wire.NewTransfer{Sources: p.sources(from), Target: p.to(to)})
	}
	move := func(from, to string) func() (wire.Transfer, error) {
		return transfer(wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources(from), Target: p.to(to)})
	}
	for _, test := range []struct {
		name     string
		other    func() (wire.Transfer, error)
		together bool
	}{
		{"the same erase", erase, false},
		{"a restore of it", func() (wire.Transfer, error) { return p.restoreEntries(entries[0].ID) }, false},
		{"a restore of it with others", func() (wire.Transfer, error) { return p.restoreEntries(idsOf(entries)...) }, false},
		{"a copy of it", copies(entries[0].Place, "target"), false},
		{"a copy of the trash", copies(path.Dir(trash), "target"), false},
		{"a move of it", move(entries[0].Place, "target"), false},
		{"a move of the folder of the operation", move(trash, "target"), false},
		{"a move of the folder", move("docs", "target"), false},
		{"a new name for the folder", transfer(p.renaming(p.sources("docs")[0], "papers")), false},
		{"a delete of the folder", transfer(wire.NewTransfer{Operation: wire.OperationDelete, Sources: p.sources("docs")}), false},
		{"a copy into the folder", copies("other/z.txt", "docs"), true},
		{"a copy of the folder", copies("docs", "target"), true},
		{"a move of something beside the trash", move("docs/c.txt", "target"), true},
		{"a delete of something beside the trash", transfer(wire.NewTransfer{Operation: wire.OperationDelete, Sources: p.sources("docs/d.txt")}), true},
	} {
		for order, both := range [][2]func() (wire.Transfer, error){{erase, test.other}, {test.other, erase}} {
			first, err := both[0]()
			if err != nil {
				t.Errorf("%s, order %d: the first one is refused: %v", test.name, order, err)
				continue
			}
			second, err := both[1]()
			switch {
			case test.together && err != nil:
				t.Errorf("%s, order %d: %v", test.name, order, err)
			case !test.together && err == nil:
				t.Errorf("%s, order %d: both are accepted", test.name, order)
			case !test.together:
				if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
					t.Errorf("%s, order %d: the answer names %+v, not %s", test.name, order, e.Details, first.ID)
				}
			}
			for _, tr := range []wire.Transfer{first, second} {
				if tr.ID != "" {
					p.transfer(http.MethodPost, tr.ID, "/cancel")
					p.await(tr.ID, "cancelled", func(tr wire.Transfer) bool { return tr.State == wire.TransferCancelled })
				}
			}
		}
	}

	// What is on its way cannot be taken off the list, and what is inside of a thing is on its way with it.
	first, err := erase()
	if err != nil {
		t.Fatal(err)
	}
	inUse := func(what string, err error) {
		t.Helper()
		if e := wantCode(t, err, wire.CodeInUse); e.Details != nil && e.Details.Transfer != "" && e.Details.Transfer != first.ID {
			t.Errorf("%s: the answer names %+v, not %s", what, e.Details, first.ID)
		}
	}
	inUse("forget", p.do(http.MethodPost, "/v1/trash/forget", wire.ForgetTrash{IDs: idsOf(entries[:1])}, nil))
	inUse("the connection", p.do(http.MethodDelete, "/v1/connections/"+p.connection, nil, nil))
	p.want(now)
	p.transfer(http.MethodPost, first.ID, "/cancel")
	p.server.setAway(false)
	p.await(first.ID, "cancelled", func(tr wire.Transfer) bool { return tr.State == wire.TransferCancelled })
	// None of all that has done anything.
	p.want(now)
	for _, entry := range p.inTrash("docs/a.txt", "docs/sub") {
		if entry.Erasing || entry.Restoring || entry.Incomplete || entry.Unclear {
			t.Errorf("the list says %+v", entry)
		}
	}
	p.whole(p.restore(deleted), 2)
}

// Something inside of a thing is on its way back, or something in the same folder is on its way into it.
func TestEraseWaitsForWhatIsInside(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/b.txt": "b", "more/c.txt": "c", "more/d.txt": "d"})
	p.deletedNow("docs/a.txt")
	p.deletedNow("docs")
	p.server.setAway(true)
	back, err := p.restoreEntries(p.inTrash("docs/a.txt")[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.askErase(wire.EraseTrash{IDs: idsOf(p.inTrash("docs"))})
	if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != back.ID {
		t.Errorf("the answer names %+v, not %s", e.Details, back.ID)
	}
	if n := p.totals(); n.Things != 0 || n.Left != 2 {
		t.Errorf("the engine counts %+v", n)
	}
	p.server.setAway(false)
	p.whole(back.ID, 1)

	arrives := make(chan struct{})
	p.server.watch(func(r request, do func()) bool {
		if r.isRename() && r.path == "more/d.txt" {
			select {
			case <-arrives:
			case <-t.Context().Done():
			}
		}
		return true
	})
	deleted := p.remove(p.sources("more/c.txt", "more/d.txt")...)
	p.await(deleted, "half-way", func(tr wire.Transfer) bool { return tr.Files.Done == 1 })
	_, err = p.askErase(wire.EraseTrash{IDs: idsOf(p.inTrash("more/c.txt"))})
	if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != deleted {
		t.Errorf("the answer names %+v, not %s", e.Details, deleted)
	}
	close(arrives)
	p.whole(deleted, 2)
	c := p.inTrash("more/c.txt")
	p.gone(p.erase(c...), c...)
	if text := readFile(t, p.disk(p.trashOf("more", deleted)+"/d.txt")); text != "d" {
		t.Errorf("the other one has %q", text)
	}
}

// A copy arrives in the folder, and another one is made of it, while the trash there is emptied.
func TestCopyWhileTheTrashIsEmptied(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		files := map[string]string{"docs/stays.txt": "stays", "target/": ""}
		for i := range 2000 {
			files[fmt.Sprintf("docs/large/%02d/%04d.txt", i/50, i)] = "x"
		}
		for i := range 100 {
			files[fmt.Sprintf("new/%02d.txt", i)] = fmt.Sprint("new ", i)
		}
		put(t, p.root, files)
		p.deletedNow("docs/large")
		entries := p.inTrash("docs/large")
		copied := make(chan struct{})
		if p.server != nil {
			// The server deletes nothing before the copies are done.
			p.server.watch(func(r request, do func()) bool {
				if r.method == "Remove" && strings.Contains(r.path, ".filebridge-trash/") {
					select {
					case <-copied:
					case <-t.Context().Done():
					}
				}
				return true
			})
		}
		erase := p.erase(entries...)
		if p.server != nil {
			p.await(erase, "deleting", func(wire.Transfer) bool { return len(p.items(erase, wire.ItemErasing)) == 1 })
		}
		for _, way := range [][2]string{{"new", "docs"}, {"docs", "target"}} {
			tr := p.finished(p.copy("", p.at(way[1]), p.at(way[0])))
			if tr.Files.Done != tr.Files.Total || tr.Files.Done < 100 || len(tr.Warnings) != 0 {
				t.Errorf("the copy of %q: %s", way[0], summary(tr))
			}
		}
		close(copied)
		p.gone(erase, entries...)
		p.awaitGone("docs/.filebridge-trash")
		for i := range 100 {
			for _, folder := range []string{"docs", "target/docs"} {
				if text := readFile(t, p.disk(fmt.Sprintf("%s/new/%02d.txt", folder, i))); text != fmt.Sprint("new ", i) {
					t.Errorf("in %s, the copy of %d has %q", folder, i, text)
				}
			}
		}
		for name := range inventory(t, p.disk("target")) {
			if strings.Contains(name, "trash") || strings.Contains(name, "large") {
				t.Errorf("%q was copied from the trash", name)
			}
		}
	})
}

// While the last thing of a trash goes and its empty folders are removed, the next one arrives there. No
// request may meet a folder that has just gone.
func TestDeleteWhileTheTrashIsEmptied(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/stays.txt": "stays"})
		before := inventory(t, p.root)
		before.anyTime("docs")
		var last []wire.TrashEntry
		for i := range 40 {
			file, folder := fmt.Sprintf("docs/%d.txt", i), fmt.Sprintf("docs/folder %d", i)
			put(t, p.root, map[string]string{file: "a", folder + "/b.txt": "b"})
			erase := ""
			if last != nil {
				erase = p.erase(last...)
			}
			deleted := p.remove(p.sources(file, folder)...)
			if last != nil {
				p.gone(erase, last...)
			}
			p.whole(deleted, 2)
			trash := p.trashOf("docs", deleted)
			last = p.inTrash(file, folder)
			if text := readFile(t, p.disk(trash+fmt.Sprintf("/folder %d/b.txt", i))); text != "b" || len(p.trash()) != 2 {
				t.Fatalf("round %d: the thing in the trash has %q, and the list is %+v", i, text, p.trash())
			}
		}
		p.gone(p.empty(), last...)
		p.awaitGone("docs/.filebridge-trash")
		p.want(before)
	})
}

// The commands ask before they delete, and a script has to say that it means it.
func TestCommandsDeleteForGood(t *testing.T) {
	t.Parallel()
	e := start(t)
	p, other := onThisComputer(e, t.TempDir()), onThisComputer(e, t.TempDir())
	put(t, p.root, map[string]string{"a.txt": "a", "b/x.txt": "x", "c.txt": "c", "d.txt": "d", "stays.txt": "stays"})
	put(t, other.root, map[string]string{"z.txt": "z"})
	before := inventory(t, p.root)
	_, trash := p.deletedNow("a.txt", "b", "c.txt", "d.txt")
	_, inOther := other.deletedNow("z.txt")
	entries := p.inTrash("a.txt", "b", "c.txt", "d.txt")
	now, elsewhere := inventory(t, p.root), inventory(t, other.root)
	run := func(wantCode int, args ...string) string {
		t.Helper()
		p.onlyOurs()
		other.onlyOurs()
		// Whoever writes to a program is not a person at a terminal.
		out, errOut, code := e.run("delete\n", append([]string{"trash"}, args...)...)
		if code != wantCode {
			t.Errorf("trash %q: code %d, want %d\n%s%s", args, code, wantCode, out, errOut)
		}
		p.want(now)
		other.want(elsewhere)
		return out + errOut
	}

	for _, args := range [][]string{
		{"empty"}, {"empty", p.connection}, {"delete", entries[0].ID}, {"--json", "empty", p.connection}, // nobody has said yes
		{"empty", "", "--yes"}, {"", "--json"}, {"delete", "--yes"}, {"forget"},
		{"empty", "--older-than", "0", "--yes"}, {"empty", "--older-than", "30", "--yes"}, {"empty", "--older-than", "soon", "--yes"},
		{"empty", p.connection, other.connection, "--yes"},
	} {
		run(2, args...)
	}
	for _, args := range [][]string{
		{"unknown"}, {"emtpy"}, {"empty", "unknown", "--yes"}, {"delete", "unknown", "--yes"}, {"delete", entries[0].ID, "unknown", "--yes"},
		{"forget", entries[0].ID},
	} {
		run(1, args...)
	}
	run(0, "empty", "--older-than", "30d", "--yes")
	run(0, "empty", "local", "--yes") // where nothing was deleted

	erase := func(what []wire.TrashEntry, args ...string) {
		t.Helper()
		p.onlyOurs()
		other.onlyOurs()
		out, errOut, code := e.run("", append([]string{"trash"}, args...)...)
		if code != 0 {
			t.Errorf("trash %q: code %d\n%s%s", args, code, out, errOut)
		}
		now = now.without(t, placesOf(what)...)
	}
	erase(entries[:1], "delete", entries[0].ID, "--yes")
	p.want(now)
	erase(entries[1:3], "delete", entries[1].ID, entries[2].ID, "--yes")
	p.want(now)
	if list := run(0, p.connection); !strings.Contains(list, entries[3].ID) || strings.Contains(list, entries[1].ID) {
		t.Errorf("the list is\n%s", list)
	}
	other.want(elsewhere)
	other.wantTrash(map[string]string{"z.txt": inOther + "/z.txt"})
	erase(entries[3:], "empty", p.connection, "--yes")
	p.awaitGone(path.Dir(trash))
	now = p.want(before.without(t, "a.txt", "b", "c.txt", "d.txt"))
	other.want(elsewhere)

	// Somebody has deleted the rest himself, so something could not be done.
	if err := plain.RemoveAll(other.disk(path.Dir(inOther))); err != nil {
		t.Fatal(err)
	}
	elsewhere = inventory(t, other.root)
	run(0, "forget", "--missing") // nobody knows yet
	if len(other.trash()) != 1 {
		t.Error("something was taken off the list that nobody has missed")
	}
	run(1, "empty", "--yes")
	if len(other.trash()) != 1 {
		t.Error("what is missing is not in the list any more")
	}
	run(0, "forget", "--missing", other.connection)
	other.wantTrash(nil)
	run(0, "empty", "--yes")
	run(0)
	if out := run(0, "--json"); !strings.Contains(out, `"entries":[]`) {
		t.Errorf("the list for a script is %s", out)
	}
}

// The user stops the command. A transfer that waits for somebody to go on with it would delete the rest
// later without a question.
func TestInterruptedCommand(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/b.txt": "b"})
	p.deletedNow("docs/a.txt", "docs/b.txt")
	now := inventory(t, p.root)
	p.server.setAway(true)
	p.onlyOurs()
	command := p.command("trash", "empty", p.connection, "--yes")
	log, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		command.Wait()
		close(ended)
	}()
	var erase wire.Transfer
	for deadline := time.Now().Add(time.Minute); erase.ID == ""; time.Sleep(10 * time.Millisecond) {
		var all []wire.Transfer
		if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil {
			t.Fatal(err)
		}
		for _, tr := range all {
			if tr.Operation == wire.OperationErase && tr.State == wire.TransferWaiting {
				erase = tr
			}
		}
		if time.Now().After(deadline) {
			command.Process.Kill()
			t.Fatalf("the command has not begun: %s", readFile(t, log.Name()))
		}
	}
	command.Process.Signal(os.Interrupt)
	select {
	case <-ended:
	case <-time.After(time.Minute):
		command.Process.Kill()
		t.Fatal("the command does not end")
	}
	if code := command.ProcessState.ExitCode(); code == 0 {
		t.Errorf("the command ended with code %d: %s", code, readFile(t, log.Name()))
	}
	if erase = p.transfer(http.MethodGet, erase.ID, ""); erase.State != wire.TransferCancelled {
		t.Fatalf("the user has stopped the command, but not the transfer: %s", summary(erase))
	}
	p.server.setAway(false)
	p.want(now)
	p.putBack(p.inTrash("docs/a.txt", "docs/b.txt")...)
}
