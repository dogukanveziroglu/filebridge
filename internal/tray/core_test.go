package tray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeEngine answers like an engine, and tells what the test says.
type fakeEngine struct {
	*httptest.Server
	dirs home.Dirs

	mu     sync.Mutex
	lists  map[string]any
	fails  map[string]int // the status of a route
	asked  map[string]int
	events chan string
}

const (
	proofKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	token    = "fbk_test"
)

func newEngine(t *testing.T, dirs home.Dirs, before ...func(*fakeEngine)) *fakeEngine {
	t.Helper()
	e := &fakeEngine{dirs: dirs, lists: map[string]any{}, fails: map[string]int{}, asked: map[string]int{}, events: make(chan string)}
	e.Server = httptest.NewServer(e)
	t.Cleanup(func() { e.CloseClientConnections(); e.Close() })
	for _, do := range before {
		do(e)
	}
	e.write(t, wire.APIVersion)
	return e
}

func (e *fakeEngine) write(t *testing.T, version int) {
	t.Helper()
	if err := e.dirs.WriteRuntime(wire.RuntimeFile{API: version, URL: e.URL, Client: "owner", Token: token, ProofKey: proofKey, PID: os.Getpid(), Config: e.dirs.Config}); err != nil {
		t.Fatal(err)
	}
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/v1/")
	e.mu.Lock()
	e.asked[name]++
	answer, status, code := e.lists[name], e.fails[name], wire.CodeInternal
	e.mu.Unlock()
	switch {
	case name == "hello":
		answer = wire.Hello{Proof: api.Proof(decoded(proofKey), r.URL.Query().Get("nonce"), r.Host)}
	case r.Header.Get("Authorization") != "Bearer "+token:
		status = http.StatusUnauthorized
	case name == "events":
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "id: 1\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case text, isOpen := <-e.events:
				if !isOpen {
					return
				}
				fmt.Fprint(w, text)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	}
	if answer == nil && slices.Contains([]string{"pause", "changes/room", "notices", "front"}, name) { // as an engine from before
		status = http.StatusBadRequest
	}
	if status != 0 {
		if status == http.StatusBadRequest {
			code = wire.CodeBadRequest
		}
		w.WriteHeader(status)
		answer = wire.ErrorBody{Error: wire.ErrorPayload{Code: code, Message: "no"}}
	}
	if answer == nil {
		answer = []int{}
		switch name {
		case "engine":
			answer = wire.Engine{Store: "ready"}
		case "edits":
			answer = wire.Edits{}
		}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func decoded(hex string) (b []byte) {
	fmt.Sscanf(hex, "%x", &b)
	return b
}

func (e *fakeEngine) set(name string, list any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lists[name] = list
}

func (e *fakeEngine) tell(name string, data any) {
	text, _ := json.Marshal(data)
	e.events <- fmt.Sprintf("id: 2\nevent: %s\ndata: %s\n\n", name, text)
}

// seen is an icon that nobody sees. It remembers what it was told last, and how often.
type seen struct {
	mu      sync.Mutex
	view    View
	times   int
	notices []Notice
}

func (s *seen) Show(v View) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.view, s.times = v, s.times+1
}

func (s *seen) Tell(n Notice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notices = append(s.notices, n)
}

func (*seen) Run(<-chan struct{}) error { return nil }

func (s *seen) now() (View, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view, s.times
}

type coreBench struct {
	*testing.T
	*Core
	icon  *seen
	did   chan Action
	ended chan struct{}
	fail  error
	hold  chan struct{} // if it is not nil, an action waits for it
}

func hurry(t *testing.T) {
	old := []time.Duration{lookSlowly, lookQuickly, quickFor, startsFor, staysFor, drawEvery, readsFor, oneClick, askAgain}
	lookSlowly, lookQuickly, quickFor, startsFor, staysFor, drawEvery, readsFor, oneClick, askAgain =
		20*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond, 300*time.Millisecond, 150*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond, 50*time.Millisecond, 0
	if names.HasDrives { // a disk of Windows can need longer than that for the file of the next engine, and the icon goes then, as it should
		staysFor = time.Second
	}
	t.Cleanup(func() {
		lookSlowly, lookQuickly, quickFor, startsFor, staysFor, drawEvery, readsFor, oneClick, askAgain = old[0], old[1], old[2], old[3], old[4], old[5], old[6], old[7], old[8]
	})
}

func newCoreBench(t *testing.T) (*coreBench, home.Dirs) {
	hurry(t)
	dirs, err := home.Resolve(t.TempDir())
	if err == nil {
		err = dirs.Create()
	}
	if err != nil {
		t.Fatal(err)
	}
	b := &coreBench{T: t, icon: &seen{}, did: make(chan Action, 9), ended: make(chan struct{})}
	b.Core = &Core{Dirs: dirs, Icon: b.icon, Act: func(_ context.Context, a Action) error {
		b.did <- a
		if b.hold != nil {
			<-b.hold
		}
		return b.fail
	}}
	return b, dirs
}

func (b *coreBench) begin() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { b.Core.Run(ctx); close(b.ended) }()
	b.Cleanup(func() { cancel(); <-b.ended })
}

