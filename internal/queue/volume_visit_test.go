package queue

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what somebody else does at the server of TestVolumeModel, and what programs may see of it.

// modelVisit is a file of somebody else at a place that programs know. It is over when programs see that file, and nothing of theirs waits
// at the place any more.
type modelVisit struct {
	is *modelThing // what somebody has saved
	// had is what the server had there before, if there was something. Somebody has replaced that, so it is gone.
	had     string
	isThere bool
	// count is how often programs had changed the file by then: what they save later can have the same content.
	count int
	// whole is the last whole version of the programs, if the server had just that, or nil if it was still waiting. With the same content, these are two.
	whole *modelVersion
	// isSending says that the queue did not know at that moment how the sending of a version had ended.
	isSending bool
	// mayGo says that what programs have saved can also replace it: its program has seen it, or it has come in the moment between the last
	// look of the queue and the rename with which it puts the old file into the trash, see section 11 of docs/design/engine.md.
	mayGo bool
	// mayVanish says that a deletion can take it away: its program has said twice that it means whatever is there.
	mayVanish bool
	// mayBeGone says that nobody has heard whether a deletion of what programs had there has happened before.
	mayBeGone bool
}

// replaces reports whether that is all that has become of a file: nothing that a program has saved since waits.
func (v *modelVisit) replaces(t *modelThing) bool {
	return v.isThere && t.text == v.had && t.count == v.count
}

// isBeside reports whether a path has the name that a version at a place gets in a conflict.
func isBeside(path, place string) bool {
	folder, name := split(path)
	above, of := split(place)
	return path != place && folder == above && changes.IsConflict(longestName, name, of)
}

// canVisit reports whether somebody else can save something at a path while programs are at work there. It cannot be if nobody could say which of
// the two was first: between the last look of the queue and the rename of the server, what is there by then goes along, see section 11 of
// docs/design/engine.md, and so it does with a program that has never seen the file. And what a program writes to a file that is just being deleted is
// a new version, which nobody can tell from that of somebody else.
func (m *volumeModel) canVisit(path string) bool {
	isBusy := false
	folder, _ := split(path)
	m.files.set(func() {
		isBusy = m.paused["move "+there+":"+path] > 0 || m.paused["trash "+there+":"+folder] > 0 || m.paused["after trash "+there+":"+folder] > 0
		for _, s := range m.inFlux(path) { // the same for both places of a rename over a file, see over_test.go
			if s.over == nil {
				continue
			}
			isBusy = isBusy || m.server().files[s.paths[1]] == nil // between the two renames, also after an answer was lost
			for _, call := range []string{"replace", "first", "after first", "second", "after second"} {
				isBusy = isBusy || m.paused[call+" "+there+":"+s.paths[1]] > 0
			}
		}
	})
	return !slices.ContainsFunc(m.inFlux(path), func(s *modelStep) bool {
		return isBusy || s.visit != nil || !s.isKnown || !slices.Contains(s.paths, path) || slices.ContainsFunc(m.open, func(h *modelHandle) bool { return h.how.Write && h.thing == m.disk[path] })
	})
}

