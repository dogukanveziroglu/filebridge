package queue

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestStoreModel makes random renames, moves, deletions, ways back and erases in an object store, with requests that fail,
// objects that nobody may delete, a bucket that begins and ends to keep versions, programs that write files, an engine that
// crashes, and a user who pauses, cancels, tries again and takes transfers off the list. No content is ever lost but what
// the user has chosen to delete for good, and everything that is in a trash or behind a marker is in the list, from where it
// comes back. And nothing has more than the list says. FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestStoreModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "12"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := first; seed < first+uint64(runs); seed++ {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newStoreModel(t, seed)
				defer m.pausesAtRandom(uint64(seed))()
				m.run()
			})
		})
	}
}

type storeModel struct {
	*bench
	v       *server
	random  *rand.Rand
	luck    *rand.Rand // for the requests; guarded by files.mu
	trouble bool
	texts   []string        // everything that somebody has written
	chosen  map[string]bool // what may be deleted for good
	ids     []string
	history []string
}

var storeNames = []string{"a", "b", "c", "d", "e", "k", "l"}

func newStoreModel(t *testing.T, seed uint64) *storeModel {
	m := &storeModel{bench: newBench(t), random: rand.New(rand.NewPCG(seed, 5)), luck: rand.New(rand.NewPCG(seed, 6)), trouble: true, chosen: map[string]bool{}}
	m.v = m.bucketed([]wire.Way{wire.WayCopy, wire.WayVersions}[seed%2])
	m.withRoom([]int64{3, 5, 500}[seed/2%3]) // nearly all have at least one object, so some have to wait
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	for _, path := range []string{"a", "b", "d/a", "d/b", "d/e/a", "d/e/c", "k/a", "k/l/m", "k/l/n", "k/l/o", "k/p"} {
		m.write(path)
	}
	m.files.hook = func(_ context.Context, call string) error {
		var pause time.Duration
		var err error
		m.files.set(func() {
			pause = time.Duration(m.luck.IntN(200)) * time.Millisecond
			name, _, _ := strings.Cut(call, " ")
			if m.trouble && !slices.Contains([]string{"after", "counted", "save", "seal", "warn"}, name) && m.luck.IntN(25) == 0 {
				code := []wire.Code{wire.CodeRemoteError, wire.CodeRemoteUnreachable, wire.CodeRemoteDenied, wire.CodeRemoteTimeout}[m.luck.IntN(4)]
				err = wire.Errorf(code, "the model says so")
				call += " fails: " + string(code)
			}
			m.history = append(m.history, time.Now().Format("04:05.000   ")+call)
		})
		time.Sleep(pause)
		return err
	}
	return m
}

func (m *storeModel) note(format string, args ...any) {
	m.files.set(func() { m.history = append(m.history, time.Now().Format("04:05.000 ")+fmt.Sprintf(format, args...)) })
}

// write makes a file with a content that nobody else has, if the name is free.
func (m *storeModel) write(path string) {
	m.files.set(func() {
		if len(m.v.objects(path, "")) == 0 {
			text := fmt.Sprintf("%d:%s", len(m.texts), path)
			m.v.put(path, text)
			m.texts = append(m.texts, text)
		}
	})
}

// some returns something that a user can see, a file or a folder.
func (m *storeModel) some() wire.Location {
	var all []string
	m.files.set(func() {
		for path := range m.v.files {
			for ; path != "" && !isInTrash(path); path, _ = split(path) {
				all = append(all, path)
			}
		}
	})
	slices.Sort(all)
	if all = slices.Compact(all); len(all) == 0 {
		return at(there, "nothing")
	}
	return at(there, all[m.random.IntN(len(all))])
}

// choose notes that everything of an entry may go for good.
func (m *storeModel) choose(e wire.TrashEntry) {
	err := m.db.Read(m.t.Context(), func(tx *sql.Tx) error {
		for part := 0; ; part++ {
			list, err := objectsOf(tx, e.ID, part)
			if err != nil || list == nil {
				return err
			}
			m.files.set(func() {
				for _, o := range list {
					m.chosen[o.Version] = true
				}
			})
		}
	})
	if err != nil {
		m.t.Fatal(err)
	}
	m.files.set(func() {
		for _, name := range m.v.objects(e.Place, "") {
			m.chosen[m.v.files[e.Place+name].text] = true
		}
	})
}

