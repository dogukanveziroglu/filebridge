package tray

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file decides what the icon says with a notification, and when, see section 7 of docs/design/tray.md. It knows no system and asks nobody.

const (
	// awayFor is how long a server does not answer before its folder counts as away.
	awayFor = 5 * time.Minute
	// takesLong is how long something took if its end is worth a word.
	takesLong = time.Minute
	// pausedFor is after how long a pause without an end is said, and pausedAgain when it is said once more.
	pausedFor, pausedAgain = 24 * time.Hour, 7 * 24 * time.Hour
	// restsFor is the shortest time between two notifications.
	restsFor = time.Minute
	// growsAgain is the shortest time until a line is said again because its number has grown.
	growsAgain = 10 * time.Minute
	// forgetsAfter is for how long something that is over is still known, so that a server that comes and goes is said once.
	forgetsAfter = time.Hour
	// mostInNotice is how many things one notification names.
	mostInNotice = 3
	// mostSaid is how many things are remembered. The oldest go first.
	mostSaid = 1000
)

// Tests of the whole core have shorter ones.
var (
	// needsFor is how long something has to need somebody before that is said: whoever is just typing a password knows it.
	needsFor = 10 * time.Second
	// collects is how long a notification waits for more.
	collects = 5 * time.Second
)

// Notice is a notification.
type Notice struct {
	Title, Text string // plain
}

// saying is one thing to say.
type saying struct {
	key     string
	count   int64 // how many, if that can grow
	text    string
	leadsTo string // as in need
	isNeed  bool   // or it is only good to know
	isOnce  bool   // it has no state that can end, such as the end of a copy
}

// said is what was said about one thing.
type said struct {
	Count int64     `json:"count"`
	At    time.Time `json:"at"`
	// Gone is when it was over, or zero.
	Gone time.Time `json:"gone,omitzero"`
}

// teller knows what was said and what waits for the next notification. The lock of the core guards it.
type teller struct {
	file  string // where said is kept
	said  map[string]said
	since map[string]time.Time // since when something is there of which nobody has said anything yet
	ends  []saying             // what has come to its end
	first time.Time            // when the first thing for the next notification has come
	last  time.Time            // when the last notification was made
	// isUnsaved says that the file says something else than said.
	isUnsaved bool
}

func newTeller(stateDir string) *teller {
	t := &teller{file: filepath.Join(stateDir, "notices.json"), said: map[string]said{}, since: map[string]time.Time{}}
	// Without this file, something is said twice. That is no reason not to show an icon.
	if data, err := os.ReadFile(t.file); err == nil {
		kept := map[string]said{}
		if json.Unmarshal(data, &kept) == nil {
			t.said = kept
		}
	}
	return t
}

// save writes down what was said. It comes before a notification: one that is never seen is better than one that comes again and again.
func (t *teller) save() error {
	data, err := json.Marshal(t.said)
	if err != nil {
		return err
	}
	next := t.file + ".new"
	err = errors.Join(os.WriteFile(next, data, 0o600), os.Rename(next, t.file))
	t.isUnsaved = err != nil
	return err
}

// notes remembers the end of something, for the next look.
func (t *teller) notes(all []saying) { t.ends = append(t.ends, all...) }

