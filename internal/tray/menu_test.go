package tray

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// lay writes a menu as text: what is under a line stands after two spaces, "---" is a rule, "(…)" is a line that nobody can click, and "[x]" one that is on.
func lay(lines []Line) string {
	var b strings.Builder
	var write func(lines []Line, before string)
	write = func(lines []Line, before string) {
		for _, l := range lines {
			text := l.Text
			switch {
			case l.IsRule:
				text = "---"
			case l.IsOff:
				text = "(" + text + ")"
			case l.HasCheck:
				text = map[bool]string{true: "[x] ", false: "[ ] "}[l.IsChecked] + text
			}
			b.WriteString(before + text + "\n")
			write(l.Under, before+"  ")
		}
	}
	write(lines, "")
	return b.String()
}

func eta(s int64) *int64 { return &s }

func running(a answers) *State {
	s := &State{}
	s.begin(a)
	return s
}

func reason(code wire.Code) *wire.ErrorPayload {
	return &wire.ErrorPayload{Code: code, Message: "what a server says", Retryable: code.Retryable()}
}

// place is how a volume is named in the menu: on Windows with its drive.
func place(name, drive, more string) string {
	parts := []string{}
	if names.HasDrives {
		parts = append(parts, drive)
	}
	if more != "" {
		parts = append(parts, more)
	}
	if len(parts) == 0 {
		return name
	}
	return name + " (" + strings.Join(parts, ", ") + ")"
}

const end = `---
Open filebridge
[ ] Start filebridge when I sign in
Quit
`

