package volume

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// serviceFiles is a server about which these tests ask nothing.
type serviceFiles struct{}

var errNoServer = wire.Errorf(wire.CodeRemoteUnreachable, "there is no server in this test")

func (serviceFiles) List(context.Context, wire.Location) (wire.Listing, error) {
	return wire.Listing{}, errNoServer
}
func (serviceFiles) Look(context.Context, wire.Location) (wire.Entry, error) {
	return wire.Entry{}, errNoServer
}
func (serviceFiles) Open(context.Context, wire.Location, wire.Entry, int64) (Stream, wire.Entry, error) {
	return nil, wire.Entry{}, errNoServer
}
func (serviceFiles) Whole(context.Context, wire.Location, int64) ([]byte, wire.Entry, error) {
	return nil, wire.Entry{}, errNoServer
}
func (serviceFiles) Space(context.Context, wire.Location) (wire.Space, error) {
	return wire.Space{}, errNoServer
}
func (serviceFiles) Room(at wire.Location) Room {
	return Room{Connection: at.Connection, Streams: 1, Lists: 1}
}

// serviceGates are open, until a test shuts one.
type serviceGates struct {
	mu      sync.Mutex
	shut    map[string]*wire.ErrorPayload // by connection
	kept    map[string]int
	watches []func()
}

func (g *serviceGates) Ask(ctx context.Context, _ wire.Location, call func(context.Context) error) error {
	return call(ctx)
}
func (g *serviceGates) Heard(wire.Location, error) {}
func (g *serviceGates) Keep(at wire.Location) func() {
	g.tell() // the queue can call at any moment
	g.mu.Lock()
	defer g.mu.Unlock()
	g.kept[at.Connection]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.kept[at.Connection]--
	}
}
func (g *serviceGates) Shut(at wire.Location) *wire.ErrorPayload {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.shut[at.Connection]
}
func (g *serviceGates) Watch(changed func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.watches = append(g.watches, changed)
}

func (g *serviceGates) tell() {
	g.mu.Lock()
	watches := slices.Clone(g.watches)
	g.mu.Unlock()
	for _, changed := range watches {
		changed()
	}
}

func (g *serviceGates) set(connection string, reason *wire.ErrorPayload) {
	g.mu.Lock()
	g.shut[connection] = reason
	g.mu.Unlock()
	g.tell()
}

func (g *serviceGates) keeps(connection string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.kept[connection]
}

// serviceFront has its table of mounts in memory.
type serviceFront struct {
	mu      sync.Mutex
	last    uint32
	table   map[uint32][]string // the places, by number
	mounts  []*serviceMount
	users   []wire.Program
	aborted []uint32

	problem error
	fail    error                                   // of the next mounts
	after   error                                   // after the system has mounted it and cannot undo that
	before  func(Mount)                             // while it is being mounted
	early   func(View)                              // a program that uses the folder before Mount has returned
	cleanUp func(place string, number uint32) error // nil: nothing was there
	unmount func() error                            // before one goes
}

type serviceMount struct {
	Mount
	front       *serviceFront
	view        View
	number      uint32
	gone, ended chan struct{}
	isForced    bool
}

func newServiceFront() *serviceFront { return &serviceFront{table: map[uint32][]string{}, last: 40} }

// change is for what a test does while the front can still be at work: an unmount has ended for the service as soon as the table says so.
func (f *serviceFront) change(how func(*serviceFront)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	how(f)
}

