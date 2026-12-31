package nfsfront

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// server is one in memory, for the real core.
type server struct {
	volume.Files
	mu     sync.Mutex
	random *rand.Rand
	files  map[string]*saved
	down   bool
	ended  time.Time     // when it was last away or silent, or had a gap
	hangs  chan struct{} // closed when it answers again, or nil
	slow   time.Duration // for an answer at most
	gap    bool          // its lists have only some of the names, and say so
	opens  int
}

type saved struct {
	data   string
	mtime  *time.Time
	noSize bool
}

// answers waits for as long as the server needs.
func (s *server) answers(ctx context.Context) error {
	s.mu.Lock()
	down, hangs, pause := s.down, s.hangs, time.Duration(s.random.Int64N(int64(s.slow)))
	s.mu.Unlock()
	if down {
		return wire.Errorf(wire.CodeRemoteUnreachable, "nobody is there")
	}
	limit := time.NewTimer(30 * time.Second)
	defer limit.Stop()
	if hangs != nil {
		select {
		case <-hangs:
		case <-limit.C:
			return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
		case <-ctx.Done():
			return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
		}
	}
	time.Sleep(pause)
	return nil
}

func (s *server) entry(at string, isList bool) wire.Entry {
	f, size := s.files[at], int64(0)
	e := wire.Entry{Name: path.Base(at), Path: at, Kind: wire.File, MTime: f.mtime}
	if size = int64(len(f.data)); !f.noSize || !isList {
		e.Size = &size
	}
	return e
}

func (s *server) List(ctx context.Context, at wire.Location) (l wire.Listing, err error) {
	if err := s.answers(ctx); err != nil {
		return l, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.Path == "" {
		return wire.Listing{Entries: []wire.Entry{{Name: "docs", Path: "docs", Kind: wire.Folder}}}, nil
	}
	for name := range s.files {
		if s.gap && s.random.IntN(2) == 0 {
			continue
		}
		l.Entries = append(l.Entries, s.entry(name, true))
	}
	if s.gap {
		l.Lost = "something"
	}
	return l, nil
}

func (s *server) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	if err := s.answers(ctx); err != nil {
		return nil, wire.Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opens++
	f := s.files[at.Path]
	if f == nil {
		return nil, wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "it is gone")
	}
	now := s.entry(at.Path, false)
	if *now.Size != *seen.Size || now.MTime != nil && seen.MTime != nil && !now.MTime.Equal(*seen.MTime) {
		return nil, now, wire.Errorf(wire.CodeChanged, "it is another one")
	}
	return &stream{Reader: strings.NewReader(f.data[from:]), rests: make(chan struct{})}, now, nil
}

func (s *server) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	if err := s.answers(ctx); err != nil {
		return nil, wire.Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.files[at.Path]
	if f == nil {
		return nil, wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "it is gone")
	}
	return []byte(f.data), s.entry(at.Path, false), nil
}

func (s *server) Room(wire.Location) volume.Room {
	return volume.Room{Connection: "c_1", Streams: 8, Lists: 4}
}

type stream struct {
	io.Reader
	once  sync.Once
	rests chan struct{}
}

func (s *stream) Rest()                  { s.once.Do(func() { close(s.rests) }) }
func (s *stream) Rests() <-chan struct{} { return s.rests }
func (s *stream) Close() error           { s.Rest(); return nil }

// openGates let every call through, and give up after a while.
type openGates struct{}

func (openGates) Ask(ctx context.Context, _ wire.Location, call func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return call(limited)
}
func (openGates) Heard(wire.Location, error)            {}
func (openGates) Keep(wire.Location) func()             { return func() {} }
func (openGates) Shut(wire.Location) *wire.ErrorPayload { return nil }
func (openGates) Watch(func())                          {}

// version is a content that a file had for a while.
type version struct {
	data     string
	from, to time.Time // to is zero as long as it is the last one
	isThere  bool      // or the file was gone
}

// oldest is how old something can be that a program gets: the core remembers a list for up to two minutes, and the client what it has for a second.
const oldest = 2*time.Minute + 10*time.Second

// longer is how much more that is after a server was slow, silent or away: then the last list counts for whoever has the folder open.
const longer = silentFor + enteredFor