func (b *coreBench) shows(what string) View {
	b.Helper()
	for begin := time.Now(); ; time.Sleep(time.Millisecond) {
		v, _ := b.icon.now()
		if strings.Contains(v.Tip+"\n"+lay(v.Lines), what) {
			return v
		}
		if time.Since(begin) > 10*time.Second {
			b.Fatalf("%q is not there: %s\n%s", what, v.Tip, lay(v.Lines))
		}
	}
}

func (b *coreBench) lineOf(text string) int32 {
	b.Helper()
	v := b.shows(text)
	var found int32
	var look func([]Line)
	look = func(lines []Line) {
		for _, l := range lines {
			if l.Text == text {
				found = l.ID
			}
			look(l.Under)
		}
	}
	look(v.Lines)
	return found
}

func TestCoreFollowsAnEngine(t *testing.T) {
	b, dirs := newCoreBench(t)
	b.begin()
	b.shows("filebridge: not running")
	e := newEngine(t, dirs, func(e *fakeEngine) {
		e.fails["jobs"] = http.StatusBadRequest // an engine that is older than the icon
	})
	b.shows("Add a server")
	e.set("connections", []wire.Connection{{ID: "c_1", Label: "NAS", Type: "sftp"}}) // which no event tells
	b.Opens()
	b.shows("Mount\n  NAS")
	e.tell(wire.EventTransfer, wire.Transfer{ID: "t_1", State: wire.TransferActive})
	b.shows("filebridge: 1 transfer running")

	// A connection that no event has told of.
	e.set("connections", []wire.Connection{{ID: "c_1", Label: "NAS", Type: "sftp"}, {ID: "c_2", Label: "New", Type: "sftp"}})
	e.tell(wire.EventVolume, wire.Volume{ID: "v_1", Connection: "c_2", Name: "x", State: wire.VolumeWaiting, Reason: reason(wire.CodeRemoteAuthFailed)})
	b.shows("“New” has refused the sign-in")

	// What was missed is asked for again.
	e.set("transfers", []wire.Transfer{{ID: "t_2", State: wire.TransferPaused}})
	e.set("volumes", []wire.Volume{})
	e.events <- "event: " + wire.EventResync + "\ndata:\n\n"
	b.shows("filebridge: paused")

	// A crash leaves the file of the engine. The icon stays, and goes on with the next one.
	e.tell(wire.EventChange, wire.Change{ID: "w_1", State: wire.ChangeFailed})
	b.shows("1 file could not be sent")
	e.CloseClientConnections()
	e.Close()
	b.shows("(filebridge is not running)\n(1 file is only on this computer)\n") // and not "until it runs again", because it has failed
	time.Sleep(3 * staysFor)
	next := newEngine(t, dirs)
	b.shows("filebridge: nothing is on its way")

	// This one ends in good order, and another one comes a moment later, as after a new start by systemd.
	if err := dirs.RemoveRuntime(); err != nil {
		t.Fatal(err)
	}
	next.CloseClientConnections()
	next.Close()
	time.Sleep(staysFor / 3)
	last := newEngine(t, dirs)
	b.shows("filebridge: nothing is on its way")
	if err := dirs.RemoveRuntime(); err != nil {
		t.Fatal(err)
	}
	last.CloseClientConnections()
	last.Close()
	select {
	case <-b.ended:
	case <-time.After(10 * time.Second):
		t.Error("the icon stays without an engine that has ended for good")
	}
}

// Whoever opens the menu again and again waits for a new server no longer than others.
func TestImpatientPerson(t *testing.T) {
	b, dirs := newCoreBench(t)
	askAgain = 50 * time.Millisecond
	e := newEngine(t, dirs)
	b.begin()
	b.shows("Add a server")
	e.set("connections", []wire.Connection{{ID: "c_1", Label: "NAS", Type: "sftp"}})
	for begin := time.Now(); ; time.Sleep(askAgain / 10) {
		b.Opens()
		if v, _ := b.icon.now(); strings.Contains(lay(v.Lines), "Mount\n  NAS") {
			return
		}
		if time.Since(begin) > 5*time.Second {
			t.Fatal("the new server does not come")
		}
	}
}