func (f *serviceFront) Problem() error { return f.problem }
func (f *serviceFront) Mount(v View, m Mount) (Mounted, error) {
	if f.before != nil {
		f.before(m)
	}
	if f.early != nil {
		f.early(v)
	}
	if f.fail != nil {
		return nil, f.fail
	}
	if m.IsOurs && mode(m.Place) != Closed {
		return nil, fmt.Errorf("the place has the mode %o", mode(m.Place))
	}
	if m.IsOurs {
		_ = os.Chmod(m.Place, 0o700)
		defer os.Chmod(m.Place, Closed)
	}
	found, err := os.ReadDir(m.Place)
	if err != nil || len(found) > 0 {
		return nil, fmt.Errorf("the place is not empty: %v, %v", found, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, places := range f.table {
		if slices.Contains(places, m.Place) {
			return nil, errors.New("two mounts at one place")
		}
	}
	f.last++
	f.table[f.last] = []string{m.Place}
	one := &serviceMount{Mount: m, front: f, view: v, number: f.last, gone: make(chan struct{}), ended: make(chan struct{})}
	f.mounts = append(f.mounts, one)
	return one, f.after
}
func (f *serviceFront) CleanUp(place string, number uint32) error {
	if f.cleanUp == nil {
		return nil
	}
	return f.cleanUp(place, number)
}
func (f *serviceFront) Abort(numbers []uint32) { f.aborted = append(f.aborted, numbers...) }

// at returns what is mounted at the moment, by name.
func (f *serviceFront) mounted() map[string]*serviceMount {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := map[string]*serviceMount{}
	for _, m := range f.mounts {
		if f.table[m.number] != nil {
			now[m.Name] = m
		}
	}
	return now
}

func (m *serviceMount) Places() []string {
	m.front.mu.Lock()
	defer m.front.mu.Unlock()
	return slices.Clone(m.front.table[m.number])
}

func (m *serviceMount) Unmount(force bool) error {
	m.front.mu.Lock()
	before := m.front.unmount
	m.front.mu.Unlock()
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	m.front.mu.Lock()
	defer m.front.mu.Unlock()
	if len(m.front.users) > 0 && !force {
		return &wire.Error{Code: wire.CodeInUse, Message: "programs use this folder", Details: &wire.Details{Programs: m.front.users}}
	}
	m.isForced = force
	if m.front.table[m.number] != nil {
		delete(m.front.table, m.number)
		close(m.gone)
		if len(m.front.users) == 0 {
			close(m.ended)
		}
	}
	return nil
}
func (m *serviceMount) Gone() <-chan struct{}  { return m.gone }
func (m *serviceMount) Number() uint32         { return m.number }
func (m *serviceMount) Ended() <-chan struct{} { return m.ended }

// computer is a home folder with an engine that can crash.
type serviceComputer struct {
	home, state string // without links
	db          *state.DB
	front       *serviceFront
	gates       *serviceGates
	cfg         Config
	s           *Service
}

func newServiceComputer(t *testing.T) *serviceComputer {
	t.Helper()
	if os.PathSeparator != '/' {
		t.Skip("volumes are drives here, see newDriveComputer")
	}
	return newComputer(t)
}

func newComputer(t *testing.T) *serviceComputer {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &serviceComputer{home: filepath.Join(base, "ada"), state: filepath.Join(base, "engine")}
	if err := errors.Join(os.Mkdir(c.home, 0o700), os.Mkdir(c.state, 0o700)); err != nil {
		t.Fatal(err)
	}
	c.start(t)
	t.Cleanup(func() { c.crash(t) })
	return c
}

// start begins an engine, as after a crash.
func (c *serviceComputer) start(t *testing.T) {
	t.Helper()
	db, err := teststate.Open(c.state)
	if err != nil {
		t.Fatal(err)
	}
	c.db, c.front, c.gates = db, newServiceFront(), &serviceGates{shut: map[string]*wire.ErrorPayload{}, kept: map[string]int{}}
	c.cfg = Config{
		DB: db, Files: serviceFiles{}, Gates: c.gates, Front: c.front, Logger: slog.New(slog.DiscardHandler),
		Folder: filepath.Join(c.home, "filebridge"), Mounts: filepath.Join(c.state, "mounts.json"),
		Shown:      func(name string) string { return name },
		placeLimit: time.Minute, firstAnswer: time.Minute, // a slow computer gives the same answers
		closedFor: time.Nanosecond,
		Label:     func(connection string) (string, error) { return strings.TrimPrefix(connection, "c_"), nil },
	}
}

func (c *serviceComputer) open(t *testing.T) {
	t.Helper()
	var err error
	if c.s, err = Open(t.Context(), c.cfg); err != nil {
		t.Fatal(err)
	}
}

// crash ends the engine without a word to anybody.
func (c *serviceComputer) crash(t *testing.T) {
	if c.db != nil {
		if err := c.db.Close(); err != nil {
			t.Error(err)
		}
	}
	c.db = nil
}

func (c *serviceComputer) create(t *testing.T, n wire.NewVolume) wire.Volume {
	t.Helper()
	if n.Connection == "" {
		n.Connection = "c_NAS"
	}
	n.ReadOnly = true
	v, err := c.s.Create(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (c *serviceComputer) mount(t *testing.T, id string) wire.Volume {
	t.Helper()
	v, err := c.s.Mount(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (c *serviceComputer) get(t *testing.T, id string) wire.Volume {
	t.Helper()
	v, err := c.s.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// until waits for a state that comes by itself.
func (c *serviceComputer) until(t *testing.T, id string, want wire.VolumeState) wire.Volume {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		v := c.get(t, id)
		if v.State == want {
			return v
		}
		if time.Now().After(end) {
			t.Fatalf("still %s with %+v, want %s", v.State, v.Reason, want)
		}
	}
}

func (c *serviceComputer) isMounted(t *testing.T, id string) bool {
	t.Helper()
	rows, err := readRows(t.Context(), c.db, "WHERE mounted = 1")
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(rows, func(r row) bool { return r.id == id })
}

// none is the mode of what is not there.
const none = os.ModeIrregular

// mode is that of a folder or a file.
func mode(place string) os.FileMode {
	info, err := os.Lstat(place)
	if err != nil {
		return none
	}
	return info.Mode().Perm()
}

func TestServiceLifeOfAVolume(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	news, removed := make(chan wire.Volume, 100), make(chan string, 1)
	c.s.Subscribe(func(v wire.Volume) { news <- v }, func(id string) { removed <- id })

	v := c.create(t, wire.NewVolume{AtStart: true})
	place := filepath.Join(c.home, "filebridge", "NAS")
	if v.State != wire.VolumeOff || v.Name != "NAS" || v.Place != place || !v.ReadOnly || !v.AtStart || !strings.HasPrefix(v.ID, "v_") || len(v.ID) != 14 {
		t.Errorf("the new volume is %+v", v)
	}
	// Whoever writes there while nothing is mounted has to get an error.
	if mode(place) != Closed || mode(filepath.Dir(place)) != 0o700 {
		t.Errorf("the folder has the mode %o, and the one above it %o", mode(place), mode(filepath.Dir(place)))
	}
	if v, err := c.s.Unmount(t.Context(), v.ID, false); err != nil || v.State != wire.VolumeOff {
		t.Errorf("an unmount of a volume that is off: %+v, %v", v, err)
	}

	c.front.before = func(m Mount) {
		if !c.isMounted(t, v.ID) {
			t.Error("a crash in the mount would leave something of which nobody knows")
		}
		if now := c.get(t, v.ID); now.State != wire.VolumeStarting {
			t.Errorf("while it is being mounted it is %s", now.State)
		}
		if _, _, ok := c.behind(place + "/x"); !ok {
			t.Error("the engine would ask the mount that is just coming")
		}
		if m.Volume != v.ID || m.Name != "NAS" || m.Place != place || !m.IsOurs {
			t.Errorf("mounted as %+v", m)
		}
	}
	v = c.mount(t, v.ID)
	if v.State != wire.VolumeOn || v.Reason != nil || c.gates.keeps("c_NAS") != 1 || len(readRecord(c.cfg.Mounts).Mounts) != 1 {
		t.Errorf("mounted: %+v, kept %d, written down %+v", v, c.gates.keeps("c_NAS"), readRecord(c.cfg.Mounts))
	}
	c.mount(t, v.ID)
	if len(c.front.mounts) != 1 {
		t.Errorf("mounted %d times", len(c.front.mounts))
	}

	// The gate of its server decides whether it waits.
	reason := &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "wrong password"}
	c.gates.set("c_NAS", reason)
	if now := c.get(t, v.ID); now.State != wire.VolumeWaiting || now.Reason != reason {
		t.Errorf("behind a gate: %+v", now)
	}
	for heard := (wire.Volume{}); heard.State != wire.VolumeWaiting; {
		heard = <-news
	}
	c.gates.set("c_NAS", nil)
	for heard := (wire.Volume{}); heard.State != wire.VolumeOn; {
		heard = <-news
	}

	name := "other"
	if _, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{Name: &name}); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("a new name while it is mounted: %v", err)
	}
	if err := c.s.Remove(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeInUse {
		t.Errorf("removed while it is mounted: %v", err)
	}
	no := false
	if now, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{AtStart: &no}); err != nil || now.AtStart || now.State != wire.VolumeOn {
		t.Errorf("at_start can change at any time: %+v, %v", now, err)
	}
	if !c.isMounted(t, v.ID) {
		t.Error("the change has forgotten that it is mounted")
	}

	v, err := c.s.Unmount(t.Context(), v.ID, false)
	if err != nil || v.State != wire.VolumeOff || v.Reason != nil || c.isMounted(t, v.ID) || c.gates.keeps("c_NAS") != 0 || len(c.front.mounted()) != 0 {
		t.Errorf("unmounted: %+v, %v", v, err)
	}
	for end := time.Now().Add(30 * time.Second); len(readRecord(c.cfg.Mounts).Mounts) != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the number of a front that has ended is still written down")
		}
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(place) != none || mode(filepath.Dir(place)) == none {
		t.Errorf("removed: %v; the folder has the mode %o", err, mode(place))
	}
	if id := <-removed; id != v.ID {
		t.Errorf("the news is that %s was removed", id)
	}
	if _, err := c.s.Get(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a removed volume: %v", err)
	}
	for what, err := range map[string]error{
		"mount":   func() error { _, err := c.s.Mount(t.Context(), v.ID); return err }(),
		"unmount": func() error { _, err := c.s.Unmount(t.Context(), v.ID, true); return err }(),
		"change":  func() error { _, err := c.s.Change(t.Context(), v.ID, wire.VolumeChange{}); return err }(),
		"remove":  c.s.Remove(t.Context(), v.ID),
	} {
		if wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s of a removed volume: %v", what, err)
		}
	}
}

func TestServiceNames(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	for _, test := range []struct{ connection, path, name, want string }{
		{"c_NAS", "", "", "NAS"},
		{"c_nas", "", "", "nas 2"},
		{"c_NAS", "", "", "NAS 3"},
		{"c_NAS", "a/docs", "", "docs"},
		{"c_NAS", "a/.config", "", "-config"},
		{"c_a/b\nc", "", "", "a-b-c"},
		{"c_NAS", "", " Büro ", "Büro"},
		{"c_" + strings.Repeat("ü", 100), "", "", strings.Repeat("ü", 92)},
		{"c_" + strings.Repeat("ü", 100), "", "", strings.Repeat("ü", 92) + " 2"},
		{"c_NAS", strings.Repeat("字", 85), "", strings.Repeat("字", 82)},
	} {
		if v := c.create(t, wire.NewVolume{Connection: test.connection, Path: test.path, Name: test.name}); v.Name != test.want || filepath.Base(v.Place) != test.want {
			t.Errorf("%q %q %q: got %q at %s, want %q", test.connection, test.path, test.name, v.Name, v.Place, test.want)
		}
	}
	for name, code := range map[string]wire.Code{
		"a/b": wire.CodeBadRequest, ".a": wire.CodeBadRequest, "a\nb": wire.CodeBadRequest, "\xff": wire.CodeBadRequest,
		strings.Repeat("a", 101): wire.CodeBadRequest, "nas": wire.CodeExists, "Bu\u0308RO": wire.CodeExists,
	} {
		_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", Name: name, Place: filepath.Join(c.home, "new"), ReadOnly: true})
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != code || e.Details == nil || e.Details.Field != "name" {
			t.Errorf("the name %q: %v, want %s about the name", name, err, code)
		}
	}
	if mode(filepath.Join(c.home, "new")) != none {
		t.Error("a volume that was refused has left a folder")
	}
	if _, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS"}); wire.CodeOf(err) != wire.CodeCannotWrite {
		t.Errorf("a volume for writing, in an engine that has no place for what programs save: %v", err)
	}
	all, err := c.s.List(t.Context())
	if err != nil || len(all) != 10 || !slices.IsSortedFunc(all, func(a, b wire.Volume) int { return strings.Compare(nameKey(a.Name), nameKey(b.Name)) }) {
		t.Errorf("not by name: %+v, %v", all, err)
	}
}

