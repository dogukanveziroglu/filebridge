package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the tests for moving to another connection.

// between returns a move of three things with 120 files to another connection. This is done of the files, and of the
// originals.
func between(state wire.TransferState, files, originals int64) wire.Transfer {
	t := taking(wire.OperationMove, state, 0)
	t.Target, t.OnConflict = &wire.Location{Connection: "c_2", Path: "archive"}, wire.KeepBoth
	t.Files, t.Bytes = wire.FileCounts{Total: 120, Done: files}, wire.ByteCounts{Total: 120 << 20, Done: files << 20}
	t.Originals = &wire.Originals{Total: 3, Done: originals, Bytes: originals * 40 << 20}
	t.InTrash = originals
	return t
}

const (
	movedBin = ".filebridge-trash/2026-12-25_100841_x"
	inBin    = "In the trash: c_1:docs/" + movedBin + "\n"
	takesUp  = "The originals still take up 126 MB. "
)

// movedAway is the entry of an original in the trash.
func movedAway(id, folder, name string, kind wire.EntryKind) wire.TrashEntry {
	return wire.TrashEntry{ID: id, Connection: "c_1", Path: folder + "/" + name, Place: folder + "/" + movedBin + "/" + name, Kind: &kind,
		Transfer: "t_1", MovedTo: &wire.Location{Connection: "c_2", Path: "archive/" + name}}
}

// holding returns an entry with others of the trash inside of it.
func holding(e wire.TrashEntry, things int64) wire.TrashEntry {
	e.Holds = things
	return e
}

// lookedAt returns an entry that has a problem since somebody has looked at it, and whether that keeps it from an erase of
// everything.
func lookedAt(e wire.TrashEntry, isUnproven bool, code wire.Code, reason string) wire.TrashEntry {
	e.Unproven, e.Problem = isUnproven, &wire.ErrorPayload{Code: code, Message: reason}
	if code == wire.CodeChanged {
		e.Mark = "mark of " + reason
	}
	return e
}

// stayed is the item of an original that has failed. It has no target.
func stayed(path string, code wire.Code, reason string) wire.TransferItem {
	return wire.TransferItem{Source: wire.Location{Connection: "c_1", Path: path}, State: wire.ItemFailed, Error: &wire.ErrorPayload{Code: code, Message: reason}}
}

func TestMoveToAnotherConnection(t *testing.T) {
	f := startFake(t)
	f.queue.set(between(wire.TransferActive, 40, 0), between(wire.TransferActive, 40, 0), between(wire.TransferFinished, 120, 3))
	f.queue.trash = map[string]wire.Trash{
		" of t_1":   {Entries: []wire.TrashEntry{movedAway("e_3", "docs", "a", wire.Folder), movedAway("e_2", "docs", "b", wire.File)}, Next: ptr("+2")},
		" of t_1+2": {Entries: []wire.TrashEntry{movedAway("e_1", "docs", "c", wire.File)}},
	}
	r := f.run(t, "", "mv", "c_1:docs/a", "c_1:docs/b", "c_1:docs/c", "c_2:archive")
	home := "filebridge --home " + f.home
	want := "Moved to c_2:archive: 3\n" + inBin + takesUp + "Delete them for good with: " + home + " trash empty --transfer t_1\n" +
		"Put them back with: " + home + " transfers restore t_1\n"
	if r.code != exitOK || r.out != want {
		t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	if want := "33%, 40 of 120 files copied, 41.9 MB of 126 MB\nfinished, 120 of 120 files copied, 126 MB of 126 MB, 3 of 3 originals moved to the trash\n"; r.errOut != want {
		t.Errorf("progress:\n%s\nwant:\n%s", r.errOut, want)
	}
	if n := f.queue.created; n.Operation != wire.OperationMove || n.OnConflict != wire.KeepBoth || n.Name != "" || n.Target.Connection != "c_2" || len(n.Sources) != 3 {
		t.Errorf("sent %+v", n)
	}

	// With --json there is nothing but the answers of the engine, and that includes the originals that have failed.
	end := between(wire.TransferFinished, 120, 2)
	end.Originals.Failed = 1
	f.queue.set(end)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{stayed("docs/b", wire.CodeChanged, "it was changed")}}}
	r = f.run(t, "", "mv", "--json", "c_1:docs/a", "c_2:archive")
	answers := json.NewDecoder(strings.NewReader(r.out))
	var got wire.Transfer
	var items wire.TransferItems
	if err := answers.Decode(&got); err != nil || got.Originals == nil || got.Originals.Done != 2 {
		t.Errorf("got %+v, %v", got, err)
	}
	if err := answers.Decode(&items); err != nil || len(items.Items) != 1 || items.Items[0].Target != nil || answers.More() || r.code != exitError {
		t.Errorf("got %+v, %v in %+v", items, err, r)
	}
}

