package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestGrouped(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 34567: "34,567", 100000: "100,000", 1234567: "1,234,567", -999: "-999", -1000: "-1,000"} {
		if got := grouped(n); got != want {
			t.Errorf("%d: got %q", n, got)
		}
	}
}

func TestProgressInAnObjectStore(t *testing.T) {
	at := func(operation wire.Operation, things int64, phase wire.ObjectPhase) wire.Transfer {
		one := taking(operation, wire.TransferActive, 0)
		one.Files.Total, one.Objects = things, &wire.ObjectProgress{Phase: phase, Total: 100000, Done: 42000}
		return one
	}
	cancelled := at(wire.OperationMove, 1, wire.ObjectsUndoing)
	cancelled.State = wire.TransferCancelled
	for want, transfer := range map[string]wire.Transfer{
		"active, counting, 100,000 files so far":                   at(wire.OperationMove, 1, wire.ObjectsCounting),
		"active, copying on the server: 42,000 of 100,000 files":   at(wire.OperationMove, 1, wire.ObjectsCopying),
		"active, checking the files":                               at(wire.OperationDelete, 1, wire.ObjectsChecking),
		"active, removing the originals: 42,000 of 100,000 files":  at(wire.OperationMove, 1, wire.ObjectsRemoving),
		"active, putting into the trash: 42,000 of 100,000 files":  at(wire.OperationDelete, 1, wire.ObjectsRemoving),
		"active, taking out of the trash: 42,000 of 100,000 files": at(wire.OperationRestore, 1, wire.ObjectsRemoving),
		"active, 0 of 3 entries moved, checking the files":         at(wire.OperationMove, 3, wire.ObjectsChecking),
		"cancelled, taking the copies back":                        cancelled,
		"active, 0 of 1 entries moved":                             func() wire.Transfer { one := at(wire.OperationMove, 1, ""); one.Objects = nil; return one }(),
	} {
		if got := describeTransfer(transfer); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

func TestCheckSaysHowThingsAreDeleted(t *testing.T) {
	f := startFake(t)
	for name, test := range map[string]struct {
		kept     wire.Check
		out      string // after the first line
		isWarned bool
	}{
		"nobody knows":  {wire.Check{}, "", false},
		"a folder":      {wire.Check{Trash: wire.WayFolder}, "Deleted things go to the trash, a folder beside them.\n", false},
		"30 days":       {wire.Check{Trash: wire.WayVersions, Days: ptr(30)}, "The bucket hides deleted things and keeps them for 30 days, as its rules say.\n", false},
		"without a end": {wire.Check{Trash: wire.WayVersions, Days: ptr(0)}, "The bucket hides deleted things and keeps them.\n", false},
		"secret rules": {wire.Check{Trash: wire.WayVersions, Conditions: ptr(true)},
			"The bucket hides deleted things and keeps them. Its rules may delete them for good, and nobody could read the rules (s3:GetLifecycleConfiguration).\n", false},
		"by copy": {wire.Check{Trash: wire.WayCopy, Conditions: ptr(false)},
			"This service cannot rename. It copies every file that is moved or deleted, and then the original goes.\n", true},
		"by copy, with a rule": {wire.Check{Trash: wire.WayCopy, Days: ptr(7)},
			"This service cannot rename. It copies every file that is moved or deleted, and then the original goes.\nThe rules of the bucket delete what is in the trash after 7 days.\n", false},
		"nothing": {wire.Check{Trash: wire.WayNone}, "filebridge cannot move, rename or delete anything there.\n", false},
	} {
		f.kept = test.kept
		r := f.run(t, "", "connections", "check", "c_1")
		if want := "The connection works.\n" + test.out; r.code != exitOK || r.out != want {
			t.Errorf("%s: got %+v, want %q", name, r, want)
		}
		if strings.Contains(r.errOut, "Warning: This server does not protect files that somebody writes meanwhile.") != test.isWarned {
			t.Errorf("%s: a warning, found or missing: %q", name, r.errOut)
		}
	}
	if r := f.run(t, "", "connections", "check", "c_1", "--json"); strings.Contains(r.out, "filebridge cannot") || !strings.Contains(r.out, `"trash":`) {
		t.Errorf("--json: got %+v", r)
	}
}

// hidden returns an entry that a bucket with versions keeps.
func hidden(id, path string, kind wire.EntryKind, size int64) wire.TrashEntry {
	e := binned(id, path, kind, &size)
	e.Place, e.Way = path, wire.WayVersions
	return e
}

// Its place is the old one, where something else can be by now. So it never looks like the place in the trash.
func TestTrashOfABucketWithVersions(t *testing.T) {
	f := startFake(t)
	until := time.Date(2027, 1, 25, 12, 0, 0, 0, time.Local)
	never, limited, secret := hidden("e_1", "docs", wire.Folder, 2048), hidden("e_2", "a.txt", wire.File, 1), hidden("e_3", "b.txt", wire.File, 1)
	limited.Until, secret.UntilUnknown = &until, true
	back := hidden("e_4", "c.txt", wire.File, 1)
	back.Until, back.Problem = &until, &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: "it is back"}
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{never, limited, secret, back}}}
	r := f.run(t, "", "trash")
	contains(t, "the list", r.out, "  c_1:docs/  kept by the bucket\n", "  c_1:a.txt  kept by the bucket until 25 January 2027\n",
		"  c_1:b.txt  kept by the bucket; its rules may delete it, and nobody could read them (s3:GetLifecycleConfiguration)\n",
		"  c_1:c.txt  not there any more (the last try has failed: it is back)\n")

	// The rules of a bucket are also about what was copied to the trash.
	copied, uncertain := binned("e_5", "d.txt", wire.File, nil), binned("e_6", "e.txt", wire.File, nil)
	copied.Way, copied.Until, uncertain.Way, uncertain.UntilUnknown = wire.WayCopy, &until, wire.WayCopy, true
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{copied, uncertain}}}
	contains(t, "copies", f.run(t, "", "trash").out, "/d.txt (the rules of the bucket can delete it after 25 January 2027)\n",
		"/e.txt (the rules of the bucket may delete it, and nobody could read them (s3:GetLifecycleConfiguration))\n")

	// Of what a bucket hides, the rest comes back as it was, also after a try to delete it for good.
	never.Incomplete = true
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{never}}}
	contains(t, "a part is gone", f.run(t, "", "trash").out, "kept by the bucket (a part of it can be gone; what is left can still be put back)\n")

	f.queue.forgotten = []wire.TrashEntry{limited}
	r = f.run(t, "", "trash", "forget", "e_2")
	contains(t, "forget", r.out, "c_1:a.txt, kept by the bucket until 25 January 2027\n", "!in the trash at")

	f.queue.set(taking(wire.OperationDelete, wire.TransferFinished, 3))
	f.queue.pages = map[string]wire.TransferItems{"done": {Items: []wire.TransferItem{trashed("docs", "docs"), trashed("a.txt", "a.txt")}}}
	r = f.run(t, "", "rm", "c_1:docs", "c_1:a.txt")
	contains(t, "rm", r.out, "Moved to the trash: 3\nThe bucket keeps what was deleted, and only hides it. See: filebridge", "!In the trash: ", "transfers restore t_1\n")
}

