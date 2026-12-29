package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Things are deleted by versions, put back and deleted for good by chance, and a deletion that has failed is tried again,
// while requests fail or come late, somebody pauses, the engine ends, and somebody else writes, deletes and takes markers away.
// Another test begins at FILEBRIDGE_MODEL_FIRST.
func TestVersionsModel(t *testing.T) {
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "60"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	to, _ := objectStore(t, nil) // only for the paths
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			m := &versionsModel{T: t, to: to, server: keeping(t), files: New(runtime), rand: rand.New(rand.NewPCG(seed, 1)), luck: rand.New(rand.NewPCG(seed, 2)), pauses: rand.New(rand.NewPCG(seed, 3)),
				failed: map[*shelf]bool{}, mayGo: map[string]bool{}, touched: map[string]bool{}, shown: map[string]bool{}}
			m.run()
		})
	}
}

type versionsModel struct {
	*testing.T
	to      *target
	server  *s3test.Server
	files   *Files
	ignores bool // the server does not look which version it deletes
	step    int  // how many objects go with one request
	rand    *rand.Rand
	entries []*shelf        // the list of the trash
	failed  map[*shelf]bool // those of a deletion that has not come to its end
	talk    sync.Mutex
	history []string

	mu       sync.Mutex // of what requests use
	luck     *rand.Rand
	pauses   *rand.Rand
	stop     chan struct{} // of the call, or nil
	written  int
	trouble  int // one of so many requests has some; 0 for none
	cancel   func()
	isKilled bool
	// isUnclear says that something was wrong since the last deletion has begun after which nobody knows what has happened, and
	// isSilent that no answer names a marker.
	isUnclear, isSilent bool
	erasing             []*shelf
	// hasSeen says that an erase has begun to read a list. If somebody else brings a file back between that and the request
	// that deletes it for good, or before that arrives, it goes all the same: S3 has no condition for that.
	hasSeen  bool
	mayGo    map[string]bool // the contents that an erase was allowed to delete
	touched  map[string]bool // the keys that somebody else has changed since the step has begun
	expected map[string]string
	shown    map[string]bool // the contents that somebody could see at any time since the step has begun
}

var modelKeys = []string{"d/a", "d/b", "d/c/x", "d/", "e", "d (2)"}

func (m *versionsModel) say(format string, args ...any) {
	m.talk.Lock()
	defer m.talk.Unlock()
	m.history = append(m.history, fmt.Sprintf(format, args...))
}

