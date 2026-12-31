package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestSendModel has programs that save, delete and rename in a volume, and a second computer that does the same at the server, with calls that
// fail, an outage now and then, and an engine that crashes. Afterwards everything that a program has closed is at the server or in the
// list, unless the program itself has written over it or deleted it, and no version of the second computer is gone that it has not taken
// away itself. And nothing of it was replaced or deleted that no program had seen.
//
// After a change, more runs without the race detector are quick: FILEBRIDGE_MODEL_RUNS=2000.
func TestSendModel(t *testing.T) {
	t.Parallel()
	runSendModel(t, func(t *testing.T) *programs { return withPrograms(t) })
}

// The same in a volume of a connection that is built on the one to the server.
func TestSendModelThroughLenses(t *testing.T) {
	t.Parallel()
	runSendModel(t, func(t *testing.T) *programs {
		b, _ := withLenses(t, []string{here, there, wire.SpoolID}, "deep alias c_1:", "twin alias deep:")
		return programsOn(b, "twin")
	})
}

func runSendModel(t *testing.T, programs func(t *testing.T) *programs) {
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "24"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newSendModel(t, programs(t), seed)
				defer m.pausesAtRandom(uint64(seed))()
				m.run()
			})
		})
	}
}

type sendModel struct {
	*programs
	random *rand.Rand
	luck   *rand.Rand // for the calls to the server; guarded by files.mu
	bad    float64    // how often a call fails
	number int
	log    []string
	// theirs are the contents that the second computer has saved, and ours those of the programs. Those that were taken away by the one
	// who had saved them, or by somebody who has seen them, are in neither.
	theirs, ours map[string]bool
	seen         map[string]bool          // the contents that a program has opened or seen in a list
	goesAlong    map[string]bool          // see lateAt
	bases        map[string]*changes.Base // what a program knows of a path
	things       map[string]changes.Thing // the same, for a deletion or a rename, and the contents at that time
	texts        map[string]string
	// lateAt is until when the server can still do a rename that it was asked for, and lateReplace the same for all files that are
	// replaced. What the other computer saves there until then goes along, and nobody can prevent that: it is in the trash, and the
	// program has got an error. Guarded by files.mu.
	lateAt      map[string]time.Time
	lateReplace time.Time
}

var modelPaths = []string{"docs/a", "docs/b", "docs/c", "sub/a", "sub/b"}

func newSendModel(t *testing.T, p *programs, seed uint64) *sendModel {
	m := &sendModel{programs: p, random: rand.New(rand.NewPCG(seed, 1)), luck: rand.New(rand.NewPCG(seed, 2)),
		theirs: map[string]bool{}, ours: map[string]bool{}, seen: map[string]bool{}, goesAlong: map[string]bool{}, bases: map[string]*changes.Base{}, things: map[string]changes.Thing{}, texts: map[string]string{}, lateAt: map[string]time.Time{}}
	m.put(there, "docs/", "")
	m.put(there, "sub/", "")
	m.put(there, "docs/z", "always beside")
	m.put(there, "sub/z", "always beside")
	m.files.set(func() {
		m.files.hook = func(ctx context.Context, call string) error {
			m.files.mu.Lock()
			defer m.files.mu.Unlock()
			if strings.HasPrefix(call, "upload c_1") && m.luck.IntN(3) == 0 { // so that somebody can do something meanwhile
				pause := time.Duration(m.luck.IntN(20)) * time.Second
				m.files.mu.Unlock()
				select {
				case <-time.After(pause):
				case <-ctx.Done():
				}
				m.files.mu.Lock()
			}
			if m.luck.Float64() >= m.bad {
				return nil
			}
			return []error{errBadLuck, errTimeout, errUnreachable}[m.luck.IntN(3)]
		}
	})
	return m
}

func (m *sendModel) say(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.log = append(m.log, time.Now().Format("15:04:05 ")+fmt.Sprintf(format, args...))
}

// isOver says that whoever has saved a content, or has seen it, has taken it away.
func (m *sendModel) isOver(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ours, text)
	delete(m.theirs, text)
}

