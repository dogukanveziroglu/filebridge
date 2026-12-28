package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// at runs the program at a terminal at which somebody has typed something already.
func (f *fakeEngine) at(t *testing.T, typed string, args ...string) result {
	t.Helper()
	user, program := openTerminal(t)
	if _, err := user.WriteString(typed); err != nil {
		t.Fatal(err)
	}
	return runWith(t, program, append([]string{"--home", f.home}, args...)...)
}

func TestQuestionBeforeManyCopies(t *testing.T) {
	const (
		how      = " This service cannot rename, so it copies every file, and then the original goes.\n"
		toTrash  = " This service cannot rename, so it copies every file to the trash, and then the original goes.\n"
		requests = "That is about 100,700 requests, and it can charge for them.\n"
		end      = "If the bucket keeps versions, the old ones stay under the old name and take up space.\n" +
			"Files with an encryption key or rights of their own get those of the bucket. So do files with a storage class\n" +
			"that filebridge does not know, such as NEARLINE.\nGo on? [y/N] "
	)
	large := wire.Size{Way: wire.WayCopy, Objects: 100000, Bytes: 5 << 40, Complete: true, Requests: 100700}
	part := large
	part.Complete = false
	few, first, single := large, large, large
	few.Objects, few.Requests, first.Objects, first.Requests = 999, 9999, 1000, 1015
	single.Objects, single.Requests = 667, 10005 // files that were chosen one by one
	for _, test := range []struct {
		name, command string
		size          wire.Size
		question      string // empty: nobody is asked
		refused       string // what it says after a no
	}{
		{"mv", "mv c_1:x/photos c_1:archive", large, "\"photos\" has 100,000 files, 5.0 TiB." + how + requests + end, "nothing was moved"},
		{"rename", "rename c_1:x/photos new", large, "\"photos\" has 100,000 files, 5.0 TiB." + how + requests + end, "it was not renamed"},
		{"rm", "rm c_1:x/photos", large, "\"photos\" has 100,000 files, 5.0 TiB." + toTrash + requests + end, "nothing was deleted"},
		{"counted in part", "rm c_1:x/photos", part, "\"photos\" has at least 100,000 files, 5.0 TiB." + toTrash + "That is at least 100,700 requests, ", "nothing was deleted"},
		{"the first number", "rm c_1:x/photos", first, "\"photos\" has 1,000 files, ", "nothing was deleted"},
		{"the first number of requests", "rm c_1:x/photos", single, "\"photos\" has 667 files, 5.0 TiB." + toTrash + "That is about 10,005 requests, ", "nothing was deleted"},
		{"few", "rm c_1:x/photos", few, "", ""},
		{"kept as versions", "rm c_1:x/photos", wire.Size{Way: wire.WayVersions}, "", ""},
	} {
		for typed, agrees := range map[string]bool{"y\n": true, " YES \n": true, "\n": false, "n\n": false, "yo\n": false, "\x04": false} {
			f := startFake(t)
			f.counts, f.sizes = true, map[string]wire.Size{"x/photos": test.size}
			f.queue.set(transferIn(wire.TransferFinished, 10))
			r := f.at(t, typed, strings.Fields(test.command)...)
			if test.question == "" {
				agrees = true
			}
			if !strings.Contains(r.errOut, test.question) || strings.Contains(r.errOut, "Go on?") != (test.question != "") {
				t.Errorf("%s: the question is\n%s\nwant\n%s", test.name, r.errOut, test.question)
			}
			if agrees != (f.queue.created != nil) || agrees != (r.code == exitOK) || !agrees && !strings.Contains(r.errOut, "filebridge: "+test.refused+"\n") {
				t.Errorf("%s, %q: got %+v, sent %+v", test.name, typed, r, f.queue.created)
			}
			if len(f.sized) != 1 {
				t.Errorf("%s: asked for %q", test.name, f.sized)
			}
		}
	}
}

// Who has nothing to decide is not asked, and the engine counts nothing.
func TestNoCountingWithoutNeed(t *testing.T) {
	for name, test := range map[string]struct {
		command string
		isStore bool
	}{
		"no object store":       {"rm c_1:photos", false},
		"--yes":                 {"rm --yes c_1:photos", true},
		"--json":                {"rm --json c_1:photos", true},
		"to another connection": {"mv c_1:photos c_2:archive", true},
		"from this computer":    {"rm /photos", true},
		"a copy":                {"cp c_1:photos c_1:archive", true},
	} {
		f := startFake(t)
		f.counts, f.sizes = test.isStore, map[string]wire.Size{"photos": {Way: wire.WayCopy, Objects: 5000, Complete: true}}
		f.queue.set(transferIn(wire.TransferFinished, 10))
		r := f.at(t, "", strings.Fields(test.command)...)
		if r.code != exitOK || f.queue.created == nil || f.sized != nil {
			t.Errorf("%s: got %+v, asked for %q", name, r, f.sized)
		}
	}
}

