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
	mu      sync.Mutex
	steps   []wire.Transfer               // the last one stays
	pages   map[string]wire.TransferItems // by state and cursor
	trash   map[string]wire.Trash         // by connection and cursor
	which   wire.TrashFilter              // by the last Trash
	erases  []wire.EraseTrash
	forget  *wire.ForgetTrash
	keeps   map[string]bool // the missing entries that ForgetEntries leaves in the list
	refuse  func() error    // the answer of EraseTrash, if set
	created *wire.NewTransfer
	calls   []string
	fail    map[string]error // the calls that fail
	asked   func()           // called by Get, if set
}

func (q *fakeQueue) call(name string) (wire.Transfer, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls = append(q.calls, name)
	if err := q.fail[name]; err != nil {
		return wire.Transfer{}, err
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
	if q.asked != nil {
		q.asked()
	}
	t, err := q.call("get " + id)
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.steps) > 1 {
		q.steps = q.steps[1:]
	}
	return t, err
}

func (q *fakeQueue) Items(_ context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	_, err := q.call("items " + id)
	return q.pages[string(state)+cursor], err
}

func (q *fakeQueue) Pause(_ context.Context, id string) (wire.Transfer, error) {
	return q.call("pause " + id)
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
		Target:    &wire.Location{Connection: wire.LocalID, Path: "srv/copy"},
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
		got, err := parsePlace(test.arg)
		want := wire.Location{Connection: test.connection, Path: strings.TrimPrefix(test.path, "/")}
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", test.arg, got, err, want)
		}
	}
	for _, place := range []string{"/a\nb/␊/\x01␁\x7f␡/‛/‛‛/‛␀␀／/．", "c_1:a␊b"} {
		if at, err := parsePlace(place); err != nil || printPlace(at) != place {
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
		if got, err := parsePlace(arg); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%q: got %+v, %v; want an error with %q", arg, got, err, text)
		}
	}
	if err := errors.Join(os.Symlink("nowhere", "dead"), os.Mkdir("bad\xff", 0o700)); err != nil {
		t.Skipf("not every system can have such names: %v", err)
	}
	if got, err := parsePlace("dead/"); err == nil {
		t.Errorf("a link that leads nowhere: %+v", got)
	}
	t.Chdir("bad\xff")
	if got, err := parsePlace("a.txt"); err == nil || !strings.Contains(err.Error(), `bad\xff/a.txt" is not valid UTF-8`) {
		t.Errorf("below a folder that is not UTF-8: %+v, %v", got, err)
	}
	if got, err := parsePlace("../x"); err != nil || got.Path != strings.TrimPrefix(real, "/")+"/x" {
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
	contains(t, "summary", r.out, "From:    c_1:docs\nFrom:    c_1:a.txt\nTo:      /srv/copy\n", "t_1: finished, 10 of 10 files copied")
	if want := "active, 1 of 10 files copied, 100 B of 2.0 KiB, not all folders read yet, 10 files with 2.0 KiB so far\n" +
		"waiting: no route \\x1b[2J, 5 of 10 files copied, 500 B of 2.0 KiB\n" +
		"43%, 9 of 10 files copied, 900 B of 2.0 KiB\n" +
		"finished, 10 of 10 files copied, 1000 B of 2.0 KiB\n"; r.errOut != want {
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

	for name, end := range map[string]wire.Transfer{
		"only skipped":     {ID: "t_1", State: wire.TransferFinished, Files: wire.FileCounts{Total: 1, Skipped: 1}},
		"cancelled":        {ID: "t_1", State: wire.TransferCancelled, Files: wire.FileCounts{Total: 1}},
		"cancelled, empty": {ID: "t_1", State: wire.TransferCancelled},
	} {
		f.queue.set(end)
		if r := f.run(t, "", "cp", "c_1:docs", "/srv/copy"); r.code != exitError {
			t.Errorf("%s: %+v", name, r)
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

func TestInterruptedCopy(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 3), transferIn(wire.TransferPaused, 3))
	r := f.interrupt(t, "cp", "c_1:docs", "/srv/copy")
	if r.code != exitError || !f.queue.called("pause t_1") || f.queue.called("cancel t_1") {
		t.Errorf("got %+v after the calls %q", r, f.queue.calls)
	}
	contains(t, "errors", r.errOut, "The transfer is paused", "transfers resume t_1\n", "transfers cancel t_1\n", "half copied begin anew", "interrupted")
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
			contains(t, "one transfer", r.errOut, "CHANGED", newKey, "trust ch --replace\n")
		}
	}
}

func TestTransfers(t *testing.T) {
	f := startFake(t)
	f.queue.finishWithProblems()
	created := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC).Local().Format(timeFormat)
	r := f.run(t, "", "transfers")
	if want := "ID   WHAT  STATE                          DONE  SIZE     CREATED              FROM                 TO\n" +
		"t_1  copy  finished, 2 skipped, 3 failed  5/10  2.0 KiB  " + created + "  c_1:docs and 1 more  /srv/copy\n"; r.code != exitOK || r.out != want {
		t.Errorf("got  %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	// To look at problems is not a failure.
	r = f.run(t, "", "transfers", "t_1")
	if r.code != exitOK {
		t.Errorf("got %+v", r)
	}
	contains(t, "one transfer", r.out, "c_1:docs/three: it has changed", "Created: "+created, "Ended:   ", "2 skipped, 3 failed")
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
	const line = "14%, 3 of 10 files copied, 300 B of 2.0 KiB"

	p := &progress{w: &out, width: 80}
	if got := step(p, 0, same); got != "\r"+line {
		t.Errorf("first: %q", got)
	}
	if got := step(p, time.Second, same); got != "" {
		t.Errorf("no change: %q", got)
	}
	if got := step(p, time.Second, faster); got != "\r"+line+", 3.0 MiB/s, 1m30s left" {
		t.Errorf("longer: %q", got)
	}
	if got := step(p, time.Second, same); got != "\r"+line+strings.Repeat(" ", len(", 3.0 MiB/s, 1m30s left")) {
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
	if got := step(p, plainInterval, faster); !strings.Contains(got, "MiB/s") {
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
	for size, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536 << 20: "1.5 GiB", 1<<63 - 1: "8192.0 PiB"} {
		if got := formatSize(size); got != want {
			t.Errorf("%d: got %q, want %q", size, got, want)
		}
	}
}

func (q *fakeQueue) Restore(_ context.Context, id string) (wire.Transfer, error) {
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
	for which, page := range q.trash {
		page.Entries = slices.DeleteFunc(slices.Clone(page.Entries), func(e wire.TrashEntry) bool {
			return f.Missing && !q.keeps[e.ID] && e.Problem != nil && e.Problem.Code == wire.CodePathNotFound
		})
		q.trash[which] = page
	}
	return wire.ForgottenTrash{Removed: 2}, q.fail["forget"]
}
