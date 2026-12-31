package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeChanges are the files that were not sent yet, as the fake engine has them.
type fakeChanges struct {
	api.Changes // a call that no test expects hits the nil interface
	all         []wire.Change
	asked       []string // what was done, and with which file
	refuses     error    // the answer of everything but List and Get, if set
	noList      error    // the answer of List, if set
}

func (f *fakeChanges) Room(context.Context) (wire.UnsentRoom, error) { return wire.UnsentRoom{}, nil }
func (f *fakeChanges) SubscribeRoom(func(wire.UnsentRoom))           {}

func (*fakeChanges) Subscribe(func(wire.Change), func(string)) {}

func (f *fakeChanges) List(context.Context) ([]wire.Change, error) { return f.all, f.noList }

func (f *fakeChanges) Get(_ context.Context, id string) (wire.Change, error) {
	if i := slices.IndexFunc(f.all, func(c wire.Change) bool { return c.ID == id }); i >= 0 {
		return f.all[i], nil
	}
	return wire.Change{}, wire.Errorf(wire.CodeNotFound, "this file is not in the list any more: it was sent, given up, or deleted by a program")
}

func (f *fakeChanges) note(ctx context.Context, id string, what ...any) (wire.Change, error) {
	f.asked = append(f.asked, strings.TrimSpace(fmt.Sprintln(append([]any{id}, what...)...)))
	c, err := f.Get(ctx, id)
	if err == nil {
		err = f.refuses
	}
	return c, err
}

func (f *fakeChanges) Retry(ctx context.Context, id string, how wire.RetryChange) (wire.Change, error) {
	text, _ := json.Marshal(how)
	c, err := f.note(ctx, id, "retry", string(text))
	c.State, c.Reason = wire.ChangeSettling, nil
	return c, err
}

func (f *fakeChanges) Send(ctx context.Context, id string) (wire.Change, error) {
	return f.note(ctx, id, "send")
}

func (f *fakeChanges) Save(ctx context.Context, id string, folder wire.Location) (wire.Entry, error) {
	_, err := f.note(ctx, id, "save", folder.Connection, folder.Path)
	return wire.Entry{Path: strings.TrimPrefix(folder.Path+"/report (2).odt", "/")}, err
}

func (f *fakeChanges) GiveUp(ctx context.Context, id string, version int64) error {
	_, err := f.note(ctx, id, "give up", version)
	return err
}

// took returns what was done since the last call.
func (f *fakeChanges) took() string {
	all := strings.Join(f.asked, "\n")
	f.asked = nil
	return all
}

var savedAt = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func unsentFile(id string, state wire.ChangeState, reason *wire.ErrorPayload) wire.Change {
	return wire.Change{ID: id, Connection: "c_1", Path: "docs/" + id, State: state, Version: 7, Size: 2048, Since: savedAt, Reason: reason}
}

