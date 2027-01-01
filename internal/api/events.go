package api

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// heartbeat is well below WriteLimit, which starts again with everything that is sent.
	heartbeat = 15 * time.Second
	// afterEvent is how long after an event a sign of life follows. WebKit on Linux, as in GNOME Web, keeps the end of an event to itself
	// until something else comes, and the page would know of it only at the next heartbeat. What comes too soon is no help, and nobody knows
	// how busy the browser is, so three more follow, each after four times as long.
	afterEvent = 50 * time.Millisecond
	lastAfter  = 64 * afterEvent
	// maxEvents is the number of transfers and volumes whose newest event is kept.
	maxEvents = 1000
)

// events numbers what happens to the transfers and the volumes. It keeps only the newest event of each
// one, because that says everything the older ones did. So a client that comes back gets
// what it has missed, and one that reads slowly skips steps instead of filling the memory.
type events struct {
	run string // makes the ids that an earlier engine has given out unknown

	mu        sync.Mutex
	kept      []event       // in the order of their numbers
	last      uint64        // the newest number
	forgotten uint64        // the newest number that maxEvents has pushed out
	news      chan struct{} // closed when there is another event
}

type event struct {
	number uint64
	about  string // the id of a transfer or a volume
	name   string
	data   []byte
}

func newEvents() *events {
	return &events{run: rand.Text()[:8], news: make(chan struct{})}
}

// add records an event about a transfer or a volume.
func (e *events) add(about, name string, data any) {
	// The types in wire can always be encoded.
	encoded, _ := json.Marshal(data)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.last++
	e.kept = slices.DeleteFunc(e.kept, func(old event) bool { return old.about == about })
	e.kept = append(e.kept, event{e.last, about, name, encoded})
	if len(e.kept) > maxEvents {
		e.forgotten = e.kept[0].number
		e.kept = slices.Delete(e.kept, 0, 1)
	}
	close(e.news)
	e.news = make(chan struct{})
}

// after returns the events after a number, the newest number, and a channel that is closed
// when there are more. It returns ok=false if some of the events are no longer known.
func (e *events) after(number uint64) (missed []event, last uint64, news <-chan struct{}, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if number < e.forgotten || number > e.last {
		return nil, e.last, e.news, false
	}
	first := slices.IndexFunc(e.kept, func(k event) bool { return k.number > number })
	if first < 0 {
		first = len(e.kept)
	}
	return slices.Clone(e.kept[first:]), e.last, e.news, true
}

// id is what a client sends back as Last-Event-ID.
func (e *events) id(number uint64) string { return fmt.Sprintf("%s-%d", e.run, number) }

// number is the opposite of id. For an id of another engine it returns a number that no
// event has.
func (e *events) number(id string) uint64 {
	digits, ours := strings.CutPrefix(id, e.run+"-")
	number, err := strconv.ParseUint(digits, 10, 64)
	if !ours || err != nil {
		return math.MaxUint64
	}
	return number
}

// sign is a comment, which clients ignore.
const sign = ":\n\n"

// stream sends events until the client goes away or the engine stops. A client that asks
// for the transfers and the volumes after the stream has begun misses nothing.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	s.Logger.Debug("request", "method", r.Method, "route", r.Pattern, "status", http.StatusOK)
	w.Header().Set("Content-Type", "text/event-stream")
	var text bytes.Buffer
	var position uint64
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		position = s.events.number(id)
	} else {
		_, position, _, _ = s.events.after(0)
		// A message without data only tells the client where it is, in case the stream
		// breaks before the first event.
		fmt.Fprintf(&text, "id: %s\n\n", s.events.id(position))
	}
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	var pause time.Duration // before the next sign after an event
	for {
		missed, last, news, ok := s.events.after(position)
		if !ok {
			fmt.Fprintf(&text, "id: %s\nevent: %s\ndata:\n\n", s.events.id(last), wire.EventResync)
		}
		for _, e := range missed {
			fmt.Fprintf(&text, "id: %s\nevent: %s\ndata: %s\n\n", s.events.id(e.number), e.name, e.data)
		}
		position = last
		if _, err := (patient{w}).Write(text.Bytes()); err != nil {
			return
		}
		// The first time there may be no text yet, but the headers tell the client that the
		// stream has begun.
		extend(w)
		if http.NewResponseController(w).Flush() != nil {
			return
		}
		text.Reset()
		if !ok || len(missed) > 0 { // resync is an event too
			pause = afterEvent
		}
		var soon <-chan time.Time
		if pause > 0 {
			soon = time.After(pause)
		}
		select {
		case <-r.Context().Done():
			return
		case <-news:
		case <-soon:
			text.WriteString(sign)
			if pause *= 4; pause > lastAfter {
				pause = 0
			}
		case <-beat.C:
			text.WriteString(sign)
		}
	}
}
