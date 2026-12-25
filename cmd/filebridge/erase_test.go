package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// binned is an entry of the trash.
func binned(id, path string, kind wire.EntryKind, size *int64) wire.TrashEntry {
	return wire.TrashEntry{ID: id, Connection: "c_1", Path: path, Place: "bin/" + path, Kind: &kind, Size: size}
}

func TestEmptyTrash(t *testing.T) {
	f := startFake(t)
	totals := wire.TrashTotals{Things: 3, Bytes: 2048, Unsized: 1, Seen: "9-3"}
	f.queue.trash = map[string]wire.Trash{"": {Totals: &totals}, "c_1": {Totals: &totals}}
	running := taking(wire.OperationErase, wire.TransferActive, 1)
	running.Erased = 1200
	f.queue.set(running, running, taking(wire.OperationErase, wire.TransferFinished, 3))
	r := f.run(t, "", "trash", "empty", "--yes")
	if r.code != exitOK || r.out != "Deleted for good: 3\n" {
		t.Errorf("got %+v", r)
	}
	if want := "This deletes 3 things of all connections for good. The files have 2.0 KiB; nobody has counted what is in 1 more thing, such as folders.\n" +
		"active, 1 of 3 entries deleted for good, 1200 files and folders gone so far\nfinished, 3 of 3 entries deleted for good\n"; r.errOut != want {
		t.Errorf("progress:\n%s\nwant:\n%s", r.errOut, want)
	}
	if want := []wire.EraseTrash{{All: &wire.AllTrash{Seen: "9-3"}}}; !reflect.DeepEqual(f.queue.erases, want) {
		t.Errorf("sent %+v", f.queue.erases)
	}

	// The filter of the look is that of the request, or something else than the counted things would go.
	f.queue.erases = nil
	begin := time.Now()
	r = f.run(t, "", "trash", "empty", "c_1", "--older-than", "30d", "--yes")
	if r.code != exitOK || len(f.queue.erases) != 1 {
		t.Fatalf("got %+v, sent %+v", r, f.queue.erases)
	}
	all, looked := f.queue.erases[0].All, f.queue.which
	if all.Connection == nil || *all.Connection != "c_1" || *looked.Connection != "c_1" || all.Seen != "9-3" {
		t.Errorf("sent %+v after a look at %+v", all, looked)
	}
	if all.Before == nil || looked.Before == nil || !all.Before.Equal(*looked.Before) {
		t.Errorf("sent %v after a look at %v", all.Before, looked.Before)
	} else if late := all.Before.Sub(begin.Add(-30 * 24 * time.Hour)); late < 0 || late > time.Since(begin) {
		t.Errorf("30d ends at %v", all.Before)
	}

	r = f.run(t, "", "trash", "empty", "--yes", "--detach")
	if r.code != exitOK || !strings.Contains(r.out, "t_1 has started") {
		t.Errorf("--detach: %+v", r)
	}
	r = f.run(t, "", "trash", "empty", "--yes", "--json")
	var got wire.Transfer
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || r.code != exitOK || got.Operation != wire.OperationErase {
		t.Errorf("--json: %+v, %v", r, err)
	}

	// What stays is no failure, but it is said.
	totals.Left = 5
	r = f.run(t, "", "trash", "empty", "--yes")
	if r.code != exitOK {
		t.Errorf("something is left: %+v", r)
	}
	contains(t, "errors", r.errOut, "5 things stay in the trash: another transfer")

	// A variable that a script has not set can have made it more, and nobody was asked.
	for want, args := range map[string][]string{
		"This deletes 3 things of all connections for good. ":                                  {},
		"This deletes 3 things of c_1 for good. ":                                              {"c_1"},
		"This deletes 3 things of c_1 for good, only what was deleted more than 30 days ago. ": {"c_1", "--older-than", "30d"},
	} {
		r := f.run(t, "", append([]string{"trash", "empty", "--yes"}, args...)...)
		contains(t, strings.Join(args, " "), r.errOut, want)
	}
}