// What was not moved has a reason, and only what can help is offered. The others have gone, and take up space.
func TestOriginalsThatHaveStayed(t *testing.T) {
	f := startFake(t)
	home := "filebridge --home " + f.home
	all := home + " transfers restore t_1\n"
	retry, back, them := "Try the failed files again with: "+home+" transfers retry t_1\n", "Put the originals back with: "+all, "Put them back with: "+all
	const (
		moved = "Moved to c_2:archive: 2\n"
		there = inBin + "The originals there take up 126 MB."
	)
	free := inBin + takesUp + "Delete them for good with: " + home + " trash empty --transfer t_1\n"
	look := there + " Look at them before you delete them for good. The reasons are in: " + home + " trash --transfer t_1\n"
	one := "To put back only what somebody has to look at, use: " + home + " trash restore e_2\nPut all originals back with: " + all
	a, b := movedAway("e_1", "docs", "a", wire.File), movedAway("e_2", "docs", "b", wire.Folder)
	odd := lookedAt(b, true, wire.CodeRemoteUnreachable, "nobody could look at it")
	half := b // somebody has chosen it, and a part of it is gone
	half.Incomplete = true
	canHelp := stayed("docs/b", wire.CodeCannotMove, "it has a link in it. Take it out of the folder, and try again")
	canHelp.Error.Retryable = true
	inTrash := func(code wire.Code) wire.TransferItem {
		item := stayed("docs/b", code, "it went to the trash, but")
		item.Trashed = &wire.Location{Connection: b.Connection, Path: b.Place}
		return item
	}
	full := stayed("docs/b/x.bin", wire.CodeRemoteError, "the disk of the target is full")
	damaged := stayed("docs/b/x.bin", wire.CodeChanged, "it is not the copy that was verified")
	damaged.Target = &wire.Location{Connection: "c_2", Path: "archive/b/x.bin"}
	for name, test := range map[string]struct {
		failed []wire.TransferItem
		files  int64 // of failed, the others are originals
		done   int64
		trash  []wire.TrashEntry
		want   string // after the reasons
	}{
		"a file and its folder":      {[]wire.TransferItem{full, stayed("docs/b", wire.CodeNotCopied, "1 of the 40 files was not copied")}, 1, 1, []wire.TrashEntry{a}, moved + there + "\n" + retry + back},
		"a file that is damaged":     {[]wire.TransferItem{damaged, stayed("docs/b", wire.CodeNotCopied, "1 of the 40 files was not copied")}, 1, 1, []wire.TrashEntry{a}, moved + there + "\n" + retry + back},
		"the copy is not there":      {[]wire.TransferItem{stayed("docs/b", wire.CodeNotCopied, "2 files are not at the target any more")}, 0, 1, []wire.TrashEntry{a}, moved + there + "\n" + retry + back},
		"it was changed":             {[]wire.TransferItem{stayed("docs/b", wire.CodeChanged, "it was changed since")}, 0, 1, []wire.TrashEntry{a}, moved + there + "\n" + them},
		"it cannot go":               {[]wire.TransferItem{stayed("docs/b", wire.CodeCannotMove, "the marker is gone")}, 0, 1, []wire.TrashEntry{a}, moved + there + "\n" + them},
		"nobody could look at it":    {[]wire.TransferItem{inTrash(wire.CodeRemoteUnreachable)}, 0, 1, []wire.TrashEntry{odd, a}, moved + look + retry + one},
		"in the trash, but changed":  {[]wire.TransferItem{inTrash(wire.CodeChanged)}, 0, 1, []wire.TrashEntry{odd, a}, moved + look + one},
		"a part of it is deleted":    {[]wire.TransferItem{inTrash(wire.CodeChanged)}, 0, 1, []wire.TrashEntry{half, a}, moved + there + "\n" + them},
		"the only one is":            {[]wire.TransferItem{inTrash(wire.CodeChanged)}, 0, 0, []wire.TrashEntry{odd}, look + them},
		"nothing has gone":           {[]wire.TransferItem{stayed("docs/b", wire.CodeChanged, "it was changed")}, 0, 0, nil, ""},
		"refused before the copy":    {[]wire.TransferItem{stayed("docs/b", wire.CodeCannotMove, "it has a link in it")}, 1, 1, []wire.TrashEntry{a}, moved + free + them},
		"refused, but not for ever":  {[]wire.TransferItem{canHelp}, 1, 1, []wire.TrashEntry{a}, moved + free + retry + back},
		"the only one, not for ever": {[]wire.TransferItem{canHelp}, 1, 0, nil, retry},
		"unreadable before the copy": {[]wire.TransferItem{stayed("docs/b", wire.CodeRemoteDenied, "it cannot be read")}, 1, 1, []wire.TrashEntry{a}, moved + free + retry + back},
		"all is back already":        {[]wire.TransferItem{stayed("docs/b", wire.CodeCannotMove, "it has a link in it")}, 1, 1, nil, moved},
	} {
		end := between(wire.TransferFinished, 120-test.files, 2*test.done)
		end.Files.Failed, end.Originals.Failed = test.files, int64(len(test.failed))-test.files
		end.InTrash, end.Originals.Bytes = int64(len(test.trash)), 120<<20
		f.queue.set(end)
		f.queue.pages = map[string]wire.TransferItems{"failed": {Items: test.failed}}
		f.queue.trash = map[string]wire.Trash{" of t_1": {Entries: test.trash}}
		want := ""
		for _, item := range test.failed {
			want += "failed: " + printPlace(item.Source) + ": " + item.Error.Message + "\n"
		}
		r := f.run(t, "", "mv", "c_1:docs/a", "c_1:docs/b", "c_1:docs/c", "c_2:archive")
		if r.code != exitError || r.out != want+test.want {
			t.Errorf("%s: got %d\n%s\nwant\n%s", name, r.code, r.out, want+test.want)
		}
		contains(t, name, r.errOut, "filebridge: not everything was moved\n", "!rename")
		if name == "a file that is damaged" { // another try would leave it as it is, if the move leaves out what exists already
			end.OnConflict = wire.Skip
			f.queue.set(end)
			contains(t, name, f.run(t, "", "transfers", "t_1").out, "!transfers retry", them)
			end.OnConflict = wire.KeepBoth
			f.queue.set(end)
		}

		// Whoever looks later reads the same.
		r = f.run(t, "", "transfers", "t_1")
		next := strings.TrimPrefix(test.want, moved)
		if r.code != exitOK || !strings.HasPrefix(r.out, want+"From: ") || !strings.HasSuffix(r.out, " failed\n"+next) {
			t.Errorf("%s, later: got %d\n%s\nwant at its end\n%s", name, r.code, r.out, next)
		}
	}
}

func TestExitCodesOfMovesToAnotherConnection(t *testing.T) {
	f := startFake(t)
	const finished, cancelled = wire.TransferFinished, wire.TransferCancelled
	for name, test := range map[string]struct {
		state      wire.TransferState
		files      wire.FileCounts
		originals  wire.Originals
		onConflict string
		want       int
	}{
		"everything":                    {finished, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 2, Done: 2}, wire.KeepBoth, exitOK},
		"empty folders":                 {finished, wire.FileCounts{}, wire.Originals{Total: 2, Done: 2}, wire.KeepBoth, exitOK},
		"empty folders that stay":       {finished, wire.FileCounts{}, wire.Originals{Total: 2, Done: 1, Failed: 1}, wire.KeepBoth, exitError},
		"all copied, one has stayed":    {finished, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 2, Done: 1, Failed: 1}, wire.KeepBoth, exitError},
		"all copied, all have stayed":   {finished, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 2, Failed: 2}, wire.Skip, exitError},
		"all copied, one is not known":  {finished, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 2, Done: 1}, wire.Skip, exitError},
		"one was refused":               {finished, wire.FileCounts{Total: 5, Done: 4, Failed: 1}, wire.Originals{Total: 2, Done: 1}, wire.KeepBoth, exitError},
		"one was left out":              {finished, wire.FileCounts{Total: 5, Done: 4, Skipped: 1}, wire.Originals{Total: 2, Done: 1}, wire.Skip, exitSkipped},
		"all were left out":             {finished, wire.FileCounts{Total: 1, Skipped: 1}, wire.Originals{Total: 1}, wire.Skip, exitSkipped},
		"left out, and one has stayed":  {finished, wire.FileCounts{Total: 5, Done: 4, Skipped: 1}, wire.Originals{Total: 3, Done: 1, Failed: 1}, wire.Skip, exitError},
		"a part was left out":           {finished, wire.FileCounts{Total: 5, Done: 4, Skipped: 1}, wire.Originals{Total: 2, Done: 1, Failed: 1}, wire.Skip, exitError},
		"left out, one is not known":    {finished, wire.FileCounts{Total: 5, Done: 4, Skipped: 1}, wire.Originals{Total: 3, Done: 1}, wire.Skip, exitError},
		"left out, nobody has asked":    {finished, wire.FileCounts{Total: 5, Done: 4, Skipped: 1}, wire.Originals{Total: 2, Done: 1}, wire.KeepBoth, exitError},
		"left out, and one has failed":  {finished, wire.FileCounts{Total: 5, Done: 3, Skipped: 1, Failed: 1}, wire.Originals{Total: 3, Done: 1}, wire.Skip, exitError},
		"cancelled":                     {cancelled, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 2, Done: 1}, wire.KeepBoth, exitError},
		"cancelled at the last moment":  {cancelled, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 2, Done: 2}, wire.KeepBoth, exitError},
		"cancelled, all left out":       {cancelled, wire.FileCounts{Total: 1, Skipped: 1}, wire.Originals{Total: 1}, wire.Skip, exitError},
		"after another try, everything": {finished, wire.FileCounts{Total: 5, Done: 5}, wire.Originals{Total: 3, Done: 3}, wire.Skip, exitOK},
	} {
		end := between(test.state, 0, 0)
		end.Files, end.Originals, end.OnConflict = test.files, &test.originals, test.onConflict
		f.queue.set(end)
		for _, args := range [][]string{{"mv", "c_1:docs", "c_2:archive"}, {"mv", "c_1:docs", "c_2:archive", "--json"}} {
			r := f.run(t, "", args...)
			allGone := test.want == exitError && test.originals.Done == test.originals.Total
			if r.code != test.want || strings.Contains(r.errOut, "nothing has failed, but 1 thing was skipped") != (test.want == exitSkipped) || strings.Contains(r.errOut, "not everything was moved") != (test.want == exitError && !allGone) ||
				strings.Contains(r.errOut, "filebridge: the transfer was cancelled, but everything had gone by then\n") != allGone {
				t.Errorf("%s, %q: got %+v, want the code %d", name, args, r, test.want)
			}
		}
	}
}

