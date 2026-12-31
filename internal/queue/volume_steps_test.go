package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what the programs of TestVolumeModel do. Each step goes through the calls that the kernel uses.

// does lets one program do one step.
func (m *volumeModel) does() {
	time.Sleep(time.Millisecond) // the clock stands still while nobody waits, and then nobody could tell whether an answer is from before a step
	u := m.users[m.random.IntN(len(m.users))]
	m.spoolDisk.begins(false)
	if t := m.disk[m.last]; m.isHalf && t != nil && t.kind == wire.File && m.random.IntN(3) > 0 { // just then, somebody does something with the same file
		m.isHalf = false
		var is bool
		switch m.random.IntN(6) {
		case 0:
			is = m.saves(u, m.last, volume.Access{Write: true, Append: true})
		case 1:
			is = m.saves(u, m.last, volume.Access{Write: true, Empty: true, Mode: 0o644})
		case 2:
			is = m.removes(u, m.last)
		default:
			is = m.renames(u, m.last, m.name())
		}
		if is {
			return
		}
	}
	for range 20 { // some steps need something that is not there, or that another step is just taking away
		if h := m.some(u); h != nil && m.random.IntN(3) == 0 {
			m.goesOn(h)
			return
		}
		var is bool
		switch what := m.random.IntN(40); {
		case what < 9:
			is = m.saves(u, m.name(), volume.Access{Write: true, Empty: true, Mode: 0o644})
		case what < 12:
			is = m.saves(u, m.file(), volume.Access{Write: true, Append: true})
		case what < 15:
			is = m.saves(u, m.file(), volume.Access{Write: true})
		case what < 17:
			is = m.cuts(u, m.file())
		case what < 19:
			is = m.reads(u, m.file())
		case what < 20:
			is = m.setsTime(u, m.file())
		case what < 21:
			is = m.setsMode(u, m.file())
		case what < 28:
			is = m.renames(u, m.file(), m.name())
		case what < 31: // as most editors
			if path := m.name(); m.isFree(path) && m.isFree(path+".new") {
				if m.saves(u, path+".new", volume.Access{Write: true, Empty: true, Mode: 0o644}) {
					if m.lens != nil { // as above; without one, each scenario stays as it was
						time.Sleep(time.Millisecond)
					}
					is = m.renames(u, path+".new", path)
				}
			}
		case what < 35:
			is = m.removes(u, m.file())
		case what < 37:
			is = m.makes(u, m.newFolder())
		case what < 38:
			if is = m.removesFolder(m.folder()); !is {
				is = m.spells(u, m.file())
			}
		default:
			is = m.renames(u, m.folder(), m.newFolder())
		}
		if is {
			return
		}
	}
}

// name returns a path for a file, which can be there. Most steps are about the file of the one before.
func (m *volumeModel) name() string {
	if _, isThere := m.disk[m.last]; isThere && m.disk[m.last].kind == wire.File && m.random.IntN(2) == 0 {
		return m.last
	}
	if m.hasFew {
		return []string{"docs/a", "docs/b", "a"}[m.random.IntN(3)]
	}
	folders := append(m.disk.some(wire.Folder), "")
	return join(folders[m.random.IntN(len(folders))], []string{"a", "b", "c"}[m.random.IntN(3)])
}

// file returns the path of a file that is there, or "".
func (m *volumeModel) file() string {
	if t := m.disk[m.last]; t != nil && t.kind == wire.File && m.random.IntN(3) > 0 {
		return m.last
	}
	if files := m.disk.some(wire.File); len(files) > 0 {
		return files[m.random.IntN(len(files))]
	}
	return ""
}

// folder returns the path of a folder that is there, or "". The one that a volume shows stays.
func (m *volumeModel) folder() string {
	folders := slices.DeleteFunc(m.disk.some(wire.Folder), func(path string) bool { return slices.Contains(m.tops, path) })
	if len(folders) == 0 {
		return ""
	}
	return folders[m.random.IntN(len(folders))]
}

func (m *volumeModel) newFolder() string {
	folders := append(m.disk.some(wire.Folder), "")
	return join(folders[m.random.IntN(len(folders))], []string{"sub", "more"}[m.random.IntN(2)])
}

// isFree reports whether no step is at work around a path.
func (m *volumeModel) isFree(path string) bool { return len(m.inFlux(path)) == 0 }

// view returns a volume that shows some paths. A program can use both.
func (m *volumeModel) view(paths ...string) int {
	i := m.random.IntN(len(m.views))
	for _, path := range paths {
		if !m.isIn(i, path) {
			return 0
		}
	}
	return i
}

