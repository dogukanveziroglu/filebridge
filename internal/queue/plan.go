package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// retryPauses are the pauses after the failed attempts of one item. After the last attempt,
// the item has failed.
var retryPauses = []time.Duration{firstPause, 30 * time.Second}

// rules returns how names are compared at a place.
func (s *Service) rules(ctx context.Context, r *run, at wire.Location) (Names, error) {
	names, known := s.knownNames(at)
	if known {
		return names, nil
	}
	err := s.ask(ctx, r, func() (err error) {
		names, err = s.learnNames(ctx, at)
		return err
	}, at)
	return names, err
}

func (s *Service) knownNames(at wire.Location) (names Names, known bool) {
	way := s.wayTo(at)
	s.mu.Lock()
	defer s.mu.Unlock()
	names, known = s.names[way]
	return names, known
}

// learnNames asks how names are compared at a place, and remembers it for all to which the same connections lead. If the user changes one of
// these meanwhile, it asks again.
func (s *Service) learnNames(ctx context.Context, at wire.Location) (Names, error) {
	for {
		way := s.places.Depends(at)
		if root := (wire.Location{Connection: at.Connection}); slices.Equal(way, s.places.Depends(root)) {
			at = root
		}
		s.mu.Lock()
		began := s.lastChange(way)
		s.mu.Unlock()
		names, err := s.files.Names(ctx, at)
		if err != nil {
			return Names{}, err
		}
		s.mu.Lock()
		isNew := s.lastChange(way) == began
		if isNew {
			s.names[strings.Join(way, wayEnd)] = names
		}
		s.mu.Unlock()
		if isNew {
			return names, nil
		}
	}
}

// list reads a folder.
func (s *Service) list(ctx context.Context, r *run, at wire.Location) (listing wire.Listing, err error) {
	err = s.ask(ctx, r, func() (err error) {
		listing, err = s.files.List(ctx, at)
		return err
	}, at)
	return listing, err
}

// planStep does one step for a folder, or for something that the user chose.
func (s *Service) planStep(ctx context.Context, r *run, m *memory, stage string) {
	var t transfer
	var it item
	err := s.begun(r, s.write(r, func(tx *sql.Tx) (err error) {
		if it, err = r.begin(tx, stage); err != nil {
			return err
		}
		t, err = transferByNumber(tx, it.transfer)
		return err
	}))
	if err != nil {
		return
	}
	about := []item{it}
	switch {
	case stage == stateMake:
		err = s.makeFolder(ctx, r, t, it)
	case it.kind == "":
		about, err = s.identify(ctx, r, t, m, it)
	default:
		err = s.readFolder(ctx, r, t, m, it)
		if t.takesAway() && isGivenUp(it, err) {
			m.top = nil
			s.refuse(ctx, r, t, it, err)
			return
		}
	}
	if err != nil {
		m.top = nil // it can hold names that were not written down
		var changes []statement
		for _, it := range about {
			changes = append(changes, s.outcome(it, stage, err))
		}
		_ = s.write(r, func(tx *sql.Tx) error { return exec(tx, changes...) })
	}
}

// conclude writes down that a step for an item has not succeeded, and what comes next. More
// statements belong to the same change.
func (s *Service) conclude(r *run, it item, back string, err error, more ...statement) {
	changes := append(append(more, s.outcome(it, back, err)), it.tellTrash()...)
	_ = s.write(r, func(tx *sql.Tx) error { return exec(tx, changes...) })
}

// outcome is the change of an item after a step that has not succeeded. The item goes back to
// the state back if there is a next attempt.
func (s *Service) outcome(it item, back string, err error) statement {
	next, attempts, notBefore, reason := back, it.attempts, time.Time{}, it.reason
	switch {
	case unsettled(err):
	case errors.As(err, new(held)):
		// All others go first when the gate opens. It may be this item that ends the connection
		// each time.
		notBefore, reason = time.Now(), s.payload(err)
	case errors.Is(err, ErrAtWork): // for as long as it takes
		notBefore, reason = time.Now().Add(retryPauses[len(retryPauses)-1]), s.payload(err)
	case errors.Is(err, errWaits): // the same, see comesAfter
		notBefore = time.Now().Add(retryPauses[0])
	case errors.As(err, new(leftOut)):
		next, reason = skipped, s.payload(err)
	case errors.As(err, new(savedAgain)): // the copy was good, so all attempts are left for real errors
		reason = s.payload(err)
	case cannotGoOn(err): // see giveUp for the reason
	default:
		reason = s.payload(err)
		attempts++
		switch {
		case it.how == byCopy && reason.Code == wire.CodeBadRequest && (it.state != stateScan || it.kind == dir):
			next = skipped // the target cannot have a file of that name, or the folder is one of the engine
		case hopeless(reason.Code) || errors.As(err, new(lasting)) || attempts > len(retryPauses):
			next = failed
		default:
			notBefore = time.Now().Add(retryPauses[attempts-1])
		}
	}
	return sqlf("UPDATE items SET state = ?, attempts = ?, not_before = ?, starts = 0, error = ?, size = ?, mtime = ? WHERE n = ? AND state = ?",
		next, attempts, packMoment(notBefore), packReason(reason), packSize(it.size), packTime(it.mtime), it.n, it.state)
}