// How the space gets free depends on the server that has the originals.
func TestHowToDeleteOriginals(t *testing.T) {
	const (
		surely, begin = "Delete them for good with: ", "To free that space, begin with: "
		looks         = "it looks at them once more, and then says what to delete "
	)
	file, folder := movedAway("e_1", "docs", "a", wire.File), movedAway("e_2", "docs", "b", wire.Folder)
	unknown := movedAway("e_3", "docs", "c", "")
	unknown.Kind = nil
	f := startFake(t)
	empty := "filebridge --home " + f.home + " trash empty --transfer t_1\n"
	// Nobody is told to delete by hand before filebridge has looked at them once more.
	perhaps := surely + empty + "If filebridge cannot do that on this server, " + looks + "there.\n"
	not := begin + empty + "filebridge cannot delete them for good there. I" + looks[1:] + "on the server itself.\n"
	// After that, it can only be done by hand.
	byHand := func(names ...string) string {
		text := "filebridge cannot delete them for good there. Delete exactly this on the server itself, and nothing beside it:\n"
		for _, name := range names {
			text += "  c_1:docs/" + movedBin + "/" + name + "\n"
		}
		return text
	}
	forget := func(ids string) string {
		return "Once that is done, take them off the list with: filebridge --home " + f.home + " trash forget " + ids + "\n"
	}
	tried := func(e wire.TrashEntry) wire.TrashEntry {
		return lookedAt(e, false, wire.CodeCannotErase, "delete it on the server itself")
	}
	for name, test := range map[string]struct {
		typ     string
		entries []wire.TrashEntry
		want    string
	}{
		"sftp":                         {"sftp", []wire.TrashEntry{folder}, surely + empty},
		"smb":                          {"smb", []wire.TrashEntry{folder}, surely + empty},
		"another folder of here":       {"local", []wire.TrashEntry{folder}, surely + empty},
		"ftp":                          {"ftp", []wire.TrashEntry{file}, perhaps},
		"webdav":                       {"webdav", []wire.TrashEntry{file}, perhaps},
		"webdav, a folder":             {"webdav", []wire.TrashEntry{file, folder}, not},
		"webdav, nobody knows":         {"webdav", []wire.TrashEntry{file, unknown}, not},
		"an online service":            {"drive", []wire.TrashEntry{file}, not},
		"a connection around another":  {"crypt", []wire.TrashEntry{file}, not},
		"older things in one":          {"webdav", []wire.TrashEntry{file, holding(folder, 2)}, not},
		"webdav, after a try":          {"webdav", []wire.TrashEntry{tried(file)}, byHand("a") + forget("e_1")},
		"ftp, after a try":             {"ftp", []wire.TrashEntry{tried(file), tried(folder)}, byHand("a", "b") + forget("e_1 e_2")},
		"after a try of one":           {"webdav", []wire.TrashEntry{tried(folder), file}, not},
		"after a try, older things":    {"webdav", []wire.TrashEntry{tried(file), holding(tried(folder), 2)}, byHand("a", "b") + "That also deletes 2 things that were in the trash before and were not copied.\n" + forget("e_1 e_2")},
		"after a try, an older thing":  {"drive", []wire.TrashEntry{holding(tried(folder), 1), tried(file)}, byHand("b", "a") + "That also deletes 1 thing that was in the trash before and was not copied.\n" + forget("e_2 e_1")},
		"a question will say it":       {"sftp", []wire.TrashEntry{holding(folder, 2)}, surely + empty},
		"an engine that says no types": {"", []wire.TrashEntry{file}, surely + empty}, // the fake one has sftp then
	} {
		f.typ = test.typ
		f.queue.set(between(wire.TransferFinished, 120, 3))
		f.queue.trash = map[string]wire.Trash{" of t_1": {Entries: test.entries}}
		if r := f.run(t, "", "mv", "c_1:docs/a", "c_2:archive"); r.code != exitOK || !strings.Contains(r.out, inBin+takesUp+test.want+"Put them back with: ") {
			t.Errorf("%s: got %d\n%s\nwant\n%s", name, r.code, r.out, test.want)
		}
	}

	// The end of a move must not look like a failure because of that.
	f.typ, f.lost = "drive", wire.Errorf(wire.CodeNotFound, "no such connection")
	f.queue.trash[" of t_1"] = wire.Trash{Entries: []wire.TrashEntry{file}}
	if r := f.run(t, "", "mv", "c_1:docs/a", "c_2:archive"); r.code != exitOK || !strings.Contains(r.out, takesUp+perhaps) {
		t.Errorf("a connection that is gone: %+v", r)
	}
	f.lost = nil
	here := movedAway("e_1", ours("/docs"), "a", wire.Folder)
	here.Connection = wire.LocalID
	f.queue.trash[" of t_1"] = wire.Trash{Entries: []wire.TrashEntry{here}}
	if r := f.run(t, "", "mv", "/docs/a", "c_2:archive"); r.code != exitOK || !strings.Contains(r.out, "In the trash: "+onScreen("/docs")+"/"+movedBin+"\n"+takesUp+surely+empty) {
		t.Errorf("this computer: %+v", r)
	}

	// Things of several folders.
	var many []wire.TrashEntry
	for i := range 11 {
		many = append(many, tried(movedAway(fmt.Sprint("e_", i), fmt.Sprint(i), "a", wire.File)))
	}
	f.queue.trash[" of t_1"] = wire.Trash{Entries: many[:2]}
	r := f.run(t, "", "mv", "c_1:0/a", "c_1:1/a", "c_2:archive")
	contains(t, "two folders", r.out, "In the trash: c_1:0/", "In the trash: c_1:1/", "on the server itself, and nothing beside it:\n  c_1:0/"+movedBin+"/a\n  c_1:1/"+movedBin+"/a\nOnce", "!There is more")
	f.queue.trash[" of t_1"] = wire.Trash{Entries: many[:6]}
	r = f.run(t, "", "mv", "c_1:0/a", "c_1:1/a", "c_2:archive")
	contains(t, "six folders", r.out, "In the trash: c_1:4/", "!In the trash: c_1:5/", "There is more in other folders. See: filebridge --home "+f.home+" trash --transfer t_1\n", "\n  c_1:5/"+movedBin+"/a\nOnce", forget("e_0 e_1 e_2 e_3 e_4 e_5"), "!The IDs")
	f.queue.trash[" of t_1"] = wire.Trash{Entries: many}
	r = f.run(t, "", "transfers", "t_1")
	contains(t, "eleven originals", r.out, "\n  c_1:9/"+movedBin+"/a\n  and 1 more, see: filebridge --home "+f.home+" trash --transfer t_1\n", "!c_1:10/", forget("ID...")+"The IDs are in: filebridge --home "+f.home+" trash --transfer t_1\n")
	here.Problem = many[0].Problem
	f.queue.trash[" of t_1"] = wire.Trash{Entries: []wire.TrashEntry{here}}
	contains(t, "this computer, after a try", f.run(t, "", "transfers", "t_1").out, "Delete exactly this with another program, and nothing beside it:\n  "+onScreen("/docs")+"/"+movedBin+"/a\n", "!server")

	// Nobody has seen in the trash whether this one is what was copied. An erase of everything leaves it, and the
	// advice to delete it by hand could take what only it has.
	unclear := folder
	unclear.Unclear, unclear.Place = true, strings.Replace(unclear.Place, "10084", "10085", 1)
	const look = "Look at them before you delete them for good. The reasons are in: "
	for name, test := range map[string]struct {
		entries []wire.TrashEntry
		want    string
	}{
		"something new":     {[]wire.TrashEntry{file, lookedAt(folder, true, wire.CodeChanged, "it was changed")}, inBin + "The originals there take up 126 MB. " + look},
		"nobody has looked": {[]wire.TrashEntry{file, lookedAt(folder, true, wire.CodeRemoteUnreachable, "no answer")}, inBin + "The originals there take up 126 MB. " + look},
		// It is not known to be in the folder that the list has for it, so that is not named.
		"unclear": {[]wire.TrashEntry{file, unclear}, inBin + "1 of 3 originals is in the trash, and nobody knows whether 1 more is. Look for it at its old place too.\nThe originals there take up 126 MB. " + look},
	} {
		for _, typ := range []string{"sftp", "drive"} {
			end := between(wire.TransferFinished, 120, 3)
			if name == "unclear" {
				end.Originals.Unclear, end.InTrash = 1, 2
			}
			f.queue.set(end)
			f.typ, f.queue.trash[" of t_1"] = typ, wire.Trash{Entries: test.entries}
			r := f.run(t, "", "mv", "c_1:docs/a", "c_2:archive")
			contains(t, name+", "+typ, r.out, test.want+"filebridge --home "+f.home+" trash --transfer t_1\n",
				"To put back only what somebody has to look at, use: filebridge --home "+f.home+" trash restore e_2\nPut all originals back with: ", "!trash empty", "!on the server itself", "!The IDs")
		}
	}

	// Another move has put something into the trash that is inside of one of these by now, and has something new in it. An
	// erase of everything leaves both, and so must somebody who deletes by hand.
	inside := movedAway("e_9", "docs/b", "log", wire.File)
	inside.Transfer, inside.Place = "t_9", folder.Place+"/"+movedBin+"/log"
	inside = lookedAt(inside, true, wire.CodeChanged, "it was changed")
	around := []wire.TrashEntry{file, holding(folder, 1)}
	f.queue.trash[""] = wire.Trash{Entries: append([]wire.TrashEntry{inside}, around...)}
	for typ, entries := range map[string][]wire.TrashEntry{"sftp": around, "webdav": around, "drive": {tried(file), tried(around[1])}} {
		f.typ, f.queue.trash[" of t_1"] = typ, wire.Trash{Entries: entries}
		f.queue.set(between(wire.TransferFinished, 120, 3))
		want := inBin + takesUp + "Something inside of them can be nowhere else. Look at it before you delete them for good:\n  c_1:" + inside.Place + " (it was changed)\n" +
			"If you do not need that, delete them for good with: filebridge --home " + f.home + " trash delete e_1 e_2\nPut them back with: "
		contains(t, "something new inside, "+typ, f.run(t, "", "transfers", "t_1").out, want, "!trash empty", "!on the server itself")
	}

	end := between(wire.TransferFinished, 120, 0)
	end.Originals.Unclear, end.Originals.Failed, end.InTrash = 1, 1, 1
	f.queue.set(end)
	f.queue.trash[" of t_1"] = wire.Trash{Entries: []wire.TrashEntry{unclear}}
	contains(t, "only an unclear one", f.run(t, "", "mv", "c_1:docs/a", "c_2:archive").out,
		"Nobody knows whether 1 of 3 originals is in the trash. Look for it at its old place too.\n"+look, "!In the trash: ", "!take up")

	// A command with ID in it does not work as it is printed.
	for i := range many {
		many[i] = lookedAt(many[i], true, wire.CodeChanged, "it was changed")
	}
	f.queue.set(between(wire.TransferFinished, 120, 3))
	f.queue.trash[" of t_1"] = wire.Trash{Entries: append(many, file)}
	contains(t, "many to look at", f.run(t, "", "transfers", "t_1").out, " trash restore ID...\nThe IDs are in: filebridge --home "+f.home+" trash --transfer t_1\nPut all originals back with: ")
}