func (m *versionsModel) run() {
	defer func() {
		if m.Failed() {
			m.talk.Lock()
			defer m.talk.Unlock()
			m.Logf("%s\nat the end: %+v", strings.Join(m.history, "\n"), m.show())
		}
	}()
	m.server.Set(func(w *s3test.Switches) {
		w.Page, w.IgnoresDeleted, w.NoFolderVersions = m.rand.IntN(4), m.rand.IntN(3) == 0, m.rand.IntN(2) == 0
		m.ignores = w.IgnoresDeleted
		w.RefusesMany, w.SilentMarkers = m.pauses.IntN(4) == 0, m.pauses.IntN(4) == 0
		m.isSilent = w.SilentMarkers
	})
	m.trouble, m.step = []int{0, 4, 15}[m.rand.IntN(3)], 1+m.rand.IntN(4)
	// Where the markers come first, nobody can say what was between them and a file from the same second without versions.
	isMixed := m.rand.IntN(3) > 0
	m.server.Set(func(w *s3test.Switches) { w.MarkersFirst = !isMixed })
	if m.pauses.IntN(4) == 0 {
		m.server.Set(func(w *s3test.Switches) { w.Unsized = []string{""} })
	}
	if m.rand.IntN(2) == 0 && isMixed { // some files are from a time without versions
		m.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
		for _, key := range []string{"d/a", "e"} {
			m.written++
			m.server.Put(key, fmt.Sprint("w", m.written))
		}
		m.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	}
	for range 6 {
		m.somebody()
	}
	m.server.Fail(m.request)
	for range 10 {
		m.mu.Lock()
		m.touched, m.expected, m.shown = map[string]bool{}, m.server.Objects(), map[string]bool{}
		m.mu.Unlock()
		protected := [][]string{nil, nil, nil, {"d/b"}, {"d/c"}}[m.rand.IntN(5)]
		m.server.Set(func(w *s3test.Switches) { w.Protected = protected })
		m.say("nobody may delete %q", protected)
		before := m.server.Objects()
		switch m.rand.IntN(5) {
		case 0:
			m.mu.Lock()
			m.somebody()
			m.mu.Unlock()
		case 1:
			h := shelfFor(m, m.server, []string{"d", "d/a", "e", "d/c"}[m.rand.IntN(4)], "")
			if h.at = m.to.id; !m.ignores {
				h.triedOut(false)
			}
			m.delete(h, before)
		case 4:
			if n := slices.IndexFunc(m.entries, func(h *shelf) bool { return m.failed[h] }); n >= 0 {
				m.delete(m.entries[n], before)
			}
		case 2:
			if len(m.entries) > 0 {
				m.putBack(m.rand.IntN(len(m.entries)))
			}
		case 3:
			m.erase()
		}
		m.mu.Lock()
		// What somebody has written is still a version, unless it was deleted for good.
		there := map[string]bool{}
		for _, all := range m.server.Versions() {
			for _, v := range all {
				there[v.Content] = true
			}
		}
		for n := range m.written {
			if content := fmt.Sprint("w", n+1); !there[content] && !m.mayGo[content] {
				m.Errorf("%s is lost", content)
			}
		}
		m.mu.Unlock()
		if m.Failed() {
			return
		}
	}
}

func (m *versionsModel) show() map[string]string {
	text := map[string]string{}
	for key, all := range m.server.Versions() {
		for _, v := range all {
			text[key] += v.ID + ":" + cmp.Or(v.Content, map[bool]string{true: "marker", false: "empty"}[v.IsMarker]) + " "
		}
	}
	return text
}

// look remembers what can be seen now.
func (m *versionsModel) look() {
	for _, content := range m.server.Objects() {
		m.shown[content] = true
	}
}

// somebody changes something. It needs the lock while a call runs.
func (m *versionsModel) somebody() {
	m.look()
	key := modelKeys[m.luck.IntN(len(modelKeys))]
	m.touched[key] = true
	all := m.server.Versions()[key]
	switch n := m.luck.IntN(8); {
	case n == 0 && len(all) > 0:
		m.server.Delete(key)
	case n == 1 && len(all) > 0 && all[0].IsMarker && !m.hasSeen:
		m.server.DeleteVersion(key, all[0].ID)
	case n == 2 && len(all) > 1 && all[0].IsMarker && !all[1].IsMarker: // like a rule of the bucket
		v := all[1+m.luck.IntN(len(all)-1)]
		m.mayGo[v.Content] = true
		m.server.DeleteVersion(key, v.ID)
	case strings.HasSuffix(key, "/"):
		m.server.Put(key, "")
	default:
		m.written++
		m.server.Put(key, fmt.Sprint("w", m.written))
	}
	m.expected = m.server.Objects()
	m.say("somebody has changed %s: %v", key, m.show()[key])
}

