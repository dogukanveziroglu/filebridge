package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// taking returns a transfer of three things that takes them away.
func taking(operation wire.Operation, state wire.TransferState, done int64) wire.Transfer {
	t := wire.Transfer{ID: "t_1", Operation: operation, State: state, Scanned: true,
		Sources:   []wire.Location{{Connection: "c_1", Path: "docs"}, {Connection: "c_1", Path: "a.txt"}, {Connection: "c_1", Path: "b.txt"}},
		Files:     wire.FileCounts{Total: 3, Done: done},
		CreatedAt: time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC),
	}
	switch operation {
	case wire.OperationMove:
		t.Target = &wire.Location{Connection: "c_1", Path: "archive"}
	case wire.OperationDelete:
		t.InTrash = done
	}
	return t
}

func trashed(path, place string) wire.TransferItem {
	return wire.TransferItem{Source: wire.Location{Connection: "c_1", Path: path}, State: wire.ItemDone, Trashed: &wire.Location{Connection: "c_1", Path: place}}
}

func TestMove(t *testing.T) {
	f := startFake(t)
	running := taking(wire.OperationMove, wire.TransferActive, 1)
	end := taking(wire.OperationMove, wire.TransferFinished, 3)
	end.Warnings, end.Notes = []string{"something is left"}, []string{`"a.txt" is called "a (2).txt" there`}
	f.queue.set(running, running, end)
	r := f.run(t, "", "mv", "c_1:docs", "c_1:a.txt", "c_1:b.txt", "c_1:archive")
	if r.code != exitOK || r.out != "Moved to c_1:archive: 3\n" {
		t.Errorf("got %+v", r)
	}
	if want := "active, 1 of 3 entries moved\nfinished, 3 of 3 entries moved\nWarning: something is left\nNote: \"a.txt\" is called \"a (2).txt\" there\n"; r.errOut != want {
		t.Errorf("progress:\n%s\nwant:\n%s", r.errOut, want)
	}
	want := &wire.NewTransfer{Operation: wire.OperationMove, OnConflict: wire.KeepBoth, Target: end.Target, Sources: wire.Sources(end.Sources...)}
	if !reflect.DeepEqual(f.queue.created, want) {
		t.Errorf("sent %+v, want %+v", f.queue.created, want)
	}
	if r := f.run(t, "", "mv", "--skip-existing", "c_1:docs", "c_1:archive"); r.code != exitOK || f.queue.created.OnConflict != wire.Skip {
		t.Errorf("--skip-existing: %+v, sent %+v", r, f.queue.created)
	}

	// Not everything has worked.
	end = taking(wire.OperationMove, wire.TransferFinished, 1)
	end.Files.Skipped, end.Files.Failed = 1, 1
	f.queue.set(end)
	item := func(path string, code wire.Code, reason string) wire.TransferItem {
		return wire.TransferItem{Source: wire.Location{Connection: "c_1", Path: path}, Error: &wire.ErrorPayload{Code: code, Message: reason}}
	}
	f.queue.pages = map[string]wire.TransferItems{
		"skipped": {Items: []wire.TransferItem{item("a.txt", wire.CodeExists, "the name exists")}},
		"failed":  {Items: []wire.TransferItem{item("b.txt", wire.CodePathNotFound, "it does not exist \x1b[2J")}},
	}
	r = f.run(t, "", "mv", "c_1:docs", "c_1:a.txt", "c_1:b.txt", "c_1:archive")
	if want := "skipped: c_1:a.txt: the name exists\nfailed: c_1:b.txt: it does not exist \\x1b[2J\nMoved to c_1:archive: 1\n" +
		"Try the failed entries again with: filebridge --home " + f.home + " transfers retry t_1\n"; r.code != exitError || r.out != want {
		t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	contains(t, "errors", r.errOut, "not everything was moved", "!copied", "!rename")

	// Who wants to rename something this way learns how to.
	end.Sources, end.Files = end.Sources[:1], wire.FileCounts{Total: 1, Failed: 1}
	f.queue.set(end)
	r = f.run(t, "", "mv", "c_1:docs", "c_1:documents")
	contains(t, "errors, if the source is missing", r.errOut, "not everything was moved", "!rename")
	for _, code := range []wire.Code{wire.CodePathNotFound, wire.CodeNotAFolder} {
		failed := item("docs", code, "the target cannot be used")
		failed.Error.Details = &wire.Details{Field: "target"}
		f.queue.pages["failed"] = wire.TransferItems{Items: []wire.TransferItem{failed}}
		r = f.run(t, "", "mv", "c_1:docs", "c_1:documents")
		if r.code != exitError {
			t.Errorf("got %+v", r)
		}
		contains(t, "output", r.out, "!Moved")
		contains(t, "errors", r.errOut, "a folder that exists", "rename PATH NAME\n")
	}
}

func TestRename(t *testing.T) {
	f := startFake(t)
	t.Chdir(t.TempDir())
	here := ours(".")
	for _, test := range []struct{ path, name, connection, source, target, sent, shown string }{
		{"c_1:docs/a.txt", "b c.txt", "c_1", "docs/a.txt", "docs", "b c.txt", "b c.txt"},
		{"c_1:a.txt", "c_2:b␊", "c_1", "a.txt", "", "c_2:b␊", "c_2:b␊"},
		{"a.txt", "b\n␊", wire.LocalID, here + "/a.txt", here, "b␊‛␊", `b\x0a␊`},
		{"./a.txt/", "B.txt", wire.LocalID, here + "/a.txt", here, "B.txt", "B.txt"},
		{"/a.txt", "b", wire.LocalID, ours("/a.txt"), strings.TrimSuffix(ours("/"), "/"), "b", "b"},
	} {
		if onWindows && strings.Contains(test.name, "\n") {
			continue // no name there can have one
		}
		end := taking(wire.OperationMove, wire.TransferFinished, 1)
		end.Files.Total, end.Name, end.Target = 1, test.sent, &wire.Location{Connection: test.connection, Path: test.target}
		f.queue.set(end)
		r := f.run(t, "", "rename", test.path, test.name)
		if want := "Renamed to \"" + test.shown + "\"\n"; r.code != exitOK || r.out != want {
			t.Errorf("%q: got %+v, want %q", test.path, r, want)
		}
		want := &wire.NewTransfer{Operation: wire.OperationMove, Name: test.sent, OnConflict: wire.Fail,
			Sources: wire.Sources(wire.Location{Connection: test.connection, Path: test.source}), Target: end.Target}
		if !reflect.DeepEqual(f.queue.created, want) {
			t.Errorf("%q: sent %+v, want %+v", test.path, f.queue.created, want)
		}
	}
	f.queue.created = nil
	for name, text := range map[string]string{
		"": "empty", ".": "cannot be a name", "..": "cannot be a name", "sub/b.txt": "filebridge mv", "b/": "slash", `sub\b.txt`: "backslash",
		"c_1:b.txt": "only the new name", "b\xff": `b\xff" is not valid UTF-8`,
	} {
		r := f.run(t, "", "rename", "c_1:a.txt", name)
		if r.code != exitUsage || f.queue.created != nil {
			t.Errorf("%q: got %+v, sent %+v", name, r, f.queue.created)
		}
		contains(t, "errors", r.errOut, text)
	}

	end := taking(wire.OperationMove, wire.TransferFinished, 0)
	end.Name, end.Files = "b.txt", wire.FileCounts{Total: 1, Failed: 1}
	f.queue.set(end)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{Source: end.Sources[1],
		Error: &wire.ErrorPayload{Code: wire.CodeExists, Message: `there is already something called "b.txt"`}}}}}
	r := f.run(t, "", "rename", "c_1:a.txt", "b.txt")
	if r.code != exitError {
		t.Errorf("a name that is taken: %+v", r)
	}
	contains(t, "output", r.out, `failed: c_1:a.txt: there is already something called "b.txt"`, "!Renamed")
	contains(t, "errors", r.errOut, "it was not renamed")
}

