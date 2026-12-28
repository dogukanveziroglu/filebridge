package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/client"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// openTerminal returns both ends of a new pseudo terminal: what the user types and
// sees, and what the program gets as standard input.
func openTerminal(t *testing.T) (user, program *os.File) {
	t.Helper()
	user, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo terminals here: %v", err)
	}
	t.Cleanup(func() { user.Close() })
	var number, locked int32
	ioctl(t, user, syscall.TIOCGPTN, unsafe.Pointer(&number))
	ioctl(t, user, syscall.TIOCSPTLCK, unsafe.Pointer(&locked))
	program, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { program.Close() })
	return user, program
}

func ioctl(t *testing.T, f *os.File, request uintptr, arg unsafe.Pointer) {
	t.Helper()
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(arg)); errno != 0 {
		t.Fatal(errno)
	}
}

func echo(t *testing.T, terminal *os.File) bool {
	t.Helper()
	var state syscall.Termios
	ioctl(t, terminal, syscall.TCGETS, unsafe.Pointer(&state))
	return state.Lflag&syscall.ECHO != 0
}

func waitForNoEcho(t *testing.T, terminal *os.File) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); echo(t, terminal); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the echo is still on")
		}
	}
}

func TestSecretFromTerminal(t *testing.T) {
	f := startFake(t)
	user, program := openTerminal(t)
	done := make(chan result, 1)
	go func() {
		done <- runWith(t, program, "--home", f.home, "connections", "add", "sftp", "--label", "NAS",
			"-o", "host=a", "--secret", "pass")
	}()
	waitForNoEcho(t, program)
	if _, err := user.WriteString("hunter2 \n"); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != exitOK || f.created.Options["pass"] != "hunter2 " {
		t.Errorf("got %+v, sent %+v", r, f.created)
	}
	contains(t, "output", r.out+r.errOut, "pass: ", "!hunter2")
	if !echo(t, program) {
		t.Error("the echo stays off")
	}
	// The user sees only what is typed from now on.
	if _, err := user.WriteString("visible\n"); err != nil {
		t.Fatal(err)
	}
	screen := make([]byte, 100)
	n, err := user.Read(screen)
	if got := string(screen[:n]); err != nil || strings.Contains(got, "hunter2") {
		t.Errorf("on the screen: %q, %v", got, err)
	}
}

// Whoever enters another server does not have to begin again for the password.
func TestSecretForAnotherServerAtTheTerminal(t *testing.T) {
	f := startFake(t)
	f.noChange = &wire.Error{Code: wire.CodeSecretsRequired, Message: "this is another server", Details: &wire.Details{Fields: []string{"pass"}}}
	user, program := openTerminal(t)
	done := make(chan result, 1)
	go func() {
		done <- runWith(t, program, "--home", f.home, "connections", "change", "c_1", "-o", "host=b")
	}()
	waitForNoEcho(t, program)
	if _, err := user.WriteString("hunter2\n"); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != exitOK || !maps.Equal(f.changed, map[string]string{"host": "b", "pass": "hunter2"}) {
		t.Errorf("got %+v, sent %+v", r, f.changed)
	}
	contains(t, "output", r.out+r.errOut, "this is another server\npass: ", "Changed c_1", "!hunter2")
}

// The first secret was given in the right way, and only the engine knows that another one is needed again.
func TestSecondSecretForAnotherServerAtTheTerminal(t *testing.T) {
	f := startFake(t)
	f.noChange = &wire.Error{Code: wire.CodeSecretsRequired, Message: "this is another server", Details: &wire.Details{Fields: []string{"key_pem"}}}
	user, program := openTerminal(t)
	done := make(chan result, 1)
	go func() {
		done <- runWith(t, program, "--home", f.home, "connections", "change", "c_1", "-o", "host=b", "--secret", "pass")
	}()
	waitForNoEcho(t, program)
	if _, err := user.WriteString("hunter2\nthe-key\n"); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != exitOK || !maps.Equal(f.changed, map[string]string{"host": "b", "pass": "hunter2", "key_pem": "the-key"}) {
		t.Errorf("got %+v, sent %+v", r, f.changed)
	}
}

func TestInterruptedSecretRestoresTheTerminal(t *testing.T) {
	f := startFake(t)
	user, program := openTerminal(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	go func() {
		var out bytes.Buffer
		done <- run(ctx, []string{"--home", f.home, "connections", "add", "sftp", "--label", "NAS", "--secret", "pass"}, program, &out, &out)
	}()
	waitForNoEcho(t, program)
	cancel() // what Ctrl+C does
	if code := <-done; code != exitError {
		t.Errorf("exit code %d", code)
	}
	if !echo(t, program) {
		t.Error("the echo stays off")
	}
	if f.created != nil {
		t.Error("the connection was added")
	}

	// The read still goes on, and it knows only the number of the file. As soon as this terminal is closed, that of the next test
	// can have the number, and the read would take what is typed there. It ends with a line, and turns the echo on again.
	var state syscall.Termios
	ioctl(t, program, syscall.TCGETS, unsafe.Pointer(&state))
	state.Lflag &^= syscall.ECHO
	ioctl(t, program, syscall.TCSETS, unsafe.Pointer(&state))
	if _, err := user.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); !echo(t, program); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the read does not end")
		}
	}
}