// A script that runs every night has no error if there is nothing to do.
func TestNothingToErase(t *testing.T) {
	f := startFake(t)
	totals := wire.TrashTotals{Seen: "0-0"}
	f.queue.trash = map[string]wire.Trash{"": {Totals: &totals}, "c_1": {Totals: &totals}, "local": {Totals: &totals}}
	for want, args := range map[string][]string{
		"Nothing is in the trash.\n":                                    {},
		"Nothing in the trash is older than 30 days.\n":                 {"--older-than", "30d"},
		"Nothing of c_1 is in the trash.\n":                             {"c_1"},
		"Nothing of this computer in the trash is older than 1 week.\n": {"local", "--older-than", "1w"},
		`{"entries":[],"next":null,"totals":{"things":0,"by`:            {"--json"},
	} {
		if r := f.run(t, "", append([]string{"trash", "empty", "--yes"}, args...)...); r.code != exitOK || !strings.HasPrefix(r.out, want) || r.errOut != "" {
			t.Errorf("%q: got %+v", args, r)
		}
	}
	if len(f.queue.erases) > 0 {
		t.Errorf("sent %+v", f.queue.erases)
	}
}

// The erase of last night still waits for a password and has everything. If that were no failure, nobody would
// notice, and the disk would fill up.
func TestEraseBehindAnotherOne(t *testing.T) {
	f := startFake(t)
	f.queue.trash = map[string]wire.Trash{"c_1": {Totals: &wire.TrashTotals{Left: 2, Seen: "0-0"}}}
	f.queue.refuse = func() error {
		return &wire.Error{Code: wire.CodeInUse, Message: "another transfer works with it", Details: &wire.Details{Transfer: "t_9"}}
	}
	r := f.run(t, "", "trash", "empty", "c_1", "--yes")
	if r.code != exitError || r.out != "" || len(f.queue.erases) != 1 || f.queue.erases[0].All.Seen != "0-0" {
		t.Errorf("got %+v, sent %+v", r, f.queue.erases)
	}
	contains(t, "errors", r.errOut, "2 things stay in the trash", "(in_use)", "transfers t_9\n", "transfers cancel t_9\n", "!This deletes")
	if r := f.run(t, "", "trash", "empty", "c_1", "--yes", "--json"); r.code != exitError || !strings.Contains(r.out, `"transfer":"t_9"`) {
		t.Errorf("--json: %+v", r)
	}

	// The other one has ended meanwhile.
	f.queue.erases, f.queue.refuse = nil, func() error { return wire.Errorf(wire.CodeChanged, "there is more in the trash") }
	if r := f.run(t, "", "trash", "empty", "c_1", "--yes"); r.code != exitError || len(f.queue.erases) != 3 {
		t.Errorf("got %+v after %d requests", r, len(f.queue.erases))
	}
}

// Whoever cannot be asked has to say so on the command line, and a variable that a script has not set must
// not make it more.
func TestEraseWithoutAQuestion(t *testing.T) {
	f := startFake(t)
	f.queue.trash = map[string]wire.Trash{"": {Totals: &wire.TrashTotals{Things: 1, Seen: "9-1"}}}
	f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
	for _, test := range []struct {
		args []string
		text string
	}{
		{[]string{"empty"}, `"trash empty" asks before it deletes; without a terminal or with --json, add --yes`},
		{[]string{"empty", "--json"}, "add --yes"},
		{[]string{"delete", "e_1"}, `"trash delete" asks`},
		{[]string{"empty", "", "--yes"}, "the ID of the connection is empty"},
		{[]string{"empty", "--older-than", "", "--yes"}, "--older-than needs"},
		{[]string{"empty", "--older-than", "30", "--yes"}, `and not "30"`},
		{[]string{"forget", "--missing", ""}, "the ID of the connection is empty"},
		{[]string{""}, "the ID of the connection is empty"},
	} {
		r := f.run(t, "delete\n", append([]string{"trash"}, test.args...)...)
		if r.code != exitUsage || r.out != "" {
			t.Errorf("%q: got %+v", test.args, r)
		}
		contains(t, strings.Join(test.args, " "), r.errOut, test.text)
	}
	if f.queue.erases != nil || f.queue.forget != nil {
		t.Errorf("sent %+v and %+v", f.queue.erases, f.queue.forget)
	}
}

