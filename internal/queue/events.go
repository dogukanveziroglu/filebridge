package queue

import (
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// eventPause is the shortest time between two events of one transfer.
	eventPause = 250 * time.Millisecond
	// stillAlive is how often a transfer with a speed is shown again without any news, so
	// that the speed falls when nothing arrives any more.
	stillAlive = time.Second
)

// reader gets the events of all transfers. It remembers only which transfers have news, not
// what they are, so a slow one gets fewer events, always with the newest state, and neither
// holds up the queue nor fills the memory.
type reader struct {
	changed func(wire.Transfer)
	removed func(id string)

	mu   sync.Mutex
	news map[string]time.Time // when the transfer may be shown next
	wake chan struct{}        // has room for one
}

// Subscribe calls changed after every change of a transfer, but at most four times per
// second for each, and removed after a transfer was removed. The calls come one after the
// other, and end with Close.
func (s *Service) Subscribe(changed func(wire.Transfer), removed func(id string)) {
	r := &reader{changed: changed, removed: removed, news: map[string]time.Time{}, wake: make(chan struct{}, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	s.readers = append(s.readers, r)
	go s.deliver(r)
}

// changed tells all readers that there is news about a transfer.
func (s *Service) changed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.announce(id)
}

// announce is changed for a caller that holds the lock. The id is empty for the rest of a
// transfer that was removed.
func (s *Service) announce(id string) {
	if id == "" {
		return
	}
	for _, r := range s.readers {
		r.note(id, time.Now())
	}
}

// note makes sure that a transfer is shown at a time or soon after it.
func (r *reader) note(id string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, found := r.news[id]; found && !at.Before(old) {
		return
	}
	r.news[id] = at
	poke(r.wake)
}

// next takes a transfer whose time has come, or returns how long to wait for one.
func (r *reader) next(sent map[string]time.Time) (id string, wait time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	wait = time.Hour
	for candidate, at := range r.news {
		if earliest := sent[candidate].Add(eventPause); at.Before(earliest) {
			at = earliest
		}
		if d := at.Sub(now); d < wait {
			id, wait = candidate, d
		}
	}
	if wait > 0 {
		return "", wait
	}
	delete(r.news, id)
	return id, 0
}

// deliver runs until Close. Nobody waits for it, because changed can take any time.
func (s *Service) deliver(r *reader) {
	sent := map[string]time.Time{}
	for s.ctx.Err() == nil {
		id, wait := r.next(sent)
		if id == "" {
			timer := time.NewTimer(wait)
			select {
			case <-s.ctx.Done():
			case <-r.wake:
			case <-timer.C:
			}
			timer.Stop()
			continue
		}
		sent[id] = time.Now()
		t, err := s.Get(s.ctx, id)
		switch {
		case wire.CodeOf(err) == wire.CodeNotFound:
			delete(sent, id)
			r.removed(id)
		case err != nil:
			// The queue has the same trouble with the database and says so. The event is only
			// a hint, and comes later.
			r.note(id, time.Now().Add(firstPause))
		default:
			if t.Speed > 0 {
				r.note(id, time.Now().Add(stillAlive))
			}
			r.changed(t)
		}
	}
}

// poke wakes a goroutine that waits for ch, which has room for one.
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// speedWindow is the time over which a speed is measured.
const speedWindow = 5 * time.Second

// meter measures the speed of a transfer.
type meter struct {
	samples []sample // the first one is the last before the window
	total   int64
}

type sample struct {
	at    time.Time
	total int64
}

func (m *meter) add(bytes int64, now time.Time) {
	if len(m.samples) == 0 {
		m.samples = append(m.samples, sample{now, 0})
	}
	m.total += bytes
	// One sample for all bytes of a short time is enough.
	if last := &m.samples[len(m.samples)-1]; len(m.samples) > 1 && now.Sub(last.at) < speedWindow/50 {
		last.total = m.total
		return
	}
	m.samples = append(m.samples, sample{now, m.total})
}

// speed returns bytes per second.
func (m *meter) speed(now time.Time) int64 {
	for len(m.samples) > 1 && now.Sub(m.samples[1].at) >= speedWindow {
		m.samples = m.samples[1:]
	}
	if len(m.samples) == 0 {
		return 0
	}
	first := m.samples[0]
	// The first moments of a transfer say little about its speed.
	elapsed := max(min(now.Sub(first.at), speedWindow), time.Second)
	return int64(float64(m.total-first.total) / elapsed.Seconds())
}