func TestRemove(t *testing.T) {
	f := startFake(t)
	f.queue.set(taking(wire.OperationDelete, wire.TransferActive, 0), taking(wire.OperationDelete, wire.TransferFinished, 3))
	const bin = ".filebridge-trash/2026-12-22_210000_x"
	f.queue.pages = map[string]wire.TransferItems{"done": {Items: []wire.TransferItem{
		trashed("docs", bin+"/docs"), trashed("a.txt", bin+"/a.txt"), trashed("sub/b.txt", "sub/"+bin+"/b.txt"), {Source: wire.Location{Connection: "c_1", Path: "back already"}},
	}}}
	r := f.run(t, "", "rm", "c_1:docs", "c_1:a.txt", "c_1:sub/b.txt")
	if want := "Moved to the trash: 3\nIn the trash: c_1:" + bin + "\nIn the trash: c_1:sub/" + bin + "\n" +
		"Put it back with: filebridge --home " + f.home + " transfers restore t_1\n"; r.code != exitOK || r.out != want {
		t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	contains(t, "progress", r.errOut, "active, 0 of 3 entries moved to the trash\n", "finished, 3 of 3 entries moved to the trash\n")
	n := f.queue.created
	if n.Operation != wire.OperationDelete || n.Target != nil || n.OnConflict != "" || len(n.Sources) != 3 || n.Sources[2].Path != "sub/b.txt" {
		t.Errorf("sent %+v", n)
	}

	// One thing is named itself.
	f.queue.pages["done"] = wire.TransferItems{Items: f.queue.pages["done"].Items[2:3]}
	r = f.run(t, "", "rm", "c_1:sub/b.txt")
	contains(t, "output", r.out, "In the trash: c_1:sub/"+bin+"/b.txt\n", "!other folders")

	// Nobody wants to read the names of a thousand folders.
	var many []wire.TransferItem
	for i := range 20 {
		many = append(many, trashed("x", fmt.Sprintf("%d/%s/x", i, bin)))
	}
	f.queue.pages["done"] = wire.TransferItems{Items: many}
	r = f.run(t, "", "rm", "c_1:x", "c_1:y")
	contains(t, "output", r.out, "c_1:4/", "!c_1:5/", "There is more in other folders", " trash\n")

	// With --json there is nothing but the answers of the engine.
	r = f.run(t, "", "rm", "--json", "c_1:docs")
	var got wire.Transfer
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.InTrash != 3 {
		t.Errorf("got %q, %v", r.out, err)
	}

	end := taking(wire.OperationDelete, wire.TransferFinished, 0)
	end.Files.Failed = 3
	f.queue.set(end)
	r = f.run(t, "", "rm", "c_1:docs", "c_1:a.txt")
	contains(t, "output", r.out, "!Moved", "!Put it back")
	contains(t, "errors", r.errOut, "not everything was deleted")
}

// The slash that a shell adds must not send another thing to the trash than the one that was named.
func TestThings(t *testing.T) {
	f := startFake(t)
	f.queue.set(taking(wire.OperationDelete, wire.TransferFinished, 3))
	t.Chdir(t.TempDir())
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll("deep/inside", 0o700), os.Symlink("deep/inside", "link"), os.Symlink("nowhere", "dead")); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(here + "/deep/inside")
	if err != nil {
		t.Fatal(err)
	}
	here, real = filepath.ToSlash(here), filepath.ToSlash(real)
	up := filepath.ToSlash(filepath.Dir(real))
	if onWindows {
		up = here + "/deep" // the system takes a .. out before it looks at anything
	}
	for arg, want := range map[string]string{
		"link": here + "/link", "dead": here + "/dead", "deep/": here + "/deep", "deep//": here + "/deep", "link/x": here + "/link/x",
		"./deep/../deep": up, "c_1:docs": "c_1:docs", "...": here + "/...", "c_1:a/..b": "c_1:a/..b", "c_1:": "c_1:", "/": onScreen("/"),
	} {
		if onWindows && arg == "..." {
			continue // no name there can end with a dot, so this one is printed as it would be on the disk
		}
		f.queue.created = nil
		if r := f.run(t, "", "rm", arg); r.code != exitOK || len(f.queue.created.Sources) != 1 || printPlace(f.queue.created.Sources[0].Location) != want {
			t.Errorf("%q: got %+v, sent %+v; want %s", arg, r, f.queue.created, want)
		}
	}
	f.queue.created = nil
	for arg, text := range map[string]string{
		"link/": "write link for the link itself", "link//": filepath.FromSlash(real), "dead/": "write dead for the link itself",
		".": "name of the folder", "..": "name of the folder", "deep/.": "name of the folder", "deep/../": "name of the folder", "link/./": "name of the folder",
		"c_1:docs/": "write c_1:docs", "c_1:docs/..": "name of the folder", "c_1:.": "name of the folder", "": "empty",
	} {
		for _, args := range [][]string{{"rm", "c_1:fine", arg}, {"mv", arg, "c_1:"}, {"rename", arg, "new"}} {
			r := f.run(t, "", args...)
			if r.code != exitUsage || f.queue.created != nil {
				t.Errorf("%q: got %+v, sent %+v", args, r, f.queue.created)
			}
			contains(t, strings.Join(args, " "), r.errOut, text)
		}
	}
	// The target of mv is a folder, so there is nothing to mistake.
	if r := f.run(t, "", "mv", "c_1:a", "link/"); r.code != exitOK || printPlace(*f.queue.created.Target) != real {
		t.Errorf("a link as the target: %+v, sent %+v", r, f.queue.created)
	}
}