func TestParseAge(t *testing.T) {
	for text, want := range map[string]struct {
		length time.Duration
		words  string
	}{
		"1h": {time.Hour, "1 hour"}, "36h": {36 * time.Hour, "36 hours"}, "30d": {720 * time.Hour, "30 days"},
		"1d": {24 * time.Hour, "1 day"}, "2w": {336 * time.Hour, "2 weeks"},
	} {
		if length, words, err := parseAge(text); err != nil || length != want.length || words != want.words {
			t.Errorf("%q: got %v, %q, %v", text, length, words, err)
		}
	}
	for _, text := range []string{"", "30", "0d", "00w", "-1d", "+1d", "1.5d", "1 d", " 1d", "d", "1m", "1D", "1dd", "1d2h", "30days",
		fmt.Sprint(uint64(math.MaxInt64), "h"), "15251w", "99999999999999999999d"} {
		if length, _, err := parseAge(text); !errors.As(err, new(usageError)) {
			t.Errorf("%q: got %v, %v", text, length, err)
		}
	}
}

func TestEraseWithProblems(t *testing.T) {
	f := startFake(t)
	elsewhere := binned("e_1", "docs", wire.Folder, nil)
	elsewhere.Connection = "c_2"
	f.queue.trash = map[string]wire.Trash{
		"":   {Entries: []wire.TrashEntry{elsewhere}, Next: ptr("+1"), Totals: &wire.TrashTotals{Things: 3, Seen: "9-3"}},
		"+1": {Entries: []wire.TrashEntry{binned("e_2", "docs", wire.Folder, nil), binned("e_3", "docs/a", wire.Folder, nil)}},
	}
	end := taking(wire.OperationErase, wire.TransferFinished, 2)
	end.Files.Failed = 1
	f.queue.set(end)
	for code, isMissing := range map[wire.Code]bool{wire.CodePathNotFound: true, wire.CodeRemoteDenied: false} {
		f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{
			Source: wire.Location{Connection: "c_1", Path: "bin/docs"}, Error: &wire.ErrorPayload{Code: code, Message: "it cannot be deleted"},
		}}}}
		r := f.run(t, "", "trash", "empty", "--yes")
		if r.code != exitError {
			t.Errorf("%s: got %+v", code, r)
		}
		contains(t, "output", r.out, "failed: c_1:bin/docs: it cannot be deleted\n", "Deleted for good: 2\n", "transfers retry t_1\n", "!transfers restore")
		contains(t, "errors", r.errOut, "not everything was deleted for good")
		if hint := strings.Contains(r.out, "trash forget e_2\n"); hint != isMissing || strings.Contains(r.out, "--missing") {
			t.Errorf("%s: how to take it off the list, found or missing: %s", code, r.out)
		}
	}

	f.queue.refuse = func() error {
		return &wire.Error{Code: wire.CodeInUse, Message: "another transfer works with it", Details: &wire.Details{Transfer: "t_9"}}
	}
	r := f.run(t, "", "trash", "delete", "--yes", "e_1")
	if r.code != exitError || r.out != "" {
		t.Errorf("refused: %+v", r)
	}
	contains(t, "errors", r.errOut, "another transfer works with it (in_use)", "transfers t_9\n")

	// An engine that does not count what it has could delete more than somebody knows.
	f.queue.trash, f.queue.erases = nil, nil
	if r := f.run(t, "", "trash", "empty", "--yes"); r.code != exitError || f.queue.erases != nil || !strings.Contains(r.errOut, "does not say how much is in the trash") {
		t.Errorf("without the totals: %+v, sent %+v", r, f.queue.erases)
	}
}