// at returns the folder of a path in a volume, as the kernel has it, and the name in it.
func (m *volumeModel) at(i int, path string) (volume.Node, string, error) {
	folder, name := split(m.inView(i, path))
	n := m.views[i].Root()
	if folder == "" {
		return n, name, nil
	}
	var err error
	for part := range strings.SplitSeq(folder, "/") {
		if n, err = m.views[i].Look(m.t.Context(), n, part); err != nil {
			return n, name, fmt.Errorf("the way to %s: %w", path, err)
		}
	}
	return n, name, nil
}

// opens opens a file as the kernel does: after changed, it looks once more.
func (m *volumeModel) opens(u *modelUser, i int, path string, how volume.Access) (f volume.File, err error) {
	for range 2 {
		folder, name, err := m.at(i, path)
		if err != nil {
			return nil, err
		}
		n, err := m.views[i].Look(m.t.Context(), folder, name)
		if err == nil {
			f, err = m.views[i].OpenFor(m.t.Context(), n, how, u.Program)
		} else if wire.CodeOf(err) == wire.CodePathNotFound && how.Write {
			f, err = m.views[i].Create(m.t.Context(), folder, name, how, u.Program)
		}
		if err == nil || wire.CodeOf(err) != wire.CodeChanged {
			return f, err
		}
	}
	return nil, err
}

// some returns a file that a program has open, or nil.
func (m *volumeModel) some(u *modelUser) *modelHandle {
	var own []*modelHandle
	for _, h := range m.open {
		if h.user == u {
			own = append(own, h)
		}
	}
	if len(own) == 0 {
		return nil
	}
	return own[m.random.IntN(len(own))]
}

// has notes an open file.
func (m *volumeModel) has(u *modelUser, i int, f volume.File, path string, how volume.Access) *modelHandle {
	m.opened++
	h := &modelHandle{File: f, n: m.opened, thing: m.disk[path], user: u, view: i, how: how, path: path, number: f.Node().File}
	if h.names = h.thing.names; f.Node().IsWeak && !how.Write {
		h.weakly, h.isWeakly = h.thing.text, true
	}
	m.open = append(m.open, h)
	m.say("  it is %v", h)
	return h
}

// pathOf is where a thing has its name, or "" if it has none.
func (m *volumeModel) pathOf(t *modelThing) string {
	for path, other := range m.disk {
		if other == t {
			return path
		}
	}
	return ""
}

// learns lets a program read what is at a path, if it has seen something else there before. What it does then replaces nothing that it has not
// seen, and that would be a conflict. It is false if nobody could read it.
func (m *volumeModel) learns(u *modelUser, path string) bool {
	if t := m.disk[path]; t != nil && t.kind == wire.File && u.isOld(path, t) {
		m.reads(u, path)
	}
	return !u.isOld(path, m.disk[path])
}

// fails says whether a step could not be done.
func (m *volumeModel) fails(what string, began time.Time, err error) bool {
	if err != nil && !m.allows(err, began) {
		m.wrong("%s: %v", what, err)
	} else if err != nil {
		what, _, _ = strings.Cut(what, ":")
		what, _, _ = strings.Cut(what, " of [")
		m.met.meets("an error for " + what)
	}
	return err != nil
}

func (m *volumeModel) reads(u *modelUser, path string) bool {
	t := m.disk[path]
	if t == nil || !m.isFree(path) {
		return false
	}
	i, began := m.view(path), time.Now()
	what := fmt.Sprintf("a read: program %d in volume %d, %s", u.PID, i, path)
	m.meets(what, path)
	m.say("%s", what)
	f, err := m.opens(u, i, path, volume.Access{})
	if t.isDamaged() {
		m.cannotRead(u, path, what, began, f, err)
		return true
	}
	if m.fails(what, began, err) {
		return true
	}
	m.last = path
	u.sees(path, t)
	h := m.has(u, i, f, path, volume.Access{})
	m.readsFrom(h)
	if m.random.IntN(3) > 0 {
		m.closes(h)
	}
	return true
}