// unsettled is true for errors that say nothing about an item.
func unsettled(err error) bool {
	return errors.Is(err, errInterrupted) || errors.Is(err, errStale)
}

// hopeless is true for errors that the next attempt would get again.
func hopeless(code wire.Code) bool {
	switch code {
	case wire.CodeNotFound, wire.CodePathNotFound, wire.CodeNotAFolder, wire.CodeBadRequest,
		wire.CodeExists, wire.CodeChanged, wire.CodeCannotMove, wire.CodeCannotWrite, wire.CodeNotCopied:
		return true
	}
	return false
}

// lasting marks an error that the next attempt would get again, although its code does not say so.
type lasting struct{ error }

func (l lasting) Unwrap() error { return l.error }

// listSource is list for a folder that is copied. All others wait until it was read. If the user has
// no right to read a folder of this computer, that does not change by itself.
func (s *Service) listSource(ctx context.Context, r *run, at wire.Location) (wire.Listing, error) {
	listing, err := s.list(ctx, r, at)
	if wire.CodeOf(err) == wire.CodeRemoteDenied && s.files.IsLocal(at) {
		err = lasting{err}
	}
	return listing, err
}

// chosen is what the planner knows about the things that the user has chosen. A shell can name
// thousands of files of one folder, and that folder is read only once for all of them.
type chosen struct {
	wanted  map[wire.Location]bool
	folders map[wire.Location]bool // those above them that were read
	// entries can have two for one path: object stores can have a file and a folder of the same
	// name. The path does not say which one was meant, so both are copied.
	entries map[wire.Location][]wire.Entry
	// before has the number of the item that goes right before another one, if both want the same name in a
	// transfer that replaces files. One that has exactly its own name at the target goes first.
	before map[int64]int64
	// originals has what the client has shown of the things that go to another connection, by the numbers of the items of
	// their copies.
	originals map[int64]seen
}

// mostTogether is how many of them are written down in one step.
const mostTogether = 1000

// identify finds out what the user has chosen, and decides the names at the target. It begins
// with one thing and goes on with the next ones, as long as no other folder has to be read. It
// returns those that an error is about.
func (s *Service) identify(ctx context.Context, r *run, t transfer, m *memory, it item) ([]item, error) {
	first := []item{it}
	names, err := s.top(ctx, r, t, m)
	if err != nil {
		return first, err
	}
	next := first
	err = s.read(r, func(tx *sql.Tx) (err error) {
		if m.chosen == nil {
			if m.chosen, err = findChosen(tx, t, names); err != nil {
				return err
			}
		}
		// In the order of the scheduler, which has already taken the first one.
		more, err := list(tx, scanItem, "SELECT "+itemColumns+` FROM items INDEXED BY items_to_do WHERE transfer = ? AND state = 'scan'
			AND source_connection = ? AND server = ? AND not_before <= ? AND kind = '' AND n <> ? ORDER BY not_before, n LIMIT ?`,
			t.n, it.source.Connection, it.server, time.Now().UnixMilli(), it.n, mostTogether-1)
		// Only those that need nothing else. If one of them waited for a gate that this step does not know, the step would begin again at once,
		// and so on for ever: two parts of a combine can be at one server, and only one of them encrypted.
		way := s.wayTo(it.source)
		next = append(next, slices.DeleteFunc(more, func(other item) bool { return s.wayTo(other.source) != way })...)
		return err
	})
	if err != nil {
		return first, err
	}
	if it.source.Path != "" && !m.chosen.folders[above(it.source)] {
		if err := s.readChosen(ctx, r, m.chosen, above(it.source)); err != nil {
			if unsettled(err) || errors.As(err, new(held)) {
				return first, err
			}
			// All that are in this folder have the same error, and nobody has to read it again.
			return slices.DeleteFunc(next, func(other item) bool { return above(other.source) != above(it.source) }), err
		}
	}
	var changes []func(*sql.Tx) error
	placed, trashes := map[int64]bool{}, map[wire.Location]error{}
	for _, it := range next {
		if it.source.Path != "" && !m.chosen.folders[above(it.source)] {
			break
		}
		var found []wire.Entry
		var err error
		if m.chosen.before[it.n] != 0 {
			err = s.comesAfter(r, m, it, func(tx *sql.Tx) ([]item, error) { return m.chosen.first(tx, it, placed) })
		}
		if err == nil {
			found, err = s.findSource(ctx, r, m.chosen, it.source)
		}
		if err == nil && t.takesAway() {
			found, err = s.lookForTime(ctx, r, it.source, found)
		}
		if err == nil && t.takesAway() {
			err = s.mayLeave(ctx, r, t, it, m.chosen.originals[it.n], found, trashes)
		}
		if unsettled(err) || errors.As(err, new(held)) {
			return first, err
		}
		if err == nil {
			err = s.placeChosen(t, names, found[0], &it)
		}
		if err != nil {
			change := s.outcome(it, stateScan, err)
			changes = append(changes, func(tx *sql.Tx) error { return exec(tx, change) })
			continue
		}
		placed[it.n] = true
		changes = append(changes, func(tx *sql.Tx) error {
			if err := skipUnfinished(tx, &it); err != nil {
				return err
			}
			err := expectOne(tx.Exec(`UPDATE items SET kind = ?, target_path = ?, state = ?, size = ?, mtime = ?, error = ?, inside = ?, existed = ?, seen = ?,
				attempts = 0, not_before = 0, starts = 0 WHERE n = ? AND state = 'scan' AND `+transferIsActive,
				it.kind, it.targetPath, it.state, packSize(it.size), packTime(it.mtime), packReason(it.reason), it.inside, it.existed, packSeen(it.seen), it.n))
			if err != nil {
				return err
			}
			return tell(tx, it)
		})
		if len(found) < 2 {
			continue
		}
		twin := item{transfer: t.n, source: it.source, server: it.server}
		if err := s.placeChosen(t, names, found[1], &twin); err != nil {
			return first, err
		}
		changes = append(changes, func(tx *sql.Tx) error {
			// If the transfer was not active any more, the change before this one has failed.
			if err := tx.QueryRow(insertItem, twin.values()...).Scan(&twin.n); err != nil {
				return err
			}
			return tell(tx, twin)
		})
	}
	return first, s.writeUntil(ctx, r, func(tx *sql.Tx) error {
		for _, change := range changes {
			if err := change(tx); err != nil {
				return err
			}
		}
		return nil
	})
}