// Each check of a place is made for a new volume, for a new place of one, and before each mount.
func TestServicePlaces(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.MayUse = func(_ context.Context, place string) error {
		if isWithin(place, c.state) {
			return wire.Errorf(wire.CodeBadRequest, "it belongs to the engine")
		}
		return nil
	}
	c.cfg.Shows = func(at wire.Location) ([]string, error) {
		switch at.Connection {
		case "c_gone":
			return nil, wire.Errorf(wire.CodeNotFound, "no such connection")
		case "c_here":
			return nil, wire.Errorf(wire.CodeBadRequest, "these files are on this computer already").WithField("connection")
		case "c_lens":
			return []string{filepath.Join(c.home, "elsewhere"), filepath.Join(c.home, "link")}, nil
		}
		return nil, nil
	}
	in := func(name string) string { return filepath.Join(c.home, name) }
	if err := errors.Join(
		os.Mkdir(in("empty"), 0o755), os.Mkdir(in("full"), 0o700), os.WriteFile(in("full/a"), nil, 0o600), os.WriteFile(in("file"), nil, 0o600),
		os.Mkdir(in("folder"), 0o700), os.Symlink("folder", in("link")), os.Symlink("nowhere", in("dead")), os.Symlink("empty", in("to empty")),
	); err != nil {
		t.Fatal(err)
	}
	c.open(t)
	other := c.create(t, wire.NewVolume{Name: "other", Place: in("link/other")})
	if other.Place != in("folder/other") {
		t.Errorf("the place is %s, with a link in it", other.Place)
	}
	moved := c.create(t, wire.NewVolume{Name: "moved", Place: in("moved")})
	c.mount(t, moved.ID)
	c.front.table[c.front.last] = []string{in("elsewhere")} // somebody has given the folder above another name

	for _, test := range []struct {
		connection, place string
		code              wire.Code
		field, text       string
	}{
		{"c_NAS", "relative", wire.CodeBadRequest, "place", "full path"},
		{"c_NAS", "a\x00", wire.CodeBadRequest, "place", "full path"},
		{"c_NAS", in("full"), wire.CodeBadRequest, "place", "There are files in " + in("full") + " already"},
		{"c_NAS", in("file"), wire.CodeBadRequest, "place", "is not a folder"},
		{"c_NAS", in("file/x"), wire.CodeBadRequest, "place", "cannot use"},
		{"c_NAS", in("dead"), wire.CodeBadRequest, "place", "leads nowhere"},
		{"c_NAS", in("not/there"), wire.CodeBadRequest, "place", "There is no folder " + in("not")},
		{"c_NAS", in("folder/other"), wire.CodeExists, "place", "“other”"},
		{"c_NAS", in("folder/x/../other"), wire.CodeExists, "place", "“other”"},
		{"c_NAS", in("link/other/below"), wire.CodeBadRequest, "place", "“other”"},
		{"c_NAS", in("link"), wire.CodeBadRequest, "place", "“other”"},
		{"c_NAS", in("elsewhere/below"), wire.CodeBadRequest, "place", "“moved”"},
		{"c_NAS", in("moved"), wire.CodeExists, "place", "“moved”"},
		{"c_NAS", c.state + "/x", wire.CodeBadRequest, "place", "belongs to the engine"},
		{"c_NAS", "/", wire.CodeBadRequest, "place", ""},
		{"c_gone", in("empty"), wire.CodeNotFound, "", "no such connection"},
		{"c_here", in("empty"), wire.CodeBadRequest, "connection", "already"},
		{"c_lens", in("folder/x"), wire.CodeBadRequest, "place", "contain itself"},
	} {
		n := wire.NewVolume{Connection: test.connection, Name: "new", Place: test.place, ReadOnly: true}
		_, err := c.s.Create(t.Context(), n)
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != test.code || test.field != "" && (e.Details == nil || e.Details.Field != test.field) || !strings.Contains(e.Message, test.text) {
			t.Errorf("%q: got %v, want %s about the %s with %q", test.place, err, test.code, test.field, test.text)
		}
		if test.connection != "c_NAS" {
			continue
		}
		if _, err := c.s.Change(t.Context(), other.ID, wire.VolumeChange{Place: &test.place}); wire.CodeOf(err) != test.code && !strings.Contains(test.text, "other") {
			t.Errorf("%q as a new place: got %v, want %s", test.place, err, test.code)
		}
	}
	if left := c.get(t, other.ID); left.Place != other.Place || mode(other.Place) != Closed {
		t.Errorf("a change that was refused has changed something: %+v", left)
	}

	// A folder that has been there before is not changed, and stays.
	v := c.create(t, wire.NewVolume{Name: "mine", Place: in("to empty")})
	if v.Place != in("empty") || mode(in("empty")) != 0o755 {
		t.Errorf("the folder of the user: %+v with the mode %o", v, mode(in("empty")))
	}
	c.front.before = func(m Mount) {
		if m.IsOurs {
			t.Error("the front would change the folder of the user")
		}
	}
	c.mount(t, v.ID)
	c.front.before = nil
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in("empty/late"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.Mount(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "There are files in") {
		t.Errorf("a mount over files that have come since: %v", err)
	}
	if now := c.get(t, v.ID); now.State != wire.VolumeOff || now.Reason == nil || now.Reason.Code != wire.CodeBadRequest || c.isMounted(t, v.ID) {
		t.Errorf("after a mount that has failed: %+v", now)
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(in("empty")) != 0o755 {
		t.Errorf("removed: %v; the folder of the user has the mode %o", err, mode(in("empty")))
	}
	if err := errors.Join(os.Remove(in("empty/late")), os.Remove(in("empty"))); err != nil {
		t.Fatal(err)
	}

	// Another place takes the folder along that the engine has made.
	next := in("next")
	other, err := c.s.Change(t.Context(), other.ID, wire.VolumeChange{Place: &next})
	if err != nil || other.Place != next || mode(next) != Closed || mode(in("folder/other")) != none {
		t.Errorf("another place: %+v, %v; %o and %o", other, err, mode(next), mode(in("folder/other")))
	}
	// Somebody has put a file into it. It stays, and its owner can get at it.
	if err := errors.Join(os.Chmod(next, 0o700), os.WriteFile(next+"/a", nil, 0o600), os.Chmod(next, Closed)); err != nil {
		t.Fatal(err)
	}
	if err := c.s.Remove(t.Context(), other.ID); err != nil || mode(next) != 0o700 {
		t.Errorf("removed: %v; the folder with a file has the mode %o", err, mode(next))
	}
	// Somebody has put a file in the place of the folder.
	v = c.create(t, wire.NewVolume{Name: "file", Place: in("becomes a file")})
	if err := errors.Join(os.Remove(v.Place), os.WriteFile(v.Place, []byte("mine"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(v.Place) != 0o600 {
		t.Errorf("a file of the user has gone with the volume: %v", err)
	}
}

// Whatever the system says, the user hears it, and nothing is left behind.
func TestServiceMountFails(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	missing := &wire.Error{Code: wire.CodeMountUnavailable, Message: "no", Details: &wire.Details{Missing: []string{"fuse3"}}}
	for what, prepare := range map[string]func(){
		"without fuse3": func() { c.front.problem, c.front.fail = missing, nil },
		"refused": func() {
			c.front.problem, c.front.fail = nil, missing
			c.front.before = func(m Mount) { _ = os.Chmod(m.Place, 0o700) } // as it has to be for the mount, and it stays so if the front breaks down
		},
		"without fuse3, after a crash": func() {
			c.front.problem, c.front.fail, c.front.before = missing, nil, nil
			_ = os.Chmod(v.Place, 0o300)
		},
	} {
		prepare()
		if _, err := c.s.Mount(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeMountUnavailable {
			t.Errorf("%s: %v", what, err)
		}
		if now := c.get(t, v.ID); now.State != wire.VolumeOff || now.Reason == nil || now.Reason.Details == nil || len(now.Reason.Details.Missing) != 1 ||
			c.isMounted(t, v.ID) || c.gates.keeps("c_NAS") != 0 {
			t.Errorf("%s: %+v", what, now)
		}
		if mode(v.Place) != Closed {
			t.Errorf("%s: the folder has the mode %o, so programs can look into it, or write there", what, mode(v.Place))
		}
	}
	if len(c.s.Warnings()) != 0 {
		t.Error("the user knows it already, because he has asked for the mount")
	}
	if now, err := c.s.Unmount(t.Context(), v.ID, false); err != nil || now.Reason != nil {
		t.Errorf("the user wants it to be off: %+v, %v", now, err)
	}
	c.front.problem, c.front.fail, c.front.before = nil, nil, nil
	c.mount(t, v.ID)
}

// A failed mount can leave a server in use. It needs the same protection and the same way to unmount it as any other one.
func TestServiceKeepsAMountThatCouldNotBeUndone(t *testing.T) {
	for _, how := range []string{"unmount", "stop the engine"} {
		t.Run(how, func(t *testing.T) {
			c := newServiceComputer(t)
			c.cfg.Files = &goneFiles{gone: map[string]bool{"disk": true}}
			c.front.after = wire.Errorf(wire.CodeMountUnavailable, "the system may still have the mount")
			c.open(t)
			v := c.create(t, wire.NewVolume{Name: "disk", Path: "disk"})
			if _, err := c.s.Mount(t.Context(), v.ID); err != c.front.after {
				t.Fatalf("the error of the mount was lost: %v", err)
			}
			c.front.cleanUp = func(string, uint32) error { return wire.Errorf(wire.CodeInUse, "already served") }
			now := c.get(t, v.ID)
			if now.State != wire.VolumeWaiting || now.Reason == nil || now.Reason.Code != wire.CodeMountUnavailable ||
				!c.isMounted(t, v.ID) || c.gates.keeps(v.Connection) != 1 {
				t.Errorf("the folder is still in use: %+v", now)
			}
			if source, _, ok := c.behind(v.Place); !ok || source.State != wire.VolumeOff {
				t.Error("a transfer must not choose a remote source from an uncertain mount")
			}
			m := c.front.mounted()[v.Name]
			if _, err := m.view.List(t.Context(), m.view.Root()); wire.CodeOf(err) != wire.CodeRemoteError {
				t.Errorf("the disk is missing at the server: %v", err)
			}
			if _, err := c.s.Mount(t.Context(), v.ID); err != c.front.after {
				t.Errorf("another mount: %v", err)
			}
			if how == "unmount" {
				c.front.change(func(f *serviceFront) { f.users = []wire.Program{{Name: "busy"}} })
				if _, err := c.s.Unmount(t.Context(), v.ID, false); wire.CodeOf(err) != wire.CodeInUse {
					t.Errorf("a busy folder: %v", err)
				}
				c.front.change(func(f *serviceFront) { f.users = nil })
				if _, err := c.s.Unmount(t.Context(), v.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(m.Places()) > 0 || !m.isForced || c.isMounted(t, v.ID) || c.gates.keeps(v.Connection) != 0 {
				t.Error("the system still has the mount")
			}
		})
	}
}

func TestServiceCloseWithAnUnfinishedMount(t *testing.T) {
	c := newServiceComputer(t)
	c.front.after = wire.Errorf(wire.CodeRemoteTimeout, "the mount is not done")
	c.front.unmount = func() error { return c.front.after }
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	if _, err := c.s.Mount(t.Context(), v.ID); err != c.front.after {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.s.Close(ctx); wire.CodeOf(err) != wire.CodeRemoteTimeout || ctx.Err() != nil {
		t.Errorf("the engine waited for the command or lost its error: %v", err)
	}
	if !c.isMounted(t, v.ID) {
		t.Error("the next engine needs to know about the unfinished mount")
	}
	if c.gates.keeps(v.Connection) != 0 {
		t.Error("the queue is still asked to retry the connection after shutdown")
	}
}

// A Mac needs too long for a mount, and then takes it away again. That says nothing about the server, and nobody has to look for a mount that has gone.
func TestServiceSaysWhoseFaultALateMountIs(t *testing.T) {
	c := newServiceComputer(t)
	c.front.after = wire.Errorf(wire.CodeRemoteTimeout, "macOS has not finished. It may still be mounted.")
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	if _, err := c.s.Mount(t.Context(), v.ID); err != c.front.after {
		t.Fatal(err)
	}
	now := c.get(t, v.ID)
	if now.State != wire.VolumeWaiting || now.Reason == nil || now.Reason.Code != wire.CodeMountUnavailable || !now.Reason.Retryable ||
		now.Reason.Message != "macOS has not finished. It may still be mounted." {
		t.Errorf("while nobody knows whether it is mounted: %+v with %+v", now, now.Reason)
	}
	if err := c.front.mounted()[v.Name].Unmount(true); err != nil {
		t.Fatal(err)
	}
	if now = c.until(t, v.ID, wire.VolumeOff); now.Reason == nil || strings.Contains(now.Reason.Message, "may still be mounted") {
		t.Errorf("after it has gone: %+v", now.Reason)
	}
}

// A late command at startup is undone before the next try.
func TestServiceRetriesAfterALateMount(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{AtStart: true})
	c.crash(t)
	c.start(t)
	c.front.after = wire.Errorf(wire.CodeRemoteTimeout, "the command has not ended")
	c.cfg.pauses = []time.Duration{time.Millisecond}
	c.open(t)
	c.until(t, v.ID, wire.VolumeWaiting)
	first := c.front.mounted()[v.Name]
	time.Sleep(20 * time.Millisecond) // the retry would have come by now
	c.front.change(func(f *serviceFront) { f.after = nil })
	if err := first.Unmount(true); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(2 * time.Second); c.get(t, v.ID).State != wire.VolumeOn; time.Sleep(time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("the volume did not come back: %+v", c.get(t, v.ID))
		}
	}
	if err := c.s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The folder of a volume that is off is closed, or a mirror of it would lose all its files. Whatever a crash has left, the engine can look
// into it all the same, and nobody else.
func TestServiceClosedFolder(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	for _, left := range []os.FileMode{Closed, 0o300, 0o400, 0o700} {
		if _, err := os.ReadDir(v.Place); left != Closed && os.Geteuid() != 0 && !errors.Is(err, fs.ErrPermission) {
			t.Errorf("everybody can look into it: %v", err)
		}
		if err := os.Chmod(v.Place, left); err != nil {
			t.Fatal(err)
		}
		c.mount(t, v.ID)
		if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil || mode(v.Place) != Closed {
			t.Errorf("after the mode %o it has the mode %o, %v", left, mode(v.Place), err)
		}
	}
	// What is in it belongs to the user, who hears of it and can get at it.
	if err := errors.Join(os.Chmod(v.Place, 0o700), os.WriteFile(v.Place+"/a", nil, 0o600), os.Chmod(v.Place, Closed)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.Mount(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "chmod 700") || mode(v.Place) != Closed {
		t.Errorf("a mount over a file in the closed folder: %v, and it has the mode %o", err, mode(v.Place))
	}
	if err := errors.Join(os.Chmod(v.Place, 0o700), os.Remove(v.Place+"/a")); err != nil {
		t.Fatal(err)
	}
	c.mount(t, v.ID)
}

// A program that is in the folder during an unmount meets the closed one before the next mount.
func TestServiceStaysClosedForAMoment(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.closedFor = 300 * time.Millisecond
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	left := time.Now()
	if _, err := c.s.Unmount(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	c.front.before = func(Mount) {
		if took := time.Since(left); took < c.cfg.closedFor {
			t.Errorf("mounted again after %v", took)
		}
	}
	c.mount(t, v.ID)
}

// Whoever has put the program into the home folder has no room for the usual folder.
func TestServiceFileInTheWay(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for text, make := range map[string]func() error{
		"is the program filebridge itself": func() error { return os.Symlink(program, c.cfg.Folder) },
		"is a file":                        func() error { return os.WriteFile(c.cfg.Folder, []byte("mine"), 0o600) },
	} {
		if err := make(); err != nil {
			t.Fatal(err)
		}
		_, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", ReadOnly: true})
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != "place" || !strings.Contains(e.Message, c.cfg.Folder+" "+text) || !strings.Contains(e.Message, "choose another place") {
			t.Errorf("got %v, want that it %s", err, text)
		}
		if err := os.Remove(c.cfg.Folder); err != nil {
			t.Fatal(err)
		}
	}
	// The other places are free.
	c.create(t, wire.NewVolume{Place: filepath.Join(c.home, "NAS")})
}

// askedFiles is a server that answers when a test wants it to.
type askedFiles struct {
	serviceFiles
	asked   chan wire.Location
	answers chan error
}

func (f askedFiles) Look(_ context.Context, at wire.Location) (wire.Entry, error) {
	f.asked <- at
	return wire.Entry{Kind: wire.Folder}, <-f.answers
}

// learningGates are shut by every error, as those of the queue are by an outage, and opened by every answer.
type learningGates struct{ *serviceGates }

func (g learningGates) Ask(ctx context.Context, at wire.Location, call func(context.Context) error) error {
	if shut := g.Shut(at); shut != nil {
		return shut.AsError()
	}
	err := call(ctx)
	if err != nil {
		g.set(at.Connection, reasonOf(err))
	}
	return err
}

// Nobody says that a folder works before the server has let anybody in.
func TestServiceAsksItsServer(t *testing.T) {
	c := newServiceComputer(t)
	files := askedFiles{asked: make(chan wire.Location), answers: make(chan error)}
	var isLocked atomic.Bool
	c.cfg.Files, c.cfg.Gates, c.cfg.firstAnswer = files, learningGates{c.gates}, time.Millisecond
	c.cfg.Locked = func() error {
		if isLocked.Load() {
			return wire.Errorf(wire.CodeStoreLocked, "locked")
		}
		return nil
	}
	c.open(t)
	v := c.create(t, wire.NewVolume{Path: "docs"})
	wants := func(what string, state wire.VolumeState, reason wire.Code) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
			now := c.get(t, v.ID)
			if now.State == state && (now.Reason == nil) == (reason == "") && (now.Reason == nil || now.Reason.Code == reason) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: it is %s with %+v", what, now.State, now.Reason)
			}
		}
	}
	asks := func(answer error) {
		t.Helper()
		if at := <-files.asked; at != (wire.Location{Connection: "c_NAS", Path: "docs"}) {
			t.Errorf("asked for %+v", at)
		}
		if now := c.get(t, v.ID); now.State != wire.VolumeWaiting || now.Reason != nil {
			t.Errorf("before the answer it is %s with %+v", now.State, now.Reason)
		}
		files.answers <- answer
	}
	if now := c.mount(t, v.ID); now.State != wire.VolumeWaiting {
		t.Errorf("after the mount it is %s", now.State)
	}
	asks(wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
	wants("after a wrong password", wire.VolumeWaiting, wire.CodeRemoteAuthFailed)

	// The user has typed another one.
	c.gates.set("c_NAS", nil)
	c.s.Changed("c_NAS")
	asks(nil)
	wants("after the right one", wire.VolumeOn, "")

	// After a start of the computer, the volume comes back by itself. Nobody asks the user for the key once more.
	c.crash(t)
	c.start(t)
	isLocked.Store(true)
	c.cfg.Files, c.cfg.Gates, c.cfg.Locked = files, learningGates{c.gates}, func() error {
		if isLocked.Load() {
			return wire.Errorf(wire.CodeStoreLocked, "locked")
		}
		return nil
	}
	c.open(t)
	wants("with a locked store", wire.VolumeWaiting, wire.CodeStoreLocked)
	isLocked.Store(false)
	c.s.StoreOpened()
	asks(nil)
	wants("with an open store", wire.VolumeOn, "")
	c.s.Changed("")
	asks(wire.Errorf(wire.CodeRemoteUnreachable, "away"))
	wants("without its server", wire.VolumeWaiting, wire.CodeRemoteUnreachable)

	// The answer comes when the volume is not there any more. That is no news for anybody.
	c.gates.set("c_NAS", nil)
	c.s.Changed("")
	<-files.asked
	c.s.mu.Lock()
	question := c.s.volumes[v.ID].question
	c.s.mu.Unlock()
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	late := &listener{news: map[string]bool{}, wake: make(chan struct{}, 1)}
	c.s.mu.Lock()
	c.s.listeners = append(c.s.listeners, late)
	c.s.mu.Unlock()
	files.answers <- nil
	<-question.done
	if late.mu.Lock(); len(late.news) != 0 {
		t.Errorf("news about a volume that was removed: %v", late.news)
	}
	late.mu.Unlock()
}

// goneFiles is a server that has some folders not any more, and says nothing about others.
type goneFiles struct {
	serviceFiles
	gone, silent map[string]bool
}

func (f *goneFiles) Look(_ context.Context, at wire.Location) (wire.Entry, error) {
	if f.silent[at.Path] {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteTimeout, "silent")
	}
	for path := at.Path; ; path, _ = split(path) {
		if f.gone[path] {
			return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "gone")
		}
		if path == "" {
			return wire.Entry{Kind: wire.Folder}, nil
		}
	}
}

func (f *goneFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	_, err := f.Look(ctx, at)
	return wire.Listing{Complete: true}, err
}

// A disk is missing at the server, and the folder of the volume with it. For a program that mirrors the volume, nothing of it was deleted.
func TestServiceFolderIsGoneAtTheServer(t *testing.T) {
	c := newServiceComputer(t)
	files := &goneFiles{}
	c.cfg.Files = files
	c.open(t)
	c.mount(t, c.create(t, wire.NewVolume{Path: "disk", Name: "disk"}).ID)
	c.mount(t, c.create(t, wire.NewVolume{Connection: "c_all", Name: "all"}).ID)
	c.create(t, wire.NewVolume{Path: "off", Name: "off"})
	for _, test := range []struct {
		at           wire.Location
		gone, silent []string
		want         wire.Code
	}{
		{wire.Location{Connection: "c_NAS", Path: "disk"}, []string{"disk"}, nil, wire.CodeRemoteError},
		{wire.Location{Connection: "c_NAS", Path: "disk/a/b"}, []string{"disk", "disk/a/b"}, nil, wire.CodeRemoteError}, // while a program is in it
		{wire.Location{Connection: "c_NAS", Path: "disk/a"}, []string{"disk/a"}, nil, wire.CodePathNotFound},
		{wire.Location{Connection: "c_NAS", Path: "disk/a"}, []string{"disk/a"}, []string{"disk"}, wire.CodeRemoteTimeout},
		{wire.Location{Connection: "c_NAS", Path: "disk 2"}, []string{"disk", "disk 2"}, nil, wire.CodePathNotFound},
		{wire.Location{Connection: "c_NAS", Path: "off"}, []string{"off"}, nil, wire.CodePathNotFound},
		{wire.Location{Connection: "c_all"}, []string{""}, nil, wire.CodeRemoteError},
		{wire.Location{Connection: "c_all", Path: "disk"}, []string{"disk", ""}, nil, wire.CodeRemoteError},
		{wire.Location{Connection: "c_all", Path: "disk"}, []string{"disk"}, nil, wire.CodePathNotFound},
	} {
		files.gone, files.silent = map[string]bool{}, map[string]bool{}
		for _, path := range test.gone {
			files.gone[path] = true
		}
		for _, path := range test.silent {
			files.silent[path] = true
		}
		if _, err := c.s.common.files.List(t.Context(), test.at); wire.CodeOf(err) != test.want {
			t.Errorf("%+v without %q: got %v, want %s", test.at, test.gone, err, test.want)
		}
	}
}

// The disk with a place can be one that does not answer.
func TestServiceSilentDisk(t *testing.T) {
	c := newServiceComputer(t)
	release := make(chan struct{})
	defer close(release)
	c.cfg.MayUse, c.cfg.placeLimit = func(context.Context, string) error { <-release; return nil }, 10*time.Millisecond
	c.open(t)
	if _, err := c.s.Create(t.Context(), wire.NewVolume{Connection: "c_NAS", ReadOnly: true}); wire.CodeOf(err) != wire.CodeRemoteTimeout {
		t.Errorf("got %v", err)
	}
}

// Right after a sign-in, the disk can be too busy for an answer. The volume comes back a moment later all the same, unless somebody has done
// something with it.
func TestServiceComesBackOnASlowDisk(t *testing.T) {
	for name, change := range map[string]func(c *serviceComputer, id string) error{
		"nobody has done anything": nil,
		"it is unmounted": func(c *serviceComputer, id string) error {
			_, err := c.s.Unmount(context.Background(), id, false)
			return err
		},
		"it shall not come back any more": func(c *serviceComputer, id string) error {
			_, err := c.s.Change(context.Background(), id, wire.VolumeChange{AtStart: new(bool)})
			return err
		},
		"it is removed":   func(c *serviceComputer, id string) error { return c.s.Remove(context.Background(), id) },
		"the engine ends": func(c *serviceComputer, id string) error { return c.s.Close(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newServiceComputer(t)
			c.open(t)
			id := c.create(t, wire.NewVolume{AtStart: true}).ID
			c.mount(t, id)
			c.crash(t)

			c.start(t)
			release := make(chan struct{})
			defer close(release)
			var tries atomic.Int32
			c.cfg.placeLimit, c.cfg.pauses = 50*time.Millisecond, []time.Duration{time.Hour}
			c.cfg.MayUse = func(context.Context, string) error {
				if tries.Add(1) < 3 {
					<-release
				}
				return nil
			}
			c.open(t)
			if v := c.until(t, id, wire.VolumeOff); v.Reason == nil || v.Reason.Code != wire.CodeRemoteTimeout || len(c.s.Warnings()) != 1 {
				t.Fatalf("got %+v, and the warnings %q", v.Reason, c.s.Warnings())
			}
			v := c.s.volumes[id]
			if change != nil {
				if err := change(c, id); err != nil {
					t.Fatal(err)
				}
				c.s.triesAgain(v, nil)
				if n := tries.Load(); len(v.turn) != 0 || n != 1 || len(c.s.Warnings()) != 0 {
					t.Errorf("%d tries, the last one after somebody has done something with it, and the warnings %q", n, c.s.Warnings())
				}
				return
			}
			v.turn <- struct{}{}                                                      // somebody gives it another name at this moment
			c.s.triesAgain(v, slices.Repeat([]time.Duration{time.Millisecond}, 1000)) // a slow computer needs more than the third one
			v.free()
			c.until(t, id, wire.VolumeOn)
			if n := tries.Load(); n < 3 || len(c.s.Warnings()) != 0 {
				t.Errorf("after %d tries, the warnings are %q", n, c.s.Warnings())
			}
		})
	}
}

// The system can need longer than a disk may take until it has taken away what a crash has left. That is no fault of the disk, and the volume comes back by itself.
func TestServiceComesBackAfterASlowCleanUp(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	id := c.create(t, wire.NewVolume{AtStart: true}).ID
	c.mount(t, id)
	c.crash(t)
	c.start(t)
	release := make(chan struct{})
	c.front.cleanUp = func(string, uint32) error { <-release; return nil }
	c.cfg.placeLimit, c.cfg.pauses = 50*time.Millisecond, slices.Repeat([]time.Duration{100 * time.Millisecond}, 1000)
	c.open(t)
	v := c.until(t, id, wire.VolumeOff)
	if v.Reason == nil || v.Reason.Code != wire.CodeRemoteTimeout || !strings.Contains(v.Reason.Message, "After a crash, it can need some seconds") {
		t.Errorf("got %+v", v.Reason)
	}
	close(release)
	c.until(t, id, wire.VolumeOn)
}

// A Mac can need some seconds until it says something about a folder. That is no error for whoever mounts something just then.
func TestServiceMountsOnAMacThatStandsStill(t *testing.T) {
	c := newServiceComputer(t)
	c.cfg.Front = limitedFront{c.front}
	c.cfg.placeLimit = 200 * time.Millisecond
	isSlow := false
	c.cfg.MayUse = func(context.Context, string) error {
		if isSlow {
			time.Sleep(2 * c.cfg.placeLimit)
		}
		return nil
	}
	c.open(t)
	isSlow = true
	c.mount(t, c.create(t, wire.NewVolume{}).ID)
}

func TestServiceInUse(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	c.front.users = []wire.Program{{PID: 4711, Name: "soffice"}}
	_, err := c.s.Unmount(t.Context(), v.ID, false)
	e, ok := errors.AsType[*wire.Error](err)
	if !ok || e.Code != wire.CodeInUse || e.Details == nil || len(e.Details.Programs) != 1 {
		t.Errorf("got %v", err)
	}
	if now := c.get(t, v.ID); now.State != wire.VolumeOn || !c.isMounted(t, v.ID) || c.gates.keeps("c_NAS") != 1 {
		t.Errorf("after an unmount that was refused: %+v", now)
	}
	if now, err := c.s.Unmount(t.Context(), v.ID, true); err != nil || now.State != wire.VolumeOff {
		t.Errorf("with force: %+v, %v", now, err)
	}
	// The old front still serves the files that are open. The next mount gets one of its own, and both numbers are written down.
	c.front.change(func(f *serviceFront) { f.users = nil })
	c.mount(t, v.ID)
	if got := readRecord(c.cfg.Mounts); len(got.Mounts) != 2 || got.Mounts[0].Number == got.Mounts[1].Number || got.PID != os.Getpid() {
		t.Errorf("written down: %+v", got)
	}
}

// An answer of the system can come late, and it still counts.
func TestServiceLateUnmount(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	answer := make(chan error)
	c.front.unmount = func() error { return <-answer }
	late := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		if _, err := c.s.Unmount(ctx, v.ID, false); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("without an answer: %v", err)
		}
		if now := c.get(t, v.ID); now.State != wire.VolumeStopping {
			t.Errorf("without an answer it is %s", now.State)
		}
		if _, err := c.s.Mount(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("mounted while it is going: %v", err)
		}
	}
	late()
	answer <- errors.New("not permitted")
	c.until(t, v.ID, wire.VolumeOn)
	late()
	answer <- nil
	if now := c.until(t, v.ID, wire.VolumeOff); now.Reason != nil {
		t.Errorf("the user has wanted that: %+v", now.Reason)
	}
}

func TestServiceUnmountedBySomebodyElse(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	if err := c.front.mounts[0].Unmount(true); err != nil {
		t.Fatal(err)
	}
	now := c.until(t, v.ID, wire.VolumeOff)
	if now.Reason == nil || !strings.Contains(now.Reason.Message, "Another program") || c.isMounted(t, v.ID) || c.gates.keeps("c_NAS") != 0 {
		t.Errorf("got %+v", now)
	}
	c.mount(t, v.ID)
	// Until the front has seen it, the table says so already.
	c.front.mu.Lock()
	delete(c.front.table, c.front.last)
	c.front.mu.Unlock()
	if now := c.mount(t, v.ID); now.State != wire.VolumeOn || len(c.front.mounted()) != 1 {
		t.Errorf("mounted again: %+v", now)
	}
	c.front.mu.Lock()
	delete(c.front.table, c.front.last)
	c.front.mu.Unlock()
	if now, err := c.s.Unmount(t.Context(), v.ID, false); err != nil || now.State != wire.VolumeOff || now.Reason != nil {
		t.Errorf("an unmount of what has gone: %+v, %v", now, err)
	}
}

// After a crash between any two steps, what the user has chosen comes back, and nothing is in the way.
func TestServiceAfterACrash(t *testing.T) {
	for _, test := range []struct {
		name    string
		crash   func(place string) error // what the last engine has left
		mounted bool
		want    wire.VolumeState
	}{
		{"off", nil, false, wire.VolumeOff},
		{"the row is there, and the folder not yet", func(place string) error { return os.Remove(place) }, false, wire.VolumeOff},
		{"right before the mount, with an open folder", func(place string) error { return os.Chmod(place, 0o700) }, true, wire.VolumeOn},
		{"mounted", nil, true, wire.VolumeOn},
		{"the folder has gone before the row", func(place string) error { return os.Remove(place) }, true, wire.VolumeOn},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newServiceComputer(t)
			c.open(t)
			v := c.create(t, wire.NewVolume{Path: "docs", Name: "NAS"})
			if test.mounted {
				c.mount(t, v.ID)
			}
			if test.crash != nil {
				if err := test.crash(v.Place); err != nil {
					t.Fatal(err)
				}
			}
			c.crash(t)
			c.start(t)
			var cleaned []string
			c.front.cleanUp = func(place string, number uint32) error {
				cleaned = append(cleaned, fmt.Sprint(place, " ", number))
				return nil
			}
			left, err := CleanUp(t.Context(), c.db, c.cfg.Mounts, c.front)
			if err != nil || len(left) != 0 {
				t.Errorf("cleaned up with %+v, %v", left, err)
			}
			want := v.Place + " 0"
			if test.mounted {
				want = v.Place + " 41"
			}
			if !slices.Equal(cleaned, []string{want}) {
				t.Errorf("cleaned %q, want %q", cleaned, want)
			}
			c.open(t)
			now := c.until(t, v.ID, test.want)
			if now.Reason != nil || now.Path != "docs" || now.Name != "NAS" || now.Place != v.Place || !now.CreatedAt.Equal(v.CreatedAt) || c.isMounted(t, v.ID) != test.mounted {
				t.Errorf("came back as %+v, before it was %+v", now, v)
			}
			for end := time.Now().Add(30 * time.Second); !test.mounted && mode(v.Place) != Closed; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the folder has the mode %o", mode(v.Place))
				}
			}
			if !test.mounted {
				c.mount(t, v.ID)
			}
			if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
				t.Error(err)
			}
			if err := c.s.Remove(t.Context(), v.ID); err != nil || mode(v.Place) != none {
				t.Errorf("removed: %v", err)
			}
		})
	}
	// The list of the volumes is lost, and the folder of one is still there.
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	if err := c.s.forget(v.ID); err != nil {
		t.Fatal(err)
	}
	c.crash(t)
	c.start(t)
	c.open(t)
	again := c.create(t, wire.NewVolume{})
	c.front.before = func(m Mount) {
		if !m.IsOurs {
			t.Error("nobody can mount at a folder without the right to write")
		}
	}
	if c.mount(t, again.ID); again.Place != v.Place {
		t.Errorf("the new one is at %s", again.Place)
	}
}