func TestTooManyThings(t *testing.T) {
	f := startFake(t)
	args := []string{"rm"}
	for i := range 1 << 15 {
		args = append(args, fmt.Sprintf("/a/folder/with/many/files/%d", i))
	}
	r := f.run(t, "", args...)
	if r.code != exitUsage || f.queue.called("create") {
		t.Errorf("got %+v", r)
	}
	// Whoever followed the advice for cp would delete more than was named.
	contains(t, "errors", r.errOut, "use several commands", "!name the folder")
}

func TestInterruptedMoves(t *testing.T) {
	for _, test := range []struct {
		operation wire.Operation
		args      []string
		said      string
	}{
		{wire.OperationMove, []string{"mv", "c_1:docs", "c_1:archive"}, "stays at its new place"},
		{wire.OperationDelete, []string{"rm", "c_1:docs"}, "is in the trash"},
		{wire.OperationRestore, []string{"transfers", "restore", "t_0"}, "is doing now may still be finished. What is not back by then stays in the trash"},
		{wire.OperationMove, []string{"rename", "c_1:docs", "archive"}, "is doing now may still be finished. Otherwise it has its old name"},
	} {
		f := startFake(t)
		running, paused := taking(test.operation, wire.TransferActive, 1), taking(test.operation, wire.TransferPaused, 1)
		if test.args[0] == "rename" {
			running.Name, paused.Name = "archive", "archive"
		}
		f.queue.set(running, paused)
		r := f.interrupt(t, test.args...)
		if r.code != exitError || !f.queue.called("pause t_1") {
			t.Errorf("%q: got %+v after the calls %q", test.args, r, f.queue.calls)
		}
		contains(t, "errors", r.errOut, "The transfer is paused", "transfers resume t_1\n", test.said, "!half copied", "interrupted")
		contains(t, "output", r.out, "t_1: paused, 1 of 3 entries")

		f.queue.asked = nil
		f.queue.set(taking(test.operation, wire.TransferActive, 0))
		f.queue.calls = nil
		if r := f.run(t, "", append(test.args, "--detach")...); r.code != exitOK || f.queue.called("get t_1") || !strings.Contains(r.out, "t_1 has started") {
			t.Errorf("%q --detach: got %+v after the calls %q", test.args, r, f.queue.calls)
		}
	}
}