func TestTrustAtTheTerminal(t *testing.T) {
	size := int64(1)
	for _, test := range []struct {
		name, old, typed string
		decision         string // empty: refused
	}{
		{"new key", "", "yes\n", wire.DecisionAccept},
		{"new key, refused", "", "no\n", ""},
		{"new key, only Enter", "", "\n", ""},
		{"changed key", oldKey, "replace\n", wire.DecisionReplace},
		{"changed key, yes is not enough", oldKey, "yes\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := startFake(t)
			f.listing.Entries = []wire.Entry{{Name: "file", Kind: wire.File, Size: &size}}
			f.challenge = &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey, OldFingerprint: test.old}
			user, program := openTerminal(t)
			if _, err := user.WriteString(test.typed); err != nil {
				t.Fatal(err)
			}
			r := runWith(t, program, "--home", f.home, "ls", "c_1")
			contains(t, "question", r.errOut, "nas.example:22", newKey, test.old)
			if f.decision != test.decision {
				t.Errorf("decision %q, want %q", f.decision, test.decision)
			}
			if listed := strings.Contains(r.out, "file"); listed != (test.decision != "") || (r.code == exitOK) != listed {
				t.Errorf("got %+v", r)
			}
		})
	}
}

// Behind one connection there can be several servers, so the folder can ask what the root of the connection does not.
func TestTrustForAMountAtTheTerminal(t *testing.T) {
	for _, at := range []string{"", "docs"} {
		f := startFake(t)
		f.challenge, f.asksAt = &wire.Challenge{ID: "ch1", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}, at
		user, program := openTerminal(t)
		if _, err := user.WriteString("yes\n"); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, "--home", f.home, "mount", "c_1:docs")
		if r.code != exitOK || f.decision != wire.DecisionAccept || f.path != "docs" || !strings.Contains(r.out, "“NAS” is in ") {
			t.Errorf("a question about %q: got %+v, decision %q", at, r, f.decision)
		}
		contains(t, "what the user sees", r.errOut, newKey, `type "yes"`)
	}
}

// Each server on the way is a question of its own. Whoever says no to one is not asked about those behind it.
func TestTrustServersOnTheWayAtTheTerminal(t *testing.T) {
	for typed, asked := range map[string]int{"yes\nyes\nyes\n": 3, "yes\nno\n": 2} {
		f := startBehind(t)
		threeQuestions(f)
		user, program := openTerminal(t)
		if _, err := user.WriteString(typed); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, "--home", f.home, "connections", "check", "c_inner")
		if n := strings.Count(r.errOut, "To trust this key"); n != asked || (r.code == exitOK) != (asked == 3) {
			t.Errorf("%q: asked %d times, want %d: %+v", typed, n, asked, r)
		}
		if asked == 2 {
			contains(t, "refused", r.errOut, "the server is not trusted, so no login was attempted there\n", "!ch3")
		}
	}
}