// The things of a bucket with versions are not inside of each other, whatever their names say: each has markers of its own.
func TestTotalsOfVersions(t *testing.T) {
	folder, file := hidden("e_1", "docs", wire.Folder, 2048), hidden("e_2", "docs/a.txt", wire.File, 1024)
	folder.Earlier, file.Earlier = wire.Versions{Count: 3000, Bytes: 40 << 30}, wire.Versions{Count: 120, Bytes: 1 << 30}
	got := totalsOf([]wire.TrashEntry{folder, file})
	if want := (wire.TrashTotals{Things: 2, Bytes: 3072, Earlier: wire.Versions{Count: 3120, Bytes: 41 << 30}}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	f := startFake(t)
	f.typ = "s3"
	f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
	totals := got
	totals.Seen = "9-2"
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{folder, file}, Totals: &totals}}
	r := f.run(t, "", "trash", "empty", "--yes")
	contains(t, "errors", r.errOut, "This deletes 2 things of all connections for good. The files have 3.0 KiB. With them go 3,120 earlier versions, 41.0 GiB.\n", "!cannot delete")
	totals.Earlier = wire.Versions{Count: 1, Bytes: 1}
	r = f.run(t, "", "trash", "empty", "--yes")
	contains(t, "errors", r.errOut, "With them go 1 earlier version, 1 B.\n")
	totals.Earlier = wire.Versions{}
	r = f.run(t, "", "trash", "empty", "--yes")
	contains(t, "errors", r.errOut, "The files have 3.0 KiB.\n")
}