// above is the folder that a file or folder is in.
func above(at wire.Location) wire.Location {
	at.Path, _ = split(at.Path)
	return at
}

// findChosen returns what the user has chosen and nobody has found yet, also what could not be read.
func findChosen(tx *sql.Tx, t transfer, names *folder) (*chosen, error) {
	all, err := list(tx, func(row scanner) (it item, err error) {
		return it, row.Scan(&it.n, &it.source.Connection, &it.source.Path)
	}, "SELECT n, source_connection, source_path FROM items WHERE transfer = ? AND state IN ('scan', 'failed') AND kind = '' ORDER BY n", t.n)
	if err != nil {
		return nil, err
	}
	c := &chosen{wanted: map[wire.Location]bool{}, folders: map[wire.Location]bool{}, entries: map[wire.Location][]wire.Entry{}, before: map[int64]int64{}}
	last := map[string]int64{} // by the key of the name
	for _, isLater := range []bool{false, true} {
		for _, it := range all {
			c.wanted[it.source] = true
			_, name := split(it.source.Path)
			if !t.replaces() || name == "" || names.isSpelledOtherwise(name) != isLater {
				continue
			}
			k := names.key(name)
			c.before[it.n], last[k] = last[k], it.n
		}
	}
	if t.takesAway() {
		c.originals = map[int64]seen{}
		originals, err := list(tx, scanItem, "SELECT "+itemColumns+" FROM items INDEXED BY items_by_place WHERE transfer = ? AND place = -1", t.n)
		if err != nil {
			return nil, err
		}
		for _, it := range originals {
			c.originals[it.parent] = it.seen
		}
	}
	return c, nil
}

// first returns those that go before an item, as far as nobody has found them yet.
func (c *chosen) first(tx *sql.Tx, it item, placed map[int64]bool) (others []item, err error) {
	for n := c.before[it.n]; n != 0 && !placed[n]; n = c.before[n] {
		other, err := itemByNumber(tx, n)
		if err != nil || other.kind != "" { // this one has waited for those before it
			return others, err
		}
		others = append(others, other)
	}
	return others, nil
}

// sameContents returns the folders whose content goes to the same place as that of a folder, and before it. In
// the target folder itself, what the user has chosen goes before everything else.
func (it item) sameContents(tx *sql.Tx) ([]item, error) {
	const query = "SELECT " + itemColumns + " FROM items INDEXED BY items_by_place WHERE transfer = ? AND place = ? AND "
	if it.contents() == 0 {
		return list(tx, scanItem, query+"(kind = '' AND state = 'scan' OR source_path = '' AND n < ?)", it.transfer, it.place, it.n)
	}
	return list(tx, scanItem, query+"(n = ? OR inside = ? AND n < ?)", it.transfer, it.place, it.inside, it.inside, it.n)
}

// unreadChosen returns what the user has chosen and nobody could read, by the key of its name at the target. If there is
// certainly nothing to copy, it is not among them.
func (s *Service) unreadChosen(r *run, transfer int64, names *folder) (map[string]wire.Location, error) {
	var all []item
	err := s.read(r, func(tx *sql.Tx) (err error) {
		all, err = list(tx, scanItem, "SELECT "+itemColumns+" FROM items WHERE transfer = ? AND state IN ('scan', 'failed') AND kind = ''", transfer)
		return err
	})
	unread := map[string]wire.Location{}
	for _, it := range all {
		if it.state == stateScan { // the user has just asked for another try, and it still goes first
			return nil, cmp.Or(err, errWaits)
		}
		if _, name := split(it.source.Path); !hopeless(it.reason.Code) {
			unread[names.key(name)] = it.source
		}
	}
	return unread, err
}