// The question says what goes, and only the right word is a yes.
func TestEraseAtTheTerminal(t *testing.T) {
	size := int64(2048)
	big, small, unclear := binned("e_1", "docs", wire.Folder, nil), binned("e_2", "a\u202e.txt", wire.File, &size), binned("e_3", "c", wire.File, &size)
	big.Holds, unclear.Unclear, small.Replaced = 2, true, true
	many := []wire.TrashEntry{}
	for i := range 12 {
		many = append(many, binned(fmt.Sprint("m_", i), fmt.Sprint("many/", i), wire.File, &size))
	}
	next := "+2"
	day := time.Date(2026, 12, 24, 17, 0, 0, 0, time.Local)
	big.DeletedAt, small.DeletedAt, unclear.DeletedAt, many[9].DeletedAt = day, day, day.Add(-24*time.Hour), day
	const end = "Nobody can bring that back. To go on, type \"delete\": "
	for _, test := range []struct {
		name, args string
		totals     wire.TrashTotals
		question   string
	}{
		{"everything", "empty", wire.TrashTotals{Things: 43, Replaced: 42, Bytes: 12 << 20, Unsized: 40, Holds: 12, Left: 5},
			"This deletes 43 things of all connections for good: 1 that was deleted or moved and 42 old versions of files. The files have 12.0 MiB; nobody has counted what is in 40 more things, such as folders.\n" +
				"12 more things of the list are inside of that and go too. Old versions of files go with their folder as well.\n" +
				"5 things stay in the trash: another transfer works with them, nobody knows whether all of them is there, or something in them may have been written after they were copied to another connection.\n" + end},
		{"only files", "empty c_1", wire.TrashTotals{Things: 1, Bytes: 2048}, "This deletes 1 thing of c_1 for good. The files have 2.0 KiB.\n" + end},
		{"only folders", "empty --older-than 2w", wire.TrashTotals{Things: 2, Unsized: 2, Holds: 1},
			"This deletes 2 things of all connections for good, only what was deleted, moved or replaced more than 2 weeks ago. Nobody has counted how much that is.\n1 more thing of the list is inside of that and goes too. Old versions of files go with their folder as well.\n" + end},
		{"of this computer", "empty local --older-than 1d", wire.TrashTotals{Things: 1, Bytes: 2048},
			"This deletes 1 thing of this computer for good, only what was deleted, moved or replaced more than 1 day ago. The files have 2.0 KiB.\n" + end},
		{"an old version", "empty local --replaced", wire.TrashTotals{Things: 1, Replaced: 1, Bytes: 2048}, "This deletes 1 old version of a file of this computer for good. The files have 2.0 KiB.\n" + end},
		{"chosen ones", "delete e_1 e_3 e_2 e_1", wire.TrashTotals{},
			"This deletes 3 things for good: 2 that were deleted or moved and 1 old version of a file. The files have 4.0 KiB; nobody has counted what is in 1 more thing, such as folders.\n" +
				"  c_1:docs/, deleted 2026-12-24 17:00:00 (2 more things of this list are inside of it)\n  c_1:a\\u202e.txt, replaced 2026-12-24 17:00:00\n" +
				"  c_1:c, deleted 2026-12-23 17:00:00 (nobody knows whether all of it is there)\n" +
				"2 more things of the list are inside of that and go too. Old versions of files go with their folder as well.\n" + end},
		{"many", "delete m_0 m_1 m_2 m_3 m_4 m_5 m_6 m_7 m_8 m_9 m_10 m_11", wire.TrashTotals{}, "  c_1:many/9, deleted 2026-12-24 17:00:00\n  and 2 more\n" + end},
	} {
		for typed, agrees := range map[string]bool{"delete\n": true, " delete \n": true, "\n": false, "yes\n": false, "DELETE\n": false, "delet\n": false, "\x04": false} {
			f := startFake(t)
			test.totals.Seen = "9-3"
			page := wire.Trash{Entries: append([]wire.TrashEntry{big, small}, many...), Totals: &test.totals, Next: &next}
			f.queue.trash = map[string]wire.Trash{"": page, "c_1": page, "local": page, "local replaced": page, next: {Entries: []wire.TrashEntry{unclear}}}
			f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
			user, program := openTerminal(t)
			if _, err := user.WriteString(typed); err != nil {
				t.Fatal(err)
			}
			r := runWith(t, program, append([]string{"--home", f.home, "trash"}, strings.Fields(test.args)...)...)
			if !strings.Contains(r.errOut, test.question) {
				t.Errorf("%s: the question is\n%s\nwant\n%s", test.name, r.errOut, test.question)
			}
			want := exitError
			if agrees && test.totals.Left > 0 {
				want = exitSkipped
			} else if agrees {
				want = exitOK
			}
			if agrees != (len(f.queue.erases) == 1) || r.code != want {
				t.Errorf("%s, %q: got %+v, sent %+v", test.name, typed, r, f.queue.erases)
			}
			// The engine has to know what the user has agreed to.
			if want := map[string]int64{"e_1": 2, "e_2": 0, "e_3": 0}; agrees && test.name == "chosen ones" && !maps.Equal(f.queue.erases[0].Holds, want) {
				t.Errorf("sent %+v, want %v", f.queue.erases[0], want)
			}
			if !agrees {
				contains(t, test.name, r.errOut, "nothing was deleted")
			}
		}
	}

	f := startFake(t)
	f.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{big}}}
	_, program := openTerminal(t)
	if r := runWith(t, program, "--home", f.home, "trash", "delete", "e_1", "e_9"); r.code != exitError || !strings.Contains(r.errOut, `the ID "e_9"`) || strings.Contains(r.errOut, "This deletes") {
		t.Errorf("an ID that does not exist: %+v", r)
	}
	// The output of --json is for a program, which cannot answer.
	if r := runWith(t, program, "--home", f.home, "trash", "empty", "--json"); r.code != exitUsage {
		t.Errorf("--json at a terminal: %+v", r)
	}
}

// An erase has found something else in the place of a thing. Whoever chooses the thing or the folder around it reads that
// before he says yes, however much else there is, and the engine gets to know what he has read.
func TestEraseNamesWhatNobodyHasChosen(t *testing.T) {
	day := time.Date(2026, 12, 24, 17, 0, 0, 0, time.Local)
	entry := func(id, path, problem string) wire.TrashEntry {
		e := binned(id, path, wire.File, ptr(int64(1)))
		if e.DeletedAt = day; problem != "" {
			e.Problem, e.Mark = &wire.ErrorPayload{Code: wire.CodeChanged, Message: problem}, "mark of "+id
		}
		return e
	}
	folder := binned("e_1", "docs", wire.Folder, nil)
	folder.Holds, folder.DeletedAt, folder.Problem = 14, day, &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "it stays"}
	all, args, asBefore := []wire.TrashEntry{folder}, []string{"e_1"}, entry("e_3", "docs/bin/fine", "")
	asBefore.Problem = &wire.ErrorPayload{Code: wire.CodeRemoteDenied, Message: "somebody else owns it"}
	all = append(all, asBefore, entry("e_4", "docs2/bin/new", "it is beside the folder"))
	want := map[string]string{}
	for i := range 12 { // more than a text names
		id := fmt.Sprint("n_", i)
		all, want[id] = append(all, entry(id, fmt.Sprint("docs/bin/", i), "something else is there")), "mark of "+id
	}
	for i := range 11 {
		id := fmt.Sprint("m_", i)
		all, args = append(all, entry(id, fmt.Sprint("many/", i), "")), append(args, id)
	}
	all, args = append(all, entry("e_2", "own", "this is new")), append(args, "e_2")
	want["e_2"] = "mark of e_2"

	f := startFake(t)
	next := "+2"
	f.queue.trash = map[string]wire.Trash{"": {Entries: all[:5], Next: &next}, next: {Entries: all[5:]}}
	f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
	user, program := openTerminal(t)
	if _, err := user.WriteString("delete\n"); err != nil {
		t.Fatal(err)
	}
	r := runWith(t, program, append([]string{"--home", f.home, "trash", "delete"}, args...)...)
	if r.code != exitOK || len(f.queue.erases) != 1 || !maps.Equal(f.queue.erases[0].Marks, want) {
		t.Fatalf("got %+v, sent %+v, want %v", r, f.queue.erases, want)
	}
	const at = "deleted 2026-12-24 17:00:00 (the last try has failed: "
	contains(t, "question", r.errOut, "such as folders.\n  c_1:own, "+at+"this is new)\n  c_1:docs/bin/0, inside of another one, "+at+"something else is there)\n",
		"!it is beside", "  c_1:docs/bin/11, inside of another one, "+at+"something else is there)\n  c_1:docs/, deleted 2026-12-24 17:00:00 (14 more things of this list are inside of it; the last try has failed: it stays)\n  c_1:many/0, ",
		"\n  and 3 more\n14 more things of the list are inside of that", "!fine", "!docs2")
}

