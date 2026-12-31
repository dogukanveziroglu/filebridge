package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeQueue has one transfer, which takes the next step whenever somebody asks for it.
type fakeQueue struct {
	mu        sync.Mutex
	steps     []wire.Transfer               // the last one stays
	pages     map[string]wire.TransferItems // by state and cursor
	trash     map[string]wire.Trash         // by connection, "deleted" or "replaced" and "of" a transfer if only that is asked for, and cursor
	which     wire.TrashFilter              // by the last Trash
	erases    []wire.EraseTrash
	forget    *wire.ForgetTrash
	forgotten []wire.TrashEntry // what ForgetEntries has taken off the list
	refuse    func() error      // the answer of EraseTrash, if set
	created   *wire.NewTransfer
	calls     []string
	fail      map[string]error         // the calls that fail
	after     map[string]wire.Transfer // how it is from a call on, such as "pause t_1"
	asked     func()                   // called by Get at its end, if set
}

func (q *fakeQueue) call(name string) (wire.Transfer, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls = append(q.calls, name)
	if err := q.fail[name]; err != nil {
		return wire.Transfer{}, err
	}
	if t, ok := q.after[name]; ok {
		q.steps = []wire.Transfer{t}
	}
	if len(q.steps) == 0 {
		return wire.Transfer{}, wire.Errorf(wire.CodeNotFound, "no such transfer")
	}
	return q.steps[0], nil
}

// set changes what the queue does next.
func (q *fakeQueue) set(steps ...wire.Transfer) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.steps = steps
}

func (q *fakeQueue) called(name string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Contains(q.calls, name)
}

func (q *fakeQueue) Create(_ context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	t, err := q.call("create")
	if err == nil {
		q.created = &n
	}
	return t, err
}

func (q *fakeQueue) List(context.Context) ([]wire.Transfer, error) {
	t, err := q.call("list")
	return []wire.Transfer{t}, err
}

func (q *fakeQueue) Get(_ context.Context, id string) (wire.Transfer, error) {
	t, err := q.call("get " + id)
	q.mu.Lock()
	if len(q.steps) > 1 {
		q.steps = q.steps[1:]
	}
	q.mu.Unlock()
	if q.asked != nil { // last, because what it does can lead to the next question at once
		q.asked()
	}
	return t, err
}

func (q *fakeQueue) Parts(_ context.Context, run string) ([]wire.Transfer, error) {
	t, err := q.call("parts " + run)
	return []wire.Transfer{t}, err
}

func (q *fakeQueue) Items(_ context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	_, err := q.call("items " + id)
	return q.pages[string(state)+cursor], err
}

func (q *fakeQueue) Chosen(_ context.Context, id, cursor string) (wire.TransferItems, error) {
	_, err := q.call("chosen " + id)
	return q.pages["chosen"+cursor], err
}

func (q *fakeQueue) Pause(_ context.Context, id string) (wire.Transfer, error) {
	return q.call("pause " + id)
}
func (q *fakeQueue) SetSpeed(_ context.Context, id string, limit int64) (wire.Transfer, error) {
	return q.call(fmt.Sprintf("speed %s %d", id, limit))
}
func (q *fakeQueue) Resume(_ context.Context, id string) (wire.Transfer, error) {
	return q.call("resume " + id)
}
func (q *fakeQueue) Cancel(_ context.Context, id string) (wire.Transfer, error) {
	return q.call("cancel " + id)
}
func (q *fakeQueue) Retry(_ context.Context, id string) (wire.Transfer, error) {
	return q.call("retry " + id)
}
func (q *fakeQueue) Remove(_ context.Context, id string) error {
	_, err := q.call("remove " + id)
	return err
}
func (q *fakeQueue) Clear(context.Context) (int, error) {
	_, err := q.call("clear")
	return 3, err
}
func (q *fakeQueue) Subscribe(func(wire.Transfer), func(string)) {}

func ptr[T any](v T) *T { return &v }

// transferIn returns a transfer of ten files in a state.
func transferIn(state wire.TransferState, done int64) wire.Transfer {
	return wire.Transfer{ID: "t_1", State: state, Scanned: true,
		Sources:   []wire.Location{{Connection: "c_1", Path: "docs"}, {Connection: "c_1", Path: "a.txt"}},
		Target:    &wire.Location{Connection: wire.LocalID, Path: ours("/srv/copy")},
		Files:     wire.FileCounts{Total: 10, Done: done},
		Bytes:     wire.ByteCounts{Total: 2048, Done: done * 100},
		CreatedAt: time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC),
	}
}

// finishWithProblems makes the transfer one that has ended with two skipped files and three failed ones.
func (q *fakeQueue) finishWithProblems() {
	end := transferIn(wire.TransferFinished, 5)
	end.Files.Skipped, end.Files.Failed = 2, 3
	end.FinishedAt = ptr(end.CreatedAt.Add(time.Minute))
	q.set(end)
	item := func(path, reason string) wire.TransferItem {
		return wire.TransferItem{Source: wire.Location{Connection: "c_1", Path: path}, Error: &wire.ErrorPayload{Message: reason}}
	}
	q.pages = map[string]wire.TransferItems{
		"skipped":  {Items: []wire.TransferItem{item("docs/link", "this is a symbolic link"), {Source: wire.Location{Connection: "c_1", Path: "docs/odd"}}}},
		"failed":   {Items: []wire.TransferItem{item("docs/one", "read error"), item("docs/two", "bad \x1b[2J")}, Next: ptr("+2")},
		"failed+2": {Items: []wire.TransferItem{item("docs/three", "it has changed")}},
	}
}

