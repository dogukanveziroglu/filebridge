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

// kinds returns a server with something of every kind.
func (b *bench) kinds() *server {
	v := b.files.servers[there]
	v.put("d/a.txt", "content of a")
	v.put("d/sub/b", "b")
	v.put("d/sub/empty/", "")
	v.others["d/link"] = "link"
	v.others["link"] = "link"
	v.others["pipe"] = "special"
	v.put("t/", "")
	return v
}

func TestMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds()
		tr := b.finish(b.move(at(there, "t"), at(there, "d"), at(there, "link"), at(there, "pipe")).ID)
		if tr.Operation != wire.OperationMove || tr.Files != (wire.FileCounts{Total: 3, Done: 3}) || tr.Bytes != (wire.ByteCounts{}) ||
			!tr.Scanned || tr.Target == nil || *tr.Target != at(there, "t") || tr.OnConflict != wire.KeepBoth || tr.InTrash != 0 || len(tr.Warnings) != 0 {
			t.Errorf("got %+v", tr)
		}
		if want := []wire.Location{at(there, ""), at(there, "t")}; !slices.Equal(tr.Folders, want) {
			t.Errorf("the folders are %v, want %v", tr.Folders, want)
		}
		b.wantAll(there, map[string]string{
			"t/": "", "t/d/": "", "t/d/a.txt": "content of a", "t/d/sub/": "", "t/d/sub/b": "b", "t/d/sub/empty/": "", "t/d/link": "<link>", "t/link": "<link>", "t/pipe": "<special>",
		})
		var kinds []wire.EntryKind
		for _, it := range b.items(tr.ID, wire.ItemDone) {
			kinds = append(kinds, *it.Kind)
			_, name := split(it.Source.Path)
			if it.Verified != "moved" || it.Target == nil || *it.Target != at(there, "t/"+name) || it.Trashed != nil || it.Attempts != 0 {
				t.Errorf("got %+v", it)
			}
		}
		if !slices.Equal(kinds, []wire.EntryKind{wire.Folder, wire.Link, wire.Special}) {
			t.Errorf("the kinds are %v", kinds)
		}
		// It has read no folder and made none.
		for _, call := range []string{"list", "mark", "mkdir", "upload", "stat"} {
			if n := b.files.count(call); n != 0 {
				t.Errorf("%d calls of %s", n, call)
			}
		}
		b.clean(t)
	})
}

func TestRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds()
		rename := func(path, name, onConflict string) wire.Transfer {
			return b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, path)),
				Target: new(above(at(there, path))), Name: name, OnConflict: onConflict}).ID)
		}
		if tr := rename("d/a.txt", "c.txt", ""); tr.Files.Done != 1 || tr.Name != "c.txt" || tr.OnConflict != wire.Fail || !slices.Equal(tr.Folders, []wire.Location{at(there, "d")}) {
			t.Errorf("got %+v", tr)
		}
		// Nobody has asked for another name than this one.
		tr := rename("d/c.txt", "sub", "")
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeExists || it.Attempts != 1 || *it.Kind != wire.File {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if tr := rename("d/sub", "link", wire.KeepBoth); tr.Files.Done != 1 || !slices.Equal(tr.Notes, []string{`"link" exists already there, so it is called "link (2)" now.`}) {
			t.Errorf("got %+v", tr)
		}
		rename("d", "D", "")
		b.wantAll(there, map[string]string{
			"t/": "", "D/": "", "D/c.txt": "content of a", "D/link (2)/": "", "D/link (2)/b": "b", "D/link (2)/empty/": "", "D/link": "<link>", "link": "<link>", "pipe": "<special>",
		})
		// Only a list shows which names are taken. If the name is free, nobody needs one.
		if n := b.files.count("list"); n != 1 {
			t.Errorf("%d folders were read", n)
		}
		b.clean(t)
	})
}

// Something that is there already stays as it is. But somebody looks, or the user would believe that it
// is there.
func TestMoveToItsOwnPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.kinds()
		before := v.everything()
		tr := b.finish(b.move(at(there, "d"), at(there, "d/a.txt"), at(there, "d/sub"), at(there, "d/nothing")).ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 2, Failed: 1}) || len(tr.Warnings) != 0 {
			t.Errorf("got %+v", tr)
		}
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Source.Path != "d/nothing" || it.Error.Code != wire.CodePathNotFound {
			t.Errorf("got %+v, %+v", it, it.Error)
		}
		if got := v.everything(); !maps.Equal(got, before) {
			t.Errorf("got %q, want %q", got, before)
		}
		b.clean(t)
	})
}