func TestMenu(t *testing.T) {
	nas := wire.Connection{ID: "c_nas", Label: "NAS", Type: "sftp"}
	box := wire.Connection{ID: "c_box", Label: "box", Type: "webdav"}
	here := wire.Connection{ID: "local", Label: "This computer", Type: "local", BuiltIn: true}
	way := wire.Connection{ID: "c_way", Label: "bastion", Type: "ssh"}
	volume := func(id, connection, name string, state wire.VolumeState, why *wire.ErrorPayload) wire.Volume {
		return wire.Volume{ID: id, Connection: connection, Name: name, Place: "S:", State: state, Reason: why}
	}
	copies := func(state wire.TransferState, files, done, bytes, sent, speed int64) wire.Transfer {
		return wire.Transfer{ID: "t_1", State: state, Scanned: true, Files: wire.FileCounts{Total: files, Done: done}, Bytes: wire.ByteCounts{Total: bytes, Done: sent}, Speed: speed,
			Sources: []wire.Location{{Connection: "local", Path: "a"}}, Target: &wire.Location{Connection: "c_nas"}}
	}
	waits := func(code wire.Code) wire.Transfer {
		w := copies(wire.TransferWaiting, 3, 0, 9, 0, 0)
		w.Reason = reason(code)
		return w
	}
	one := func(state wire.ChangeState, why *wire.ErrorPayload) wire.Change {
		return wire.Change{ID: "w_" + string(state), State: state, Reason: why}
	}
	quit := func(says ...string) string {
		return "---\nOpen filebridge\n[ ] Start filebridge when I sign in\nQuit\n  (" + strings.Join(says, ")\n  (") + ")\n  ---\n  Quit filebridge\n  Hide this icon, filebridge goes on\n"
	}
	simple := end + "  Quit filebridge\n  Hide this icon, filebridge goes on\n"
	folder := thing
	for name, c := range map[string]struct {
		state *State
		mark  Mark
		tip   string
		menu  string
	}{
		"a new one": {running(answers{connections: []wire.Connection{here}}), MarkWell, "filebridge: nothing is on its way", "(Nothing is on its way)\n---\nAdd a server\n" + simple},
		"calm": {running(answers{connections: []wire.Connection{here, way, nas, box}, volumes: []wire.Volume{
			volume("v_1", "c_nas", "NAS", wire.VolumeOn, nil), volume("v_2", "c_nas", "Backup", wire.VolumeOff, nil)}}),
			MarkWell, "filebridge: nothing is on its way",
			"(Nothing is on its way)\n---\n" + place("NAS", "S:", "") + "\nMount\n  Backup\n  box\nUnmount\n  NAS\n" + quit("1 "+folder+" goes away. Programs that use it get errors")},
		"copies": {running(answers{connections: []wire.Connection{nas}, transfers: []wire.Transfer{copies(wire.TransferActive, 4, 1, 1000, 420, 5)}}),
			MarkAtWork, "filebridge: 3 files on their way", "3 files on their way, 42 %, 2 minutes left\n---\nMount\n  NAS\n" + quit("What is on its way goes on when filebridge runs again")},
		"all is sent, but not proven": {running(answers{transfers: []wire.Transfer{copies(wire.TransferActive, 1, 0, 1000, 1000, 5)}}),
			MarkAtWork, "filebridge: 1 file on its way", "1 file on its way, 99 %\n---\nAdd a server\n" + quit("What is on its way goes on when filebridge runs again")},
		"a server is away": {running(answers{connections: []wire.Connection{nas}, transfers: []wire.Transfer{waits(wire.CodeRemoteUnreachable)},
			volumes: []wire.Volume{volume("v_1", "c_nas", "NAS", wire.VolumeWaiting, reason(wire.CodeRemoteUnreachable))},
			changes: []wire.Change{one(wire.ChangeQueued, reason(wire.CodeRemoteUnreachable))}}),
			MarkAtWork, "filebridge: 1 transfer waits for a server",
			"1 transfer waits for a server\n1 saved file not sent yet\n---\n" + place("NAS", "S:", "the server does not answer") + "\nUnmount\n  NAS\n" +
				quit("1 "+folder+" goes away. Programs that use it get errors", "1 file stays on this computer until filebridge runs again", "What is on its way goes on when filebridge runs again")},
		"paused": {running(answers{connections: []wire.Connection{nas}, transfers: []wire.Transfer{copies(wire.TransferPaused, 4, 1, 1000, 420, 0)}}),
			MarkPaused, "filebridge: paused", "1 transfer is paused\n---\nMount\n  NAS\n" + simple},
		"one answer for two": {running(answers{connections: []wire.Connection{nas}, transfers: []wire.Transfer{waits(wire.CodeCodeRequired)},
			volumes: []wire.Volume{volume("v_1", "c_nas", "NAS", wire.VolumeWaiting, reason(wire.CodeCodeRequired))}}),
			MarkNeedsYou, "filebridge: 1 thing needs you",
			"“NAS” wants you to sign in\n(Nothing is on its way)\n---\n" + place("NAS", "S:", "needs you") + "\nUnmount\n  NAS\n" + quit("1 "+folder+" goes away. Programs that use it get errors")},
		"not sent": {running(answers{connections: []wire.Connection{nas}, changes: []wire.Change{one(wire.ChangeFailed, nil), one(wire.ChangeInterrupted, nil), one(wire.ChangeSending, nil), one(wire.ChangeKept, nil), one(wire.ChangeDeleted, nil)}}),
			MarkNeedsYou, "filebridge: 1 thing needs you",
			"2 files could not be sent\n1 saved file not sent yet\n---\nMount\n  NAS\n" + quit("3 files stay on this computer")},
		"saves of open files": {running(answers{connections: []wire.Connection{nas}, changes: []wire.Change{
			{ID: "w_1", State: wire.ChangeQueued, Edit: "e_sent"}, {ID: "w_2", State: wire.ChangeQueued, Edit: "e_empty"}, {ID: "w_3", State: wire.ChangeFailed, Edit: "e_refused"}},
			edits: wire.Edits{Edits: []wire.Edit{
				{ID: "e_sent", File: "f", State: wire.EditSending},
				{ID: "e_empty", File: "f", State: wire.EditAsks, Question: wire.QuestionEmpty}, // the save before that is still on its way
				{ID: "e_refused", File: "f", State: wire.EditAsks, Question: wire.QuestionRefused},
				{ID: "e_read", File: "f", State: wire.EditAsks, Question: wire.QuestionReadOnly},
				{ID: "e_full", File: "f", State: wire.EditWaiting, Reason: reason(wire.CodeNoRoom)},
				{ID: "e_new", File: "f", State: wire.EditSaved},
				{ID: "e_missing", File: "f", State: wire.EditAsks, Question: wire.QuestionMissing}, // the server has all of it
				{ID: "e_open", File: "f", State: wire.EditOpen},
				{ID: "e_fetched", State: wire.EditWaiting, Reason: reason(wire.CodeRemoteUnreachable)}}}}),
			MarkNeedsYou, "filebridge: 1 thing needs you",
			"4 files could not be sent\n2 saved files not sent yet\n---\nMount\n  NAS\n" + quit("6 files stay on this computer")},
		"a locked store": {running(answers{engine: wire.Engine{Store: "locked"}, connections: []wire.Connection{here}}), MarkNeedsYou, "filebridge: 1 thing needs you",
			"The passwords of the connections cannot be read\n(Nothing is on its way)\n---\nAdd a server\n" + simple},
		"jobs": {running(answers{connections: []wire.Connection{nas}, jobs: []wire.Job{
			{ID: "j_1", NewJob: wire.NewJob{Name: "Backup"}, Needs: "stopped"},
			{ID: "j_2", Needs: "stopped"}, // a comparison that nobody has saved
			{ID: "j_3", NewJob: wire.NewJob{Name: "Photos"}, LastRun: &wire.Run{State: wire.RunWorking}},
			{ID: "j_4", LastRun: &wire.Run{State: wire.RunReady}}}}),
			MarkNeedsYou, "filebridge: 1 thing needs you", "“Backup” needs you\n“Photos” is running\n---\nMount\n  NAS\n" + quit("What is on its way goes on when filebridge runs again")},
		"a job alone": {running(answers{connections: []wire.Connection{nas}, jobs: []wire.Job{{ID: "j_3", NewJob: wire.NewJob{Name: "Photos"}, LastRun: &wire.Run{State: wire.RunLooking}}}}),
			MarkAtWork, "filebridge: comparing folders", "“Photos” is running\n---\nMount\n  NAS\n" + quit("What is on its way goes on when filebridge runs again")},
		"a job beside a pause": {running(answers{connections: []wire.Connection{nas}, transfers: []wire.Transfer{copies(wire.TransferPaused, 4, 1, 1000, 420, 0)},
			jobs: []wire.Job{{ID: "j_3", NewJob: wire.NewJob{Name: "Photos, 2026"}, LastRun: &wire.Run{State: wire.RunLooking}}}}),
			MarkAtWork, "filebridge: comparing folders", "“Photos, 2026” is running\n1 transfer is paused\n---\nMount\n  NAS\n" + quit("What is on its way goes on when filebridge runs again")},
		"a job whose server is away": {running(answers{connections: []wire.Connection{nas}, jobs: []wire.Job{
			{ID: "j_3", NewJob: wire.NewJob{Name: "Photos"}, LastRun: &wire.Run{State: wire.RunWorking, Reason: reason(wire.CodeRemoteUnreachable)}}}}),
			MarkAtWork, "filebridge: comparing folders", "“Photos” is waiting\n---\nMount\n  NAS\n" + quit("What is on its way goes on when filebridge runs again")},
		"a job that waits for a password": {running(answers{connections: []wire.Connection{nas}, jobs: []wire.Job{
			{ID: "j_3", NewJob: wire.NewJob{Name: "Photos"}, Needs: "waits", LastRun: &wire.Run{State: wire.RunWorking, Reason: reason(wire.CodeRemoteAuthFailed)}}}}),
			MarkNeedsYou, "filebridge: 1 thing needs you", "“Photos” needs you\n(Nothing is on its way)\n---\nMount\n  NAS\n" + simple},
		"a folder that waits for something else": {running(answers{connections: []wire.Connection{nas},
			volumes: []wire.Volume{volume("v_1", "c_nas", "NAS", wire.VolumeWaiting, reason(wire.CodeStoreSaveFailed))}}),
			MarkNeedsYou, "filebridge: 1 thing needs you",
			"“NAS” needs you\n(Nothing is on its way)\n---\n" + place("NAS", "S:", "needs you") + "\nUnmount\n  NAS\n" + quit("1 "+folder+" goes away. Programs that use it get errors")},
		"connections that cannot be read": {running(answers{unread: []string{"connections"}}), MarkNeedsYou, "filebridge: 1 thing needs you",
			"The connections could not be read\n(Nothing is on its way)\n" + simple},
		"a folder of each start": {running(answers{connections: []wire.Connection{nas}, volumes: []wire.Volume{
			{ID: "v_1", Connection: "c_nas", Name: "NAS", State: wire.VolumeOff, AtStart: true, Reason: reason(wire.CodePathNotFound)}}}),
			MarkNeedsYou, "filebridge: 1 thing needs you", "“NAS” could not be mounted\n(Nothing is on its way)\n---\nMount\n  NAS\n" + simple},
		"no fuse": {running(answers{connections: []wire.Connection{nas}, engine: wire.Engine{Volumes: wire.VolumeSupport{Problem: reason(wire.CodeMountUnavailable)}}}),
			MarkWell, "filebridge: nothing is on its way", "(Nothing is on its way)\n" + simple},
		"not running": {&State{Engine: NotRunning, Unsent: 2}, MarkNoEngine, "filebridge: not running",
			"(filebridge is not running)\n(2 files are only on this computer until it runs again)\n---\nStart filebridge\n[ ] Start filebridge when I sign in\nClose this icon\n"},
		"not running, with a file that failed": {&State{Engine: NotRunning, Unsent: 2, IsStuck: true}, MarkNoEngine, "filebridge: not running",
			"(filebridge is not running)\n(2 files are only on this computer)\n---\nStart filebridge\n[ ] Start filebridge when I sign in\nClose this icon\n"},
		"starting": {&State{Engine: Starting}, MarkNoEngine, "filebridge: starting…", "(filebridge is starting…)\n---\n[ ] Start filebridge when I sign in\nClose this icon\n"},
		"ending":   {&State{Engine: Ending}, MarkNoEngine, "filebridge: ending…", "(filebridge is ending…)\n"},
		"another version": {&State{Engine: OtherVersion, AtSignIn: true}, MarkNeedsYou, "filebridge: another version is running",
			"(Another version of filebridge is running. Close this icon and start it again)\n---\n[x] Start filebridge when I sign in\nClose this icon\n"},
		"a note": {func() *State {
			s := running(answers{connections: []wire.Connection{nas}})
			s.Note = "“NAS” is used by vim"
			return s
		}(), MarkNeedsYou, "filebridge: something did not work", "(“NAS” is used by vim)\n(Nothing is on its way)\n---\nMount\n  NAS\n" + simple},
	} {
		v := new(menu).view(c.state)
		if v.Mark != c.mark || v.Tip != c.tip {
			t.Errorf("%s: got the mark %d and the tip %q, want %d and %q", name, v.Mark, v.Tip, c.mark, c.tip)
		}
		if got := lay(v.Lines); got != c.menu {
			t.Errorf("%s: got\n%s\nwant\n%s", name, got, c.menu)
		}
	}
}