// comesAfter is for an item that gets the same place at the target as others that go before it, in a
// transfer that replaces files. find returns those. As long as one of them is still to be looked at, the item
// waits, and the error is errWaits. If one cannot be read, the item fails too. Otherwise a single
// failed request would be enough to replace a file by one that has come second the last time.
func (s *Service) comesAfter(r *run, m *memory, it item, find func(*sql.Tx) ([]item, error)) error {
	var others []item
	err := s.read(r, func(tx *sql.Tx) (err error) {
		others, err = find(tx)
		return err
	})
	if err != nil {
		return err
	}
	for _, other := range others {
		if other.state == stateScan {
			if m.behind == nil {
				m.behind = map[int64]wire.Location{}
			}
			m.behind[it.n] = other.source
			return errWaits
		}
	}
	for _, other := range others {
		// A folder with a problem was read in part. After a hopeless error there is certainly nothing to copy.
		if other.state == failed && other.problem == nil && !hopeless(other.reason.Code) {
			return lasting{wire.Errorf(wire.CodeRemoteError, "%q goes to the same place and comes first, but it could not be read, so nobody knows which of its files %q would replace",
				shown(other.source), shown(it.source))}
		}
	}
	return nil
}

// readChosen reads a folder and remembers what the user has chosen of it.
func (s *Service) readChosen(ctx context.Context, r *run, c *chosen, folder wire.Location) error {
	listing, err := s.listSource(ctx, r, folder)
	if err != nil {
		return err
	}
	c.folders[folder] = true
	for _, e := range listing.Entries {
		at := wire.Location{Connection: folder.Connection, Path: e.Path}
		switch {
		case !c.wanted[at]:
		case e.Kind == wire.Folder: // it goes first and keeps its name, as in Stat
			c.entries[at] = append([]wire.Entry{e}, c.entries[at]...)
		default:
			c.entries[at] = append(c.entries[at], e)
		}
	}
	return nil
}

// findSource returns what is at a path that the user has chosen: one entry, or a folder and a file.
func (s *Service) findSource(ctx context.Context, r *run, c *chosen, at wire.Location) ([]wire.Entry, error) {
	if at.Path == "" {
		return []wire.Entry{{Kind: wire.Folder}}, nil
	}
	if found := c.entries[at]; found != nil {
		isForeign := func(e wire.Entry) bool { return e.Kind == wire.Foreign } // nobody can choose one, but it can have the path of one of ours
		if ours := slices.DeleteFunc(slices.Clone(found), isForeign); len(ours) > 0 {
			return ours, nil
		}
		return found, nil
	}
	// Stat says why, or finds it because the server writes the name in another way.
	var found wire.Entry
	err := s.ask(ctx, r, func() (err error) {
		found, err = s.files.Stat(ctx, at)
		return err
	}, at)
	return []wire.Entry{found}, err
}

// placeChosen decides where one thing goes that the user has chosen.
func (s *Service) placeChosen(t transfer, names *folder, found wire.Entry, it *item) error {
	if found.Kind == wire.Folder && s.covering().holds(it.source, t.target, wire.Folder, names.ignoreCase) {
		return wire.Errorf(wire.CodeBadRequest, "%s", intoItself(it.source, t.operation))
	}
	it.kind, it.size, it.mtime, it.reason = string(found.Kind), found.Size, found.MTime, nil
	if it.source.Path == "" {
		it.targetPath, it.existed = t.target.Path, true
	} else {
		_, name := split(it.source.Path)
		names.place(it, t.target.Path, name, t)
	}
	return nil
}

// skipUnfinished leaves out the marker of a transfer that still works, and what it has half-copied.
// It is gone soon, and nobody wants a copy of it.
func skipUnfinished(tx *sql.Tx, it *item) error {
	_, name := split(it.source.Path)
	id, isPartial := partialID(name)
	if it.state != queued || !isPartial {
		return nil
	}
	ours, err := has(tx, "SELECT 1 FROM uploads WHERE id = ?", id)
	if ours {
		it.skip("%q belongs to a copy that has not ended yet", name)
	}
	return err
}

// A transfer keeps only so many warnings, because they are in every answer and event about it. New
// names leave room for the copies that nobody but the user can delete.
const (
	mostWarnings = 50
	mostNewNames = 10
)

// tell counts or warns about what the user has to know of something that he has chosen.
func tell(tx *sql.Tx, it item) error {
	if it.outdated {
		return countOutdated(tx, it.transfer, 1)
	}
	return tellName(tx, it)
}

// countOutdated counts files that were left out although the one at the target differs. In the
// list they look like those that need no copy, so the transfer has a warning with their number.
func countOutdated(tx *sql.Tx, transfer int64, files int) error {
	return exec(tx, sqlf("UPDATE transfers SET outdated = outdated + ? WHERE n = ?", files, transfer))
}

// tellName warns the user if something that he has chosen gets another name at the target. For
// what is inside of a folder, the list of items has to be enough.
func tellName(tx *sql.Tx, it item) error {
	if text := newNameText(it); text != "" {
		return warn(tx, it.transfer, mostNewNames, text)
	}
	return nil
}

// newNameText is what tellName says, or empty.
func newNameText(it item) string {
	_, name := split(it.source.Path)
	_, given := split(it.targetPath)
	if it.parent != 0 || name == "" || writeSlash(name, "／") == writeSlash(given, "／") || it.state == skipped || it.existed {
		return ""
	}
	if it.overOld() || it.state == unchanged {
		return "" // it has the name of the file at the target, which is only written in another way
	}
	return fmt.Sprintf("%q exists already at the target, so the copy is called %q.", name, given)
}