// Something new is in the place of thousands of things in one folder. What the user has read of them fits into the request.
func TestEraseWithThousandsOfNews(t *testing.T) {
	f := startFake(t)
	folder := binned("e_1", "docs", wire.Folder, nil)
	folder.Holds = 5000
	page := wire.Trash{Entries: []wire.TrashEntry{folder}}
	for i := range 5000 {
		name := fmt.Sprintf("%0240d", i)
		e := binned(fmt.Sprintf("%026d", i), "docs/bin/"+name, wire.File, ptr(int64(1)))
		e.Problem, e.Mark = &wire.ErrorPayload{Code: wire.CodeChanged, Message: "something else is at the place of " + name}, "123456789abc"
		page.Entries = append(page.Entries, e)
	}
	f.queue.trash = map[string]wire.Trash{"": page}
	f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
	user, program := openTerminal(t)
	if _, err := user.WriteString("delete\n"); err != nil {
		t.Fatal(err)
	}
	if r := runWith(t, program, "--home", f.home, "trash", "delete", "e_1"); r.code != exitOK || len(f.queue.erases) != 1 || len(f.queue.erases[0].Marks) != 5000 {
		t.Errorf("exit code %d, and it ends with %s", r.code, r.errOut[max(0, len(r.errOut)-500):])
	}
}

// What has something new in it can be the only version. Whoever has chosen it together with many others has to read that
// before he agrees.
func TestWhatIsNewComesFirstInTheQuestion(t *testing.T) {
	day := time.Date(2026, 12, 24, 17, 0, 0, 0, time.Local)
	isNew := &wire.ErrorPayload{Code: wire.CodeChanged, Message: "something in it may have been written after it was copied"}
	line := func(id string, e wire.TrashEntry, where string) string {
		return fmt.Sprintf("  c_1:docs/%s/, %smoved 2026-12-24 17:00:00 (%s)\n", id, where, e.Problem.Message)
	}
	var entries []wire.TrashEntry
	var ids []string
	first := ""
	add := func(e wire.TrashEntry) wire.TrashEntry {
		e.DeletedAt = day
		entries, ids = append(entries, e), append(ids, e.ID)
		return e
	}
	for i := range 12 {
		add(binned(fmt.Sprint("m_", i), fmt.Sprint("many/", i), wire.File, ptr(int64(1))))
	}
	for i := range 11 { // more than a text names otherwise
		id := fmt.Sprint("n_", i)
		e := lookedAt(movedAway(id, "docs", id, wire.Folder), true, wire.CodeChanged, isNew.Message)
		if i%2 == 1 {
			e.Problem = &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "nobody could look at its copy"}
		}
		first += line(id, add(e), "")
	}
	around := binned("e_1", "old", wire.Folder, nil)
	around.Holds, around.DeletedAt = 2, day
	inside, quiet := movedAway("e_2", "docs", "log", wire.Folder), movedAway("e_3", "docs", "quiet", wire.File)
	inside.Unproven, inside.Problem, inside.DeletedAt, inside.Place, quiet.Place = true, isNew, day, around.Place+"/bin/log", around.Place+"/bin/quiet"
	elsewhere := inside
	elsewhere.ID, elsewhere.Path, elsewhere.Connection = "e_4", "docs/elsewhere", "c_2"
	calm, along := binned("e_5", "calm", wire.Folder, nil), movedAway("e_6", "docs", "along", wire.File)
	calm.Holds, calm.DeletedAt, along.Place = 1, day, calm.Place+"/bin/along"

	const warning = "What is in that was not copied."
	move := between(wire.TransferFinished, 120, 3)
	move.Warnings = []string{warning}
	for _, test := range []struct {
		name     string
		chosen   []string
		question string
		isWarned bool
	}{
		{"many", ids, first + "  and 12 more\n", true},
		{"two", []string{"m_0", "n_3"}, line("n_3", entries[15], "") + "  c_1:many/0, deleted 2026-12-24 17:00:00\n", true},
		{"inside of another one", []string{"m_0", "e_1"}, line("log", inside, "inside of another one, ") + "  c_1:old/, deleted 2026-12-24 17:00:00 (2 more things of this list are inside of it)\n  c_1:many/0, deleted 2026-12-24 17:00:00\n", true},
		{"both of them", []string{"e_1", "e_2"}, line("log", inside, "") + "  c_1:old/, deleted", true},
		{"nothing new", []string{"m_1"}, "  c_1:many/1, deleted 2026-12-24 17:00:00\n", false},
		{"an original in it, and nothing new", []string{"e_5"}, "  c_1:calm/, deleted 2026-12-24 17:00:00 (1 more thing of this list is inside of it)\n", true},
	} {
		f := startFake(t)
		f.queue.trash = map[string]wire.Trash{"": {Entries: append([]wire.TrashEntry{around}, entries...), Next: ptr("+2")}, "+2": {Entries: []wire.TrashEntry{elsewhere, quiet, inside, calm, along}}}
		f.queue.set(move)
		user, program := openTerminal(t)
		if _, err := user.WriteString("no\n"); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, append([]string{"--home", f.home, "trash", "delete"}, test.chosen...)...)
		if r.code != exitError || f.queue.erases != nil || !strings.Contains(r.errOut, "\n"+test.question) || strings.Contains(r.errOut, "elsewhere") || strings.Contains(r.errOut, "quiet") {
			t.Errorf("%s: the question is\n%s\nwant\n%s", test.name, r.errOut, test.question)
		}
		if strings.HasPrefix(r.errOut, "Warning of the move t_1: "+warning+"\nThis deletes ") != test.isWarned {
			t.Errorf("%s: the warning of the move is in the question: %s", test.name, r.errOut)
		}
	}
}

