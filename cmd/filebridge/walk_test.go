package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeWalks gives one answer after the other, and the last one again and again.
type fakeWalks struct {
	mu      sync.Mutex
	answers []wire.Walk
	begun   string // what Start was asked for
	cursors []string
	allowed int // calls of GoOn
	stopped []string
	noStart error
	starts  func() // is called while a walk begins
	noGet   error  // when there are no more answers
	asked   func() // called by Get, if set
}

func (f *fakeWalks) Start(_ context.Context, n wire.NewWalk) (wire.Walk, error) {
	text, _ := json.Marshal(n)
	f.begun = string(text)
	if f.starts != nil {
		f.starts()
	}
	return wire.Walk{ID: "w_1", State: wire.WalkWorking}, f.noStart
}

func (f *fakeWalks) Get(id, cursor string) (wire.Walk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursors = append(f.cursors, cursor)
	if f.asked != nil {
		f.asked()
	}
	if len(f.answers) == 0 {
		return wire.Walk{}, f.noGet
	}
	w := f.answers[0]
	if len(f.answers) > 1 || f.noGet != nil {
		f.answers = f.answers[1:]
	}
	w.ID = id
	return w, nil
}

func (f *fakeWalks) GoOn(string) error {
	f.allowed++
	return nil
}

func (f *fakeWalks) Stop(id string) { f.stopped = append(f.stopped, id) }

func found(paths ...string) (hits []wire.Hit) {
	for _, path := range paths {
		size, mtime := int64(1234), time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
		e := wire.Entry{Name: path[strings.LastIndex(path, "/")+1:], Path: path, Kind: wire.File, Size: &size, MTime: &mtime}
		if strings.HasSuffix(path, "folder") {
			e.Kind, e.Size = wire.Folder, nil
		}
		hits = append(hits, wire.Hit{Entry: e, Connection: "c_1"})
	}
	return hits
}