// visits lets somebody else save a file.
func (m *volumeModel) visits() {
	for range 20 {
		path := m.last
		if m.random.IntN(3) == 0 || path == "" {
			path = m.name()
		}
		folder, _ := split(path)
		t := m.disk[path]
		if !m.canVisit(path) || t != nil && t.kind != wire.File || folder != "" && m.disk[folder] == nil || m.hasOther(path) ||
			slices.ContainsFunc(m.steps, func(s *modelStep) bool { return s.visit != nil && isBeside(s.paths[0], path) }) { // of two conflicts, nobody could say which is which
			continue
		}
		m.texts++
		s := &modelVisit{is: &modelThing{kind: wire.File, text: fmt.Sprintf("{%d of somebody}", m.texts), noSize: m.hidesSizes, writers: map[*modelHandle]bool{}}}
		s.isSending = m.isSending(path)
		m.meets("a visit", path)
		c, isWaiting := m.changeAt(path)
		if t != nil && !isWaiting {
			s.count = t.count
		} else {
			s.count = -1
		}
		if t != nil && c.Whole == 0 {
			s.whole = t.whole
		}
		hidden := 0
		if m.hidesSizes { // then only the time tells two versions from each other
			hidden = 1
		}
		m.files.set(func() {
			s.mayGo = m.paused["first "+there+":"+path] > 0
			v := m.server()
			d := v.files[path]
			m.damages(s.is, t, d)
			// With the same size and the same time, nobody can tell two versions from each other.
			for size := plainSize(s.is.text); t != nil && (size == plainSize(t.text) || t.whole != nil && size == plainSize(t.whole.text)) || d != nil && size == plainSize(d.text); size++ {
				s.is.text = s.is.text[:1] + s.is.text
			}
			if m.remembers(); d != nil {
				if s.had, s.isThere = d.text, true; t != nil && d.upload != "" && s.isSending { // the queue has sent it and has not said so yet
					s.count, s.whole = t.count, t.whole
				}
				delete(m.hasHad, d.text)
				m.spoiled[d.text] = true
			}
			s.is.time = time.Now().Add(-time.Duration(max(m.random.IntN(2), hidden)*(2000+m.texts)) * time.Hour).Truncate(v.timeStep)
			s.is.mode = []fs.FileMode{newMode, newMode, secret}[m.random.IntN(3)]
			m.puts(path, &data{text: s.is.text, mtime: s.is.time, mode: s.is.mode})
			m.remembers()
		})
		for _, other := range m.inFlux(path) { // a rename can have happened already, and its program has not heard of it
			if other.after == nil || other.visit != nil {
				continue
			}
			came := other.after(m.disk)[path]
			if came == nil || came == t {
				continue
			}
			if came.text == s.had {
				s.count = came.count
			}
			if came.whole != nil && came.whole.text == s.had { // and a program can be writing to it
				s.whole = came.whole
			}
		}
		if s.mayGo && t != nil { // it takes the place of that one, and gets its permissions
			t.replaces(s.is)
			t.isSecret = false
		}
		m.notesSecrets()
		s.is.whole = &modelVersion{text: s.is.text, time: s.is.time}
		for _, other := range m.inFlux(path) {
			if other.isVisited = true; other.visited != nil && path == other.paths[len(other.paths)-1] {
				other.visited(s.is)
			}
			s.mayGo = s.mayGo || path != other.paths[0] && !other.knowsTarget
			s.mayVanish = s.mayVanish || other.insists
		}
		m.say("somebody saves %s: %v, and there was %q; a version is on its way: %v", path, s.is, s.had, s.isSending)
		m.last = path
		m.steps = append(m.steps, &modelStep{what: "a visit: " + path, paths: []string{path}, visit: s, isUnknown: true, began: time.Now()})
		return
	}
}

// hasOther reports whether something has the same name in another spelling.
func (m *volumeModel) hasOther(path string) bool {
	for other := range m.disk {
		if other != path && strings.EqualFold(other, path) {
			return true
		}
	}
	return false
}

// isAt reports whether programs see something at a path.
func (m *volumeModel) isAt(nodes map[string]volume.Node, path string, t *modelThing) bool {
	_, isThere := nodes[path]
	return t != nil && isThere && m.differs(nodes, path, t) == ""
}

// other returns the conflict name of a saved file, or "". Until the queue reports
// the rename, a list can show only the time as the server keeps it.
func (m *volumeModel) other(nodes map[string]volume.Node, place string, t *modelThing) string {
	if t == nil {
		return ""
	}
	serverTime := t.time.Truncate(m.files.servers[there].timeStep)
	for path, n := range nodes {
		if !isBeside(path, place) || n.Kind != t.kind || n.Size != int64(len(t.text)) || !m.isPlaceOf(path, t) {
			continue
		}
		if t.time.IsZero() || n.MTime != nil && (n.MTime.Equal(t.time) || n.MTime.Equal(serverTime)) {
			return path
		}
	}
	return ""
}

// isPlaceOf reports whether a file can have got the name of a conflict: nothing has it, or what the file was to replace, or something with the same
// content, and then the queue sends nothing.
func (m *volumeModel) isPlaceOf(path string, t *modelThing) bool {
	is := m.disk[path]
	return is == nil || is == t.puts || is.kind == t.kind && is.text == t.text
}

