package volume

import (
	"container/list"
	"errors"
	"maps"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// mostPairs is how many pairs of program and place are remembered, and mostDropped of how many others is only known that there was one.
	mostPairs, mostDropped = 10_000, 100_000
	// drift is how far the start of a program can be from the one that the last engine has written down. Each engine finds out anew when the
	// computer was started, and somebody can have set the clock meanwhile.
	drift = time.Minute
	// unseenFor is how long before a crash of the engine somebody else can have changed a file that a program has read before, see canHaveLost.
	unseenFor = 24 * time.Hour
)

// pairs knows which version of a file each program has last opened for reading or saved. Only that may be replaced or deleted by it, or
// the version of somebody else would go without a word. The lock of Common guards it.
type pairs struct {
	known  map[wire.Location]map[programKey]*list.Element // of a *pair; a place without one is not in it
	recent *list.List                                     // the one that was used last is in front
	// A program can have opened a file and nobody knows which version that was: its pair had to go (dropped), or so many had to go that nobody
	// knows of which files they were (lost), or an engine that has crashed has taken all of them along (unseen: until when, by folder).
	dropped map[pairKey]bool
	lost    map[programKey]bool
	unseen  map[wire.Location]time.Time
	// warned has the programs that wanted to delete another file than they have seen. Whoever does it once more means what is there. That
	// is only for the deletion: what such a program saves replaces nothing that it has not seen.
	warned map[pairKey]bool
	before map[int]time.Time  // the starts of the programs that the last engine has written down, by their numbers
	runs   func(pid int) bool // whether a program can still run; tests have programs that do not
}

// programKey is a Program as a key: two times that are the same moment can be different values.
type programKey struct {
	pid   int
	start int64
}

func (p *pairs) keyOf(by Program) programKey {
	if start, isKnown := p.before[by.PID]; isKnown && by.Start.Sub(start).Abs() < drift {
		by.Start = start
	}
	return programKey{by.PID, by.Start.UnixNano()}
}