// What has to come back and cannot is off with the reason, and the user hears of it.
func TestServiceMissed(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	at, own, off := c.create(t, wire.NewVolume{Name: "a", AtStart: true}), c.create(t, wire.NewVolume{Name: "b", AtStart: true}), c.create(t, wire.NewVolume{Name: "c"})
	c.crash(t)
	c.start(t)
	c.front.cleanUp = func(place string, _ uint32) error {
		if place == own.Place {
			return wire.Errorf(wire.CodeInUse, "alive")
		}
		return nil
	}
	c.open(t)
	c.until(t, at.ID, wire.VolumeOn)
	if now := c.until(t, own.ID, wire.VolumeOff); now.Reason == nil || now.Reason.Code != wire.CodeInUse || !strings.Contains(now.Reason.Message, "Another engine") {
		t.Errorf("where another engine is at work: %+v", now)
	}
	if now := c.get(t, off.ID); now.State != wire.VolumeOff || now.Reason != nil {
		t.Errorf("what was off: %+v", now)
	}
	if got := c.s.Warnings(); len(got) != 1 || !strings.Contains(got[0], "“b”") {
		t.Errorf("the warnings are %q", got)
	}
	c.front.cleanUp = nil
	c.mount(t, own.ID)
	if got := c.s.Warnings(); len(got) != 0 {
		t.Errorf("still warned: %q", got)
	}
}