func TestListOfUnsentFiles(t *testing.T) {
	f := startFake(t)
	if r := f.run(t, "", "unsent"); r != (result{exitOK, "The servers have everything that programs have saved.\n", ""}) {
		t.Errorf("without any: %+v", r)
	}
	away := &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "ssh: handshake failed", Retryable: false}
	closed, written := unsentFile("w_closed", wire.ChangeInterrupted, nil), unsentFile("w_written", wire.ChangeQueued, nil)
	closed.ClosedAt, written.IsWritten = &savedAt, true
	evil := unsentFile("w_evil", wire.ChangeKept, nil)
	evil.Path = "a\x1b[2Jb"
	f.changes.all = []wire.Change{
		unsentFile("w_open", wire.ChangeOpen, nil), unsentFile("w_waits", wire.ChangeSettling, away), unsentFile("w_too", wire.ChangeQueued, away), written,
		unsentFile("w_sending", wire.ChangeSending, nil), unsentFile("w_failed", wire.ChangeFailed, &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "you may not"}),
		unsentFile("w_part", wire.ChangeIncomplete, nil), unsentFile("w_cut", wire.ChangeInterrupted, nil), closed, unsentFile("w_gone", wire.ChangeDeleted, nil), evil,
	}
	at := savedAt.Local().Format(timeFormat)
	for _, args := range [][]string{{"unsent"}, {"unsent", "list"}} {
		r := f.run(t, "", args...)
		if r.code != exitOK {
			t.Errorf("%q: %+v", args, r)
		}
		contains(t, "list", r.out, "ID ", " STATE\n",
			"w_open     2.05 kB  "+at+"  c_1:docs/w_open     a program is writing it\n",
			"c_1:docs/w_waits    waits to be sent: the server refused the sign-in\n",
			"c_1:docs/w_written  waits to be sent, and a program goes on writing\n",
			"is being sent\n", "not sent: you may not\n", "incomplete\n", "cut off while a program was writing it\n",
			"cut off, but a program has closed it at "+at+", and nothing was written after that\n", "was deleted before it was sent\n",
			`a\x1b[2Jb`, "stays on this computer, because of its name\n",
			"What you can do with a file: filebridge --home "+f.home+" unsent --help\n")
		if strings.Count(r.errOut, "connections change c_1 --secret pass") != 1 {
			t.Errorf("one server refuses the sign-in, and the advice is %q", r.errOut)
		}
	}
	f.changes.all = []wire.Change{unsentFile("w_lost", wire.ChangeQueued, &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: "the folder is not there"})}
	contains(t, "one without its folder", f.run(t, "", "unsent").out, "waits to be sent: the folder is not there\n", "What you can do")
	// What goes on by itself needs no advice.
	f.changes.all = []wire.Change{unsentFile("w_open", wire.ChangeOpen, nil)}
	contains(t, "one that is written", f.run(t, "", "unsent").out, "a program is writing it", "!What you can do")
	if r := f.run(t, "", "unsent", "--json"); !strings.HasPrefix(r.out, `[{"id":"w_open",`) || strings.Count(r.out, "\n") != 1 {
		t.Errorf("as JSON: %+v", r)
	}
}

func TestStepsOfUnsentFiles(t *testing.T) {
	f := startFake(t)
	folder := t.TempDir()
	f.changes.all = []wire.Change{unsentFile("w_1", wire.ChangeFailed, &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "you may not"})}
	retry := func(path string, force bool) string {
		return fmt.Sprintf(`w_1 retry {"path":%q,"force":%v}`, path, force)
	}
	for _, test := range []struct {
		args        []string
		asked, says string
	}{
		{[]string{"retry", "w_1"}, retry("", false), "c_1:docs/w_1: waits to be sent\n"},
		{[]string{"retry", "w_1", "--force"}, retry("", true), "waits to be sent\n"},
		{[]string{"retry", "w_1", "other/name"}, retry("other/name", false), "waits to be sent\n"},
		{[]string{"retry", "w_1", "c_1:other/name"}, retry("other/name", false), "waits to be sent\n"},
		{[]string{"retry", "w_1", "10:30.txt"}, retry("10:30.txt", false), "waits to be sent\n"},
		{[]string{"send", "w_1"}, "w_1 send", "c_1:docs/w_1: not sent: you may not\n"},
		{[]string{"save", "w_1", folder + "/"}, "w_1 save local " + ours(folder), "Saved as " + onScreen(folder) + "/report (2).odt\n"},
	} {
		r := f.run(t, "", append([]string{"unsent"}, test.args...)...)
		if got := f.changes.took(); r.code != exitOK || r.errOut != "" || got != test.asked || !strings.HasSuffix(r.out, test.says) {
			t.Errorf("%q: %+v, and the engine was asked for %q", test.args, r, got)
		}
	}
	for _, args := range []string{"retry", "retry w_1 a b", "retry w_1 c_2:x", "send", "send w_1 x", "save w_1", "give-up", "give-up w_1", "give-up w_1 --json", "list x", "nonsense"} {
		if r := f.run(t, "delete\n", append([]string{"unsent"}, strings.Fields(args)...)...); r.code != exitUsage || f.changes.took() != "" {
			t.Errorf("%q: %+v", args, r)
		}
	}
	for _, empty := range []string{"", "c_1:"} { // as from a variable that is not set
		if r := f.run(t, "", "unsent", "retry", "w_1", empty); r.code != exitUsage || f.changes.took() != "" {
			t.Errorf("the empty path %q: %+v", empty, r)
		}
	}
	if r := f.run(t, "", "unsent", "retry", "w_9"); r.code != exitError || !strings.Contains(r.errOut, "it was sent, given up, or deleted by a program (not_found)") {
		t.Errorf("one that was sent: %+v", r)
	}
	f.changes.took()
	if r := f.run(t, "", "unsent", "give-up", "w_1", "--yes"); r != (result{exitOK, "Deleted.\n", ""}) || f.changes.took() != "w_1 give up 7" {
		t.Errorf("given up: %+v", r)
	}
	if r := f.run(t, "", "unsent", "save", "w_1", folder, "--json"); r.code != exitOK || !strings.HasPrefix(r.out, `{"name":""`) {
		t.Errorf("as JSON: %+v", r)
	}
}

