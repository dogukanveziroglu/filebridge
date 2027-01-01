package tray

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	maxNeeds   = 4  // lines about what needs somebody
	maxFolders = 12 // folders in the menu itself
	maxUnder   = 20 // lines of a menu below it
	maxNote    = 80 // characters in each line of a note
	noteLines  = 5
)

// menu makes the view of a state. Its numbers outlive each view.
type menu struct {
	numbers map[Action]int32
	// shown are the actions of the view that can be seen now, by number.
	shown map[int32]Action
}

// number returns the one of an action. Another action never gets it.
func (m *menu) number(a Action) int32 {
	if m.numbers == nil {
		m.numbers = map[Action]int32{}
	}
	id, isThere := m.numbers[a]
	if !isThere {
		id = int32(len(m.numbers) + 1)
		m.numbers[a] = id
	}
	return id
}

func (m *menu) line(do Do, about, text string) Line {
	id := m.number(Action{do, about})
	m.shown[id] = Action{do, about}
	return Line{ID: id, Text: cut(text, maxLine)}
}

// says is a line that nobody can click, and rule one that separates others. Their place in the menu is what they are about.
func (m *menu) says(place, text string) Line {
	return Line{ID: m.number(Action{nothing, place}), Text: cut(text, maxLine), IsOff: true}
}

// note is why a click did not work. The end of such a text often says what helps, so it has some lines.
func (m *menu) note(s *State) (lines []Line) {
	for n, text := range wrap(s.Note, maxNote, noteLines) {
		lines = append(lines, m.says(fmt.Sprint("note ", n), text))
	}
	return lines
}

func (m *menu) rule(place string) Line {
	return Line{ID: m.number(Action{nothing, "rule " + place}), IsRule: true}
}

func (m *menu) under(place, text string, lines []Line) Line {
	return Line{ID: m.number(Action{nothing, "under " + place}), Text: text, Under: lines}
}

// view is everything that can be seen of a state.
func (m *menu) view(s *State) View {
	m.shown = map[int32]Action{}
	if s.Engine != Running {
		return m.without(s)
	}
	w, isPaused := s.work(), s.Pause != nil && s.Pause.Paused
	needs := s.needs(w)
	v := View{Mark: MarkWell}
	v.Lines = append(v.Lines, m.note(s)...)
	for i, n := range needs {
		if i == maxNeeds && len(needs) > maxNeeds+1 {
			v.Lines = append(v.Lines, m.line(DoScreen, "#needs", fmt.Sprintf("%d more things need you", len(needs)-i)))
			break
		}
		v.Lines = append(v.Lines, m.line(DoScreen, n.leadsTo+"#"+n.key, n.text))
	}
	works, isAtWork := m.works(w)
	if isPaused {
		if v.Lines = append(v.Lines, m.paused(s.Pause, w)...); len(works) == 1 && works[0].IsOff { // "Nothing is on its way" would be another story
			works = nil
		}
	}
	v.Lines = append(v.Lines, works...)
	switch {
	case len(needs) > 0 || s.Note != "":
		v.Mark = MarkNeedsYou
	case isPaused: // also if something is just coming to its end
		v.Mark = MarkPaused
	case isAtWork:
		v.Mark = MarkAtWork
	case w.paused+w.pausedJobs > 0:
		v.Mark = MarkPaused
	}
	v.Tip = tip(v.Mark, int64(len(needs)), w, works)
	if isPaused && v.Mark == MarkPaused {
		v.Tip = "filebridge: everything is paused" + untilWhen(s.Pause)
	}
	if folders := m.folders(s); len(folders) > 0 {
		v.Lines = append(append(v.Lines, m.rule("folders")), folders...)
	}
	v.Lines = append(v.Lines, m.rule("filebridge"))
	if s.Pause != nil && !isPaused {
		v.Lines = append(v.Lines, m.under("pause", "Pause everything", []Line{
			m.line(DoPause, "1h", "For an hour"), m.line(DoPause, morning, "Until the morning ("+morning+")"), m.line(DoPause, "", "Until I go on"),
			m.rule("pause"), m.says("pause reads", "Programs can still open, rename and delete in your "+thing+"s"),
		}))
	}
	v.Lines = append(v.Lines, m.line(DoScreen, "", "Open filebridge"), m.atSignIn(s), m.quit(s, w))
	return v
}