// newNames finds what newNameText says, and the words of finish for something that has moved. A name has its quotes, and what is in it cannot end them.
var newNames = regexp.MustCompile(`^"(?:[^"\\]|\\.)*" exists already (?:at the target, so the copy is|there, so it is) called "(?:[^"\\]|\\.)*"(?: now)?\.$`)

// countsOnlyNames reports whether all that the list of warnings had no room for are new names that somebody has asked for. Something else is
// only counted if there are mostWarnings, and unwarn takes back no more than the names in the list.
func countsOnlyNames(v wire.Transfer, t transfer) bool {
	return v.OnConflict == wire.KeepBoth && len(t.warnings) < mostWarnings-mostNewNames
}

// takeNotes takes out of the warnings what the user has chosen himself: with keep_both, he has said that a name can be another one. Otherwise
// everything that is copied for a second time would look as if something was wrong. What comes back from the trash has no such rule. The
// database keeps all of them together.
func takeNotes(v *wire.Transfer, t transfer) {
	v.Notes = []string{}
	v.Warnings = slices.DeleteFunc(slices.Clone(v.Warnings), func(text string) bool {
		isNote := newBegins.MatchString(text) // the copy is as good as any other
		if isNote {
			v.Notes = append(v.Notes, text)
		}
		return isNote
	})
	if v.OnConflict != wire.KeepBoth {
		return
	}
	v.Warnings = slices.DeleteFunc(v.Warnings, func(text string) bool {
		if !newNames.MatchString(text) {
			return false
		}
		v.Notes = append(v.Notes, text)
		return true
	})
	if t.moreWarnings > 0 && countsOnlyNames(*v, t) {
		v.Notes = append(v.Notes, fmt.Sprintf("New names that are not shown here: %d. All of them are listed by \"filebridge transfers %s\".", t.moreWarnings, t.id))
	}
}

// expectOne turns the result of an update that has found nothing into errStale.
func expectOne(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return errStale
}

// top returns the names in the target folder of the transfer.
func (s *Service) top(ctx context.Context, r *run, t transfer, m *memory) (*folder, error) {
	if m.top != nil {
		return m.top, nil
	}
	rules, err := s.rules(ctx, r, t.target)
	if err != nil {
		return nil, err
	}
	listing, err := s.list(ctx, r, t.target)
	if unsettled(err) || errors.As(err, new(held)) {
		return nil, err
	}
	// It comes second, because the disk can also go away between the two.
	if err := s.needTarget(ctx, r, t); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, aboutTarget(err)
	}
	names := s.folderAt(rules)
	names.step = t.step()
	names.addListing(listing)
	if _, err := s.addOwn(r, names, t.n, 0, 0); err != nil {
		return nil, err
	}
	if t.asksForTimes() { // see look; the target is there after all
		return nil, errInterrupted
	}
	m.top = names
	return names, nil
}

// addListing adds what a listing shows. What is not encrypted in an encrypted folder takes no name there: ours are written in another way.
func (f *folder) addListing(l wire.Listing) {
	for _, e := range l.Entries {
		if e.Kind == wire.Foreign {
			continue
		}
		f.add(taken{name: e.Name, kind: string(e.Kind), existed: true, size: e.Size, mtime: e.MTime})
	}
}

// addOwn adds the names that the transfer has already given to its files in one place. It
// returns the sources of those that were found in the folder parent.
func (s *Service) addOwn(r *run, names *folder, transfer, place, parent int64) (known map[nameAndKind]bool, err error) {
	var own []item
	err = s.read(r, func(tx *sql.Tx) (err error) {
		own, err = ownItems(tx, transfer, place)
		return err
	})
	known = map[nameAndKind]bool{}
	for _, it := range own {
		names.addItem(it)
		if parent != 0 && it.parent == parent {
			known[foundAs(it.source.Path, it.kind)] = true
		}
	}
	return known, err
}

// foundAs is the key of something in a folder that is read once more. Only what is not encrypted there can have the path of something else.
func foundAs(path, kind string) nameAndKind {
	if kind != string(wire.Foreign) {
		kind = ""
	}
	return nameAndKind{path, kind}
}

func ownItems(tx *sql.Tx, transfer, place int64) ([]item, error) {
	return list(tx, scanItem, "SELECT "+itemColumns+" FROM items WHERE transfer = ? AND place = ? AND kind <> '' ORDER BY n", transfer, place)
}

// addItem adds the name of an item, if it has one of its own.
func (f *folder) addItem(it item) {
	if it.source.Path == "" {
		return
	}
	_, name := split(it.targetPath)
	if it.state == skipped {
		if it.kind == file {
			f.claim(name)
		}
		return
	}
	t := taken{name: name, kind: it.kind, existed: it.existed, given: it.kind == file}
	if it.kind == dir {
		t.inside = it.contents()
	}
	f.add(t)
}

// skip leaves an item out, with the reason.
func (it *item) skip(format string, args ...any) {
	e := wire.Errorf(wire.CodeBadRequest, format, args...)
	it.state, it.reason = skipped, &wire.ErrorPayload{Code: e.Code, Message: e.Message}
}