// While everything is paused, the icon says that first, what waits is one line, and nothing of it looks as if it was on its way. What needs somebody
// still stands above it.
func TestMenuDuringAPause(t *testing.T) {
	held := reason(wire.CodePaused)
	busy := answers{
		transfers: []wire.Transfer{{ID: "t_1", State: wire.TransferWaiting, Reason: held}, {ID: "t_2", State: wire.TransferWaiting, Reason: held}, {ID: "t_3", State: wire.TransferPaused},
			{ID: "t_4", State: wire.TransferWaiting, Reason: held, Operation: wire.OperationVolume, Volume: &wire.VolumeWork{}}}, // this one is for the saved file
		changes: []wire.Change{{ID: "w_1", State: wire.ChangeQueued, Reason: held}},
		jobs:    []wire.Job{{ID: "j_1", NewJob: wire.NewJob{Name: "Photos"}, LastRun: &wire.Run{State: wire.RunWorking, Reason: held}}},
		pause:   &wire.Pause{Paused: true},
	}
	folder := thing + "s"
	const start = "Open filebridge\n[ ] Start filebridge when I sign in\nQuit\n"
	goesOn := "Pause everything\n  For an hour\n  Until the morning (08:00)\n  Until I go on\n  ---\n  (Programs can still open, rename and delete in your " + folder + ")\n"
	soon := time.Now().Add(time.Hour)
	for name, c := range map[string]struct {
		state answers
		mark  Mark
		tip   string
		menu  string // a part
	}{
		"nothing is paused": {answers{pause: &wire.Pause{}}, MarkWell, "filebridge: nothing is on its way", "---\n" + goesOn + start},
		"an older engine":   {answers{}, MarkWell, "filebridge: nothing is on its way", "---\n" + start},
		"nothing waits": {answers{pause: &wire.Pause{Paused: true, Until: &soon}}, MarkPaused, "filebridge: everything is paused until " + soon.Format("15:04"),
			"Everything is paused until " + soon.Format("15:04") + "\nGo on now\n---\n"},
		"all of it waits": {busy, MarkPaused, "filebridge: everything is paused",
			"Everything is paused\nGo on now\n2 transfers, 1 saved file and 1 comparison wait\n1 transfer is paused\n---\n"},
	} {
		v := new(menu).view(running(c.state))
		if got := lay(v.Lines); v.Mark != c.mark || v.Tip != c.tip || !strings.Contains(got, c.menu) {
			t.Errorf("%s: the mark %d, the tip %q, and\n%s", name, v.Mark, v.Tip, got)
		}
	}
	busy.changes = append(busy.changes, wire.Change{ID: "w_2", State: wire.ChangeFailed})
	busy.room = wire.UnsentRoom{Used: 9, Most: 10, IsLow: true}
	s := running(busy)
	if v := new(menu).view(s); v.Mark != MarkNeedsYou || !strings.HasPrefix(lay(v.Lines), "The room for files that wait is 90 % full\n1 file could not be sent\nEverything is paused\nGo on now\n") {
		t.Errorf("with something that needs somebody: %+v\n%s", v.Mark, lay(v.Lines))
	}
	if !s.hear(wire.EventPause, []byte(`{"paused":false}`)) || !s.hear(wire.EventRoom, []byte(`{"used":1,"most":10,"is_low":false}`)) || s.Pause.Paused || s.Room.IsLow {
		t.Errorf("after two events: %+v, %+v", s.Pause, s.Room)
	}
}