// isRunning reports whether a program can still run. Where the system does not say it, each of them can.
func isRunning(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	defer process.Release()
	return !errors.Is(process.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

type pairKey struct {
	programKey
	at wire.Location
}

type pair struct {
	key pairKey
	// base is what a save of the program may replace. One of ours has only its number. It is Unknown if the program has renamed the file, and
	// nobody knows whether it has ever seen what is in it.
	base changes.Base
	// seen is what the server has said about it, if it is not ours. Its time can be only that of a list, see wire.Entry.Listed.
	seen wire.Entry
	when time.Time // when the program has opened or saved it
	// missed is a file of somebody else that was at this place when a program here has given it another name, if this program has not seen it.
	missed *pair
}

// isIt reports whether a program has seen the version that a server has.
func (p *pair) isIt(server changes.Base) bool {
	switch {
	case p.base.Unknown:
		return false
	case p.base.Version != 0 || server.Version != 0:
		return p.base.Version == server.Version
	case p.base.Size != server.Size:
		return false
	case p.seen.MTime == nil && p.seen.Listed != nil && server.MTime != nil:
		return changes.IsListedAs(*p.seen.Listed, *server.MTime)
	}
	return isSameTime(p.base.MTime, server.MTime)
}

func newPairs() pairs {
	return pairs{known: map[wire.Location]map[programKey]*list.Element{}, recent: list.New(), dropped: map[pairKey]bool{},
		lost: map[programKey]bool{}, unseen: map[wire.Location]time.Time{}, warned: map[pairKey]bool{}, before: map[int]time.Time{}, runs: isRunning}
}

// comes puts a pair of recent into known, and leaves takes it out again.
func (p *pairs) comes(spot *list.Element) {
	key := spot.Value.(*pair).key
	if p.known[key.at] == nil {
		p.known[key.at] = map[programKey]*list.Element{}
	}
	p.known[key.at][key.programKey] = spot
}

func (p *pairs) leaves(spot *list.Element) {
	key := spot.Value.(*pair).key
	if delete(p.known[key.at], key.programKey); len(p.known[key.at]) == 0 {
		delete(p.known, key.at)
	}
}

// removes forgets a pair.
func (p *pairs) removes(spot *list.Element) {
	p.leaves(spot)
	p.recent.Remove(spot)
}

// of returns what a program has last seen at a place, or nil.
func (p *pairs) of(by Program, at wire.Location) *pair {
	spot := p.known[at][p.keyOf(by)]
	if spot == nil {
		return nil
	}
	p.recent.MoveToFront(spot)
	return spot.Value.(*pair)
}

// sees notes what a program has opened or saved at a place. A program that nobody can name has no pair.
func (p *pairs) sees(by Program, at wire.Location, is pair) {
	if by == (Program{}) {
		return
	}
	is.key, is.when = pairKey{p.keyOf(by), at}, time.Now()
	delete(p.warned, is.key)
	delete(p.dropped, is.key)
	if spot := p.known[at][is.key.programKey]; spot != nil {
		*spot.Value.(*pair) = is
		p.recent.MoveToFront(spot)
		return
	}
	p.comes(p.recent.PushFront(&is))
	if p.recent.Len() <= mostPairs {
		return
	}
	oldest := p.recent.Back()
	p.removes(oldest)
	if p.dropped[oldest.Value.(*pair).key] = true; len(p.dropped) > mostDropped {
		p.tidies()
	}
}

// tidies forgets the programs that have ended, because they save nothing any more. If too much is still left, nobody knows any more of
// which files something had to go, but only of which programs.
func (p *pairs) tidies() {
	runs := map[int]bool{}
	hasEnded := func(by programKey) bool {
		if by.pid == everybody { // since another start of the computer, that is somebody else, see loads
			return false
		}
		if _, isKnown := runs[by.pid]; !isKnown {
			runs[by.pid] = p.runs(by.pid)
		}
		return !runs[by.pid]
	}
	for _, all := range p.known {
		for by, spot := range all {
			if hasEnded(by) {
				p.removes(spot)
			}
		}
	}
	maps.DeleteFunc(p.dropped, func(key pairKey, _ bool) bool { return hasEnded(key.programKey) })
	maps.DeleteFunc(p.lost, func(by programKey, _ bool) bool { return hasEnded(by) })
	if len(p.dropped) > mostDropped/2 {
		for key := range p.dropped {
			p.lost[key.programKey] = true
		}
		clear(p.dropped)
	}
}

// forgets takes the pair of a program and a place away, because the place has another file for it.
func (p *pairs) forgets(by Program, at wire.Location) {
	key := pairKey{p.keyOf(by), at}
	delete(p.dropped, key)
	if spot := p.known[at][key.programKey]; spot != nil {
		p.removes(spot)
	}
}

// has reports whether a program has seen something at a place.
func (p *pairs) has(at wire.Location) bool { return len(p.known[at]) > 0 }

// drops is for a place where something else can be since a moment that looks the same, or in it: nobody knows any more which of the two a program has
// seen before. One of ours is known by its number. But if all programs count as one, that would refuse a rename of the other file to one that has never seen ours.
func (p *pairs) drops(at wire.Location, when time.Time) {
	for spot := p.recent.Front(); spot != nil; {
		is := spot.Value.(*pair)
		here := spot
		spot = spot.Next()
		if is.key.at.Connection != at.Connection || !isIn(is.key.at.Path, at.Path) || !is.when.Before(when) {
			continue
		}
		if is.key.pid == everybody {
			is.base, is.seen, is.missed = changes.Base{Unknown: true}, wire.Entry{}, nil
		} else if is.base.Version == 0 {
			p.removes(here)
			p.dropped[is.key] = true
		}
	}
}

// goesBy gives whoever has seen a version of ours another base: what the server says about it, or for a version that will never be whole, what
// it has replaced.
func (p *pairs) goesBy(version int64, base changes.Base) {
	for spot := p.recent.Front(); spot != nil; spot = spot.Next() {
		if is := spot.Value.(*pair); is.base.Version == version {
			is.base, is.seen = base, entryOf(base)
		}
	}
}

// brings is for what a program of this computer has put at a place, by saving it or by a rename. Whatever others here have seen there before, they have
// seen that too, as on a disk: a conflict is only for what somebody else has changed. But a file that was only away for a while, see takes, is still what
// somebody else has saved, also if there was another one meanwhile. So is one that looks like it: a conflict too many costs nobody an edit. newer are the
// versions of ours that are to come after it: who has seen one of these stays with it.
func (p *pairs) brings(at wire.Location, now pair, newer ...int64) {
	for _, spot := range p.known[at] {
		is := spot.Value.(*pair)
		if is.base.Version != 0 && slices.Contains(newer, is.base.Version) || is.missed != nil && is.missed.isIt(now.base) {
			continue
		}
		is.base, is.seen, is.when = now.base, now.seen, time.Now() // what people have done there before that says nothing about it
	}
}

// takes is for what a program of this computer takes away from a place with a rename.
func (p *pairs) takes(at wire.Location, was pair) {
	if was.base.IsOurs() {
		return
	}
	for _, spot := range p.known[at] {
		if is := spot.Value.(*pair); !is.isIt(was.base) {
			is.missed = &was
		}
	}
}

// warns notes that a program was told that it wants to delete another file.
func (p *pairs) warns(by Program, at wire.Location) {
	if len(p.warned) >= mostPairs {
		clear(p.warned)
	}
	p.warned[pairKey{p.keyOf(by), at}] = true
}

// insists reports whether a program was told so already.
func (p *pairs) insists(by Program, at wire.Location) bool { return p.warned[pairKey{p.keyOf(by), at}] }

// goes takes the pair of a program along when it renames a file.
func (p *pairs) goes(by Program, from, to wire.Location) {
	was, isDropped := p.of(by, from), p.dropped[pairKey{p.keyOf(by), from}]
	p.forgets(by, to)
	if was != nil {
		p.sees(by, to, *was)
	} else if isDropped {
		p.dropped[pairKey{p.keyOf(by), to}] = true
	}
	p.forgets(by, from)
}

// follows gives everything below a folder its new place.
func (p *pairs) follows(from, to wire.Location) {
	goes := func(at wire.Location) (now wire.Location, ok bool) {
		if at.Connection != from.Connection || at.Path == from.Path || !isIn(at.Path, from.Path) {
			return at, false
		}
		return wire.Location{Connection: to.Connection, Path: to.Path + at.Path[len(from.Path):]}, true
	}
	for spot := p.recent.Front(); spot != nil; spot = spot.Next() {
		is := spot.Value.(*pair)
		at, isBelow := goes(is.key.at)
		if !isBelow {
			continue
		}
		p.leaves(spot)
		is.key.at = at
		if old := p.known[at][is.key.programKey]; old != nil { // of what was there before
			p.recent.Remove(old)
		}
		p.comes(spot)
		delete(p.dropped, is.key)
	}
	for key := range maps.Clone(p.dropped) {
		if at, isBelow := goes(key.at); isBelow {
			delete(p.dropped, key)
			if key.at = at; p.known[at][key.programKey] == nil {
				p.dropped[key] = true
			}
		}
	}
}

// canHaveLost reports whether a program can have opened a file and nobody knows which version that was. The server has one of this time now.
func (p *pairs) canHaveLost(by Program, at wire.Location, mtime *time.Time) bool {
	for folder, until := range p.unseen {
		if folder.Connection != at.Connection || !isIn(at.Path, folder.Path) || !by.Start.Before(until) {
			continue
		}
		// For all programs together this would count for as long as the computer runs, and every file that one of them writes anew would be a conflict. So only what
		// somebody has changed not long before the crash is one: whoever has read an old file has read the one that is still there.
		if by.PID != everybody || mtime == nil || mtime.After(until.Add(-unseenFor)) {
			return true
		}
	}
	if by.PID == everybody { // it never ends, and with too many files that would be all of them for ever
		return false
	}
	key := pairKey{p.keyOf(by), at}
	return p.dropped[key] || p.lost[key.programKey]
}

// all is for the table seen, the one that was used last at the end.
func (p *pairs) all() (all []changes.Seen) {
	p.tidies()
	for spot := p.recent.Back(); spot != nil; spot = spot.Prev() {
		is := spot.Value.(*pair)
		all = append(all, changes.Seen{PID: is.key.pid, Start: time.Unix(0, is.key.start), At: is.key.at, Base: new(is.base),
			IsListed: is.seen.MTime == nil && is.seen.Listed != nil})
	}
	lost := maps.Clone(p.lost)
	for key := range p.dropped { // of which files they were matters only as long as there are so many
		lost[key.programKey] = true
	}
	for by := range lost {
		all = append(all, changes.Seen{PID: by.pid, Start: time.Unix(0, by.start)})
	}
	return all
}

// loads is for the start of the engine.
func (p *pairs) loads(all []changes.Seen, unseen map[wire.Location]time.Time) {
	for _, is := range all {
		by := Program{PID: is.PID, Start: is.Start}
		if p.before[is.PID] = is.Start; is.Base == nil {
			p.lost[p.keyOf(by)] = true
			continue
		}
		seen := entryOf(*is.Base)
		if is.IsListed {
			seen.MTime, seen.Listed = nil, seen.MTime
		}
		p.sees(by, is.At, pair{base: *is.Base, seen: seen})
	}
	for at, until := range unseen {
		if until.After(p.unseen[at]) {
			p.unseen[at] = until
		}
	}
}