// A program asks for the free space as soon as the system has the mount, and that is before the engine knows that it is done.
func TestServiceSpaceRightAtTheMount(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.front.early = func(shown View) { shown.Space(t.Context()) }
	if now := c.mount(t, v.ID); now.Space == nil {
		t.Error("the engine has forgotten how much room there is")
	}
	if _, err := c.s.Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	c.front.fail = errors.New("the mount is there, and has gone again")
	if _, err := c.s.Mount(t.Context(), v.ID); err == nil || c.get(t, v.ID).Space != nil {
		t.Errorf("mounted: %v, and a volume that is off says how much room there is: %+v", err, c.get(t, v.ID).Space)
	}
}

// A container has a copy of the mount, so its front goes on after the volume was unmounted and removed. When the disk at the server is missing
// then, a mirror in the container must not take that for a deletion.
func TestServiceContainerAfterARemoval(t *testing.T) {
	c := newServiceComputer(t)
	files := &goneFiles{gone: map[string]bool{}}
	c.cfg.Files = files
	c.open(t)
	v := c.create(t, wire.NewVolume{Path: "docs"})
	c.mount(t, v.ID)
	inContainer := c.front.mounts[0]
	c.front.users = []wire.Program{{PID: 4711, Name: "container"}}
	files.gone["docs"] = true
	look := func(after string) {
		t.Helper()
		// Each time another one, because the core remembers the answer for a moment.
		if _, err := inContainer.view.List(t.Context(), Node{Path: after, Kind: wire.Folder}); wire.CodeOf(err) != wire.CodeRemoteError {
			t.Errorf("after %s, a folder without the disk is %v", after, err)
		}
	}
	look("the mount")
	if _, err := c.s.Unmount(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	look("an unmount")
	if inContainer.view.Space(t.Context()); c.get(t, v.ID).Space != nil {
		t.Error("a volume that is off says how much room there is")
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	look("the removal")
	// The container has ended. For a volume of the folder above, this one is as all others again.
	close(inContainer.ended)
	at := wire.Location{Connection: "c_NAS", Path: "docs/b"}
	for end := time.Now().Add(30 * time.Second); len(c.s.topsOf(at)) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the folder counts for ever")
		}
	}
	c.mount(t, c.create(t, wire.NewVolume{Name: "all"}).ID)
	if _, err := c.s.common.files.List(t.Context(), at); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a folder that was deleted is %v", err)
	}
}