func TestInterruptedMoveToAnotherConnection(t *testing.T) {
	const (
		half     = " Files that were only half copied go on where they were, or begin anew if the server cannot do that.\n"
		maybe    = " What the server is doing now may still be finished.\n"
		asKnown  = ", as far as is known." + maybe
		noAnswer = `It is not known yet whether "docs" got to the trash as it was copied. Until then, look for it there and at "docs".`
	)
	for name, test := range map[string]struct {
		files, failed, originals, inTrash int64
		warning                           string
		want                              string
	}{
		"during the copy":               {40, 0, 0, 0, "", "The originals are all where they were." + half},
		"right after the copy":          {120, 0, 0, 0, "", "The originals are all where they were" + asKnown},
		"one has gone":                  {115, 5, 1, 1, "", "1 of 3 originals is in the trash, the others are where they were" + asKnown},
		"two have":                      {120, 0, 2, 2, "", "2 of 3 originals are in the trash, the others are where they were" + asKnown},
		"one has something new in it":   {120, 0, 1, 2, "", "2 of 3 originals are in the trash, the others are where they were" + asKnown},
		"another try, one was there":    {40, 0, 1, 1, "", "1 of 3 originals is in the trash, the others are where they were." + half},
		"one is deleted for good":       {120, 0, 1, 0, "", "1 of 3 originals went to the trash, and nothing of that is left to put back. The others are where they were" + asKnown},
		"one of two is":                 {40, 0, 2, 1, "", "1 of 3 originals is in the trash. Others went there too, and nothing of these is left to put back. The rest is where it was." + half},
		"the last one was on its way":   {120, 0, 3, 3, "", "3 of 3 originals are in the trash.\n"},
		"nothing copied, all have gone": {0, 120, 0, 0, "", "The originals are all where they were" + asKnown},
		"a new name":                    {120, 0, 0, 0, `"b" exists already, so the new one is "b (2)".`, "The originals are all where they were" + asKnown},
		"no answer for the first one":   {120, 0, 0, 0, noAnswer, "It is not known yet where all of the originals are." + maybe},
		"no answer for the second one":  {120, 0, 1, 1, noAnswer, "1 of 3 originals is in the trash. It is not known yet where all of the others are." + maybe},
	} {
		f := startFake(t)
		paused := between(wire.TransferPaused, test.files, test.originals)
		paused.Files.Failed, paused.InTrash = test.failed, test.inTrash
		if test.warning != "" {
			paused.Warnings = []string{test.warning}
		}
		f.queue.set(between(wire.TransferActive, 40, 0), paused)
		f.queue.trash = map[string]wire.Trash{" of t_1": {Entries: []wire.TrashEntry{movedAway("e_1", "docs", "a", wire.File)}}}
		r := f.interrupt(t, "mv", "c_1:docs", "c_2:archive")
		if r.code != exitError || !f.queue.called("pause t_1") || !strings.Contains(r.errOut, " transfers cancel t_1\n"+test.want) {
			t.Errorf("%s: got %+v, want %s", name, r, test.want)
		}
		contains(t, name, r.errOut, "The transfer is paused", "transfers resume t_1\n", "interrupted", "!new place")
		if test.warning != "" {
			contains(t, name, r.errOut, "Warning: "+test.warning+"\n")
		}
		// Nobody can put them back before the end, and nobody shall delete them for good in the middle of a move.
		contains(t, name, r.out, "t_1: paused, ", "!still take up", "!trash empty")
		if test.inTrash > 0 {
			contains(t, name, r.out, "To put the originals back, first end the transfer with: ", "Then put them back with: ")
		} else {
			contains(t, name, r.out, "!back")
		}
	}

	// Somebody has cancelled it in the web screens. An original can still be on its way, so nobody gets the advice to
	// delete the folder in which it arrives.
	f := startFake(t)
	f.typ = "drive"
	f.queue.set(between(wire.TransferCancelled, 120, 1))
	f.queue.trash = map[string]wire.Trash{" of t_1": {Entries: []wire.TrashEntry{movedAway("e_1", "docs", "a", wire.File)}}}
	r := f.run(t, "", "mv", "c_1:docs", "c_2:archive")
	contains(t, "cancelled", r.out, "Moved to c_2:archive: 1\nPut the originals back with: ", "!delete")
	if r.code != exitError {
		t.Errorf("cancelled: %+v", r)
	}

	// The reason of one that has something new in it says to put that back, and here that does not depend on the others.
	end, late := between(wire.TransferCancelled, 120, 1), movedAway("e_2", "docs", "b", wire.Folder)
	end.InTrash, end.Originals.Failed = 2, 1
	failed := stayed("docs/b", wire.CodeChanged, "it went to the trash, but")
	failed.Trashed = &wire.Location{Connection: late.Connection, Path: late.Place}
	late = lookedAt(late, true, wire.CodeChanged, "it went to the trash, but")
	f.queue.set(end)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{failed}}}
	f.queue.trash = map[string]wire.Trash{" of t_1": {Entries: []wire.TrashEntry{late, movedAway("e_1", "docs", "a", wire.File)}}}
	r = f.run(t, "", "mv", "c_1:docs", "c_2:archive")
	contains(t, "cancelled, with a problem", r.out, "Moved to c_2:archive: 1\nTo put back only what somebody has to look at, use: ", " trash restore e_2\nPut all originals back with: ", "!delete")
}