func TestMoveWhenTheNameIsTaken(t *testing.T) {
	for onConflict, want := range map[string]struct {
		files wire.FileCounts
		tree  map[string]string
	}{
		"":            {wire.FileCounts{Total: 3, Done: 3}, map[string]string{"x/": "", "y/": "", "t/": "", "t/a.b": "old", "t/a (2).b": "1", "t/a (3).b": "2", "t/c": "c"}},
		wire.KeepBoth: {wire.FileCounts{Total: 3, Done: 3}, map[string]string{"x/": "", "y/": "", "t/": "", "t/a.b": "old", "t/a (2).b": "1", "t/a (3).b": "2", "t/c": "c"}},
		wire.Skip:     {wire.FileCounts{Total: 3, Done: 1, Skipped: 2}, map[string]string{"x/": "", "y/": "", "t/": "", "t/a.b": "old", "x/a.b": "1", "y/a.b": "2", "t/c": "c"}},
		wire.Fail:     {wire.FileCounts{Total: 3, Done: 1, Failed: 2}, map[string]string{"x/": "", "y/": "", "t/": "", "t/a.b": "old", "x/a.b": "1", "y/a.b": "2", "t/c": "c"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("x/a.b", "1")
			v.put("y/a.b", "2")
			v.put("x/c", "c")
			v.put("t/a.b", "old")
			begin := time.Now()
			tr := b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, OnConflict: onConflict, Target: new(at(there, "t")),
				Sources: wire.Sources(at(there, "x/a.b"), at(there, "x/c"), at(there, "y/a.b"))}).ID)
			if tr.Files != want.files || time.Since(begin) > 2*takenPause {
				t.Errorf("%q: got %+v after %v", onConflict, tr.Files, time.Since(begin))
			}
			for _, it := range slices.Concat(b.items(tr.ID, wire.ItemSkipped), b.items(tr.ID, wire.ItemFailed)) {
				if it.Error.Code != wire.CodeExists || it.Error.Message != `"t/a.b" exists already` {
					t.Errorf("%q: got %+v", onConflict, it.Error)
				}
			}
			got := b.files.servers[there].everything()
			if want.tree["t/a (2).b"] != "" && got["t/a (2).b"] == "2" { // they are moved side by side
				got["t/a (2).b"], got["t/a (3).b"] = got["t/a (3).b"], got["t/a (2).b"]
			}
			if !maps.Equal(got, want.tree) {
				t.Errorf("%q: got %v, want %v", onConflict, got, want.tree)
			}
			b.clean(t)
		})
	}
}

// A server can say again and again that a name exists.
func TestMoveWithoutAFreeName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds()
		b.files.failing("move", 100, ErrExists)
		tr := b.finish(b.move(at(there, "t"), at(there, "d")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); !strings.Contains(it.Error.Message, "every name") {
			t.Errorf("got %+v", it.Error)
		}
		b.clean(t)
	})
}