// request is called before each request.
func (m *versionsModel) request(r s3test.Request) s3test.Fault {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.erasing) > 0 {
		if got := m.server.Objects(); !maps.Equal(got, m.expected) {
			m.Errorf("an erase has changed what can be seen from %q to %q", m.expected, got)
		}
	}
	if m.luck.IntN(6) == 0 {
		m.somebody()
	}
	m.hasSeen = len(m.erasing) > 0
	all := m.server.Versions()
	for _, h := range m.erasing {
		for _, part := range h.parts {
			for _, o := range part {
				versions := all[h.key+o.Name]
				n := slices.IndexFunc(versions, func(v s3test.Version) bool { return v.IsMarker && v.ID == o.Marker })
				if o.Marker == "" && o.Parts != isOpen {
					continue // it was never sent, or the service has refused it
				}
				if o.Marker == "" { // the deletion was given up before it knew
					n = slices.IndexFunc(versions, func(v s3test.Version) bool { return v.ID == o.Version }) - 1
					if n >= 0 && !versions[n].IsMarker {
						continue
					}
				}
				own := slices.IndexFunc(versions, func(v s3test.Version) bool { return v.ID == o.Version })
				if o.Marker != "" && (own > n+1 && !versions[n+1].IsMarker || own < 0 && o.Parts == isOpen && m.ignores) {
					continue // the marker has hidden something newer, or perhaps it has, and nobody has seen that
				}
				for n++; n > 0 && n < len(versions) && !versions[n].IsMarker; n++ {
					m.mayGo[versions[n].Content] = true
				}
			}
		}
	}
	if m.trouble == 0 {
		return s3test.None
	}
	if m.stop != nil && m.pauses.IntN(4*m.trouble) == 0 {
		m.say("somebody pauses before %s", r.Operation)
		close(m.stop)
		m.stop = nil
	}
	if m.luck.IntN(m.trouble) > 0 {
		return s3test.None
	}
	fault := []s3test.Fault{s3test.Busy, s3test.Lost, s3test.Broken, s3test.Late, s3test.Conflict, s3test.Hangs, s3test.OneBusy}[m.luck.IntN(7)]
	m.isUnclear = m.isUnclear || !slices.Contains([]s3test.Fault{s3test.Busy, s3test.Conflict, s3test.OneBusy}, fault)
	if fault == s3test.Hangs || fault == s3test.Late && m.luck.IntN(2) == 0 {
		m.isKilled = true
		m.cancel()
	}
	m.say("%s gets the fault %d, and the engine ends: %t", r.Operation, fault, m.isKilled)
	return fault
}

// until calls something until it has come to an end, as the queue does.
func (m *versionsModel) until(what string, call func(ctx context.Context) error) error {
	for try := 0; ; try++ {
		ctx, cancel := context.WithCancel(m.Context())
		m.mu.Lock()
		m.cancel, m.isKilled = cancel, false
		trouble := m.trouble
		if try > 8 {
			m.trouble = 0
		}
		m.mu.Unlock()
		err := call(ctx)
		cancel()
		m.say("%s: %v", what, err)
		m.mu.Lock()
		m.trouble = trouble
		if m.isKilled {
			m.files = New(runtime)
		}
		m.mu.Unlock()
		switch {
		case err == nil, errors.As(err, new(refusal)), wire.CodeOf(err) == wire.CodeChanged, wire.CodeOf(err) == wire.CodeRemoteDenied:
			return err
		case try == 20:
			m.Fatalf("%s never ends: %v", what, err)
		case errors.Is(err, queue.ErrAtWork):
			later(m.files, m.server)
			m.mu.Lock()
			m.hasSeen = false
			m.expected = m.server.Objects() // a deletion that was given up can have arrived
			m.mu.Unlock()
		}
	}
}

// canVanish reports whether a deletion that was given up can still hide a key. That does no harm as long as its entry is in
// the list.
func (m *versionsModel) canVanish(key string) bool { return isGivenUp(m.entries, key) }

// isGivenUp reports whether one of some entries does not know what has become of a key.
func isGivenUp(entries []*shelf, key string) bool {
	return slices.ContainsFunc(entries, func(h *shelf) bool {
		return slices.ContainsFunc(h.parts, func(part []queue.Object) bool {
			return slices.ContainsFunc(part, func(o queue.Object) bool { return h.key+o.Name == key && o.Marker == "" && o.Parts == isOpen })
		})
	})
}

// call is a call of hide that somebody can pause.
func (m *versionsModel) call(ctx context.Context, h *shelf) error {
	stop, s := make(chan struct{}), h.s.(*bucket)
	h.files, h.stop, s.stop = m.files, stop, stop
	h.s = inSteps{versioned: s, n: m.step}
	defer func() { h.s = s }()
	m.setStop(stop)
	defer m.setStop(nil)
	return h.call(ctx)
}

