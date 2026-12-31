package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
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
		{"mv", "mv c_1:x/photos c_1:archive", large, "\"photos\" has 100,000 files, 5.50 TB." + how + requests + end, "nothing was moved"},
		{"rename", "rename c_1:x/photos new", large, "\"photos\" has 100,000 files, 5.50 TB." + how + requests + end, "it was not renamed"},
		{"rm", "rm c_1:x/photos", large, "\"photos\" has 100,000 files, 5.50 TB." + toTrash + requests + end, "nothing was deleted"},
		{"counted in part", "rm c_1:x/photos", part, "\"photos\" has at least 100,000 files, 5.50 TB." + toTrash + "That is at least 100,700 requests, ", "nothing was deleted"},
		{"the first number", "rm c_1:x/photos", first, "\"photos\" has 1,000 files, ", "nothing was deleted"},
		{"the first number of requests", "rm c_1:x/photos", single, "\"photos\" has 667 files, 5.50 TB." + toTrash + "That is about 10,005 requests, ", "nothing was deleted"},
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

// A service copies by itself only what it could also give a new name. That goes by the places, and not by the connections.
func TestCountingGoesByThePlaces(t *testing.T) {
	on := func(id, typ string, counts bool, bases ...wire.Reference) wire.Connection {
		return wire.Connection{ID: id, Label: id, Type: typ, Counts: counts, BuildsOn: bases}
	}
	for command, isCounted := range map[string]bool{
		"mv c_s3:b/x c_s3:b/archive":      true,
		"mv c_short:x c_s3:b/archive":     true,
		"mv c_s3:b/x c_short:archive":     true,
		"mv c_both:web/x c_short:archive": true,
		"mv c_both:web/x c_both:more":     true,
		"mv c_vault:x c_inner:":           true,
		"rename c_both:web/x new":         true,
		"rm c_both:web/x":                 true,
		"mv c_both:web/x c_both:photos":   false,
		"mv c_short:x c_nas:photos":       false,
		"mv c_short:x c_vault:":           false,
		"mv c_vault:x c_s3:b/archive":     false,
		"mv c_vault:x c_second:a":         false,
	} {
		f := startFake(t)
		f.listed = []wire.Connection{
			on("c_s3", "s3", true), on("c_nas", "sftp", false),
			on("c_short", "alias", true, wire.Reference{Connection: "c_s3", Path: "b/web"}),
			on("c_both", "combine", true, wire.Reference{Connection: "c_short", Name: "web"}, wire.Reference{Connection: "c_s3", Path: "b/more", Name: "more"}, wire.Reference{Connection: "c_nas", Path: "photos", Name: "photos"}),
			on("c_vault", "crypt", true, wire.Reference{Connection: "c_s3", Path: "b/vault"}),
			on("c_second", "crypt", true, wire.Reference{Connection: "c_s3", Path: "b/vault"}),
			on("c_inner", "alias", true, wire.Reference{Connection: "c_vault", Path: "a"}),
		}
		// Whoever counts what is copied through this computer would also hear that the service refuses it, and send nothing.
		f.sizes = map[string]wire.Size{}
		for _, path := range []string{"x", "b/x", "web/x"} {
			f.sizes[path] = wire.Size{Way: wire.WayCopy, Refused: &wire.ErrorPayload{Code: wire.CodeCannotMove, Message: "a file is archived"}}
		}
		f.queue.set(transferIn(wire.TransferFinished, 10))
		r := f.at(t, "", strings.Fields(command)...)
		if (f.sized != nil) != isCounted || (f.queue.created == nil) != isCounted || (r.code != exitOK) != isCounted {
			t.Errorf("%s: got %+v, asked for the size of %q, sent %+v", command, r, f.sized, f.queue.created)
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
	contains(t, "the question", r.errOut, "602 things have 1,101 files, 1.66 MB.", "That is about 5,919 requests, ")
	if want := []string{"x/docs folder delete", "x/both  delete", "x/0 file delete"}; r.code != exitOK || !slices.Equal(f.sized, want) || f.lists != 1 {
		t.Errorf("code %d, asked for %q and read %d lists, want %q", r.code, f.sized, f.lists, want)
	}
}

// asked returns the number of requests in a question.
func asked(t *testing.T, r result) (requests int64) {
	t.Helper()
	_, number, _ := strings.Cut(r.errOut, "That is ")
	number = strings.TrimPrefix(strings.TrimPrefix(number, "about "), "at least ")
	number, _, isThere := strings.Cut(number, " requests")
	requests, err := strconv.ParseInt(strings.ReplaceAll(number, ",", ""), 10, 64)
	if !isThere || err != nil {
		t.Errorf("no number of requests: %+v", r)
	}
	return requests
}

// A large file is copied in parts, and each part is a request. So one file does not stand for all others, but the engine is not
// asked about each of them either.
func TestCountingLargeFiles(t *testing.T) {
	const gib = 1 << 30
	copied := func(bytes int64) wire.Size { // as the engine counts it, with parts of 512 MiB from 5 GiB on
		size := wire.Size{Way: wire.WayCopy, Objects: 1, Bytes: bytes, Complete: true, Requests: 15}
		if bytes >= 5*gib {
			size.Requests += 5 + (bytes-1)/(gib/2) + 1
		}
		return size
	}
	several := func(n int, bytes func(i int) int64) (all []int64) {
		for i := range n {
			all = append(all, bytes(i))
		}
		return all
	}
	for name, test := range map[string]struct {
		files   []int64
		most    int  // how many of them the engine is asked about
		isExact bool // whether the number is that of the engine
	}{
		"a small one first":         {append([]int64{1024}, several(10, func(int) int64 { return 512 * gib })...), 2, true},
		"a small one at the end":    {append(several(10, func(int) int64 { return 512 * gib }), 1024), 2, true},
		"one large among small":     {append(several(999, func(i int) int64 { return int64(i) * 1e6 }), 5000*gib), 3, true},
		"many that are large":       {several(1000, func(i int) int64 { return (5 + int64(i)%46) * gib }), 6, false},
		"of every size":             {several(3000, func(i int) int64 { return 1 << (i % 43) }), 16, false},
		"only small ones":           {several(1000, func(i int) int64 { return int64(i) * 1024 }), 2, true},
		"many that are empty":       {append(several(1000, func(int) int64 { return 0 }), 1024), 2, true},
		"none of the sizes is said": {append(several(9, func(int) int64 { return -1000 * gib }), several(3, func(int) int64 { return -5000 * gib })...), 12, true},
		// The list has 0 for the empty one too, but there that is true.
		"none is said, and the first is empty": {append([]int64{0}, several(11, func(int) int64 { return -1000 * gib })...), 12, true},
		"none is said, and the last is empty":  {append(several(11, func(int) int64 { return -1000 * gib }), 0), 12, true},
	} {
		f := startFake(t)
		f.counts, f.sizes = true, map[string]wire.Size{}
		args, want := []string{"rm"}, int64(0)
		for i, bytes := range test.files {
			path, listed := fmt.Sprint("x/", i), max(0, bytes) // in the lists of some services, there is no size
			args = append(args, "c_1:"+path)
			f.listing.Entries = append(f.listing.Entries, wire.Entry{Path: path, Kind: wire.File, Size: &listed})
			f.sizes[path] = copied(max(bytes, -bytes))
			want += f.sizes[path].Requests
		}
		f.queue.set(transferIn(wire.TransferFinished, 10))
		r := f.at(t, "n\n", args...)
		if got := asked(t, r); got < want || got > 2*want || test.isExact && got != want {
			t.Errorf("%s: the question is about %d requests, want %d", name, got, want)
		}
		if len(f.sized) > test.most {
			t.Errorf("%s: the engine was asked about %d files", name, len(f.sized))
		}

		// What is "at least" is not too much either.
		f.sizes["y/docs"], f.sized = wire.Size{Way: wire.WayCopy, Objects: 5}, nil
		if got := asked(t, f.at(t, "n\n", append(args, "c_1:y/docs")...)); got > want {
			t.Errorf("%s: the question is about at least %d requests, and there are %d", name, got, want)
		}
	}
}

// An answer that nobody can read does not say that nothing is copied.
func TestCountingWithoutAnAnswer(t *testing.T) {
	for _, route := range []string{"/connections/c_1", "/connections/c_1/size"} {
		for command, isKnown := range map[string]bool{"rm c_1:photos": false, "mv c_1:a c_1:photos c_1:new": false, "rename c_1:photos new": false, "rm --yes c_1:photos": true} {
			f := startFake(t)
			f.counts, f.sizes = true, map[string]wire.Size{"photos": {Way: wire.WayCopy, Objects: 5000, Complete: true}}
			f.queue.set(transferIn(wire.TransferFinished, 10))
			engine := f.server.Config.Handler
			f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, route) {
					w.Header().Set("Content-Length", "100") // and then it ends
				}
				engine.ServeHTTP(w, r)
			})
			r := f.at(t, "", strings.Fields(command)...)
			if isKnown != (r.code == exitOK) || isKnown != (f.queue.created != nil) || isKnown == strings.Contains(r.errOut, "answer is incomplete") {
				t.Errorf("%s, without %s: got %+v, sent %+v", command, route, r, f.queue.created)
			}
		}
	}

	// Nothing is copied from a connection that is not there, and the transfer says so.
	f := startFake(t)
	f.lost = wire.Errorf(wire.CodeNotFound, "no such connection")
	f.queue.set(transferIn(wire.TransferFinished, 10))
	if r := f.at(t, "", "rm", "c_1:photos"); r.code != exitOK || f.queue.created == nil {
		t.Errorf("without a connection: got %+v", r)
	}
	f.lost, f.queue.created = wire.Errorf(wire.CodeInternal, "the list of connections cannot be read"), nil
	if r := f.at(t, "", "rm", "c_1:photos"); r.code != exitError || f.queue.created != nil {
		t.Errorf("without a list: got %+v, sent %+v", r, f.queue.created)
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