func (m *volumeModel) readsFrom(h *modelHandle) {
	began := time.Now()
	text, err := contentOf(m.t.Context(), h)
	m.say("a read from %v, %s: %q, %v", h, m.pathOf(h.thing), text, err)
	// The content of a file that nobody writes to is only at the server. If that has it no more under a name in this volume, nobody finds it.
	isLost := h.thing.lost != "" || !m.isIn(h.view, m.pathOf(h.thing)) || !m.isFree(m.pathOf(h.thing)) || h.path != m.pathOf(h.thing) || h.isWeakly && h.weakly != h.thing.text
	switch code := wire.CodeOf(err); {
	case err != nil && isLost && !h.how.Write && (code == wire.CodeChanged || code == wire.CodePathNotFound):
		m.met.meets("a file cannot be read any more")
		return
	case m.fails("a read from an open file", began, err):
	case text != h.thing.text && h.isWeakly && text == h.weakly:
		m.met.meets("a program goes on with what it has read from a new file")
	case text != h.thing.text:
		m.wrong("an open file has %q, and on the disk it has %v", text, h.thing)
	}
}

// saves writes to a file, and most often closes it.
func (m *volumeModel) saves(u *modelUser, path string, how volume.Access) bool {
	folder, _ := split(path)
	if t := m.disk[path]; path == "" || !m.isFree(path) || t != nil && t.kind != wire.File || t == nil && (!how.Empty || folder != "" && m.disk[folder] == nil) {
		return false
	}
	if !m.learns(u, path) {
		return true
	}
	if how.Empty && m.random.IntN(4) == 0 {
		how.Mode = secret
	}
	i, began := m.view(path), time.Now()
	what := fmt.Sprintf("a save: program %d in volume %d, %s, %+v", u.PID, i, path, how)
	m.meets(what, path)
	m.say("%s", what)
	f, err := m.opens(u, i, path, how)
	if wire.CodeOf(err) == wire.CodeInUse && err != nil && slices.ContainsFunc(m.disk.in(folder), func(other string) bool { return other != path && strings.EqualFold(other, path) }) {
		m.met.meets("a file has to wait for one with another spelling")
		return true
	}
	if m.isUnwritable(path, how, err) || m.fails(what, began, err) {
		m.partsAllTheSame(path)
		m.refuses(m.disk[path], nil)
		return true
	}
	m.spoolDisk.works() // or there was room as soon as something else had gone
	m.last = path
	t := m.disk[path]
	if t == nil {
		t = &modelThing{kind: wire.File, time: time.Now(), mode: how.Mode, isOurs: true, writers: map[*modelHandle]bool{}}
		m.disk = m.disk.with(path, t)
	}
	h := m.has(u, i, f, path, how)
	m.parts(h)
	if how.Empty {
		isNew := t.whole == nil && len(t.writers) == 0 && t.count == 0
		t.writes(h, "")
		if isNew { // whoever has only made it has closed it
			t.writers[h] = true
		}
		m.brings(path, modelSeen{t, t.count})
		u.sees(path, t)
	}
	if m.random.IntN(8) == 0 { // it writes later, or never
		return true
	}
	for range 1 + m.random.IntN(2) {
		if !m.writes(h) {
			return true
		}
	}
	switch m.random.IntN(5) {
	case 0:
	case 1:
		m.flushes(h)
	default:
		m.closes(h)
	}
	return true
}

// isUnwritable reports whether nobody can write to a file because the server does not say its size, or change a part of it because it is damaged.
func (m *volumeModel) isUnwritable(path string, how volume.Access, err error) bool {
	if t := m.disk[path]; t != nil && t.isDamaged() && !how.Empty && !(how.Size != nil && *how.Size == 0) {
		if err == nil {
			m.wrong("a program can change a part of %s, and that is damaged", path)
		}
		m.met.meets("nobody can change a part of a damaged file")
		return err == nil || wire.CodeOf(err) == wire.CodeRemoteError
	}
	if t := m.disk[path]; t == nil || !t.noSize || err == nil || wire.CodeOf(err) != wire.CodeCannotWrite {
		return false
	}
	m.met.meets("a file of which nobody knows the size cannot be written")
	return true
}

// learnsFrom is learns for an open file.
func (m *volumeModel) learnsFrom(h *modelHandle) {
	_, isWriter := h.thing.writers[h]
	// What counts is the name under which it knows the file, also if that is another file by now.
	if path := m.pathOf(h.thing); !isWriter && !h.how.Append && path != "" && (h.user.isOld(path, h.thing) || h.user.isOld(h.path, h.thing)) {
		m.readsFrom(h)
	}
}

// next returns a text that nobody has written before.
func (m *volumeModel) next() string {
	m.texts++
	return fmt.Sprintf("[%d]", m.texts)
}