// What certainly cannot be done begins no transfer. Everything else is up to the transfer.
func TestRefusedBeforeTheQuestion(t *testing.T) {
	refused := wire.Size{Way: wire.WayNone, Refused: &wire.ErrorPayload{Code: wire.CodeCannotMove, Message: "an option is in the way"}}
	f := startFake(t)
	f.counts, f.sizes = true, map[string]wire.Size{"photos": refused, "docs": {Way: wire.WayCopy, Objects: 2000, Complete: true}}
	f.queue.set(transferIn(wire.TransferFinished, 10))
	r := f.at(t, "", "rename", "c_1:photos", "new")
	if r.code != exitError || f.queue.created != nil {
		t.Errorf("one thing: got %+v, sent %+v", r, f.queue.created)
	}
	contains(t, "errors", r.errOut, "filebridge: an option is in the way (cannot_move)\n")

	r = f.at(t, "y\n", "rm", "c_1:photos", "c_1:docs")
	if r.code != exitOK || f.queue.created == nil {
		t.Errorf("two things: got %+v", r)
	}
	contains(t, "errors", r.errOut, "\"docs\" has 2,000 files, ", "!in the way")
	if f.lists != 0 { // the folder can have a million others
		t.Errorf("for two things, %d lists were read", f.lists)
	}

	// What is not there is not copied.
	f.queue.created, f.sizeErr = nil, wire.Errorf(wire.CodePathNotFound, "it does not exist")
	if r := f.at(t, "", "rm", "c_1:gone"); r.code != exitOK || f.queue.created == nil || strings.Contains(r.errOut, "Go on?") {
		t.Errorf("without a file: got %+v", r)
	}
}

// What nobody can count can be as large as anything.
func TestQuestionWithoutANumber(t *testing.T) {
	const (
		how     = " This service cannot rename, so it copies every file, and then the original goes.\nThat can be very many requests, and it can charge for them.\n"
		toTrash = " This service cannot rename, so unless the bucket keeps versions, it copies every file to the trash, and then the original goes.\nThat can be very many requests, "
	)
	for command, question := range map[string]string{
		"rename c_1:x/photos new":               "Nobody knows how much \"photos\" has: the service does not answer." + how,
		"mv c_1:x/photos c_1:x/b c_1:new":       "Nobody knows how much 2 things have: the service does not answer." + how,
		"rm c_1:x/photos":                       "Nobody knows how much \"photos\" has: the service does not answer." + toTrash,
		"rm c_1:x/small c_1:x/photos c_1:x/b":   "3 things have at least 5 files, 5 B. This service cannot rename, so unless the bucket keeps versions,",
		"rm c_1:kept/a c_1:x/photos c_1:kept/b": "Nobody knows how much \"photos\" has: the service does not answer." + toTrash,
	} {
		for typed, agrees := range map[string]bool{"y\n": true, "n\n": false} {
			f := startFake(t)
			f.counts, f.sizes = true, map[string]wire.Size{
				"x/small": {Way: wire.WayCopy, Objects: 5, Bytes: 5, Complete: true, Requests: 20}, "kept/a": {Way: wire.WayVersions, Complete: true},
			}
			f.sizeErr = wire.Errorf(wire.CodeRemoteUnreachable, "the service does not answer.")
			f.queue.set(transferIn(wire.TransferFinished, 10))
			r := f.at(t, typed, strings.Fields(command)...)
			if !strings.Contains(r.errOut, question) || !strings.Contains(r.errOut, "such as NEARLINE.\nGo on? [y/N] ") {
				t.Errorf("%s: the question is\n%s\nwant\n%s", command, r.errOut, question)
			}
			if agrees != (f.queue.created != nil) || agrees != (r.code == exitOK) {
				t.Errorf("%s, %q: got %+v, sent %+v", command, typed, r, f.queue.created)
			}
			if last := f.sized[len(f.sized)-1]; !strings.HasPrefix(last, "x/photos ") {
				t.Errorf("%s: asked for %q, and that would only wait for the same service", command, last)
			}
		}
	}
}