func (m *storeModel) step() {
	ctx := m.t.Context()
	did := func(what string, tr wire.Transfer, err error) {
		if err == nil && tr.ID != "" && !slices.Contains(m.ids, tr.ID) {
			m.ids = append(m.ids, tr.ID)
		}
		m.note("%s: %s %v, %v", what, tr.ID, tr.Sources, err)
		if code := wire.CodeOf(err); err != nil && code != wire.CodeInUse && code != wire.CodeBadRequest && code != wire.CodeChanged && code != wire.CodeNotFound {
			m.t.Errorf("%s: %v", what, err)
		}
	}
	one := "nothing"
	if len(m.ids) > 0 {
		one = m.ids[m.random.IntN(len(m.ids))]
	}
	name := storeNames[m.random.IntN(len(storeNames))]
	switch m.random.IntN(16) {
	case 0, 1:
		tr, err := m.Create(ctx, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(m.some())})
		did("delete", tr, err)
	case 2:
		tr, err := m.Create(ctx, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(m.some(), m.some(), m.some())})
		did("delete", tr, err)
	case 3, 4:
		from := m.some()
		tr, err := m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(from), Target: new(above(from)), Name: name, OnConflict: []string{wire.KeepBoth, wire.Fail}[m.random.IntN(2)]})
		did("rename to "+name, tr, err)
	case 5:
		tr, err := m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(m.some(), m.some()), Target: new(at(there, name))})
		did("move to "+name, tr, err)
	case 6, 7:
		var ids []string
		for _, e := range m.trash("") {
			if m.random.IntN(2) == 0 {
				ids = append(ids, e.ID)
			}
		}
		if len(ids) > 0 {
			tr, err := m.RestoreTrash(ctx, ids)
			did("put back", tr, err)
		}
	case 8:
		if all := m.trash(""); len(all) > 0 && m.random.IntN(2) == 0 {
			e := all[m.random.IntN(len(all))]
			tr, err := m.EraseTrash(ctx, wire.EraseTrash{IDs: []string{e.ID}})
			if err == nil {
				m.choose(e)
			}
			did("erase", tr, err)
		}
	case 9:
		tr, err := m.Pause(ctx, one)
		did("pause", tr, err)
	case 10, 11:
		tr, err := m.Resume(ctx, one)
		did("resume", tr, err)
	case 12:
		tr, err := m.Cancel(ctx, one)
		did("cancel", tr, err)
		if err == nil && m.random.IntN(2) == 0 {
			did("take off the list", tr, m.Remove(ctx, one))
			m.ids = slices.DeleteFunc(m.ids, func(id string) bool { return id == one })
		}
	case 13:
		tr, err := m.Retry(ctx, one)
		did("try again", tr, err)
	case 14:
		m.note("crash")
		m.crash()
	case 15:
		m.write(m.some().Path + "/" + name)
		m.write(name)
		m.files.set(func() {
			clear(m.v.kept)
			if way := wire.WayVersions; m.random.IntN(3) == 0 {
				if m.v.storing.way == way {
					way = wire.WayCopy
				}
				m.v.storing.way = way
			}
			for path := range m.v.files {
				if m.random.IntN(20) == 0 {
					m.v.kept[path] = true
				}
			}
			m.history = append(m.history, fmt.Sprintf("the bucket has the way %s, and keeps %v", m.v.storing.way, m.v.kept))
		})
	}
	time.Sleep(time.Duration(m.random.IntN(4000)) * time.Millisecond)
}

// check makes sure that nothing is lost, neither for the world nor for the list.
func (m *storeModel) check(when string) {
	places, markers := []string{}, map[string]bool{}
	for _, e := range m.trash("") {
		if e.Way == wire.WayCopy {
			places = append(places, e.Place)
		}
	}
	err := m.db.Read(m.t.Context(), func(tx *sql.Tx) error {
		rows, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash WHERE way = 'versions'")
		for _, e := range rows {
			for part := 0; err == nil; part++ {
				var list []Object
				if list, err = objectsOf(tx, e.id, part); list == nil {
					break
				}
				for _, o := range list {
					markers[e.path+o.Name+" "+cmp.Or(o.Marker, o.Version)] = true // see Object.Marker
				}
			}
		}
		return err
	})
	if err != nil {
		m.t.Fatal(err)
	}
	m.checkNumbers(when)
	m.files.set(func() {
		// What the service has refused to delete at an old place is there twice, and the list can have only one of the two.
		isListed, others := map[string]bool{}, map[string]string{}
		for path, d := range m.v.files {
			if isInTrash(path) && !slices.ContainsFunc(places, func(place string) bool { return within(path, place, false) }) {
				others[d.text] = path + " is in the trash"
			} else {
				isListed[d.text] = true
			}
		}
		for path, all := range m.v.masked {
			for _, h := range all {
				if markers[path+" "+h.marker] || markers[path+" "+h.text] {
					isListed[h.text] = true
				} else {
					others[h.text] = path + " is behind the marker " + h.marker
				}
			}
		}
		for _, text := range m.texts {
			switch {
			case isListed[text] || m.chosen[text]:
			case others[text] != "":
				m.t.Errorf("%s: %s, and not in the list", when, others[text])
			default:
				m.t.Errorf("%s: %q is gone", when, text)
			}
		}
	})
}