// looks returns what a program wants to delete or to rename. It can have looked some time ago, and then text is what it has seen.
func (m *sendModel) looks(path string) (w changes.Thing, text string) {
	// If the change has begun with a file of somebody else, a program means that at least, see thingAt in internal/volume.
	c, _ := m.at(path)
	hasTheirs := c.Base != nil && c.Base.Version == 0
	if old, isThere := m.things[path]; isThere && m.random.IntN(3) == 0 && !(old.Seen == nil && hasTheirs) {
		w = m.thing(path)
		w.Seen, w.Sent = old.Seen, old.Sent
		return w, m.texts[path]
	}
	w, text = m.thing(path), m.contentAt(path)
	m.things[path], m.texts[path], m.seen[text] = w, text, true
	return w, text
}

// meanwhile lets the other computer do something while a program waits.
func (m *sendModel) meanwhile(path string) {
	if m.random.IntN(3) > 0 {
		return
	}
	text, isDeletion := m.next("s"), m.random.IntN(3) == 0
	time.AfterFunc(time.Duration(m.random.IntN(3000))*time.Millisecond, func() {
		if isDeletion {
			m.otherDeletes(path)
		} else {
			m.otherSaves(path, text)
		}
	})
}

func (m *sendModel) next(who string) string {
	m.number++
	return fmt.Sprint(who, 100+m.number)
}

func (m *sendModel) run() {
	defer func() {
		if m.t.Failed() {
			m.t.Logf("what has happened:\n%s", strings.Join(m.log, "\n"))
		}
	}()
	m.files.set(func() {
		v := m.files.servers[there]
		if v.timeStep = []time.Duration{time.Nanosecond, time.Second}[m.random.IntN(2)]; m.random.IntN(3) == 0 { // like FTP
			v.noHas, v.vague, v.names, m.ignoresCase = true, true, Names{IgnoreCase: true, CaseUnknown: true, HidesLinks: true}, true
		}
		m.say("the server keeps %v, and is like FTP: %v", v.timeStep, v.vague)
		m.bad = []float64{0, 0.03, 0.15}[m.random.IntN(3)]
		if m.random.IntN(3) == 0 {
			m.files.late = func(one Move) time.Duration {
				late := time.Duration(max(0, m.luck.IntN(120)-60)) * time.Second
				m.lateAt[one.From] = time.Now().Add(late)
				return late
			}
			m.files.servers[there].lateStep = func(string) time.Duration {
				late := time.Duration(max(0, m.luck.IntN(90)-60)) * time.Second
				if until := time.Now().Add(late); until.After(m.lateReplace) {
					m.lateReplace = until
				}
				return late
			}
		}
	})
	for range 40 {
		path := modelPaths[m.random.IntN(len(modelPaths))]
		switch m.random.IntN(13) {
		case 0, 1, 2, 3:
			m.programSaves(path)
		case 4:
			m.bases[path] = m.now(path)
			m.say("a program reads %s", path)
		case 5, 6:
			m.programDeletes(path)
		case 7, 8:
			m.programRenames(path, modelPaths[m.random.IntN(len(modelPaths))])
		case 9, 10:
			m.otherSaves(path, m.next("s"))
		case 11:
			m.otherDeletes(path)
		case 12:
			switch m.random.IntN(4) {
			case 0:
				m.say("the engine crashes")
				m.crashes()
			case 1:
				m.say("the engine ends, and starts again")
				m.close()
				m.programs.bench.open()
				m.follow()
			case 2:
				m.say("an outage")
				m.files.set(func() { m.files.servers[there].down = errUnreachable })
			default:
				m.say("the server is there")
				m.files.set(func() { m.files.servers[there].down = nil })
			}
		}
		time.Sleep(time.Duration(m.random.ExpFloat64() * float64([]time.Duration{time.Second, 10 * time.Second, 3 * time.Minute}[m.random.IntN(3)])))
	}
	m.files.set(func() {
		m.files.servers[there].down, m.files.servers[there].lateStep, m.bad, m.files.late = nil, nil, 0, nil
	})
	time.Sleep(6 * time.Hour)
	m.say("the end: %q", m.list())
	m.check()
}

// now is the base of a program that opens a file, as the core of the volumes finds it.
func (m *sendModel) now(path string) *changes.Base {
	base := m.base(path)
	m.seen[m.contentAt(path)] = true
	if base != nil { // a later version can have the same time
		m.files.set(func() {
			step := m.files.servers[there].timeStep
			base.MTime = new(base.MTime.Truncate(step))
			base.IsWeak = time.Since(*base.MTime) < 2*step
		})
	}
	if base != nil && m.random.IntN(2) == 0 { // it has read all of it
		base.SHA256 = m.contentAt(path)
	}
	return base
}