// The question is open, and meanwhile an erase of everything finds something new in the original. For the engine, a yes would be
// that of somebody who has looked at that. So the command asks once more, and says it.
func TestQuestionThatIsOutOfDate(t *testing.T) {
	const isNew = "something in it may have been written after it was copied"
	docs := movedAway("e_1", "docs", "a", wire.Folder)
	around := binned("e_2", "old", wire.Folder, nil)
	around.Holds = 1
	inside := docs
	inside.ID, inside.Place = "e_3", around.Place+"/bin/a"
	newer := func(mark string) wire.TrashEntry { // the words are the same
		e := lookedAt(docs, true, wire.CodeChanged, isNew)
		e.Mark = mark
		return e
	}
	for name, test := range map[string]struct {
		id     string
		before []wire.TrashEntry
		after  []wire.TrashEntry
		typed  string // as the second answer
		asked  int
		code   int
	}{
		"nothing has changed":   {"e_1", []wire.TrashEntry{docs}, []wire.TrashEntry{docs}, "", 1, exitOK},
		"something new in it":   {"e_1", []wire.TrashEntry{docs}, []wire.TrashEntry{lookedAt(docs, true, wire.CodeChanged, isNew)}, "no\n", 2, exitError},
		"and it goes anyhow":    {"e_1", []wire.TrashEntry{docs}, []wire.TrashEntry{lookedAt(docs, true, wire.CodeChanged, isNew)}, "delete\n", 2, exitOK},
		"another version of it": {"e_1", []wire.TrashEntry{newer("a")}, []wire.TrashEntry{newer("b")}, "no\n", 2, exitError},
		"something new inside":  {"e_2", []wire.TrashEntry{around, inside}, []wire.TrashEntry{around, lookedAt(inside, true, wire.CodeChanged, isNew)}, "no\n", 2, exitError},
		"it has gone":           {"e_1", []wire.TrashEntry{docs}, []wire.TrashEntry{around}, "", 1, exitError},
	} {
		f := startFake(t)
		f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
		f.queue.trash = map[string]wire.Trash{"": {Entries: test.before}}
		user, program := openTerminal(t)
		questions := &watched{onText: map[int]func(){}, text: "Nobody can bring that back."}
		questions.onText[1] = func() {
			f.queue.trash = map[string]wire.Trash{"": {Entries: test.after}}
			_, _ = user.WriteString("delete\n")
		}
		questions.onText[2] = func() { _, _ = user.WriteString(test.typed) }
		var out bytes.Buffer
		code := run(t.Context(), []string{"--home", f.home, "trash", "delete", test.id}, program, &out, questions)
		if code != test.code || questions.n != test.asked || len(f.queue.erases) != map[bool]int{true: 1, false: 0}[code == exitOK] {
			t.Errorf("%s: code %d after %d questions, sent %+v\n%s", name, code, questions.n, f.queue.erases, questions)
		}
		if last := questions.String()[strings.LastIndex(questions.String(), "This deletes"):]; (test.asked == 2) != strings.Contains(last, isNew) {
			t.Errorf("%s: the last question is\n%s", name, last)
		}
		// The engine gets what the user has read, so that it can refuse something newer.
		if code == exitOK && (f.queue.erases[0].Marks == nil || (test.asked == 2) != strings.Contains(f.queue.erases[0].Marks["e_1"], isNew)) {
			t.Errorf("%s: sent %+v", name, f.queue.erases[0])
		}
	}
}

// watched is an output that does something when a text comes for the first, the second or another time.
type watched struct {
	output
	text   string
	n      int
	onText map[int]func()
}