// The system has refused the mount once, right after a crash. Nobody has turned the volume off, so the next start tries it again.
func TestServiceComesBackAtTheNextStart(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	c.crash(t)
	c.start(t)
	c.front.fail = wire.Errorf(wire.CodeMountUnavailable, "fusermount3 has not ended after 10s")
	c.open(t)
	if now := c.until(t, v.ID, wire.VolumeOff); now.Reason == nil || len(c.s.Warnings()) != 1 {
		t.Errorf("got %+v, and the warnings %q", now.Reason, c.s.Warnings())
	}
	if err := c.s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.crash(t)
	c.start(t)
	c.open(t)
	c.until(t, v.ID, wire.VolumeOn)
}

// The disk was too busy for the first try. When it wakes up, it answers both of them at the same moment.
func TestServiceLateAnswerOfABusyDisk(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{AtStart: true})
	c.crash(t)
	c.start(t)
	release, ended := make(chan struct{}), make(chan struct{})
	var tries atomic.Int32
	c.cfg.placeLimit, c.cfg.pauses = 100*time.Millisecond, slices.Repeat([]time.Duration{time.Millisecond}, 1000)
	c.cfg.MayUse = func(context.Context, string) error {
		if tries.Add(1) == 1 {
			<-release
			time.AfterFunc(100*time.Millisecond, func() { close(ended) }) // enough for what it still does
		}
		return nil
	}
	modes := map[os.FileMode]bool{}
	c.front.before = func(m Mount) {
		_ = os.Chmod(m.Place, ToMount) // as the real one does
		close(release)
		for !isDone(ended) {
			modes[mode(m.Place)] = true
		}
		_ = os.Chmod(m.Place, Closed)
	}
	c.open(t)
	c.until(t, v.ID, wire.VolumeOn)
	if len(modes) != 1 || !modes[ToMount] {
		t.Errorf("while it was being mounted, the folder had the modes %v", modes)
	}
}

