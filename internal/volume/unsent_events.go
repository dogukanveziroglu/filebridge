package volume

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// eventGap is the shortest time between two events about different changes. A program can write thousands of files at once, and then the
	// clients hear of them in the order in which they can take it.
	eventGap = 2 * time.Millisecond
	// quickly is how long a change can be on its way before clients hear of it. Most are at the server by then.
	quickly = 3 * time.Second
	// lookEvery is how often somebody looks at the changes that wait for the queue, because it says only what has ended. mostLooks is at how
	// many: the queue takes the oldest first.
	lookEvery, mostLooks = 2 * time.Second, 100
)

// unsentListener gets the events about changes. As for volumes, it remembers only which of them have news.
type unsentListener struct {
	changed func(wire.Change)
	removed func(id string)

	mu     sync.Mutex
	news   map[int64]time.Time // when to look at a change
	isAll  bool                // look at all of them
	isGate bool                // a gate was shut or opened
	shown  map[int64]string    // the ids of all that a client can know, also from an answer
	newer  map[int64]bool      // those of which an answer has said something else than the last event
	wake   chan struct{}       // has room for one

	// Only deliver uses these, but for show, which reads last. So it is changed only with the lock.
	last   map[int64]toldChange
	looked time.Time
	shut   map[string]*wire.ErrorPayload // by connection
}

// toldChange is what clients have last heard of a change, and when.
type toldChange struct {
	wire.Change
	at time.Time
}

// Subscribe calls changed after a change has got another state, but at most four times a second for each one, and removed after one was
// sent or given up. The calls come one after the other, and end with the service.
func (u *Unsent) Subscribe(changed func(wire.Change), removed func(id string)) {
	r := &unsentListener{changed: changed, removed: removed, news: map[int64]time.Time{}, isAll: true, shown: map[int64]string{},
		newer: map[int64]bool{}, wake: make(chan struct{}, 1), last: map[int64]toldChange{}, looked: time.Now(), shut: map[string]*wire.ErrorPayload{}}
	u.mu.Lock()
	u.listeners = append(u.listeners, r)
	u.mu.Unlock()
	u.service.cfg.Gates.Watch(func() { r.note(func() { r.isGate = true }) })
	go u.deliver(r)
}