// Whatever a line says, its number means what it does, no two lines have one number, and only those that do something can be clicked.
func TestNumbers(t *testing.T) {
	var m menu
	meant := map[int32]Action{}
	check := func(s *State) View {
		t.Helper()
		v := m.view(s)
		seen := map[int32]bool{}
		var look func(lines []Line)
		look = func(lines []Line) {
			for _, l := range lines {
				if l.ID == 0 || seen[l.ID] {
					t.Errorf("%q has the number %d, as another line", l.Text, l.ID)
				}
				seen[l.ID] = true
				a, does := m.shown[l.ID]
				if does == (l.IsOff || l.IsRule || l.Under != nil) {
					t.Errorf("%q: does something: %v", l.Text, does)
				}
				if before, known := meant[l.ID]; known && before != a {
					t.Errorf("the number %d meant %v and means %v", l.ID, before, a)
				}
				meant[l.ID] = a
				look(l.Under)
			}
		}
		look(v.Lines)
		return v
	}
	var a answers
	for i := range 30 {
		id := fmt.Sprint(i)
		a.connections = append(a.connections, wire.Connection{ID: "c_" + id, Label: "Server " + id, Type: "sftp"}, wire.Connection{ID: "d_" + id, Label: "Other " + id, Type: "sftp"})
		a.volumes = append(a.volumes, wire.Volume{ID: "v_" + id, Connection: "c_" + id, Name: "Folder " + id, State: wire.VolumeWaiting, Reason: reason(wire.CodeRemoteAuthFailed)})
		a.jobs = append(a.jobs, wire.Job{ID: "j_" + id, NewJob: wire.NewJob{Name: "Job"}, Needs: "late"})
	}
	a.transfers = []wire.Transfer{{ID: "t_1", State: wire.TransferFinished, Files: wire.FileCounts{Total: 2, Failed: 1}}, {ID: "t_2", State: wire.TransferPaused}, {ID: "t_3", State: wire.TransferActive}}
	s := running(a)
	v := check(s)
	if n := len(v.Lines); n > maxNeeds+1+3+maxFolders+10 {
		t.Errorf("the menu has %d lines:\n%s", n, lay(v.Lines))
	}
	for id, volume := range s.Volumes {
		volume.State, volume.Reason = wire.VolumeOff, nil
		if id > "v_2" {
			volume.State = wire.VolumeOn
		}
		s.Volumes[id] = volume
	}
	s.transfers["t_3"] = transfer{state: wire.TransferActive, hasContent: true, left: 7}
	s.AtSignIn = true
	check(s)
	s.clear()
	s.Engine, s.Note = NotRunning, "no"
	check(s)
	s.begin(a)
	s.Note = ""
	if again := check(s); lay(again.Lines) != strings.Replace(lay(v.Lines), "[ ]", "[x]", 1) || again.Lines[0].ID != v.Lines[0].ID {
		t.Errorf("the menu or its numbers are others:\n%s", lay(again.Lines))
	}
}