func isDone(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// The disk is too busy, and the user removes the volume. When the disk answers, no folder comes that belongs to nobody.
func TestServiceLateAnswerAfterARemoval(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{AtStart: true})
	c.crash(t)
	if err := os.Remove(v.Place); err != nil {
		t.Fatal(err)
	}
	c.start(t)
	release := make(chan struct{})
	c.cfg.placeLimit, c.cfg.pauses = 100*time.Millisecond, []time.Duration{time.Hour}
	c.cfg.MayUse = func(context.Context, string) error { <-release; return nil }
	c.open(t)
	c.until(t, v.ID, wire.VolumeOff)
	if err := os.Remove(v.Place); err != nil && !errors.Is(err, fs.ErrNotExist) { // the end of the mount makes it for the next one
		t.Fatal(err)
	}
	if err := c.s.Remove(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if mode(v.Place) != none {
			t.Fatalf("a folder with the mode %o has come, and there is no volume", mode(v.Place))
		}
	}
}

// The gate was shut already when the user has mounted the volume, and opens. Pages live from the events, so those must say it too.
func TestServiceNewsAfterAMountBehindAGate(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.gates.set("c_NAS", &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "away"})
	news := make(chan wire.Volume, 100)
	c.s.Subscribe(func(v wire.Volume) { news <- v }, func(string) {})
	hears := func(want wire.VolumeState) {
		t.Helper()
		limit := time.After(30 * time.Second)
		for {
			select {
			case now := <-news:
				if now.State == want {
					return
				}
			case <-limit:
				t.Fatalf("nobody hears that it is %s", want)
			}
		}
	}
	c.mount(t, v.ID)
	hears(wire.VolumeWaiting)
	// All events of the mount have to be out, or one of them would look whether the gate is open.
	for quiet := false; !quiet; {
		select {
		case <-news:
		case <-time.After(time.Second):
			quiet = true
		}
	}
	c.gates.set("c_NAS", nil)
	hears(wire.VolumeOn)
}