func TestTrash(t *testing.T) {
	f := startFake(t)
	deleted := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	entry := func(id, connection, path string, kind wire.EntryKind) wire.TrashEntry {
		return wire.TrashEntry{ID: id, Connection: connection, Path: path, Place: "bin/" + path, Kind: &kind, DeletedAt: deleted}
	}
	own := "srv/a\u202e"
	if onWindows {
		own = "C:/s/a\u202e" // as long as the other one, because of the columns
	}
	folder, file, unknown := entry("e_3", "c_1", "docs", wire.Folder), entry("e_2", wire.LocalID, own, wire.File), entry("e_1", "c_1", "b", "")
	file.Place = strings.Replace(own, "a", "bin/a", 1)
	file.Size, file.Restoring, file.Replaced, unknown.Kind = ptr(int64(2048)), true, true, nil
	f.queue.trash = map[string]wire.Trash{
		"":        {Entries: []wire.TrashEntry{folder, file}, Next: ptr("+2")},
		"+2":      {Entries: []wire.TrashEntry{unknown}},
		"c_1":     {Entries: []wire.TrashEntry{folder}},
		"c_empty": {},
	}
	when := deleted.Local().Format(timeFormat)
	r := f.run(t, "", "trash")
	if want := "ID   WHAT      SINCE                SIZE     WAS           IS NOW\n" +
		"e_3  deleted   " + when + "  -        c_1:docs/     c_1:bin/docs\n" +
		"e_2  replaced  " + when + "  2.0 KiB  " + escape(ourNames.OnThisComputer(own)) + "  " + escape(ourNames.OnThisComputer(file.Place)) + " (on its way back)\n" +
		"e_1  deleted   " + when + "  -        c_1:b         c_1:bin/b\n"; r.code != exitOK || r.out != want {
		t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	r = f.run(t, "", "trash", "c_1")
	contains(t, "one connection", r.out, "e_3", "!e_2")

	failed := &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: "it is not at its place \x1b[2J"}
	for note, change := range map[string]func(e *wire.TrashEntry){
		"":                          func(*wire.TrashEntry) {},
		" (on its way back)":        func(e *wire.TrashEntry) { e.Restoring = true },
		" (being deleted for good)": func(e *wire.TrashEntry) { e.Erasing, e.Incomplete = true, true },
		" (nobody knows whether all of it is there)":   func(e *wire.TrashEntry) { e.Unclear = true },
		" (1 more thing of this list is inside of it)": func(e *wire.TrashEntry) { e.Holds = 1 },
		" (a part of it can be gone, so it can only be deleted for good; 12 more things of this list are inside of it; the last try has failed: it is not at its place \\x1b[2J)": func(e *wire.TrashEntry) {
			e.Incomplete, e.Holds, e.Problem = true, 12, failed
		},
	} {
		noted := folder
		change(&noted)
		f.queue.trash["c_1"] = wire.Trash{Entries: []wire.TrashEntry{noted}}
		if r := f.run(t, "", "trash", "c_1"); !strings.HasSuffix(r.out, "c_1:bin/docs"+note+"\n") {
			t.Errorf("want the note %q: %s", note, r.out)
		}
	}
	if r := f.run(t, "", "trash", "c_empty"); r.code != exitOK || r.out != "Nothing of c_empty is in the trash.\n" {
		t.Errorf("an empty trash: %+v", r)
	}
	f.queue.trash[""] = wire.Trash{}
	if r := f.run(t, "", "trash"); r.code != exitOK || r.out != "Nothing is in the trash.\n" {
		t.Errorf("nothing at all: %+v", r)
	}
	f.queue.trash[""] = wire.Trash{Entries: []wire.TrashEntry{folder, file}, Next: ptr("+2")}
	if r := f.run(t, "", "trash", ""); r.code != exitUsage {
		t.Errorf("an empty id: %+v", r)
	}
	answers := json.NewDecoder(strings.NewReader(f.run(t, "", "trash", "--json").out))
	for _, want := range []int{2, 1} {
		var page wire.Trash
		if err := answers.Decode(&page); err != nil || len(page.Entries) != want {
			t.Errorf("got %+v, %v; want %d entries", page, err, want)
		}
	}
	if answers.More() {
		t.Error("there is more than the answers")
	}
	f.queue.fail = map[string]error{"trash": wire.Errorf(wire.CodeNotFound, "no such connection")}
	if r := f.run(t, "", "trash", "c_2"); r.code != exitError || r.out != "" {
		t.Errorf("a connection that does not exist: %+v", r)
	}
}

