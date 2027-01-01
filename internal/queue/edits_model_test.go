package queue

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestEditModel has somebody who saves in files that are open in programs, in all ways in which programs do that, another computer that saves, deletes and
// renames the same files at the server, calls that fail, outages, a full disk, and an engine that ends at any moment. A person answers each question in
// some way, or not for a while. What has to be true:
//
//   - At the end, the server has what each copy has, as a plain disk would.
//   - Nothing of the other computer is gone that it has not taken away itself, and it was only replaced if the person has seen it.
//   - Nothing that somebody has saved in a copy is gone, unless the next save was written over it.
//   - The server never has a part of a save, or a mix of two.
//   - When an edit says that all is at the server, it is.
//
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestEditModel(t *testing.T) {
	t.Parallel()
	number := func(name, usual string) uint64 {
		n, err := strconv.ParseUint(cmp.Or(os.Getenv(name), usual), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := number("FILEBRIDGE_MODEL_FIRST", "0")
	for seed := first; seed < first+number("FILEBRIDGE_MODEL_RUNS", "24"); seed++ {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := &editModel{editBench: newEditBench(t), random: rand.New(rand.NewPCG(seed, 1)), luck: rand.New(rand.NewPCG(seed, 2)), all: map[string]bool{}, theirs: map[string]bool{},
					seen: map[string]bool{}, had: map[string]bool{}, copies: map[string]*modelCopy{}, safe: map[string]string{}}
				m.run()
			})
		})
	}
}

type editModel struct {
	*editBench
	random *rand.Rand
	luck   *rand.Rand // for the calls; guarded by files.mu
	bad    float64    // how often a call fails; the same
	texts  int
	log    []string

	all    map[string]bool // every content that somebody has saved as a whole
	theirs map[string]bool // those of the other computer that it has not taken away
	seen   map[string]bool // those that the person knows
	had    map[string]bool // what the server has had; guarded by files.mu
	copies map[string]*modelCopy
	safe   map[string]string // contents of copies that were put aside, kept here, or sent, and why they have to be somewhere
}

type modelCopy struct {
	id, file string
	text     string    // the last save
	at       time.Time // of that
}

var editPaths = []string{"d/a", "d/b"}

func (m *editModel) say(format string, args ...any) {
	m.log = append(m.log, time.Now().Format("15:04:05.0 ")+fmt.Sprintf(format, args...))
}

func (m *editModel) next(who string) string {
	m.texts++
	text := strings.Repeat(fmt.Sprintf("%s%03d ", who, m.texts), 1+m.random.IntN(4))
	m.all[text] = true
	return text
}

func (m *editModel) run() {
	defer func() {
		if m.t.Failed() {
			m.t.Logf("what has happened:\n%s", strings.Join(m.log, "\n"))
		}
	}()
	for _, path := range editPaths {
		text := m.next("o")
		m.put(there, path, text)
		m.theirs[text] = true
	}
	m.put(there, "d/z", "always beside")
	m.all["always beside"] = true
	m.files.set(func() {
		m.files.hook = func(ctx context.Context, call string) error {
			m.files.mu.Lock()
			defer m.files.mu.Unlock()
			m.notes()
			if strings.HasPrefix(call, "after ") || !strings.Contains(call, there) || m.luck.Float64() >= m.bad {
				return nil
			}
			return []error{errBadLuck, errTimeout, errUnreachable}[m.luck.IntN(3)]
		}
	})
	isFull, isAway := false, false
	for range 50 {
		switch n := m.random.IntN(32); {
		case n < 9:
			m.saves()
		case n < 13:
			m.otherDoes()
		case n < 15:
			m.meanwhile()
		case n < 19:
			m.answersOne(false)
		case n < 21:
			m.opensOne()
		case n < 22:
			m.endsOne()
		case n < 24:
			m.say("the engine ends")
			m.crashes()
		case n < 25:
			m.say("the engine ends for a while")
			m.stops()
			for range m.random.IntN(3) {
				m.saves()
			}
			m.starts()
		case n < 27:
			isAway = !isAway
			m.say("the server is away: %v", isAway)
			m.files.set(func() {
				if m.files.servers[there].down = nil; isAway {
					m.files.servers[there].down = errUnreachable
				}
			})
		case n < 28:
			isFull = !isFull
			m.say("the disk is full: %v", isFull)
			m.spool.Set(func(s *testspool.Spool) {
				if s.Most, s.Fail = 0, nil; isFull && m.random.IntN(2) == 0 {
					s.Most = 10
				} else if isFull {
					s.Fail = func(call string, n int64) error {
						if n%3 == 0 && (call == "make" || call == "sync") {
							return errBadLuck
						}
						return nil
					}
				}
			})
		case n < 30:
			m.harms()
		default:
			m.files.set(func() { m.bad = []float64{0, 0, 0.1, 0.4}[m.luck.IntN(4)] })
		}
		time.Sleep([]time.Duration{0, time.Second, 5 * time.Second, 40 * time.Second}[m.random.IntN(4)] + time.Duration(m.random.IntN(1000))*time.Millisecond)
		m.checks()
	}
	m.say("all is well again")
	m.files.set(func() { m.files.servers[there].down, m.bad = nil, 0 })
	m.spool.Set(func(s *testspool.Spool) { s.Most, s.Fail = 0, nil })
	for _, name := range slices.Sorted(maps.Keys(m.copies)) { // what the other computer has done since the last save stays otherwise
		c := m.copies[name]
		c.text, c.at = m.next("m"), time.Now()
		m.say("the last save %q in %s", c.text, c.id)
		m.writes(c.file, c.text)
	}
	for range 60 {
		time.Sleep(time.Minute)
		if m.answersOne(true) {
			continue
		}
		if !slices.ContainsFunc(slices.Collect(maps.Values(m.copies)), func(c *modelCopy) bool { return m.view(c).State != wire.EditOpen }) {
			break
		}
	}
	m.checks()
	files, _ := m.server()
	for _, c := range m.copies {
		e := m.view(c)
		if e.State != wire.EditOpen || files[e.Path] != c.text {
			m.t.Errorf("at the end, the server has %q at %s and the copy %q: %+v %+v", files[e.Path], e.Path, c.text, e, e.Reason)
		}
	}
	m.accounts()
}

