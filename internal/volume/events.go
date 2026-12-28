package volume

import (
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// eventPause is the shortest time between two events of one volume.
const eventPause = 250 * time.Millisecond

// listener gets the events of all volumes. It remembers only which ones have news, not what they are, so a slow one gets fewer events,
// always with the newest state.
type listener struct {
	changed func(wire.Volume)
	removed func(id string)

	mu   sync.Mutex
	news map[string]bool
	wake chan struct{} // has room for one
}

// Subscribe calls changed after a volume has changed, but at most four times a second for each one, and removed after one was
// removed. The calls come one after the other, and end with the service.
func (s *Service) Subscribe(changed func(wire.Volume), removed func(id string)) {
	r := &listener{changed: changed, removed: removed, news: map[string]bool{}, wake: make(chan struct{}, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, r)
	go s.deliver(r)
}

// announce tells all listeners that there is news about a volume. The caller holds the lock.
func (s *Service) announce(id string) {
	for _, r := range s.listeners {
		r.mu.Lock()
		r.news[id] = true
		r.mu.Unlock()
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// next takes a volume that may be shown again, or returns how long to wait for one.
func (r *listener) next(sent map[string]time.Time) (id string, wait time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	wait = time.Hour
	for candidate := range r.news {
		d := eventPause - time.Since(sent[candidate])
		if d <= 0 {
			delete(r.news, candidate)
			return candidate, 0
		}
		wait = min(wait, d)
	}
	return "", wait
}

// deliver runs until the end of the service. Nobody waits for it, because changed can take any time.
func (s *Service) deliver(r *listener) {
	sent := map[string]time.Time{}
	for s.running.Err() == nil {
		id, wait := r.next(sent)
		if id == "" {
			timer := time.NewTimer(wait)
			select {
			case <-s.running.Done():
			case <-r.wake:
			case <-timer.C:
			}
			timer.Stop()
			continue
		}
		s.mu.Lock()
		v := s.volumes[id]
		s.mu.Unlock()
		if v == nil {
			delete(sent, id)
			r.removed(id)
			continue
		}
		sent[id] = time.Now()
		r.changed(s.view(v))
	}
}