func TestParsePlace(t *testing.T) {
	if onWindows {
		t.Skip("paths are others there, see TestParsePlaceOnWindows")
	}
	user, folder := t.TempDir(), t.TempDir()
	t.Setenv("HOME", user)
	t.Chdir(folder)
	// The system can have a link in the path of its folder for temporary files.
	folder, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, make := range []error{
		os.MkdirAll("deep/inside", 0o700), os.Symlink("deep/inside", "link"),
		os.WriteFile("12:30", nil, 0o600), os.WriteFile("c_1:docs", nil, 0o600),
	} {
		if make != nil {
			t.Fatal(make)
		}
	}
	a := &app{connections: []wire.Connection{{ID: "c_1"}}}
	for _, test := range []struct{ arg, connection, path string }{
		{"c_1:", "c_1", ""},
		{"c_1:a b/ş:x", "c_1", "a b/ş:x"},
		{"c_1:~/x", "c_1", "~/x"},
		{"local:etc", wire.LocalID, "etc"},
		{"report.txt", wire.LocalID, folder + "/report.txt"},
		{"./12:30", wire.LocalID, folder + "/12:30"},
		{folder + "/12:30", wire.LocalID, folder + "/12:30"},
		{":x", wire.LocalID, folder + "/:x"},
		{".", wire.LocalID, folder},
		{"./sub//x/", wire.LocalID, folder + "/sub/x"},
		{"..", wire.LocalID, filepath.Dir(real)},
		{"link", wire.LocalID, folder + "/link"},
		{"link/..", wire.LocalID, real + "/deep"},
		{"link/../x/y", wire.LocalID, real + "/deep/x/y"},
		{"~", wire.LocalID, user},
		{"~/x", wire.LocalID, user + "/x"},
		{"~name/x", wire.LocalID, folder + "/~name/x"},
		{"/", wire.LocalID, ""},
		{"/../etc", wire.LocalID, "etc"},
		// A slash at the end means what the link leads to.
		{"link/", wire.LocalID, real + "/deep/inside"},
		{"link/.", wire.LocalID, real + "/deep/inside"},
		{"./deep/../link//", wire.LocalID, real + "/deep/inside"},
		// The engine writes some characters in another way, but only on this computer.
		{"a\nb", wire.LocalID, folder + "/a␊b"},
		{"a␊b", wire.LocalID, folder + "/a‛␊b"},
		{"\x01\t\x1f\x7f", wire.LocalID, folder + "/␁␉␟␡"},
		{"␁␉␟␡", wire.LocalID, folder + "/‛␁‛␉‛␟‛␡"},
		{"‛", wire.LocalID, folder + "/‛‛"},
		{"‛␊", wire.LocalID, folder + "/‛‛‛␊"},
		{"‛‛␀‛␀／‛／␠", wire.LocalID, folder + "/‛‛‛‛‛␀‛‛‛␀‛／‛‛‛／␠"},
		{"．/．．/．a", wire.LocalID, folder + "/‛．/‛．‛．/．a"},
		{"c_1:a␊b‛", "c_1", "a␊b‛"},
	} {
		got, err := a.parsePlace(t.Context(), test.arg)
		want := wire.Location{Connection: test.connection, Path: strings.TrimPrefix(test.path, "/")}
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", test.arg, got, err, want)
		}
	}
	for _, place := range []string{"/a\nb/␊/\x01␁\x7f␡/‛/‛‛/‛␀␀／/．", "c_1:a␊b"} {
		if at, err := a.parsePlace(t.Context(), place); err != nil || printPlace(at) != place {
			t.Errorf("%q: printed as %q, %v", place, printPlace(at), err)
		}
	}
	for arg, text := range map[string]string{
		"":           "empty",
		"x\xff":      `x\xff" is not valid UTF-8`,
		"c_1:x\xff":  `"c_1:x\xff" is not valid UTF-8`,
		"c_1:docs":   "./c_1:docs for the file on this computer",
		"missing/..": "missing",
	} {
		if got, err := a.parsePlace(t.Context(), arg); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%q: got %+v, %v; want an error with %q", arg, got, err, text)
		}
	}
	if err := errors.Join(os.Symlink("nowhere", "dead"), os.Mkdir("bad\xff", 0o700)); err != nil {
		t.Skipf("not every system can have such names: %v", err)
	}
	if got, err := a.parsePlace(t.Context(), "dead/"); err == nil {
		t.Errorf("a link that leads nowhere: %+v", got)
	}
	t.Chdir("bad\xff")
	if got, err := a.parsePlace(t.Context(), "a.txt"); err == nil || !strings.Contains(err.Error(), `bad\xff/a.txt" is not valid UTF-8`) {
		t.Errorf("below a folder that is not UTF-8: %+v, %v", got, err)
	}
	if got, err := a.parsePlace(t.Context(), "../x"); err != nil || got.Path != strings.TrimPrefix(real, "/")+"/x" {
		t.Errorf("next to a folder that is not UTF-8: %+v, %v", got, err)
	}
}

func TestCopy(t *testing.T) {
	f := startFake(t)
	scanning := transferIn(wire.TransferActive, 1)
	scanning.Scanned = false
	offline := transferIn(wire.TransferWaiting, 5)
	offline.Reason = &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "no route \x1b[2J", Retryable: true}
	f.queue.set(scanning, scanning, offline, transferIn(wire.TransferActive, 9), transferIn(wire.TransferFinished, 10))
	r := f.run(t, "", "cp", "c_1:docs", "c_1:a.txt", "/srv/copy")
	if r.code != exitOK {
		t.Errorf("exit code %d; %s", r.code, r.errOut)
	}
	want := &wire.NewTransfer{OnConflict: wire.KeepBoth, Target: scanning.Target, Sources: wire.Sources(scanning.Sources...)}
	if !reflect.DeepEqual(f.queue.created, want) {
		t.Errorf("sent %+v, want %+v", f.queue.created, want)
	}
	contains(t, "summary", r.out, "From:    c_1:docs\nFrom:    c_1:a.txt\nTo:      "+onScreen("/srv/copy")+"\n", "t_1: finished, 10 of 10 files copied")
	if want := "active, 1 of 10 files copied, 100 B of 2.05 kB, not all folders read yet, 10 files with 2.05 kB so far\n" +
		"waiting: no route \\x1b[2J, 5 of 10 files copied, 500 B of 2.05 kB\n" +
		"43%, 9 of 10 files copied, 900 B of 2.05 kB\n" +
		"finished, 10 of 10 files copied, 1.00 kB of 2.05 kB\n"; r.errOut != want {
		t.Errorf("progress:\n%s\nwant:\n%s", r.errOut, want)
	}

	if r := f.run(t, "", "cp", "--skip-existing", "c_1:docs", "/srv/copy"); r.code != exitOK || f.queue.created.OnConflict != wire.Skip {
		t.Errorf("--skip-existing: %+v, sent %+v", r, f.queue.created)
	}
}

