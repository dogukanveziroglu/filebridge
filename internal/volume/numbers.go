package volume

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file says which file or folder something at the server is, see Node.File. For the system, two files with one number are one: it shows what it has
// kept of the wrong one, and what a program saves goes there. A server says only the size and the time of a file, and two files can have the same ones,
// as those from an archive do.

const (
	// mostTouched is of how many places memory knows that a step has taken something away there, or has brought something.
	mostTouched = 20_000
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
	// taken are numbers that were made of the place and went along with a change that has got the name of a conflict, or that people have sent
	// somewhere else. No program has done that, so what is at the place keeps its number, but nothing gets one of these.
	taken []string
	when  time.Time
}

// home is what the number at a place is made of: the connection, the folders and the name. The caller holds the lock.
func (w *writes) home(at wire.Location) string {
	folder, name := folderAndName(at)
	return w.idOf(folder) + "/" + name
}

// idOf is what the number of a folder is made of, and everything that is in it: the first place at which it was. The caller holds the lock.
func (w *writes) idOf(folder wire.Location) string {
	switch {
	case folder.Path == "":
		return folder.Connection + ":"
	case len(w.touches) == 0:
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
	file := fileOf(home+is.mark(), wire.File, version)
	if is.id != "" && is.version == version {
		file = is.id
	}
	for slices.Contains(is.taken, file) {
		file += again
	}
	return file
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
	w.touched(w.home(at), touch{turn: w.turn, when: when})
}

// removes is vacates for a folder that a program has removed, with its id. What was in it never comes back under its number, so nobody has to know that
// any more. The caller holds the lock.
func (w *writes) removes(folder wire.Location, id string) {
	w.vacates(folder, time.Now())
	isInIt := func(home string) bool {
		rest, isBelow := strings.CutPrefix(home, id+"/")
		return isBelow && !strings.HasPrefix(rest, "/") // that is a later folder at the same place
	}
	maps.DeleteFunc(w.touches, func(home string, _ touch) bool { return isInIt(home) })
	w.order = slices.DeleteFunc(w.order, isInIt)
}

// carries is for what a program has given another name. id and version go along, see touch. The caller holds the lock.
func (w *writes) carries(from, to wire.Location, id, version string) {
	now := time.Now()
	w.vacates(from, now)
	w.turn++
	w.touched(w.home(to), touch{turn: w.turn, id: id, version: version, when: now})
}

// takes says that a change has another place by now, and has its number from the one before, see touch. The caller holds the lock.
func (w *writes) takes(file string, now wire.Location) {
	home, _, ok := madeOf(file)
	if !ok || home == w.home(now) { // or its folder has another name, with everything in it
		return
	}
	is := w.touches[home]
	is.taken = append(slices.Clone(is.taken), file)
	w.touched(home, is)
}

// madeOf returns the home of a number, and the highest turn in it. false: it is a number of its own, see ownFile, and nobody gets that twice.
func madeOf(file string) (home string, turn int, ok bool) {
	for strings.HasSuffix(file, again) {
		file = strings.TrimSuffix(file, again)
	}
	parts := strings.Split(file, "\x00")
	if len(parts) != 3 || parts[0] != string(wire.File) {
		return "", 0, false
	}
	for i, part := range strings.Split(parts[1], turnMark) {
		digits, _, isFolder := strings.Cut(part, "/")
		if n, err := strconv.Atoi(digits); i > 0 && err == nil {
			turn = max(turn, n)
		}
		if i == 0 || isFolder {
			home = strings.TrimPrefix(home+turnMark+part, turnMark)
		}
	}
	return home, turn, true
}

func (w *writes) touched(home string, is touch) {
	if _, isKnown := w.touches[home]; isKnown {
		i := slices.Index(w.order, home)
		w.order = slices.Delete(w.order, i, i+1)
	}
	w.touches[home] = is
	if w.order = append(w.order, home); len(w.order) > mostTouched {
		delete(w.touches, w.order[0])
		w.order = slices.Delete(w.order, 0, 1)
	}
}

// touchesAfter notes that a step has taken something away or has given it another name, also one of people. If a program waits for it, that has said so already,
// or says in a moment what goes along.
func (w *writes) touchesAfter(news *changes.News) {
	places := slices.Concat(news.Gone, news.Touched)
	if len(news.Gone) > 0 { // otherwise it is a file of ours, which has a number
		places = slices.AppendSeq(places, maps.Keys(news.Came))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, at := range places {
		if w.touches[w.home(at)].when.Before(news.When) && !w.isFrom(folderOf(at), news.When) {
			w.vacates(at, news.When)
		}
	}
	for _, at := range news.Touched { // and nobody knows what is there now, so whoever asks next looks at the server
		w.anotherAt(at, news.When)
		w.forgetsBelow(at, false, news.When)
		folder, name := folderAndName(at)
		delete(w.own[folder], name)
		delete(w.sent[folder], name)
		for _, l := range slices.Collect(maps.Values(w.lists)) {
			if l.at == folder {
				w.remove(l)
				w.keepNames(l)
			}
		}
	}
}

// reserves is for the numbers that the tables have from the last engine. A file that programs have changed keeps its number under another name, and in
// this engine nobody else may get that. The caller holds the lock.
func (w *writes) reserves(all []changes.Numbered) {
	for _, is := range all {
		w.takes(is.File, is.At)
		_, turn, _ := madeOf(is.File)
		w.turn = max(w.turn, turn) // the next ones are higher
	}
}