// What was deleted and what was replaced are never taken for each other.
func TestKindsOfTrash(t *testing.T) {
	f := startFake(t)
	old, gone := binned("e_2", "a.txt", wire.File, ptr(int64(2048))), binned("e_1", "b.txt", wire.File, nil)
	old.Replaced = true
	f.queue.trash = map[string]wire.Trash{
		"":             {Entries: []wire.TrashEntry{old, gone}},
		" deleted":     {Entries: []wire.TrashEntry{gone}},
		" replaced":    {Entries: []wire.TrashEntry{old}, Next: ptr("+1")},
		" replaced+1":  {Entries: []wire.TrashEntry{binned("e_0", "c.txt", wire.File, nil)}},
		"c_1 replaced": {Entries: []wire.TrashEntry{old}},
	}
	for args, want := range map[string][]string{
		"":                 {"e_2  replaced", "e_1  deleted"},
		"--deleted":        {"!e_2", "e_1  deleted"},
		"--replaced":       {"e_2  replaced", "!e_1", "e_0"}, // the next page has the same filter
		"--replaced c_1":   {"e_2  replaced", "!e_1", "!e_0"},
		"c_1 --deleted":    {"Nothing of c_1 that was deleted or moved is in the trash.\n", "!ID"},
		"c_2 --replaced":   {"Nothing of c_2 that was replaced is in the trash.\n", "!ID"},
		"--replaced local": {"Nothing of this computer that was replaced is in the trash.\n", "!ID"},
		"--deleted --json": {`"id":"e_1"`, "!e_2"},
	} {
		r := f.run(t, "", append([]string{"trash"}, strings.Fields(args)...)...)
		if r.code != exitOK {
			t.Errorf("%q: got %+v", args, r)
		}
		contains(t, args, r.out, want...)
	}

	// Who writes that --replaced is false may mean what was deleted. It must not be everything.
	for _, args := range [][]string{{}, {"empty", "--yes"}} {
		for options, text := range map[string]string{
			"--deleted --replaced": "only one of", "--replaced=false": "cannot be false", "--deleted=false": "cannot be false", "--replaced=": "invalid argument",
			"--replaced --deleted=false": "cannot be false",
		} {
			f.queue.which, f.queue.erases = wire.TrashFilter{}, nil
			r := f.run(t, "", append(append([]string{"trash"}, args...), strings.Fields(options)...)...)
			if r.code != exitUsage || r.out != "" || f.queue.erases != nil {
				t.Errorf("%q %s: got %+v, sent %+v", args, options, r, f.queue.erases)
			}
			contains(t, options, r.errOut, text)
		}
	}
	for _, args := range []string{"delete e_1 --yes --replaced", "--replaced delete e_1 --yes", "restore e_1 --deleted", "forget --missing --replaced"} {
		if r := f.run(t, "", append([]string{"trash"}, strings.Fields(args)...)...); r.code != exitUsage || f.queue.erases != nil || f.queue.calls != nil || f.queue.forget != nil {
			t.Errorf("%q: got %+v", args, r)
		}
	}
}