func TestCopyWithProblems(t *testing.T) {
	f := startFake(t)
	f.queue.finishWithProblems()
	r := f.run(t, "", "cp", "c_1:docs", "/srv/copy")
	if r.code != exitError {
		t.Errorf("exit code %d", r.code)
	}
	contains(t, "summary", r.out, "skipped: c_1:docs/link: this is a symbolic link\n", "skipped: c_1:docs/odd: no reason is known\n",
		"failed: c_1:docs/one: read error\n", `failed: c_1:docs/two: bad \x1b[2J`+"\n", "failed: c_1:docs/three: it has changed\n",
		"5 of 10 files copied", "2 skipped, 3 failed", "transfers retry t_1\n")
	contains(t, "errors", r.errOut, "not everything was copied")

}

// A script goes by the exit code alone.
func TestExitCodesOfTransfers(t *testing.T) {
	f := startFake(t)
	const finished, cancelled, paused = wire.TransferFinished, wire.TransferCancelled, wire.TransferPaused
	cp, mv := []string{"cp", "c_1:docs", "/srv/copy"}, []string{"mv", "c_1:docs", "c_1:archive"}
	for name, test := range map[string]struct {
		state wire.TransferState
		files wire.FileCounts
		want  int
	}{
		"everything":                   {finished, wire.FileCounts{Total: 3, Done: 3}, exitOK},
		"nothing to do":                {finished, wire.FileCounts{}, exitOK},
		"some were replaced":           {finished, wire.FileCounts{Total: 3, Done: 3, Replaced: 2}, exitOK},
		"some are unchanged":           {finished, wire.FileCounts{Total: 3, Done: 3, Unchanged: 9997}, exitOK},
		"all are unchanged":            {finished, wire.FileCounts{Unchanged: 10000}, exitOK},
		"only skipped":                 {finished, wire.FileCounts{Total: 1, Skipped: 1}, exitSkipped},
		"one is skipped":               {finished, wire.FileCounts{Total: 3, Done: 2, Skipped: 1, Replaced: 1, Unchanged: 5}, exitSkipped},
		"skipped and unchanged":        {finished, wire.FileCounts{Total: 1, Skipped: 1, Unchanged: 9999}, exitSkipped},
		"failed":                       {finished, wire.FileCounts{Total: 1, Failed: 1}, exitError},
		"failed and skipped":           {finished, wire.FileCounts{Total: 3, Done: 1, Skipped: 1, Failed: 1}, exitError},
		"something is not known":       {finished, wire.FileCounts{Total: 3, Done: 1, Skipped: 1}, exitError},
		"cancelled":                    {cancelled, wire.FileCounts{Total: 1}, exitError},
		"cancelled, empty":             {cancelled, wire.FileCounts{}, exitError},
		"cancelled, one is skipped":    {cancelled, wire.FileCounts{Total: 1, Skipped: 1}, exitError},
		"cancelled, all are unchanged": {cancelled, wire.FileCounts{Unchanged: 10000}, exitError},
	} {
		for _, args := range [][]string{cp, mv, append(cp, "--skip-existing"), append(mv, "--skip-existing"), append(cp, "--update"), append(cp, "--json")} {
			end := transferIn(test.state, 0)
			if args[0] == "mv" {
				end = taking(wire.OperationMove, test.state, 0)
			}
			end.Files = test.files
			f.queue.set(end)
			r := f.run(t, "", args...)
			if r.code != test.want {
				t.Errorf("%s, %q: got %+v, want the code %d", name, args, r, test.want)
			}
			said := strings.Contains(r.errOut, "nothing has failed, but 1 thing was skipped")
			if said != (test.want == exitSkipped) || strings.Contains(r.errOut, "not everything was") != (test.want == exitError) {
				t.Errorf("%s, %q: %s", name, args, r.errOut)
			}
		}
	}

	// Only cp and mv have choices that leave something out. Elsewhere, somebody expects that all of it is done.
	for operation, args := range map[wire.Operation][]string{
		wire.OperationDelete:  {"rm", "c_1:docs"},
		wire.OperationRestore: {"trash", "restore", "e_1"},
		wire.OperationErase:   {"trash", "delete", "e_1", "--yes"},
	} {
		end := taking(operation, finished, 2)
		end.Files.Skipped = 1
		f.queue.set(end)
		if r := f.run(t, "", args...); r.code != exitError {
			t.Errorf("%q: %+v", args, r)
		}
	}
	renamed := taking(wire.OperationMove, finished, 0)
	renamed.Name, renamed.Files = "b.txt", wire.FileCounts{Total: 1, Skipped: 1}
	f.queue.set(renamed)
	if r := f.run(t, "", "rename", "c_1:a.txt", "b.txt"); r.code != exitError {
		t.Errorf("rename: %+v", r)
	}

	// Ctrl+C has come after the end, so nothing was interrupted.
	end := transferIn(finished, 8)
	end.Files.Skipped = 2
	f.queue.set(transferIn(wire.TransferActive, 3), end)
	if r := f.interrupt(t, cp...); r.code != exitSkipped || strings.Contains(r.errOut, "interrupted") {
		t.Errorf("interrupted after the end: %+v", r)
	}
	end.State = paused
	f.queue.set(transferIn(wire.TransferActive, 3), end)
	if r := f.interrupt(t, cp...); r.code != exitError || !strings.HasSuffix(r.errOut, "filebridge: interrupted\n") {
		t.Errorf("interrupted before the end: %+v", r)
	}
	for _, test := range []struct {
		operation  wire.Operation
		name, want string
		args       []string
	}{
		{wire.OperationCopy, "", "not everything was copied", cp},
		{wire.OperationMove, "", "not everything was moved", mv},
		{wire.OperationMove, "b.txt", "it was not renamed", []string{"rename", "c_1:a.txt", "b.txt"}},
		{wire.OperationErase, "", "not everything was deleted for good", []string{"trash", "delete", "e_1", "--yes"}},
	} {
		end := taking(test.operation, finished, 1)
		end.Name, end.Files.Failed = test.name, 2
		f.queue.set(taking(test.operation, wire.TransferActive, 1), end)
		if r := f.interrupt(t, test.args...); r.code != exitError || r.errOut[strings.LastIndex(r.errOut, "filebridge: "):] != "filebridge: "+test.want+"\n" || strings.Contains(r.errOut, "interrupted") {
			t.Errorf("%q, interrupted after the end: %+v", test.args, r)
		}
	}
}