func (m *sendModel) at(path string) (c changes.Change, isThere bool) {
	m.t.Helper()
	m.do(func(tx *sql.Tx) (err error) {
		c, isThere, err = changes.At(tx, at(m.in, path))
		return err
	})
	return c, isThere
}

// inSpool is the content of a version.
func (m *sendModel) inSpool(version int64) (text string) {
	m.files.set(func() {
		if d := m.files.servers[wire.SpoolID].files[strconv.FormatInt(version, 10)]; d != nil {
			text = d.text
		}
	})
	return text
}

// isYoung reports whether a version was closed only a moment ago.
func (m *sendModel) isYoung(version int64) (is bool) {
	m.t.Helper()
	m.do(func(tx *sql.Tx) error {
		v, err := changes.VersionOf(tx, version)
		is = err == nil && time.Since(*v.ClosedAt) < changes.Settle
		return err
	})
	return is
}

func (m *sendModel) programSaves(path string) {
	if _, knows := m.bases[path]; !knows || m.random.IntN(2) == 0 {
		m.bases[path] = m.now(path)
	}
	c, isThere := m.at(path)
	if !isThere {
		var err error
		m.do(func(tx *sql.Tx) error { err = m.steps.Busy(tx, at(m.in, path), true); return nil })
		if err != nil {
			m.say("a program cannot write to %s: %v", path, err)
			return
		}
	}
	text := m.next("p")
	// What waits is written over by whoever has seen it.
	if c.Whole != 0 {
		m.isOver(m.inSpool(c.Whole))
	}
	var neighbours []string
	folder, _ := split(path)
	m.files.set(func() {
		for other := range m.files.servers[there].files {
			if dir, name := split(other); dir == folder && other != path && !strings.HasPrefix(name, "fb-") && len(neighbours) < 3 {
				neighbours = append(neighbours, name)
			}
		}
	})
	m.mu.Lock()
	m.ours[text], m.seen[text] = true, true
	m.mu.Unlock()
	m.say("a program saves %s in %s, after %+v", text, path, m.bases[path])
	change := m.save(path, text, m.bases[path], neighbours...)
	if c, isThere := m.at(path); isThere && c.N == change && c.Whole != 0 {
		m.bases[path] = &changes.Base{Version: c.Whole}
	}
}

// contentAt returns what the server has at a path.
func (m *sendModel) contentAt(path string) (text string) {
	m.files.set(func() {
		if d := m.files.servers[there].files[path]; d != nil {
			text = d.text
		}
	})
	return text
}

func (m *sendModel) programDeletes(path string) {
	w, seen := m.looks(path)
	c, isThere := m.at(path)
	if !isThere && w.Seen == nil {
		return
	}
	mayGo := "" // what was only there for a moment is gone
	if isThere && c.State == wire.ChangeSettling && m.isYoung(c.Whole) {
		mayGo = m.inSpool(c.Whole)
	}
	ctx, cancel := context.WithTimeout(m.t.Context(), time.Duration(1+m.random.IntN(40))*time.Second)
	defer cancel()
	m.meanwhile(path)
	err := m.steps.Trash(ctx, theVolume, w)
	m.say("a program deletes %s with %q at the server and change %d: %v", path, seen, w.Change, err)
	if err == nil {
		m.isOver(mayGo)
		if now := m.contentAt(path); now != "" && now == seen || strings.HasPrefix(now, "p") {
			m.t.Errorf("%s is still there after its deletion, with %s", path, now)
		}
		delete(m.bases, path)
	}
}