func (w *watched) Write(p []byte) (int, error) {
	n, err := w.output.Write(p)
	for w.n < strings.Count(w.String(), w.text) {
		w.n++
		if do := w.onText[w.n]; do != nil {
			do()
		}
	}
	return n, err
}

// Where filebridge can delete nothing, it looks at the originals of moves all the same, and the question says that. It also says
// how large an original is, also if that is a folder.
func TestQuestionWhereNothingCanGo(t *testing.T) {
	folder, file := movedAway("e_1", "docs", "a", wire.Folder), movedAway("e_2", "docs", "b", wire.File)
	folder.Size, file.Size = ptr(int64(48<<30)), ptr(int64(1<<30))
	deleted := folder
	deleted.MovedTo = nil
	const (
		looks = " for good. It looks at them once more, and then says what to delete on the server itself.\n"
		says  = " for good. It only says what to delete on the server itself.\n"
	)
	for _, test := range []struct {
		typ, args string
		entries   []wire.TrashEntry
		want      string // before the question; empty: nothing
	}{
		{"webdav", "delete e_1 e_2", []wire.TrashEntry{file, folder}, "On c_1, filebridge cannot delete folders" + looks},
		{"webdav", "delete e_2", []wire.TrashEntry{file}, ""},
		{"drive", "delete e_1 e_2", []wire.TrashEntry{file, folder}, "On c_1, filebridge cannot delete anything" + looks},
		{"drive", "empty", []wire.TrashEntry{file, folder}, "On c_1, filebridge cannot delete anything" + looks},
		{"drive", "empty --transfer t_1", []wire.TrashEntry{folder}, "On c_1, filebridge cannot delete anything" + looks},
		{"webdav", "delete e_1 e_2", []wire.TrashEntry{file, deleted}, "On c_1, filebridge cannot delete folders" + says},
		{"drive", "empty", []wire.TrashEntry{deleted, file}, "On c_1, filebridge cannot delete anything" + looks},
		{"webdav", "empty c_1", []wire.TrashEntry{file}, ""},
		{"ftp", "empty", []wire.TrashEntry{file, folder}, ""},
		{"sftp", "delete e_1 e_2", []wire.TrashEntry{file, folder}, ""},
	} {
		f := startFake(t)
		f.typ = test.typ
		page := wire.Trash{Entries: test.entries, Totals: &wire.TrashTotals{Things: 2, Bytes: 49 << 30, Seen: "9-2"}}
		f.queue.trash = map[string]wire.Trash{"": page, "c_1": page, " of t_1": page}
		f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
		user, program := openTerminal(t)
		if _, err := user.WriteString("no\n"); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, append([]string{"--home", f.home, "trash"}, strings.Fields(test.args)...)...)
		if !strings.Contains(r.errOut, "\n"+test.want+"Nobody can bring that back. ") || (test.want == "") == strings.Contains(r.errOut, "on the server itself") {
			t.Errorf("%s, %s: the question is\n%s\nwant before its end\n%s", test.typ, test.args, r.errOut, test.want)
		}
		if len(test.entries) == 2 {
			contains(t, test.typ+", "+test.args, r.errOut, "This deletes 2 things ", "The files have 49.0 GiB.\n", "!Nobody has counted")
		}
	}
}

// If more has come into the trash since the question, nobody has agreed to delete that.
func TestTrashThatGrowsDuringTheQuestion(t *testing.T) {
	for typed, want := range map[string]int{"delete\ndelete\n": exitOK, "delete\nno\n": exitError} {
		f := startFake(t)
		totals := wire.TrashTotals{Things: 1, Bytes: 2048, Seen: "old"}
		f.queue.trash = map[string]wire.Trash{"": {Totals: &totals}}
		f.queue.set(taking(wire.OperationErase, wire.TransferFinished, 3))
		f.queue.refuse = func() error {
			if totals.Seen == "new" {
				return nil
			}
			totals.Things, totals.Seen = 2, "new"
			return wire.Errorf(wire.CodeChanged, "there is more in the trash")
		}
		user, program := openTerminal(t)
		if _, err := user.WriteString(typed); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, "--home", f.home, "trash", "empty")
		if r.code != want {
			t.Errorf("%q: got %+v", typed, r)
		}
		contains(t, "errors", r.errOut, "This deletes 1 thing of all", "More has come into the trash meanwhile.\nThis deletes 2 things of all")
		if n := len(f.queue.erases); n != 1 && want == exitError || n != 2 && want == exitOK || f.queue.erases[n-1].All.Seen != []string{"old", "new"}[n-1] {
			t.Errorf("%q: sent %+v", typed, f.queue.erases)
		}
	}
}