// The advice must not take off what was missing at another time: the disk of that can be back.
func TestAdviceForManyThings(t *testing.T) {
	f := startFake(t)
	var entries []wire.TrashEntry
	var failed []wire.TransferItem
	fail := func(code wire.Code, connection string, n int) {
		for i := range n {
			e := binned(fmt.Sprint("e_", len(entries)), fmt.Sprint(connection, "/", i), wire.File, nil)
			e.Connection = connection
			entries = append(entries, e)
			failed = append(failed, wire.TransferItem{Source: wire.Location{Connection: connection, Path: e.Place}, Error: &wire.ErrorPayload{Code: code, Message: "no"}})
		}
	}
	for _, test := range []struct {
		name string
		fail func()
		want []string
	}{
		{"a few", func() { fail(wire.CodePathNotFound, "c_1", 1); fail(wire.CodePathNotFound, wire.LocalID, 2) },
			[]string{"transfers retry t_1\n", "trash forget e_0 e_1 e_2\n", "!--missing"}},
		{"many", func() { fail(wire.CodePathNotFound, "c_1", 8); fail(wire.CodePathNotFound, wire.LocalID, 3) },
			[]string{"trash forget --missing c_1\n", "trash forget --missing local\n", "missing at another time", "!forget e_0"}},
		{"a server that cannot do it", func() { fail(wire.CodeCannotErase, "c_1", 2) },
			[]string{"!retry", "delete the folders of the trash with another program", "trash forget e_0 e_1\n", "!yourself"}},
		{"many there", func() { fail(wire.CodeCannotErase, "c_1", 11) }, []string{"!retry", "trash forget ID...\n"}},
		{"both", func() { fail(wire.CodeCannotErase, "c_1", 1); fail(wire.CodePathNotFound, wire.LocalID, 1) },
			[]string{"transfers retry t_1\n", "with: ", "trash forget e_0\n", "trash forget e_1\n"}},
		{"something else", func() { fail(wire.CodeRemoteDenied, "c_1", 1) }, []string{"transfers retry t_1\n", "!forget"}},
	} {
		entries, failed = nil, nil
		test.fail()
		f.queue.trash = map[string]wire.Trash{"": {Entries: entries, Totals: &wire.TrashTotals{Things: int64(len(entries)), Seen: "9-9"}}}
		f.queue.pages = map[string]wire.TransferItems{"failed": {Items: failed}}
		end := taking(wire.OperationErase, wire.TransferFinished, 0)
		end.Files = wire.FileCounts{Total: int64(len(failed)), Failed: int64(len(failed))}
		f.queue.set(end)
		r := f.run(t, "", "trash", "empty", "--yes")
		if r.code != exitError {
			t.Errorf("%s: %+v", test.name, r)
		}
		contains(t, test.name, r.out, test.want...)
	}
	// A move can be in vain for ever too.
	fail(wire.CodeCannotMove, "c_1", 1)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: failed[len(failed)-1:]}}
	end := taking(wire.OperationDelete, wire.TransferFinished, 0)
	end.Files.Failed = 1
	f.queue.set(end)
	for _, args := range [][]string{{"rm", "c_1:docs"}, {"transfers", "t_1"}} {
		contains(t, args[0], f.run(t, "", args...).out, "failed: ", "!retry")
	}
}

// With --yes, what has come into the trash meanwhile goes too. But the command does not try it for ever.
func TestTrashThatGrows(t *testing.T) {
	for refusals, want := range map[int]int{1: exitOK, 2: exitOK, 3: exitError} {
		f := startFake(t)
		f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
		totals := wire.TrashTotals{Things: 1, Seen: "seen 0"}
		f.queue.trash = map[string]wire.Trash{"": {Totals: &totals}}
		f.queue.refuse = func() error {
			if n := len(f.queue.erases); n <= refusals {
				totals.Seen = fmt.Sprint("seen ", n)
				return wire.Errorf(wire.CodeChanged, "there is more in the trash")
			}
			return nil
		}
		r := f.run(t, "", "trash", "empty", "--yes")
		if r.code != want || len(f.queue.erases) != min(refusals+1, 3) {
			t.Errorf("%d times: got %+v after %d requests", refusals, r, len(f.queue.erases))
		}
		for i, e := range f.queue.erases {
			if e.All.Seen != fmt.Sprint("seen ", i) {
				t.Errorf("%d times: request %d has %q", refusals, i, e.All.Seen)
			}
		}
	}
}

func TestDeleteFromTrashWithoutAQuestion(t *testing.T) {
	f := startFake(t)
	f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
	r := f.run(t, "", "trash", "delete", "e_1", "e_2", "e_3", "--yes")
	if r.code != exitOK || r.out != "Deleted for good: 3\n" {
		t.Errorf("got %+v", r)
	}
	if want := []wire.EraseTrash{{IDs: []string{"e_1", "e_2", "e_3"}}}; !reflect.DeepEqual(f.queue.erases, want) {
		t.Errorf("sent %+v", f.queue.erases)
	}
}