// Everything that waits for a locked vault is one line, which says so and leads to it.
func TestLockedVault(t *testing.T) {
	waits := func(id string, code wire.Code) wire.Transfer {
		return wire.Transfer{ID: id, State: wire.TransferWaiting, Reason: reason(code), Sources: []wire.Location{{Connection: "c_1"}}, Target: &wire.Location{Connection: wire.LocalID}}
	}
	for code, want := range map[wire.Code]string{wire.CodeLocked: "“Letters” is locked", wire.CodeWrongVault: "The vault of “Letters” is not in its place"} {
		s := running(answers{connections: []wire.Connection{{ID: "c_1", Label: "Letters", Type: "cryptomator"}},
			volumes:   []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "Folder", State: wire.VolumeWaiting, Reason: reason(code)}},
			transfers: []wire.Transfer{waits("t_1", code), waits("t_2", code)}})
		if all := s.needs(s.work()); len(all) != 1 || all[0].text != want || all[0].leadsTo != "connections?at=c_1" {
			t.Errorf("%s: %+v", code, all)
		}
	}
}

// Names of others are shown as they are, with everything that is hidden in them, and in one line that is not too long.
func TestForeignNames(t *testing.T) {
	long := strings.Repeat("é", 4000)
	marks := "a" + strings.Repeat("\u0301", 4000)
	for given, want := range map[string]string{
		"a & b _c_":             "a & b _c_",
		"NAS\u202egpj.exe":      `NAS\u202egpj.exe`,
		"two\nlines\x1b[1m\x00": `two\x0alines\x1b[1m\x00`,
		"\xff":                  `\xff`,
		"  NAS  ":               "NAS",
		"שלום":                  "שלום",
		"👨\u200d👩\u200d👧":       "👨\u200d👩\u200d👧",
		"":                      "",
		long:                    strings.Repeat("é", maxName-1) + "…",
	} {
		if got := name(given); got != want {
			t.Errorf("%.40q: got %q, want %q", given, got, want)
		}
	}
	if got := name(marks); utf8.RuneCountInString(got) > maxName {
		t.Errorf("a letter with 4000 marks has become %q", got)
	}
	if got := name(strings.Repeat("a", maxName-2) + "👨\u200d👩\u200d👧 and more"); strings.HasSuffix(got, "\u200d…") {
		t.Errorf("a sign was cut in two: %q", got)
	}
	s := running(answers{connections: []wire.Connection{{ID: "c_1", Label: long + "\n", Type: "ftp"}},
		volumes: []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "\u202e" + long, State: wire.VolumeWaiting, Reason: reason(wire.CodeWrongPassword)}},
		jobs:    []wire.Job{{ID: "j_1", NewJob: wire.NewJob{Name: "\x1b" + long}, Needs: "late", LastRun: &wire.Run{State: wire.RunWorking}}}})
	s.Note = long
	v := new(menu).view(s)
	for line := range strings.Lines(lay(v.Lines)) {
		if n := utf8.RuneCountInString(line); n > maxLine+4 || strings.ContainsAny(line, "\x1b\u202e") {
			t.Errorf("a line with %d characters: %q", n, line)
		}
	}
	if len(v.Tip) > 100 || strings.Contains(v.Tip, "é") {
		t.Errorf("the tip is %q", v.Tip)
	}
}