// writes adds something to an open file, or puts it at its beginning.
func (m *volumeModel) writes(h *modelHandle) bool {
	path := m.pathOf(h.thing)
	m.learnsFrom(h)
	text, off := m.next(), int64(len(h.thing.text))
	now := h.thing.text + text
	if !h.how.Append && m.random.IntN(3) == 0 {
		off, now = 0, text+h.thing.text[min(len(text), len(h.thing.text)):]
	} else if h.how.Append {
		off = volume.AtEnd
	}
	return m.changes(h, path, "a write of "+text, now, func() error {
		_, _, err := h.Write(m.t.Context(), []byte(text), off)
		return err
	})
}

// changes gives an open file another content.
func (m *volumeModel) changes(h *modelHandle, path, what, now string, do func() error) bool {
	began := time.Now()
	what = fmt.Sprintf("%s: %v, %s", what, h, path)
	m.meets("a write", path)
	m.say("%s", what)
	if m.fails(what, began, do()) {
		if h.thing.lost == "deleted" {
			m.nameless++
		}
		m.refuses(h.thing, h)
		return false
	}
	m.spoolDisk.works()
	m.parts(h)
	t := h.thing
	if t.lost == "deleted" {
		m.nameless++
	}
	t.writes(h, now)
	m.notesSecrets()
	if path != "" {
		m.brings(path, modelSeen{t, t.count})
	}
	h.user.sees(h.path, t)
	switch t.lost {
	case "replaced":
		m.getsName(t)
	case "somebody":
		m.disputes(h)
	}
	return true
}

// getsName is for a file that something else has replaced, and to which a program has written afterwards: it gets the name of a conflict.
func (m *volumeModel) getsName(t *modelThing) {
	folder, name := split(t.was)
	i := 0
	var all []volume.Named
	for {
		n, _, err := m.at(i, join(folder, "x"))
		if err == nil {
			all, err = m.views[i].List(m.t.Context(), n)
		}
		if err == nil {
			break
		} else if !m.allows(err, time.Now()) {
			m.wrong("the folder of a file that was replaced: %v", err)
			return
		}
		time.Sleep(10 * time.Second)
	}
	for _, one := range all {
		if path := join(folder, one.Name); m.disk[path] == nil && changes.IsConflict(longestName, one.Name, name) && one.Size == int64(len(t.text)) && one.MTime != nil && one.MTime.Equal(t.time) {
			m.met.meets("a file that was replaced has got another name")
			t.isItsOwn()
			m.isAnother(t)
			m.disk = m.disk.with(path, t)
			return
		}
	}
	m.wrong("a program has written to a file that was replaced at %s, and it has no name: %+v", t.was, all)
}

// parts is for a file of which no program here has written anything. The number of such a file comes from its path, so after a rename whose program has
// got an error it is another one for whoever opens it. As soon as one of them writes, those who have the file open under the other number have a file of
// their own: what they write gets the name of a conflict.
func (m *volumeModel) parts(h *modelHandle) {
	var own *modelThing
	for _, other := range m.open {
		if other.thing != h.thing || other.names == h.names || other.number == h.number && other.Node().Version == h.Node().Version { // which it can be after a rename back
			continue
		}
		if own == nil {
			copied := *h.thing
			own = &copied
			own.writers = map[*modelHandle]bool{}
			own.loses("replaced", m.pathOf(h.thing))
			m.met.meets("a file under its old number is another one")
			m.say("  %v and others have a file of their own", other)
		}
		other.thing = own
	}
	if h.names != h.thing.names {
		m.isAnother(h.thing)
		h.thing.names = h.names
	}
}

// partsAllTheSame is parts for a program that could not open a file to write. Those who have it open under its old number can have lost its place
// before that, and then the queue has nothing of them there any more.
func (m *volumeModel) partsAllTheSame(path string) {
	t := m.disk[path]
	var others []*modelHandle
	for _, h := range m.open {
		if h.thing == t && h.names != t.names {
			others = append(others, h)
		}
	}
	hasLost := func(h *modelHandle) bool {
		return h.how.Write && m.count("SELECT count(*) FROM changes WHERE path = ? AND file = ?", m.place(path).Path, h.number) == 0
	}
	if !slices.ContainsFunc(others, hasLost) {
		return
	}
	m.met.meets("a file under its old number is another one, although nobody could open it")
	own := *t
	own.writers = map[*modelHandle]bool{}
	own.loses("replaced", path)
	for _, h := range others {
		h.thing = &own
	}
}