func TestCopyThatReplaces(t *testing.T) {
	f := startFake(t)
	running, end := transferIn(wire.TransferActive, 4), transferIn(wire.TransferFinished, 10)
	running.Files.Replaced, running.Files.Unchanged = 1, 9988
	end.Files.Replaced, end.Files.Unchanged = 3, 9988
	end.Target.Connection = "c_2"
	for option, rule := range map[string]string{"--replace": wire.Replace, "--update": wire.Update} {
		f.queue.set(running, running, end)
		r := f.run(t, "", "cp", option, "c_1:docs", "c_2:srv/copy")
		if r.code != exitOK || f.queue.created.OnConflict != rule || f.queue.created.Operation != "" {
			t.Errorf("%s: got %+v, sent %+v", option, r, f.queue.created)
		}
		if want := "19%, 4 of 10 files copied, 400 B of 2.05 kB, 1 replaced, 9988 unchanged\n" +
			"finished, 10 of 10 files copied, 1.00 kB of 2.05 kB, 3 replaced, 9988 unchanged\n"; r.errOut != want {
			t.Errorf("progress:\n%s\nwant:\n%s", r.errOut, want)
		}
		contains(t, "summary", r.out, "t_1: finished, 10 of 10 files copied, 1.00 kB of 2.05 kB, 3 replaced, 9988 unchanged\n",
			"The old versions of 3 files went to the trash. See what is there with: filebridge --home "+f.home+" trash c_2 --replaced\n", "!Put it back", "!restore")
	}
	r := f.run(t, "", "transfers")
	contains(t, "the list", r.out, "copy  finished, 3 replaced, 9988 unchanged  10/10  2.05 kB")
	r = f.run(t, "", "transfers", "t_1")
	contains(t, "one transfer", r.out, "3 replaced, 9988 unchanged\n", "trash c_2 --replaced\n")
	r = f.run(t, "", "transfers", "t_1", "--json")
	var got wire.Transfer
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.Files != end.Files {
		t.Errorf("--json: got %q, %v", r.out, err)
	}

	// The old versions are there also if the copy was given up, or not everything has worked. That it could be
	// put back in one step would not be true, whatever an engine says.
	end.State, end.InTrash = wire.TransferCancelled, 1
	end.Files = wire.FileCounts{Total: 10, Done: 4, Replaced: 1, Failed: 2}
	f.queue.set(end)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{Source: end.Sources[1], Error: &wire.ErrorPayload{Code: wire.CodeCannotMove, Message: "no trash there"}}}}}
	r = f.run(t, "", "cp", "--replace", "c_1:docs", "c_2:srv/copy")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "summary of a part", r.out, "failed: c_1:a.txt: no trash there\n", "1 replaced, 2 failed\n", "The old versions of 1 file went to the trash.", "!Put it back", "!retry")

	for _, options := range [][]string{{"--replace", "--update"}, {"--skip-existing", "--replace"}, {"--update", "--skip-existing"}, {"--update", "--skip-existing", "--replace"}} {
		f.queue.created = nil
		r := f.run(t, "", append([]string{"cp", "c_1:docs", "c_2:"}, options...)...)
		if r.code != exitUsage || f.queue.created != nil {
			t.Errorf("%q: got %+v, sent %+v", options, r, f.queue.created)
		}
		contains(t, "errors", r.errOut, "only one of --skip-existing, --replace and --update")
	}
	// Nothing but a copy replaces anything.
	for _, args := range [][]string{{"mv", "c_1:docs", "c_1:"}, {"rename", "c_1:a", "b"}, {"trash", "restore", "e_1"}} {
		for _, option := range []string{"--replace", "--update"} {
			if r := f.run(t, "", append(args, option)...); r.code != exitUsage || f.queue.created != nil {
				t.Errorf("%q %s: got %+v, sent %+v", args, option, r, f.queue.created)
			}
		}
	}
}

// Somebody has to look at a copy that the server has damaged. With some rules, another try would leave it as it is, so the command does
// not name one.
func TestRetryIsNotOfferedForADamagedCopy(t *testing.T) {
	f := startFake(t)
	fails := func(codes ...wire.Code) {
		page := wire.TransferItems{}
		for _, code := range codes {
			page.Items = append(page.Items, wire.TransferItem{Source: wire.Location{Connection: "c_1", Path: "docs/a"}, Error: &wire.ErrorPayload{Code: code, Message: "it has failed"}})
		}
		f.queue.pages = map[string]wire.TransferItems{"failed": page}
	}
	for rule, isOffered := range map[string]bool{wire.Skip: false, wire.Update: false, wire.Replace: true, wire.KeepBoth: true} {
		end := transferIn(wire.TransferFinished, 9)
		end.OnConflict, end.Files.Failed = rule, 1
		f.queue.set(end)
		fails(wire.CodeChanged)
		if r := f.run(t, "", "transfers", "t_1"); strings.Contains(r.out, "transfers retry t_1") != isOffered {
			t.Errorf("%s: %+v", rule, r)
		}
		fails(wire.CodeChanged, wire.CodeRemoteDenied)
		if r := f.run(t, "", "transfers", "t_1"); !strings.Contains(r.out, "transfers retry t_1") {
			t.Errorf("%s, with a file that another try can help: %+v", rule, r)
		}
	}
}

func TestEverythingIsUpToDate(t *testing.T) {
	f := startFake(t)
	end := transferIn(wire.TransferFinished, 0)
	end.Bytes = wire.ByteCounts{}
	for unchanged, text := range map[int64]string{10000: "Everything was up to date: 10000 files\n", 1: "Everything was up to date: 1 file\n"} {
		end.Files = wire.FileCounts{Unchanged: unchanged}
		f.queue.set(end)
		r := f.run(t, "", "cp", "--update", "c_1:docs", "/srv/copy")
		if r.code != exitOK || r.errOut != "finished. "+text {
			t.Errorf("got %+v", r)
		}
		contains(t, "summary", r.out, "t_1: finished. "+text, "!0 of 0", "!trash")
	}
	// Whatever else there is to say is not left out.
	for what, change := range map[string]func(*wire.Transfer){
		"skipped":   func(t *wire.Transfer) { t.Files.Total, t.Files.Skipped = 1, 1 },
		"copied":    func(t *wire.Transfer) { t.Files.Total, t.Files.Done = 1, 1 },
		"cancelled": func(t *wire.Transfer) { t.State = wire.TransferCancelled },
		"active":    func(t *wire.Transfer) { t.State = wire.TransferActive },
		"folders":   func(t *wire.Transfer) { t.State, t.Scanned = wire.TransferActive, false },
	} {
		one := end
		one.Files = wire.FileCounts{Unchanged: 10000}
		change(&one)
		if got := describeTransfer(one); strings.Contains(got, "up to date") || !strings.Contains(got, ", 10000 unchanged") || !strings.Contains(got, what) {
			t.Errorf("%s: %s", what, got)
		}
	}
}