// TestModel lets programs read a folder while somebody changes it at the server, and while the server is slow, silent or away. There is one question: has
// each program got one version of the file from its start to its end, or an error?
//
// FILEBRIDGE_SEEDS=5000-6000 runs others than usual.
func TestModel(t *testing.T) {
	first, last := 0, 150
	if from, to, ok := strings.Cut(os.Getenv("FILEBRIDGE_SEEDS"), "-"); ok {
		first, _ = strconv.Atoi(from)
		last, _ = strconv.Atoi(to)
	}
	var reads, errs, looks int
	for seed := first; seed < last && !t.Failed(); seed++ {
		t.Run(strconv.Itoa(seed), inBubble(func(t *testing.T) {
			m := newModel(t, uint64(seed))
			m.run()
			reads, errs, looks = reads+m.reads, errs+m.errs, looks+m.lists
		}))
	}
	t.Logf("%d files were read, and %d reads and lists were errors; %d lists", reads, errs, looks)
	if last-first > 100 && errs > (reads+looks)/2 {
		t.Error("that says nothing")
	}
}

// weakFile has the same size in all its versions, and the server says no time. Nobody can promise that a program gets only one of them, but some seconds
// later it is the last one.
const weakFile = "without a time"

type model struct {
	*testing.T
	*server
	client *client
	mount  *mount

	names    []string
	versions map[string][]version
	number   int

	reads, errs, lists int
}

func newModel(t *testing.T, seed uint64) *model {
	random := rand.New(rand.NewPCG(seed, 1))
	slow := []time.Duration{time.Millisecond, 100 * time.Millisecond, 5 * time.Second, 12 * time.Second}
	s := &server{random: random, files: map[string]*saved{}, slow: slow[random.IntN(len(slow))]}
	m := &model{T: t, server: s, versions: map[string][]version{}}
	for i := range 6 {
		m.names = append(m.names, fmt.Sprint("file", i))
	}
	m.names = append(m.names, weakFile, "._file0", ".hidden")
	for _, name := range m.names {
		m.change(name)
	}
	common := volume.NewCommon(s, openGates{})
	t.Cleanup(common.Close)
	m.mount = mounted(t, volume.NewView(common, wire.Location{Connection: "c_1"}, Shown, func(string) {}))
	m.mount.atMost = 2 + random.IntN(20)
	m.client = newClient(m.mount.handler, m.mount.top)
	return m
}

// chance is true in one of n cases.
func (m *model) chance(n int) bool {
	m.server.mu.Lock()
	defer m.server.mu.Unlock()
	return m.random.IntN(n) == 0
}

func (m *model) upTo(most time.Duration) time.Duration {
	m.server.mu.Lock()
	defer m.server.mu.Unlock()
	return time.Duration(m.random.Int64N(int64(most)))
}

// change makes a new version of a file, or deletes it. Two versions differ in their size or their time, as far as the server says one.
func (m *model) change(name string) {
	m.server.mu.Lock()
	defer m.server.mu.Unlock()
	now := time.Now()
	all := m.versions[name]
	if len(all) > 0 {
		all[len(all)-1].to = now
	}
	at := "docs/" + name
	if name == weakFile {
		m.number++
		data := strings.Repeat(fmt.Sprintf("%05d,", m.number), 4)
		m.files[at] = &saved{data: data}
		m.versions[name] = append(all, version{data: data, from: now, isThere: true})
		return
	}
	if len(all) > 0 && m.random.IntN(6) == 0 {
		delete(m.files, at)
		m.versions[name] = append(all, version{from: now})
		return
	}
	m.number++
	word := fmt.Sprintf("%05d,", m.number)
	f := &saved{data: strings.Repeat(word, m.random.IntN(12))}
	switch at := now.Add(-time.Duration(m.random.IntN(3)) * time.Hour).Truncate(time.Second); m.random.IntN(6) {
	case 0: // it says no time, so the size has to be another one
		f.data = strings.Repeat(word, m.number%40)
	case 1:
		f.noSize, f.mtime = true, &at
	default:
		f.mtime = &at
		if old := m.files["docs/"+name]; old != nil && old.mtime != nil && old.mtime.Equal(at) && len(old.data) == len(f.data) {
			f.data += word
		}
	}
	for _, v := range all { // an old time and an old size can be back
		if v.isThere && len(v.data) == len(f.data) {
			f.data += word
		}
	}
	m.files[at] = f
	m.versions[name] = append(all, version{data: f.data, from: now, isThere: true})
}