func (m *sendModel) programRenames(from, to string) {
	if from == to {
		return
	}
	w, seen := m.looks(from)
	c, isThere := m.at(from)
	if !isThere && w.Seen == nil {
		return
	}
	ctx, cancel := context.WithTimeout(m.t.Context(), time.Duration(1+m.random.IntN(40))*time.Second)
	defer cancel()
	var err error
	what := ""
	if isThere && c.Newest() != 0 && c.Base == nil { // only its row, as the core does it
		what = "what is only here, "
		over, isOver := m.at(to)
		mayGo := ""
		// It can be queued at once, if its change has waited for long.
		if isOver && (over.State == wire.ChangeSettling || over.State == wire.ChangeQueued) && m.isYoung(over.Whole) {
			mayGo = m.inSpool(over.Whole)
		}
		base := m.now(to)
		for range 2 {
			var gone []int64
			err = m.db.Write(ctx, func(tx *sql.Tx) (err error) {
				if err = m.steps.Busy(tx, at(m.in, to), true); err == nil {
					gone, err = changes.Rename(tx, c.N, changes.New{Volume: theVolume, At: at(m.in, to), IgnoreCase: m.ignoresCase, Base: base, Neighbours: []string{"z"}}, time.Now())
				}
				return err
			})
			if err == nil {
				m.dropFiles(gone)
				m.isOver(mayGo)
			}
			if !errors.Is(err, changes.ErrSending) {
				break
			}
			if err = m.steps.Stop(ctx, c.N); err != nil {
				break
			}
			err = changes.ErrSending
		}
	} else if w.Seen != nil {
		m.meanwhile([]string{from, to}[m.random.IntN(2)])
		err = m.steps.Move(ctx, theVolume, w, at(m.in, to))
		if now := m.contentAt(from); err == nil && now != "" && now == seen {
			m.t.Errorf("%s is still there after its rename", from)
		}
	} else {
		return
	}
	m.say("a program renames %s%s to %s: %v", what, from, to, err)
	if err == nil {
		m.bases[to] = m.bases[from]
		delete(m.bases, from)
	}
}

func (m *sendModel) otherSaves(path, text string) {
	over, isLate := "", false
	m.files.set(func() {
		isLate = !time.Now().After(m.lateAt[path]) || !time.Now().After(m.lateReplace)
		v := m.files.servers[there]
		if d := v.files[path]; d != nil {
			over = d.text
		}
		v.files[path] = &data{text: text, mtime: time.Now().Truncate(v.timeStep)}
	})
	m.isOver(over) // it has seen that
	m.mu.Lock()
	m.theirs[text] = true
	if isLate {
		m.goesAlong[text] = true
	}
	m.mu.Unlock()
	m.say("the other computer saves %s in %s, over %q", text, path, over)
}

func (m *sendModel) otherDeletes(path string) {
	over := m.contentAt(path)
	m.files.set(func() { delete(m.files.servers[there].files, path) })
	m.isOver(over)
	m.say("the other computer deletes %s with %q", path, over)
}

// check looks for every content.
func (m *sendModel) check() {
	m.t.Helper()
	found := map[string]int{}
	m.files.set(func() {
		for path, d := range m.files.servers[there].files {
			found[d.text]++
			if isInTrash(path) && strings.HasPrefix(d.text, "s") && !m.seen[d.text] && !m.goesAlong[d.text] {
				m.t.Errorf("%s is in the trash, and no program had seen it: %s", d.text, path)
			}
		}
	})
	all, err := m.List(m.t.Context())
	if err != nil {
		m.t.Fatal(err)
	}
	told := ""
	for _, t := range all {
		told += strings.Join(t.Warnings, "\n")
	}
	m.files.set(func() { // if the server has refused again and again to delete something, the user has read that
		for path := range m.files.servers[there].files {
			if id, isPartial := partialID(path); isPartial && strings.Contains(told, id) {
				delete(m.files.servers[there].files, path)
			}
		}
	})
	var waiting []changes.Change
	m.do(func(tx *sql.Tx) (err error) { waiting, err = changes.All(tx); return err })
	for _, c := range waiting {
		if c.Whole != 0 {
			found[m.inSpool(c.Whole)]++
		}
		if c.State == wire.ChangeSettling || c.State == wire.ChangeOpen {
			m.t.Errorf("the change of %s is still %s", c.At.Path, c.State)
		}
	}
	for _, some := range []map[string]bool{m.theirs, m.ours} {
		for text := range some {
			if found[text] == 0 {
				m.t.Errorf("%s is lost", text)
			}
		}
	}
	for text, n := range found {
		if n > 1 && text != "always beside" {
			m.t.Logf("%s is there %d times", text, n)
		}
	}
	if m.count("SELECT count(*) FROM uploads") != 0 {
		m.t.Error("an upload is left")
	}
	if n := m.count("SELECT count(*) FROM transfers WHERE state = 'active'"); n != 0 && !slices.ContainsFunc(m.list(), func(line string) bool { return strings.Contains(line, "waits") }) {
		m.t.Errorf("%d transfers are active: %q", n, m.list())
	}
	m.tidyAtLast(m.t)
}