// The list of a folder has the sizes of its files, so nobody asks for each of them.
func TestCountingManyFiles(t *testing.T) {
	f := startFake(t)
	f.counts = true
	f.sizes = map[string]wire.Size{
		"x/0":    {Way: wire.WayCopy, Objects: 1, Bytes: 1024, Complete: true, Requests: 9},
		"x/docs": {Way: wire.WayCopy, Objects: 500, Bytes: 1 << 20, Complete: true, Requests: 510},
		"x/both": {Way: wire.WayCopy, Objects: 1, Bytes: 0, Complete: true, Requests: 9},
	}
	args := []string{"rm", "c_1:x/docs", "c_1:x/both"}
	f.listing.Entries = []wire.Entry{
		{Path: "x/docs", Kind: wire.Folder}, {Path: "x/both", Kind: wire.Folder}, {Path: "x/both", Kind: wire.File, Size: ptr(int64(1))},
	}
	for i := range 600 {
		path := fmt.Sprint("x/", i)
		args = append(args, "c_1:"+path)
		f.listing.Entries = append(f.listing.Entries, wire.Entry{Path: path, Kind: wire.File, Size: ptr(int64(1024))})
	}
	f.queue.set(transferIn(wire.TransferFinished, 10))
	r := f.at(t, "y\n", args...)
	contains(t, "the question", r.errOut, "602 things have 1,101 files, 1.6 MiB.", "That is about 5,919 requests, ")
	if want := []string{"x/docs folder delete", "x/both  delete", "x/0 file delete"}; r.code != exitOK || !slices.Equal(f.sized, want) || f.lists != 1 {
		t.Errorf("code %d, asked for %q and read %d lists, want %q", r.code, f.sized, f.lists, want)
	}
}

// Nobody waits for a long time until he can answer: what was not counted is "at least".
func TestCountingEnds(t *testing.T) {
	limit := countingLimit
	t.Cleanup(func() { countingLimit = limit })
	f := startFake(t)
	f.counts, f.sizes = true, map[string]wire.Size{}
	args := []string{"rm"}
	for i := range fewThings + 1 {
		path := fmt.Sprint("x/", i)
		args = append(args, "c_1:"+path)
		f.sizes[path] = wire.Size{Way: wire.WayCopy, Objects: 5, Complete: true, Requests: 9}
	}
	f.queue.set(transferIn(wire.TransferFinished, 10))

	countingLimit = -1 // over before it begins, also for the list, which would say that this is a file
	f.listing.Entries = []wire.Entry{{Path: "x/0", Kind: wire.File, Size: ptr(int64(1))}}
	r := f.at(t, "y\n", args...)
	contains(t, "after the time", r.errOut, "11 things have at least 5 files, ", "That is at least 9 requests, ")
	if want := []string{"x/0  delete"}; r.code != exitOK || !slices.Equal(f.sized, want) {
		t.Errorf("after the time: code %d, asked for %q", r.code, f.sized)
	}
	f.sizes["x/0"] = wire.Size{Way: wire.WayVersions, Complete: true}
	if r := f.at(t, "", args...); r.code != exitOK || strings.Contains(r.errOut, "Go on?") {
		t.Errorf("after the time, with versions: got %+v", r)
	}
	f.sizes["x/0"] = f.sizes["x/1"]

	countingLimit, f.sized, f.challenge = limit, nil, &wire.Challenge{ID: "ch"} // which nobody answers, so there is no list
	if r := f.at(t, "", args...); r.code != exitOK || len(f.sized) != fewThings+1 || strings.Contains(r.errOut, "Go on?") {
		t.Errorf("without a list: got %+v, asked for %q", r, f.sized)
	}
}