// morning is when a pause until the morning ends, by the clock of this computer.
const morning = "08:00"

// paused are the lines about the pause for everything. The first one leads to what the screens say about it.
func (m *menu) paused(p *wire.Pause, w work) []Line {
	lines := []Line{m.line(DoScreen, "transfers#everything", "Everything is paused"+untilWhen(p)), m.line(DoResume, "", "Go on now")}
	var parts []string
	for _, one := range []struct {
		n         int64
		one, many string
	}{{w.heldTransfers, "transfer", "transfers"}, {w.heldFiles, "saved file", "saved files"}, {w.heldJobs, "comparison", "comparisons"}} {
		if one.n > 0 {
			parts = append(parts, count(one.n, one.one, one.many))
		}
	}
	if len(parts) == 0 {
		return lines
	}
	verb := " wait"
	if len(parts) == 1 && w.heldTransfers+w.heldFiles+w.heldJobs == 1 {
		verb = " waits"
	}
	last := len(parts) - 1
	text := strings.Join(parts[:last], ", ")
	if last > 0 {
		text += " and "
	}
	return append(lines, m.line(DoScreen, "transfers#held", text+parts[last]+verb))
}

// untilWhen says when a pause ends by itself, with a space in front, or nothing.
func untilWhen(p *wire.Pause) string {
	if p.Until == nil {
		return ""
	}
	end := p.Until.Local()
	if time.Until(end) > 18*time.Hour { // the hour alone would be another day
		return " until " + end.Format("2 Jan, 15:04")
	}
	return " until " + end.Format("15:04")
}

// tip says the same as the picture, without a name.
func tip(mark Mark, needs int64, w work, works []Line) string {
	switch mark {
	case MarkNeedsYou:
		if needs == 0 {
			return "filebridge: something did not work"
		}
		return "filebridge: " + count(needs, "thing needs you", "things need you")
	case MarkPaused:
		return "filebridge: paused"
	case MarkAtWork:
		if w.active+w.waiting+w.unsent == 0 { // the first line can have the name of a job
			return "filebridge: comparing folders"
		}
		text, _, _ := strings.Cut(works[0].Text, ", ")
		return "filebridge: " + strings.ToLower(text[:1]) + text[1:]
	}
	return "filebridge: nothing is on its way"
}

// without is the view as long as no engine answers.
func (m *menu) without(s *State) View {
	v := View{Mark: MarkNoEngine}
	text := map[Engine]string{
		NotRunning:   "filebridge is not running",
		Starting:     "filebridge is starting…",
		Ending:       "filebridge is ending…",
		NotAnswering: "filebridge does not answer",
		OtherVersion: "Another version of filebridge is running. Close this icon and start it again",
	}[s.Engine]
	v.Tip = "filebridge: " + strings.TrimPrefix(strings.TrimPrefix(text, "filebridge "), "is ")
	if s.Engine == OtherVersion {
		v.Mark, v.Tip = MarkNeedsYou, "filebridge: another version is running"
	}
	if s.Note != "" {
		v.Mark = MarkNeedsYou
		v.Lines = append(v.Lines, m.note(s)...)
	}
	v.Lines = append(v.Lines, m.says("state", text))
	if s.Unsent > 0 && s.Engine != OtherVersion {
		text := count(s.Unsent, "file is only on this computer", "files are only on this computer")
		if !s.IsStuck {
			text += " until it runs again"
		}
		v.Lines = append(v.Lines, m.says("unsent", text))
	}
	if s.Engine == Ending {
		return v
	}
	v.Lines = append(v.Lines, m.rule("filebridge"))
	if s.Engine == NotRunning {
		v.Lines = append(v.Lines, m.line(DoStart, "", "Start filebridge"))
	}
	v.Lines = append(v.Lines, m.atSignIn(s), m.line(DoLeave, "", "Close this icon"))
	return v
}

func (m *menu) atSignIn(s *State) Line {
	do := DoSignInOn
	if s.AtSignIn {
		do = DoSignInOff
	}
	l := m.line(do, "", "Start filebridge when I sign in")
	l.HasCheck, l.IsChecked = true, s.AtSignIn
	return l
}