// A code is valid for a few seconds only, so at a terminal it waits for the user.
func TestUIAtTheTerminal(t *testing.T) {
	const question = "(press Enter here to get one)"
	start := func(t *testing.T) (f *fakeEngine, browser string, user *os.File, j *job) {
		f, browser = startFake(t), fakeBrowser(t, "")
		user, program := openTerminal(t)
		return f, browser, user, f.background(t, program, "ui")
	}
	press := func(t *testing.T, user *os.File, key string) {
		t.Helper()
		if _, err := user.WriteString(key); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("the browser does not appear", func(t *testing.T) {
		f, browser, user, j := start(t)
		waitForFile(t, filepath.Join(browser, "page"))
		j.find(t, `(If they do not appear, press Enter here\.\n)`) // it says that after it has started the browser
		press(t, user, "\n")
		j.find(t, question)
		f.noPages(t)
		time.Sleep(50 * time.Millisecond)
		contains(t, "output", j.errOut.String(), "!Code")
		press(t, user, "\n")
		signIn(t, f.address(t), j.find(t, codePattern))
		if code := j.wait(t); code != exitOK {
			t.Errorf("code %d, %s", code, j.errOut.String())
		}
	})
	t.Run("no more input", func(t *testing.T) {
		f, browser, user, j := start(t)
		waitForFile(t, filepath.Join(browser, "page"))
		press(t, user, "\x04") // Ctrl+D
		if code := j.wait(t); code != exitError {
			t.Errorf("code %d", code)
		}
		contains(t, "output", j.errOut.String(), "cannot read from the terminal")
		f.noPages(t)
	})
}

// The key of a server changes while a transfer runs.
func TestTrustInTheMiddleOfACopy(t *testing.T) {
	for typed, want := range map[string]int{"replace\n": exitOK, "no\n": exitError} {
		f := startFake(t)
		f.challenge = &wire.Challenge{ID: "ch", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey, OldFingerprint: oldKey}
		waiting := waitingFor(wire.CodeTrustRequired, f.challenge)
		f.queue.set(transferIn(wire.TransferActive, 1), waiting)
		f.queue.asked = func() {
			if f.challenge == nil {
				f.queue.asked = nil
				// The queue needs a moment to notice the answer.
				f.queue.set(waiting, waiting, transferIn(wire.TransferActive, 5), transferIn(wire.TransferFinished, 10))
			}
		}
		user, program := openTerminal(t)
		if _, err := user.WriteString(typed); err != nil {
			t.Fatal(err)
		}
		r := runWith(t, program, "--home", f.home, "cp", "c_1:docs", "/srv/copy")
		if r.code != want {
			t.Errorf("%q: exit code %d, want %d; %s", typed, r.code, want, r.errOut)
		}
		if n := strings.Count(r.errOut, "To trust this key"); n != 1 {
			t.Errorf("%q: asked %d times: %s", typed, n, r.errOut)
		}
		if want == exitOK {
			contains(t, "summary", r.out, "10 of 10 files copied")
		} else {
			contains(t, "errors", r.errOut, "not trusted", "t_1 stays in the queue")
		}
	}
}

// At a terminal the progress stays in one line, which ends before anything else is shown.
func TestProgressAtTheTerminal(t *testing.T) {
	f := startFake(t)
	f.queue.set(transferIn(wire.TransferActive, 1), transferIn(wire.TransferActive, 9), transferIn(wire.TransferFinished, 10))
	user, program := openTerminal(t)
	if code := run(t.Context(), []string{"--home", f.home, "cp", "c_1:docs", "/srv/copy"}, program, program, program); code != exitOK {
		t.Errorf("exit code %d", code)
	}
	screen := ""
	for part := make([]byte, 4096); !strings.Contains(screen, "t_1: finished"); {
		n, err := user.Read(part)
		if err != nil {
			t.Fatal(err)
		}
		screen += string(part[:n])
	}
	// The terminal turns \n into \r\n.
	lines := strings.Split(screen, "\r\n")
	if updates := strings.Count(lines[0], "\r"); updates != 3 {
		t.Errorf("%d updates in the first line, want 3: %q", updates, lines[0])
	}
	if len(lines) < 2 || lines[1] != "From:    c_1:docs" {
		t.Errorf("the summary does not begin on a line of its own: %q", lines)
	}
}

// The same with rclone and a server that nobody knows yet: one answer is enough, and the
// transfer that has waited for it goes on by itself.
func TestTrustInTheMiddleOfARealCopy(t *testing.T) {
	remote, local, folder := t.TempDir(), t.TempDir(), t.TempDir()
	server := testssh.Start(t, testssh.Config{Dir: remote})
	initStore(t, folder)
	startEngine(t, folder)
	id, _ := addServer(t, folder, server)
	tree := writeTree(t, filepath.Join(local, "music"), 10)
	user, program := openTerminal(t)
	if _, err := user.WriteString("yes\n"); err != nil {
		t.Fatal(err)
	}
	r := runWith(t, program, "--home", folder, "cp", filepath.Join(local, "music"), id+":")
	if r.code != exitOK || strings.Count(r.errOut, "To trust this key") != 1 {
		t.Errorf("got %+v", r)
	}
	wantTree(t, filepath.Join(remote, "music"), tree)
}

// The same with rclone. An erase of everything has refused what was written into an original, and later the folder around
// it was deleted too. Whoever deletes that folder for good gets to know of it, although he has chosen only the folder.
func TestQuestionNamesARealOriginal(t *testing.T) {
	disk, target, folder := t.TempDir(), t.TempDir(), t.TempDir()
	writeTree(t, filepath.Join(disk, "docs", "log"), 2)
	initStore(t, folder)
	startEngine(t, folder)
	f := &fakeEngine{home: folder}
	var added wire.Connection
	if r := f.run(t, "", "connections", "add", "local", "--label", "Disk", "--root", disk, "--json"); r.code != exitOK || json.Unmarshal([]byte(r.out), &added) != nil {
		t.Fatalf("add: %+v", r)
	}
	if r := f.run(t, "", "mv", added.ID+":docs/log", target); r.code != exitOK {
		t.Fatalf("mv: %+v", r)
	}
	there, err := filepath.Glob(filepath.Join(disk, "docs", ".filebridge-trash", "*", "log"))
	if err != nil || len(there) != 1 {
		t.Fatalf("in the trash: %q, %v", there, err)
	}
	if err := os.WriteFile(filepath.Join(there[0], "late.txt"), []byte("only here"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := f.run(t, "", "trash", "empty", "--yes"); r.code != exitError {
		t.Errorf("the original goes: %+v", r)
	}
	if r := f.run(t, "", "rm", added.ID+":docs"); r.code != exitOK {
		t.Fatalf("rm: %+v", r)
	}
	var trash wire.Trash
	if r := f.run(t, "", "trash", "--json"); json.Unmarshal([]byte(r.out), &trash) != nil || len(trash.Entries) != 2 {
		t.Fatalf("the trash has %+v", r)
	}
	i := slices.IndexFunc(trash.Entries, func(e wire.TrashEntry) bool { return e.MovedTo == nil })
	if i < 0 {
		t.Fatalf("the folder is not in the trash: %+v", trash.Entries)
	}
	user, program := openTerminal(t)
	if _, err := user.WriteString("no\n"); err != nil {
		t.Fatal(err)
	}
	r := runWith(t, program, "--home", folder, "trash", "delete", trash.Entries[i].ID)
	contains(t, "the question", r.errOut, "This deletes 1 thing for good. ", "\n  "+added.ID+":docs/log/, inside of another one, moved ", "may have been written after it was copied", "nothing was deleted")
}

// inShell runs a script in a terminal of its own, with a shell that manages jobs: only then the terminal stops them. waitFor returns when
// the terminal shows a text.
func inShell(t *testing.T, folder, script string) (user *os.File, waitFor func(text string)) {
	t.Helper()
	user, terminal := openTerminal(t)
	shell := exec.Command("/bin/sh", "-c", "set -m; "+script, os.Args[0])
	shell.Env = append(os.Environ(), "FILEBRIDGE_TEST_MAIN=1", "FILEBRIDGE_HOME="+folder, "HOME="+t.TempDir(), "DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent/bus")
	shell.Stdin, shell.Stdout, shell.Stderr = terminal, terminal, terminal
	shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Pdeathsig: syscall.SIGKILL}
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shell.Process.Kill(); _ = shell.Wait() })
	said := make(chan string, 1000)
	go func() {
		for lines := bufio.NewScanner(user); lines.Scan(); {
			said <- lines.Text()
		}
	}()
	return user, func(text string) {
		t.Helper()
		var all []string
		for limit := time.After(30 * time.Second); ; {
			select {
			case line := <-said:
				if all = append(all, line); strings.Contains(line, "the shell goes on") {
					t.Fatalf("the engine was stopped: %q", all)
				} else if strings.Contains(line, text) {
					return
				}
			case <-limit:
				t.Fatalf("it has never said %q, but %q", text, all)
			}
		}
	}
}