// Nobody is told to delete by hand what has the old name: that can be a new file.
func TestAdviceForVersions(t *testing.T) {
	f := startFake(t)
	end := taking(wire.OperationErase, wire.TransferFinished, 1)
	end.Files.Failed = 2
	f.queue.set(end)
	locked, gone, fine := hidden("e_1", "a.txt", wire.File, 1), hidden("e_2", "b.txt", wire.File, 1), hidden("e_3", "b.txt", wire.File, 1)
	locked.Problem = &wire.ErrorPayload{Code: wire.CodeCannotErase, Message: "it is locked"}
	gone.Problem = &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: "it is back"}
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{locked, gone, fine}}}
	item := func(e wire.TrashEntry) wire.TransferItem {
		return wire.TransferItem{Source: wire.Location{Connection: "c_1", Path: e.Place}, Error: e.Problem}
	}
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{item(locked), item(gone)}}}
	r := f.run(t, "", "trash", "delete", "--yes", "e_1", "e_2")
	contains(t, "output", r.out, "it is locked", "trash forget e_2\n", "!on the server itself", "!cannot delete", "!e_3")
}

// Whoever does not sit at a terminal is not asked, and nobody counts for him.
func TestNoQuestionWithoutATerminal(t *testing.T) {
	f := startFake(t)
	f.counts, f.sizes = true, map[string]wire.Size{"docs": {Way: wire.WayCopy, Objects: 100000, Complete: true}}
	for command, operation := range maps.All(map[string]wire.Operation{
		"mv c_1:docs c_1:archive": wire.OperationMove, "rename c_1:docs new": wire.OperationMove, "rm c_1:docs": wire.OperationDelete,
		"mv --yes c_1:docs c_1:archive": wire.OperationMove, "rename --yes c_1:docs new": wire.OperationMove, "rm --yes c_1:docs": wire.OperationDelete,
	}) {
		f.queue.created = nil
		end := taking(operation, wire.TransferFinished, 1)
		end.Files.Total = 1
		f.queue.set(end)
		r := f.run(t, "", strings.Fields(command)...)
		if r.code != exitOK || f.queue.created == nil || f.sized != nil || strings.Contains(r.errOut, "Go on?") {
			t.Errorf("%s: got %+v, asked for the size of %q", command, r, f.sized)
		}
	}
}

// After a pause, an object store can have done a part of a folder.
func TestPauseInAnObjectStore(t *testing.T) {
	for _, isStore := range []bool{false, true} {
		for _, test := range []struct {
			operation             wire.Operation
			command               []string
			elsewhere, inTheStore string
		}{
			{wire.OperationMove, []string{"rename", "c_1:docs", "new"}, "\nWhat the server is doing now may still be finished. Otherwise it has its old name until then.\n", "\nUntil then, a file can be at its old place, at the new one or at both.\n"},
			{wire.OperationDelete, []string{"rm", "c_1:docs"}, "\nWhat has been deleted so far is in the trash.\n", " is in the trash, but the list shows a folder only when all of it is there.\n"},
		} {
			f := startFake(t)
			f.counts = isStore
			running, paused := taking(test.operation, wire.TransferActive, 0), taking(test.operation, wire.TransferPaused, 0)
			if test.operation == wire.OperationMove {
				running.Name, paused.Name = "new", "new"
			}
			f.queue.set(running, paused)
			r := f.interrupt(t, test.command...)
			if strings.Contains(r.errOut, test.elsewhere) == isStore || strings.Contains(r.errOut, test.inTheStore) != isStore {
				t.Errorf("%s, an object store: %t, got %q", test.operation, isStore, r.errOut)
			}
		}
	}

	// The originals of a move to another connection have a sentence of their own.
	f := startFake(t)
	f.counts = true
	running, paused := taking(wire.OperationMove, wire.TransferActive, 0), taking(wire.OperationMove, wire.TransferPaused, 0)
	running.Originals, paused.Originals = &wire.Originals{Total: 1}, &wire.Originals{Total: 1}
	f.queue.set(running, paused)
	r := f.interrupt(t, "mv", "c_1:docs", "c_2:archive")
	contains(t, "to another connection", r.errOut, "The originals are all where they were", "!at the new one or at both")
}