// Whoever pauses or cancels a move reads where the originals are, and what nobody knows yet of them.
func TestPausedAndCancelledMoves(t *testing.T) {
	const noAnswer = `It is not known yet whether "docs" got to the trash as it was copied.`
	with := func(state wire.TransferState, files, originals int64, warnings ...string) wire.Transfer {
		end := between(state, files, originals)
		end.Warnings = warnings
		return end
	}
	const paused, cancelled, late = wire.TransferPaused, wire.TransferCancelled, " What the server is doing now may still be finished."
	// The list of the trash has these, and nobody knows whether they are there.
	unclear := func(end wire.Transfer, n int64) wire.Transfer {
		end.Originals.Unclear, end.InTrash = n, end.InTrash+n
		return end
	}
	left := func(end wire.Transfer, n int64) wire.Transfer {
		end.InTrash -= n
		return end
	}
	f := startFake(t)
	for _, test := range []struct {
		action  string
		answer  wire.Transfer
		want    string // after the numbers
		warning string
	}{
		{"cancel", with(cancelled, 120, 1, noAnswer), "1 of 3 originals is in the trash. It is not known yet where all of the others are." + late + "\n", noAnswer},
		{"pause", with(paused, 120, 0, noAnswer), "It is not known yet where all of the originals are." + late + "\n", noAnswer},
		{"cancel", with(cancelled, 120, 1), "1 of 3 originals is in the trash, the others are where they were, as far as is known." + late + "\n", ""},
		{"cancel", with(cancelled, 40, 0), "The originals are all where they were.\n", ""},
		{"cancel", unclear(with(cancelled, 120, 1), 1), "1 of 3 originals is in the trash, and nobody knows whether 1 more is. Look for it at its old place too. The others are where they were, as far as is known." + late + "\n", ""},
		{"cancel", unclear(with(cancelled, 120, 1), 2), "1 of 3 originals is in the trash, and nobody knows whether 2 more are. Look for them at their old place too.\n", ""},
		{"pause", unclear(with(paused, 120, 0), 1), "Nobody knows whether 1 of 3 originals is in the trash. Look for it at its old place too. The others are where they were, as far as is known." + late + "\n", ""},
		{"pause", unclear(with(paused, 120, 0, noAnswer), 1), "Nobody knows whether 1 of 3 originals is in the trash. Look for it at its old place too. It is not known yet where all of the others are." + late + "\n", noAnswer},
		{"pause", unclear(with(paused, 40, 0), 3), "Nobody knows whether 3 of 3 originals are in the trash. Look for them at their old place too. Files that were only half copied go on where they were, or begin anew if the server cannot do that.\n", ""},
		{"pause", with(paused, 40, 0), "The originals are all where they were. Files that were only half copied go on where they were, or begin anew if the server cannot do that.\n", ""},
		{"cancel", with(wire.TransferFinished, 120, 3), "", ""}, // it had ended before
		// Somebody has put them back, or deleted them for good.
		{"cancel", left(with(cancelled, 120, 3), 3), "3 of 3 originals went to the trash, and nothing of that is left to put back.\n", ""},
		{"cancel", left(with(cancelled, 120, 3), 1), "2 of 3 originals are in the trash. Others went there too, and nothing of these is left to put back.\n", ""},
		{"pause", left(with(paused, 120, 1), 1), "1 of 3 originals went to the trash, and nothing of that is left to put back. The others are where they were, as far as is known." + late + "\n", ""},
		{"pause", left(with(paused, 120, 1, noAnswer), 1), "1 of 3 originals went to the trash, and nothing of that is left to put back. It is not known yet where all of the others are." + late + "\n", noAnswer},
		{"pause", unclear(left(with(paused, 120, 1), 1), 1), "Nobody knows whether 1 of 3 originals is in the trash. Look for it at its old place too. Others went there too, and nothing of these is left to put back. The rest is where it was, as far as is known." + late + "\n", ""},
		{"resume", with(wire.TransferActive, 120, 1, "something old"), "", ""},
		{"resume", with(wire.TransferWaiting, 120, 0, noAnswer), "", noAnswer}, // the target can be away for days
	} {
		f.queue.set(test.answer)
		r := f.run(t, "", "transfers", test.action, "t_1")
		want := "t_1: " + describeTransfer(test.answer) + "\n" + test.want
		if test.warning != "" {
			test.warning = "Warning: " + test.warning + "\n"
		}
		if r.code != exitOK || r.out != want || r.errOut != test.warning {
			t.Errorf("%s: got %+v\nwant %s%s", test.action, r, want, test.warning)
		}
	}

	// A copy and a deletion have warnings too, but no originals.
	unfinished := transferIn(cancelled, 5)
	unfinished.Warnings = []string{"An unfinished copy may still be at the target."}
	f.queue.set(unfinished)
	r := f.run(t, "", "transfers", "cancel", "t_1")
	contains(t, "a copy", r.out+r.errOut, "Warning: An unfinished copy may still be at the target.\n", "!original")
}