func TestPutBack(t *testing.T) {
	for call, args := range map[string][]string{
		"restore t_0":           {"transfers", "restore", "t_0"},
		"restore trash e_1 e_2": {"trash", "restore", "e_1", "e_2"},
	} {
		f := startFake(t)
		f.queue.set(taking(wire.OperationRestore, wire.TransferActive, 1), taking(wire.OperationRestore, wire.TransferFinished, 3))
		r := f.run(t, "", args...)
		if r.code != exitOK || r.out != "Put back: 3\n" || !f.queue.called(call) {
			t.Errorf("%q: got %+v after the calls %q", args, r, f.queue.calls)
		}
		contains(t, "progress", r.errOut, "active, 1 of 3 entries put back\n")

		end := taking(wire.OperationRestore, wire.TransferFinished, 2)
		end.Files.Failed = 1
		f.queue.set(end)
		r = f.run(t, "", args...)
		if r.code != exitError {
			t.Errorf("%q: one has failed: %+v", args, r)
		}
		contains(t, "errors", r.errOut, "not everything was put back")

		f.queue.fail = map[string]error{call: wire.Errorf(wire.CodeInUse, "on its way back already")}
		r = f.run(t, "", args...)
		if r.code != exitError || r.out != "" {
			t.Errorf("%q: refused: %+v", args, r)
		}
		contains(t, "errors", r.errOut, "on its way back already (in_use)")
	}

	// The new files of a copy would stay, so the engine refuses it, and nothing may look like a success.
	f := startFake(t)
	f.queue.fail = map[string]error{"restore t_0": wire.Errorf(wire.CodeBadRequest, "this copy has replaced files; put single old versions back from the trash")}
	if r := f.run(t, "", "transfers", "restore", "t_0"); r.code != exitError || r.out != "" || !strings.Contains(r.errOut, "put single old versions back from the trash (bad_request)") {
		t.Errorf("a copy: %+v", r)
	}
}