func (m *menu) quit(s *State, w work) Line {
	var lines []Line
	on := 0
	for _, v := range s.Volumes {
		if v.State != wire.VolumeOff {
			on++
		}
	}
	if on > 0 {
		lines = append(lines, m.says("quit folders", count(int64(on), thing+" goes away. Programs that use it get errors", thing+"s go away. Programs that use them get errors")))
	}
	if n := w.unsent + w.stuck + w.heldFiles; n > 0 {
		text := count(n, "file stays on this computer", "files stay on this computer")
		if w.stuck == 0 { // the others wait for somebody then too
			text += " until filebridge runs again"
		}
		lines = append(lines, m.says("quit unsent", text))
	}
	if w.heldTransfers+w.heldFiles+w.heldJobs > 0 {
		lines = append(lines, m.says("quit paused", "Everything stays paused when filebridge runs again"))
	}
	if w.active+w.waiting+w.jobs > 0 {
		lines = append(lines, m.says("quit transfers", "What is on its way goes on when filebridge runs again"))
	}
	if len(lines) > 0 {
		lines = append(lines, m.rule("quit"))
	}
	return m.under("quit", "Quit", append(lines, m.line(DoQuit, "", "Quit filebridge"), m.line(DoHide, "", "Hide this icon, filebridge goes on")))
}

// thing is what a server is on this computer.
var thing = map[bool]string{true: "drive", false: "folder"}[names.HasDrives]

// works are the lines about what is on its way.
func (m *menu) works(w work) (lines []Line, isAtWork bool) {
	if w.contents > 0 {
		text := count(max(1, w.left), "file on its way", "files on their way")
		if w.isKnown && w.bytes > 0 {
			text += fmt.Sprintf(", %d %%", min(99, w.done*100/w.bytes))
			if d := w.remaining(); d > 0 {
				text += ", " + timeLeft(d)
			}
		}
		lines = append(lines, m.line(DoScreen, "transfers", text))
	} else if w.active > 0 {
		lines = append(lines, m.line(DoScreen, "transfers", count(w.active, "transfer running", "transfers running")))
	}
	if w.waiting > 0 {
		lines = append(lines, m.line(DoScreen, "transfers#waiting", count(w.waiting, "transfer waits for a server", "transfers wait for a server")))
	}
	if w.unsent > 0 {
		lines = append(lines, m.line(DoScreen, "unsent", count(w.unsent, "saved file not sent yet", "saved files not sent yet")))
	}
	if w.jobs == 1 && w.jobName != "" {
		does := " is running"
		if w.jobWaits {
			does = " is waiting"
		}
		lines = append(lines, m.line(DoScreen, "jobs", quoted(w.jobName)+does))
	} else if w.jobs > 0 {
		lines = append(lines, m.line(DoScreen, "jobs", count(w.jobs, "comparison at work", "comparisons at work")))
	}
	isAtWork = len(lines) > 0
	if w.paused > 0 {
		lines = append(lines, m.line(DoScreen, "transfers#paused", count(w.paused, "transfer is paused", "transfers are paused")))
	}
	if w.pausedJobs > 0 {
		lines = append(lines, m.line(DoScreen, "jobs#paused", count(w.pausedJobs, "comparison is paused", "comparisons are paused")))
	}
	if len(lines) == 0 {
		lines = append(lines, m.says("nothing", "Nothing is on its way"))
	}
	return lines, isAtWork
}

// folders are the lines about servers as folders of this computer.
func (m *menu) folders(s *State) (lines []Line) {
	var on, off []Line
	var rest int
	has := map[string]bool{}
	for _, v := range sorted(s.Volumes) {
		has[v.Connection] = true
		if v.State == wire.VolumeOff {
			off = append(off, m.line(DoMount, v.ID, name(v.Name)))
			continue
		}
		if len(lines) < maxFolders {
			lines = append(lines, m.folder(v))
		} else {
			rest++
		}
		if v.State != wire.VolumeStopping {
			on = append(on, m.line(DoUnmount, v.ID, name(v.Name)))
		}
	}
	if rest > 0 {
		lines = append(lines, m.line(DoScreen, "connections#folders", fmt.Sprintf("%d more in filebridge", rest)))
	}
	hasServer := false
	for _, c := range s.Connections {
		if c.BuiltIn || c.Type == "local" || c.Type == "ssh" { // as canBeFolder on the screens
			continue
		}
		hasServer = true
		if !has[c.ID] {
			off = append(off, m.line(DoShow, c.ID, name(c.Label)))
		}
	}
	if !hasServer && len(s.Volumes) == 0 && !slices.Contains(s.unread, "connections") {
		return append(lines, m.line(DoScreen, "connections#add", "Add a server"))
	}
	if len(off) > 0 && s.CanMount {
		slices.SortStableFunc(off, func(a, b Line) int { return byName(a.Text, b.Text) })
		lines = append(lines, m.under("mount", "Mount", m.atMost("mount", off)))
	}
	if len(on) > 0 {
		lines = append(lines, m.under("unmount", "Unmount", m.atMost("unmount", on)))
	}
	return lines
}