// A volume or a connection stays because of files that were not sent, and the command says which.
func TestUnsentFilesAreInTheWay(t *testing.T) {
	f := startFake(t)
	f.volumes.all = []wire.Volume{{ID: "v_1", Name: "NAS"}}
	var ids []string
	for i := range mostNames + 2 {
		id := fmt.Sprintf("w_%d", i)
		ids = append(ids, id)
		if i > 0 {
			f.changes.all = append(f.changes.all, unsentFile(id, wire.ChangeFailed, nil))
		}
	}
	inUse := &wire.Error{Code: wire.CodeInUse, Message: "“NAS” has to stay", Details: &wire.Details{Changes: ids}}
	f.noDelete, f.volumes.noRemove = inUse, inUse
	for _, args := range [][]string{{"connections", "rm", "c_1", "--force"}, {"mounts", "rm", "NAS"}} {
		r := f.run(t, "", args...)
		if r.code != exitError {
			t.Errorf("%q: %+v", args, r)
		}
		contains(t, args[0], r.errOut, "has to stay", "\n  w_0\n  w_1  c_1:docs/w_1\n", "\n  and 2 more\nSee: filebridge --home "+f.home+" unsent\n", "!w_11", "!Use: ")
	}
}

// What only this computer has goes with the last folder that shows it, or with the connection, so it is named before.
func TestFilesThatGoWithAMount(t *testing.T) {
	f := startFake(t)
	f.volumes.all = []wire.Volume{{ID: "v_1", Name: "NAS", Connection: "c_1", State: wire.VolumeOff}, {ID: "v_2", Name: "docs", Connection: "c_1", Path: "docs", State: wire.VolumeOff}}
	kept := func(connection, path string, size int64) wire.Change {
		return wire.Change{ID: "w_1", Connection: connection, Path: path, State: wire.ChangeKept, Size: size}
	}
	waits := unsentFile("w_2", wire.ChangeQueued, nil)
	waits.Path = "a"
	written := kept("c_1", ".~lock.d#", 80) // stays in the list
	written.IsWritten = true
	f.changes.all = []wire.Change{kept("c_1", ".~lock.a#", 80), kept("c_1", ".~lock.empty#", 0), kept("c_1", "docs/.~lock.b#", 80), kept("c_2", ".~lock.c#", 80), waits, written}
	r := f.run(t, "", "mounts", "rm", "NAS")
	if want := "Only this computer has these files, because of their names, and they are deleted as soon as the folder is removed: .~lock.a#\n"; r != (result{exitOK, "Removed.\n", want}) {
		t.Errorf("got %+v", r)
	}
	if r := f.run(t, "", "mounts", "rm", "docs"); r != (result{exitOK, "Removed.\n", ""}) {
		t.Errorf("another folder shows it: %+v", r)
	}
	r = f.run(t, "", "connections", "rm", "c_1")
	const both = "Only this computer has these files, because of their names, and they are deleted as soon as the connection is removed: .~lock.a#, docs/.~lock.b#\n"
	if r.code != exitOK || r.errOut != both {
		t.Errorf("with the connection: %+v", r)
	}
	// On a Mac, there can be one beside each file of a folder.
	all := f.changes.all
	for i := range mostNames {
		f.changes.all = append(f.changes.all, kept("c_1", fmt.Sprintf("._%d", i), 4096))
	}
	if r := f.run(t, "", "mounts", "rm", "NAS"); r.code != exitOK || !strings.HasSuffix(r.errOut, ", ._8 and 1 more\n") {
		t.Errorf("with many: %+v", r)
	}
	f.changes.all = all

	// The engine can refuse it, and nobody may read then that the files have gone.
	f.noDelete = wire.Errorf(wire.CodeInUse, "3 things are in its trash")
	if r := f.run(t, "", "connections", "rm", "c_1"); r.code != exitError || !strings.HasPrefix(r.errOut, both+"filebridge: in_use: 3 things") {
		t.Errorf("refused: %+v", r)
	}

	// Without the list, they would go without a word.
	f.volumes.took()
	f.changes.noList, f.noDelete, f.deleted = wire.Errorf(wire.CodeInternal, "a slow disk"), nil, ""
	for _, args := range [][]string{{"mounts", "rm", "NAS"}, {"connections", "rm", "c_1"}, {"connections", "rm", "--force", "c_1"}} {
		r := f.run(t, "", args...)
		if r.code != exitError || r.out != "" || f.volumes.took() != "" || f.deleted != "" {
			t.Errorf("%q without the list: %+v", args, r)
		}
		contains(t, args[0], r.errOut, "nothing was removed", "which files only this computer has", ": a slow disk (internal)\n")
	}
	f.changes.noList = nil

	f.volumes.all[1].State = wire.VolumeOn
	f.noDelete = wire.Errorf(wire.CodeInUse, "it is shown as a folder")
	if r := f.run(t, "", "connections", "rm", "c_1"); r.code != exitError || strings.Contains(r.errOut, "Only this computer") {
		t.Errorf("while a folder is mounted, nothing goes: %+v", r)
	}
}