func TestRefusedMoves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds()
		to := func(path string) *wire.Location { return new(at(there, path)) }
		d := wire.Sources(at(there, "d"))
		for i, test := range []struct {
			field string
			n     wire.NewTransfer
		}{
			{"operation", wire.NewTransfer{Operation: "rename", Sources: d, Target: to("t")}},
			{"operation", wire.NewTransfer{Operation: wire.OperationRestore, Sources: d}},
			{"sources", wire.NewTransfer{Operation: wire.OperationMove, Target: to("t")}},
			{"sources", wire.NewTransfer{Operation: wire.OperationDelete}},
			{"sources", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "")), Target: to("t")}},
			{"sources", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "d"), at(there, ""))}},
			{"sources", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "d/"))}},
			{"sources", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "d/.Filebridge-Trash/x/y"))}},
			{"sources", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "filebridge-trash"))}},
			{"sources", wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{{Location: at(there, "d"), Kind: "tree"}}}},
			{"target", wire.NewTransfer{Operation: wire.OperationMove, Sources: d}},
			{"target", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to("d")}},
			{"target", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to("d/sub")}},
			{"target", wire.NewTransfer{Operation: wire.OperationDelete, Sources: d, Target: to("t")}},
			{"target_has", wire.NewTransfer{Operation: wire.OperationDelete, Sources: d, TargetHas: "x"}},
			{"target_has", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to("t"), TargetHas: "x/y"}},
			{"on_conflict", wire.NewTransfer{Operation: wire.OperationDelete, Sources: d, OnConflict: wire.Skip}},
			{"on_conflict", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to("t"), OnConflict: "replace"}},
			{"on_conflict", wire.NewTransfer{Sources: d, Target: new(at(here, "")), OnConflict: wire.Fail}},
			{"name", wire.NewTransfer{Operation: wire.OperationDelete, Sources: d, Name: "x"}},
			{"name", wire.NewTransfer{Sources: d, Target: new(at(here, "")), Name: "x"}},
			{"name", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "d"), at(there, "link")), Target: to("t"), Name: "x"}},
			{"name", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to(""), Name: "x/y"}},
			{"name", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to(""), Name: ".."}},
			{"name", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to(""), Name: ".Filebridge-trash"}},
			{"name", wire.NewTransfer{Operation: wire.OperationMove, Sources: d, Target: to(""), Name: ".fb-abc.partial"}},
		} {
			_, err := b.Create(t.Context(), test.n)
			if err == nil {
				t.Errorf("%d: %+v is accepted", i, test.n)
				continue
			}
			if e := wantCode(t, err, wire.CodeBadRequest); e.Details == nil || e.Details.Field != test.field {
				t.Errorf("%d: got %v with the details %+v, want the field %s", i, err, e.Details, test.field)
			}
		}
		if n := b.files.count(""); n != 0 || len(b.trash("")) != 0 {
			t.Errorf("%d calls", n)
		}
	})
}

// What is inside of another chosen folder goes along with it.
func TestNestedSources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds()
		tr := b.finish(b.remove(at(there, "d/sub/b"), at(there, "d/a.txt"), at(there, "d"), at(there, "d"), at(there, "link")).ID)
		if tr.Files != (wire.FileCounts{Total: 2, Done: 2}) || !slices.Equal(tr.Sources, []wire.Location{at(there, "d"), at(there, "link")}) {
			t.Errorf("got %+v", tr)
		}
	})
}

// A server that ignores case has the folder under another name than the one in the request.
func TestMoveIntoItselfWithOtherCase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.kinds().names.IgnoreCase = true
		tr := b.finish(b.move(at(there, "D/sub"), at(there, "d")).ID)
		if it := one(t, b.items(tr.ID, wire.ItemFailed)); it.Error.Code != wire.CodeBadRequest || it.Error.Message != `"d" cannot be moved into itself` {
			t.Errorf("got %+v", it.Error)
		}
	})
}

// The list of a server shows a link as what it leads to. If that is moved first, the link leads nowhere
// when its turn comes, and it goes along all the same. On this computer, a link is a link from the start.
func TestLinkWhoseTargetHasGone(t *testing.T) {
	for _, connection := range []string{there, wire.LocalID} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[connection].others["l"] = "link"
			tr := b.finish(b.request(wire.NewTransfer{
				Operation: wire.OperationDelete, Sources: []wire.Source{{Location: at(connection, "l"), Kind: wire.Folder}},
			}).ID)
			it := one(t, b.items(tr.ID, ""))
			if connection == there && it.State != wire.ItemDone || connection == wire.LocalID && (it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged) {
				t.Errorf("%s: %+v, %+v", connection, it, it.Error)
			}
		})
	}
}