func (m *model) run() {
	var all sync.WaitGroup
	end := time.Now().Add(20 * time.Minute)
	for range 3 {
		all.Go(func() {
			for time.Now().Before(end) {
				if m.chance(4) {
					m.list()
				} else {
					m.read(m.names[m.upTo(time.Duration(len(m.names)))])
				}
				time.Sleep(m.upTo(20 * time.Second))
			}
		})
	}
	all.Go(func() {
		for time.Now().Before(end) {
			m.change(m.names[m.upTo(time.Duration(len(m.names)))])
			time.Sleep(m.upTo(time.Minute))
		}
	})
	all.Go(func() {
		for time.Now().Before(end) {
			time.Sleep(m.upTo(5 * time.Minute))
			hasGap, isAway := m.chance(3), m.chance(2)
			silent := make(chan struct{})
			m.server.mu.Lock()
			switch {
			case hasGap:
				m.server.gap = true
			case isAway:
				m.server.down = true
			default:
				m.server.hangs = silent
			}
			m.server.mu.Unlock()
			time.Sleep(m.upTo(time.Minute))
			m.server.mu.Lock()
			m.server.gap, m.server.down, m.server.hangs, m.server.ended = false, false, nil, time.Now()
			m.server.mu.Unlock()
			close(silent)
		}
	})
	all.Wait()
	// When nothing has changed for a while, everybody gets what is there.
	time.Sleep(oldest)
	m.list() // which some names need, see isOfSystem
	for _, name := range m.names {
		last := m.versions[name][len(m.versions[name])-1]
		var got string
		var err error
		for range 3 { // a program can hear once that a file is another one
			if got, err = m.content(name, 0); err == nil || !last.isThere {
				break
			}
			time.Sleep(time.Second)
		}
		if (err == nil) != last.isThere || got != last.data {
			m.Errorf("at the end, %s has %q, %v, and at the server %q", name, got, err, last.data)
		}
	}
	m.list()
	synctest.Wait()
	m.client.mu.Lock()
	if m.client.late+m.client.odd > 0 {
		m.Errorf("%d calls had no answer in time, and %d answers would hide something", m.client.late, m.client.odd)
	}
	if n := len(m.client.unheard); n > 0 {
		m.Errorf("%d folders were open and had no list, so most programs take them for empty, first %v", n, m.client.unheard[0])
	}
	m.client.mu.Unlock()
	m.mount.handler.Close()
	time.Sleep(time.Hour)
	m.mount.mu.Lock()
	defer m.mount.mu.Unlock()
	if n := len(m.mount.works); n != 0 {
		m.Errorf("%d questions are left", n)
	}
}

// content reads a file from its start to its end, as a program does.
func (m *model) content(name string, pauses time.Duration) (string, error) {
	v, err := m.client.open("docs", name)
	if err != nil {
		return "", err
	}
	defer m.client.close(v)
	var all []byte
	for part := make([]byte, 5+m.upTo(30)); ; {
		n, err := m.client.read(v, part, uint64(len(all)))
		all = append(all, part[:n]...)
		if err != nil {
			return string(all), err
		}
		if n == 0 {
			return string(all), nil
		}
		if pauses > 0 && m.chance(2) {
			time.Sleep(m.upTo(pauses))
		}
	}
}

// since returns from when on something counts for a program that has begun then. The caller holds the lock of the server.
func (m *model) since(began time.Time) time.Time {
	s := m.server
	if s.down || s.hangs != nil || s.gap || s.slow > time.Second || !s.ended.IsZero() && began.Sub(s.ended) < oldest {
		return began.Add(-oldest - longer)
	}
	return began.Add(-oldest)
}

func (m *model) read(name string) {
	pauses := time.Second
	if m.chance(4) {
		pauses = time.Minute
	}
	began := time.Now()
	got, err := m.content(name, pauses)
	m.server.mu.Lock()
	defer m.server.mu.Unlock()
	m.reads++
	if err != nil {
		if m.errs++; !errors.As(err, new(nfs3.Status)) && err != errTimedOut {
			m.Error(err)
		}
		return
	}
	since := m.since(began)
	if name == weakFile {
		if len(got) != 24 || strings.Contains(got, "\x00") {
			m.Errorf("a program got %q of %s", got, name)
		}
		return
	}
	isRight := slices.ContainsFunc(m.versions[name], func(v version) bool { return v.isThere && v.data == got && (v.to.IsZero() || v.to.After(since)) })
	if !isRight {
		m.Errorf("after %v a program got %q of %s from %v on, without an error. It was:", time.Since(began), got, name, began.Format(time.TimeOnly))
		for _, v := range m.versions[name] {
			m.Logf("%q from %s to %s, %v", v.data, v.from.Format(time.TimeOnly), v.to.Format(time.TimeOnly), v.isThere)
		}
	}
}

