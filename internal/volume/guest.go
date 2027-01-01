package volume

import (
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Guest has the place of a stream for somebody who can wait, such as a page that shows the beginning of a file. Programs that have files open in
// volumes go first: a guest gets a place only if one is free, and has to give it back as soon as one of them waits.
type Guest struct {
	common *Common
	place  *place
	leave  chan struct{}
	isTold bool
	ends   sync.Once
}

// Guest returns nil if there is no place now.
func (s *Service) Guest(at wire.Location) *Guest { return s.common.guest(at) }

// Used returns how many streams and lists of volumes there are at the connection that has a place.
func (s *Service) Used(at wire.Location) int {
	r, _ := s.common.roomOf(at)
	s.common.mu.Lock()
	defer s.common.mu.Unlock()
	return r.streams.used + r.lists.used
}

func (c *Common) guest(at wire.Location) *Guest {
	r, _ := c.roomOf(at)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusal != nil || r.wanted() > 0 {
		return nil
	}
	p := r.streams.free(folderOf(at))
	if p == nil {
		return nil
	}
	g := &Guest{common: c, place: p, leave: make(chan struct{})}
	if r.guests == nil {
		r.guests = map[*Guest]bool{}
	}
	r.guests[g] = true
	return g
}

// Leave is closed when somebody else needs the place.
func (g *Guest) Leave() <-chan struct{} { return g.leave }

// Ends gives the place back. If the number of connections is limited, that of the guest has to be free by then.
func (g *Guest) Ends() {
	g.ends.Do(func() {
		g.common.mu.Lock()
		defer g.common.mu.Unlock()
		delete(g.place.line.room.guests, g)
		g.place.ends()
	})
}

// sendsAway tells the guests to leave. The caller holds the lock.
func (r *room) sendsAway() {
	for g := range r.guests {
		if !g.isTold {
			g.isTold = true
			close(g.leave)
		}
	}
}
