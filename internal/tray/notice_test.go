package tray

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// telling is a teller with a clock of the test, and with everything that it has said.
type telling struct {
	*testing.T
	*teller
	dir   string
	now   time.Time
	state *State
	made  []Notice
	lead  string // of the last one
	at    []time.Time
}

func newTelling(t *testing.T, a answers) *telling {
	dir := t.TempDir()
	return &telling{T: t, teller: newTeller(dir), dir: dir, now: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), state: running(a)}
}

// goes lets time go by, as the core does it: it asks again when it was told to.
func (b *telling) goes(d time.Duration) {
	b.Helper()
	for end := b.now.Add(d); ; {
		b.notes(b.state.ends)
		b.state.ends = nil
		due, wait := b.look(b.state, b.now)
		if len(due) > 0 {
			b.says(due, b.now)
			if err := b.save(); err != nil {
				b.Fatal(err)
			}
			n, leadsTo := notice(due)
			b.last, b.lead = b.now, leadsTo
			b.made, b.at = append(b.made, n), append(b.at, b.now)
		}
		if wait <= 0 {
			b.Fatalf("it wants to be asked again after %s", wait)
		}
		if b.now = b.now.Add(wait); b.now.After(end) {
			b.now = end
			return
		}
	}
}

// wants compares the texts of what was said since the last time.
func (b *telling) wants(what string, texts ...string) {
	b.Helper()
	var got []string
	for _, n := range b.made {
		got = append(got, n.Text)
	}
	if !slices.Equal(got, texts) {
		b.Errorf("%s: it has said %q, want %q", what, got, texts)
	}
	b.made = nil
}

func (b *telling) volume(state wire.VolumeState, code wire.Code) {
	v := wire.Volume{ID: "v_1", Connection: "c_1", Name: "Secret project", State: state}
	if code != "" {
		v.Reason = reason(code)
	}
	b.state.Volumes["v_1"] = v
}

var secret = []wire.Connection{{ID: "c_1", Label: "Secret project", Type: "sftp"}}

// What needs somebody is said once, after a moment, without a name, and also after a new start of the icon never again.
func TestNoticeOnce(t *testing.T) {
	b := newTelling(t, answers{connections: secret})
	// The engine closes its state folder before the icon writes there. On Windows the file inherits its access list.
	if err := home.Close(b.dir); err != nil {
		t.Fatal(err)
	}
	b.goes(time.Hour)
	b.wants("with nothing to say")
	b.volume(wire.VolumeWaiting, wire.CodeRemoteAuthFailed)
	b.goes(5 * time.Second)
	b.volume(wire.VolumeOn, "")
	b.goes(time.Hour)
	b.wants("somebody has typed the password meanwhile")
	b.volume(wire.VolumeWaiting, wire.CodeRemoteAuthFailed)
	b.goes(20 * time.Second)
	b.wants("a server that refuses the sign-in", "A server has refused the sign-in")
	if b.lead != "connections?at=c_1" {
		t.Errorf("a click leads to %q", b.lead)
	}
	b.goes(48 * time.Hour)
	b.teller = newTeller(b.dir)
	b.goes(48 * time.Hour)
	b.wants("the same after two days and after a new start")
	if info, err := os.Lstat(b.file); err != nil || !info.Mode().IsRegular() || !home.IsClosed(b.file) {
		t.Errorf("the file with what was said: %v, %v", info, err)
	}
	b.volume(wire.VolumeOn, "")
	b.goes(2 * time.Hour)
	b.state.Notices.Names = true
	b.volume(wire.VolumeWaiting, wire.CodeRemoteAuthFailed)
	b.goes(20 * time.Second)
	b.wants("once more after two hours, and now with names", "“Secret project” has refused the sign-in")
	if data, err := os.ReadFile(b.file); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(data), secret[0].Label) {
		t.Error("the notification history contains the name of the server")
	}
}

