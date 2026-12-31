package queue

import (
	"cmp"
	"context"
	"fmt"
	"maps"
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

// TestPartModel gives random parts to the queue, as a run that makes b like a, while somebody works in both folders, answers get lost, servers go away
// or finish too late, the engine crashes, and parts are cancelled. After each part:
//   - every content that there has ever been is still somewhere, but for those that somebody has written over;
//   - what is in the trash is what the plan wanted to go, or the entry is unproven;
//   - each result says the truth: done is done, with the prints of now, and changed is only said if somebody has changed something;
//   - nothing was renamed or deleted without a look of the run since the last crash.
//
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestPartModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "60"))
	first, firstErr := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"))
	if err != nil || firstErr != nil {
		t.Fatal(err, firstErr)
	}
	for seed := first; seed < first+runs; seed++ {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newPartModel(t, uint64(seed))
				defer m.pausesAtRandom(uint64(seed))()
				m.run()
			})
		})
	}
}

type partModel struct {
	*runBench
	random *rand.Rand
	luck   *rand.Rand // for the calls; guarded by files.mu, as everything below
	ever   map[string]bool
	mayGo  map[string]bool // the contents that a plan wants to put into the trash
	things map[int64]planned
	// touched has the paths at which somebody has done something since the part was planned, as "a/x" and "b/x".
	touched map[string]bool
	looked  map[string]bool // the places in b of which the run has said that they can go
	// sawAt and savedAt are the numbers of the calls at which the queue has last looked at a file of b, and somebody has saved it. Between that look and
	// the rename lies one request, and others go on meanwhile: what is saved then goes along, see "Accepted risks" in docs/design/sync.md.
	calls          int
	sawAt, savedAt map[string]int
	isTrouble      bool
	crashIn        int
	crashed        chan bool
	history        []string
	warned         string // what the parts have said beside their results
	key            int64
}

type planned struct {
	Thing
	frees     bool // it only makes room for a copy, because nothing can be replaced in a store
	operation wire.Operation
	name      string            // in both sides
	texts     map[string]string // what is there in b, by path
}