// Another try does nothing after a cancellation, so nobody offers it. What has gone can come back all the same.
func TestNoSecondTryAfterACancellation(t *testing.T) {
	f := startFake(t)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{stayed("docs/b", wire.CodeRemoteUnreachable, "no answer")}}}
	for state, isOffered := range map[wire.TransferState]bool{wire.TransferCancelled: false, wire.TransferFinished: true} {
		move, copied := between(state, 120, 1), transferIn(state, 5)
		move.Originals.Failed, copied.Files.Failed = 1, 1
		for _, end := range []wire.Transfer{move, copied} {
			f.queue.set(end)
			r := f.run(t, "", "transfers", "t_1")
			if r.code != exitOK || strings.Contains(r.out, "transfers retry") != isOffered || strings.Contains(r.out, "transfers restore t_1\n") != (end.Originals != nil) {
				t.Errorf("%s, %s: %+v", end.Operation, state, r)
			}
		}
	}
}

// What the move has warned of can be the only version of something, and this is the last moment to look for it.
func TestWarningsOfTheMoveBeforeItsOriginalsGo(t *testing.T) {
	const warning = `"docs" went to the trash with a trash in it that was there already. What is in that was not copied.`
	f := startFake(t)
	totals := &wire.TrashTotals{Things: 1, Bytes: 2048, Seen: "9-1"}
	page := wire.Trash{Entries: []wire.TrashEntry{movedAway("e_1", "docs", "a", wire.Folder)}, Totals: totals}
	replaced := page
	replaced.Entries, replaced.Totals = nil, &wire.TrashTotals{Things: 1, Replaced: 1, Seen: "9-1"}
	f.queue.trash = map[string]wire.Trash{"": page, "c_1": page, "c_9": page, " of t_1": page, " of t_2": {Totals: totals}, " deleted": page, " replaced": replaced}
	move := between(wire.TransferFinished, 120, 1)
	move.Warnings = []string{warning}
	for args, isSaid := range map[string]bool{
		"--transfer t_1": true, "": true, "c_1": true, "--deleted": true, "--older-than 1h": true,
		"--transfer t_2": false, "c_9": false, "--replaced": false, "--older-than 9999d": false,
	} {
		f.queue.set(move)
		r := f.run(t, "", append([]string{"trash", "empty", "--yes", "--detach"}, strings.Fields(args)...)...)
		if want := "Warning of the move t_1: " + warning + "\nThis deletes 1 "; r.code != exitOK || strings.HasPrefix(r.errOut, want) != isSaid || !isSaid && strings.Contains(r.errOut, "Warning") {
			t.Errorf("%q: got %+v, want the warning: %t", args, r, isSaid)
		}
	}

	// All of its originals are back or gone, or it is no such move.
	move.InTrash = 0
	delete := taking(wire.OperationDelete, wire.TransferFinished, 3)
	delete.Warnings = move.Warnings
	for _, other := range []wire.Transfer{move, delete} {
		f.queue.set(other)
		if r := f.run(t, "", "trash", "empty", "--yes", "--detach"); r.code != exitOK || strings.Contains(r.errOut, "Warning") {
			t.Errorf("got %+v", r)
		}
	}

	// Nothing goes if nobody can say whether there is a warning.
	f.queue.erases, f.queue.fail = nil, map[string]error{"list": wire.Errorf(wire.CodeInternal, "the list cannot be read")}
	if r := f.run(t, "", "trash", "empty", "--yes"); r.code != exitError || f.queue.erases != nil {
		t.Errorf("got %+v, sent %+v", r, f.queue.erases)
	}
}

// A cancelled move can still have an original on its way. Nobody can give it up once more.
func TestNoAdviceToCancelTwice(t *testing.T) {
	f := startFake(t)
	f.queue.trash = map[string]wire.Trash{" of t_1": {Totals: &wire.TrashTotals{Left: 1, Seen: "0-0"}}}
	f.queue.refuse = func() error {
		return &wire.Error{Code: wire.CodeInUse, Message: "it is still on its way", Details: &wire.Details{Transfer: "t_1"}}
	}
	for state, isOffered := range map[wire.TransferState]bool{wire.TransferCancelled: false, wire.TransferPaused: true} {
		f.queue.set(between(state, 120, 0))
		r := f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_1")
		if r.code != exitSkipped || !strings.Contains(r.errOut, "\nThe transfer: ") || strings.Contains(r.errOut, "transfers cancel t_1") != isOffered {
			t.Errorf("%s: got %+v", state, r)
		}
	}
}

// The advice about a new name is for a move within one connection. To another one, nothing can get a new name.
func TestNoAdviceToRenameBetweenConnections(t *testing.T) {
	f := startFake(t)
	end := between(wire.TransferFinished, 0, 0)
	end.Sources, end.Files, end.Originals = end.Sources[:1], wire.FileCounts{Total: 1, Failed: 1}, &wire.Originals{Total: 1}
	f.queue.set(end)
	failed := stayed("docs", wire.CodePathNotFound, "the target folder does not exist")
	failed.Error.Details = &wire.Details{Field: "target"}
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{failed}}}
	if r := f.run(t, "", "mv", "c_1:docs", "c_2:documents"); r.code != exitError || strings.Contains(r.errOut, "rename") {
		t.Errorf("got %+v", r)
	}
}