// notes remembers what the server has now. The caller holds files.mu.
func (m *editModel) notes() {
	for path, d := range m.files.servers[there].files {
		if !randomName.MatchString(path) { // a copy that is not whole yet
			m.had[d.text] = true
		}
	}
}

func (m *editModel) view(c *modelCopy) wire.Edit {
	m.t.Helper()
	e, err := m.edits.Get(m.t.Context(), c.id)
	if err != nil {
		m.t.Fatalf("the edit %s: %v", c.id, err)
	}
	return e
}

// one returns an edit whose copy is here.
func (m *editModel) one() *modelCopy {
	if len(m.copies) == 0 {
		return nil
	}
	all := slices.Sorted(maps.Keys(m.copies))
	return m.copies[all[m.random.IntN(len(all))]]
}

func (m *editModel) opensOne() {
	path := editPaths[m.random.IntN(len(editPaths))]
	for name, c := range m.copies { // one that goes on with another name is another file
		if m.edits == nil || m.view(c).Path == path || strings.HasPrefix(name, path) {
			return
		}
	}
	m.opensPath(path)
}

func (m *editModel) opensPath(path string) {
	e, _, err := m.edits.Create(m.t.Context(), wire.NewEdit{Connection: there, Path: path}, nil)
	if err != nil {
		m.say("open %s: %v", path, err)
		return
	}
	m.arrives(path, e)
}

func (m *editModel) arrives(path string, e wire.Edit) {
	for began := time.Now(); e.File == ""; time.Sleep(time.Second) {
		var err error
		if e, err = m.edits.Get(m.t.Context(), e.ID); err != nil {
			m.t.Fatal(err)
		}
		if e.State == wire.EditAsks || time.Since(began) > time.Minute {
			// The model can fail a server call or fill the spool, but the folder for copies must work.
			if e.Reason != nil && e.Reason.Code == wire.CodeCannotWrite {
				m.t.Fatalf("cannot fetch %s into the edit folder: %+v", path, e.Reason)
			}
			m.say("open %s: not fetched: %+v", path, e.Reason)
			if _, err := m.edits.End(m.t.Context(), e.ID, nil); err != nil && e.File == "" {
				if now, getErr := m.edits.Get(m.t.Context(), e.ID); getErr != nil || now.File == "" { // or it has come in this moment
					m.t.Errorf("a copy that is not here cannot be given up: %v", err)
				}
			}
			return
		}
	}
	text, err := os.ReadFile(e.File)
	if err != nil || !m.all[string(text)] {
		m.t.Errorf("the copy of %s has %q, %v", path, text, err)
	}
	m.seen[string(text)] = true
	m.copies[path+" "+e.ID] = &modelCopy{id: e.ID, file: e.File, text: string(text), at: time.Now()}
	m.say("open %s: %q as %s", path, text, e.ID)
}

func (m *editModel) saves() {
	if c := m.one(); c != nil {
		m.savesIn(c)
	}
}