// isAnother is for a file that gets another number.
func (m *volumeModel) isAnother(t *modelThing) {
	delete(m.numbers, t.number)
	t.number = ""
	for _, nodes := range m.nodes {
		delete(nodes, t)
	}
}

func (m *volumeModel) flushes(h *modelHandle) {
	began := time.Now()
	m.say("a close: %v, %s", h, m.pathOf(h.thing))
	if m.fails("a close", began, h.Flush()) {
		m.refuses(h.thing, h)
		return
	}
	m.spoolDisk.works()
	if _, isWriter := h.thing.writers[h]; isWriter {
		h.thing.writers[h] = true
	}
}

// closes ends an open file.
func (m *volumeModel) closes(h *modelHandle) {
	m.flushes(h)
	if !slices.Contains(m.open, h) { // the disk has refused it
		return
	}
	m.say("the end of %v", h)
	h.Close()
	if m.spoolDisk.bad > 0 {
		synctest.Wait()
	}
	m.open = slices.DeleteFunc(m.open, func(other *modelHandle) bool { return other == h })
	if m.spoolDisk.has() {
		if _, isWriter := h.thing.writers[h]; isWriter {
			m.refuses(h.thing, h)
			return
		}
	}
	h.thing.leaves(h)
}

// goesOn does something with a file that is open.
func (m *volumeModel) goesOn(h *modelHandle) {
	path := m.pathOf(h.thing)
	if path != "" {
		m.last = path
	}
	// While somebody takes the file away, its program goes on with it as on every disk. But if something else is about to take its place, nobody can
	// say whether the program is faster. And what was replaced already cannot get another name while its folder is on its way.
	isBusy := slices.ContainsFunc(m.inFlux(cmp.Or(path, h.thing.was)), func(s *modelStep) bool { return path == "" || !isBelow(path, s.paths[0]) })
	// A program that writes to another file which it knows under a name that it is just changing has last seen that one there. What it does then is a
	// conflict.
	isBusy = isBusy || h.path != path && len(m.inFlux(h.path)) > 0
	switch what := m.random.IntN(8); {
	case what < 3 && h.how.Write && !isBusy:
		m.writes(h)
	case what == 3 && h.how.Write && !isBusy && len(h.thing.text) > 0:
		m.learnsFrom(h)
		size := m.random.IntN(len(h.thing.text))
		m.changes(h, path, fmt.Sprint("a cut to ", size), h.thing.text[:size], func() error { return h.Truncate(m.t.Context(), int64(size)) })
	case what == 4:
		m.readsFrom(h)
	case what == 5 && h.how.Write && !isBusy:
		m.setsTimeOf(h)
	case what == 6:
		if m.fails("a sync", time.Now(), h.Sync()) {
			m.refuses(h.thing, h)
			return
		}
	default:
		m.closes(h)
	}
}

// aTime returns some time that a program sets, as cp -p does it.
func (m *volumeModel) aTime() time.Time {
	return time.Unix(1_000_000_000+int64(m.random.IntN(1_000_000)), int64(m.random.IntN(1_000_000_000))).UTC()
}

func (m *volumeModel) setsTimeOf(h *modelHandle) {
	when, began := m.aTime(), time.Now()
	err := h.SetTime(m.t.Context(), when)
	hasClosed, isWriter := h.thing.writers[h]
	m.say("a time for %v, %s: %v", h, m.pathOf(h.thing), err)
	switch {
	case errors.Is(err, errors.ErrUnsupported) && (!isWriter || hasClosed):
	case m.fails("a time for an open file", began, err):
	default:
		h.thing.time = when
	}
}

func (m *volumeModel) setsTime(u *modelUser, path string) bool {
	t := m.disk[path]
	if t == nil || !m.isFree(path) {
		return false
	}
	i, began := m.view(path), time.Now()
	what := fmt.Sprintf("a time: program %d in volume %d, %s", u.PID, i, path)
	m.meets(what, path)
	folder, name, err := m.at(i, path)
	var n volume.Node
	if err == nil {
		n, err = m.views[i].Look(m.t.Context(), folder, name)
	}
	if m.fails(what, began, err) {
		return true
	}
	when := m.aTime()
	err = m.views[i].SetTime(m.t.Context(), n, when, u.Program)
	m.say("%s: %v", what, err)
	if errors.Is(err, errors.ErrUnsupported) && (t.noSize || t.isDamaged()) {
		m.met.meets("a time for a file whose size nobody knows")
	} else if m.fails(what, began, err) {
		if code := wire.CodeOf(err); code == wire.CodeChanged || code == wire.CodeInUse || code == wire.CodePathNotFound { // then nothing was set
			return true
		}
		if t.late = append(slices.Clip(t.late), when); len(t.writers) == 0 && t.whole != nil {
			t.whole.late = t.late
		}
	} else {
		if t.time, t.late = when, nil; len(t.writers) == 0 {
			t.whole.time = when
		}
	}
	return true
}