// Heard says that something has happened to some changes, by their number, or to any of them if there is no number. Whoever has made a
// step of a change calls it after the transaction. It does not wait.
func (u *Unsent) Heard(numbers ...int64) {
	select {
	case u.fills <- struct{}{}:
	default:
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, r := range u.listeners {
		r.note(func() {
			r.isAll = r.isAll || len(numbers) == 0
			for _, n := range numbers {
				r.looksAt(n, time.Now().Add(eventPause)) // most programs do several things at once
			}
		})
	}
}

func (r *unsentListener) note(what func()) {
	r.mu.Lock()
	what()
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// looksAt notes when to look at a change, if that is not soon anyway. The caller holds the lock.
func (r *unsentListener) looksAt(n int64, at time.Time) {
	if soon, ok := r.news[n]; !ok || at.Before(soon) {
		r.news[n] = at
	}
}

// show notes which changes a client gets in an answer, and as what.
func (r *unsentListener) show(rows []changes.Change, all []wire.Change) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, c := range rows {
		r.shown[c.N] = c.ID
		if last, isTold := r.last[c.N]; isTold && !reflect.DeepEqual(last.Change, all[i]) {
			r.newer[c.N] = true
		}
	}
}

// next takes a change at which it is time to look, or returns how long to wait for one.
func (r *unsentListener) next() (n int64, wait time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	wait = time.Hour
	for n, at := range r.news {
		d := time.Until(at)
		if d <= 0 {
			delete(r.news, n)
			return n, 0
		}
		wait = min(wait, d)
	}
	return 0, wait
}

// deliver runs until the end of the service. Nobody waits for it, because changed can take any time.
func (u *Unsent) deliver(r *unsentListener) {
	running := u.service.running
	for running.Err() == nil {
		u.collect(r)
		n, wait := r.next()
		if n != 0 {
			if u.tell(running, r, n) {
				time.Sleep(eventGap)
			}
			continue
		}
		if r.isAtWork() {
			wait = min(wait, time.Until(r.looked.Add(lookEvery)))
		}
		timer := time.NewTimer(wait)
		select {
		case <-running.Done():
		case <-r.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// waiting returns the numbers of the changes of which clients know that they wait for the queue, the oldest first.
func (r *unsentListener) waiting() (all []int64) {
	for n, told := range r.last {
		if isWaiting(told.State) {
			all = append(all, n)
		}
	}
	slices.Sort(all)
	return all
}

// atWork returns those of them that the queue can send at the moment.
func (r *unsentListener) atWork(waiting []int64) []int64 {
	return slices.DeleteFunc(slices.Clone(waiting), func(n int64) bool { return r.shut[r.last[n].Connection] != nil })
}

// isAtWork reports whether there is any of them. That is asked after each event, and thousands can wait.
func (r *unsentListener) isAtWork() bool {
	for _, told := range r.last {
		if isWaiting(told.State) && r.shut[told.Connection] == nil {
			return true
		}
	}
	return false
}

// collect finds the changes with news of which nobody has said the number.
func (u *Unsent) collect(r *unsentListener) {
	r.mu.Lock()
	isAll, isGate := r.isAll, r.isGate
	r.isAll, r.isGate = false, false
	r.mu.Unlock()
	var some []int64
	if isAll {
		err := u.service.cfg.DB.Read(u.service.running, func(tx *sql.Tx) error {
			all, err := changes.All(tx)
			for _, c := range all {
				some = append(some, c.N)
			}
			return err
		})
		if err != nil {
			return // the database is closed or damaged, and says so to everybody else
		}
		r.mu.Lock()
		for n := range r.shown {
			some = append(some, n)
		}
		r.mu.Unlock()
	}
	isTime := time.Since(r.looked) >= lookEvery
	if isTime || isGate || isAll {
		waiting := r.waiting()
		if isTime {
			r.looked = time.Now()
			atWork := r.atWork(waiting)
			some = append(some, atWork[:min(len(atWork), mostLooks)]...)
		}
		now := map[string]*wire.ErrorPayload{}
		for _, n := range waiting {
			at := wire.Location{Connection: r.last[n].Connection, Path: r.last[n].Path}
			if _, ok := now[at.Connection]; !ok {
				now[at.Connection] = u.shut(at)
			}
			if !reflect.DeepEqual(now[at.Connection], r.shut[at.Connection]) {
				some = append(some, n)
			}
		}
		r.shut = now
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range some {
		at := time.Now()
		if _, isTold := r.last[n]; !isTold {
			at = at.Add(eventPause) // as in Heard
		}
		r.looksAt(n, at)
	}
}

// tell tells a listener about a change, if there is anything new, and reports whether there was.
func (u *Unsent) tell(ctx context.Context, r *unsentListener, n int64) bool {
	later := func(at time.Time) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.looksAt(n, at)
		return false
	}
	last, isTold := r.last[n]
	if at := last.at.Add(eventPause); isTold && time.Now().Before(at) {
		return later(at)
	}
	u.giving.Lock()
	var c changes.Change
	var one wire.Change
	err := u.service.cfg.DB.Read(ctx, func(tx *sql.Tx) (err error) {
		if c, err = changes.Get(tx, n); err == nil && !isForPeople(c) {
			err = errNoChange
		}
		if err == nil {
			one, err = forClient(tx, c)
		}
		return err
	})
	isGone := wire.CodeOf(err) == wire.CodeNotFound
	r.mu.Lock()
	id, isShown := r.shown[n]
	isNewer := r.newer[n]
	age, isQuick := time.Since(c.Since), false
	if isGone {
		delete(r.shown, n)
		delete(r.newer, n)
		delete(r.last, n)
	} else if err == nil {
		delete(r.newer, n)
		isQuick = !isShown && c.State == wire.ChangeSettling && age >= 0 && age < quickly
		if !isQuick {
			r.shown[n] = c.ID
		}
	}
	r.mu.Unlock()
	u.giving.Unlock()
	switch {
	case isGone:
		if isShown {
			r.removed(id)
		}
		return isShown
	case errors.Is(err, context.Canceled):
		return false
	case err != nil:
		u.service.cfg.Logger.Warn("cannot say what has become of a file that was not sent", "error", err)
		return later(time.Now().Add(time.Minute))
	case isQuick:
		return later(time.Now().Add(quickly - age)) // and not c.Since and quickly: the clock can be put back meanwhile
	}
	u.complete(&one, c)
	// Between two events with the same state, an answer can have said another one: a try that was refused again at once.
	if isTold && !isNewer && reflect.DeepEqual(last.Change, one) {
		return false
	}
	r.mu.Lock()
	r.last[n] = toldChange{one, time.Now()}
	r.mu.Unlock()
	r.changed(one)
	return true
}