// What programs do in a volume is a transfer that nobody can cancel or repeat.
func TestTransferOfAVolume(t *testing.T) {
	f := startFake(t)
	at := wire.Location{Connection: "c_1", Path: "docs/a"}
	done := wire.Transfer{ID: "t_1", Operation: wire.OperationVolume, State: wire.TransferFinished, Scanned: true, InTrash: 212,
		Files: wire.FileCounts{Total: 217, Done: 216, Failed: 1}, Volume: &wire.VolumeWork{ID: "v_1", Name: "NAS", Sent: 3, Deleted: 212, Moved: 1, Conflicts: 1}}
	f.queue.set(done)
	f.queue.pages = map[string]wire.TransferItems{"failed": {Items: []wire.TransferItem{{Source: at, State: wire.ItemFailed, Error: &wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "no answer"}}}}}
	const work = "finished, 3 sent, 212 deleted, 1 renamed or moved, 1 failed. Sent under a new name, because somebody else can have changed the file at the server: 1"
	r := f.run(t, "", "transfers", "t_1")
	contains(t, "one", r.out, "In:      the folder “NAS”\n", "t_1: "+work+"\n", "failed: c_1:docs/a: no answer\n",
		"Put what programs have deleted there back with: filebridge --home "+f.home+" transfers restore t_1\n", "!transfers retry", "!To: ", "!From: ")
	contains(t, "list", f.run(t, "", "transfers").out, "t_1  programs  finished, 1 under a new name, 1 failed  216/217", "the folder “NAS”", "!volume")

	// Something can be put back after its folder was removed, and then nobody knows the name.
	nameless := done
	nameless.Volume = &wire.VolumeWork{ID: "v_1", Sent: 1}
	f.queue.set(nameless)
	contains(t, "without its folder", f.run(t, "", "transfers", "t_1").out, "In:      a folder that is not in the list any more\n")

	// A file that waits for its folder for days does not keep the others in the trash.
	done.State, done.Reason = wire.TransferWaiting, &wire.ErrorPayload{Code: wire.CodePathNotFound, Message: `"docs/disk" does not exist`, Retryable: true}
	f.queue.set(done)
	contains(t, "while something waits", f.run(t, "", "transfers", "t_1").out, "t_1: waiting, 3 sent", `"docs/disk" does not exist`, "filebridge --home "+f.home+" unsent\n",
		"Put what programs have deleted there back with: filebridge --home "+f.home+" transfers restore t_1\n", "!cancel")
	// And nobody is told to give it up, because the engine refuses that.
	inUse := wire.Errorf(wire.CodeInUse, "a program works there")
	inUse.Details = &wire.Details{Transfer: "t_1"}
	f.volumes.noRemove = inUse
	f.volumes.all = []wire.Volume{{ID: "v_1", Name: "NAS"}}
	contains(t, "in the way", f.run(t, "", "mounts", "rm", "NAS").errOut, "transfers t_1\n", "!transfers cancel")
}