func TestFind(t *testing.T) {
	unread := []wire.Problem{{Location: wire.Location{Connection: "c_1", Path: "docs/private"}, Error: wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "permission denied\x1b[2J"}}}
	done := wire.Walk{State: wire.WalkDone, IsProven: true}
	missing, unknown, unproven, away, moved := done, done, done, done, done
	missing.Unread, missing.Problems = 1, unread
	unknown.Unknown, unproven.IsProven = 1200, false
	away.State, away.Reason, away.Unread = wire.WalkStopped, &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "no route"}, 7
	moved.State, moved.Reason = wire.WalkStopped, &wire.ErrorPayload{Code: wire.CodeChanged, Message: "This connection was changed meanwhile."}
	page := func(next string, hits ...wire.Hit) wire.Walk {
		return wire.Walk{State: wire.WalkWorking, IsProven: true, Hits: hits, Next: &next}
	}
	last := done
	last.Hits = found("docs/c")
	for name, test := range map[string]struct {
		answers []wire.Walk
		args    string
		out     string
		errOut  []string
		code    int
		cursors []string
	}{
		"nothing": {[]wire.Walk{done}, "", "", nil, 0, []string{""}},
		"pages": {[]wire.Walk{page("0"), page("2", found("docs/a\nb", "docs/folder")...), page("2"), last}, "", "c_1:docs/a\\x0ab\nc_1:docs/folder\nc_1:docs/c\n", nil, 0,
			[]string{"", "0", "2", "2"}},
		"long": {[]wire.Walk{page("2", found("docs/a", "docs/folder")...), done}, "--long",
			"          1234  2026-12-01 10:00:00  c_1:docs/a\n             -  2026-12-01 10:00:00  c_1:docs/folder/\n", nil, 0, []string{"", "2"}},
		"a folder that cannot be read": {[]wire.Walk{page("1", found("docs/a")...), missing}, "", "c_1:docs/a\n",
			[]string{"Not read: c_1:docs/private: permission denied\\x1b[2J\n", "Warning: 1 folder was not read, or not wholly\n", "filebridge: there can be more than what was found\n"}, 1, []string{"", "1"}},
		"no times":             {[]wire.Walk{unknown}, "--newer 2026-12-01", "", []string{"the time of 1,200 files and folders, so nobody knows whether they fit"}, 1, []string{""}},
		"never proven":         {[]wire.Walk{unproven}, "", "", []string{"Warning: This server never says whether a list is complete\n"}, 1, []string{""}},
		"given up":             {[]wire.Walk{away}, "", "", []string{"The server was away for too long: no route\n", "7 folders were not read"}, 1, []string{""}},
		"a changed connection": {[]wire.Walk{moved}, "", "", []string{"Warning: This connection was changed meanwhile.\n"}, 1, []string{""}},
		"away for a while": {[]wire.Walk{{State: wire.WalkWaiting, Reason: away.Reason}, {State: wire.WalkWaiting, Reason: away.Reason}, page("1", found("docs/a")...), done}, "",
			"c_1:docs/a\n", []string{"Waiting: no route\n"}, 0, []string{"", "", "", "1"}},
		"a wrong password": {[]wire.Walk{{State: wire.WalkWaiting, Reason: &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "the server refuses the password"}}}, "",
			"", []string{"the server refuses the password (remote_auth_failed)\n"}, 1, []string{""}},
		"many requests": {[]wire.Walk{{State: wire.WalkAsks, Requests: 10_000, Hits: found("docs/a"), Next: new("1")}, {State: wire.WalkAsks, Requests: 10_000, Next: new("1")}}, "",
			"c_1:docs/a\n", []string{"filebridge: This has sent 10,000 requests, and the service may charge for them. It ends here; to go on without a question, use --yes\n"}, 1, []string{"", "1"}},
	} {
		f := startFake(t)
		f.walks.answers = test.answers
		r := f.run(t, "", append([]string{"find", "c_1:docs/"}, strings.Fields(test.args)...)...)
		if r.out != test.out || r.code != test.code || test.errOut == nil && r.errOut != "" {
			t.Errorf("%s: got %+v", name, r)
		}
		contains(t, name, r.errOut, test.errOut...)
		if strings.Count(r.errOut, "Waiting: ") > 1 {
			t.Errorf("%s: it says more than once why it waits: %s", name, r.errOut)
		}
		if !slices.Equal(f.walks.cursors, test.cursors) || !slices.Equal(f.walks.stopped, []string{"w_1"}) || f.walks.allowed != 0 {
			t.Errorf("%s: asked for %q, stopped %q", name, f.walks.cursors, f.walks.stopped)
		}
	}

	f := startFake(t)
	f.walks.answers = []wire.Walk{page("0"), page("1", found("docs/a")...), missing}
	r := f.run(t, "", "--json", "find", "c_1:docs")
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"path":"docs/a"`) || !strings.Contains(lines[1], `"state":"done"`) || r.code != exitError || strings.Contains(r.errOut, "Not read") {
		t.Errorf("with --json: %+v", r)
	}
	f.walks.answers = []wire.Walk{{State: wire.WalkAsks, Requests: 10_000}, done}
	if r = f.run(t, "", "find", "c_1:docs", "--yes"); r.code != exitOK || r.errOut != "" || f.walks.allowed != 1 {
		t.Errorf("with --yes: %+v, and %d answers", r, f.walks.allowed)
	}
	f.walks.answers, f.walks.noGet = []wire.Walk{page("1", found("docs/a")...)}, wire.Errorf(wire.CodeNotFound, "this search is over")
	if r = f.run(t, "", "find", "c_1:docs"); r.code != exitError || r.out != "c_1:docs/a\n" || !strings.Contains(r.errOut, "this search is over") {
		t.Errorf("a search that was forgotten: %+v", r)
	}
	f.walks.noStart = wire.Errorf(wire.CodeInUse, "there are 16 searches")
	if r = f.run(t, "", "find", "c_1:docs"); r.code != exitError || !strings.Contains(r.errOut, "there are 16 searches (in_use)") {
		t.Errorf("too many searches: %+v", r)
	}
}

// What was typed gets to the engine as it was meant, or nothing begins.
func TestWhatFindLooksFor(t *testing.T) {
	folder := t.TempDir()
	day := func(text string) string {
		at, err := time.ParseInLocation("2006-01-02 15:04", text, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return at.Format(time.RFC3339)
	}
	const all = `{"at":[{"connection":"c_1","path":""}],"find":{"hidden":true}}`
	for _, test := range []struct {
		args []string
		want string // empty for a mistake
	}{
		{[]string{"find", "c_1:"}, all},
		{[]string{"find", "c_1:/"}, all},
		{[]string{"find", folder, "İş*.pdf"}, `{"at":[{"connection":"local","path":"` + ours(folder) + `"}],"find":{"name":"İş*.pdf","hidden":true}}`},
		{[]string{"find", "c_1:a", "--files"}, `{"at":[{"connection":"c_1","path":"a"}],"find":{"kind":"file","hidden":true}}`},
		{[]string{"find", "c_1:a", "--folders", "x"}, `{"at":[{"connection":"c_1","path":"a"}],"find":{"name":"x","kind":"folder","hidden":true}}`},
		{[]string{"find", "c_1:", "--larger", "10M"}, strings.Replace(all, "true", `true,"larger":10485760`, 1)},
		{[]string{"find", "c_1:", "--larger", "1.5 GiB"}, strings.Replace(all, "true", `true,"larger":1610612736`, 1)},
		{[]string{"find", "c_1:", "--larger", "2kb"}, strings.Replace(all, "true", `true,"larger":2048`, 1)},
		{[]string{"find", "c_1:", "--larger", "300"}, strings.Replace(all, "true", `true,"larger":300`, 1)},
		{[]string{"find", "c_1:", "--larger", "0"}, strings.Replace(all, "true", `true,"larger":0`, 1)},
		{[]string{"find", "c_1:", "--newer", "2026-12-01"}, strings.Replace(all, "true", `true,"after":"`+day("2026-12-01 00:00")+`"`, 1)},
		{[]string{"find", "c_1:", "--newer", "2026-12-01 18:30"}, strings.Replace(all, "true", `true,"after":"`+day("2026-12-01 18:30")+`"`, 1)},
		{[]string{"size", "c_1:a/", "c_1:b"}, `{"at":[{"connection":"c_1","path":"a"},{"connection":"c_1","path":"b"}],"count":true}`},
		{[]string{"find"}, ""}, {[]string{"find", ""}, ""}, {[]string{"find", "c_1:", ""}, ""}, {[]string{"find", "c_1:", "a", "b"}, ""},
		{[]string{"find", "c_1:", "\xff"}, ""}, {[]string{"find", "c_1:", "--files", "--folders"}, ""}, {[]string{"size"}, ""},
		{[]string{"find", "c_1:", "--larger", "10X"}, ""}, {[]string{"find", "c_1:", "--larger", "-1"}, ""}, {[]string{"find", "c_1:", "--larger", "M"}, ""},
		{[]string{"find", "c_1:", "--larger", "10KM"}, ""}, {[]string{"find", "c_1:", "--larger", "9999999P"}, ""}, {[]string{"find", "c_1:", "--larger", "NaN"}, ""},
		{[]string{"find", "c_1:", "--larger", ""}, ""}, {[]string{"find", "c_1:", "--newer", ""}, ""},
		{[]string{"find", "c_1:", "--newer", "yesterday"}, ""}, {[]string{"find", "c_1:", "--newer", "2026-13-01"}, ""},
	} {
		f := startFake(t)
		f.walks.answers = []wire.Walk{{State: wire.WalkDone, IsProven: true}}
		r := f.run(t, "", test.args...)
		if f.walks.begun != test.want || (r.code == exitUsage) != (test.want == "") {
			t.Errorf("%q: got %+v, and the engine was asked for %s", test.args, r, f.walks.begun)
		}
	}
}

func TestSizeOfFolders(t *testing.T) {
	whole := wire.Walk{State: wire.WalkDone, IsProven: true, Bytes: 13314398618, Files: 3210, Folders: 118}
	single, bare, unread := whole, whole, whole
	single.Bytes, single.Files, single.Folders = 1, 1, 0
	bare.Unsized, unread.Unread = 2, 3
	asks := whole
	asks.State, asks.Requests = wire.WalkAsks, 10_000
	const mayBeMore = "filebridge: it can be more than what was counted\n"
	for name, test := range map[string]struct {
		answers []wire.Walk
		out     string
		errOut  string
		code    int
	}{
		"all":      {[]wire.Walk{{State: wire.WalkWorking, IsProven: true}, whole}, "12.4 GiB in 3,210 files and 118 folders\n", "", 0},
		"one file": {[]wire.Walk{single}, "1 B in 1 file and 0 folders\n", "", 0},
		"documents": {[]wire.Walk{bare}, "At least 12.4 GiB in 3,210 files and 118 folders\n",
			"Warning: The server does not show the size of 2 files, such as documents of Google\nfilebridge: it can be more than what was counted\n", 1},
		"unread":                           {[]wire.Walk{unread}, "At least 12.4 GiB in 3,210 files and 118 folders\n", "Warning: 3 folders were not read, or not wholly\nfilebridge: it can be more than what was counted\n", 1},
		"an empty folder of an FTP server": {[]wire.Walk{{State: wire.WalkDone}}, "At least 0 B in 0 files and 0 folders\n", "Warning: This server never says whether a list is complete\n" + mayBeMore, 1},
		"no folder at all":                 {[]wire.Walk{{State: wire.WalkDone, IsProven: true, Unread: 1}}, "", "Warning: 1 folder was not read, or not wholly\n" + mayBeMore, 1},
		"many requests": {[]wire.Walk{asks}, "At least 12.4 GiB in 3,210 files and 118 folders\n",
			"filebridge: This has sent 10,000 requests, and the service may charge for them. It ends here; to go on without a question, use --yes\n", 1},
	} {
		f := startFake(t)
		f.walks.answers = test.answers
		if r := f.run(t, "", "size", "c_1:photos"); r.out != test.out || r.errOut != test.errOut || r.code != test.code {
			t.Errorf("%s: got %+v", name, r)
		}
		f.walks.answers = []wire.Walk{test.answers[len(test.answers)-1]}
		r := f.run(t, "", "--json", "size", "c_1:photos")
		var got wire.Walk
		if err := json.Unmarshal([]byte(r.out), &got); name != "many requests" && (err != nil || got.Bytes != f.walks.answers[0].Bytes || strings.Count(r.out, "\n") != 1) || r.code != test.code {
			t.Errorf("%s with --json: %+v, %v", name, r, err)
		}
	}
}

// slowReader takes the first line, and then nothing for a while.
type slowReader struct {
	bytes.Buffer
	wait func()
}

func (s *slowReader) Write(p []byte) (int, error) {
	n, err := s.Buffer.Write(p)
	if s.wait != nil {
		s.wait()
		s.wait = nil
	}
	return n, err
}

// The engine forgets a search that nobody asks for. Who reads the list in a pager can take longer than that.
func TestSlowReader(t *testing.T) {
	stayPause = 5 * time.Millisecond
	t.Cleanup(func() { stayPause = time.Minute })
	f := startFake(t)
	f.walks.answers = []wire.Walk{{State: wire.WalkWorking, Hits: found("a"), Next: new("1")}, {State: wire.WalkDone, IsProven: true, Hits: found("b")}}
	out := &slowReader{wait: func() {
		for asked := 1; asked < 4; {
			time.Sleep(time.Millisecond)
			f.walks.mu.Lock()
			asked = len(f.walks.cursors)
			f.walks.mu.Unlock()
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if code := run(ctx, []string{"--home", f.home, "find", "c_1:"}, noInput(t), out, out); code != exitOK || out.String() != "c_1:a\nc_1:b\n" {
		t.Errorf("code %d, %s", code, out)
	}
	f.walks.mu.Lock() // the last question can still be on its way
	defer f.walks.mu.Unlock()
	if !slices.Contains(f.walks.cursors, "1") {
		t.Errorf("asked for %q", f.walks.cursors)
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: "|1", Err: syscall.EPIPE}
}

func TestFindEndsEarly(t *testing.T) {
	f := startFake(t)
	f.walks.answers = []wire.Walk{{State: wire.WalkWorking, Hits: found("a"), Next: new("1")}}
	var errOut bytes.Buffer
	if code := run(t.Context(), []string{"--home", f.home, "find", "c_1:"}, noInput(t), brokenPipe{}, &errOut); code != exitError || errOut.String() != "filebridge: nobody reads the list any more, so the search was stopped\n" {
		t.Errorf("code %d, %s", code, &errOut)
	}
	f.walks.answers = []wire.Walk{{State: wire.WalkDone, IsProven: true}}
	if code := run(t.Context(), []string{"--home", f.home, "size", "c_1:"}, noInput(t), brokenPipe{}, io.Discard); code != exitError {
		t.Errorf("a size that nobody could write down: code %d", code)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	f.walks.asked = func() { cancel(errors.New("Ctrl+C")) } // not before the walk has begun, however slow this computer is
	f.walks.answers = []wire.Walk{{State: wire.WalkWorking, Bytes: 7, Files: 1}}
	var out bytes.Buffer
	errOut.Reset()
	if code := run(ctx, []string{"--home", f.home, "size", "c_1:"}, noInput(t), &out, &errOut); code != exitError || errOut.String() != "filebridge: interrupted\n" || out.Len() > 0 {
		t.Errorf("code %d, %s%s", code, &out, &errOut)
	}
	// It comes before the engine has said which walk it is.
	ctx, cancel = context.WithCancelCause(t.Context())
	f.walks.starts = func() { cancel(errors.New("Ctrl+C")) }
	errOut.Reset()
	if code := run(ctx, []string{"--home", f.home, "size", "c_1:"}, noInput(t), &out, &errOut); code != exitError || errOut.String() != "filebridge: interrupted\n" || out.Len() > 0 {
		t.Errorf("right at the beginning: code %d, %s%s", code, &out, &errOut)
	}
	if fmt.Sprint(f.walks.stopped) != "[w_1 w_1 w_1 w_1]" {
		t.Errorf("stopped %q", f.walks.stopped)
	}
}