// checkNumbers makes sure that no entry has more than the list says, or somebody would delete more for good than he has read.
// It can have less: what was in a trash inside of it can have come back, and nobody knows what a refused request has done.
func (m *storeModel) checkNumbers(when string) {
	for _, e := range m.trash("") {
		if e.Objects == nil || e.Size == nil {
			continue
		}
		var objects, bytes int64
		isThere := func(text string) { objects, bytes = objects+1, bytes+int64(len(text)) }
		if e.Way == wire.WayCopy {
			m.files.set(func() {
				for _, name := range m.v.objects(e.Place, *e.Kind) {
					isThere(m.v.files[e.Place+name].text)
				}
			})
		} else {
			err := m.db.Read(m.t.Context(), func(tx *sql.Tx) error {
				for part := 0; ; part++ {
					list, err := objectsOf(tx, e.ID, part)
					if err != nil || list == nil {
						return err
					}
					m.files.set(func() {
						for _, o := range list {
							if all := m.v.masked[e.Path+o.Name]; o.behind(all) >= 0 {
								isThere(all[o.behind(all)].text)
							}
						}
					})
				}
			})
			if err != nil {
				m.t.Fatal(err)
			}
		}
		if *e.Objects < objects || *e.Size < bytes {
			m.t.Errorf("%s: the list says that %q (%s) has %d files and %d bytes, and it has %d and %d: %+v", when, e.Path, e.Way, *e.Objects, *e.Size, objects, bytes, e.Problem)
		}
	}
}

func (m *storeModel) run() {
	for range 60 {
		m.step()
	}
	m.files.set(func() {
		m.trouble = false
		clear(m.v.kept)
	})
	m.note("no more trouble")
	m.makeTargets()
	for _, id := range m.ids {
		if m.get(id).State == wire.TransferPaused {
			if _, err := m.Resume(m.t.Context(), id); err != nil {
				m.t.Fatal(err)
			}
		}
	}
	m.settled()
	m.check("in the end")
	for _, id := range m.ids { // what is still possible
		if tr := m.get(id); tr.Files.Failed > 0 && tr.State == wire.TransferFinished {
			_, err := m.Retry(m.t.Context(), id)
			m.note("try %s again: %v", id, err)
			m.settled()
		}
	}
	m.check("after another try")

	// Everything that has not been begun to be erased comes back, whatever it has gone through, and what a bucket still hides
	// of the rest.
	for range 3 {
		for _, e := range m.trash("") {
			if e.Incomplete && e.Way != wire.WayVersions {
				continue
			}
			tr, err := m.RestoreTrash(m.t.Context(), []string{e.ID})
			m.note("put %s back: %v", e.Path, err)
			if err != nil {
				continue // it is inside of something that comes back first
			}
			m.settled()
			for _, problem := range m.problems(tr.ID) {
				m.note("%s", problem)
			}
		}
	}
	for _, e := range m.trash("") {
		// What an unfinished deletion has never got there is not there.
		if (!e.Incomplete || e.Way == wire.WayVersions) && (e.Problem == nil || e.Problem.Code != wire.CodePathNotFound) {
			m.t.Errorf("%q does not come back: %+v, %+v", e.Path, e, e.Problem)
		}
	}
	m.check("when all is back")
}

// makeTargets is what a user does for a move that waits, because its target is only a file.
func (m *storeModel) makeTargets() {
	for _, name := range storeNames {
		m.write(name + "/z")
	}
}

// settled waits until nothing is left to do.
func (m *storeModel) settled() {
	m.t.Helper()
	made := time.Now()
	for begin := made; ; time.Sleep(time.Second) {
		if time.Since(made) > time.Hour { // another transfer can have deleted a target since
			m.makeTargets()
			made = time.Now()
		}
		n := m.count("SELECT count(*) FROM transfers WHERE state IN ('active', 'paused')") + m.count("SELECT count(*) FROM uploads")
		if n == 0 {
			break
		}
		if time.Since(begin) > 24*time.Hour {
			m.t.Fatalf("this never ends: %+v", m.ids)
		}
	}
	m.wantNoRest("settled")
}