// Something else has the name by the time the transfer begins.
func TestChangedSource(t *testing.T) {
	size, longer, second, other := int64(1), int64(2), time.Unix(1000, 0).UTC(), time.Unix(1002, 0).UTC()
	exact := time.Unix(1000, 5).UTC()
	for name, test := range map[string]struct {
		path    string
		seen    wire.Source
		changed bool
	}{
		"nothing known":        {"f", wire.Source{}, false},
		"same":                 {"f", wire.Source{Kind: wire.File, Size: &size, MTime: new(time.Unix(1000, 123456789).UTC())}, false},
		"full seconds":         {"f", wire.Source{Kind: wire.File, Size: &size, MTime: &second}, false},
		"kind":                 {"f", wire.Source{Kind: wire.Folder}, true},
		"size":                 {"f", wire.Source{Kind: wire.File, Size: &longer}, true},
		"time":                 {"f", wire.Source{Kind: wire.File, Size: &size, MTime: &other}, true},
		"time in the second":   {"f", wire.Source{Kind: wire.File, Size: &size, MTime: &exact}, true},
		"folder":               {"d", wire.Source{Kind: wire.Folder, MTime: &other}, false},
		"file was a folder":    {"d", wire.Source{Kind: wire.File, Size: &size}, true},
		"link was a file":      {"l", wire.Source{Kind: wire.File}, false}, // which it leads to, see below
		"only the size, equal": {"f", wire.Source{Size: &size}, false},
	} {
		for _, operation := range []wire.Operation{wire.OperationMove, wire.OperationDelete} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("f", "1")
				v.put("d/x", "x")
				v.put("t/", "")
				v.others["l"] = "link"
				v.folderTime = &second
				n := wire.NewTransfer{Operation: operation}
				if operation == wire.OperationMove {
					n.Target = new(at(there, "t"))
				}
				test.seen.Location = at(there, test.path)
				n.Sources = []wire.Source{test.seen}
				before := v.everything()
				tr := b.finish(b.request(n).ID)
				it := one(t, b.items(tr.ID, ""))
				if !test.changed {
					if it.State != wire.ItemDone {
						t.Errorf("%s, %s: got %+v", name, operation, it.Error)
					}
					return
				}
				if it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged || b.files.count("move") != 0 || !maps.Equal(v.everything(), before) {
					t.Errorf("%s, %s: got %+v, %+v", name, operation, it, it.Error)
				}
				if len(b.trash("")) != 0 {
					t.Errorf("%s, %s: it is in the list of the trash", name, operation)
				}
			})
		}
	}
}

// What a server refuses has certainly not happened. Only a file that somebody has open is worth another
// try, and not a folder with a mounted disk.
func TestRefusedByTheServer(t *testing.T) {
	refused := func(code wire.Code) error { return &Refused{Err: wire.Errorf(code, "no")} }
	for _, test := range []struct {
		err      error
		times    int
		state    wire.ItemState
		code     wire.Code
		attempts int
	}{
		{refused(wire.CodeRemoteDenied), 1, wire.ItemFailed, wire.CodeRemoteDenied, 1},
		{refused(wire.CodeRemoteError), 1, wire.ItemFailed, wire.CodeRemoteError, 1},
		{refused(wire.CodeBadRequest), 1, wire.ItemFailed, wire.CodeBadRequest, 1},
		{ErrCannotMove, 1, wire.ItemFailed, wire.CodeCannotMove, 1},
		{refused(wire.CodeInUse), 2, wire.ItemDone, "", 2},
		{refused(wire.CodeInUse), 3, wire.ItemFailed, wire.CodeInUse, 3},
		{&Refused{Err: wire.Errorf(wire.CodeInUse, "a disk is mounted there"), Lasting: true}, 1, wire.ItemFailed, wire.CodeInUse, 1},
		{refused(wire.CodeRemoteUnreachable), 1, wire.ItemDone, "", 0},
		{refused(wire.CodeRemoteUnreachable), 2, wire.ItemDone, "", 1}, // while the rest of the server answers
	} {
		for _, isDelete := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				before := b.kinds().everything()
				b.files.failing("move", test.times, test.err)
				tr := wire.Transfer{}
				if isDelete {
					tr = b.remove(at(there, "d"))
				} else {
					tr = b.move(at(there, "t"), at(there, "d"))
				}
				if test.state == wire.ItemDone {
					// The gate of a connection closes a moment before the step writes down that nothing has happened.
					b.until(tr.ID, "waiting without anything begun", func(t wire.Transfer) bool {
						return isWaiting(t) && b.count("SELECT count(*) FROM uploads") == 0
					})
					if n := b.count("SELECT count(*) FROM trash"); n != 0 {
						t.Errorf("%v: %d can still be in the trash", test.err, n)
					}
				}
				tr = b.finish(tr.ID)
				synctest.Wait() // the empty folder in the trash goes right after the end of the transfer
				it := one(t, b.items(tr.ID, ""))
				if it.State != test.state || it.Attempts != test.attempts || it.Error != nil && it.Error.Code != test.code {
					t.Errorf("%v: got %+v, %+v", test.err, it, it.Error)
				}
				// Without a reason of the server, another disk is only what is most likely. The disk can also be full.
				if test.code == wire.CodeCannotMove && it.Error.Retryable == isDelete {
					t.Errorf("deleted %v: whether another try can help is %v", isDelete, it.Error.Retryable)
				}
				if test.state == wire.ItemFailed {
					if it.Trashed != nil || tr.InTrash != 0 || len(b.trash("")) != 0 {
						t.Errorf("%v: it is in the list of the trash", test.err)
					}
					got := b.files.servers[there].everything()
					delete(got, ".filebridge-trash/") // only the folder of the transfer goes away again
					if !maps.Equal(got, before) {
						t.Errorf("%v: %v is left", test.err, got)
					}
				}
				b.clean(t)
			})
		}
	}
}