func (m *menu) atMost(place string, lines []Line) []Line {
	if len(lines) <= maxUnder {
		return lines
	}
	return append(lines[:maxUnder:maxUnder], m.line(DoScreen, "connections#"+place, fmt.Sprintf("%d more in filebridge", len(lines)-maxUnder)))
}

// folder is the line of a volume that is on. A click opens it, or leads to what it needs.
func (m *menu) folder(v wire.Volume) Line {
	var more []string
	if names.HasDrives {
		more = append(more, v.Place)
	}
	do, about := DoOpen, v.ID
	switch {
	case v.State == wire.VolumeStarting:
		more = append(more, "mounting…")
	case v.State == wire.VolumeStopping:
		more = append(more, "unmounting…")
	case v.State == wire.VolumeWaiting && v.Reason != nil && !v.Reason.Retryable:
		more = append(more, "needs you")
		do, about = DoScreen, connectionAt(v)+"#folder "+v.ID
	case v.State == wire.VolumeWaiting && v.Reason != nil:
		more = append(more, "the server does not answer")
	}
	text := name(v.Name)
	if len(more) > 0 {
		text += " (" + strings.Join(more, ", ") + ")"
	}
	return m.line(do, about, text)
}

// connectionAt is the address of the connection that a volume waits for, on the screens.
func connectionAt(v wire.Volume) string {
	id := v.Connection
	if v.Reason != nil && v.Reason.Details != nil && v.Reason.Details.Connection != "" {
		id = v.Reason.Details.Connection
	}
	return "connections?at=" + id
}

// need is something that waits until somebody does something. leadsTo is a place on the screens. key is what it is about, whatever the numbers in its
// text are.
type need struct {
	key, text, leadsTo string
	// plain is the text without the name in it, or "" if it has none.
	plain string
	// count is how many things it is about, if there can be more of them.
	count int64
}

// needs are all of them, the most important first. They follow the rules of the screens.
func (s *State) needs(w work) (all []need) {
	if n, isNamed := aboutStore(wire.Code("store_" + s.Store)); isNamed {
		all = append(all, n)
	}
	for _, one := range []struct{ list, text, leadsTo string }{
		{"changes", "Nobody can say now whether files are not sent yet", "unsent"}, {"edits", "Nobody can say now whether open files are not sent yet", "unsent"},
		{"transfers", "The transfers could not be read", "transfers"},
		{"jobs", "The jobs could not be read", "jobs"}, {"volumes", "The " + thing + "s could not be read", "connections"},
		{"connections", "The connections could not be read", "connections"},
	} {
		if slices.Contains(s.unread, one.list) { // or the icon would say that all is well
			all = append(all, need{key: "unread " + one.list, text: one.text, leadsTo: one.leadsTo})
		}
	}
	if s.Room.IsLow {
		all = append(all, need{key: "room", text: fmt.Sprintf("The room for files that wait is %d %% full", min(99, s.Room.Used*100/max(1, s.Room.Most))), leadsTo: "unsent"})
	}
	if w.stuck > 0 {
		all = append(all, need{key: "unsent", text: count(w.stuck, "file could not be sent", "files could not be sent"), leadsTo: "unsent", count: w.stuck})
	}
	// Several transfers and folders can wait for the same answer.
	asked := map[need]bool{}
	ask := func(reason *wire.ErrorPayload, connection string) (isNamed bool) {
		if reason.Details != nil && reason.Details.Connection != "" {
			connection = reason.Details.Connection
		}
		n, isNamed := s.about(reason, connection)
		if isNamed && !asked[n] {
			asked[n] = true
			all = append(all, n)
		}
		return isNamed
	}
	for _, v := range sorted(s.Volumes) {
		switch {
		case v.Reason == nil:
		case v.State == wire.VolumeWaiting && !v.Reason.Retryable:
			if !ask(v.Reason, v.Connection) { // its own line in the menu says so too
				all = append(all, need{key: "folder " + v.ID, text: quoted(v.Name) + " needs you", leadsTo: connectionAt(v), plain: "A " + thing + " needs you"})
			}
		case v.State == wire.VolumeOff && v.AtStart:
			all = append(all, need{key: "mount " + v.ID, text: quoted(v.Name) + " could not be mounted", leadsTo: "connections?at=" + v.Connection, plain: "A " + thing + " could not be mounted"})
		}
	}
	var unnamed int64
	var ids []string
	for id := range s.transfers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if t := s.transfers[id]; t.needsPerson {
			if !ask(t.reason, t.connection) {
				unnamed++
			}
		}
	}
	if unnamed > 0 {
		all = append(all, need{key: "waits", text: count(unnamed, "transfer needs you", "transfers need you"), leadsTo: "transfers", count: unnamed})
	}
	if w.failed > 0 {
		all = append(all, need{key: "failed", text: count(w.failed, "file has failed in a transfer", "files have failed in transfers"), leadsTo: "transfers", count: w.failed})
	}
	for _, j := range sortedJobs(s.jobs) {
		if j.Needs == "waits" || j.Name != "" && j.Needs != "" { // as needing on the screens
			plain := "A comparison needs you"
			text := plain
			if j.Name != "" {
				text = quoted(j.Name) + " needs you"
			}
			all = append(all, need{key: "job " + j.ID, text: text, leadsTo: "jobs?id=" + j.ID, plain: plain})
		}
	}
	return all
}