// Once everything is at its new place, resuming and cancelling both finish a transfer. So nothing offers to give it up, and
// the way back is named in its place.
func TestTooLateToGiveUp(t *testing.T) {
	const (
		tooLate = "It cannot be given up any more: resume and cancel both finish it.\n"
		giveUp  = "transfers cancel t_1\n"
	)
	one := func(operation wire.Operation, warnings ...string) wire.Transfer {
		paused := taking(operation, wire.TransferPaused, 0)
		paused.Files.Total, paused.Sources, paused.Warnings = 1, paused.Sources[:1], warnings
		return paused
	}
	renamed := one(wire.OperationMove, "All of \"docs\" is at its new place, and originals can still be at the old one.")
	renamed.Name, renamed.Target = "new docs", &wire.Location{Connection: "c_1"}
	three := one(wire.OperationDelete, "\"docs\" is on its way to the trash.")
	three.Files.Total = 3
	byPhase := one(wire.OperationMove) // the numbers can be about something that has just ended
	byPhase.Objects = &wire.ObjectProgress{Phase: wire.ObjectsRemoving, Total: 5}
	for name, test := range map[string]struct {
		paused    wire.Transfer
		isTooLate bool
		back      string
	}{
		"a deletion":           {one(wire.OperationDelete, "\"docs\" is on its way to the trash."), true, "Afterwards, put it back with: filebridge"},
		"a new name":           {renamed, true, " rename " + quote("c_1:new docs") + " docs\n"},
		"a name with a line":   {one(wire.OperationMove, "All of \"a\nb\" is at its new place, and originals can still be at the old one."), true, " mv SOURCE... TARGET\n"},
		"a way back":           {one(wire.OperationRestore, "\"docs\" is on its way back from the trash."), true, "Afterwards, delete it again with: filebridge"},
		"without a warning":    {byPhase, false, ""},
		"while it copies":      {one(wire.OperationMove, "Copies of \"docs\" can be at \"new\" already. The originals are all there."), false, ""},
		"one of three things":  {three, false, ""},
		"no object store":      {one(wire.OperationDelete), false, ""},
		"a warning about that": {one(wire.OperationMove, "The file \"All of \"a\" is at its new place\" exists already."), false, ""},
	} {
		f := startFake(t)
		f.counts = true
		running := test.paused
		running.State, running.Warnings = wire.TransferActive, nil
		f.queue.set(running, test.paused)
		command := map[wire.Operation][]string{
			wire.OperationDelete: {"rm", "c_1:docs"}, wire.OperationMove: {"mv", "c_1:docs", "c_1:archive"}, wire.OperationRestore: {"trash", "restore", "e_1"},
		}[test.paused.Operation]
		r := f.interrupt(t, command...)
		if strings.Contains(r.errOut, tooLate) != test.isTooLate || strings.Contains(r.errOut, giveUp) == test.isTooLate || !strings.Contains(r.errOut, test.back) {
			t.Errorf("%s: got %q", name, r.errOut)
		}
		if r := f.run(t, "", "transfers", "pause", "t_1"); strings.Contains(r.out, tooLate) != test.isTooLate || !strings.Contains(r.out, test.back) {
			t.Errorf("%s: transfers pause says %q", name, r.out)
		}
		if r := f.run(t, "", "transfers", "t_1"); strings.Contains(r.out, tooLate) != test.isTooLate || strings.Contains(r.out, "transfers cancel") {
			t.Errorf("%s: transfers t_1 says %q", name, r.out)
		}
		if strings.Contains(r.errOut, "It is too late for 1 entry, which filebridge finishes all the same.\n") != (name == "one of three things") {
			t.Errorf("%s: about the others it says %q", name, r.errOut)
		}
	}
}