func (m *editModel) savesIn(c *modelCopy) {
	text := m.next("m")
	if m.random.IntN(6) == 0 {
		text = c.text // without a change
	}
	way := slices.Sorted(maps.Keys(editorWays))[m.random.IntN(len(editorWays))]
	if _, err := os.Lstat(c.file); err != nil {
		way = "in place" // most of the others begin with the file that was there
	}
	m.say("save %q in %s, %s", text, c.id, way)
	if err := editorWays[way](c.file, text); err != nil {
		m.t.Fatal(err)
	}
	c.text, c.at = text, time.Now()
}

// harms empties a copy whose last save is at the server, or takes it away. Nobody has saved that, so the last save still counts.
func (m *editModel) harms() {
	c := m.one()
	if c == nil {
		return
	}
	had := false
	m.files.set(func() { had = m.had[c.text] })
	if text, err := os.ReadFile(c.file); err != nil || string(text) != c.text || !had || m.view(c).State != wire.EditOpen {
		return
	}
	harm, what := func() error { return os.Truncate(c.file, 0) }, "empty"
	if m.random.IntN(2) == 0 {
		harm, what = func() error { return os.Remove(c.file) }, "gone"
	}
	m.say("the copy of %s is %s", c.id, what)
	if err := harm(); err != nil {
		m.t.Fatal(err)
	}
	for began := time.Now(); m.view(c).State != wire.EditAsks && time.Since(began) < 20*time.Second; {
		time.Sleep(time.Second)
	}
	if m.random.IntN(2) == 0 { // the program is faster than the person
		m.savesIn(c)
	}
	m.answersOne(false)
}

// otherDoes is the other computer. What it takes away itself does not count any more.
func (m *editModel) otherDoes() {
	path := editPaths[m.random.IntN(len(editPaths))]
	text, what := m.next("o"), m.random.IntN(5)
	m.files.set(func() {
		m.notes()
		v := m.files.servers[there]
		was := v.files[path]
		if was != nil && what < 4 {
			delete(m.theirs, was.text)
			delete(m.safe, was.text)
		}
		switch {
		case what == 0:
			delete(v.files, path)
		case what == 4 && was != nil:
			to := "d/moved" + strconv.Itoa(m.texts)
			v.files[to] = was
			delete(v.files, path)
		default:
			v.files[path] = &data{text: text, mtime: time.Now()}
			m.theirs[text] = true
		}
		m.notes()
	})
	m.say("the other computer: %s of %s, now %q", []string{"deletion", "save", "save", "save", "rename"}[what], path, text)
}

// meanwhile lets it do something during the next steps.
func (m *editModel) meanwhile() {
	path, text := editPaths[m.random.IntN(len(editPaths))], m.next("o")
	m.theirs[text] = true
	pause := time.Duration(m.random.IntN(6000)) * time.Millisecond
	m.say("the other computer saves %q as %s in %v", text, path, pause)
	done := make(chan string, 1)
	time.AfterFunc(pause, func() {
		m.files.set(func() {
			m.notes()
			over := ""
			if was := m.files.servers[there].files[path]; was != nil {
				over = was.text
			}
			m.files.servers[there].files[path] = &data{text: text, mtime: time.Now()}
			done <- over
		})
	})
	if c := m.one(); c != nil && m.edits != nil {
		m.saves()
	}
	over := <-done
	delete(m.theirs, over)
	delete(m.safe, over)
}

// answersOne answers a question. With isLast, it is always for what the copy has.
func (m *editModel) answersOne(isLast bool) bool {
	for _, name := range slices.Sorted(maps.Keys(m.copies)) {
		c := m.copies[name]
		e := m.view(c)
		if e.State != wire.EditAsks || !isLast && m.random.IntN(2) == 0 {
			continue
		}
		choices := slices.DeleteFunc(slices.Clone(e.Choices), func(one wire.EditChoice) bool {
			return isLast && one != wire.ChoiceMine && one != wire.ChoiceRetry && one != wire.ChoiceAgain
		})
		if len(choices) == 0 {
			return true // nobody knows yet what the server has
		}
		choice := choices[m.random.IntN(len(choices))]
		if choice == wire.ChoiceKeep || choice == wire.ChoiceStop {
			if choice == wire.ChoiceStop {
				return false
			}
			ended, err := m.edits.End(m.t.Context(), c.id, new(at(here, "")))
			m.say("keep %s: %+v, %v", c.id, ended, err)
			if err == nil {
				if text, err := os.ReadFile(ended.File); err != nil || string(text) != c.text {
					m.t.Errorf("kept %q, %v, want %q", text, err, c.text)
				}
				delete(m.copies, name)
			}
			return true
		}
		if e.Theirs != nil && choice == wire.ChoiceMine {
			m.files.set(func() {
				for _, d := range m.files.servers[there].files {
					if d.mtime.Equal(*e.Theirs.MTime) {
						m.seen[d.text] = true
					}
				}
			})
		}
		next, err := m.edits.Answer(m.t.Context(), c.id, wire.EditAnswer{Question: e.Question, Choice: choice, Seen: e.Theirs}, nil)
		m.say("answer %s of %s with %s: %v", e.Question, c.id, choice, err)
		if err != nil {
			if code := wire.CodeOf(err); code == wire.CodeInternal || code == "" {
				m.t.Errorf("the answer %s to %s: %v", choice, e.Question, err)
			}
			return true
		}
		if e.Question == wire.QuestionEmpty && choice == wire.ChoiceMine {
			text, err := os.ReadFile(c.file)
			if err != nil {
				m.t.Error(err)
			}
			c.text, c.at, m.all[string(text)] = string(text), time.Now(), true
		}
		if next.ID != c.id {
			m.files.set(func() {
				if e.Question != wire.QuestionChanged && !m.had[c.text] {
					m.t.Errorf("the copy with %q was deleted by the answer, and the server has never had it", c.text)
				}
			})
			if choice == wire.ChoiceTheirs && e.Question == wire.QuestionChanged {
				m.safe[c.text] = "it was put aside"
			}
			delete(m.copies, name)
			path, _, _ := strings.Cut(name, " ")
			m.arrives(path, next)
		}
		return true
	}
	return false
}