func TestCopyAsJSON(t *testing.T) {
	f := startFake(t)
	f.queue.finishWithProblems()
	r := f.run(t, "", "cp", "--json", "c_1:docs", "/srv/copy")
	if r.code != exitError {
		t.Errorf("exit code %d", r.code)
	}
	answers := json.NewDecoder(strings.NewReader(r.out))
	var transfer wire.Transfer
	if err := answers.Decode(&transfer); err != nil || transfer.ID != "t_1" || transfer.Files.Failed != 3 {
		t.Errorf("got %+v, %v", transfer, err)
	}
	for _, want := range []int{2, 2, 1} {
		var page wire.TransferItems
		if err := answers.Decode(&page); err != nil || len(page.Items) != want {
			t.Errorf("got %+v, %v; want %d items", page, err, want)
		}
	}
	if answers.More() {
		t.Errorf("there is more: %s", r.out)
	}
}

func TestCopyRefused(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 0))
	f.queue.fail = map[string]error{"create": wire.Errorf(wire.CodePathNotFound, "the folder docs does not exist")}
	r := f.run(t, "", "cp", "c_1:docs", "/srv/copy")
	if r.code != exitError || r.out != "" {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "the folder docs does not exist (path_not_found)", "!queue")
}

func TestCopyOfTooManyFiles(t *testing.T) {
	f := startFake(t)
	args := []string{"cp"}
	for i := range 1 << 15 {
		args = append(args, fmt.Sprintf("/a/folder/with/many/files/%d", i))
	}
	r := f.run(t, "", append(args, "c_1:")...)
	if r.code != exitUsage || f.queue.called("create") {
		t.Errorf("got %+v after the calls %q", r, f.queue.calls)
	}
	contains(t, "errors", r.errOut, "too many files for one command; name the folder")

	// The folder can have more in it, and with that more would be replaced than was named.
	for _, option := range []string{"--replace", "--update"} {
		r = f.run(t, "", append(args, "c_1:", option)...)
		if r.code != exitUsage || f.queue.called("create") {
			t.Errorf("%s: got %+v after the calls %q", option, r, f.queue.calls)
		}
		contains(t, "errors with "+option, r.errOut, "use several commands", "!name the folder")
	}
}

func TestCopyDetached(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 0))
	r := f.run(t, "", "cp", "--detach", "c_1:docs", "/srv/copy")
	if r.code != exitOK || f.queue.called("get t_1") {
		t.Errorf("got %+v after the calls %q", r, f.queue.calls)
	}
	contains(t, "output", r.out, "t_1 has started", "transfers t_1\n")

	r = f.run(t, "", "cp", "--detach", "--json", "c_1:docs", "/srv/copy")
	var got wire.Transfer
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.ID != "t_1" {
		t.Errorf("got %q, %v", r.out, err)
	}
}

// interrupt runs the program and ends its context, as Ctrl+C does, when the queue is asked
// for the transfer.
func (f *fakeEngine) interrupt(t *testing.T, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.queue.asked = sync.OnceFunc(cancel)
	var out, errOut bytes.Buffer
	code := run(ctx, append([]string{"--home", f.home}, args...), os.Stdin, &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// A script says how long it waits. Then nothing is lost, the command has an exit code of its own, and it says how far it has come.
func TestGiveUpAfter(t *testing.T) {
	away := transferIn(wire.TransferWaiting, 3)
	away.Reason = &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "192.0.2.7 does not answer", Retryable: true}
	erasing := taking(wire.OperationErase, wire.TransferWaiting, 1)
	erasing.Reason = away.Reason
	for name, test := range map[string]struct {
		args  []string
		begin wire.Transfer
		end   wire.Transfer // after the call that stops it
		calls string        // that one
		code  int
		texts []string
	}{
		"the server is away": {[]string{"cp", "c_1:docs", "/srv/copy"}, away, transferIn(wire.TransferPaused, 3), "pause t_1", exitGaveUp,
			[]string{"The transfer is paused. Go on with: ", "transfers resume t_1\n", "transfers cancel t_1\n",
				"gave up after 1 second; the transfer was waiting: 192.0.2.7 does not answer, 3 of 10 files copied", "!interrupted"}},
		"it still copies": {[]string{"cp", "c_1:docs", "/srv/copy"}, transferIn(wire.TransferActive, 3), transferIn(wire.TransferPaused, 3), "pause t_1", exitGaveUp,
			[]string{"gave up after 1 second; the transfer was at 14%, 3 of 10 files copied"}},
		"it ends in that moment": {[]string{"cp", "c_1:docs", "/srv/copy"}, transferIn(wire.TransferActive, 3), transferIn(wire.TransferFinished, 10), "pause t_1", exitOK,
			[]string{"!gave up", "!paused"}},
		"what goes for good": {[]string{"trash", "delete", "e_1", "--yes"}, erasing, taking(wire.OperationErase, wire.TransferCancelled, 1), "cancel t_1", exitGaveUp,
			[]string{"Stopped. ", "gave up after 1 second; the transfer was waiting: 192.0.2.7 does not answer, 1 of 3 entries", "!resume"}},
		"put back": {[]string{"trash", "restore", "e_1"}, taking(wire.OperationRestore, wire.TransferActive, 1), taking(wire.OperationRestore, wire.TransferPaused, 1), "pause t_1", exitGaveUp,
			[]string{"gave up after 1 second; the transfer was active, 1 of 3 entries put back"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := startFake(t)
			f.queue.set(test.begin)
			f.queue.after = map[string]wire.Transfer{test.calls: test.end}
			r := f.run(t, "", append(test.args, "--give-up-after", "1s")...)
			if r.code != test.code || !f.queue.called(test.calls) {
				t.Errorf("got %+v after the calls %q", r, f.queue.calls)
			}
			contains(t, name, r.errOut, test.texts...)
		})
	}

	// As long as there is time, it changes nothing.
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 3), transferIn(wire.TransferFinished, 10))
	if r := f.run(t, "", "cp", "c_1:docs", "/srv/copy", "--give-up-after", "2h"); r.code != exitOK || f.queue.called("pause t_1") {
		t.Errorf("with time enough: %+v", r)
	}
	f.queue.calls = nil
	for args, want := range map[string]string{
		"cp c_1:docs /srv/copy --give-up-after 2":            `--give-up-after needs a whole number with s, m, h or d, such as 30m or 2h, and not "2"`,
		"cp c_1:docs /srv/copy --give-up-after 0h":           "needs a whole number",
		"cp c_1:docs /srv/copy --give-up-after 1h30m":        "needs a whole number",
		"cp c_1:docs /srv/copy --give-up-after h":            "needs a whole number",
		"rm c_1:docs --give-up-after 1w":                     "needs a whole number",
		"mv c_1:docs c_1:x --give-up-after 2h --detach":      "the command does not wait at all",
		"cp c_1:docs /srv/copy --give-up-after 99999999999d": "needs a whole number",
	} {
		if r := f.run(t, "", strings.Fields(args)...); r.code != exitUsage || !strings.Contains(r.errOut, want) || f.queue.called("create") {
			t.Errorf("%s: %+v after the calls %q", args, r, f.queue.calls)
		}
	}
}