// 500 files fail one after the other, a server comes and goes all the time, and six things come at once. Nobody is flooded.
func TestNoticeStorms(t *testing.T) {
	b := newTelling(t, answers{connections: secret})
	for i := range int64(500) {
		b.state.setTransfer(wire.Transfer{ID: "t_1", State: wire.TransferActive, Files: wire.FileCounts{Total: 1000, Failed: i + 1}})
		b.goes(time.Second)
	}
	if len(b.made) != 1 || !strings.HasSuffix(b.made[0].Text, " files have failed in transfers") {
		t.Errorf("500 files have failed, and it has said %q", b.made)
	}
	b.made = nil
	b.goes(time.Hour)
	b.wants("the rest of them", "500 files have failed in transfers")
	b.state.setTransfer(wire.Transfer{ID: "t_1", State: wire.TransferFinished, Files: wire.FileCounts{Total: 1000, Failed: 2}})
	b.goes(time.Hour)
	b.state.setTransfer(wire.Transfer{ID: "t_1", State: wire.TransferFinished, Files: wire.FileCounts{Total: 1000, Failed: 3}})
	b.goes(time.Hour)
	b.wants("one more, after most were put right", "3 files have failed in transfers")

	b = newTelling(t, answers{connections: secret})
	for range 1000 {
		b.volume(wire.VolumeWaiting, wire.CodeRemoteAuthFailed)
		b.goes(20 * time.Second)
		b.volume(wire.VolumeWaiting, wire.CodeRemoteUnreachable)
		b.goes(20 * time.Second)
	}
	b.wants("a server that comes and goes for eleven hours", "A server has refused the sign-in")

	b = newTelling(t, answers{connections: secret})
	for i := range 6 {
		b.state.setJob(wire.Job{ID: fmt.Sprint("j_", i), NewJob: wire.NewJob{Name: "Secret"}, Needs: "stopped"})
		b.goes(time.Second)
	}
	b.goes(time.Hour)
	if len(b.made) != 1 || b.made[0].Title != "filebridge: 6 things need you" || b.made[0].Text != "A comparison needs you\nA comparison needs you\nA comparison needs you\nand 3 more" || b.lead != "" {
		t.Errorf("six things at once: %+v, and a click leads to %q", b.made, b.lead)
	}
}

// A folder whose server is away is said after five minutes, and when it is back. Shorter gaps are not.
func TestNoticeAboutFolders(t *testing.T) {
	away := "The server of a " + thing + " does not answer"
	b := newTelling(t, answers{connections: secret})
	b.volume(wire.VolumeOn, "")
	gap := func(d time.Duration) {
		b.volume(wire.VolumeWaiting, wire.CodeRemoteTimeout)
		b.goes(d)
		b.volume(wire.VolumeOn, "")
		b.goes(10 * time.Minute)
	}
	gap(4 * time.Minute)
	b.wants("four minutes")
	gap(6 * time.Minute)
	b.wants("six minutes", away, "A "+thing+" is back")
	gap(6 * time.Minute)
	b.wants("once more right behind it")
	gap(3 * time.Hour)
	b.wants("and then for hours", away, "A "+thing+" is back")
	b.goes(2 * time.Hour)
	b.volume(wire.VolumeWaiting, wire.CodeRemoteTimeout)
	b.goes(time.Hour)
	b.teller = newTeller(b.dir)
	b.volume(wire.VolumeOn, "")
	b.goes(time.Hour)
	b.wants("back after a new start of the icon", away, "A "+thing+" is back")
	b.volume(wire.VolumeWaiting, wire.CodeRemoteTimeout)
	b.goes(time.Hour)
	delete(b.state.Volumes, "v_1")
	b.goes(time.Hour)
	b.wants("somebody has unmounted it", away)
}

// Whatever a server or a vault wants, its name is only said if somebody has asked for names.
func TestNoticeHidesEachName(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeRemoteAuthFailed, wire.CodeCodeRequired, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired,
		wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreUninitialised, wire.CodeStoreDamaged, wire.CodeRemoteDenied} {
		if NeedsPerson(code) == (code == wire.CodeRemoteDenied) {
			t.Fatalf("%s is in the wrong list", code)
		}
		b := newTelling(t, answers{connections: secret})
		b.volume(wire.VolumeWaiting, code)
		b.goes(time.Minute)
		if len(b.made) != 1 || b.made[0].Text == "" || strings.Contains(b.made[0].Title+b.made[0].Text, "Secret") {
			t.Errorf("%s: it has said %q", code, b.made)
		}
	}
}

