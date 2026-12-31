package volume

import (
	"container/list"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file says which file or folder something at the server is, see Node.File. For the system, two files with one number are one: it shows what it has
// kept of the wrong one, and what a program saves goes there. A server says only the size and the time of a file, and two files can have the same ones,
// as those from an archive do.

const (
	// mostTouched is of how many places memory knows that a step has taken something away there, or has brought something.
	mostTouched = 20_000
	// mostTaken is how many numbers it knows that nothing else gets.
	mostTaken = 50_000
	// turnMark is in front of the turn of a place. No name is empty, so no path has it.
	turnMark = "//"
	// again is at the end of a number whose first form is taken.
	again = "\x00again"
)

// touch is what the last such step has left at a place.
type touch struct {
	// turn becomes a part of every number that is made of the place from then on. So nothing gets the number of what was there before.
	turn int
	// id goes along with what a program has given another name, as on a disk: for a folder what its number is made of, because a shell can stand in it,
	// and for a file the number, as long as the server has that version of it.
	id, version string
	when        time.Time
	spot        *list.Element // in writes.touched
}

// rank is the list in which it stands: what lets something keep its number, such as a folder with everything in it, is forgotten last.
func (is touch) rank() int {
	if is.id == "" {
		return 0
	}
	return 1
}

// takenNumber is one that nothing else gets.
type takenNumber struct {
	file        string
	isRewritten bool // by a program here, so what the server has had is another file
}

// home is what the number at a place is made of: the connection, the folders and the name. The caller holds the lock.
func (w *writes) home(at wire.Location) string {
	if at.Path == "" { // a step can have put another folder where a connection begins that is built on it
		return at.Connection + ":"
	}
	folder, name := folderAndName(at)
	return w.idOf(folder) + "/" + name
}

// idOf is what the number of a folder is made of, and everything that is in it: the first place at which it was. The caller holds the lock.
func (w *writes) idOf(folder wire.Location) string {
	if len(w.touches) == 0 && folder.Path != "" {
		return folder.Connection + ":/" + folder.Path
	}
	home := w.home(folder)
	is := w.touches[home]
	if is.id != "" && is.version == "" {
		return is.id
	}
	return home + is.mark()
}

// numberOf is Node.File of a file at the server, unless it is one of ours. The caller holds the lock.
func (w *writes) numberOf(at wire.Location, version string) string {
	home := w.home(at)
	is := w.touches[home]
	if is.id != "" && is.version == version {
		return is.id
	}
	file := fileOf(home+is.mark(), wire.File, version)
	for {
		if _, isTaken := w.taken[file]; !isTaken {
			return file
		}
		file += again
	}
}

func (is touch) mark() string {
	if is.turn == 0 {
		return ""
	}
	return turnMark + strconv.Itoa(is.turn)
}

// vacates is for a place whose file or folder is not there any more, or is another one. A program can still have the old one open. The caller holds
// the lock.
func (w *writes) vacates(at wire.Location, when time.Time) {
	w.turn++
	w.touch(w.home(at), touch{turn: w.turn, when: when})
}

// removes is vacates for a folder that a program has removed, with its id. What was in it never comes back under its number, so nobody has to know that
// any more. The caller holds the lock.
func (w *writes) removes(folder wire.Location, id string) {
	w.vacates(folder, time.Now())
	var others []string // folders that were in it once, and are somewhere else by now with everything that is in them
	for _, is := range w.touches {
		if is.version == "" && strings.HasPrefix(is.id, id+"/") {
			others = append(others, is.id+"/")
		}
	}
	isInIt := func(home string) bool {
		rest, isBelow := strings.CutPrefix(home, id+"/")
		return isBelow && !strings.HasPrefix(rest, "/") && // that is a later folder at the same place
			!slices.ContainsFunc(others, func(other string) bool { return strings.HasPrefix(home, other) })
	}
	maps.DeleteFunc(w.touches, func(home string, is touch) bool {
		isGone := isInIt(home)
		if isGone {
			w.touched[is.rank()].Remove(is.spot)
		}
		return isGone
	})
}

// carries is for what a program has given another name. id and version go along, see touch, but not if a program has rewritten the file meanwhile. The
// caller holds the lock.
func (w *writes) carries(from, to wire.Location, id, version string) {
	now := time.Now()
	switch {
	case w.isRewritten(id):
		id, version = "", ""
	case version != "":
		w.takes(id, false)
	}
	w.vacates(from, now)
	w.turn++
	w.touch(w.home(to), touch{turn: w.turn, id: id, version: version, when: now})
}

// staysAt returns what carries has noted at a place last, if that is a file: another change has its place, and at the server nothing is different. The caller
// holds the lock.
func (w *writes) staysAt(at wire.Location) (file, version string) {
	if is := w.touches[w.home(at)]; is.version != "" {
		return is.id, is.version
	}
	return "", ""
}

// takes says that nothing else gets a number that was made of a place, whatever comes there: the file has another place by now, or another content.
// The caller holds the lock.
func (w *writes) takes(file string, isRewritten bool) {
	if _, ok := madeOf(file); !ok {
		return
	}
	if spot := w.taken[file]; spot != nil {
		w.numbers.MoveToBack(spot)
		is := spot.Value.(*takenNumber)
		is.isRewritten = is.isRewritten || isRewritten
		return
	}
	w.taken[file] = w.numbers.PushBack(&takenNumber{file, isRewritten})
	for range w.numbers.Len() - mostTaken {
		oldest := w.numbers.Front()
		is := oldest.Value.(*takenNumber)
		if w.files[is.file] != nil || len(w.readers[is.file]) > 0 { // a program can have it open for weeks
			w.numbers.MoveToBack(oldest)
			continue
		}
		w.numbers.Remove(oldest)
		delete(w.taken, is.file)
	}
}

func (w *writes) isRewritten(file string) bool {
	spot := w.taken[file]
	return spot != nil && spot.Value.(*takenNumber).isRewritten
}

// rewrites is for the moment in which a program changes a file that was as the server has it. From then on, the number is that of what programs have
// here. If the version before it comes back, because the change was given up or somebody has put it there again, that is another file: a program can
// have the changed one open. The caller holds the lock.
func (w *writes) rewrites(file string) {
	if _, isTaken := w.taken[file]; isTaken { // it has another name than at first
		for home, is := range w.touches {
			if is.id == file && is.version != "" {
				is.id, is.version = "", ""
				w.touch(home, is)
			}
		}
	}
	w.takes(file, true)
}

// madeOf returns the highest turn in a number that was made of a place. false: it is a number of its own, see ownFile, and nobody gets that twice.
func madeOf(file string) (turn int, ok bool) {
	for strings.HasSuffix(file, again) {
		file = strings.TrimSuffix(file, again)
	}
	parts := strings.Split(file, "\x00")
	if len(parts) != 3 || parts[0] != string(wire.File) {
		return 0, false
	}
	for i, part := range strings.Split(parts[1], turnMark) {
		digits, _, _ := strings.Cut(part, "/")
		if n, err := strconv.Atoi(digits); i > 0 && err == nil {
			turn = max(turn, n)
		}
	}
	return turn, true
}

func (w *writes) touch(home string, is touch) {
	if old, isKnown := w.touches[home]; isKnown {
		w.touched[old.rank()].Remove(old.spot)
	}
	is.spot = w.touched[is.rank()].PushBack(home)
	if w.touches[home] = is; len(w.touches) <= mostTouched {
		return
	}
	oldest := w.touched[0]
	if oldest.Len() == 0 {
		oldest = w.touched[1]
	}
	delete(w.touches, oldest.Remove(oldest.Front()).(string))
}

// touchesAfter notes that a step has taken something away, has given it another name or has sent it, also one of people. If a program waits for it, that has
// said so already, or says in a moment what goes along.
func (w *writes) touchesAfter(news *changes.News) {
	// What a program has saved has its own number, but not where programs can only read: there it is one more file at this place.
	places := slices.AppendSeq(slices.Clone(news.Gone), maps.Keys(news.Came))
	w.mu.Lock()
	defer w.mu.Unlock()
	isNews := func(at wire.Location) bool {
		return w.touches[w.home(at)].when.Before(news.When) && !w.isFrom(folderOf(at), news.When)
	}
	for _, at := range places {
		if isNews(at) {
			w.vacates(at, news.When)
		}
	}
	for _, t := range news.Timed { // where programs can only read, it is another file now, and one with that time can have been there before
		if isNews(t.At) {
			w.vacates(t.At, news.When)
		}
	}
	for _, at := range news.Touched {
		for _, at := range w.spellings(at) {
			w.latesEnd(at, news.When)
			if news.IsNew && !w.pairs.has(at) && len(w.openAt(at)) == 0 {
				w.outdates(at, news.When, true)
				continue // a large copy would push all other places out of memory
			}
			if isNews(at) {
				w.vacates(at, news.When)
				w.goesAway(at, news.When)
			}
			// What is there now can look like what programs have seen or have open. What they save must not replace it without a word.
			if !news.IsBack {
				w.pairs.drops(at, news.When)
			}
			w.changedBy(at, news.When)
		}
	}
	for _, n := range news.Changes {
		if e := w.edits[n]; e != nil && len(news.Touched) > 0 {
			e.base = e.base.InDoubt()
			for h := range e.handles {
				h.read = h.read.InDoubt()
			}
		}
	}
}

// changedBy is for a place where a step of people has put something else, or from which it has taken something. The caller holds the lock.
func (w *writes) changedBy(at wire.Location, when time.Time) {
	w.anotherAt(at, when)
	w.forgetsBelow(at, false, when)
	folder, name := folderAndName(at)
	if w.own[folder][name].at.After(when) { // a program was there since, and the table knows whether this is its file
		delete(w.sent, folder)
		return
	}
	delete(w.sent[folder], name)
	delete(w.own[folder], name)
	w.outdates(at, when, false)
}

// outdates says that the lists from before a moment know nothing about a place. Whoever asks for this name next looks at the server, and so does whoever wants
// all of the folder. The lists stay good for all other names: people can delete or replace thousands of files, and a file manager can look at that folder over
// a slow server meanwhile. If the place isNew, one note does for all such files of a folder: there can be millions, and a name that is not in a list is soon
// asked for anyway. The caller holds the lock.
func (w *writes) outdates(at wire.Location, when time.Time, isNew bool) {
	folder, name := folderAndName(at)
	for _, place := range []wire.Location{folder, at} {
		for l := range w.listed[place] {
			shown := l.key.view.shown(name)
			if place == folder && l.key.name != "" || place == at && l.key.name != shown {
				continue
			}
			if isNew && place == folder {
				shown = newNames
			}
			if l.others == nil {
				l.others = map[string]time.Time{}
			}
			if when.After(l.others[shown]) { // the news of two files can come in another order
				l.others[shown] = when
			}
		}
	}
}

// spellings returns a place, or if a folder does not have the name, those in it that are the same one for a server that ignores case: people can write a
// name in another way than the server. The caller holds the lock.
func (w *writes) spellings(at wire.Location) []wire.Location {
	folder, name := folderAndName(at)
	all := []wire.Location{at}
	for l := range w.listed[folder] {
		is := l.known()
		if l.key.name != "" || is == nil {
			continue
		}
		if _, isThere := is.by[l.key.view.shown(name)]; isThere {
			return all[:1]
		}
		if shown, isThere := is.spelled()[names.Key(name, true)]; isThere {
			other := wire.Location{Connection: at.Connection, Path: join(folder.Path, is.entries[is.by[shown]].Name)}
			if !slices.Contains(all, other) {
				all = append(all, other)
			}
		}
	}
	return all
}

// reserves is for the numbers that the tables have from the last engine. Those are of files that programs have changed, also under another name, and in
// this engine nobody else may get them. The caller holds the lock.
func (w *writes) reserves(files []string) {
	for _, file := range files {
		w.takes(file, true)
		turn, _ := madeOf(file)
		w.turn = max(w.turn, turn) // the next ones are higher
	}
}