// list looks whether a list has each file that was there all the time, and none that was gone all the time.
func (m *model) list() {
	most := 1000
	if m.chance(3) { // many programs stop in the middle, and what they have read stays with the client
		most = 1
	}
	began := time.Now()
	got, err := m.client.readDir("docs", most)
	m.server.mu.Lock()
	defer m.server.mu.Unlock()
	if m.lists++; err != nil {
		m.errs++
		return
	}
	since := m.since(began)
	for _, name := range m.names {
		was, wasNot := false, false
		for _, v := range m.versions[name] {
			if v.to.IsZero() || v.to.After(since) {
				was, wasNot = was || v.isThere, wasNot || !v.isThere
			}
		}
		if isThere := slices.Contains(got, name); most > 1 && !wasNot && !isThere || !was && isThere {
			m.Errorf("a list from %s on has %v, and %s: %+v", began.Format(time.TimeOnly), got, name, m.versions[name])
		}
	}
}

// A server that needs up to 12 seconds for each answer is slow, and not dead. Nobody gets an error.
func TestSlowServer(t *testing.T) {
	for seed := range uint64(30) {
		inBubble(func(t *testing.T) {
			at := time.Now().Add(-time.Hour - time.Second)
			s := &server{random: rand.New(rand.NewPCG(seed, 1)), slow: 12 * time.Second, files: map[string]*saved{
				"docs/film": {data: long(500), mtime: &at}, "docs/empty": {mtime: &at}, "docs/letter": {data: "a letter", mtime: &at, noSize: true},
				"docs/no time": {data: long(100)}, "docs/nothing": {mtime: &at, noSize: true},
			}}
			common := volume.NewCommon(s, openGates{})
			defer common.Close()
			m := mounted(t, volume.NewView(common, wire.Location{Connection: "c_1"}, Shown, func(string) {}))
			c := &model{T: t, server: s, client: newClient(m.handler, m.top)}
			for range 3 {
				if names, err := c.client.readDir("docs", 100); len(names) != 5 || err != nil {
					t.Errorf("seed %d: the list has %q, %v", seed, names, err)
				}
				for at, f := range s.files {
					if got, err := c.content(path.Base(at), 0); got != f.data || err != nil {
						t.Errorf("seed %d: %s has %q, %v", seed, at, got, err)
					}
				}
				time.Sleep(3 * time.Minute)
			}
			if c.client.late > 0 {
				t.Errorf("seed %d: %d calls had no answer in time", seed, c.client.late)
			}
		})(t)
	}
}

// With 17 reads at once in any order, the server gets one request for the whole film, and not one for each.
func TestFilmOverTheCore(t *testing.T) {
	inBubble(func(t *testing.T) {
		const parts = 60
		at := time.Now().Add(-time.Hour - time.Second)
		film := long(parts*mostRead - 5)
		s := &server{random: rand.New(rand.NewPCG(1, 1)), files: map[string]*saved{"docs/film": {data: film, mtime: &at}}, slow: 100 * time.Millisecond}
		common := volume.NewCommon(s, openGates{})
		defer common.Close()
		m := mounted(t, volume.NewView(common, wire.Location{Connection: "c_1"}, Shown, func(string) {}))
		h := m.must("docs/film").Handle
		got := make([]string, parts)
		var all sync.WaitGroup
		for from := 0; from < parts; from += 17 {
			for _, i := range rand.Perm(min(17, parts-from)) {
				all.Go(func() {
					var err error
					if got[from+i], err = m.read(h, uint64(from+i)*mostRead, mostRead); err != nil {
						t.Errorf("part %d: %v", from+i, err)
					}
				})
			}
			time.Sleep(gather)
		}
		all.Wait()
		if strings.Join(got, "") != film {
			t.Error("the content is another one")
		}
		if s.opens != 1 {
			t.Errorf("the server was asked for the file %d times", s.opens)
		}
	})(t)
}