// Somebody has given a folder above a mount another name before the crash, and the start could not take the dead one away. Only its number
// finds it, so nobody may forget that.
func TestServiceDeadFolderElsewhere(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	c.mount(t, v.ID)
	number := c.front.mounts[0].number
	var isAway atomic.Bool
	for range 2 { // the start after the next one has to find it too
		c.crash(t)
		c.start(t)
		c.front.cleanUp = func(_ string, asked uint32) error {
			if asked == number && !isAway.Load() {
				return wire.Errorf(wire.CodeInternal, "something else is mounted on top of it")
			}
			return nil
		}
		var err error
		if c.cfg.Left, err = CleanUp(t.Context(), c.db, c.cfg.Mounts, c.front); err != nil || len(c.cfg.Left) != 1 {
			t.Fatalf("left are %+v, %v", c.cfg.Left, err)
		}
		c.open(t)
		c.until(t, v.ID, wire.VolumeOff)
		if got := c.s.Warnings(); len(got) != 2 || !strings.Contains(got[0], "has left the folder") || !strings.Contains(got[1], "is not in") {
			t.Errorf("while it is there: %q", got)
		}
	}
	// It is away, and the system gives its number to the next mount. That one is alive.
	isAway.Store(true)
	c.front.last = number - 1
	other := c.create(t, wire.NewVolume{Name: "other"})
	c.mount(t, other.ID)
	isAway.Store(false)
	c.mount(t, v.ID)
	if got := c.s.Warnings(); len(got) != 0 {
		t.Errorf("when it is away: %q", got)
	}
	if got := readRecord(c.cfg.Mounts).Mounts; !slices.Equal(got, []recorded{{other.ID, number}, {v.ID, number + 1}}) {
		t.Errorf("written down are %+v", got)
	}
}

// The first unmount is refused after the user has asked for a second one. That one is still at work, and does what he wants.
func TestServiceLateRefusalOfTheFirstUnmount(t *testing.T) {
	c := newServiceComputer(t)
	c.open(t)
	v := c.create(t, wire.NewVolume{})
	refused := wire.Errorf(wire.CodeInUse, "soffice uses this folder")
	for _, last := range []error{refused, nil} {
		if last == refused {
			c.mount(t, v.ID)
		}
		first, second, calls := make(chan error), make(chan error), make(chan chan error, 2)
		calls <- first
		calls <- second
		c.front.change(func(f *serviceFront) { f.unmount = func() error { return <-<-calls } })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		if _, err := c.s.Unmount(ctx, v.ID, false); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("the first one: %v", err)
		}
		cancel()
		ended := make(chan error, 1)
		go func() { _, err := c.s.Unmount(t.Context(), v.ID, true); ended <- err }()
		for len(calls) > 0 {
			time.Sleep(time.Millisecond)
		}
		l := c.s.volumes[v.ID].live
		first <- refused
		for going := 2; going > 1; time.Sleep(time.Millisecond) { // until it has heard that
			c.s.mu.Lock()
			going = l.going
			c.s.mu.Unlock()
		}
		if now := c.get(t, v.ID); now.State != wire.VolumeStopping {
			t.Errorf("while the second one is at work, it is %s", now.State)
		}
		second <- last
		if err := <-ended; !errors.Is(err, last) {
			t.Errorf("the second one: %v, want %v", err, last)
		}
		if now := c.get(t, v.ID); last != nil && now.State != wire.VolumeOn || last == nil && (now.State != wire.VolumeOff || now.Reason != nil) {
			t.Errorf("after the answer %v it is %s with %+v", last, now.State, now.Reason)
		}
	}
}
