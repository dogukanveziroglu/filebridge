package queue

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what the disk of this computer does wrong in some runs of TestVolumeModel: it has no more room, it is broken, or it stands still.

// diskTrouble says how often that is. Without bad, the disk takes everything.
type diskTrouble struct {
	mu     sync.Mutex
	bad    float64
	slow   float64
	asked  map[string]int
	failed []string // the calls that have failed since the step has begun
	isCalm bool
	last   []int64        // their files
	broken map[int64]bool // the files of which something was refused already
}

// has reports whether the disk has refused something since the step has begun.
func (d *diskTrouble) has() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.failed) > 0
}

// begins forgets what was refused, and returns it. As long as isCalm, the disk refuses nothing.
func (d *diskTrouble) begins(isCalm bool) (failed []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	failed, d.failed, d.last, d.isCalm = d.failed, nil, nil, isCalm
	return failed
}

// works says that a step has worked although the disk has refused something: there was room as soon as something else had gone.
func (d *diskTrouble) works() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failed = nil
	for _, n := range d.last {
		delete(d.broken, n)
	}
	d.last = nil
}

// troubles lets the disk refuse some calls, and take its time for others.
func (m *volumeModel) troubles() {
	d := &m.spoolDisk
	d.bad, d.slow, d.asked = []float64{0, 0.03, 0.1, 0.3}[m.random.IntN(4)], []float64{0, 0.1, 0.4}[m.random.IntN(3)], map[string]int{}
	d.broken = map[int64]bool{}
	luck := func(call string) *rand.Rand {
		d.asked[call]++
		h := fnv.New64()
		fmt.Fprint(h, "disk ", call, d.asked[call])
		return rand.New(rand.NewPCG(m.seed, h.Sum64()))
	}
	m.spool.Set(func(s *testspool.Spool) {
		s.Fail = func(call string, n int64) error {
			d.mu.Lock()
			defer d.mu.Unlock()
			l := luck(fmt.Sprint(call, n))
			if d.isCalm || call == "delete" || l.Float64() >= d.bad {
				return nil
			}
			if call != "sync" || !d.broken[n] {
				d.failed, d.last = append(d.failed, call), append(d.last, n)
			}
			d.broken[n] = call != "make" && call != "copy"
			err := error(&spool.FullError{Missing: int64(1 + l.IntN(9))})
			if call == "sync" || l.IntN(2) == 0 {
				err = errors.New("the disk of this computer is broken")
			}
			m.say("    disk: %s %d: %v", call, n, err != nil)
			m.met.meets("the disk refuses: " + call)
			return err
		}
		s.Slow = func(n int64) {
			d.mu.Lock()
			l := luck(fmt.Sprint("slow", n))
			isSlow := !d.isCalm && l.Float64() < d.slow
			pause := time.Duration(l.Int64N(int64(15 * time.Second)))
			d.mu.Unlock()
			if isSlow {
				m.say("    disk: stands still for %v at %d", pause, n)
				m.met.meets("the disk stands still")
				time.Sleep(pause)
			}
		}
	})
}

// refuses is for after a step with a file. If the disk has refused something of it, whoever has the file open has an error from now on, and what was
// whole before is there.
func (m *volumeModel) refuses(t *modelThing, by *modelHandle) {
	time.Sleep(time.Millisecond)
	failed := m.spoolDisk.begins(true)
	defer m.spoolDisk.begins(false)
	if len(failed) == 0 || t == nil {
		return
	}
	for _, s := range slices.Clone(m.steps) { // a rename can have ended before
		if s.isUnknown {
			continue
		}
		select {
		case err := <-s.done:
			if err != nil {
				s.done <- err
				continue
			}
			m.say("the end of “%s”", s.what)
			m.hasDone(s, s.stays == nil || !s.stays()) // as in hears
		default:
		}
	}
	path := m.pathOf(t)
	m.say("  the disk has refused %q for %s, %v", failed, path, t)
	isBroken := slices.Contains(failed, "write") || slices.Contains(failed, "sync")
	_, isWriter := t.writers[by]
	isDone := !isWriter && len(t.writers) > 0 && failed[0] != "sync" // or it was the version before, which nobody has closed yet
	for _, hasClosed := range t.writers {
		isDone = isDone && hasClosed
	}
	if isDone { // as in writes: it was the next version that the disk has refused
		t.isWhole()
	}
	for _, h := range slices.Clone(m.open) {
		if h.thing != t {
			continue
		}
		err := h.Flush()
		m.say("  the end of %v: %v", h, err)
		h.Close()
		m.open = slices.DeleteFunc(m.open, func(other *modelHandle) bool { return other == h })
		if !isBroken {
			t.leaves(h)
		}
	}
	time.Sleep(time.Millisecond)
	if isBroken && path != "" && (len(t.writers) > 0 || t.whole == nil) {
		m.isAnother(t)
		m.cutsOff(path, t)
		m.met.meets("a version that the disk has not taken")
		clear(m.numbers) // the file of the server is there again, and the number of that comes from its path
		for _, s := range m.inFlux(path) {
			before := s.refused
			s.refused = func(err error) bool {
				return before != nil && before(err) || slices.Contains([]wire.Code{wire.CodePathNotFound, wire.CodeChanged, wire.CodeInUse}, wire.CodeOf(err))
			}
		}
	}
	m.notesSecrets()
}