// inTerminal finds the engine that such a script has started, and stops it at the end.
func inTerminal(t *testing.T, folder string) (home.Dirs, *client.Client) {
	t.Helper()
	dirs, err := home.Resolve(folder)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(t.Context(), dirs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.Raw(context.Background(), http.MethodPost, "/v1/engine/stop", nil) })
	return dirs, c
}

// A terminal can be set so that it stops every program in the background that writes there. The engine writes there all the time.
func TestEngineInTheBackground(t *testing.T) {
	folder := t.TempDir()
	initStore(t, folder)
	_, waitFor := inShell(t, folder, `stty tostop; "$0" engine run & sleep 1000`)
	waitFor("Stop it with Ctrl+C")
	inTerminal(t, folder)
}

// A program that waits for a folder of a stopped engine cannot be ended. So Ctrl+Z does not stop the engine, nor what runs beside it in the
// terminal, and says what to do instead.
func TestEngineGoesOnAfterCtrlZ(t *testing.T) {
	folder := t.TempDir()
	initStore(t, folder)
	// What the engine says goes through a program that Ctrl+Z stops too. It lives as long as the engine, which could not end in order without
	// a reader.
	user, waitFor := inShell(t, folder, `"$0" engine run 2>&1 | (trap "" INT; exec cat); echo the shell goes on; sleep 1000`)
	waitFor("Stop it with Ctrl+C")
	dirs, c := inTerminal(t, folder)
	for range 2 {
		if _, err := user.Write([]byte{'Z' & 0x1f}); err != nil {
			t.Fatal(err)
		}
		waitFor("The engine goes on")
		if _, err := c.Raw(t.Context(), http.MethodGet, "/v1/engine", nil); err != nil {
			t.Errorf("the engine does not answer: %v", err)
		}
	}
	// Ctrl+C still ends it.
	if _, err := user.Write([]byte{'C' & 0x1f}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := dirs.ReadRuntime(); errors.Is(err, home.ErrNoEngine) {
			break
		} else if time.Now().After(end) {
			t.Fatal("the engine has not ended")
		}
	}
}