// place decides once and for all where a new item goes. For a folder that is merged into
// another one of the same transfer it sets inside.
func (f *folder) place(it *item, parent, name string, t transfer) {
	name = writeSlash(name, f.slash)
	it.targetPath = join(parent, name)
	switch it.kind {
	case file:
		it.state = queued
	case dir:
		it.state = stateScan
	case string(wire.Foreign):
		it.skip("%q %s, so it was left out", name, whyForeign(name))
		return
	default:
		what, help := "neither a file nor a folder", ""
		if it.kind == string(wire.Link) {
			what, help = "a symbolic link", "; to copy what it leads to, choose that itself, or write a / after the name of the link on the command line"
		}
		it.skip("%q is %s, and only files and folders can be copied%s", name, what, help)
		return
	}
	if name == "" {
		it.skip("something in the folder %q has no name, and the target needs one", shown(above(it.source)))
		return
	}
	old, conflict := f.find(name)
	switch {
	case !conflict || t.onConflict == wire.KeepBoth || t.takesAway() && it.parent != 0:
		name = f.free(name, it.kind)
	case it.kind == dir && old.kind == dir && t.takesAway(): // no folder is joined with another one, or only a part could go
		it.targetPath = join(parent, old.name)
		it.skip("%q exists already at the target, so this folder was left out with everything in it, and stays where it is", old.name)
		return
	case t.replaces() && f.caseUnknown && old.name != name:
		// This can be the file or the folder of something else, and what is replaced in there too.
		who := "the target"
		if !old.existed {
			who = "this transfer"
		}
		it.skip("%s has %q, and nobody can tell whether that is the same name for the server", who, old.name)
		return
	case it.kind == dir && old.kind == dir:
		name, it.inside, it.existed = old.name, old.inside, old.existed
	case it.kind == file && t.replaces():
		f.placeOver(it, parent, old, t)
		return
	default:
		it.targetPath = join(parent, old.name)
		if it.kind == dir {
			it.skip("%q exists already at the target, and is %s, so this folder was left out with everything in it", old.name, old.what())
			return
		}
		difference := old.differsFrom(*it, f.longest)
		it.outdated = difference != ""
		it.skip("%q exists already at the target%s", old.name, difference)
		return
	}
	it.targetPath = join(parent, name)
	f.addItem(*it)
}

// whyForeign says what is the matter with an entry of the kind wire.Foreign.
func whyForeign(name string) string {
	if names.IsTemporary(name) {
		return "has the name of an unfinished copy of filebridge"
	}
	return "is not encrypted with the password of this folder"
}