// An engine whose database does not answer is no engine without unsent files.
func TestListsThatCannotBeRead(t *testing.T) {
	b, dirs := newCoreBench(t)
	askAgain = 200 * time.Millisecond
	e := newEngine(t, dirs, func(e *fakeEngine) {
		e.fails["changes"], e.fails["transfers"] = http.StatusInternalServerError, http.StatusInternalServerError
	})
	b.begin()
	b.shows("Nobody can say now whether files are not sent yet\nThe transfers could not be read\n")
	if v, _ := b.icon.now(); v.Mark != MarkNeedsYou {
		t.Errorf("the icon has the mark %d", v.Mark)
	}
	asked := func() int {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.asked["changes"]
	}
	// Another program says without an end that the menu opens.
	begin, before := time.Now(), asked()
	for time.Since(begin) < 2*askAgain {
		b.Opens()
		time.Sleep(time.Millisecond)
	}
	if n := asked() - before; n > 4 {
		t.Errorf("a list that cannot be read was asked for %d times within %s", n, 2*askAgain)
	}
	time.Sleep(askAgain)
	e.set("changes", []wire.Change{{ID: "w_1", State: wire.ChangeQueued}})
	e.mu.Lock()
	clear(e.fails)
	e.mu.Unlock()
	b.Opens()
	b.shows("filebridge: 1 saved file not sent yet")
}

// The engine has recovered just after a failed read. A single opening of
// the menu during the pause must suffice, even if no event follows.
func TestMenuReopensBeforeListsAreDue(t *testing.T) {
	b, dirs := newCoreBench(t)
	askAgain = 200 * time.Millisecond
	e := newEngine(t, dirs, func(e *fakeEngine) {
		e.fails["changes"] = http.StatusInternalServerError
	})
	b.begin()
	b.shows("Nobody can say now whether files are not sent yet")
	b.mu.Lock()
	last := b.asked
	b.mu.Unlock()
	e.mu.Lock()
	e.lists["changes"] = []wire.Change{{ID: "w_1", State: wire.ChangeQueued}}
	delete(e.fails, "changes")
	e.mu.Unlock()
	b.Opens()
	b.shows("filebridge: 1 saved file not sent yet")
	if took := time.Since(last); took < askAgain {
		t.Errorf("retried after %v, want at least %v", took, askAgain)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if got := e.asked["changes"]; got != 2 {
		t.Errorf("asked for changes %d times, want the first read and one retry", got)
	}
}

func TestEngineOfAnotherVersion(t *testing.T) {
	b, dirs := newCoreBench(t)
	newEngine(t, dirs).write(t, wire.APIVersion+1)
	b.IsExpected = true
	b.begin()
	b.shows("filebridge: another version is running")
	b.Click(b.lineOf("Close this icon"))
	<-b.ended
}

// The first minute after a sign-in is no reason to say that something is wrong.
func TestEngineThatIsExpected(t *testing.T) {
	b, _ := newCoreBench(t)
	b.IsExpected = true
	b.begin()
	if v := b.shows("filebridge: starting…"); strings.Contains(lay(v.Lines), "Start filebridge\n") {
		t.Errorf("the menu is\n%s", lay(v.Lines))
	}
	b.shows("filebridge: not running")
	b.hold = make(chan struct{})
	b.Click(b.lineOf("Start filebridge"))
	b.shows("filebridge: starting…")
	b.fail = errors.New("filebridge did not start: \x1b[1m no room")
	close(b.hold)
	b.shows("(filebridge did not start: \\x1b[1m no room)\n(filebridge is not running)")
}

// AppKit can ask for the menu many times while an accessibility client inspects it, before it ever opens.
func TestMenuUpdatesBeforeItOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		icon := &seen{}
		c := &Core{Icon: icon, wake: make(chan struct{}, 1)}
		c.state.Engine = Running
		const note = "“NAS” stays, because it is used by vim"
		c.says(note)
		c.draw()
		check := func(want bool) {
			t.Helper()
			v, _ := icon.now()
			if strings.Contains(lay(v.Lines), note) != want || (v.Mark == MarkNeedsYou) != want {
				t.Fatalf("want the note and its mark: %v, got %s\n%s", want, v.Tip, lay(v.Lines))
			}
		}
		for range 3 {
			c.Refresh()
			select {
			case <-c.wake: // still ask for any new servers
			default:
				t.Fatal("the menu was not refreshed")
			}
			time.Sleep(2 * readsFor)
			check(true)
		}
		c.Opens()
		check(true)
		time.Sleep(2 * readsFor)
		c.Opens()
		check(false)
	})
}