// setsMode says who may use a file.
func (m *volumeModel) setsMode(u *modelUser, path string) bool {
	t := m.disk[path]
	if t == nil || !m.isFree(path) {
		return false
	}
	i, began := m.view(path), time.Now()
	mode := []fs.FileMode{newMode, secret}[m.random.IntN(2)]
	what := fmt.Sprintf("a mode: program %d in volume %d, %s: %v", u.PID, i, path, mode)
	m.meets(what, path)
	m.say("%s", what)
	t.isSecret = t.isSecret && mode == secret
	m.notesSecrets()
	var err error
	for range 2 { // as the kernel does it: after changed, it looks once more
		var folder, n volume.Node
		var name string
		if folder, name, err = m.at(i, path); err == nil {
			n, err = m.views[i].Look(m.t.Context(), folder, name)
		}
		if err == nil {
			time.Sleep(time.Millisecond) // as in does: a list can have been asked for in the same moment
			err = m.views[i].SetMode(m.t.Context(), n, mode, u.Program)
		}
		if err == nil || wire.CodeOf(err) != wire.CodeChanged {
			break
		}
		m.say("  once more: %v", err)
		m.met.meets("a mode for a file with another number")
	}
	t.isLate = false
	if m.fails(what, began, err) {
		t.also = append(t.also, mode) // it can have happened
	} else {
		t.mode, t.also = mode, nil
	}
	for _, h := range m.open { // of whoever goes on with what was there before, the next version is not open to more people either, see setModeThere
		if mode == secret && h.thing.lost == "somebody" && h.thing.was == path && !slices.Contains(h.thing.also, mode) {
			h.thing.also = append(h.thing.also, mode)
		}
	}
	return true
}

// cuts gives a file another size without having it open.
func (m *volumeModel) cuts(u *modelUser, path string) bool {
	t := m.disk[path]
	if t == nil || !m.isFree(path) || plainSize(t.text) == 0 {
		return false
	}
	if !m.learns(u, path) {
		return true
	}
	size := int64(m.random.IntN(int(plainSize(t.text))))
	i, began, how := m.view(path), time.Now(), volume.Access{Write: true, Size: &size}
	what := fmt.Sprintf("a cut: program %d in volume %d, %s to %d", u.PID, i, path, size)
	m.meets(what, path)
	m.say("%s", what)
	f, err := m.opens(u, i, path, how)
	if m.isUnwritable(path, how, err) || m.fails(what, began, err) {
		m.partsAllTheSame(path)
		m.refuses(t, nil)
		return true
	}
	m.spoolDisk.works()
	m.last = path
	h := m.has(u, i, f, path, how)
	m.parts(h)
	t.writes(h, t.text[:size])
	m.brings(path, modelSeen{t, t.count})
	u.sees(path, t)
	m.closes(h)
	return true
}