func TestListOfAllOperations(t *testing.T) {
	f := startFake(t)
	renamed := taking(wire.OperationMove, wire.TransferFinished, 1)
	renamed.Name, renamed.Sources = "b.txt", renamed.Sources[:1]
	emptied := taking(wire.OperationErase, wire.TransferFinished, 0)
	emptied.Files = wire.FileCounts{Total: 50000, Done: 50000}
	for what, test := range map[string]struct {
		transfer wire.Transfer
		row, to  string
	}{
		"move":    {taking(wire.OperationMove, wire.TransferFinished, 3), "c_1:docs and 2 more  c_1:archive\n", "To:      c_1:archive\n"},
		"rename":  {renamed, "c_1:docs  c_1:archive/b.txt\n", "To:      c_1:archive/b.txt\n"},
		"delete":  {taking(wire.OperationDelete, wire.TransferFinished, 3), "c_1:docs and 2 more  the trash\n", "To:      the trash\n"},
		"restore": {taking(wire.OperationRestore, wire.TransferFinished, 3), "c_1:docs and 2 more  where they were\n", "To:      where they were\n"},
		"erase":   {emptied, "c_1:docs and 49999 more  -\n", "From:    c_1:b.txt\n         and 49997 more\nTo:      -\n"},
	} {
		f.queue.set(test.transfer)
		r := f.run(t, "", "transfers")
		contains(t, what, r.out, "t_1  "+what+"  ", "  -     ", test.row)
		r = f.run(t, "", "transfers", "t_1")
		contains(t, what, r.out, test.to, "t_1: finished, ", "!copied", "! B")
		if hasTrash := strings.Contains(r.out, "transfers restore t_1\n"); hasTrash != (what == "delete") {
			t.Errorf("%s: how to put it back, found or missing: %s", what, r.out)
		}
	}
}