// readFolder writes down what is in a folder. All of it goes into one transaction, so after
// an interruption the folder was either read or not.
func (s *Service) readFolder(ctx context.Context, r *run, t transfer, m *memory, it item) error {
	if t.replaces() && (it.inside != 0 || it.contents() == 0) { // others have the same place
		if err := s.comesAfter(r, m, it, it.sameContents); err != nil {
			return err
		}
	}
	listing, err := s.listSource(ctx, r, it.source)
	if err != nil {
		return err
	}
	// Before anything else, because leadsBack compares the listing with what was written down.
	listing.Entries = slices.DeleteFunc(slices.Clone(listing.Entries), func(e wire.Entry) bool {
		return e.Kind == wire.Folder && isMadeByUs(e.Name)
	})
	if above, err := s.leadsBack(ctx, r, it, listing); err != nil {
		return err
	} else if above != nil && t.takesAway() {
		return cannotCopy(takeOut, "%q has the same content as the folder %q, in which it is, so it must be a link that leads back", shown(it.source), shown(above.source))
	} else if above != nil {
		reason := s.payload(wire.Errorf(wire.CodeBadRequest,
			"%q has the same content as the folder %q, in which it is; it must be a link that leads back, and is not copied", shown(it.source), shown(above.source)))
		return s.write(r, func(tx *sql.Tx) error {
			return expectOne(tx.Exec("UPDATE items SET state = 'skipped', error = ?, attempts = 0, not_before = 0, starts = 0 WHERE n = ? AND state = 'scan' AND "+transferIsActive,
				packReason(reason), it.n))
		})
	}
	if t.takesAway() {
		if err := allCanGo(it, listing); err != nil {
			return err
		}
	}
	var names *folder
	if it.contents() == 0 {
		names, err = s.top(ctx, r, t, m)
	} else {
		names, err = s.namesIn(ctx, r, t, it)
	}
	if err != nil {
		return err
	}
	// If the folder was read before, only what is new in it is added.
	known, err := s.addOwn(r, names, t.n, it.contents(), it.n)
	if err != nil {
		return err
	}

	if t.replaces() {
		// A file that has exactly its own name at the target goes before one that would take that.
		var later []wire.Entry
		listing.Entries = slices.DeleteFunc(listing.Entries, func(e wire.Entry) bool {
			isLater := names.isSpelledOtherwise(e.Name)
			if isLater {
				later = append(later, e)
			}
			return isLater
		})
		listing.Entries = append(listing.Entries, later...)
	}

	next, reason := stateMake, (*wire.ErrorPayload)(nil)
	var problem *wire.ErrorPayload
	if !listing.Complete || listing.Next != nil {
		problem = s.payload(wire.Errorf(wire.CodeRemoteError, "the folder %q could not be read completely: %s", shown(it.source), strings.Join(listing.Warnings, "; ")))
	}
	if t.replaces() && it.contents() == 0 {
		unread, err := s.unreadChosen(r, t.n, names)
		if err != nil {
			return err
		}
		// With the problem, another try reads the folder again, and finds what was left out.
		listing.Entries = slices.DeleteFunc(listing.Entries, func(e wire.Entry) bool {
			first, isTaken := unread[names.key(e.Name)]
			if isTaken && problem == nil {
				problem = s.payload(wire.Errorf(wire.CodeRemoteError, "%q goes to the same place and comes first, but it could not be read, so %q was left out",
					shown(first), shown(wire.Location{Connection: it.source.Connection, Path: e.Path})))
			}
			return isTaken
		})
	}
	if it.contents() == 0 { // the target itself, which exists
		next = done
		if problem != nil {
			next, reason = failed, problem
		}
	}
	var refused error
	err = s.writeUntil(ctx, r, func(tx *sql.Tx) error {
		err := expectOne(tx.Exec(`UPDATE items SET state = ?, error = ?, problem = ?, attempts = 0, not_before = 0, starts = 0
			WHERE n = ? AND state = 'scan' AND `+transferIsActive, next, packReason(reason), packReason(problem), it.n))
		if err != nil {
			return err
		}
		insert, err := tx.Prepare(insertItem)
		if err != nil {
			return err
		}
		defer insert.Close()
		outdated := 0
		for _, e := range listing.Entries {
			if known[foundAs(e.Path, string(e.Kind))] {
				continue
			}
			child := item{
				transfer: t.n, parent: it.n, place: it.contents(), kind: string(e.Kind), server: it.server,
				source: wire.Location{Connection: it.source.Connection, Path: e.Path}, size: e.Size, mtime: e.MTime,
			}
			if e.Kind == wire.Folder { // it can be a part of a combine
				child.server = s.serverOf(child.source)
			}
			if e.Kind == wire.Folder && IsTrash(e.Name) {
				// Somebody has a folder with such a name, and would miss it if nobody said anything.
				child.targetPath = join(it.targetPath, e.Name)
				child.skip("the name %q looks like that of a trash of filebridge, so this folder was left out with everything in it; give it another name to copy it", e.Name)
			} else {
				names.place(&child, it.targetPath, e.Name, t)
				if e.Kind == wire.Foreign && e.Why != "" {
					child.skip("%q %s, so it was left out", e.Name, e.Why)
				}
			}
			if err := skipUnfinished(tx, &child); err != nil {
				return err
			}
			if child.state == skipped && t.takesAway() {
				help := giveNewName
				if _, isPartial := partialID(e.Name); isPartial || e.Kind != wire.File && e.Kind != wire.Folder {
					help = takeOut
				}
				refused = cannotCopy(help, "%q: %s", shown(child.source), child.reason.Message)
				return errStale // which takes everything back
			}
			if child.outdated {
				outdated++
			}
			if err := insert.QueryRow(child.values()...).Scan(&child.n); err != nil {
				return err
			}
			names.addItem(child) // again, because now it has a number
		}
		return countOutdated(tx, t.n, outdated)
	})
	return cmp.Or(refused, err)
}

// leadsBack returns the folder above it that it seems to be, or nil, see names.LeadsBack.
func (s *Service) leadsBack(ctx context.Context, r *run, it item, listing wire.Listing) (found *item, err error) {
	if listing.NoLoops {
		return nil, nil
	}
	err = s.read(r, func(tx *sql.Tx) error {
		above, failed := []item{it}, error(nil)
		steps := func(yield func(names.Step) bool) {
			for below := it; below.parent != 0; below = above[len(above)-1] {
				next, err := itemByNumber(tx, below.parent)
				if err != nil {
					failed = err
					return
				}
				above = append(above, next)
				_, name := split(below.source.Path)
				step := names.Step{Below: wire.Entry{Name: name, MTime: below.mtime}, Print: func() names.Print {
					print, err := printOf(tx, next)
					failed = err
					return print
				}}
				if !yield(step) || failed != nil {
					return
				}
			}
		}
		if n := names.LeadsBack(listing.Entries, listing.FollowsLinks, steps); n > 0 {
			found = &above[n]
		}
		return failed
	})
	if found == nil || err != nil {
		return nil, err
	}
	// On the local disk, a link is seen as what it is.
	if mount, err := s.folder(ctx, r, it.source); err != nil || mount != "" {
		return nil, err
	}
	return found, nil
}

// printOf returns the fingerprint of a folder that was read.
func printOf(tx *sql.Tx, folder item) (names.Print, error) {
	content, err := list(tx, scanItem, "SELECT "+itemColumns+" FROM items WHERE transfer = ? AND place = ? AND parent = ?", folder.transfer, folder.contents(), folder.n)
	entries := make([]wire.Entry, len(content))
	for i, it := range content {
		_, name := split(it.source.Path)
		entries[i] = wire.Entry{Name: name, Kind: wire.EntryKind(it.kind), Size: it.size, MTime: it.mtime}
	}
	return names.PrintOf(entries), err
}