func newPartModel(t *testing.T, seed uint64) *partModel {
	m := &partModel{
		runBench: newRunBench(t), random: rand.New(rand.NewPCG(seed, 20)), luck: rand.New(rand.NewPCG(seed, 21)),
		ever: map[string]bool{}, mayGo: map[string]bool{}, crashed: make(chan bool, 1), crashIn: -1, touched: map[string]bool{},
		sawAt: map[string]int{}, savedAt: map[string]int{},
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	m.a.stampsFiles, m.b.stampsFiles = seed%2 == 0, seed%3 == 0
	m.b.timeStep, m.b.noHas, m.b.vague = time.Nanosecond, seed%5 == 0, seed%10 == 0
	if seed%4 == 3 { // b is an object store
		m.files.servers[there] = m.b
		m.bucketed([]wire.Way{wire.WayCopy, wire.WayVersions}[seed/4%2])
		m.files.servers[there], m.b.direct, m.b.vague = m.a, true, false
	}
	m.before, m.after = m.mayDo, m.isAsPlanned
	m.Use(m)
	for range 12 {
		m.edits()
	}
	m.touched = map[string]bool{}
	return m
}

// note is for a caller that holds the lock.
func (m *partModel) note(format string, args ...any) {
	m.history = append(m.history, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(format, args...))
}

var modelNames = []string{"x", "y", "z", "w", "d/x", "d/y", "e/x", "e/f/y"}

// edits lets somebody do something at one of the sides. The caller holds the lock.
func (m *partModel) edits() {
	side, v := "a", m.a
	if m.luck.IntN(2) == 0 {
		side, v = "b", m.b
	}
	path := side + "/" + modelNames[m.luck.IntN(len(modelNames))]
	d := v.files[path]
	switch {
	case d != nil && m.luck.IntN(3) == 0:
		m.note("somebody deletes %s, %q", path, d.text)
		delete(m.ever, d.text)
		delete(v.files, path)
	default:
		if d != nil {
			delete(m.ever, d.text)
		}
		text := fmt.Sprintf("%s %d", path, len(m.history)+1000)
		m.note("somebody saves %s, %q", path, text)
		v.makeAbove(path)
		v.files[path] = &data{text: text, mtime: time.Now().Add(-time.Hour + time.Duration(len(m.history))*time.Second)}
		m.ever[text] = true
	}
	m.touched[path], m.savedAt[path] = true, m.calls
}

var errDown = wire.Errorf(wire.CodeRemoteUnreachable, "no route")

// interferes is the hook of the servers.
func (m *partModel) interferes(_ context.Context, call string) error {
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	m.calls++
	if path, isLook := strings.CutPrefix(call, "look c_2:"); isLook {
		defer func() { m.sawAt[path] = m.calls }()
	}
	if !m.isTrouble {
		return nil
	}
	if m.crashIn--; m.crashIn == 0 {
		m.note("the engine crashes at %s", call)
		m.files.dead = true
		m.crashed <- true
		return nil
	}
	name, _, _ := strings.Cut(call, " ")
	isAfter := name == "after"
	isRename := isAfter || slices.Contains([]string{"move", "first", "second", "back"}, name) // there, one request lies between the last look and the change
	switch n := m.luck.IntN(100); {
	case n < 3 && !isRename:
		m.edits()
	case n < 6:
		m.note("no answer to %s", call)
		return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
	case n < 8 && !isAfter:
		m.note("an error for %s", call)
		return wire.Errorf(wire.CodeRemoteError, "it did not work")
	case n < 9:
		v := m.a
		if m.luck.IntN(2) == 0 {
			v = m.b
		}
		m.note("a server goes away at %s", call)
		v.down = errDown
		go func() {
			time.Sleep(time.Duration(1+m.luckily(100)) * time.Second)
			m.files.set(func() { v.down = nil })
		}()
	}
	return nil
}

func (m *partModel) luckily(n int) (got int) {
	m.files.set(func() { got = m.luck.IntN(n) })
	return got
}

// mayDo is Before as a run does it.
func (m *partModel) mayDo(ctx context.Context, key int64) error {
	m.files.mu.Lock()
	p := m.things[key]
	m.files.mu.Unlock()
	if _, err := m.files.Folder(ctx, at(there, "a")); err != nil {
		return err
	}
	switch _, err := m.files.Detail(ctx, at(there, "a/"+p.name)); {
	case p.frees:
	case err == nil:
		return wire.Errorf(wire.CodeChanged, "%q is there again", p.name)
	case wire.CodeOf(err) != wire.CodePathNotFound:
		return err
	}
	if p.Kind == wire.Folder {
		if err := m.compares(ctx, p, p.Source.Path); err != nil {
			return err
		}
	}
	m.files.set(func() { m.looked[p.Source.Path] = true })
	return nil
}

func (m *partModel) isAsPlanned(ctx context.Context, key int64, place wire.Location) error {
	m.files.mu.Lock()
	p := m.things[key]
	m.files.mu.Unlock()
	return m.compares(ctx, p, place.Path)
}

// compares reads a folder of b that is to go or is in the trash, and compares it with the plan.
func (m *partModel) compares(ctx context.Context, p planned, place string) error {
	folders := []string{place}
	for i := 0; i < len(folders); i++ {
		l, err := m.files.List(ctx, at(other, folders[i]))
		if err != nil {
			return err
		}
		for _, e := range l.Entries {
			if e.Kind == wire.Folder {
				folders = append(folders, e.Path)
				continue
			}
			var text string
			m.files.set(func() {
				if d := m.b.files[e.Path]; d != nil {
					text = d.text
				}
			})
			if was := p.texts[p.Source.Path+strings.TrimPrefix(e.Path, place)]; was != text {
				return wire.Errorf(wire.CodeChanged, "%q was changed", e.Path)
			}
		}
	}
	return nil
}

// plans returns what makes b like a, one part for each step.
func (m *partModel) plans() (parts []Part) {
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	m.things, m.touched, m.looked = map[int64]planned{}, map[string]bool{}, map[string]bool{}
	var folders, moves, room, copies, deletes []Thing
	isStore := m.b.storing.way != ""
	add := func(all *[]Thing, operation wire.Operation, name string, thing Thing) {
		m.key++
		thing.Key = m.key
		p := planned{Thing: thing, operation: operation, name: name, texts: map[string]string{}}
		goes := thing.Source.Path
		if operation == wire.OperationCopy {
			goes = thing.Path
		}
		for path, d := range m.b.files {
			if within(path, goes, false) && !(isStore && operation == wire.OperationCopy) { // there the name is free by then
				p.texts[path] = d.text
				m.mayGo[d.text] = m.mayGo[d.text] || operation != wire.OperationMove
			}
		}
		m.things[m.key] = p
		*all = append(*all, thing)
	}
	isInA := func(name string) bool { _, is := m.a.entry("a/" + name); return is }
	gone := map[string]bool{}
	for _, name := range []string{"d", "e/f", "e"} {
		if isStore {
			break // there a folder goes with its last file
		}
		if e, isThere := m.b.entry("b/" + name); isThere && !isInA(name) {
			if gone[name] = true; name == "e" && gone["e/f"] {
				deletes = slices.DeleteFunc(deletes, func(t Thing) bool { return t.Source.Path == "b/e/f" })
			}
			add(&deletes, wire.OperationDelete, name, Thing{Kind: wire.Folder, Source: at(other, "b/"+name), Seen: e})
		} else if isInA(name) {
			e, _ := m.a.entry("a/" + name)
			add(&folders, wire.OperationCopy, name, Thing{Kind: wire.Folder, Source: at(there, "a/"+name), Seen: e, Path: "b/" + name})
		}
	}
	slices.Reverse(folders)
	var free []string
	for _, name := range modelNames {
		dir, _ := split(name)
		a, inA := m.a.entry("a/" + name)
		b, inB := m.b.entry("b/" + name)
		switch {
		case inA && !inB:
			free = append(free, name)
		case inA && m.a.files["a/"+name].text != m.b.files["b/"+name].text && isStore:
			add(&room, wire.OperationDelete, name, Thing{Kind: wire.File, Source: at(other, "b/"+name), Seen: b})
			p := m.things[m.key]
			p.frees = true
			m.things[m.key] = p
			free = append(free, name)
		case inA && m.a.files["a/"+name].text != m.b.files["b/"+name].text:
			add(&copies, wire.OperationCopy, name, Thing{Kind: wire.File, Source: at(there, "a/"+name), Seen: a, Path: "b/" + name, Old: &b})
		case inB && !inA && !gone[dir] && !(dir == "e/f" && gone["e"]):
			if len(free) > 0 && len(room) == 0 && m.random.IntN(2) == 0 {
				add(&moves, wire.OperationMove, name, Thing{Kind: wire.File, Source: at(other, "b/"+name), Seen: b, Path: "b/" + free[0]})
				free = free[1:]
			} else {
				add(&deletes, wire.OperationDelete, name, Thing{Kind: wire.File, Source: at(other, "b/"+name), Seen: b})
			}
		}
	}
	for _, name := range free {
		a, _ := m.a.entry("a/" + name)
		add(&copies, wire.OperationCopy, name, Thing{Kind: wire.File, Source: at(there, "a/"+name), Seen: a, Path: "b/" + name})
	}
	if m.random.IntN(2) == 0 { // the queue makes folders first
		copies, folders = append(folders, copies...), nil
	}
	for _, one := range []struct {
		operation wire.Operation
		things    []Thing
	}{{wire.OperationCopy, folders}, {wire.OperationMove, moves}, {wire.OperationDelete, room}, {wire.OperationCopy, copies}, {wire.OperationDelete, deletes}} {
		if len(one.things) > 0 {
			parts = append(parts, partOf(one.operation, one.things...))
		}
	}
	return parts
}

func (m *partModel) run() {
	m.files.set(func() {
		m.files.hook = m.interferes
		m.files.late = func(Move) time.Duration {
			if !m.isTrouble || m.luck.IntN(10) > 0 {
				return 0
			}
			return time.Duration(m.luck.IntN(60)) * time.Second
		}
		m.files.refuse = func(move Move) error { // it is asked right before the server does it
			if !isInTrash(move.From) {
				if !m.looked[move.From] {
					m.t.Errorf("%s goes without a look of the run", move.From)
				}
				m.looked[move.From] = false
				if d := m.b.files[move.From]; d != nil && m.savedAt[move.From] > m.sawAt[move.From] {
					m.mayGo[d.text] = true
				}
			}
			return nil
		}
	})
	defer time.Sleep(2 * time.Minute) // until every server is back
	for range 4 {
		for _, p := range m.plans() {
			m.does(p)
			if m.t.Failed() {
				return
			}
		}
		m.files.set(func() {
			for range m.luck.IntN(6) {
				m.edits()
			}
		})
	}
}

// does lets the queue do a part, with all that can happen meanwhile, and checks what it says at the end.
func (m *partModel) does(p Part) {
	m.files.set(func() {
		m.note("a part: %s", p.Operation)
		for _, thing := range p.Things {
			m.note("  %d: %s to %q", thing.Key, thing.Source.Path, thing.Path)
		}
		m.isTrouble, m.crashIn = true, m.luck.IntN(80) // often there is none
	})
	id := m.add(p)
	isCancelled := m.random.IntN(6) == 0
	ends := time.After(time.Duration(m.random.IntN(300)) * time.Second)
	if isCancelled {
		ends = time.After(time.Duration(m.random.IntN(3000)) * time.Millisecond)
	}
	for isGoingOn := true; isGoingOn; {
		select {
		case <-m.crashed:
			m.crash()
			m.files.set(func() { m.looked, m.crashIn = map[string]bool{}, m.luck.IntN(80) })
			time.Sleep(time.Duration(m.random.IntN(30)) * time.Second)
			m.Use(m)
		case <-ends:
			isGoingOn = false
		}
	}
	if isCancelled {
		m.files.set(func() { m.note("it is cancelled") })
		if _, err := m.Cancel(m.t.Context(), id); err != nil {
			m.t.Fatal(err)
		}
	}
	m.files.set(func() { m.isTrouble = false })
	select {
	case <-m.crashed: // just now
		m.crash()
		m.Use(m)
	default:
	}
	m.until(id, "taken", func(t wire.Transfer) bool {
		if t.State != wire.TransferFinished && t.State != wire.TransferCancelled {
			return false
		}
		return m.count("SELECT count(*) FROM uploads WHERE transfer = (SELECT n FROM transfers WHERE id = ?)", id) == 0
	})
	time.Sleep(time.Second)
	m.warned += strings.Join(m.get(id).Warnings, " ") // such as that a server has refused three times to delete an unfinished copy
	results := m.take(id)
	if len(results) != len(p.Things) {
		m.t.Errorf("%d results for %d things", len(results), len(p.Things))
	}
	entries := m.trash(other)
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	m.nothingIsLost(entries)
	for _, key := range slices.Sorted(maps.Keys(results)) {
		r := results[key]
		m.note("  %d is %s, %+v, trash %q", key, r.State, r.Error, r.Trash)
		m.isTrue(m.things[key], r, entries)
		if m.things[key].frees && r.State != wire.ItemDone {
			m.touched["b/"+m.things[key].name] = true // so there is no room for the copy
		}
	}
}

// nothingIsLost checks where all contents are. The caller holds the lock, as in isTrue.
func (m *partModel) nothingIsLost(entries []wire.TrashEntry) {
	found := map[string]bool{}
	for _, all := range m.b.masked {
		for _, hidden := range all {
			found[hidden.text] = true
			if !m.mayGo[hidden.text] {
				m.t.Errorf("%q is hidden, and no plan wanted it to go", hidden.text)
			}
		}
	}
	for _, v := range []*server{m.a, m.b} {
		for path, d := range v.files {
			found[d.text] = true
			id, isPartial := partialID(path)
			if isPartial && !strings.Contains(m.warned, id) || strings.Contains(path, "(") {
				m.t.Errorf("there is %s", path)
			}
			isUnproven := slices.ContainsFunc(entries, func(e wire.TrashEntry) bool { return (e.Unproven || e.Unclear) && within(path, e.Place, false) })
			if isInTrash(path) && !m.mayGo[d.text] && !isUnproven {
				m.t.Errorf("%s has %q, which no plan wanted to go", path, d.text)
			}
		}
	}
	for text := range m.ever {
		if !found[text] {
			m.t.Errorf("%q is nowhere any more", text)
		}
	}
}

func (m *partModel) isTouched(paths ...string) bool {
	for touched := range m.touched {
		if slices.ContainsFunc(paths, func(path string) bool {
			return path != "" && (within(touched, path, false) || within(path, touched, false))
		}) {
			return true
		}
	}
	return false
}

// isTrue compares a result with what there is.
func (m *partModel) isTrue(p planned, r Result, entries []wire.TrashEntry) {
	fail := func(format string, args ...any) {
		m.t.Errorf("%d, %s of %s: %s; the result is %+v, %+v", p.Key, p.operation, p.name, fmt.Sprintf(format, args...), r, r.Error)
	}
	isTouched := m.isTouched("a/"+p.name, "b/"+p.name, p.Path)
	i := slices.IndexFunc(entries, func(e wire.TrashEntry) bool { return e.ID == r.Trash })
	if r.Trash != "" {
		if i < 0 {
			fail("the trash does not have it")
			return
		}
		if e := entries[i]; !e.Unproven && !e.Unclear && e.Way != wire.WayVersions {
			for path, text := range p.texts {
				goes := cmp.Or(map[bool]string{true: p.Path}[p.operation == wire.OperationCopy], p.Source.Path)
				if d := m.b.files[e.Place+strings.TrimPrefix(path, goes)]; !isTouched && (d == nil || d.text != text) {
					fail("%s is not in the trash", path)
				}
			}
		}
	}
	at := map[wire.Operation]string{wire.OperationCopy: p.Path, wire.OperationMove: p.Path}[p.operation]
	isDone := r.State == wire.ItemDone
	switch {
	case r.State == wire.ItemFailed && r.Error == nil:
		fail("nobody knows why")
	case r.State == wire.ItemFailed && r.Error.Code == wire.CodeChanged && !isTouched && r.Trash == "" && !strings.HasPrefix(r.Error.Message, "the folder "):
		fail("nobody has changed anything")
	case isDone && p.Kind == wire.Folder && p.operation == wire.OperationCopy:
		if !m.b.folders[p.Path] {
			fail("there is no folder")
		}
	case isDone && p.operation == wire.OperationCopy:
		if p.Old != nil && r.Trash == "" && !m.isTouched(p.Path) { // if somebody has just deleted it, nothing had the name any more
			fail("where is the old file?")
		}
		if r.Source == nil || r.Target == nil || r.SHA256 == "" || *r.Source.Size != int64(len(r.SHA256)) || *r.Target.Size != int64(len(r.SHA256)) {
			fail("something is missing")
			return
		}
		if now, _ := m.b.entry(p.Path); !m.isTouched(p.Path) && (m.b.files[p.Path] == nil || m.b.files[p.Path].text != r.SHA256 || !now.MTime.Equal(r.Target.Time.Time) || now.Stamp != r.Target.Stamp) {
			fail("the target shows %+v", now)
		}
		if now, _ := m.a.entry("a/" + p.name); !m.isTouched("a/"+p.name) && (m.a.files["a/"+p.name].text != r.SHA256 || !now.MTime.Equal(r.Source.Time.Time) || now.Stamp != r.Source.Stamp) {
			fail("the source shows %+v", now)
		}
	case isDone && p.operation == wire.OperationMove:
		if d := m.b.files[at]; !isTouched && (d == nil || d.text != p.texts[p.Source.Path]) {
			fail("it is not at its new place")
		}
	case isDone && p.operation == wire.OperationDelete:
		if _, isThere := m.b.entry(p.Source.Path); r.Trash == "" || isThere && !isTouched {
			fail("it is still there")
		}
	case !isDone && !isTouched && r.Trash == "" && !(p.operation == wire.OperationCopy && p.Kind == wire.Folder) && (r.Error == nil || r.Error.Code == wire.CodeChanged):
		for path, text := range p.texts {
			if d := m.b.files[path]; d == nil || d.text != text {
				fail("%s is not as it was", path)
			}
		}
	}
}