func TestWrap(t *testing.T) {
	word := strings.Repeat("x", 25)
	for given, want := range map[string]string{
		"": "", "short": "short", "one two three": "one two|three", "one two three four five six seven": "one two|three four|five six…",
		word: "xxxxxxxxxx|xxxxxxxxxx|xxxxx", word + word: "xxxxxxxxxx|xxxxxxxxxx|xxxxxxxxx…", "a " + word: "a xxxxxxxx|xxxxxxxxxx|xxxxxxx",
		"é" + strings.Repeat("\u0301", 40): "é" + strings.Repeat("\u0301", 4) + "|" + strings.Repeat("\u0301", 5) + "|…",
	} {
		if got := strings.Join(wrap(given, 10, 3), "|"); got != want {
			t.Errorf("%q: got %q, want %q", given, got, want)
		}
	}
}

func TestTimeLeft(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Second: "less than a minute left", 55 * time.Second: "1 minute left", 100 * time.Second: "2 minutes left", 89 * time.Minute: "89 minutes left",
		100 * time.Minute: "2 hours left", 35 * time.Hour: "35 hours left", 50 * time.Hour: "2 days left", 30000 * time.Hour: "1,250 days left",
	} {
		if got := timeLeft(d); got != want {
			t.Errorf("%s: got %q, want %q", d, got, want)
		}
	}
}