// Whoever has cancelled something that goes on all the same has to hear that, and how it comes back.
func TestCancelledTooLate(t *testing.T) {
	f := startFake(t)
	cancelled := taking(wire.OperationDelete, wire.TransferCancelled, 1)
	cancelled.Warnings = []string{"\"docs\" is on its way to the trash."}
	f.queue.set(cancelled)
	r := f.run(t, "", "transfers", "cancel", "t_1")
	contains(t, "one of three", r.out, "t_1: cancelled, being finished, 1 of 3 entries moved to the trash\n",
		"It was too late to give all of it up: filebridge finishes 1 entry. The others stay where they are.\n", "transfers restore t_1\n")
	cancelled.Files.Total = 2
	f.queue.set(cancelled)
	r = f.run(t, "", "transfers", "cancel", "t_1")
	contains(t, "the last one", r.out, "It was too late to give it up, so filebridge finishes it.\n", "transfers restore t_1\n")
	cancelled.Warnings = []string{"The copies of \"docs\" are being removed. The originals are all there."}
	f.queue.set(cancelled)
	r = f.run(t, "", "transfers", "cancel", "t_1")
	contains(t, "while it copies", r.out, "t_1: cancelled, 1 of 2 entries", "!too late", "!being finished")

	// Another client was faster than the end.
	cancelled = taking(wire.OperationDelete, wire.TransferCancelled, 1)
	cancelled.Warnings = []string{"\"docs\" is on its way to the trash."}
	f.queue.set(cancelled)
	r = f.run(t, "", "rm", "c_1:docs")
	contains(t, "rm", r.errOut, "filebridge: it was too late to cancel all of it, so filebridge finishes what it has begun\n", "!not everything was deleted")
	// The engine refuses to put anything back before that has ended, so nothing names that as something for now.
	for _, command := range [][]string{{"rm", "c_1:docs"}, {"transfers", "t_1"}} {
		contains(t, command[0], f.run(t, "", command...).out, "\nAfterwards, put it back with: ", "!\nPut it back with: ")
	}
	cancelled.Warnings = nil
	f.queue.set(cancelled)
	contains(t, "when it has ended", f.run(t, "", "transfers", "t_1").out, "\nPut it back with: ", "!Afterwards")

	// Something of a transfer that is only paused is in the trash already.
	paused := taking(wire.OperationDelete, wire.TransferPaused, 2)
	paused.Warnings = []string{"\"b.txt\" is on its way to the trash."}
	f.queue.set(paused)
	r = f.run(t, "", "transfers", "t_1")
	contains(t, "show", r.out, tooLate, "\nAfterwards, put it back with: ", "!first end the transfer", "!\nPut it back with: ", "!hen put it back with: ", "!transfers cancel")
}