func TestTotalsOfChosenThings(t *testing.T) {
	outer, inner, deep, beside := binned("e_1", "docs", wire.Folder, nil), binned("e_2", "docs/bin/a", wire.Folder, nil), binned("e_3", "docs/bin/a/bin/b", wire.File, ptr(int64(5))), binned("e_4", "docs2", wire.File, ptr(int64(7)))
	outer.Holds, inner.Holds = 4, 2
	elsewhere := outer
	elsewhere.Connection, elsewhere.Holds = "c_2", 1
	link, behind := binned("e_5", "shortcut", wire.Link, nil), binned("e_6", "shortcut/bin/c", wire.Folder, nil)
	behind.Holds = 3
	for _, test := range []struct {
		chosen []wire.TrashEntry
		want   wire.TrashTotals
	}{
		{[]wire.TrashEntry{beside}, wire.TrashTotals{Things: 1, Bytes: 7}},
		{[]wire.TrashEntry{outer}, wire.TrashTotals{Things: 1, Unsized: 1, Holds: 4}},
		{[]wire.TrashEntry{deep, outer, inner, beside}, wire.TrashTotals{Things: 4, Bytes: 12, Unsized: 2, Holds: 2}},
		{[]wire.TrashEntry{inner, elsewhere}, wire.TrashTotals{Things: 2, Unsized: 2, Holds: 3}},
		{[]wire.TrashEntry{link, behind}, wire.TrashTotals{Things: 2, Unsized: 2, Holds: 3}},
	} {
		if got := totalsOf(test.chosen); got != test.want {
			t.Errorf("got %+v, want %+v", got, test.want)
		}
	}
}

func TestForget(t *testing.T) {
	f := startFake(t)
	c := "c_1"
	for _, test := range []struct {
		args []string
		want wire.ForgetTrash
	}{
		{[]string{"e_1", "e_2"}, wire.ForgetTrash{IDs: []string{"e_1", "e_2"}}},
		{[]string{"--missing"}, wire.ForgetTrash{Missing: true}},
		{[]string{"--missing", "c_1"}, wire.ForgetTrash{Missing: true, Connection: &c}},
	} {
		r := f.run(t, "", append([]string{"trash", "forget"}, test.args...)...)
		if r.code != exitOK || r.out != "Taken off the list: 2\n" || f.queue.forget == nil || !reflect.DeepEqual(*f.queue.forget, test.want) {
			t.Errorf("%q: got %+v, sent %+v", test.args, r, f.queue.forget)
		}
	}
	if r := f.run(t, "", "trash", "forget", "e_1", "--json"); r.out != `{"removed":2}`+"\n" {
		t.Errorf("--json: %+v", r)
	}

	// With --missing, nobody has named the things, and afterwards no list has them any more.
	missing, denied, elsewhere := binned("e_1", "docs", wire.Folder, nil), binned("e_2", "b", wire.File, nil), binned("e_3", "srv/a", wire.File, nil)
	missing.Problem, denied.Problem = &wire.ErrorPayload{Code: wire.CodePathNotFound}, &wire.ErrorPayload{Code: wire.CodeRemoteDenied}
	elsewhere.Connection, elsewhere.Problem = wire.LocalID, missing.Problem
	const inOne, inOther = "c_1:docs/, in the trash at c_1:bin/docs\n", "/srv/a, in the trash at /bin/srv/a\n"
	for _, test := range []struct {
		args  []string
		keeps string // what has stayed, because another transfer works with it, for example
		want  string
	}{{nil, "", inOne + inOther}, {[]string{"c_1"}, "", inOne}, {nil, "e_1", inOther}} {
		f.queue.keeps = map[string]bool{test.keeps: true}
		f.queue.trash = map[string]wire.Trash{
			"":    {Entries: []wire.TrashEntry{missing, denied}, Next: ptr("+1")},
			"+1":  {Entries: []wire.TrashEntry{elsewhere, binned("e_4", "c", wire.File, nil)}},
			"c_1": {Entries: []wire.TrashEntry{missing, denied}},
		}
		if r := f.run(t, "", append([]string{"trash", "forget", "--missing"}, test.args...)...); r.code != exitOK || r.out != test.want+"Taken off the list: 2\n" {
			t.Errorf("%+v: got %+v", test, r)
		}
	}
	if r := f.run(t, "", "trash", "forget", "--missing", "--json"); r.out != `{"removed":2}`+"\n" {
		t.Errorf("--missing --json: %+v", r)
	}

	f.queue.fail = map[string]error{"forget": wire.Errorf(wire.CodeBadRequest, "e_1 has no problem")}
	if r := f.run(t, "", "trash", "forget", "e_1"); r.code != exitError || !strings.Contains(r.errOut, "e_1 has no problem (bad_request)") {
		t.Errorf("refused: %+v", r)
	}
}

