package nfs3

import (
	"context"
	"hash/maphash"
	"sync"
	"time"
)

// memory has the answers to the last calls that have changed something. If a connection breaks, the client sends everything again that has no
// answer yet. A file that is removed twice would be an error for a program that has done nothing wrong, and an old write would come over a
// new one.
type memory struct {
	most int
	keep time.Duration
	seed maphash.Seed

	mu    sync.Mutex
	all   map[mark]*said
	order []*said // those with an answer, the oldest one first
}

// mark is what two calls have in common only if they are the same. The number alone is not enough: every program can count.
type mark struct {
	question
	size int
	sum  uint64
}

type said struct {
	mark
	isThere chan struct{}
	answer
	at time.Time
}

func newMemory(most int, keep time.Duration) *memory {
	return &memory{most: most, keep: keep, seed: maphash.MakeSeed(), all: map[mark]*said{}}
}

// once returns what run returns, and runs it only for the first one of the same calls. The others wait for that, or until ctx ends.
// Afterwards the answer is kept if run says so.
func (m *memory) once(ctx context.Context, q question, record []byte, run func() (a answer, isKept bool)) (answer, bool) {
	q.by = nil // it is in the record
	key := mark{q, len(record), maphash.Bytes(m.seed, record)}
	m.mu.Lock()
	old := m.all[key]
	if old != nil && (old.at.IsZero() || time.Since(old.at) < m.keep) {
		m.mu.Unlock()
		select {
		case <-old.isThere:
			return old.answer, true
		case <-ctx.Done():
			return answer{}, false
		}
	}
	s := &said{mark: key, isThere: make(chan struct{})}
	m.all[key] = s
	m.mu.Unlock()

	a, isKept := run()

	m.mu.Lock()
	defer m.mu.Unlock()
	s.answer, s.at = a, time.Now()
	close(s.isThere)
	if !isKept {
		delete(m.all, key)
		return a, true
	}
	m.order = append(m.order, s)
	if len(m.order) > m.most {
		if oldest := m.order[0]; m.all[oldest.mark] == oldest { // and not the same call long after it
			delete(m.all, oldest.mark)
		}
		m.order[0], m.order = nil, m.order[1:]
	}
	return a, true
}