func TestClicks(t *testing.T) {
	b, dirs := newCoreBench(t)
	e := newEngine(t, dirs)
	e.set("connections", []wire.Connection{{ID: "c_1", Label: "NAS", Type: "sftp"}})
	e.set("volumes", []wire.Volume{{ID: "v_1", Connection: "c_1", Name: "NAS", State: wire.VolumeOn}})
	var looks, atOnce, mostAtOnce atomic.Int64
	b.AtSignIn = func(context.Context) bool {
		mostAtOnce.Store(max(mostAtOnce.Load(), atOnce.Add(1)))
		defer atOnce.Add(-1)
		time.Sleep(time.Millisecond)
		return looks.Add(1) > 1
	}
	b.Click(1) // before it runs
	b.Opens()
	b.begin()
	mount := b.lineOf("NAS") // the one under Unmount, which is the last
	b.hold = make(chan struct{})
	b.Click(mount)
	b.Click(mount) // the second half of a double click
	if a := <-b.did; a != (Action{DoUnmount, "v_1"}) {
		t.Errorf("a click did %v", a)
	}
	b.fail = errors.New("“NAS” stays, because it is used by vim")
	close(b.hold)
	b.shows("(“NAS” stays, because it is used by vim)")
	b.hold, b.fail = nil, nil
	time.Sleep(2 * oneClick)
	if len(b.did) != 0 {
		t.Errorf("a double click did it twice: %v", <-b.did)
	}
	b.Opens()
	b.Opens() // some desktops say it for each menu
	time.Sleep(2 * readsFor)
	b.shows("(“NAS” stays")
	b.Opens()
	b.shows("(Nothing is on its way)\n---\n")

	// The menu is still open while the folder goes. What its line says cannot be done any more, so nothing happens, and no other line has its number.
	e.tell(wire.EventVolume, wire.Volume{ID: "v_1", Connection: "c_1", Name: "NAS", State: wire.VolumeOff})
	b.shows("Mount\n  NAS")
	b.Click(mount)
	b.Click(0)
	b.Click(-1)
	b.Click(99999)
	time.Sleep(20 * time.Millisecond)
	if len(b.did) != 0 {
		t.Errorf("a click on a line that is gone did %v", <-b.did)
	}
	b.Press()
	if a := <-b.did; a != (Action{DoScreen, ""}) {
		t.Errorf("a click on the icon did %v", a)
	}

	// Another program says without an end that the menu opens. That starts nothing twice.
	for range 5000 {
		b.Opens()
	}
	b.shows("Quit")
	if now, most := looks.Load(), int64(2); mostAtOnce.Load() > 1 || now < most {
		t.Errorf("it looked %d times whether filebridge starts at the sign-in, and %d times at once", now, mostAtOnce.Load())
	}

	b.Click(b.lineOf("Quit filebridge"))
	if a := <-b.did; a.Do != DoQuit {
		t.Errorf("Quit did %v", a)
	}
	<-b.ended
}

// If the engine cannot be ended, it goes on, and so does the icon.
func TestQuitThatFails(t *testing.T) {
	b, dirs := newCoreBench(t)
	newEngine(t, dirs)
	b.fail = errors.New("filebridge has not ended: it is busy")
	b.begin()
	b.Click(b.lineOf("Quit filebridge"))
	v := b.shows("(filebridge has not ended: it is busy)")
	if !strings.Contains(lay(v.Lines), "Open filebridge") {
		t.Errorf("the menu is\n%s", lay(v.Lines))
	}
}

// An engine that has ended its stream and nothing else has not lost what needs somebody.
func TestQuitThatFailsLate(t *testing.T) {
	b, dirs := newCoreBench(t)
	e := newEngine(t, dirs)
	e.set("changes", []wire.Change{{ID: "w_1", State: wire.ChangeFailed}})
	b.fail, b.hold = errors.New("filebridge has not ended: it is busy"), make(chan struct{})
	b.begin()
	b.Click(b.lineOf("Quit filebridge"))
	b.shows("filebridge: ending…")
	e.CloseClientConnections()
	time.Sleep(20 * lookQuickly)
	if v, _ := b.icon.now(); v.Tip != "filebridge: ending…" {
		t.Errorf("it says %q before it is known how that ends", v.Tip)
	}
	close(b.hold)
	b.shows("(filebridge has not ended: it is busy)\n1 file could not be sent\n")
}