// An engine that stands still gets no request, and the script ends all the same.
func TestGiveUpWithoutAnAnswer(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits for the time that a request has after the end")
	}
	f := startFake(t)
	stands := make(chan struct{})
	defer close(stands)
	f.queue.refuse = func() error { <-stands; return errors.New("too late") }
	f.queue.trash = map[string]wire.Trash{"": {Totals: &wire.TrashTotals{Things: 3, Seen: "9-3"}}}
	r := f.run(t, "", "trash", "delete", "e_1", "--yes", "--give-up-after", "1s")
	if r.code != exitGaveUp {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "gave up after 1 second, because the engine has not answered", "See if there is a new transfer with: ")
}

func TestInterruptedCopy(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 3), transferIn(wire.TransferPaused, 3))
	r := f.interrupt(t, "cp", "c_1:docs", "/srv/copy")
	if r.code != exitError || !f.queue.called("pause t_1") || f.queue.called("cancel t_1") {
		t.Errorf("got %+v after the calls %q", r, f.queue.calls)
	}
	contains(t, "errors", r.errOut, "The transfer is paused", "transfers resume t_1\n", "transfers cancel t_1\n", "half copied go on where they were", "interrupted")
	contains(t, "summary", r.out, "t_1: paused, 3 of 10 files copied")

	// It has ended before the engine could pause it.
	f = startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 3), transferIn(wire.TransferFinished, 10))
	r = f.interrupt(t, "cp", "c_1:docs", "/srv/copy")
	if r.code != exitOK {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "!paused")

	f = startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 3))
	f.queue.fail = map[string]error{"pause t_1": wire.Errorf(wire.CodeInternal, "disk full")}
	r = f.interrupt(t, "cp", "c_1:docs", "/srv/copy")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "could not be paused and may go on", "disk full", "transfers t_1\n", "!is paused")
}

// The engine ends while a transfer runs. The transfer goes on with the next one.
func TestCopyWithoutEngine(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 3))
	f.queue.fail = map[string]error{"get t_1": wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")}
	r := f.run(t, "", "cp", "c_1:docs", "/srv/copy")
	if r.code != exitError || f.queue.called("pause t_1") {
		t.Errorf("got %+v after the calls %q", r, f.queue.calls)
	}
	contains(t, "errors", r.errOut, "t_1 stays in the queue", "transfers t_1\n", "the engine is stopping")
}

// waitingFor returns a transfer that only the user can bring forward.
func waitingFor(code wire.Code, c *wire.Challenge) wire.Transfer {
	t := transferIn(wire.TransferWaiting, 3)
	t.Reason = &wire.ErrorPayload{Code: code, Message: "somebody has to act", Details: &wire.Details{Challenge: c}}
	return t
}

func TestCopyThatNeedsTheUser(t *testing.T) {
	for name, c := range map[string]*wire.Challenge{
		"sign-in": nil,
		"trust":   {ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey, OldFingerprint: oldKey},
	} {
		code := wire.CodeRemoteAuthFailed
		if c != nil {
			code = wire.CodeTrustRequired
		}
		f := startFake(t)
		f.queue.set(waitingFor(code, c))
		r := f.run(t, "", "cp", "c_1:docs", "/srv/copy")
		if r.code != exitError || f.queue.called("pause t_1") {
			t.Errorf("%s: got %+v after the calls %q", name, r, f.queue.calls)
		}
		contains(t, name, r.errOut, "somebody has to act ("+string(code)+")", "t_1 stays in the queue", "transfers cancel t_1\n")
		if c != nil {
			contains(t, name, r.errOut, "CHANGED", newKey, "trust ch --replace\n")
			r = f.run(t, "", "transfers", "t_1")
			contains(t, "one transfer", r.errOut, "CHANGED", newKey, "trust ch --replace\n", "!sign-in")
			continue
		}
		for _, r := range []result{r, f.run(t, "", "transfers", "t_1")} {
			contains(t, name, r.errOut, " connections change c_1 --secret pass\n", "!connections sign-in")
		}
		// It can be about either of two servers.
		both := waitingFor(code, nil)
		both.Target.Connection = "c_2"
		f.queue.set(both)
		contains(t, name, f.run(t, "", "transfers", "t_1").errOut, " connections sign-in ID\n", " connections change ID --secret pass\n")
		// This one names only some of the places.
		empties := waitingFor(code, nil)
		empties.Operation, empties.Target = wire.OperationErase, nil
		f.queue.set(empties)
		contains(t, name, f.run(t, "", "transfers", "t_1").errOut, " connections sign-in ID\n")
	}
}