// Each evening somebody has given the password, and each morning a new icon finds the store locked. Nothing else is said in between.
func TestNoticeEachMorning(t *testing.T) {
	b := newTelling(t, answers{connections: secret})
	b.state.Store = "ready"
	for day := range 3 {
		b.teller = newTeller(b.dir)
		b.state.Store = "locked"
		b.goes(time.Minute)
		b.wants(fmt.Sprint("the morning of day ", day), "The passwords of the connections cannot be read")
		b.state.Store = "ready"
		b.goes(8 * time.Hour)
		b.now = b.now.Add(15 * time.Hour) // the computer is off
	}
}

// The end of a copy is worth a word if it has taken longer than a minute and nothing has failed. What programs do is not.
func TestNoticeAtTheEnd(t *testing.T) {
	began := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	ends := func(id string, took time.Duration, change func(*wire.Transfer)) []wire.Transfer {
		running := wire.Transfer{ID: id, Operation: wire.OperationCopy, State: wire.TransferActive, CreatedAt: began, Files: wire.FileCounts{Total: 3}}
		ended := running
		ended.State, ended.FinishedAt, ended.Files.Done = wire.TransferFinished, new(began.Add(took)), 3
		if change != nil {
			change(&ended)
		}
		return []wire.Transfer{running, ended}
	}
	for name, c := range map[string]struct {
		steps []wire.Transfer
		level wire.NoticeLevel
		want  []string
	}{
		"two minutes":          {ends("t_1", 2*time.Minute, nil), wire.NoticesAll, []string{"Copied: 3 files"}},
		"half a minute":        {ends("t_1", 30*time.Second, nil), wire.NoticesAll, nil},
		"something left out":   {ends("t_1", time.Hour, func(t *wire.Transfer) { t.Files.Done, t.Files.Skipped = 1, 2 }), wire.NoticesAll, []string{"Copied: 1 file, and 2 left out"}},
		"nothing new":          {ends("t_1", time.Hour, func(t *wire.Transfer) { t.Files = wire.FileCounts{} }), wire.NoticesAll, []string{"A transfer is done, and there was nothing to do"}},
		"a deletion":           {ends("t_1", time.Hour, func(t *wire.Transfer) { t.Operation = wire.OperationErase }), wire.NoticesAll, []string{"Deleted for good: 3 things"}},
		"cancelled":            {ends("t_1", time.Hour, func(t *wire.Transfer) { t.State = wire.TransferCancelled }), wire.NoticesAll, nil},
		"with a fault":         {ends("t_1", time.Hour, func(t *wire.Transfer) { t.Files.Failed = 1 }), wire.NoticesAll, []string{"1 file has failed in a transfer"}},
		"programs":             {ends("t_1", time.Hour, func(t *wire.Transfer) { t.Operation, t.Volume = wire.OperationVolume, &wire.VolumeWork{} }), wire.NoticesAll, nil},
		"only what needs me":   {ends("t_1", time.Hour, nil), wire.NoticesNeeds, nil},
		"nobody has seen it":   {ends("t_1", time.Hour, nil)[1:], wire.NoticesAll, nil},
		"nothing at all":       {ends("t_1", time.Hour, func(t *wire.Transfer) { t.Files.Failed = 1 }), wire.NoticesOff, nil},
		"heard of it twice":    {append(ends("t_1", time.Hour, nil), ends("t_1", time.Hour, nil)[1]), wire.NoticesAll, []string{"Copied: 3 files"}},
		"two at the same time": {append(ends("t_1", time.Hour, nil), ends("t_2", time.Hour, nil)...), wire.NoticesAll, []string{"Copied: 3 files\nCopied: 3 files"}},
	} {
		b := newTelling(t, answers{})
		b.state.Notices.Show = c.level
		for _, step := range c.steps {
			b.state.notesEnd(b.state.transfers[step.ID].endOf(step))
			b.state.setTransfer(step)
		}
		b.goes(time.Hour)
		b.wants(name, c.want...)
		b.state.Notices.Show = wire.NoticesAll
		b.goes(time.Hour)
		b.wants(name + ", after somebody has turned all of it on") // what was there before is no news
	}

	b := newTelling(t, answers{jobs: []wire.Job{{ID: "j_1", NewJob: wire.NewJob{Name: "Photos"}, LastRun: &wire.Run{ID: "r_1", State: wire.RunWorking}}, {ID: "j_2", LastRun: &wire.Run{ID: "r_2", State: wire.RunWorking}}}})
	for _, text := range []string{
		`{"id":"r_1","job":"j_1","by":"person","state":"ended","result":"done","started_at":"2026-12-31T11:00:00Z","ended_at":"2026-12-31T11:30:00Z"}`,
		`{"id":"r_2","job":"j_2","by":"script","state":"ended","result":"done","started_at":"2026-12-31T11:00:00Z","ended_at":"2026-12-31T11:30:00Z"}`,
	} {
		b.state.hear(wire.EventRun, []byte(text))
	}
	b.goes(time.Hour)
	b.wants("two runs", "A comparison is done")
}