func TestDescribeMoveToAnotherConnection(t *testing.T) {
	with := func(t wire.Transfer, change func(t *wire.Transfer)) wire.Transfer {
		change(&t)
		return t
	}
	const active, waiting, paused = wire.TransferActive, wire.TransferWaiting, wire.TransferPaused
	missing := func(t *wire.Transfer) { t.Files.Skipped, t.Files.Failed = 1, 4 }
	away := func(t *wire.Transfer) {
		t.Reason = &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "the server cannot be reached"}
	}
	for want, transfer := range map[string]wire.Transfer{
		"active, not all folders read yet, 120 files with 126 MB so far":                                   with(between(active, 0, 0), func(t *wire.Transfer) { t.Scanned = false }),
		"33%, 40 of 120 files copied, 41.9 MB of 126 MB, 2.05 kB/s":                                        with(between(active, 40, 0), func(t *wire.Transfer) { t.Speed = 2048 }),
		"99%, 119 of 120 files copied, 126 MB of 126 MB":                                                   with(between(active, 119, 0), func(t *wire.Transfer) { t.Bytes.Done = t.Bytes.Total }),
		"waiting: the server cannot be reached, 40 of 120 files copied, 41.9 MB of 126 MB":                 with(between(waiting, 40, 0), away),
		"all 120 files copied, looking at the originals once more":                                         between(active, 120, 0),
		"115 of 120 files copied, 5 were not, looking at the originals once more":                          with(between(active, 115, 0), missing),
		"115 of 120 files copied, 5 were not, 1 of 3 originals moved to the trash":                         with(between(active, 115, 1), missing),
		"waiting: the server cannot be reached, all 120 files copied, 1 of 3 originals moved to the trash": with(between(waiting, 120, 1), away),
		"paused, all 120 files copied, 0 of 3 originals moved to the trash":                                between(paused, 120, 0),
		"all 120 files copied, 1 of 3 originals moved to the trash, 1 failed":                              with(between(active, 120, 1), func(t *wire.Transfer) { t.Originals.Failed = 1 }),
		"all 120 files copied, 0 of 3 originals moved to the trash, 1 failed":                              with(between(active, 120, 0), func(t *wire.Transfer) { t.Originals.Failed = 1 }),
		"119 of 120 files copied, 1 was not, 2 of 3 originals moved to the trash":                          with(between(active, 119, 2), func(t *wire.Transfer) { t.Files.Failed = 1 }),
		"1 file copied, looking at the originals once more":                                                with(between(active, 0, 0), func(t *wire.Transfer) { t.Files = wire.FileCounts{Total: 1, Done: 1} }),
		"looking at the originals once more":                                                               with(between(active, 0, 0), func(t *wire.Transfer) { t.Files = wire.FileCounts{} }),
		"waiting: the server cannot be reached, all 120 files copied, 0 of 3 originals moved to the trash, as far as is known": with(between(waiting, 120, 0), func(t *wire.Transfer) {
			away(t)
			t.Warnings = []string{`It is not known yet whether "docs" got to the trash as it was copied.`}
		}),
		"paused, all 120 files copied, 1 of 3 originals moved to the trash, as far as is known, 1 failed":               with(between(paused, 120, 1), func(t *wire.Transfer) { t.Originals.Failed, t.Originals.Unclear = 1, 1 }),
		"cancelled, 40 of 120 files copied, 41.9 MB of 126 MB, 0 of 3 originals moved to the trash":                     between(wire.TransferCancelled, 40, 0),
		"finished, 118 of 120 files copied, 124 MB of 126 MB, 1 of 3 originals moved to the trash, 2 failed":            with(between(wire.TransferFinished, 118, 1), func(t *wire.Transfer) { t.Files.Failed, t.Originals.Failed = 1, 1; t.Files.Done = 118 }),
		"finished, 120 of 120 files copied, 126 MB of 126 MB, 1 of 3 originals moved to the trash, 1 skipped, 2 failed": with(between(wire.TransferFinished, 120, 1), func(t *wire.Transfer) { t.Files.Skipped, t.Originals.Failed = 1, 2 }),
	} {
		if got := describeTransfer(transfer); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}

	if got := describeTransfer(wire.Transfer{State: active, Operation: wire.OperationMove, Originals: &wire.Originals{Total: 3}}); got != "active, not all folders read yet, 0 files with 0 B so far" {
		t.Errorf("at the start: %s", got)
	}

	// The list of transfers has the size of what is copied, and counts the originals that have failed.
	f := startFake(t)
	f.queue.set(with(between(wire.TransferFinished, 119, 2), func(t *wire.Transfer) { t.Files.Failed, t.Originals.Failed = 1, 1 }))
	contains(t, "the list", f.run(t, "", "transfers").out, "t_1  move  finished, 2 failed  119/120  126 MB  ", "c_1:docs and 2 more  c_2:archive\n")
}

func TestCopiesStayAfterARestore(t *testing.T) {
	f := startFake(t)
	back := taking(wire.OperationRestore, wire.TransferFinished, 3)
	back.ID = "t_2"
	f.queue.set(back, back, between(wire.TransferFinished, 120, 3))
	if r := f.run(t, "", "transfers", "restore", "t_1"); r.code != exitOK || r.out != "Put back: 3\nThe copies stay at c_2:archive\n" || f.queue.calls[len(f.queue.calls)-1] != "get t_1" {
		t.Errorf("got %+v after the calls %q", r, f.queue.calls)
	}

	// One has not come back.
	back.Files.Done, back.Files.Failed = 2, 1
	f.queue.set(back, back, between(wire.TransferFinished, 120, 3))
	r := f.run(t, "", "transfers", "restore", "t_1")
	if r.code != exitError || !strings.HasSuffix(r.out, "\nThe copies stay at c_2:archive\n") {
		t.Errorf("got %+v", r)
	}

	// Nothing has begun, or nobody knows the end.
	f.queue.set(between(wire.TransferFinished, 120, 3))
	f.queue.fail = map[string]error{"restore t_1": wire.Errorf(wire.CodeInUse, "the move has not ended")}
	if r := f.run(t, "", "transfers", "restore", "t_1"); r.code != exitError || r.out != "" {
		t.Errorf("refused: %+v", r)
	}
	f.queue.fail = nil
	for _, option := range []string{"--detach", "--json"} {
		if r := f.run(t, "", "transfers", "restore", "t_1", option); r.code != exitOK || strings.Contains(r.out, "The copies") {
			t.Errorf("%s: %+v", option, r)
		}
	}
	// Elsewhere there is no copy.
	back.Files = wire.FileCounts{Total: 3, Done: 3}
	for _, operation := range []wire.Operation{wire.OperationDelete, wire.OperationMove} {
		f.queue.set(back, back, taking(operation, wire.TransferFinished, 3))
		if r := f.run(t, "", "transfers", "restore", "t_1"); r.code != exitOK || r.out != "Put back: 3\n" {
			t.Errorf("a %s: %+v", operation, r)
		}
	}
}

func TestOriginalsInTheTrash(t *testing.T) {
	f := startFake(t)
	one := movedAway("e_1", "docs", "a", wire.Folder)
	changed := &wire.ErrorPayload{Code: wire.CodeChanged, Message: `"a" went to the trash, but "a/x" was written at the last moment`}
	for want, change := range map[string]func(e *wire.TrashEntry){
		" (its copy went to c_2:archive/a)":                                     func(*wire.TrashEntry) {},
		" (its copy went to " + onScreen("/srv/a") + ")":                        func(e *wire.TrashEntry) { e.MovedTo = &wire.Location{Connection: wire.LocalID, Path: ours("/srv/a")} },
		" (" + changed.Message + ")":                                            func(e *wire.TrashEntry) { e.Unproven, e.Problem = true, changed },
		" (on its way back; its copy went to c_2:archive/a)":                    func(e *wire.TrashEntry) { e.Restoring = true },
		" (1 more thing of this list is inside of it; " + changed.Message + ")": func(e *wire.TrashEntry) { e.Holds, e.Unproven, e.Problem = 1, true, changed },
		" (a part of it can be gone, so it can only be deleted for good; its copy went to c_2:archive/a; the last try has failed: " + changed.Message + ")": func(e *wire.TrashEntry) { e.Incomplete, e.Problem = true, changed },
		" (its copy went to c_2:archive/a; the last try has failed: no right)": func(e *wire.TrashEntry) {
			e.Problem = &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "no right"}
		},
	} {
		e := one
		change(&e)
		f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{e}}}
		if r := f.run(t, "", "trash"); r.code != exitOK || !strings.Contains(r.out, "\ne_1  moved  ") || !strings.HasSuffix(r.out, "c_1:docs/"+movedBin+"/a"+want+"\n") {
			t.Errorf("want %s, got %+v", want, r)
		}
	}
	// Something that was deleted has no copy, so its problem is that of the last try.
	deleted := binned("e_2", "b", wire.File, nil)
	deleted.Problem = changed
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{deleted}}}
	contains(t, "deleted", f.run(t, "", "trash").out, "e_2  deleted  ", "(the last try has failed: ", "!copy")
}

