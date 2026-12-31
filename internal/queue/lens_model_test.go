package queue

import (
	"cmp"
	"context"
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

// TestVaultModel moves, copies, renames, deletes, puts back and deletes for good between this computer, a server, an encrypted folder on that
// server and a combine of both, through all connections that lead there, with an engine that crashes and answers that are lost. At every
// moment, no plain file is in the encrypted folder and no encrypted one outside of it, and each content that somebody has made is somewhere, unless
// it was deleted for good. In the end everything has come to its end, and the list has what is in the trash.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestVaultModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "24"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { newVaultModel(t, seed).run() })
		})
	}
}

type vaultModel struct {
	*bench
	random, luck *rand.Rand // luck is for the calls, and guarded by the lock of the files
	history      []string
	crashed      chan bool
	made         int
	trouble      bool
	texts        map[string]bool // each content that has to be somewhere
	ids          []string
}

// ways are the connections of the model. The encrypted folder is c_1:v.
var ways = []string{here, "c_1", "n", "v", "w", "both"}

func newVaultModel(t *testing.T, seed uint64) *vaultModel {
	kind := "crypt"
	if seed%2 == 1 { // with readable names
		kind = "readable"
	}
	b, _ := withLenses(t, []string{here, "c_1"}, "n alias c_1:plain", "v "+kind+" c_1:v", "w alias v:sub", "both combine p=c_1:plain v=v: s=w:deep")
	m := &vaultModel{bench: b, random: rand.New(rand.NewPCG(seed, 11)), luck: rand.New(rand.NewPCG(seed, 12)), crashed: make(chan bool, 1), texts: map[string]bool{}, trouble: true}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	v := b.files.servers["c_1"]
	v.names.IgnoreCase, v.piecewise, v.byItself, v.timeStep = seed%3 == 0, seed%5 == 0, seed%4 == 0, time.Second
	v.put("v/", "")
	for _, path := range []string{"plain/a", "plain/d/b", "plain/d/e/c"} {
		m.put("c_1", path)
	}
	for _, path := range []string{"a", "x/a", "x/y/b"} {
		m.put(here, path)
	}
	b.files.hook = m.interfere
	return m
}

func (m *vaultModel) put(connection, path string) {
	m.files.set(func() {
		v := m.files.servers[connection]
		if v.holder(path) != "" {
			return
		}
		m.made++
		text := fmt.Sprintf("content %d of %s", m.made, path)
		v.put(path, text)
		m.texts[text] = true
	})
}

func (m *vaultModel) interfere(_ context.Context, call string) error {
	time.Sleep(time.Duration(len(call)) * 5 * time.Millisecond)
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	m.history = append(m.history, "    "+call)
	m.look(call)
	if !m.trouble || m.files.dead || strings.Contains(call, "mark") {
		return nil
	}
	switch m.luck.IntN(60) {
	case 0:
		return errBadLuck
	case 1:
		return errTimeout
	case 2:
		if m.luck.IntN(3) == 0 {
			m.files.dead = true
			m.crashed <- true
		}
	}
	return nil
}

// look compares what every file is with what it has to be where it is. The caller holds the lock.
func (m *vaultModel) look(when string) {
	found := map[string]bool{}
	for _, connection := range []string{here, "c_1"} {
		for path, d := range m.files.servers[connection].files {
			_, name := split(path)
			if strings.HasPrefix(name, "fb-") && d.text == markerText || strings.HasSuffix(name, ".partial") && !m.texts[strings.TrimLeft(d.text, "#")] {
				continue // a marker says nothing, and an upload can be on its way
			}
			isSealed := strings.HasPrefix(d.text, "#")
			if isInside := connection == "c_1" && within(path, "v", false); isSealed != isInside {
				m.t.Errorf("at %s: %s:%s has %q", when, connection, path, d.text)
			}
			found[strings.TrimLeft(d.text, "#")] = true
		}
	}
	for text := range m.texts {
		if !found[text] {
			m.t.Errorf("at %s, %q is gone", when, text)
			delete(m.texts, text) // once is enough
		}
	}
}

func (m *vaultModel) recover() {
	select {
	case <-m.crashed:
		m.files.set(func() { m.history = append(m.history, "CRASH") })
		m.crash()
	default:
	}
}

// some returns a place that somebody sees through a connection, and a folder if folders says so. What is in the encrypted folder past the lens is
// noise, which people can only delete: internal/engine refuses to put anything there.
func (m *vaultModel) some(connection string, folders, orNoise bool) wire.Location {
	var all []string
	todo := []string{""}
	isCalm := false
	m.files.set(func() { isCalm, m.files.hook = true, nil })
	for len(todo) > 0 && isCalm {
		folder := todo[0]
		todo = todo[1:]
		listing, err := m.layer.List(context.Background(), at(connection, folder))
		if err != nil {
			continue // it is built on a folder that is not there
		}
		if folders {
			all = append(all, folder)
		}
		for _, e := range listing.Entries {
			if !orNoise && connection == "c_1" && e.Path == "v" {
				continue
			}
			if e.Kind == wire.Folder && !IsTrash(e.Name) {
				todo = append(todo, e.Path)
			}
			if !folders && e.Kind != wire.Foreign && !IsTrash(e.Name) && !strings.HasPrefix(e.Name, "fb-") {
				all = append(all, e.Path)
			}
		}
	}
	m.files.set(func() { m.files.hook = m.interfere })
	slices.Sort(all)
	if len(all) == 0 {
		return at(connection, "nothing")
	}
	return at(connection, all[m.random.IntN(len(all))])
}