// A pause that somebody has forgotten is said after a day, and then once in a week.
func TestNoticeAboutALongPause(t *testing.T) {
	b := newTelling(t, answers{})
	b.state.Pause = &wire.Pause{Paused: true, Since: new(b.now)}
	b.goes(23 * time.Hour)
	b.wants("a day is not over")
	b.goes(2 * time.Hour)
	b.wants("a day", "Everything has been paused for 1 day, and nothing is copied or sent")
	b.goes(6 * 24 * time.Hour)
	b.wants("the same week")
	b.goes(2 * 24 * time.Hour)
	b.wants("a week later", "Everything has been paused for 8 days, and nothing is copied or sent")
	b.state.Pause = &wire.Pause{Paused: true, Since: new(b.now), Until: new(b.now.Add(100 * time.Hour))}
	b.goes(50 * time.Hour)
	b.wants("a pause with an end")
}

// Somebody sets the clock back by a year, or ahead. What comes after that is said all the same, and nothing that was said comes again at once.
func TestNoticeWithAnotherClock(t *testing.T) {
	for _, by := range []time.Duration{-365 * 24 * time.Hour, 365 * 24 * time.Hour} {
		b := newTelling(t, answers{connections: secret})
		b.volume(wire.VolumeWaiting, wire.CodeRemoteAuthFailed)
		b.goes(time.Minute)
		b.wants("before", "A server has refused the sign-in")
		b.now = b.now.Add(by)
		b.goes(time.Hour)
		b.wants("the same with another clock")
		b.state.setChange(wire.Change{ID: "w_1", State: wire.ChangeFailed})
		b.goes(2 * time.Minute)
		b.wants("something new with another clock", "1 file could not be sent")
	}
}

// At random: things come and go for a day, and the icon is started anew. There is never more than one notification in a minute, and one thing is never
// said twice within an hour, unless there is more of it. And no name is in any of them.
func TestNoticesAtRandom(t *testing.T) {
	for seed := range uint64(40) {
		random := rand.New(rand.NewPCG(seed, 5))
		b := newTelling(t, answers{connections: secret})
		lastOf := map[string]time.Time{}
		codes := []wire.Code{wire.CodeRemoteAuthFailed, wire.CodeRemoteUnreachable, wire.CodeTrustRequired, ""}
		for range 400 {
			switch random.IntN(5) {
			case 0, 1:
				code := codes[random.IntN(len(codes))]
				state := wire.VolumeWaiting
				if code == "" {
					state = wire.VolumeOn
				}
				b.volume(state, code)
			case 2:
				b.state.setJob(wire.Job{ID: "j_1", NewJob: wire.NewJob{Name: "Secret project"}, Needs: []string{"", "stopped"}[random.IntN(2)]})
			case 3:
				b.state.Room.IsLow = random.IntN(2) == 0
			default:
				if random.IntN(5) == 0 {
					b.teller = newTeller(b.dir)
					b.last = b.now // or the test below would count the pause of the new one
				}
			}
			before := len(b.made)
			b.goes(time.Duration(random.IntN(400)) * time.Second)
			for i := before; i < len(b.made); i++ {
				if i > 0 && b.at[i].Sub(b.at[i-1]) < restsFor {
					t.Fatalf("seed %d: two notifications within %s", seed, b.at[i].Sub(b.at[i-1]))
				}
				for line := range strings.SplitSeq(b.made[i].Text, "\n") {
					if strings.Contains(line, "Secret") {
						t.Fatalf("seed %d: a name is in %q", seed, line)
					}
					if last, isKnown := lastOf[line]; isKnown && b.at[i].Sub(last) < forgetsAfter {
						t.Fatalf("seed %d: %q is said again after %s", seed, line, b.at[i].Sub(last))
					}
					lastOf[line] = b.at[i]
				}
			}
		}
		if len(b.made) == 0 {
			t.Errorf("seed %d: nothing was said in a day", seed)
		}
	}
}