// The look and the erase have the same filter, and nothing of another transfer goes.
func TestTrashOfOneTransfer(t *testing.T) {
	f := startFake(t)
	f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
	mine, gone, other := movedAway("e_1", "docs", "a", wire.Folder), movedAway("e_2", "docs", "b", wire.File), binned("e_3", "c", wire.File, nil)
	gone.Transfer, other.Transfer = "", "t_9" // that of the second one is off the list
	totals := &wire.TrashTotals{Things: 2, Bytes: 48 << 30, Seen: "9-2"}
	f.queue.trash = map[string]wire.Trash{
		"": {Entries: []wire.TrashEntry{other, gone, mine}}, " of t_1": {Entries: []wire.TrashEntry{gone, mine}, Totals: totals}, "c_1 deleted of t_1": {Entries: []wire.TrashEntry{mine}, Totals: totals},
		" of t_2": {Totals: &wire.TrashTotals{Seen: "0-0"}}, " deleted of t_2": {Totals: &wire.TrashTotals{Seen: "0-0"}}, " of t_3": {Entries: []wire.TrashEntry{mine, other}, Totals: totals},
		" of t_4": {Entries: []wire.TrashEntry{gone}, Totals: &wire.TrashTotals{Left: 1, Seen: "0-0"}},
	}
	r := f.run(t, "", "trash", "--transfer", "t_1")
	contains(t, "the list", r.out, "e_1  moved", "e_2  moved", "!e_3")
	if r := f.run(t, "", "trash", "--transfer", "t_2"); r.code != exitOK || r.out != "Nothing that t_2 has put there is in the trash.\n" {
		t.Errorf("nothing of it: %+v", r)
	}

	for args, want := range map[string]string{
		"--transfer t_1": "This deletes 2 things of all connections for good, only what t_1 has put there. The files have 51.5 GB.\n",
		"--transfer t_1 c_1 --deleted --older-than 1d": "This deletes 2 things of c_1 for good, only what t_1 has put there and was deleted or moved more than 1 day ago. The files have 51.5 GB.\n",
	} {
		f.queue.erases = nil
		r := f.run(t, "", append([]string{"trash", "empty", "--yes"}, strings.Fields(args)...)...)
		if r.code != exitOK || !strings.HasPrefix(r.errOut, want) || len(f.queue.erases) != 1 {
			t.Errorf("%s: got %+v, sent %+v", args, r, f.queue.erases)
			continue
		}
		if all := f.queue.erases[0].All; all.Transfer == nil || *all.Transfer != "t_1" || all.Seen != "9-2" {
			t.Errorf("%s: sent %+v", args, all)
		}
	}
	f.queue.erases = nil
	for want, args := range map[string][]string{
		"Nothing that t_2 has put there is in the trash.\n":                               {},
		"Nothing that t_2 has put there and that was deleted or moved is in the trash.\n": {"--deleted"},
	} {
		if r := f.run(t, "", append([]string{"trash", "empty", "--yes", "--transfer", "t_2"}, args...)...); r.code != exitOK || r.out != want {
			t.Errorf("%q: %+v", args, r)
		}
	}
	// An empty variable of a script must not mean everything, and neither must an engine that has another idea of it.
	for _, args := range [][]string{{"trash", "--transfer="}, {"trash", "empty", "--yes", "--transfer", ""}} {
		if r := f.run(t, "", args...); r.code != exitUsage || r.out != "" || !strings.Contains(r.errOut, "the ID of the transfer is empty") {
			t.Errorf("%q: %+v", args, r)
		}
	}
	if r := f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_1x"); r.code != exitError {
		t.Errorf("an engine that says nothing: %+v", r)
	}
	r = f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_3")
	contains(t, "too much", r.errOut, "counted more than what t_3 has put there, so nothing was deleted", "!This deletes")
	if r.code != exitError || f.queue.erases != nil {
		t.Errorf("too much: %+v, sent %+v", r, f.queue.erases)
	}

	// What is not proven stays, and that is no success if it is everything.
	f.queue.refuse = func() error { return wire.Errorf(wire.CodeBadRequest, "look at these things") }
	r = f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_4")
	contains(t, "not proven", r.errOut, "1 thing stays in the trash: ", "written after it was copied to another connection.\n", "look at these things", "!This deletes")
	if r.code != exitSkipped {
		t.Errorf("not proven: %+v", r)
	}
}

// An erase has just refused what may be new in an original. A command for another try would delete it before anybody
// has looked.
func TestNoSecondTryForWhatIsNew(t *testing.T) {
	f := startFake(t)
	end := taking(wire.OperationErase, wire.TransferFinished, 0)
	end.Files = wire.FileCounts{Total: 1, Failed: 1}
	f.queue.set(end)
	for code, isOffered := range map[wire.Code]bool{wire.CodeChanged: false, wire.CodeRemoteError: true} {
		f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{stayed("bin/a", code, "look at it, and choose it again")}}}
		r := f.run(t, "", "trash", "delete", "e_1", "--yes")
		if r.code != exitError || strings.Contains(r.out, "transfers retry") != isOffered || !strings.Contains(r.out, "choose it again") {
			t.Errorf("%s: %+v", code, r)
		}
	}
}

func TestHelpOfMove(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "", "mv", "--help")
	contains(t, "help", r.out, "To another connection, everything is copied, and every copy is verified.", "frees no space", "it stays where it is", "!same connection.\n",
		"looks at the originals once more, and then says what\nto delete there.", "or if filebridge can see before that you may not delete it.")
	help := []string{r.out}
	for command, text := range map[string]string{
		"transfers": "how to delete the\noriginals for good", "trash empty": "It is 4 if nothing has failed, but something stays", "trash delete": "says what to delete on the server itself",
		"trash forget": "for the originals of a move that somebody has to look at",
	} {
		r := f.run(t, "", append(strings.Fields(command), "--help")...)
		contains(t, command, r.out, text)
		help = append(help, r.out)
	}
	for line := range strings.SplitSeq(strings.Join(help, "\n"), "\n") {
		if n := len([]rune(line)); n > 110 && !strings.HasPrefix(strings.TrimSpace(line), "--") {
			t.Errorf("a line with %d characters: %s", n, line)
		}
	}
	if r := f.run(t, "", "--help"); !slices.ContainsFunc(strings.Split(r.out, "\n"), func(line string) bool {
		return strings.HasSuffix(line, "Move files and folders into another folder, also of another connection")
	}) {
		t.Errorf("the short help: %s", r.out)
	}
}