// look returns what is to be said now, or how long to wait until there can be something. Whoever gets something calls says for it, whether or not
// anybody sees it.
func (t *teller) look(s *State, now time.Time) (due []saying, wait time.Duration) {
	wait = time.Hour
	if s.Engine != Running || s.Volumes == nil { // what the engine knows is not over because nobody can ask it
		return nil, wait
	}
	defer func() {
		// The next icon has to know too what is over: a store that is locked each morning is another thing to say each morning. What is said now is
		// written down by whoever says it.
		if t.isUnsaved && len(due) == 0 {
			_ = t.save()
		}
	}()
	isThere := map[string]bool{}
	keeps := func(key string, is said) {
		if t.said[key] != is {
			t.said[key], t.isUnsaved = is, true
		}
	}
	soon := func(d time.Duration) { wait = min(wait, max(d, 100*time.Millisecond)) }
	for _, one := range s.lasting(now) {
		isThere[one.key] = true
		before, isKnown := t.said[one.key]
		isAgain := !before.Gone.IsZero() // it was over, and has come back
		switch {
		case isKnown && !isAgain && one.count <= before.Count:
			before.Count = one.count // so that the next one counts
			keeps(one.key, before)
			continue
		case isKnown && !isAgain && passed(before.At, now) < growsAgain:
			soon(growsAgain - passed(before.At, now))
			continue
		}
		if since := t.since[one.key]; since.IsZero() || since.After(now) {
			t.since[one.key] = now
		}
		left := one.waits() - now.Sub(t.since[one.key])
		if isAgain { // somebody has heard of it a while ago, so it has to be there for longer now
			left = max(left, forgetsAfter-passed(before.Gone, now))
		}
		if left > 0 {
			soon(left)
			continue
		}
		due = append(due, one.saying)
	}
	for key, before := range t.said {
		_, wasThere := t.since[key]
		switch {
		case isThere[key]:
		case !before.Gone.IsZero() && wasThere: // and nobody was told that it had come back
			before.Gone = now
			keeps(key, before)
		case before.Gone.IsZero():
			if id, isFolder := strings.CutPrefix(key, "away "); isFolder && s.Volumes[id].State == wire.VolumeOn {
				t.ends = append(t.ends, saying{key: key, text: s.nameOf(quoted(s.Volumes[id].Name)+" is back", "A "+thing+" is back"), leadsTo: "connections", isOnce: true})
			}
			before.Gone = now
			keeps(key, before)
		case passed(before.Gone, now) >= forgetsAfter:
			delete(t.said, key)
			t.isUnsaved = true
		}
	}
	for key := range t.since {
		if !isThere[key] {
			delete(t.since, key)
		}
	}
	due = append(due, t.ends...)
	switch s.Notices.Show {
	case wire.NoticesOff:
		t.says(due, now) // or all of it would come at once when somebody turns them on
		return nil, wait
	case wire.NoticesNeeds:
		t.says(slices.DeleteFunc(slices.Clone(due), func(one saying) bool { return one.isNeed }), now)
		due = slices.DeleteFunc(due, func(one saying) bool { return !one.isNeed })
	}
	if len(due) == 0 {
		t.first = time.Time{}
		return nil, wait
	}
	if t.first.IsZero() || t.first.After(now) {
		t.first = now
	}
	if left := max(collects-now.Sub(t.first), restsFor-passed(t.last, now)); left > 0 {
		soon(left)
		return nil, wait
	}
	return due, wait
}

// passed is how long something is ago. If that is in the future, somebody has set the clock back, and nobody knows it. Then it is long ago: to say
// something too early is better than to be silent for a year.
func passed(at, now time.Time) time.Duration {
	if at.IsZero() || at.After(now) {
		return 1 << 62
	}
	return now.Sub(at)
}

// says notes that some things were said.
func (t *teller) says(all []saying, now time.Time) {
	for _, one := range all {
		if !one.isOnce {
			t.said[one.key], t.isUnsaved = said{Count: one.count, At: now}, true
		}
		delete(t.since, one.key)
	}
	isOver := func(end saying) bool { return slices.ContainsFunc(all, func(one saying) bool { return one == end }) }
	t.ends = slices.DeleteFunc(t.ends, isOver)
	if len(t.said) > mostSaid {
		oldest := slices.SortedFunc(maps.Keys(t.said), func(a, b string) int { return t.said[a].At.Compare(t.said[b].At) })
		for _, key := range oldest[:len(oldest)-mostSaid] {
			delete(t.said, key)
		}
	}
}

// notice makes one notification of some things. leadsTo is where a click on it goes.
func notice(all []saying) (n Notice, leadsTo string) {
	slices.SortStableFunc(all, func(a, b saying) int { // what needs somebody comes first
		switch {
		case a.isNeed == b.isNeed:
			return 0
		case a.isNeed:
			return -1
		}
		return 1
	})
	needs := int64(len(all))
	if first := slices.IndexFunc(all, func(one saying) bool { return !one.isNeed }); first >= 0 {
		needs = int64(first)
	}
	switch {
	case len(all) == 1:
		n.Title, leadsTo = "filebridge", all[0].leadsTo
	case needs == int64(len(all)):
		n.Title = "filebridge: " + count(needs, "thing needs you", "things need you")
	case needs == 0:
		n.Title = "filebridge: " + count(int64(len(all)), "piece of news", "pieces of news")
	default:
		n.Title = fmt.Sprintf("filebridge: %s, and %s", count(needs, "thing needs you", "things need you"), count(int64(len(all))-needs, "piece of news", "pieces of news"))
	}
	var lines []string
	for i, one := range all {
		if i == mostInNotice && len(all) > mostInNotice+1 {
			lines = append(lines, fmt.Sprintf("and %d more", len(all)-i))
			break
		}
		lines = append(lines, cut(one.text, maxLine))
	}
	n.Text = strings.Join(lines, "\n")
	return n, leadsTo
}