func TestMakeFolders(t *testing.T) {
	f := startFake(t)
	t.Chdir(t.TempDir())
	here := ours(".")
	r := f.run(t, "", "mkdir", "c_1:new", "c_1:docs/a b//", "sub\n/")
	want := []wire.NewFolder{{Path: "c_1:new"}, {Path: "c_1:docs/a b"}, {Path: "local:" + here + "/sub␊"}}
	if r.code != exitOK || r.out != "" || r.errOut != "" || !slices.Equal(f.folders, want) {
		t.Errorf("got %+v, asked for %+v", r, f.folders)
	}
	f.folders = nil
	if r := f.run(t, "", "mkdir", "-p", "c_1:x/y"); r.code != exitOK || !slices.Equal(f.folders, []wire.NewFolder{{Path: "c_1:x/y", Parents: true}}) {
		t.Errorf("got %+v, asked for %+v", r, f.folders)
	}
	r = f.run(t, "", "mkdir", "--json", "c_1:x")
	var entry wire.Entry
	if err := json.Unmarshal([]byte(r.out), &entry); err != nil || entry.Path != "x" {
		t.Errorf("got %q, %v", r.out, err)
	}

	f.folders, f.refused = nil, map[string]error{"c_1:a": wire.Errorf(wire.CodeExists, "it exists")}
	r = f.run(t, "", "mkdir", "c_1:a")
	if r.code != exitError || r.errOut != "filebridge: it exists (exists)\n" {
		t.Errorf("a name that is taken: %+v", r)
	}
	r = f.run(t, "", "mkdir", "c_1:a", "c_1:b")
	if r.code != exitError || len(f.folders) != 3 {
		t.Errorf("the second one was not made: %+v, asked for %+v", r, f.folders)
	}
	contains(t, "errors", r.errOut, "c_1:a: it exists (exists)\n", "not every folder was made")
	f.folders = nil
	if r := f.run(t, "", "mkdir", "c_1:a", ""); r.code != exitUsage || f.folders != nil {
		t.Errorf("an empty path: %+v, asked for %+v", r, f.folders)
	}

	f.challenge = &wire.Challenge{ID: "ch1", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
	r = f.run(t, "", "mkdir", "c_1:b")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, newKey, "trust ch1\n")
}

func TestTouch(t *testing.T) {
	f := startFake(t)
	t.Chdir(t.TempDir())
	here := ours(".")
	r := f.run(t, "", "touch", "c_1:new", "c_1:docs/İki satır.txt", "sub\n")
	want := []string{"c_1:new", "c_1:docs/İki satır.txt", "local:" + here + "/sub␊"}
	if r.code != exitOK || r.out != "" || r.errOut != "" || !slices.Equal(f.files, want) || f.folders != nil {
		t.Errorf("got %+v, asked for %q", r, f.files)
	}
	r = f.run(t, "", "touch", "--json", "c_1:x")
	var entry wire.Entry
	if err := json.Unmarshal([]byte(r.out), &entry); err != nil || entry.Path != "x" || entry.Kind != wire.File {
		t.Errorf("got %q, %v", r.out, err)
	}

	f.files, f.refused = nil, map[string]error{"c_1:a": wire.Errorf(wire.CodeExists, "it exists")}
	r = f.run(t, "", "touch", "c_1:a", "c_1:b")
	if r.code != exitError || !slices.Equal(f.files, []string{"c_1:a", "c_1:b"}) {
		t.Errorf("after a name that is taken: %+v, asked for %q", r, f.files)
	}
	contains(t, "errors", r.errOut, "c_1:a: it exists (exists)\n", "not every file was made")
	f.files = nil
	for _, args := range [][]string{{"c_1:a", ""}, {"c_1:new", "c_1:docs/"}, {"sub/"}, {}} {
		if r := f.run(t, "", append([]string{"touch"}, args...)...); r.code != exitUsage || f.files != nil {
			t.Errorf("%q: %+v, asked for %q", args, r, f.files)
		}
	}
}

// On Windows, C: without a slash is the folder in which that drive was left, and nobody has named it. The path has slashes by then.
func TestIsUnnamed(t *testing.T) {
	for arg, want := range map[[2]string]bool{ // the path, and the drive in front of it
		{"C:", "C:"}: true, {"C:.", "C:"}: true, {"C:..", "C:"}: true, {"C:./", "C:"}: true, {"C:docs/..", "C:"}: true, {"C:/Users/..", "C:"}: true,
		{"C:/", "C:"}: false, {"C:docs", "C:"}: false, {"C:/Users/", "C:"}: false, {"C:/a..", "C:"}: false,
		{"//server/share", "//server/share"}: false, {"//?/C:/", "//?/C:"}: false,
		{".", ""}: true, {"a/../", ""}: true, {"a", ""}: false, {"/", ""}: false, {"", ""}: false, {"C:", ""}: false, // in a connection
	} {
		if got := isUnnamed(arg[0], arg[1]); got != want {
			t.Errorf("%q after %q: got %v, want %v", arg[0], arg[1], got, want)
		}
	}
}