// Something else can be in the way that is being finished. It ends by itself, or somebody has to go on with it.
func TestOtherTransferIsBeingFinished(t *testing.T) {
	f := startFake(t)
	f.queue.trash = map[string]wire.Trash{" of t_1": {Totals: &wire.TrashTotals{Left: 1, Seen: "0-0"}}}
	f.queue.refuse = func() error {
		return &wire.Error{Code: wire.CodeInUse, Message: "another transfer works with it", Details: &wire.Details{Transfer: "t_1"}}
	}
	other := taking(wire.OperationDelete, wire.TransferActive, 0)
	other.Files.Total, other.Objects = 1, &wire.ObjectProgress{Phase: wire.ObjectsRemoving, Total: 5}
	other.Warnings = []string{"\"docs\" is on its way to the trash."}
	f.queue.set(other)
	contains(t, "active", f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_1").errOut, "The other transfer: ", "!Give it up", "!given up")
	other.State, other.Objects = wire.TransferPaused, nil
	f.queue.set(other)
	contains(t, "paused", f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_1").errOut, "The other transfer: ", tooLate, "!Give it up")
	other.Files.Total = 2
	f.queue.set(other)
	contains(t, "one of two", f.run(t, "", "trash", "empty", "--yes", "--transfer", "t_1").errOut, "Give it up with: ", "!"+tooLate)
}

// "It was not renamed" would be untrue when all of it has the new name.
func TestSomeOriginalsHaveStayed(t *testing.T) {
	for _, test := range []struct{ message, end string }{
		{"all of \"docs\" is at \"new\", but 10 files are still at the old place too, because the service refuses to delete them", "not everything was removed from its old place"},
		{"\"new\" exists already", "it was not renamed"},
	} {
		f := startFake(t)
		ended := taking(wire.OperationMove, wire.TransferFinished, 0)
		ended.Files, ended.Name, ended.Sources = wire.FileCounts{Total: 1, Failed: 1}, "new", ended.Sources[:1]
		f.queue.set(ended)
		f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{Source: ended.Sources[0], State: wire.ItemFailed, Error: &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: test.message}}}}}
		if r := f.run(t, "", "rename", "c_1:docs", "new"); r.code != exitError || !strings.HasSuffix(r.errOut, "filebridge: "+test.end+"\n") {
			t.Errorf("%s: got %+v", test.message, r)
		}
	}
}

// A warning has no code, and a reason has none for this. So the commands go by the words of the engine, as the web screens
// do, and these have to stay the same.
func TestWordsOfTheEngine(t *testing.T) {
	read := func(file string) string {
		text, err := os.ReadFile(filepath.FromSlash("../../internal/" + file))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(text), "\r\n", "\n") // git can write them so on Windows
	}
	inQueue, inStore := read("queue/relocate.go"), read("rcl/transfer/relocate.go")
	relocating := regexp.MustCompile(`(?s)func \(u upload\) relocating\(.*?\n}\n`).FindString(inQueue)
	all := regexp.MustCompile(`Sprintf\("([^"]*)"`).FindAllStringSubmatch(relocating, -1)
	if len(all) < 7 {
		t.Errorf("the queue says something else by now about what it works on: %q", all)
	}
	for _, format := range all {
		text := strings.ReplaceAll(format[1], "%q", `"a \"b\""`)
		active, paused := taking(wire.OperationMove, wire.TransferActive, 0), taking(wire.OperationMove, wire.TransferPaused, 0)
		active.Warnings, paused.Warnings = []string{text, "something else"}, []string{text}
		if len(warningsOf(active)) != 1 || len(warningsOf(paused)) != 1 {
			t.Errorf("of an active transfer that is no news, and of a paused one it is: %s", text)
		}
	}
	formats := regexp.MustCompile(`"((?:All of )?%q is (?:at its new place|on its way)[^"]*)"`).FindAllStringSubmatch(inQueue, -1)
	if len(formats) < 4 {
		t.Errorf("the queue has other words by now: %q", formats)
	}
	for _, format := range formats {
		if text := fmt.Sprintf(format[1], "a \"b\""); !goesOn.MatchString(text) {
			t.Errorf("nobody would know that %s goes on", text)
		}
	}
	for _, text := range []string{inQueue, inStore} {
		found := regexp.MustCompile(`"(all of %q is [^"]*, but [^"]*)"`).FindAllStringSubmatch(text, -1)
		if len(found) == 0 {
			t.Errorf("a package has other words by now for what has failed although all of it is at its new place: %q", found)
		}
		for _, format := range found {
			for _, place := range []string{`at "b"`, "in the trash"} {
				if text := strings.NewReplacer("at %q", place, "is %s", "is "+place, "%q", `"a"`).Replace(format[1]); !allThere.MatchString(text) {
					t.Errorf("nobody would know that %s", text)
				}
			}
		}
	}
}