// isDiverted returns the name of a conflict that a version has got because somebody else has saved something at its place, or "". This is for a
// version that a rename was to replace: before that, it was sent.
func (m *volumeModel) isDiverted(place string, t *modelThing) string {
	m.isChecking.Store(true)
	defer m.isChecking.Store(false)
	listed, _, err := m.shows(0, m.disk)
	if err != nil {
		m.say("nobody can say whether %s has another name: %v", place, err)
	}
	return m.other(listed, place, t)
}

// allows reports whether programs may see something at a path while a visit is not over.
func (v *modelVisit) allows(m *volumeModel, nodes map[string]volume.Node, path, place string) bool {
	t := m.disk[place]
	for _, s := range m.inFlux(place) {
		if s.visit != nil {
			continue
		}
		if n, isThere := nodes[path]; path == place && (m.isAt(nodes, place, v.is) || isThere && m.isOld(place, n.Size)) {
			return true // whatever becomes of what programs have there
		}
		if m.other(nodes, place, t) == "" {
			t = s.after(m.disk)[place]
		}
	}
	other := m.other(nodes, place, t)
	n, isThere := nodes[path]
	if with := n; path == place && isThere && t != nil && n.Mode == v.is.mode {
		// A list that was on its way has the permissions of theirs already, and all else is what a step of ours has left there meanwhile.
		if with.Mode = t.mode; m.isAt(map[string]volume.Node{path: with}, path, t) {
			return true
		}
	}
	// Between the two renames of a sending, and after a deletion, nothing is there.
	canBeEmpty := !v.isThere || v.isSending || v.mayBeGone
	switch isWaiting := t != nil && !v.mayBeGone && !v.replaces(t); {
	case path != place && isWaiting && other == "" && m.isAt(nodes, place, t) && m.isEarlier(path, n, t): // and the newest one goes there as soon as the queue tells of it
		return true
	case path != place && path != other: // two versions cannot have got the name of a conflict
		return false
	case path != place && m.disk[path] != nil:
		return true
	case path != place: // Until the queue tells of it, that is only a file of the server. But nothing that programs have saved is at two places for them.
		return (isWaiting || v.isSending || v.mayBeGone) && (m.isAt(nodes, path, t) || m.isAt(nodes, place, t))
	case m.isAt(nodes, place, v.is):
		return !isWaiting || other != "" // or what a program has saved a moment ago would be away
	default: // the last list of the folder still has what was there before
		return (other != "" || v.mayBeGone) && (!isThere && canBeEmpty || isThere && m.isOld(place, n.Size))
	}
}

// isEarlier reports whether the server has given a version that a program had closed before the newest one the name of a conflict: somebody has written on
// while it was sent, and an upload ends only the version that it has sent, see "Sending" in docs/design/volumes.md.
func (m *volumeModel) isEarlier(path string, n volume.Node, t *modelThing) (is bool) {
	texts := t.earlier
	if t.whole != nil && t.whole.text != t.text { // the newest one is being written
		texts = append(slices.Clone(texts), t.whole.text)
	}
	m.files.set(func() {
		d := m.server().files[path]
		is = d != nil && d.upload != "" && slices.Contains(texts, d.text) && n.Size == int64(len(d.text)) && n.MTime != nil && n.MTime.Equal(d.mtime)
	})
	return is
}

// isOld reports whether the server had a file of some size at a path when it was asked for a list that can still count, see "What is remembered" in
// docs/design/volumes.md.
func (m *volumeModel) isOld(path string, size int64) (is bool) {
	m.files.set(func() {
		last, isKnown := m.hadAt[path][size]
		is = isKnown && time.Since(last) < 3*time.Minute
	})
	return is
}