func (m *editModel) endsOne() {
	for name, c := range m.copies {
		e := m.view(c)
		_, err := m.edits.End(m.t.Context(), c.id, nil)
		m.say("the end of %s (%s): %v", c.id, e.State, err)
		if err == nil {
			m.files.set(func() {
				if !m.had[c.text] {
					m.t.Errorf("the copy with %q was deleted, and the server has never had it", c.text)
				}
			})
			if left, err := os.ReadDir(filepath.Dir(c.file)); err == nil && !isOnlyBackup(left) {
				m.t.Errorf("the folder of %s still has %v", c.id, left)
			}
			delete(m.copies, name)
		}
		return
	}
}

// checks looks for what has to be true at each moment.
func (m *editModel) checks() {
	m.files.set(func() {
		m.notes()
		for text := range m.had {
			if !m.all[text] {
				m.t.Errorf("the server has had %q, which nobody has saved", text)
				delete(m.had, text)
			}
		}
	})
	for _, c := range m.copies {
		e := m.view(c)
		if time.Since(c.at) < 20*time.Second {
			continue
		}
		had := false
		m.files.set(func() { had = m.had[c.text] })
		if e.State == wire.EditOpen && !had {
			m.t.Errorf("%s says that the server has everything, and it has never had %q", c.id, c.text)
		}
		if e.State == wire.EditOpen {
			m.safe[c.text] = "the edit has said that it is at the server"
			files, trash := m.server()
			if !slices.Contains(trash, c.text) && !slices.Contains(slices.Collect(maps.Values(files)), c.text) { // the other computer has written over it since
				delete(m.safe, c.text)
			}
		}
	}
}

// accounts asks where everything is.
func (m *editModel) accounts() {
	files, trash := m.server()
	all := slices.Concat(slices.Collect(maps.Values(files)), trash)
	for text := range m.theirs {
		if !slices.Contains(all, text) {
			m.t.Errorf("%q of the other computer is gone", text)
		}
	}
	for _, text := range trash {
		if strings.HasPrefix(text, "o") && !m.seen[text] {
			m.t.Errorf("%q of the other computer was replaced, and nobody here has seen it", text)
		}
	}
	waiting := map[string]bool{}
	err := m.db.Read(m.t.Context(), func(tx *sql.Tx) error {
		rows, err := changes.All(tx)
		for _, c := range rows {
			waiting[m.spool.Files()[c.Whole]] = true
		}
		return err
	})
	if err != nil {
		m.t.Error(err)
	}
	for text, why := range m.safe {
		if !slices.Contains(all, text) && !waiting[text] {
			m.t.Errorf("%q is gone, although %s", text, why)
		}
	}
	folders, err := os.ReadDir(m.folder)
	if err != nil && !os.IsNotExist(err) { // nothing was ever opened
		m.t.Error(err)
	}
	for _, folder := range folders {
		isOpen := slices.ContainsFunc(slices.Collect(maps.Values(m.copies)), func(c *modelCopy) bool { return c.id == folder.Name() })
		if left, err := os.ReadDir(filepath.Join(m.folder, folder.Name())); !isOpen && (err != nil || !isOnlyBackup(left)) {
			m.t.Errorf("the folder %s still has %v, %v", folder.Name(), left, err)
		}
	}
}

// isOnlyBackup reports whether nothing is left but what a program has put beside the copy, which nobody deletes.
func isOnlyBackup(left []os.DirEntry) bool {
	return len(left) > 0 && !slices.ContainsFunc(left, func(e os.DirEntry) bool { return !strings.HasSuffix(e.Name(), ".bak") })
}