// Up to eight moves run at the same time. They are not counted with the copies, and transfers share
// them.
func TestMovesSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("t/", "")
		var first, second []wire.Location
		for i := range 40 {
			v.put(fmt.Sprintf("x/%02d", i), "x")
			v.put(fmt.Sprintf("y/%02d", i), "y")
			b.files.servers[here].put(fmt.Sprintf("d/%02d", i), "content")
			first = append(first, at(there, fmt.Sprintf("x/%02d", i)))
			second = append(second, at(there, fmt.Sprintf("y/%02d", i)))
		}
		active, most, uploads := map[string]int{}, map[string]int{}, 0
		b.files.hook = func(_ context.Context, call string) error {
			kind, _, _ := strings.Cut(strings.TrimPrefix(call, "after "), "/")
			if !strings.HasPrefix(kind, "move ") {
				if strings.HasPrefix(call, "upload") {
					time.Sleep(time.Second)
				}
				return nil
			}
			b.files.set(func() {
				if strings.HasPrefix(call, "after ") {
					return
				}
				active[kind]++
				active["all"]++
				most[kind], most["all"] = max(most[kind], active[kind]), max(most["all"], active["all"])
				uploads = max(uploads, b.files.active)
			})
			if !strings.HasPrefix(call, "after ") {
				time.Sleep(time.Second)
				b.files.set(func() { active[kind]--; active["all"]-- })
			}
			return nil
		}
		copied := b.create("", at(there, ""), at(here, "d"))
		b.until(copied.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done > 0 })
		one := b.move(at(there, "t"), first...)
		b.until(one.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done >= 8 })
		other := b.remove(second...)
		b.until(other.ID, "begun", func(t wire.Transfer) bool { return t.Files.Done >= 8 })
		if done := b.get(one.ID).Files.Done; done > 30 {
			t.Errorf("the second transfer has waited for the first, which has moved %d", done)
		}
		b.finish(one.ID)
		b.finish(other.ID)
		b.finish(copied.ID)
		if most["all"] != mostMoves || uploads < workers || most["move c_1:x"] != mostMoves {
			t.Errorf("at the same time: %v, and %d copies", most, uploads)
		}
		if n := b.files.count("trash "); n != 1 {
			t.Errorf("%d folders for the trash were made", n)
		}
	})
}

// Moves that wait for a frozen server do not hold up those at another one.
func TestMovesAtAFrozenServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2")
		var many []wire.Location
		for i := range 20 {
			b.files.servers["c_1"].put(fmt.Sprint("d/", i), "x")
			many = append(many, at("c_1", fmt.Sprint("d/", i)))
		}
		b.files.servers["c_2"].put("a", "a")
		b.files.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, "move c_1") {
				select {
				case <-time.After(time.Hour):
				case <-ctx.Done():
				}
			}
			return nil
		}
		b.remove(many...)
		time.Sleep(time.Second)
		begin := time.Now()
		b.finish(b.remove(at("c_2", "a")).ID)
		if took := time.Since(begin); took > 2*quietLimit {
			t.Errorf("it took %v", took)
		}
	})
}