// isOver looks whether programs see a visit, and what has become of their own version.
func (m *volumeModel) isOver(s *modelStep) bool {
	place, v := s.paths[0], s.visit
	t := m.disk[place]
	if slices.ContainsFunc(m.inFlux(place), func(s *modelStep) bool { return s.visit == nil }) {
		return false
	}
	if _, isWaiting := m.changeAt(place); isWaiting || m.isSending(place) {
		s.began = time.Now()
		return false
	}
	m.isChecking.Store(true)
	defer m.isChecking.Store(false)
	isSeen, isOurs, isAway, other := true, v.mayGo, (v.mayVanish || v.mayGo) && (t == nil || v.mayBeGone), ""
	m.files.set(func() { // what programs see can be older
		d := m.server().files[place]
		isOurs, isAway = isOurs && d != nil && t != nil && d.text == t.text, isAway && d == nil
	})
	var why string
	for i := range m.views {
		if !m.isIn(i, place) {
			continue
		}
		listed, looked, err := m.shows(i, m.disk)
		if err != nil {
			if !m.allows(err, time.Now()) {
				m.wrong("%s: in volume %d: %v", s.what, i, err)
			}
			return false
		}
		for _, nodes := range []map[string]volume.Node{listed, looked} {
			if is := m.differs(nodes, place, v.is); is != "" {
				isSeen, why = false, is
			}
			isOurs = isOurs && m.isAt(nodes, place, t)
			isAway = isAway && m.differs(nodes, place, nil) == ""
			other = m.other(nodes, place, t)
			if other != "" && !m.isAt(nodes, other, t) {
				isSeen, why = false, m.differs(nodes, other, t)
			}
		}
	}
	if _, isWaiting := m.changeAt(other); other != "" && (isWaiting || !m.isPlaceOf(other, t) || m.isSending(other)) {
		s.began = time.Now()
		return false // it can still get another name
	}
	isGone := t == nil || v.replaces(t) || v.mayBeGone
	switch {
	case isSeen && (other != "" || isGone):
		m.steps = slices.DeleteFunc(m.steps, func(other *modelStep) bool { return other == s })
		m.disk = m.disk.with(place, v.is)
		if other != "" {
			m.say("programs see what somebody has saved at %s, and theirs is %s", place, other)
			m.met.meets("a conflict")
			m.conflicts = append(m.conflicts, other)
			if old := m.disk[other]; old != nil {
				m.isAnother(old)
				old.loses("replaced", other)
				t.isMerged = old.text == t.text
			}
			m.disk = m.disk.with(other, t)
		} else if t != nil {
			m.say("programs see what somebody has saved at %s", place)
			m.met.meets("somebody has replaced a file")
			m.isAnother(t) // the number of a file that nobody here has written comes from its path
			t.loses("somebody", place)
		} else {
			m.met.meets("somebody has made a file")
		}
		return true
	case isOurs && other == "":
		m.met.meets("a program has replaced what somebody has saved")
		m.steps = slices.DeleteFunc(m.steps, func(other *modelStep) bool { return other == s })
		m.isAnother(v.is)
		v.is.loses("replaced", place)
		t.replaces(v.is)
		return true
	case isAway:
		m.met.meets("a program has taken away what somebody has saved")
		m.steps = slices.DeleteFunc(m.steps, func(other *modelStep) bool { return other == s })
		v.is.loses("deleted", place)
		if t != nil { // so the deletion of which nobody has heard has happened
			t.loses("deleted", place)
			m.disk = m.disk.without(place)
		}
		return true
	case time.Since(s.began) > 5*time.Minute && !m.hasTrouble(s.began):
		m.wrong("%s: after %v, programs do not see it: %s; what they have saved is at %q, and the disk has %v", s.what, time.Since(s.began), why, other, t)
	}
	return false
}

// disputes is for a file that somebody else has replaced, and to which a program has written afterwards. The program goes on with its own file
// at the old place, and as soon as that is sent, it gets the name of a conflict.
func (m *volumeModel) disputes(h *modelHandle) {
	t := h.thing
	is := m.disk[t.was]
	if is.isOurs { // it has the place in this computer too
		m.getsName(t)
		return
	}
	if other := m.isDiverted(t.was, t); other != "" && m.disk[other] == nil { // something else of ours has had the place meanwhile
		t.isItsOwn()
		m.isAnother(t)
		m.disk = m.disk.with(other, t)
		return
	}
	s := &modelVisit{is: is, had: is.text, isThere: true, count: -1}
	m.met.meets("a program goes on with a file that somebody has replaced")
	m.steps = append(m.steps, &modelStep{what: "a dispute: " + t.was, paths: []string{t.was}, visit: s, isUnknown: true, began: time.Now()})
	t.lost, t.whole = "", nil
	m.disk = m.disk.with(t.was, t)
}

// leavesDisputes closes the files at a place and below it that somebody else has replaced: another program is about to take that one away, and
// nobody says what what is written then belongs to.
func (m *volumeModel) leavesDisputes(place string) {
	for _, h := range slices.Clone(m.open) {
		if h.thing.lost == "somebody" && isBelow(h.thing.was, place) {
			m.closes(h)
		}
	}
}