// namesIn returns what the target already has in the place of a folder.
func (s *Service) namesIn(ctx context.Context, r *run, t transfer, it item) (*folder, error) {
	rules, err := s.rules(ctx, r, t.target)
	if err != nil {
		return nil, err
	}
	names := s.folderAt(rules)
	if !it.existed {
		if rules.ShortNames { // or everything in it would go into a folder with another name
			if _, err := s.lookAt(ctx, r, wire.Location{Connection: t.target.Connection, Path: it.targetPath}); err != nil && !isMissing(err) {
				return nil, err
			}
		}
		return names, nil
	}
	listing, err := s.list(ctx, r, wire.Location{Connection: t.target.Connection, Path: it.targetPath})
	if err != nil && wire.CodeOf(err) != wire.CodePathNotFound {
		return nil, err
	}
	// These may be the names on the disk below, and what they decide is not looked at again.
	if err := s.sameDisk(ctx, r, t); err != nil {
		return nil, err
	}
	names.addListing(listing)
	names.step, err = s.stepIn(ctx, r, t, it, wire.Location{Connection: t.target.Connection, Path: it.targetPath})
	return names, err
}

const noEmptyFolders = "The target has no real folders, so empty folders do not appear there."

// makeFolder makes a folder at the target, also if it stays empty.
func (s *Service) makeFolder(ctx context.Context, r *run, t transfer, it item) error {
	if err := s.staysReadable(t, it.goal(t), dir, time.Time{}); err != nil {
		return err
	}
	rules, err := s.rules(ctx, r, t.target)
	if err != nil {
		return err
	}
	// MakeFolder also makes what is missing above.
	if !rules.VirtualFolders {
		if err := s.needTarget(ctx, r, t); err != nil {
			return err
		}
	}
	err = s.ask(ctx, r, func() error {
		return s.files.MakeFolder(ctx, it.goal(t))
	}, it.goal(t))
	if t.isPart() && wire.CodeOf(err) == wire.CodeNotAFolder {
		return errTaken(it.goal(t))
	}
	if err != nil {
		return err
	}
	if err := s.sameDisk(ctx, r, t); err != nil { // it may have gone in between
		return err
	}
	// Or only for a moment. Then the folder is on the disk below, and this one does not have it.
	if !rules.VirtualFolders {
		if _, err := s.folder(ctx, r, it.goal(t)); wire.CodeOf(err) == wire.CodePathNotFound {
			return wire.Errorf(wire.CodeRemoteError, "the folder %q was made, but is not at the target", shown(it.goal(t)))
		} else if noAnswer(err) {
			return err
		}
	}
	next := done
	if it.problem != nil {
		next = failed
	}
	return s.write(r, func(tx *sql.Tx) error {
		err := expectOne(tx.Exec("UPDATE items SET state = ?, error = ?, attempts = 0, not_before = 0, starts = 0 WHERE n = ? AND state = 'make'",
			next, packReason(it.problem), it.n))
		if err != nil || !rules.VirtualFolders || t.isPart() { // a run makes a folder there only for something that comes into it with another part
			return err
		}
		hasContent, err := has(tx, "SELECT 1 FROM items WHERE transfer = ? AND place = ?", t.n, it.contents())
		if err != nil || hasContent {
			return err
		}
		return warn(tx, t.n, mostWarnings, noEmptyFolders)
	})
}

// warn adds a warning to a transfer, once. If the transfer has the most of them already, it is
// only counted.
func warn(tx *sql.Tx, transfer int64, most int, warning string) error {
	t, err := transferByNumber(tx, transfer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // it was removed, and nobody can read its warnings
	}
	switch {
	case err != nil || slices.Contains(t.warnings, warning):
		return err
	case len(t.warnings) >= most:
		return exec(tx, sqlf("UPDATE transfers SET more_warnings = more_warnings + 1 WHERE n = ?", transfer))
	}
	return exec(tx, sqlf("UPDATE transfers SET warnings = ? WHERE n = ?", packJSON(append(t.warnings, warning)), transfer))
}

// nobodyLooks reports whether nobody looks at the items of a transfer any more, because it was cancelled or removed. That can
// have happened since the step has read the transfer.
func nobodyLooks(tx *sql.Tx, transfer int64) (bool, error) {
	isSeen, err := has(tx, "SELECT 1 FROM transfers WHERE n = ? AND state <> 'cancelled'", transfer)
	return !isSeen, err
}

// unwarn takes back a warning that is not true any more. One that is not in the list was only counted.
func unwarn(tx *sql.Tx, transfer int64, warning string) error {
	t, err := transferByNumber(tx, transfer)
	if err != nil {
		return err
	}
	if !slices.Contains(t.warnings, warning) {
		return exec(tx, sqlf("UPDATE transfers SET more_warnings = max(more_warnings - 1, 0) WHERE n = ?", transfer))
	}
	return exec(tx, sqlf("UPDATE transfers SET warnings = ? WHERE n = ?",
		packJSON(slices.DeleteFunc(t.warnings, func(text string) bool { return text == warning })), transfer))
}