// Events change the state in the same way as a new look at everything.
func TestEvents(t *testing.T) {
	s := running(answers{jobs: []wire.Job{{ID: "j_1", NewJob: wire.NewJob{Name: "x"}}}})
	tell := func(name string, data any) {
		t.Helper()
		text, err := json.Marshal(data)
		if err != nil || !s.hear(name, text) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	began := time.Now()
	tell(wire.EventTransfer, wire.Transfer{ID: "t_1", State: wire.TransferActive})
	tell(wire.EventChange, wire.Change{ID: "w_1", State: wire.ChangeQueued})
	tell(wire.EventEdit, wire.Edit{ID: "e_1", File: "f", State: wire.EditAsks, Question: wire.QuestionEmpty})
	tell(wire.EventEdit, wire.Edit{ID: "e_2", File: "f", State: wire.EditSaved})
	tell(wire.EventEdit, wire.Edit{ID: "e_2", File: "f", State: wire.EditOpen})
	tell(wire.EventVolume, wire.Volume{ID: "v_1", State: wire.VolumeOn})
	tell(wire.EventRun, wire.Run{ID: "r_2", Job: "j_1", State: wire.RunWorking, StartedAt: began})
	tell(wire.EventRun, wire.Run{ID: "r_1", Job: "j_1", State: wire.RunEnded, StartedAt: began.Add(-time.Hour)}) // an older one, which somebody has given up
	tell("something new", map[string]int{"x": 1})
	if w := s.work(); w.active != 1 || w.unsent != 1 || w.stuck != 1 || w.jobs != 1 || len(s.Volumes) != 1 {
		t.Errorf("got %+v and %d volumes", w, len(s.Volumes))
	}
	tell(wire.EventTransfer, wire.Transfer{ID: "t_1", State: wire.TransferFinished, Files: wire.FileCounts{Total: 1, Done: 1}})
	tell(wire.EventChangeRemoved, wire.RemovedChange{ID: "w_1"})
	tell(wire.EventEditRemoved, wire.RemovedEdit{ID: "e_1"})
	tell(wire.EventVolumeRemoved, wire.RemovedVolume{ID: "v_1"})
	tell(wire.EventJobRemoved, wire.RemovedJob{ID: "j_1"})
	if len(s.transfers)+len(s.changes)+len(s.edits)+len(s.Volumes)+len(s.jobs) != 0 {
		t.Errorf("something is left: %+v", s)
	}
	if s.hear(wire.EventResync, nil) || s.hear(wire.EventTransfer, []byte("[")) {
		t.Error("nothing is asked for again")
	}
	s.clear() // an engine that ends can still say something
	tell(wire.EventTransfer, wire.Transfer{ID: "t_1", State: wire.TransferActive})
}

// Every picture is another one, at each size, and has enough ink to be seen and enough room around it.
func TestPictures(t *testing.T) {
	marks := []Mark{MarkNoEngine, MarkWell, MarkAtWork, MarkPaused, MarkNeedsYou}
	for _, size := range []int{16, 18, 20, 22, 24, 32, 36, 48, 64} {
		var all [][]byte
		for _, m := range marks {
			ink := Draw(m, size)
			sum := 0
			for _, a := range ink {
				sum += int(a)
			}
			if part := float64(sum) / 255 / float64(size*size); part < 0.15 || part > 0.6 {
				t.Errorf("size %d, mark %d: %.0f %% has ink", size, m, part*100)
			}
			for i, other := range all {
				differs := 0
				for j := range ink {
					if d := int(ink[j]) - int(other[j]); d > 100 || d < -100 {
						differs++
					}
				}
				if differs*50 < size*size {
					t.Errorf("size %d: the marks %d and %d differ in only %d points", size, i, m, differs)
				}
			}
			all = append(all, ink)
			if colours := OnAny(m, size); len(colours) != 4*size*size || slices.Max(colours) != 255 {
				t.Errorf("size %d, mark %d: the picture with a tile has %d bytes", size, m, len(colours))
			}
		}
	}
}