// about says in our own words what a server or a store wants. isNamed is false if nobody knows which connection it is.
func (s *State) about(reason *wire.ErrorPayload, connection string) (n need, isNamed bool) {
	if n, isNamed := aboutStore(reason.Code); isNamed {
		return n, true
	}
	i := slices.IndexFunc(s.Connections, func(c wire.Connection) bool { return c.ID == connection })
	if i < 0 || !NeedsPerson(reason.Code) {
		return need{}, false
	}
	who := quoted(s.Connections[i].Label)
	text := map[wire.Code]string{
		wire.CodeRemoteAuthFailed: who + " has refused the sign-in",
		wire.CodeCodeRequired:     who + " wants you to sign in",
		wire.CodeWrongPassword:    "The password of " + who + " is not the right one",
		wire.CodeLocked:           who + " is locked",
		wire.CodeWrongVault:       "The vault of " + who + " is not in its place",
		wire.CodeTrustRequired:    who + " shows a key that you have not accepted yet",
	}[reason.Code]
	plain := map[wire.Code]string{
		wire.CodeRemoteAuthFailed: "A server has refused the sign-in",
		wire.CodeCodeRequired:     "A server wants you to sign in",
		wire.CodeWrongPassword:    "The password of an encrypted folder is not the right one",
		wire.CodeLocked:           "A vault is locked",
		wire.CodeWrongVault:       "A vault is not in its place",
		wire.CodeTrustRequired:    "A server shows a key that you have not accepted yet",
	}[reason.Code]
	return need{key: string(reason.Code) + " " + connection, text: text, leadsTo: "connections?at=" + connection,
		plain: cmp.Or(plain, "A server needs you")}, true // without any text here, the other one would be said, and it has the name
}

func aboutStore(code wire.Code) (n need, isNamed bool) {
	switch code {
	case wire.CodeStoreUninitialised:
		return need{key: "store", text: "filebridge has no place for passwords yet", leadsTo: "connections"}, true
	case wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged:
		return need{key: "store", text: "The passwords of the connections cannot be read", leadsTo: "connections"}, true
	}
	return need{}, false
}

func byName(a, b string) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a), strings.ToLower(b)), cmp.Compare(a, b))
}

func sorted(volumes map[string]wire.Volume) []wire.Volume {
	all := make([]wire.Volume, 0, len(volumes))
	for _, v := range volumes {
		all = append(all, v)
	}
	slices.SortFunc(all, func(a, b wire.Volume) int { return cmp.Or(byName(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return all
}

func sortedJobs(jobs map[string]wire.Job) []wire.Job {
	all := make([]wire.Job, 0, len(jobs))
	for _, j := range jobs {
		all = append(all, j)
	}
	slices.SortFunc(all, func(a, b wire.Job) int { return cmp.Or(byName(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return all
}