func (m *vaultModel) step() {
	ctx := m.t.Context()
	m.files.set(func() { m.trouble = false }) // see noteDisk
	defer m.files.set(func() { m.trouble = true })
	var tr wire.Transfer
	var err error
	what := "nothing"
	way := func() string { return ways[m.random.IntN(len(ways))] }
	id := ""
	if len(m.ids) > 0 {
		id = m.ids[m.random.IntN(len(m.ids))]
	}
	switch n := m.random.IntN(20); {
	case n < 5:
		what = "copy"
		source, target := m.some(way(), false, false), m.some(way(), true, false)
		if _, name := split(source.Path); name == "v" && target == at("c_1", "") {
			return // it would be joined with the encrypted folder past the lens, and internal/engine refuses that too
		}
		tr, err = m.Create(ctx, wire.NewTransfer{Sources: wire.Sources(source), Target: &target, OnConflict: []string{wire.KeepBoth, wire.Skip, wire.Replace}[m.random.IntN(3)]})
	case n < 11:
		what = "move"
		from := way()
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(m.some(from, false, false), m.some(from, false, false)), Target: new(m.some(way(), true, false))})
	case n < 12:
		what = "rename"
		source := m.some(way(), false, false)
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(source), Target: new(above(source)), Name: []string{"new", "A", "b"}[m.random.IntN(3)]})
	case n < 15:
		what = "delete"
		tr, err = m.Create(ctx, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(m.some(way(), false, true), m.some(way(), false, true))})
	case n < 16:
		m.put([]string{here, "c_1"}[m.random.IntN(2)], []string{"plain/a", "plain/d/b", "plain/new", "x"}[m.random.IntN(4)])
	case n < 17:
		if entries := m.trash(""); len(entries) > 0 {
			what = "restore"
			tr, err = m.RestoreTrash(ctx, []string{entries[m.random.IntN(len(entries))].ID})
		}
	case n < 18:
		if entries := m.trash(""); len(entries) > 0 {
			what = "erase"
			e := entries[m.random.IntN(len(entries))]
			tr, err = m.EraseTrash(ctx, wire.EraseTrash{IDs: []string{e.ID}})
			if err == nil {
				m.forgive()
			}
		}
	case id == "":
	case n < 19:
		what = "retry"
		if tr, err = m.Retry(ctx, id); err == nil && tr.Operation == wire.OperationErase {
			m.forgive()
		}
	default:
		what = "cancel"
		_, err = m.Cancel(ctx, id)
	}
	m.files.set(func() {
		m.history = append(m.history, fmt.Sprintf("STEP %s %s: %+v to %+v, %v", what, tr.ID, tr.Sources, tr.Target, err))
	})
	if err == nil && tr.ID != "" && !slices.Contains(m.ids, tr.ID) {
		m.ids = append(m.ids, tr.ID)
	}
	switch wire.CodeOf(err) {
	case "", wire.CodeBadRequest, wire.CodeInUse, wire.CodeNotFound, wire.CodeChanged:
	default:
		if err != nil {
			m.t.Errorf("%s: %v", what, err)
		}
	}
}

// forgive is for an erase: nobody has to have what is in the trash any more, as far as nobody has it anywhere else.
func (m *vaultModel) forgive() {
	m.files.set(func() {
		outside := map[string]bool{}
		for _, v := range m.files.servers {
			for path, d := range v.files {
				if !isInTrash(path) && !strings.HasSuffix(path, ".partial") {
					outside[strings.TrimLeft(d.text, "#")] = true
				}
			}
		}
		for text := range m.texts {
			if !outside[text] {
				delete(m.texts, text)
			}
		}
	})
}

func (m *vaultModel) run() {
	for range 40 {
		m.recover()
		m.step()
		time.Sleep(time.Duration(m.random.IntN(8000)) * time.Millisecond)
	}
	m.files.set(func() { m.trouble = false })
	m.recover()
	time.Sleep(2 * longestPause)
	for _, id := range m.ids {
		if tr := m.get(id); tr.State != wire.TransferFinished && tr.State != wire.TransferCancelled {
			m.until(id, "at an end", func(t wire.Transfer) bool {
				if isWaiting(t) && t.Reason.Code == wire.CodePathNotFound { // its target was moved away
					_, _ = m.Cancel(m.t.Context(), id)
				}
				return t.State == wire.TransferFinished || t.State == wire.TransferCancelled
			})
		}
	}
	time.Sleep(2 * longestPause)
	m.clean(m.t)
	entries := m.trash("")
	m.files.set(func() {
		m.look("the end")
		for _, connection := range []string{here, "c_1"} {
			for path := range m.files.servers[connection].files {
				isNamed := slices.ContainsFunc(entries, func(e wire.TrashEntry) bool {
					place := m.layer.Covers(at(e.Connection, e.Place), "")
					return slices.ContainsFunc(place, func(at wire.Location) bool { return at.Connection == connection && within(path, at.Path, true) })
				})
				if isInTrash(path) && !isNamed {
					m.t.Errorf("no list has %s:%s", connection, path)
				}
				if strings.HasSuffix(path, ".partial") {
					m.t.Errorf("%s:%s is left over", connection, path)
				}
			}
		}
	})
}