// Nothing is lost by asking for it again, while a paused one would keep hold of the rest.
func TestInterruptedErase(t *testing.T) {
	for _, args := range [][]string{{"trash", "empty", "--yes"}, {"trash", "delete", "e_1", "--yes"}} {
		f := startFake(t)
		f.queue.trash = map[string]wire.Trash{"": {Totals: &wire.TrashTotals{Things: 3, Seen: "9-3"}}}
		f.queue.set(taking(wire.OperationErase, wire.TransferActive, 1), taking(wire.OperationErase, wire.TransferCancelled, 1))
		r := f.interrupt(t, args...)
		if r.code != exitError || !f.queue.called("cancel t_1") || f.queue.called("pause t_1") {
			t.Errorf("%q: got %+v after the calls %q", args, r, f.queue.calls)
		}
		contains(t, "errors", r.errOut, "Stopped. The rest is still in the trash", "a part can be gone", "interrupted", "!paused", "!resume")
		contains(t, "output", r.out, "t_1: cancelled, 1 of 3 entries deleted for good\nDeleted for good: 1\n")

		// It has ended before the engine could stop it.
		f.queue.set(taking(wire.OperationErase, wire.TransferActive, 1), taking(wire.OperationErase, wire.TransferFinished, 3))
		if r = f.interrupt(t, args...); r.code != exitOK || strings.Contains(r.errOut, "Stopped") {
			t.Errorf("%q: at the end: %+v", args, r)
		}

		f.queue.set(taking(wire.OperationErase, wire.TransferActive, 1))
		f.queue.fail = map[string]error{"cancel t_1": wire.Errorf(wire.CodeInternal, "disk full")}
		if r = f.interrupt(t, args...); r.code != exitError {
			t.Errorf("%q: got %+v", args, r)
		}
		contains(t, "errors", r.errOut, "could not be stopped and may go on", "disk full", "transfers cancel t_1\n", "!Stopped")
	}
}

// As long as the engine has not got the request, Ctrl+C begins nothing. Afterwards it ends what has begun, also
// if the command was not to wait for the end.
func TestInterruptedAroundTheRequest(t *testing.T) {
	for _, args := range [][]string{{"trash", "empty", "--yes"}, {"trash", "delete", "e_1", "--yes"}, {"trash", "delete", "e_1", "--yes", "--detach"}} {
		for _, when := range []string{"at the start", "before the request", "during the request"} {
			f := startFake(t)
			f.queue.trash = map[string]wire.Trash{"": {Totals: &wire.TrashTotals{Things: 3, Seen: "9-3"}}}
			f.queue.set(taking(wire.OperationErase, wire.TransferCancelled, 1))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			interrupt := func() {
				cancel()
				<-ctx.Done()
			}
			switch when {
			case "at the start":
				cancel()
			case "before the request": // the engine has not answered yet
				f.asked = interrupt
			case "during the request":
				f.queue.refuse = func() error { interrupt(); return nil }
			}
			var out, errOut bytes.Buffer
			code := run(ctx, append([]string{"--home", f.home}, args...), os.Stdin, &out, &errOut)
			hasBegun := when == "during the request"
			if code != exitError || (len(f.queue.erases) == 1) != hasBegun || f.queue.called("cancel t_1") != hasBegun {
				t.Errorf("%q, %s: code %d, %s%s, sent %+v, calls %q", args, when, code, &out, &errOut, f.queue.erases, f.queue.calls)
			}
			contains(t, when, errOut.String(), "interrupted", "!has not answered")
		}
	}
}