func (m *volumeModel) renames(u *modelUser, from, to string) bool {
	t, over := m.disk[from], m.disk[to]
	folder, _ := split(to)
	if t == nil || to == "" || from == to || isBelow(to, from) || isBelow(from, to) || !m.isFree(from) || !m.isFree(to) || folder != "" && m.disk[folder] == nil {
		return false
	}
	if over != nil && (over.kind == wire.Folder || t.kind == wire.Folder) { // the kernel, or a program that looks before, says no
		return false
	}
	if m.isOpen && t.kind == wire.File && !u.knows(from, t) { // or it means what is there, and that can be what somebody else has just saved
		m.reads(u, from)
	}
	if !m.learns(u, from) || !m.learns(u, to) || m.disk[from] != t || !m.isFree(from) || !m.isFree(to) || m.t.Failed() {
		return true
	}
	m.leavesDisputes(from)
	m.leavesDisputes(to)
	i := m.view(from, to)
	isCovered := false
	s := &modelStep{what: fmt.Sprintf("a rename: program %d in volume %d, %s to %s", u.PID, i, from, to), paths: []string{from, to},
		after:   func(d modelDisk) modelDisk { return d.renamed(from, to) },
		isKnown: t.kind == wire.File && u.knows(from, t), knowsTarget: over != nil && u.knows(to, over), over: over}
	was, hadSeen := u.seen[from]
	s.does = func() {
		if over != nil && over.isOurs && len(over.writers) == 0 && over.whole != nil && s.began.Sub(over.since) > changes.Settle {
			m.keeps(over.text, "was replaced at "+to)
		}
		if over != nil {
			if over.noSize && isCovered { // what somebody else has saved meanwhile has taken its place already
				over.loses("somebody", to)
			} else if over.noSize { // nobody can prove that it is what the program has seen, so both stay
				m.steps = append(m.steps, &modelStep{what: "a rename over a file without a size: " + to, paths: []string{to}, isUnknown: true, began: time.Now(),
					visit: &modelVisit{is: over, had: over.text, isThere: true}})
			} else if other := m.isDiverted(to, over); s.isVisited && other != "" {
				m.disk = m.disk.with(other, over)
				t.puts = over
			} else {
				over.loses("replaced", to)
			}
			t.replaces(over)
		} else if seen, hasSeen := u.seen[to]; hasSeen && seen.modelThing != t && isBeside(m.pathOf(seen.modelThing), to) {
			t.puts = seen.modelThing // the program has deleted what somebody else had put in its place, and goes on with its own
		}
		if m.last, t.isLate = to, t.isLate || s.isUnknown; s.isUnknown { // nobody has told the core that the program means what is there now
			for _, h := range slices.Clone(m.open) { // what it writes to such a file would go to the folder of before
				if h.thing.lost == "replaced" && h.thing.was != from && isBelow(h.thing.was, from) {
					m.closes(h)
				}
			}
			return
		}
		if t.kind == wire.File {
			now, hasSeen := u.seen[from]
			delete(u.seen, from)
			delete(u.seen, to)
			m.brings(to, modelSeen{t, s.count})
			if hasSeen && now.modelThing != t && (!hadSeen || now != was) { // it has written to another file meanwhile that it knows under the old name
				m.met.meets("a program has confused itself")
				u.seen[to] = now
			} else if s.isKnown || !m.isOpen { // if it has not seen it, it means what is there
				u.seen[to] = modelSeen{t, s.count} // and not what others have written meanwhile
			}
		}
		for _, other := range m.users {
			if t.kind == wire.File {
				break
			}
			for path, seen := range other.seen {
				if isBelow(path, from) {
					delete(other.seen, path)
					other.seen[to+strings.TrimPrefix(path, from)] = seen
				}
			}
		}
		for _, h := range m.open { // see modelThing.was
			if isBelow(h.path, from) {
				h.path = to + strings.TrimPrefix(h.path, from)
			}
			if h.thing.lost != "" && h.thing.was != from && isBelow(h.thing.was, from) {
				h.thing.was = to + strings.TrimPrefix(h.thing.was, from)
			}
		}
	}
	if t.kind == wire.File {
		s.writes, s.count = t, t.count
		s.visited = func(is *modelThing) { t.replaces(is); isCovered = true }
	}
	// A file without a size cannot take the place of another one: nobody could say which of the two has the name. Nor can one that somebody else has taken
	// away at the server.
	isGone := func() (is bool) {
		m.files.set(func() { is = m.server().files[from] == nil })
		return is
	}
	wasGone := isGone()
	s.refused = func(err error) bool {
		if wire.CodeOf(err) == wire.CodeChanged && s.isKnown && u.isOld(from, t) { // as above
			m.met.meets("a program has confused itself")
			return true
		}
		return wire.CodeOf(err) == wire.CodeExists && over != nil && (t.noSize || over.noSize || wasGone || isGone())
	}
	m.begin(s, func(ctx context.Context) error {
		above, name, err := m.at(i, from)
		if err != nil {
			return err
		}
		target, newName, err := m.at(i, to)
		if err != nil {
			return err
		}
		return m.views[i].Rename(ctx, above, name, target, newName, false, u.Program)
	})
	return true
}

// spells makes a file whose name is that of another one, but for the case. For some servers that is the same name.
func (m *volumeModel) spells(u *modelUser, path string) bool {
	folder, name := split(path)
	other := join(folder, strings.ToUpper(name))
	if path == "" || other == path || m.disk[other] != nil || !m.isFree(folder) || !m.isFree(path) {
		return false
	}
	ignoresCase := false
	m.files.set(func() { ignoresCase = m.server().names.IgnoreCase })
	if !ignoresCase {
		return m.saves(u, other, volume.Access{Write: true, Empty: true, Mode: 0o644})
	}
	i, began := m.view(path), time.Now()
	what := fmt.Sprintf("another spelling: program %d in volume %d, %s", u.PID, i, other)
	m.meets(what, path)
	m.say("%s", what)
	f, err := m.opens(u, i, other, volume.Access{Write: true, Empty: true, Mode: 0o644})
	switch {
	case err == nil:
		f.Close()
		m.wrong("%s: the folder has two names now that are one for the server", what)
	case wire.CodeOf(err) != wire.CodeExists:
		m.fails(what, began, err)
	}
	return true
}