// Not everything that needs somebody comes with an event: a job is late because time has passed.
func TestJobThatIsLate(t *testing.T) {
	b, dirs := newCoreBench(t)
	old := askAllEvery
	askAllEvery = 50 * time.Millisecond
	t.Cleanup(func() { askAllEvery = old }) // after the end of the core
	e := newEngine(t, dirs)
	b.begin()
	b.shows("filebridge: nothing is on its way")
	e.set("jobs", []wire.Job{{ID: "j_1", NewJob: wire.NewJob{Name: "Backup"}, Needs: "late"}})
	b.shows("“Backup” needs you")
}

// A script can start an engine and end it before the icon has looked for it once. An icon without an engine would stay for good.
func TestEngineThatIsGoneAlready(t *testing.T) {
	b, _ := newCoreBench(t)
	b.HadEngine, b.IsExpected = true, true
	b.begin()
	select {
	case <-b.ended:
	case <-time.After(10 * time.Second):
		v, _ := b.icon.now()
		t.Errorf("the icon stays: %s", v.Tip)
	}
}

// Nothing is told to the desktop that it has shown already, and many events within a moment are one.
func TestFewNews(t *testing.T) {
	b, dirs := newCoreBench(t)
	drawEvery = 100 * time.Millisecond
	e := newEngine(t, dirs)
	b.begin()
	b.shows("Nothing is on its way")
	_, before := b.icon.now()
	for range 200 {
		e.tell(wire.EventContact, wire.Contact{Connection: "c_1"})
		e.tell(wire.EventTransfer, wire.Transfer{ID: "t_1", State: wire.TransferFinished})
	}
	time.Sleep(2 * drawEvery)
	if _, now := b.icon.now(); now != before {
		t.Errorf("it was drawn %d times for nothing", now-before)
	}
	for n := range 200 {
		e.tell(wire.EventTransfer, wire.Transfer{ID: fmt.Sprint(n), State: wire.TransferActive})
	}
	b.shows("200 transfers running")
	if _, now := b.icon.now(); now-before > 10 {
		t.Errorf("200 transfers were drawn %d times", now-before)
	}
}

// The core says what it finds to the icon, writes it down before, and a click opens the screen that it is about. While somebody looks at a page of ours,
// it says nothing, and not later either.
func TestCoreTells(t *testing.T) {
	old := []time.Duration{needsFor, collects}
	needsFor, collects = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { needsFor, collects = old[0], old[1] })
	for _, isInFront := range []bool{false, true} {
		t.Run(fmt.Sprint("a page is in front: ", isInFront), func(t *testing.T) {
			b, dirs := newCoreBench(t)
			e := newEngine(t, dirs, func(e *fakeEngine) {
				e.lists["front"] = wire.Front{Front: isInFront}
				e.lists["notices"] = wire.Notices{Show: wire.NoticesAll, Names: true}
				e.lists["connections"] = []wire.Connection{{ID: "c_1", Label: "NAS", Type: "sftp"}}
			})
			b.begin()
			b.shows("nothing is on its way")
			b.Told() // of a notification that nobody has made: it opens the screens
			if a := <-b.did; a != (Action{DoScreen, ""}) {
				t.Errorf("a click on nothing did %+v", a)
			}
			e.tell(wire.EventVolume, wire.Volume{ID: "v_1", Connection: "c_1", Name: "NAS", State: wire.VolumeWaiting, Reason: reason(wire.CodeRemoteAuthFailed)})
			file := filepath.Join(dirs.State, "notices.json")
			for begin := time.Now(); ; time.Sleep(time.Millisecond) {
				if data, _ := os.ReadFile(file); strings.Contains(string(data), "remote_auth_failed c_1") {
					break
				} else if time.Since(begin) > 10*time.Second {
					t.Fatalf("it is not written down: %s", data)
				}
			}
			if isInFront {
				time.Sleep(100 * time.Millisecond)
				if all := b.icon.told(); len(all) != 0 {
					t.Errorf("somebody looks at the page, and the icon says %+v", all)
				}
				return
			}
			for begin := time.Now(); len(b.icon.told()) == 0; time.Sleep(time.Millisecond) {
				if time.Since(begin) > 10*time.Second {
					t.Fatal("nothing is said")
				}
			}
			if all := b.icon.told(); all[0] != (Notice{"filebridge", "“NAS” has refused the sign-in"}) {
				t.Errorf("it has said %+v", all)
			}
			time.Sleep(2 * oneClick)
			b.Told()
			b.Told()
			if a := <-b.did; a != (Action{DoScreen, "connections?at=c_1"}) || len(b.did) != 0 {
				t.Errorf("a click did %+v, and %d more", a, len(b.did))
			}
			time.Sleep(2 * oneClick) // both clicks are over before the next test
		})
	}
}

func (s *seen) told() []Notice {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.notices)
}