// A transfer without a target has nothing to do with the gate of the database, whose name is empty.
func TestDeleteTouchesOnlyItsConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, here, "c_1", "c_2")
		b.files.servers["c_1"].put("a", "a")
		b.files.servers[here].put("x", "x")
		b.files.hook = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, "look c_1") {
				time.Sleep(time.Minute)
			}
			return nil
		}
		b.remove(at("c_1", "a"))
		time.Sleep(time.Millisecond)
		begin := time.Now()
		b.finish(b.create("", at("c_2", ""), at(here, "x")).ID)
		if took := time.Since(begin); took > time.Second {
			t.Errorf("a copy between two other connections took %v", took)
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if g := b.gates[database]; g != nil {
			t.Errorf("the gate of the database is closed: %+v", g)
		}
	})
}

// A link is in the place of a chosen file. A connection for a folder of this computer shows it as one, like this computer
// itself, so it is certainly something else.
func TestLinkInThePlaceOfAFile(t *testing.T) {
	for _, connection := range []string{here, "c_own"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t, here, there, "c_own")
			b.files.aliases = map[string]wire.Location{"c_own": at(here, "")}
			b.files.servers[here].others["x"] = "link"
			tr := b.finish(b.request(wire.NewTransfer{Operation: wire.OperationDelete,
				Sources: []wire.Source{{Location: at(connection, "x"), Kind: wire.File, Size: new(int64(5))}}}).ID)
			if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged || b.files.servers[here].others["x"] == "" {
				t.Errorf("%s: %+v, %+v", connection, it, it.Error)
			}
		})
	}
}

// Something has the name, so the thing is to get another one. Whoever reads that it has got it has to find it there, so
// the warning comes with the rename and not before.
func TestWarningAboutANewName(t *testing.T) {
	t.Run("not if the name is free by the next try", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("a", "a")
			b.finish(b.remove(at(there, "a")).ID)
			v.put("a", "somebody else's")
			b.files.refuse = func(Move) error {
				return &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no"), Lasting: true}
			}
			tr := b.finish(b.restoreOne("a").ID)
			b.files.set(func() { b.files.refuse = nil; delete(v.files, "a") })
			if tr = b.again(tr.ID); tr.Files.Done != 1 || len(tr.Warnings) != 0 || b.outside(there)["a"] != "a" {
				t.Errorf("got %+v, %q, %v", tr.Files, tr.Warnings, b.outside(there))
			}
		})
	})
	for _, what := range []wire.Operation{wire.OperationMove, wire.OperationRestore} {
		for _, crash := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("a", "a")
				v.put("t/", "")
				begin := func() wire.Transfer { return b.move(at(there, "t"), at(there, "a")) }
				taken := "t/a"
				if what == wire.OperationRestore {
					b.finish(b.remove(at(there, "a")).ID)
					begin, taken = func() wire.Transfer { return b.restoreOne("a") }, "a"
				}
				v.put(taken, "somebody else's")
				b.files.refuse = func(Move) error {
					return &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no"), Lasting: true}
				}
				tr := b.finish(begin().ID)
				if tr.Files.Failed != 1 || len(tr.Warnings) != 0 {
					t.Errorf("%s: %+v, %q", what, tr.Files, tr.Warnings)
				}
				b.files.set(func() { b.files.refuse = nil })
				hasCrashed := false
				if crash { // right after the server has done it, and before anybody has written that down
					b.files.before("after move", func() error {
						b.files.mu.Lock()
						defer b.files.mu.Unlock()
						if v.files[taken+" (2)"] != nil && !hasCrashed { // the first try has met the name that is taken
							hasCrashed, b.files.dead = true, true
						}
						return nil
					})
				}
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if time.Sleep(time.Second); crash {
					b.crash()
				}
				tr = b.finish(tr.ID)
				said, silent := tr.Notes, tr.Warnings // whoever puts something back has not asked for another name
				if what == wire.OperationRestore {
					said, silent = silent, said
				}
				if tr.Files.Done != 1 || len(silent) != 0 || !slices.Equal(said, []string{`"a" exists already there, so it is called "a (2)" now.`}) || b.outside(there)[taken+" (2)"] != "a" || hasCrashed != crash {
					t.Errorf("%s, crash %v (%v): %+v, %q, %v", what, crash, hasCrashed, tr.Files, tr.Warnings, b.outside(there))
				}
				b.clean(t)
			})
		}
	}
}