func (m *versionsModel) setStop(stop chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stop = stop
}

func (m *versionsModel) delete(h *shelf, before map[string]string) {
	m.entries = slices.DeleteFunc(m.entries, func(other *shelf) bool { return other == h })
	isOf := map[string]bool{}                                  // what another entry has, and this one does not have for certain
	for _, other := range append(slices.Clone(m.entries), h) { // if this one has it too, the other one has taken that from it
		for _, part := range other.parts {
			for _, o := range part {
				isOf[other.key+o.Name+" "+o.Marker] = other != h && o.Marker != "" && o.Marker != noVersion && !isGivenUp([]*shelf{h}, other.key+o.Name)
			}
		}
	}
	isAgain := h.begun
	h.isBack = false
	m.mu.Lock()
	m.isUnclear = m.isUnclear && isAgain
	m.mu.Unlock()
	givesUp := m.rand.IntN(4) == 0
	err := m.until("delete "+h.key, func(ctx context.Context) error {
		err := m.call(ctx, h)
		if err != nil && h.begun && givesUp { // like the queue after its last attempt, also if a request can still arrive
			return wire.Errorf(wire.CodeRemoteDenied, "%w", err)
		}
		return err
	})
	m.say("the entry of %s has %+v", h.key, h.parts)
	m.mu.Lock()
	defer m.mu.Unlock()
	has := map[string]bool{}
	if isRefused := errors.As(err, new(refusal)); !isRefused {
		for _, part := range h.parts {
			for _, o := range part {
				if o.Version == "" {
					continue
				}
				for _, v := range m.server.Versions()[h.key+o.Name] {
					has[v.Content] = has[v.Content] || v.ID == o.Version
				}
			}
		}
		m.entries = append(m.entries, h)
		m.failed[h] = err != nil && wire.CodeOf(err) != wire.CodeChanged // after that, the queue begins with a new one
	}
	for _, part := range h.parts {
		for _, o := range part {
			if isOf[h.key+o.Name+" "+o.Marker] {
				m.Errorf("%s has the marker %s of another entry", h.key+o.Name, o.Marker)
			}
			if o.Marker == "" && o.Parts == isOpen && !isFolderMark(o) && !isAgain && !m.isUnclear && !m.isSilent {
				m.Errorf("nobody has written down that nothing has happened to %s", h.key+o.Name)
			}
		}
	}
	after := m.server.Objects()
	for key, content := range before {
		if _, isThere := after[key]; !isThere && !m.touched[key] && content != "" && !has[content] && !m.canVanish(key) {
			m.Errorf("%s with %s is hidden, and no entry has it", key, content)
		}
	}
	for key := range before {
		if !strings.HasPrefix(key+"/", h.key+"/") && after[key] != before[key] && !m.touched[key] && !m.canVanish(key) {
			m.Errorf("%s was deleted with %s", key, h.key)
		}
	}
	if err == nil && !isAgain { // another try leaves what is newer than the first one
		for key := range before {
			if _, isThere := after[key]; isThere && strings.HasPrefix(key, h.key) && !m.touched[key] && strings.HasPrefix(key+"/", h.key+"/") {
				m.Errorf("%s is still there", key)
			}
		}
	}
}