func (m *volumeModel) removes(u *modelUser, path string) bool {
	t := m.disk[path]
	if t == nil || !m.isFree(path) {
		return false
	}
	m.leavesDisputes(path)
	i, isOld := m.view(path), u.isOld(path, t)
	s := &modelStep{what: fmt.Sprintf("a deletion: program %d in volume %d, %s", u.PID, i, path), paths: []string{path},
		after:   func(d modelDisk) modelDisk { return d.without(path) },
		isKnown: u.knows(path, t) || isOld, insists: isOld, count: t.count}
	m.files.set(func() { s.had = m.server().files[path] })
	s.does = func() {
		if t.isOurs && len(t.writers) == 0 && t.whole != nil && s.began.Sub(t.since) > changes.Settle { // an editor makes some files for a moment
			m.keeps(t.text, "was deleted at "+path)
		}
		if other := m.isDiverted(path, t); s.isVisited && other != "" { // so what somebody else has saved was deleted
			m.disk = m.disk.with(other, t)
		} else {
			t.loses("deleted", path)
		}
	}
	// What a program writes to its open file after the deletion has begun can be a new version, and that stays.
	count := t.count
	s.stays = func() bool {
		if t.count == count {
			return false
		}
		synctest.Wait() // until the volumes have heard of the end too
		folder, name, err := m.at(i, path)
		if err == nil {
			_, err = m.views[i].Look(m.t.Context(), folder, name)
		}
		if c, _ := m.changeAt(path); err == nil && c.Whole == 0 {
			t.whole = nil // that has gone, and only the new one is there
		}
		return err == nil
	}
	m.begin(s, func(ctx context.Context) error {
		folder, name, err := m.at(i, path)
		if err != nil {
			return err
		}
		err = m.views[i].Remove(ctx, folder, name, u.Program)
		if err != nil && wire.CodeOf(err) == wire.CodeChanged && isOld { // it has seen another one, so it has to say it once more
			err = m.views[i].Remove(ctx, folder, name, u.Program)
		}
		return err
	})
	return true
}

func (m *volumeModel) makes(u *modelUser, path string) bool {
	if m.disk[path] != nil || !m.isFree(path) {
		return false
	}
	i := m.view(path)
	s := &modelStep{what: fmt.Sprintf("a new folder: program %d in volume %d, %s", u.PID, i, path), paths: []string{path}, isUntold: true,
		after: func(d modelDisk) modelDisk { return d.with(path, &modelThing{kind: wire.Folder}) }}
	m.begin(s, func(ctx context.Context) error {
		folder, name, err := m.at(i, path)
		if err != nil {
			return err
		}
		_, err = m.views[i].MakeFolder(ctx, folder, name, fs.FileMode(0o755), u.Program)
		return err
	})
	return true
}

func (m *volumeModel) removesFolder(path string) bool {
	isKept := func(h *modelHandle) bool { return h.thing.lost == "replaced" && isBelow(h.thing.was, path) } // what it writes would have no folder
	if path == "" || !m.isFree(path) || slices.ContainsFunc(m.open, isKept) {
		return false
	}
	m.leavesDisputes(path)
	isEmpty, i := len(m.disk.in(path)) == 0 && !m.hasPlain(path), m.view(path)
	s := &modelStep{what: fmt.Sprintf("a deletion of a folder: volume %d, %s", i, path), paths: []string{path},
		after:   func(d modelDisk) modelDisk { return d.without(path) },
		refused: func(err error) bool { return !isEmpty && errors.Is(err, volume.ErrNotEmpty) }}
	if isEmpty {
		s.does = func() {}
	} else {
		s.does = func() { m.wrong("%s: it was not empty, and it is gone", s.what) }
	}
	m.begin(s, func(ctx context.Context) error {
		folder, name, err := m.at(i, path)
		if err != nil {
			return err
		}
		return m.views[i].RemoveFolder(ctx, folder, name, volume.Program{})
	})
	return true
}
