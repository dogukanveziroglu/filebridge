package queue

import (
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A relocation has the lists of both its places in memory until it ends, and that can take hours. For 100,000 objects that
// is about 80 MB. So all of them share one room. If one does not fit in beside the others, its call ends, which gives its
// lists back, and it waits in the queue until one of the others has ended.

// need is how many objects a relocation has to have in memory, and the id of its transfer.
type need struct {
	transfer string
	objects  int64
}

// fits reports whether a step can have so many objects in memory now. The only one always can, or it would wait for ever.
// A small one always can too, and does not count for the others: its lists need next to nothing, and otherwise a single
// file could wait for hours, or thousands of them could keep a large folder waiting. The caller holds the lock.
func (s *Service) fits(r *run, objects int64) bool {
	small, others := s.room/100, int64(0)
	for other := range s.runs {
		if other != r && other.holds > small {
			others += other.holds
		}
	}
	return others == 0 || objects <= small || others+objects <= s.room
}

// hold notes how many objects a step has in memory, or that its item has to wait until it can have them. The caller holds
// the lock.
func (s *Service) hold(r *run, objects int64) bool {
	if !s.fits(r, objects) {
		r.holds, s.tooLarge[r.item] = 0, need{r.id, objects}
		return false
	}
	r.holds = objects
	return true
}

// noRoom is the error of a relocation that has to wait. It goes on as soon as there is room, see pass.ready.
func (s *Service) noRoom(u upload) error {
	return held{wire.Errorf(wire.CodeInUse, "%q waits until other large folders are done, because filebridge works with at most %s files in object stores at a time", shown(u.known()), Grouped(s.room))}
}
