package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Others write, replace and delete at both places between any two requests, requests get lost or come late, the engine
// ends, and the user stops it. In the end, nothing is gone that nobody else has replaced or deleted, and what is not where
// it should be is in a warning or in the error. More rounds than usual: FILEBRIDGE_MODEL_RUNS=3000.
func TestRelocateModel(t *testing.T) {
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
			m := &storeModel{t: t, random: rand.New(rand.NewPCG(seed, 1)), kept: map[string]string{}, old: map[string]bool{}, listed: map[string]map[string]string{}}
			m.run()
			if t.Failed() {
				t.Logf("seed %d:\n%s", seed, strings.Join(m.history, "\n"))
			}
		})
	}
}

type storeModel struct {
	t       *testing.T
	random  *rand.Rand
	f       *front
	q       *relocating
	kept    map[string]string            // every content that has to be somewhere, and the key where it was written
	listed  map[string]map[string]string // what was there before the last list of a folder
	written int
	history []string
	// taken are the keys that nobody else touches, because the server looks at no conditions and filebridge has just looked
	// at them, or a request about them is late. The warning asks for that, see "Accepted risks" in the design.
	taken, late map[string]bool
	ignores     bool
	// old has the keys behind which something from before versions is hidden. isOff says that somebody has switched the
	// versions off meanwhile, and then whatever is written or deleted there replaces that.
	old   map[string]bool
	isOff bool
}

func (m *storeModel) note(format string, args ...any) {
	m.history = append(m.history, fmt.Sprintf(format, args...))
}

func (m *storeModel) is(percent int) bool { return m.random.IntN(100) < percent }

func (m *storeModel) run() {
	t := m.t
	setting := settings[m.random.IntN(len(settings))]
	m.taken, m.late, m.ignores = map[string]bool{}, map[string]bool{}, strings.HasSuffix(setting.name, "without conditions")
	g, f := storeWithFront(t, setting.options)
	m.f = f
	f.server.Set(setting.set)
	f.server.Set(func(w *s3test.Switches) {
		w.Unsized = [][]string{nil, {""}, {"photos"}, {"pictures"}, {trashedPhotos}}[m.random.IntN(5)]
	})
	names := []string{"", "a", "b", "c/d", "e", "f"}
	way := []struct{ from, to string }{{"photos", "pictures"}, {"photos", trashedPhotos}, {trashedPhotos, "photos"}}[m.random.IntN(3)]
	m.note("%s, from %s to %s", setting.name, way.from, way.to)
	switches := 0
	if setting.name == "with versions" {
		switches = m.random.IntN(3) * 10
		for _, place := range []string{way.from, way.to} {
			for _, name := range names {
				if switches > 0 && !isInTrash(place) && m.is(30) { // nobody knows a place in the trash
					hiddenOld(f.server, place+"/"+name)
					m.old[place+"/"+name] = true
				}
			}
		}
		f.server.Set(setting.set)
		if m.is(30) { // so only a marker can take a copy back
			m.note("nobody may delete a version")
			f.server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:DeleteObjectVersion"} })
		}
	}
	for _, name := range names[:2+m.random.IntN(len(names)-1)] {
		m.write(way.from + "/" + name)
	}
	m.q = relocates(t, g, f.server, way.from, way.to, wire.Folder)
	m.q.arrive, m.q.rest = f.arrive, func() { f.rest(t) }
	troubles, others := m.random.IntN(15), m.random.IntN(3)*8
	ctx, cancel := context.WithCancel(t.Context())
	stops := m.is(30)
	if m.is(25) {
		// If a server looks at no conditions, and shows everything late, nobody can know that a name is taken.
		lists := listsLate(f.server, 1+m.random.IntN(6), m.is(30) && !m.ignores)
		heads, noLength := withoutLength(f.server), m.is(50) && !lists.isDeep
		m.note("the lists are late by %d, HeadObject too: %v, or without a length: %v", lists.by, lists.isDeep, noLength)
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			prefix := r.URL.Query().Get("prefix")
			if noLength && heads(w, r) {
				return true
			}
			if !lists.answer(w, r) {
				return false
			}
			m.listed[prefix] = map[string]string{}
			for key, v := range lists.shown[prefix] {
				m.listed[prefix][key] = v.Content
			}
			return true
		})
	}
	hook := func(r *http.Request) mishap {
		for m.is(others) {
			m.other(names, way.from, way.to)
		}
		// Not between the question for the versions and the request after it, because nobody could notice that.
		if isLook := about(r, "versioning") || about(r, "list-type"); isLook && len(f.waiting) == 0 && m.is(switches) {
			m.isOff = !m.isOff
			f.server.Set(func(w *s3test.Switches) {
				if w.Versions = s3test.Enabled; m.isOff {
					w.Versions = s3test.Suspended
				}
			})
			m.note("the bucket keeps versions: %v", !m.isOff)
		}
		if stops && m.q.stop != nil && m.is(5) {
			m.note("the user stops it")
			close(m.q.stop)
			stops = false
		}
		if len(f.waiting) > 0 && m.is(20) {
			m.note("the first request that is late happens")
			f.waiting[0]()
			f.waiting = f.waiting[1:]
		}
		what := noMishap
		if m.is(troubles) {
			if what = crashBefore + mishap(m.random.IntN(int(answersOther-crashBefore)+2)); what > answersOther {
				what = signInEnds
			}
		}
		if _, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); key != "" {
			m.taken[key] = true
			m.late[key] = m.late[key] || what == comesLater
		} else if r.URL.Query().Has("prefix") { // which can also be about one key, while others are being copied
			maps.DeleteFunc(m.taken, func(key string, _ bool) bool { return strings.HasPrefix(key, r.URL.Query().Get("prefix")) })
		}
		if len(f.waiting) == 0 && what != comesLater {
			clear(m.late)
		}
		if prefix := r.URL.Query().Get("prefix"); prefix != "" {
			m.listed[prefix] = m.f.server.Objects()
		}
		m.note("%s %s: %d", r.Method, r.URL, what)
		return what
	}
	var err error
	for tries := 0; ; tries++ {
		if tries > 12 { // the others have to leave it alone some time
			others, troubles, switches = 0, 0, 0
		}
		if tries > 40 {
			t.Fatalf("it does not end: %v", err)
		}
		if m.q.stop == nil && stops {
			m.q.stop = make(chan struct{})
		}
		f.crashWith(cancel)
		f.set(hook)
		err = m.q.call(ctx)
		f.set(nil) // requests of a call that has crashed can still arrive
		if ctx.Err() != nil {
			m.q.restart()
			ctx, cancel = context.WithCancel(t.Context())
			err = context.Canceled
		} else if m.is(troubles) {
			m.note("the engine ends")
			m.q.restart()
		}
		m.note("the call has ended in the phase %s with %v", m.q.r.Phase, err)
		code := wire.CodeOf(err)
		if m.q.stop != nil && errors.Is(err, context.Canceled) {
			m.q.stop = nil
			if m.q.r.Phase == queue.PhaseCopy && m.is(50) {
				m.q.r.Phase = queue.PhaseUndo
			}
		}
		if err == nil {
			break
		}
		if errors.Is(err, queue.ErrAtWork) {
			m.q.wait()
			continue
		}
		if errors.Is(err, context.Canceled) || code.Retryable() || code == wire.CodeRemoteError || code == wire.CodeRemoteAuthFailed {
			continue
		}
		if m.q.r.Phase == queue.PhaseCopy && m.q.r.Begun {
			m.q.r.Phase = queue.PhaseUndo
			continue
		}
		break
	}
	cancel()
	f.arrive()
	m.check(way.from, way.to, err)
}