func (m *versionsModel) putBack(n int) {
	h := m.entries[n]
	h.isBack, h.begun = true, false
	before, versions := m.server.Objects(), m.server.Versions()
	err := m.until("put back "+h.key, func(ctx context.Context) error { return m.call(ctx, h) })
	// Nobody waits for a late request to take a marker away. If it came after the next erase of what is above that marker, an
	// old version could be seen again.
	m.server.Deliver()
	if err != nil {
		if errors.As(err, new(refusal)) && wire.CodeOf(err) != wire.CodePathNotFound && wire.CodeOf(err) != wire.CodeRemoteDenied {
			m.Errorf("got %v", err)
		}
		return
	}
	m.entries = slices.Delete(m.entries, n, n+1)
	m.mu.Lock()
	defer m.mu.Unlock()
	after := m.server.Objects()
	m.look()
	for key, content := range before {
		if after[key] != content && !m.touched[key] && !m.canVanish(key) {
			m.Errorf("%s had %q and has %q now", key, content, after[key])
		}
	}
	for _, part := range h.parts {
		for _, o := range part {
			key := h.key + o.Name
			if _, isThere := after[key]; isFolderMark(o) && !isThere && !m.touched[key] && !m.canVanish(key) {
				m.Errorf("%s has not come back", key)
			}
			// Without a marker above it, somebody has brought it back before, and then perhaps written it anew. If the deletion
			// was given up, that can also have been before the next one, of somebody else. And its marker can hide something newer.
			all := versions[key]
			n := slices.IndexFunc(all, func(v s3test.Version) bool { return v.ID == o.Version })
			if at := slices.IndexFunc(all, func(v s3test.Version) bool { return v.IsMarker && v.ID == o.Marker }); at >= 0 && at+1 < n && !all[at+1].IsMarker {
				if n = at + 1; m.touched[key] { // once the marker is gone, nobody knows any more that this was below it
					continue
				}
			}
			if n < 1 || m.canVanish(key) || !all[n-1].IsMarker && !all[0].IsMarker || o.Marker == "" && (m.touched[key] || !all[n-1].IsMarker) {
				continue
			}
			isGone := !slices.ContainsFunc(m.server.Versions()[key], func(v s3test.Version) bool { return v.ID == all[n].ID }) // by a rule
			if content := all[n].Content; content != "" && !m.shown[content] && !isGone {
				m.Errorf("%s with %s has not come back", key, content)
			}
		}
	}
}

func (m *versionsModel) erase() {
	chosen := []*shelf{}
	for _, h := range m.entries {
		if m.rand.IntN(2) == 0 && !slices.ContainsFunc(chosen, func(other *shelf) bool { return other.key == h.key }) {
			chosen = append(chosen, h)
		}
	}
	m.mu.Lock()
	m.erasing, m.expected = chosen, m.server.Objects()
	m.mu.Unlock()
	isAsked := false
	things := map[string]*shelf{}
	for _, h := range chosen {
		things[nameOf(h.key)] = h
	}
	_ = m.until("erase", func(ctx context.Context) error {
		e := queue.Erase{Ask: isAsked}
		for _, h := range things {
			if h.counted.Kind == "" {
				m.Error("an entry has begun without a kind")
			}
			e.Things = append(e.Things, h.fromShelf())
		}
		if len(things) == 0 {
			return nil
		}
		n, err := eraseIn(ctx, m, m.to, m.server, m.files, e)
		for name, why := range n.ended {
			h := things[name]
			m.say("%s has ended, asked: %t: %v", name, isAsked, why)
			if why == nil || wire.CodeOf(why) == wire.CodePathNotFound {
				m.entries = slices.DeleteFunc(m.entries, func(other *shelf) bool { return other == h })
				delete(things, name)
			} else if code := wire.CodeOf(why); code == wire.CodeRemoteDenied || code == wire.CodeChanged {
				delete(things, name)
			}
		}
		isAsked = err != nil && (!isAsked || errors.Is(err, queue.ErrAtWork))
		if err == nil && len(things) > 0 {
			err = errors.New("not all of them have ended")
		}
		return err
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.erasing, m.hasSeen = nil, false
	m.server.Deliver()
	got := m.server.Objects()
	maps.DeleteFunc(m.expected, func(key, _ string) bool {
		// Where the server does not look which one it deletes, that can also be a newer one, after the old one was erased.
		_, isThere := got[key]
		return !isThere && (m.canVanish(key) || m.ignores && isGivenUp(chosen, key))
	})
	if !maps.Equal(got, m.expected) {
		m.Errorf("an erase has changed what can be seen from %q to %q", m.expected, got)
	}
}