// lasts is a saying about something that goes on.
type lasts struct {
	saying
	isAway bool
}

func (l lasts) waits() time.Duration {
	if l.isAway {
		return awayFor
	}
	return needsFor
}

// nameOf returns the text with names if the user wants them, and otherwise the other one.
func (s *State) nameOf(with, without string) string {
	if s.Notices.Names {
		return with
	}
	return without
}

// lasting is everything that goes on at the moment and is worth a word: what needs somebody, the folders whose server is away, and a long pause.
func (s *State) lasting(now time.Time) (all []lasts) {
	for _, n := range s.needs(s.work()) {
		if strings.HasPrefix(n.key, "unread ") { // the next look can be another one
			continue
		}
		all = append(all, lasts{saying: saying{key: n.key, count: n.count, text: s.nameOf(n.text, cmp.Or(n.plain, n.text)), leadsTo: n.leadsTo, isNeed: true}})
	}
	for _, v := range sorted(s.Volumes) {
		if v.State == wire.VolumeWaiting && v.Reason != nil && v.Reason.Retryable {
			all = append(all, lasts{saying: saying{key: "away " + v.ID, leadsTo: "connections?at=" + v.Connection,
				text: s.nameOf("The server of "+quoted(v.Name)+" does not answer", "The server of a "+thing+" does not answer")}, isAway: true})
		}
	}
	if p := s.Pause; p != nil && p.Paused && p.Until == nil && p.Since != nil {
		if lasted := now.Sub(*p.Since); lasted >= pausedFor {
			again := int64((lasted - pausedFor) / pausedAgain)
			all = append(all, lasts{saying: saying{key: "paused " + p.Since.UTC().Format(time.RFC3339), count: again, isNeed: true, leadsTo: "transfers",
				text: "Everything has been paused for " + count(int64(lasted/(24*time.Hour)), "day", "days") + ", and nothing is copied or sent"}})
		}
	}
	return all
}

// endOf returns what to say about a transfer that has just ended, if that is worth a word. before is how it was.
func (before transfer) endOf(t wire.Transfer) (s saying, is bool) {
	failed := t.Files.Failed
	if t.Originals != nil {
		failed += t.Originals.Failed
	}
	hasRun := before.state == wire.TransferActive || before.state == wire.TransferWaiting
	if !hasRun || t.State != wire.TransferFinished || failed > 0 || t.Volume != nil || t.FinishedAt == nil || t.FinishedAt.Sub(t.CreatedAt) < takesLong {
		return s, false
	}
	does := map[wire.Operation]string{wire.OperationCopy: "Copied", wire.OperationMove: "Moved", wire.OperationDelete: "Put into the trash", wire.OperationRestore: "Put back",
		wire.OperationErase: "Deleted for good"}[t.Operation]
	if does == "" {
		return s, false
	}
	what := count(t.Files.Done, "file", "files")
	if t.Operation != wire.OperationCopy { // a folder counts as one
		what = count(t.Files.Done, "thing", "things")
	}
	text := does + ": " + what
	if t.Files.Done == 0 { // such as an update that has found nothing new
		text = "A transfer is done, and there was nothing to do"
	}
	if n := t.Files.Skipped; n > 0 {
		text += ", and " + grouped(n) + " left out"
	}
	return saying{key: "done " + t.ID, text: text, leadsTo: "transfers?id=" + t.ID, isOnce: true}, true
}

// endOfRun is the same for a run that a person has begun on the screens. What a script has begun says it itself.
func (s *State) endOfRun(j wire.Job, r wire.Run) (one saying, is bool) {
	before := j.LastRun
	if before == nil || before.ID != r.ID || before.State != wire.RunLooking && before.State != wire.RunWorking || r.State != wire.RunEnded || r.Result != wire.ResultDone ||
		r.By != wire.ByPerson || r.EndedAt == nil || r.EndedAt.Sub(r.StartedAt) < takesLong {
		return one, false
	}
	text := "A comparison is done"
	if j.Name != "" {
		text = s.nameOf(quoted(j.Name)+" is done", text)
	}
	return saying{key: "done " + r.ID, text: text, leadsTo: "jobs?id=" + j.ID, isOnce: true}, true
}