func TestTransfers(t *testing.T) {
	f := startFake(t)
	f.queue.finishWithProblems()
	created := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC).Local().Format(timeFormat)
	r := f.run(t, "", "transfers")
	if want := "ID   WHAT  STATE                          DONE  SIZE     CREATED              FROM                 TO\n" +
		"t_1  copy  finished, 2 skipped, 3 failed  5/10  2.05 kB  " + created + "  c_1:docs and 1 more  " + onScreen("/srv/copy") + "\n"; r.code != exitOK || r.out != want {
		t.Errorf("got  %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	// To look at problems is not a failure.
	r = f.run(t, "", "transfers", "t_1")
	if r.code != exitOK {
		t.Errorf("got %+v", r)
	}
	contains(t, "one transfer", r.out, "c_1:docs/three: it has changed", "Created: "+created, "Ended:   ", "2 skipped, 3 failed")
	// What a page has handed over is in a folder of the engine, whose names say nothing to anybody.
	dropped := transferIn(wire.TransferFinished, 5)
	dropped.Origin, dropped.Sources = "drop:d_1", []wire.Location{{Connection: wire.LocalID, Path: "home/ada/filebridge/.incoming/d_1/a"}, {Connection: wire.LocalID, Path: "home/ada/filebridge/.incoming/d_1/b"}}
	f.queue.set(dropped)
	contains(t, "a drop in the list", f.run(t, "", "transfers").out, "  a browser  ", "!.incoming", "!more")
	contains(t, "a drop", f.run(t, "", "transfers", "t_1").out, "From:    a browser\nTo:      ", "!.incoming")
	in := func(state wire.ItemState, path, target string) wire.TransferItem {
		return wire.TransferItem{State: state, Source: wire.Location{Connection: wire.LocalID, Path: "home/ada/filebridge/.incoming/d_1/" + path}, Target: ptr(wire.Location{Connection: "c_1", Path: target})}
	}
	pages := f.queue.pages
	dropped.Files.Skipped, dropped.Files.Failed, dropped.Warnings = 1, 1, []string{moreWarnings + "2."}
	f.queue.pages = map[string]wire.TransferItems{
		"skipped": {Items: []wire.TransferItem{in(wire.ItemSkipped, "docs/a", "docs/a")}}, "failed": {Items: []wire.TransferItem{in(wire.ItemFailed, "b", "b")}},
		"chosen": {Items: []wire.TransferItem{in(wire.ItemDone, "c", "c (2)")}},
	}
	f.queue.set(dropped)
	contains(t, "the files of a drop", f.run(t, "", "transfers", "t_1").out, "skipped: docs/a: ", "failed: b: ", "new name: c: it is at c_1:c (2)\n", "!.incoming")
	f.queue.pages = pages
	f.queue.set(dropped)
	r = f.run(t, "", "--json", "transfers")
	var all []wire.Transfer
	if err := json.Unmarshal([]byte(r.out), &all); err != nil || len(all) != 1 {
		t.Errorf("got %q, %v", r.out, err)
	}

	f.queue.set(transferIn(wire.TransferActive, 3))
	for _, action := range []string{"pause", "resume", "cancel", "retry"} {
		r := f.run(t, "", "transfers", action, "t_1")
		if r.code != exitOK || !f.queue.called(action+" t_1") || !strings.HasPrefix(r.out, "t_1: ") {
			t.Errorf("%s: got %+v after the calls %q", action, r, f.queue.calls)
		}
	}
	if r := f.run(t, "", "transfers", "rm", "t_1"); r.code != exitOK || !f.queue.called("remove t_1") || r.out != "Removed from the list.\n" {
		t.Errorf("rm: got %+v after the calls %q", r, f.queue.calls)
	}
	if r := f.run(t, "", "transfers", "clear"); r.code != exitOK || !f.queue.called("clear") || r.out != "Removed from the list: 3\n" {
		t.Errorf("clear: got %+v after the calls %q", r, f.queue.calls)
	}
	f.queue.fail = map[string]error{"remove t_1": wire.Errorf(wire.CodeInUse, "the transfer has not ended")}
	r = f.run(t, "", "transfers", "rm", "t_1")
	if r.code != exitError {
		t.Errorf("rm of a running transfer: %+v", r)
	}
	contains(t, "errors", r.errOut, "the transfer has not ended (in_use)")
}

// The warnings name only the first ones that have got a new name. If there are more, all of them are listed.
func TestAllNewNames(t *testing.T) {
	const more = "Warnings that are not shown here: 2. And so on."
	at := func(path string) wire.Location { return wire.Location{Connection: "c_1", Path: path} }
	item := func(state wire.ItemState, source, target string) wire.TransferItem {
		return wire.TransferItem{State: state, Source: at(source), Target: ptr(at(target))}
	}
	f := startFake(t)
	f.queue.pages = map[string]wire.TransferItems{
		"chosen":   {Items: []wire.TransferItem{item(wire.ItemDone, "bin/1/a (2)", "d/a (3)"), item(wire.ItemDone, "bin/1/b (2)", "d/b")}, Next: ptr("+2")},
		"chosen+2": {Items: []wire.TransferItem{item(wire.ItemFailed, "bin/1/c", "d/c (2)"), item(wire.ItemDone, "bin/2/a", "e/a (2)")}},
	}
	end := taking(wire.OperationRestore, wire.TransferFinished, 4)
	end.Sources, end.Files.Total = []wire.Location{at("d/a"), at("d/b"), at("d/c"), at("e/a")}, 4
	const names = "new name: c_1:d/a: it is at c_1:d/a (3)\nnew name: c_1:e/a: it is at c_1:e/a (2)\n"
	for _, args := range [][]string{{"trash", "restore", "e_1"}, {"transfers", "t_1"}} {
		for _, isFull := range []bool{false, true} {
			if end.Warnings = nil; isFull {
				end.Warnings = []string{more}
			}
			f.queue.set(end)
			if r := f.run(t, "", args...); r.code != exitOK || strings.Contains(r.out, names) != isFull || strings.Contains(r.out, "new name") != isFull {
				t.Errorf("%q, %v: %+v", args, isFull, r)
			}
		}
	}
	copied := transferIn(wire.TransferFinished, 10)
	copied.Notes = []string{moreNames + "2. And so on."}             // with KeepBoth, these are no warnings
	inPart := item(wire.ItemFailed, "docs/z", "srv/copy/docs/z (2)") // such as every folder from an FTP server
	inPart.Kind = new(wire.Folder)
	f.queue.pages = map[string]wire.TransferItems{"chosen": {Items: []wire.TransferItem{item(wire.ItemDone, "", "srv/copy"), item(wire.ItemDone, "docs/x", "srv/copy/docs/x"),
		item(wire.ItemDone, "docs/y", "srv/copy/docs/y (2)"), item(wire.ItemFailed, "docs/w", "srv/copy/docs/w (2)"), inPart}}}
	f.queue.set(copied)
	const both = "new name: c_1:docs/y: it is at c_1:srv/copy/docs/y (2)\nnew name: c_1:docs/z: it is at c_1:srv/copy/docs/z (2)\n"
	if r := f.run(t, "", "transfers", "t_1"); !strings.HasPrefix(r.out, both) || strings.Count(r.out, "new name") != 2 {
		t.Errorf("got %+v", r)
	}
}

func TestProgress(t *testing.T) {
	var out bytes.Buffer
	now := time.Now()
	step := func(p *progress, after time.Duration, change func(*wire.Transfer)) string {
		out.Reset()
		transfer := transferIn(wire.TransferActive, 3)
		change(&transfer)
		now = now.Add(after)
		p.show(transfer, now)
		return out.String()
	}
	same := func(*wire.Transfer) {}
	faster := func(t *wire.Transfer) { t.Speed, t.ETA = 3<<20, ptr(int64(90)) }
	const line = "14%, 3 of 10 files copied, 300 B of 2.05 kB"

	p := &progress{w: &out, width: 80}
	if got := step(p, 0, same); got != "\r"+line {
		t.Errorf("first: %q", got)
	}
	if got := step(p, time.Second, same); got != "" {
		t.Errorf("no change: %q", got)
	}
	if got := step(p, time.Second, faster); got != "\r"+line+", 3.15 MB/s, 1m30s left" {
		t.Errorf("longer: %q", got)
	}
	if got := step(p, time.Second, same); got != "\r"+line+strings.Repeat(" ", len(", 3.15 MB/s, 1m30s left")) {
		t.Errorf("shorter: %q", got)
	}
	if p.end(); out.String()[out.Len()-1:] != "\n" {
		t.Errorf("end: %q", out.String())
	}
	p = &progress{w: &out, width: 20}
	if got := step(p, 0, faster); got != "\r"+line[:19] {
		t.Errorf("narrow: %q", got)
	}

	p = &progress{w: &out}
	if got := step(p, 0, same); got != line+"\n" {
		t.Errorf("first, no terminal: %q", got)
	}
	if got := step(p, time.Second, faster); got != "" {
		t.Errorf("too early, no terminal: %q", got)
	}
	if got := step(p, time.Second, func(t *wire.Transfer) { t.State = wire.TransferPaused }); !strings.HasPrefix(got, "paused, ") {
		t.Errorf("another state, no terminal: %q", got)
	}
	if got := step(p, plainInterval, faster); !strings.Contains(got, "MB/s") {
		t.Errorf("after a while, no terminal: %q", got)
	}
}

func TestDescribeTransfer(t *testing.T) {
	complete := transferIn(wire.TransferActive, 9)
	complete.Bytes.Done = complete.Bytes.Total
	if got := describeTransfer(complete); !strings.HasPrefix(got, "99%") {
		t.Errorf("before the last file is verified: %q", got)
	}
	if got := describeTransfer(wire.Transfer{State: wire.TransferActive}); got != "active, not all folders read yet, 0 files with 0 B so far" {
		t.Errorf("at the start: %s", got)
	}
	if got := describeTransfer(wire.Transfer{State: wire.TransferFinished, Scanned: true}); got != "finished, 0 of 0 files copied, 0 B of 0 B" {
		t.Errorf("an empty transfer: %q", got)
	}
	erase := taking(wire.OperationErase, wire.TransferActive, 1)
	erase.Erased = 12345
	if got := describeTransfer(erase); got != "active, 1 of 3 entries deleted for good, 12345 files and folders gone so far" {
		t.Errorf("an erase: %q", got)
	}
}

func (q *fakeQueue) Restore(_ context.Context, id string) (wire.Transfer, error) {
	if q.refuse != nil {
		if err := q.refuse(); err != nil {
			return wire.Transfer{}, err
		}
	}
	return q.call("restore " + id)
}

func (q *fakeQueue) Trash(_ context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error) {
	if err := q.fail["trash"]; err != nil {
		return wire.Trash{}, err
	}
	q.which = which
	connection := ""
	if which.Connection != nil {
		connection = *which.Connection
	}
	if which.Replaced != nil {
		connection += map[bool]string{false: " deleted", true: " replaced"}[*which.Replaced]
	}
	if which.Transfer != nil {
		connection += " of " + *which.Transfer
	}
	return q.trash[connection+cursor], nil
}

func (q *fakeQueue) RestoreTrash(_ context.Context, ids []string) (wire.Transfer, error) {
	return q.call("restore trash " + strings.Join(ids, " "))
}

func (q *fakeQueue) EraseTrash(_ context.Context, e wire.EraseTrash) (wire.Transfer, error) {
	q.erases = append(q.erases, e)
	if q.refuse != nil {
		if err := q.refuse(); err != nil {
			return wire.Transfer{}, err
		}
	}
	return q.call("erase")
}

func (q *fakeQueue) ForgetEntries(_ context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error) {
	q.forget = &f
	return wire.ForgottenTrash{Removed: 2, Entries: q.forgotten}, q.fail["forget"]
}

// Whoever has paused a film of 50 GB sees that its first half is not lost.
func TestTransferSaysWhereAFileGoesOn(t *testing.T) {
	f := startFake(t)
	paused := transferIn(wire.TransferPaused, 3)
	paused.Bytes = wire.ByteCounts{Total: 50_000_000_000, Done: 31_200_000_000}
	f.queue.set(paused)
	film := func(path string, at *int64) wire.TransferItem {
		return wire.TransferItem{Kind: new(wire.File), Source: wire.Location{Connection: wire.LocalID, Path: path}, State: wire.ItemQueued, ResumedAt: at}
	}
	f.queue.pages = map[string]wire.TransferItems{
		"queued":  {Items: []wire.TransferItem{film("home/film.mkv", new(int64(31_200_000_000))), film("home/other.mkv", nil)}},
		"copying": {Items: []wire.TransferItem{}},
	}
	r := f.run(t, "", "transfers", "t_1")
	contains(t, "output", r.out, "/home/film.mkv goes on at 31.2 GB\n", "!other.mkv")
	if r.code != exitOK {
		t.Errorf("got %+v", r)
	}
}