func (m *storeModel) write(key string) {
	m.written++
	content := fmt.Sprintf("content %d of more than fifteen bytes", m.written)
	m.gone(key)
	m.f.server.Put(key, content)
	m.kept[content] = key
	m.note("somebody writes %q to %s", content[:10], key)
}

// gone is called before somebody else replaces or deletes what is at a key.
func (m *storeModel) gone(key string) {
	delete(m.kept, m.f.server.Objects()[key])
	if m.isOff { // so what comes there gets the same id
		delete(m.old, key)
	}
}

func (m *storeModel) other(names []string, from, to string) {
	place := from
	if m.is(40) && !strings.Contains(to, queue.TrashName) || strings.Contains(from, queue.TrashName) {
		place = to // nobody knows a place in the trash
	}
	key := place + "/" + names[m.random.IntN(len(names))]
	if m.ignores && (m.taken[key] || m.late[key]) {
		return
	}
	if m.is(60) {
		m.write(key)
		return
	}
	m.gone(key)
	m.f.server.Delete(key)
	m.note("somebody deletes %s", key)
}

func (m *storeModel) check(from, to string, err error) {
	objects := visibleIn(m.f.server)
	for content, key := range m.kept {
		if !slices.Contains(slices.Collect(maps.Values(objects)), content) {
			m.t.Errorf("%q, written to %s, is nowhere: got %q", content, key, objects)
		}
	}
	for key := range m.old {
		wantHiddenOld(m.t, m.f.server, key)
	}
	hasSaid := err != nil || len(m.q.warnings) > 0
	hasMoved := m.q.r.Phase == queue.PhaseRemove
	for key, content := range objects {
		isAtOld, isAtNew := strings.HasPrefix(key, from+"/"), strings.HasPrefix(key, to+"/")
		where, isKept := m.kept[content]
		if isAtOld && m.listed[from+"/"][key] != content || isAtNew && m.listed[to+"/"][key] != content {
			continue // it came after the last look
		}
		switch {
		case hasMoved && isAtOld && !hasSaid:
			m.t.Errorf("%s is still at the old place, and nobody says so", key)
		case !hasMoved && isAtNew && !(isKept && where == key) && !hasSaid && len(m.f.waiting) == 0 && !m.isLate():
			m.t.Errorf("the copy %s is left, and nobody says so", key)
		}
	}
	m.q.wantNoParts()
}

// isLate reports whether a copy can have come after everything else.
func (m *storeModel) isLate() bool {
	return slices.ContainsFunc(m.history, func(line string) bool {
		return strings.HasPrefix(line, "PUT") && strings.HasSuffix(line, fmt.Sprint(": ", int(comesLater)))
	})
}