// What was refused or is not there says nothing about the others when the time is over, and one bucket says nothing about another.
// The question is only about what can be copied.
func TestCountingEndsWithoutANumber(t *testing.T) {
	limit := countingLimit
	t.Cleanup(func() { countingLimit = limit })
	countingLimit = -1
	const (
		photos  = "Nobody knows how much \"photos\" has: counting takes too long. This service cannot rename, so "
		two     = "Nobody knows how much 2 things have: counting takes too long. This service cannot rename, so "
		toTrash = "unless the bucket keeps versions, it copies every file to the trash, "
	)
	for command, test := range map[string]struct {
		question string // empty: nobody is asked
		sized    []string
	}{
		"mv c_1:x/archived c_1:x/photos c_1:new":                 {photos + "it copies every file, ", []string{"x/archived  move"}},
		"rm c_1:x/archived c_1:x/photos":                         {photos + toTrash, []string{"x/archived  delete"}},
		"rm c_1:x/gone c_1:x/photos":                             {photos + toTrash, []string{"x/gone  delete"}},
		"rm c_1:kept/a c_1:kept/photos":                          {"", []string{"kept/a  delete"}},
		"rm c_1:kept/a c_1:kept/photos c_1:x/photos":             {photos + toTrash, []string{"kept/a  delete"}},
		"rm c_1:kept/a c_1:x/docs c_1:kept/b c_1:x/photos":       {two + toTrash, []string{"kept/a  delete"}},
		"rm c_one:kept/a c_one:x/photos c_one:x/docs":            {"", []string{"kept/a  delete"}},
		"rm c_one:kept/a c_one:x/photos c_1:x/photos":            {photos + toTrash, []string{"kept/a  delete"}},
		"rm c_1:x/photos/a c_1:x/photos c_1:x/photos":            {"\"photos\" has 100,000 files, ", []string{"x/photos  delete"}},
		"rm c_1:x/archived c_1:x/archived c_1:kept/a c_1:x/gone": {two + toTrash, []string{"x/archived  delete"}},
		// Nobody has asked the other bucket yet, so nobody knows whether it copies.
		"rm c_1:x/photos c_1:kept/a c_1:kept/b": {"3 things have at least 100,000 files, 0 B. This service cannot rename, so " + toTrash, []string{"x/photos  delete"}},
	} {
		f := startFake(t)
		f.counts, f.listed = true, []wire.Connection{{ID: "c_one", Type: "s3", Root: "bucket", Counts: true}}
		f.sizes = map[string]wire.Size{
			"x/archived": {Way: wire.WayCopy, Refused: &wire.ErrorPayload{Code: wire.CodeCannotMove, Message: "it is archived"}},
			"x/photos":   {Way: wire.WayCopy, Objects: 100000, Complete: true, Requests: 100700},
			"kept/a":     {Way: wire.WayVersions, Complete: true},
		}
		f.sizeErr = wire.Errorf(wire.CodePathNotFound, "it does not exist")
		f.queue.set(transferIn(wire.TransferFinished, 10))
		r := f.at(t, "n\n", strings.Fields(command)...)
		isAsked := test.question != ""
		if !strings.Contains(r.errOut, test.question) || isAsked != strings.Contains(r.errOut, "Go on?") || isAsked == (f.queue.created != nil) {
			t.Errorf("%s: got %+v, sent %+v", command, r, f.queue.created)
		}
		if !slices.Equal(f.sized, test.sized) {
			t.Errorf("%s: asked for %q", command, f.sized)
		}
	}
}

// The queue takes each thing once, and what is inside of another one goes along with it.
func TestThingsAreCountedOnce(t *testing.T) {
	for command, isMany := range map[string]bool{
		"rm c_1:photos c_1:photos":           false,
		"rm c_1:photos c_1:photos/2025":      false,
		"rm c_1:photos/2025 c_1:photos":      false,
		"rm c_1:photos c_1:photos2":          true,
		"rm c_1:photos/2025 c_1:photos/2026": true,
		"rm c_1:photos/2025 c_2:photos":      true,
	} {
		f := startFake(t)
		f.counts, f.sizes = true, map[string]wire.Size{}
		for _, path := range []string{"photos", "photos/2025", "photos/2026", "photos2"} {
			f.sizes[path] = wire.Size{Way: wire.WayCopy, Objects: 600, Complete: true, Requests: 620}
		}
		f.queue.set(transferIn(wire.TransferFinished, 10))
		r := f.at(t, "n\n", strings.Fields(command)...)
		if isMany != strings.Contains(r.errOut, "2 things have 1,200 files, ") || isMany == (f.queue.created != nil) {
			t.Errorf("%s: got %+v, sent %+v", command, r, f.queue.created)
		}
	}
}

// Somebody who waits is told for what.
func TestCountingTakesTime(t *testing.T) {
	f := startFake(t)
	f.counts, f.sizes = true, map[string]wire.Size{"photos": {Way: wire.WayCopy, Objects: 5, Complete: true}}
	f.queue.set(transferIn(wire.TransferFinished, 10))
	isSaid := make(chan struct{})
	f.sizing = isSaid
	_, program := openTerminal(t)
	screen := writerFunc(func(text []byte) (int, error) {
		if bytes.Contains(text, []byte("Counting the files")) {
			close(isSaid)
		}
		return len(text), nil
	})
	if code := run(t.Context(), []string{"--home", f.home, "rm", "c_1:photos"}, program, io.Discard, screen); code != exitOK || f.queue.created == nil {
		t.Errorf("code %d, sent %+v", code, f.queue.created)
	}
}

func TestInterruptedQuestion(t *testing.T) {
	f := startFake(t)
	f.counts, f.sizes = true, map[string]wire.Size{"photos": {Way: wire.WayCopy, Objects: 5000, Complete: true}}
	f.queue.set(transferIn(wire.TransferFinished, 10))
	_, program := openTerminal(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	screen := writerFunc(func(text []byte) (int, error) {
		if bytes.Contains(text, []byte("Go on?")) {
			cancel() // what Ctrl+C does
		}
		return len(text), nil
	})
	if code := run(ctx, []string{"--home", f.home, "rm", "c_1:photos"}, program, io.Discard, screen); code != exitError || f.queue.created != nil {
		t.Errorf("code %d, sent %+v", code, f.queue.created)
	}
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(text []byte) (int, error) { return w(text) }