// The engine says of an active transfer too what it works on. That is no warning, but it says whether anything can be given up.
func TestActiveInAnObjectStore(t *testing.T) {
	f := startFake(t)
	running := taking(wire.OperationDelete, wire.TransferActive, 1)
	running.Objects = &wire.ObjectProgress{Phase: wire.ObjectsRemoving, Total: 5}
	running.Warnings = []string{"\"docs\" is on its way to the trash.", "\"a.txt\" is on its way to the trash.", "\"b.txt\" has a long name."}
	f.queue.set(running)
	r := f.run(t, "", "transfers", "t_1")
	if want := "Warning: \"b.txt\" has a long name.\n"; r.errOut != want {
		t.Errorf("got the warnings %q, want %q", r.errOut, want)
	}
	contains(t, "show", r.out, "t_1: active, 1 of 3 entries moved to the trash, putting into the trash: 0 of 5 files\n",
		"\nAfterwards, put it back with: ", "!first end the transfer", "!\nPut it back with: ")
	f.queue.trash = map[string]wire.Trash{" of t_1": {Totals: &wire.TrashTotals{Left: 1, Seen: "0-0"}}}
	f.queue.refuse = func() error {
		return &wire.Error{Code: wire.CodeInUse, Message: "another transfer works with it", Details: &wire.Details{Transfer: "t_1"}}
	}
	erase := []string{"trash", "empty", "--yes", "--transfer", "t_1"}
	contains(t, "nothing can be given up", f.run(t, "", erase...).errOut, "The other transfer: ", "!Give it up")
	running.Warnings = running.Warnings[1:]
	f.queue.set(running)
	contains(t, "one of two", f.run(t, "", erase...).errOut, "Give it up with: ")
	// Here the user has named the transfer that is in the way, so it is no other one.
	f.queue.refuse = func() error {
		return &wire.Error{Code: wire.CodeInUse, Message: "nothing of this deletion can be put back yet", Details: &wire.Details{Transfer: "t_1"}}
	}
	contains(t, "too early", f.run(t, "", "transfers", "restore", "t_1").errOut, "\nThe transfer: ", "!The other transfer: ")
}

// In an object store, a folder goes with the last thing in it. Whoever moves that back reads how to make the folder again.
// Elsewhere its disk can be away, and what is moved below that is hidden later. So the user hears that first.
func TestMoveIntoAFolderThatHasGone(t *testing.T) {
	const (
		mount   = "If the folder is on a disk that is not mounted, mount that first.\n"
		makeIt  = "To make the folder, use: filebridge"
		rename  = "To give something a new name, use: "
		message = "the target cannot be used: there is no folder \"my docs\"; in an object store, a folder goes with the last thing in it, so make it first"
	)
	for name, test := range map[string]struct {
		code     wire.Code
		field    string
		sources  int
		canMake  bool
		isRename bool // it can have been the new name of a file
	}{
		"a missing folder":      {wire.CodePathNotFound, "target", 1, true, true},
		"for several things":    {wire.CodePathNotFound, "target", 3, true, false},
		"a file has its name":   {wire.CodeNotAFolder, "target", 1, false, true},
		"the source is missing": {wire.CodePathNotFound, "", 1, false, false},
	} {
		f := startFake(t)
		ended := taking(wire.OperationMove, wire.TransferFinished, 0)
		ended.Sources, ended.Target = ended.Sources[:test.sources], &wire.Location{Connection: "c_1", Path: "my docs"}
		ended.Files = wire.FileCounts{Total: int64(test.sources), Failed: int64(test.sources)}
		f.queue.set(ended)
		f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{Source: ended.Sources[0], State: wire.ItemFailed,
			Error: &wire.ErrorPayload{Code: test.code, Message: message, Details: &wire.Details{Field: test.field}}}}}}
		for _, command := range [][]string{{"mv", "c_1:docs", "c_1:my docs"}, {"transfers", "t_1"}} {
			for _, f.counts = range []bool{true, false} {
				r := f.run(t, "", command...)
				before, after, isSaid := strings.Cut(r.out, makeIt)
				makes := " mkdir -p " + quote("c_1:my docs") + "\nTry the failed entries again with: "
				if f.counts {
					makes = " mkdir " + quote("c_1:my docs") + "\nTry the failed entries again with: "
				}
				if isSaid != test.canMake || strings.Contains(after, makes) != test.canMake || strings.HasSuffix(before, mount) != (test.canMake && !f.counts) {
					t.Errorf("%s, object store %t: %s says %q", name, f.counts, command[0], r.out)
				}
				if strings.Contains(r.errOut, rename) != (test.isRename && command[0] == "mv") {
					t.Errorf("%s, object store %t: %s has the errors %q", name, f.counts, command[0], r.errOut)
				}
			}
		}
	}
}

