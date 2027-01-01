package copies

import (
	"maps"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// plain is what a store should have, in maps and without a limit: with that the random tests compare each answer. Each step is as the design says it, and not as the
// store does it.
type plain struct {
	generation int64 // of the steps that it has followed
	lists      map[string]*plainList
	names      map[string]*plainList // what is known of a single name, by its path
	copies     map[string]*plainCopy
	asides     map[int]bool // by the version
	steps      []Step       // all there ever were
	kept       []string
	ended      []plainCut
}

type plainCut struct {
	path string
	when int
}

// plainList is an answer. when counts the requests, and is 0 for what a step has said.
type plainList struct {
	generation int64
	when       int
	entries    map[string]wire.Entry
	lost       string
}

type plainCopy struct {
	generation     int64
	when           int
	version        int // which content it has
	entry          wire.Entry
	isFirm, doubts bool
}

func newPlain() *plain {
	return &plain{lists: map[string]*plainList{}, names: map[string]*plainList{}, copies: map[string]*plainCopy{}, asides: map[int]bool{}}
}

// clone is for a moment to which everything can go back.
func (p *plain) clone() *plain {
	is := &plain{generation: p.generation, lists: map[string]*plainList{}, names: map[string]*plainList{}, copies: map[string]*plainCopy{}, asides: maps.Clone(p.asides),
		steps: slices.Clone(p.steps), kept: slices.Clone(p.kept), ended: slices.Clone(p.ended)}
	for from, to := range map[*map[string]*plainList]map[string]*plainList{&p.lists: is.lists, &p.names: is.names} {
		for path, l := range *from {
			other := *l
			other.entries = maps.Clone(l.entries)
			to[path] = &other
		}
	}
	for path, c := range p.copies {
		other := *c
		is.copies[path] = &other
	}
	return is
}

func (p *plain) keeps(path string) bool {
	return slices.ContainsFunc(p.kept, func(pin string) bool { return isIn(path, pin) })
}

// isPast says that an answer is from before something that has ended all at its place.
func (p *plain) isPast(path string, when int) bool {
	return slices.ContainsFunc(p.ended, func(c plainCut) bool { return isIn(path, c.path) && when < c.when })
}

// current returns the generation for which an answer counts, or 0 if a step has been there meanwhile.
func (p *plain) current(generation int64, touches func(path string) bool) int64 {
	for _, s := range p.steps {
		if s.Generation > generation && s.Generation <= p.generation && slices.ContainsFunc(s.paths(), touches) {
			return 0
		}
	}
	return max(generation, p.generation)
}

func (p *plain) saw(folder, only string, l wire.Listing, when int, generation int64) {
	key := listKey{nas(folder), only}
	if p.isPast(key.place().Path, when) {
		return
	}
	if generation = p.current(generation, func(path string) bool { return touchesList(path, key) }); generation == 0 {
		return
	}
	is := &plainList{generation: generation, when: when, entries: map[string]wire.Entry{}, lost: l.Lost}
	for _, e := range l.Entries {
		is.entries[e.Name] = e
	}
	where, path := p.lists, folder
	if only != "" {
		where, path = p.names, join(folder, only)
	}
	if old := where[path]; old != nil && (old.generation > generation || old.generation == generation && old.when > when) {
		return
	}
	where[path] = is
	if only == "" {
		maps.DeleteFunc(p.names, func(path string, old *plainList) bool {
			in, _ := split(path)
			return in == folder && (old.generation < generation || old.generation == generation && old.when < when)
		})
	}
	for _, e := range l.Entries {
		if c := p.copies[join(folder, e.Name)]; c != nil && c.doubts && (Copy{Listed: c.entry, Now: c.entry}).Matches(e) {
			c.doubts = false
		}
	}
}

func (p *plain) came(path string, e wire.Entry, version int, isFirm bool, began, when int, generation int64) {
	if p.isPast(path, began) {
		return
	}
	if generation = p.current(generation, func(other string) bool { return isIn(path, other) }); generation == 0 {
		return
	}
	old := p.copies[path]
	if old != nil && (old.generation > generation || old.generation == generation && old.when > when) {
		return
	}
	if old != nil && old.isFirm && !old.doubts && !isFirm && old.version == version && isSameVersion(old.entry, e) {
		old.generation, old.when = generation, when
		return
	}
	p.copies[path] = &plainCopy{generation: generation, when: when, version: version, entry: e, isFirm: isFirm}
}

// goes is for a place where nothing is any more.
func (p *plain) goes(path string, generation int64) {
	p.losesLists(path, generation)
	maps.DeleteFunc(p.copies, func(name string, c *plainCopy) bool {
		isGone := isIn(name, path) && c.generation < generation
		if isGone && p.keeps(name) {
			p.asides[c.version] = true
		}
		return isGone
	})
}

// losesLists forgets what is known of a folder and of everything below it.
func (p *plain) losesLists(path string, generation int64) {
	maps.DeleteFunc(p.lists, func(folder string, l *plainList) bool { return isIn(folder, path) && l.generation < generation })
	maps.DeleteFunc(p.names, func(name string, l *plainList) bool {
		folder, _ := split(name)
		return isIn(folder, path) && l.generation < generation
	})
}

// forgets is for a place of which nobody knows what it has.
func (p *plain) forgets(path string, generation int64) {
	folder, _ := split(path)
	if l := p.lists[folder]; l != nil && l.generation < generation {
		delete(p.lists, folder)
	}
	if l := p.names[path]; l != nil && l.generation < generation {
		delete(p.names, path)
	}
}

func (p *plain) says(path string, e *wire.Entry, generation int64) {
	folder, name := split(path)
	l, one := p.lists[folder], p.names[path]
	if l == nil && one == nil || l != nil && l.generation >= generation || one != nil && one.generation >= generation {
		return
	}
	is := &plainList{generation: generation, entries: map[string]wire.Entry{}}
	if e != nil {
		is.entries[name] = *e
	}
	p.names[path] = is
}

func (p *plain) applies(s Step) {
	g := s.Generation
	for _, m := range s.Moved {
		p.goes(m.To, g)
		moved := func(path string) string { return m.To + strings.TrimPrefix(path, m.From) }
		moves := func(all map[string]*plainList, folderOf func(path string) string) {
			for path, l := range maps.Clone(all) {
				if isIn(folderOf(path), m.From) && l.generation < g && all[moved(path)] == nil {
					delete(all, path)
					all[moved(path)] = l
				}
			}
		}
		moves(p.lists, func(path string) string { return path })
		moves(p.names, func(path string) string { folder, _ := split(path); return folder })
		for path, c := range maps.Clone(p.copies) {
			if !isIn(path, m.From) || c.generation >= g || p.copies[moved(path)] != nil {
				continue
			}
			if path == m.From {
				was := c.entry
				was.Path = m.To
				_, was.Name = split(m.To)
				e, isKnown := s.Came[m.To]
				switch {
				case isKnown && *e.Size != *c.entry.Size:
					continue
				case isKnown && !(Copy{Listed: was, Now: was}).Matches(e):
					was, c.isFirm = e, false
				case !isKnown:
					c.isFirm = false
				}
				c.entry = was
			} else {
				c.entry.Path = moved(path)
			}
			delete(p.copies, path)
			p.copies[moved(path)] = c
		}
		p.goes(m.From, g)
		p.says(m.From, nil, g)
		if _, isKnown := s.Came[m.To]; !isKnown {
			p.forgets(m.To, g)
		}
	}
	for _, path := range s.Gone {
		p.goes(path, g)
		p.says(path, nil, g)
	}
	for path, e := range s.Came {
		if slices.Contains(s.Same, path) {
			if c := p.copies[path]; c != nil && c.generation < g && !(Copy{Listed: c.entry, Now: c.entry}).Matches(e) {
				if *c.entry.Size != *e.Size {
					c.doubts = true
				} else {
					c.entry = e
				}
				c.isFirm = false
			}
		} else if !slices.ContainsFunc(s.Moved, func(m Move) bool { return m.To == path }) {
			kept := p.copies[path]
			for name, c := range p.copies {
				if name != path && isIn(name, path) && c.generation < g {
					c.doubts, c.isFirm = true, false
				}
			}
			p.losesLists(path, g)
			if kept != nil && kept.generation < g {
				if p.keeps(path) && !isSameVersion(kept.entry, e) {
					kept.isFirm = false
				} else {
					delete(p.copies, path)
				}
			}
		}
		p.says(path, &e, g)
	}
	for _, path := range s.Touched {
		if _, hasCome := s.Came[path]; !hasCome && !slices.Contains(s.Gone, path) {
			p.forgets(path, g)
			p.losesLists(path, g)
		}
		for name, c := range p.copies {
			if isIn(name, path) && c.generation < g {
				c.isFirm = false
			}
		}
	}
	p.steps = append(slices.DeleteFunc(p.steps, func(old Step) bool { return old.Generation >= g }), s)
	p.generation = g
}

func (p *plain) ends(path string, when int) { p.ended = append(p.ended, plainCut{path, when}) }

// forget is Store.Forget.
func (p *plain) forget(path string, when int) {
	p.ends(path, when)
	maps.DeleteFunc(p.lists, func(folder string, _ *plainList) bool { return isIn(folder, path) })
	maps.DeleteFunc(p.names, func(name string, _ *plainList) bool {
		folder, _ := split(name)
		return isIn(folder, path) || name == path && p.lists[folder] == nil
	})
	for name, c := range p.copies {
		c.doubts = c.doubts || isIn(name, path)
	}
}

// erase is Store.Erase.
func (p *plain) erase(path string, when int) {
	p.forget(path, when)
	folder, _ := split(path)
	delete(p.lists, folder)
	delete(p.names, path)
	maps.DeleteFunc(p.copies, func(name string, _ *plainCopy) bool { return isIn(name, path) })
}

// list returns what a folder has at a generation, or nil if nobody knows.
func (p *plain) list(folder string, generation int64) *plainList {
	l := p.lists[folder]
	if l == nil || max(l.generation, p.generation) != generation {
		return nil
	}
	is := &plainList{entries: maps.Clone(l.entries), lost: l.lost}
	for path, one := range p.names {
		in, name := split(path)
		if in != folder {
			continue
		}
		if max(one.generation, p.generation) != generation {
			return nil
		}
		if one.generation > l.generation || one.generation == l.generation && one.when > l.when {
			if delete(is.entries, name); len(one.entries) > 0 {
				is.entries[name] = one.entries[name]
			}
		}
	}
	return is
}

func (p *plain) name(path string, generation int64) *plainList {
	l := p.names[path]
	if l == nil || max(l.generation, p.generation) != generation {
		return nil
	}
	return l
}

func (p *plain) copy(path string, generation int64) *plainCopy {
	c := p.copies[path]
	if c == nil || c.doubts || max(c.generation, p.generation) != generation {
		return nil
	}
	return c
}