// Nobody turns a computer off for long without knowing that something is only there.
func TestCommandsSayWhatIsOnlyHere(t *testing.T) {
	f := startFake(t)
	t.Chdir(t.TempDir()) // the command leaves its folder, and the other tests need theirs
	f.volumes.all = []wire.Volume{{ID: "v_1", Name: "NAS", Connection: "c_1", State: wire.VolumeOn}, {ID: "v_2", Name: "docs", Connection: "c_1", Path: "docs", State: wire.VolumeOn}}
	see := " See: filebridge --home " + f.home + " unsent\n"
	if r := f.run(t, "", "unmount", "NAS"); r != (result{exitOK, "Unmounted.\n", ""}) {
		t.Errorf("without any: %+v", r)
	}
	contains(t, "status without any", f.run(t, "", "status").out, "!Unsent")
	other := unsentFile("w_1", wire.ChangeQueued, nil)
	other.Path = "docs and more/a"
	f.changes.all = []wire.Change{other, unsentFile("w_2", wire.ChangeKept, nil), unsentFile("w_3", wire.ChangeDeleted, nil)}
	const one = "1 file that programs have saved is only on this computer."
	contains(t, "status", f.run(t, "", "status").out, "Unsent:  "+one+see)
	if r := f.run(t, "", "unmount", "docs"); r != (result{exitOK, "Unmounted.\n", ""}) {
		t.Errorf("nothing waits for this folder: %+v", r)
	}
	if r := f.run(t, "", "unmount", "NAS"); r != (result{exitOK, "Unmounted.\n", "NOTICE: " + one + see + "What waits is sent as long as the engine runs.\n"}) {
		t.Errorf("something waits: %+v", r)
	}
	f.changes.all = append(f.changes.all, unsentFile("w_4", wire.ChangeFailed, nil), unsentFile("w_5", wire.ChangeSettling, nil))
	contains(t, "some need people", f.run(t, "", "status").out, "3 files that programs have saved are only on this computer, and 1 of them needs you."+see)
	if r := f.run(t, "", "status", "--json"); strings.Contains(r.out+r.errOut, "programs have saved") {
		t.Errorf("as JSON: %+v", r)
	}
	if r := f.run(t, "", "unmount", "NAS", "--json"); r.errOut != "" {
		t.Errorf("unmounted, as JSON: %+v", r)
	}

	// Without an answer, nobody may believe that there are none.
	f.changes.noList = wire.Errorf(wire.CodeInternal, "a slow disk")
	const unknown = "Nobody can say at the moment whether files that programs have saved are only on this computer."
	contains(t, "status without an answer", f.run(t, "", "status").out, "Unsent:  "+unknown+see)
	contains(t, "unmounted without an answer", f.run(t, "", "unmount", "NAS").errOut, "NOTICE: "+unknown+see)
	if r := f.run(t, "", "engine", "stop"); r.code != exitOK || !strings.HasPrefix(r.errOut, "NOTICE: "+unknown+see) {
		t.Errorf("stopped without an answer: %+v", r)
	}
}