// A copy goes into a folder that is there, and people forget to make it. On most servers a name with another case is another folder.
func TestCopyIntoAFolderThatIsNotThere(t *testing.T) {
	f := startFake(t)
	ended := taking(wire.OperationCopy, wire.TransferFinished, 0)
	ended.Sources, ended.Target = ended.Sources[:1], &wire.Location{Connection: "c_1", Path: "backup"}
	ended.Files = wire.FileCounts{Total: 1, Failed: 1}
	f.queue.set(ended)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{Source: ended.Sources[0], State: wire.ItemFailed,
		Error: &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: `the target cannot be used: "backup" does not exist`, Details: &wire.Details{Field: "target"}}}}}}
	for _, command := range [][]string{{"cp", "c_1:docs", "c_1:backup"}, {"transfers", "t_1"}} {
		contains(t, command[0], f.run(t, "", command...).out, "To make the folder, use: filebridge", " mkdir -p c_1:backup\nTry the failed ")
	}
}

// What a service has copied to the trash can have older versions elsewhere, and to delete for good does not touch those.
func TestErasingACopySaysWhatCanStay(t *testing.T) {
	const stays = "older ones can stay in it under the old names.\n"
	for way, isSaid := range map[wire.Way]bool{wire.WayCopy: true, wire.WayVersions: false, wire.WayFolder: false} {
		f := startFake(t)
		f.typ = "s3"
		f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
		e := binned("e_1", "docs/a.txt", wire.File, ptr(int64(5)))
		e.Way = way
		f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{e}, Totals: &wire.TrashTotals{Things: 1, Bytes: 5, Seen: "1-1"}}}
		if r := f.run(t, "", "trash", "empty", "--yes"); r.code != exitOK || strings.Contains(r.errOut, stays) != isSaid {
			t.Errorf("%s: got %+v", way, r)
		}
	}
}

// The newest entries are on the first page. What has to be said before all of them go can be about the oldest one.
func TestErasingAnOldCopySaysWhatCanStay(t *testing.T) {
	const stays = "If the bucket keeps versions, or has kept some before, older ones can stay in it under the old names.\n"
	newest, oldest, elsewhere := hidden("e_3", "docs", wire.Folder, 5), binned("e_1", "docs/a.txt", wire.File, ptr(int64(5))), binned("e_2", "b.txt", wire.File, nil)
	oldest.Way, elsewhere.Connection = wire.WayCopy, "c_2"
	for name, test := range map[string]struct {
		last   wire.TrashEntry
		typ    string
		isSaid bool
	}{
		"a copy in a bucket":        {oldest, "s3", true},
		"no copy among many things": {elsewhere, "s3", false},
		"nothing goes there":        {elsewhere, "drive", false},
	} {
		f := startFake(t)
		f.typ = test.typ
		f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
		f.queue.trash = map[string]wire.Trash{
			"":  {Entries: []wire.TrashEntry{newest}, Next: new("9"), Totals: &wire.TrashTotals{Things: 201, Bytes: 5, Seen: "201-201"}},
			"9": {Entries: []wire.TrashEntry{test.last}},
		}
		r := f.run(t, "", "trash", "empty", "--yes")
		if r.code != exitOK || strings.Contains(r.errOut, stays) != test.isSaid || strings.Contains(r.errOut, "On c_2, filebridge cannot delete") != (test.typ == "drive") {
			t.Errorf("%s: got %+v", name, r)
		}
	}
}
