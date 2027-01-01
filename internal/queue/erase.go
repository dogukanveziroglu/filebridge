package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// An erase deletes for good what is in the trash. Nobody can undo that, so what is in doubt stays.
//
// One step does everything that a transfer has chosen in one folder of an operation, because some servers
// can delete these things only together. Before it begins, a row in uploads says that somebody may be at
// work in this folder. To delete again what is half deleted is always right, so the row is not there for
// that. But a server can go on after a cancellation or a crash, and it would delete a thing also after that
// was put back. So the row stays until the server was asked whether it has ended, and until then
// everything else there is refused, see order.go.
//
// The end of a thing is written down together with the end of its entry in the trash.

// EraseTrash makes a transfer that deletes entries of the trash for good.
func (s *Service) EraseTrash(ctx context.Context, e wire.EraseTrash) (wire.Transfer, error) {
	if e.All != nil {
		if err := checkFilter(e.All.TrashFilter); err != nil {
			return wire.Transfer{}, err
		}
	}
	if e.All != nil && (len(e.IDs) > 0 || e.Holds != nil || e.Marks != nil) { // whoever has chosen some things does not mean all of them
		return wire.Transfer{}, wire.Errorf(wire.CodeBadRequest, "either some things can be deleted for good, or all, but not both").WithField("ids")
	}
	choose := func(tx *sql.Tx) (request, error) {
		var rows []trashRow
		var err error
		if e.All != nil {
			rows, err = s.everything(tx, *e.All)
		} else {
			rows, err = entries(tx, e.IDs)
		}
		if err != nil {
			return request{}, err
		}
		inside, err := holds(tx, rows)
		if err != nil {
			return request{}, err
		}
		for _, one := range rows {
			if now, seen := inside[one.at()], e.Holds[one.id]; e.Holds != nil && now > seen {
				return request{}, wire.Errorf(wire.CodeChanged, "by now, %d other things that were deleted would go with %q, and you have seen %d, so nothing was deleted; look at the trash again", now, shown(one.was()), seen)
			}
		}
		if e.Marks != nil {
			if err := checkRead(tx, rows, e.Marks); err != nil {
				return request{}, err
			}
		}
		rows = outermost(rows)
		q := request{transfer: transfer{operation: wire.OperationErase}, chosen: firstPlaces(rows)}
		for _, e := range rows {
			q.items = append(q.items, item{
				how: toErase, state: queued, kind: e.kind, size: e.fileSize(), mtime: e.mtime, trash: e.n,
				source: e.at(), targetPath: above(e.at()).Path, inside: inside[e.at()], seen: inTrashAt(e),
			})
		}
		return q, nil
	}
	if err := s.mayGo(ctx, choose); err != nil {
		return wire.Transfer{}, err
	}
	t, err := s.add(ctx, choose)
	if state.IsFull(err) {
		// Whoever wants to make room reads why just that does not work.
		return t, wire.Errorf(wire.CodeInternal, "the disk of this computer is full, so filebridge cannot write down what it deletes, and has deleted nothing; make a little room first: %w", err)
	}
	return t, err
}

// checkRead returns an error if an erase has found something else at the place of one of the entries, or of one that goes
// along with them, or if something in it can be nowhere else, and the user has not read of it. To choose it says that somebody
// has looked. The number of what goes along does not say that: it stays the same.
func checkRead(tx *sql.Tx, rows []trashRow, read map[string]string) error {
	doubts, err := findDoubts(tx)
	if err != nil {
		return err
	}
	// All that can have a mark, see toRead.
	found, err := list(tx, scanTrash, "SELECT "+trashColumns+` FROM trash WHERE upload = 0
		AND (news IS NOT NULL OR problem ->> '$.code' = 'changed' OR forgotten <> '' OR seal = ?) ORDER BY n`, noSeal)
	if err != nil {
		return err
	}
	chosen, goesAlong := map[int64]bool{}, insideOf(rows)
	for _, e := range rows {
		chosen[e.n] = true
	}
	for _, e := range found {
		isUnclear := doubts.about(e) != nil
		// Without a mark there is nothing to read any more, also if there was something.
		if mark := e.shownMark(isUnclear); mark != "" && mark != read[e.id] && (chosen[e.n] || goesAlong(e)) {
			return wire.Errorf(wire.CodeChanged, "something was found out about %q since you have looked at the trash, so nothing was deleted: %s", shown(e.was()), e.toRead(isUnclear).Message)
		}
	}
	return nil
}

// takesAlong writes the transfer down in the entries inside of the things that are to go for good. So nobody has to
// count them later: another one can have got there meanwhile, and one that was there can have gone.
func (q *request) takesAlong() (changes []statement) {
	for _, it := range q.items {
		if it.how == toErase && it.inside > 0 {
			goesAlong, args := goesWith(it.source)
			changes = append(changes, sqlf("UPDATE trash SET restore = ? WHERE "+goesAlong, append([]any{q.n}, args...)...))
		}
	}
	return changes
}

// goesWith returns a condition for the entries that go along with a thing in the trash, with its arguments. What is behind
// a link does not.
func goesWith(at wire.Location) (condition string, args []any) {
	from, to := at.Path+"/", at.Path+"0" // which comes after the slash
	return isInside + " AND place > ? AND place < ? AND NOT (behind = ? OR behind > ? AND behind < ?)", append(inside(at), from, to, at.Path, from, to)
}

// entries returns the entries of the trash with these ids. No transfer may be on its way with one of them.
func entries(tx *sql.Tx, ids []string) ([]trashRow, error) {
	if len(ids) == 0 {
		return nil, wire.Errorf(wire.CodeBadRequest, "nothing was chosen").WithField("ids")
	}
	rows, seen := make([]trashRow, 0, len(ids)), map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		e, err := scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wire.Errorf(wire.CodeNotFound, "nothing in the trash has the id %q; it may be back already, or gone", id)
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, e)
	}
	askers, err := findAskers(tx, rows)
	if err != nil {
		return nil, err
	}
	for _, e := range rows {
		if err := askers.refuse(e); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// count is what a client has seen of the trash: how many things there were, the highest number and the
// latest time among them and what is inside of them, and all their numbers. What has got there since has a
// higher number or, if it was on its way for long, a later time.
type count struct {
	things, number, time int64
	spans                []span // the highest first
	connection           string // the only one that was counted, or empty
}

// span are the numbers of some entries that were counted, with nothing in between that was not.
type span struct{ first, last int64 }

// add counts an entry. The one with the highest number comes first, and follows says that the one before
// this in the list was counted too.
func (c *count) add(e trashRow, follows bool) {
	c.number, c.time = max(c.number, e.n), max(c.time, e.changedAt())
	if follows && c.spans != nil {
		c.spans[len(c.spans)-1].first = e.n
		return
	}
	c.spans = append(c.spans, span{e.n, e.n})
}

// isOlder reports whether an entry was there already.
func (c count) isOlder(e trashRow) bool { return e.n <= c.number && e.changedAt() <= c.time }

// changedAt is when the thing has got there, or when an erase has found something else in its place since. Whoever has seen the old
// one has not seen that.
func (e trashRow) changedAt() int64 { return max(e.createdAt.UnixMilli(), e.newsAt.UnixMilli()) }

// has reports whether an entry was counted, with the content that it has now.
func (c count) has(e trashRow) bool {
	if !c.isOlder(e) || c.connection != "" && c.connection != e.connection {
		return false
	}
	_, found := slices.BinarySearchFunc(c.spans, e.n, func(s span, n int64) int {
		if n > s.last {
			return 1
		}
		return min(0, cmp.Compare(n, s.first))
	})
	return found
}

func (c count) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, "%d-%d-%d", c.things, c.number, c.time)
	for _, s := range c.spans {
		fmt.Fprintf(&text, "-%d.%d", s.first, s.last)
	}
	if c.connection != "" {
		text.WriteString("@" + c.connection)
	}
	return text.String()
}

func parseCount(text string) (c count, err error) {
	text, connection, _ := strings.Cut(text, "@")
	parts := strings.Split(text, "-")
	if len(parts) < 3 {
		return c, errors.New("it needs three numbers")
	}
	number := func(text string) int64 {
		n, wrong := strconv.ParseInt(text, 10, 64)
		err = cmp.Or(err, wrong)
		return n
	}
	c = count{things: number(parts[0]), number: number(parts[1]), time: number(parts[2]), connection: connection}
	for _, part := range parts[3:] {
		first, last, _ := strings.Cut(part, ".")
		c.spans = append(c.spans, span{number(first), number(last)})
	}
	return c, err
}

// selection is what an erase of everything that matches takes.
type selection struct {
	rows   []trashRow
	held   []trashRow // those that do not match, and go with one that does
	totals wire.TrashTotals
	// busy is the error of something that stays because another transfer works with it, if there is any.
	busy error
}

// selectTrash finds everything that matches and can be deleted now. With seen, what is newer does not match.
func (s *Service) selectTrash(tx *sql.Tx, which wire.TrashFilter, seen *count) (all selection, err error) {
	now := count{}
	query, args := "SELECT "+trashColumns+" FROM trash", []any(nil)
	if which.Connection != nil {
		now.connection = *which.Connection
		query, args = query+" WHERE connection = ?", append(args, now.connection)
	}
	rows, err := list(tx, scanTrash, query+" ORDER BY n DESC", args...)
	if err != nil {
		return all, err
	}
	doubts, err := findDoubts(tx)
	if err != nil {
		return all, err
	}
	refuse, err := s.findBusy(tx)
	if err != nil {
		return all, err
	}
	// Thousands of entries can be in one folder.
	isInUse := perFolder(func(folder wire.Location) bool { return refuse(folder, folder) != nil })
	isBusy := func(e trashRow) bool {
		folder := above(e.at())
		if !isInUse(folder) {
			return false
		}
		if known := folder; all.busy == nil {
			if e.way == wire.WayVersions { // a bucket only hides it, so there is no such folder
				known = e.was()
			}
			all.busy = refuse(folder, known)
		}
		return true
	}
	matches := func(e trashRow) bool {
		return (which.Before == nil || e.createdAt.UnixMilli() < which.Before.UnixMilli()) &&
			(which.Replaced == nil || e.replaced == *which.Replaced) && (which.Transfer == nil || e.transferID == *which.Transfer) &&
			(which.Run == nil || e.run == *which.Run) &&
			(seen == nil || seen.isOlder(e))
	}
	isUnproven := unproven(rows)
	isLeft := make([]bool, len(rows))
	for i, e := range rows {
		if isLeft[i] = e.upload != 0 || !matches(e) || isUnproven[e.at()] || doubts.about(e) != nil || isBusy(e); !isLeft[i] {
			all.rows = append(all.rows, e)
		}
	}
	isInside, follows := insideOf(all.rows), false
	for i, e := range rows {
		isHeld := isLeft[i] && e.upload == 0 && isInside(e)
		switch {
		case isHeld:
			all.held = append(all.held, e)
		case isLeft[i] && e.upload == 0 && matches(e):
			all.totals.Left++
		}
		isCounted := isHeld || !isLeft[i]
		if isCounted {
			now.add(e, follows)
		}
		follows = isCounted
	}
	for _, e := range all.rows {
		if size := e.shownSize(); size != nil { // what a server calls the size of a folder is something else
			all.totals.Bytes += *size
		} else {
			all.totals.Unsized++
		}
		if e.replaced {
			all.totals.Replaced++
		}
		if e.erased == 0 { // see shownSize
			all.totals.Earlier.Count += e.earlier.Count
			all.totals.Earlier.Bytes += e.earlier.Bytes
		}
	}
	now.things = int64(len(all.rows))
	all.totals.Things, all.totals.Holds, all.totals.Seen = now.things, int64(len(all.held)), now.String()
	return all, nil
}

// findBusy returns a function that refuses a place in the trash with which a transfer works. The error names what the user
// knows of it.
func (s *Service) findBusy(tx *sql.Tx) (refuse func(at, known wire.Location) error, err error) {
	var busy places
	works := map[wire.Location]work{}
	q := request{transfer: transfer{operation: wire.OperationErase}, of: s.covering()}
	err = q.others(tx, func(w work) error {
		all := w.places()
		if w.how == toErase {
			all = w.goals // the folder of the operation, in which all its things are
		}
		for _, at := range all {
			if _, isKnown := works[at]; !isKnown && !w.isBesideErase(at) {
				for _, place := range q.of.of(at, "") {
					busy.addAs(place, at)
				}
				works[at] = w
			}
		}
		return nil
	})
	return func(at, known wire.Location) error {
		if other, found := q.meet(&busy, at); found {
			return works[other].errInTheWay(known, true)
		}
		return nil
	}, err
}

// perFolder remembers the answers of a function.
func perFolder(ask func(folder wire.Location) bool) func(wire.Location) bool {
	known := map[wire.Location]bool{}
	return func(folder wire.Location) bool {
		answer, found := known[folder]
		if !found {
			answer = ask(folder)
			known[folder] = answer
		}
		return answer
	}
}

// canHold reports whether other entries can be inside of a thing and go with it. A link does not take along
// what it leads to.
func canHold(kind string) bool { return kind == tree || kind == unknown }

// insideOf returns a function that reports whether an entry goes along with one of these. It goes by the exact
// spelling: a server can have Foo and foo side by side.
func insideOf(rows []trashRow) func(trashRow) bool {
	holders := map[wire.Location]bool{}
	for _, e := range rows {
		if canHold(e.kind) {
			holders[e.at()] = true
		}
	}
	find := func(e trashRow) bool {
		for at := above(e.at()); at.Path != "" && e.goesWith(at.Path); at = above(at) {
			if holders[at] {
				return true
			}
		}
		return false
	}
	// Thousands of entries can be side by side.
	isInside := perFolder(func(folder wire.Location) bool {
		return find(trashRow{connection: folder.Connection, place: folder.Path + "/x"})
	})
	return func(e trashRow) bool {
		if e.behind != "" {
			return find(e)
		}
		return isInside(above(e.at()))
	}
}

// outermost leaves out what goes with another one of the entries, and brings those of one folder together,
// see group.
func outermost(rows []trashRow) []trashRow {
	rows = slices.DeleteFunc(slices.Clone(rows), insideOf(rows))
	first := map[wire.Location]int{}
	for i, e := range rows {
		if _, known := first[above(e.at())]; !known {
			first[above(e.at())] = i
		}
	}
	slices.SortStableFunc(rows, func(a, b trashRow) int { return cmp.Compare(first[above(a.at())], first[above(b.at())]) })
	return rows
}

// everything returns what an erase of all entries that match has to delete.
func (s *Service) everything(tx *sql.Tx, which wire.AllTrash) ([]trashRow, error) {
	seen, err := parseCount(which.Seen)
	if err != nil {
		return nil, wire.Errorf(wire.CodeBadRequest, "%q is not from the totals of the trash", which.Seen).WithField("seen")
	}
	all, err := s.selectTrash(tx, which.TrashFilter, &seen)
	if err == nil && all.totals.Things == 0 {
		// Whoever has seen that nothing can be deleted wants to know why, or what is there by now.
		all, err = s.selectTrash(tx, which.TrashFilter, nil)
	}
	isNew := func(e trashRow) bool { return !seen.has(e) }
	switch {
	case err != nil:
		return nil, err
	case slices.ContainsFunc(all.rows, isNew), slices.ContainsFunc(all.held, isNew): // such as one with which another transfer has worked
		return nil, wire.Errorf(wire.CodeChanged, "by now this would delete something that was not among the %d things that you have seen counted, so nothing was deleted; look at the trash again", seen.things)
	case all.totals.Things > 0:
		return all.rows, nil
	case all.busy != nil:
		return nil, all.busy
	case all.totals.Left > 0:
		return nil, wire.Errorf(wire.CodeBadRequest, "nobody knows whether all of what is in the trash has got there, or whether its copy is good; look at these things, and choose them one by one")
	}
	return nil, wire.Errorf(wire.CodeBadRequest, "there is nothing in the trash to delete for good")
}

// mostSources is how many of its things a transfer names that deletes for good. It is sent with every
// event.
const mostSources = 100

// firstPlaces returns the old places of the first entries, and at least one of each connection: by these,
// others find out whether a transfer uses a connection.
func firstPlaces(rows []trashRow) (first []wire.Location) {
	known, rest := map[string]bool{}, []wire.Location(nil)
	for _, e := range rows {
		if known[e.connection] {
			if len(rest) < mostSources {
				rest = append(rest, e.was())
			}
			continue
		}
		known[e.connection] = true
		first = append(first, e.was())
	}
	return append(first, rest[:min(len(rest), max(0, mostSources-len(first)))]...)
}

// group are the items of a transfer whose things are in one folder of an operation. They were written down
// one after the other, so that nobody has to look for them among thousands.
type group struct {
	transfer    int64
	folder      wire.Location
	first, last int64 // the numbers of the items; what is between them can also belong to another transfer
}

const inGroup = "transfer = ? AND n BETWEEN ? AND ? AND source_connection = ? AND target_path = ?"

func (g group) args() []any {
	return []any{g.transfer, g.first, g.last, g.folder.Connection, g.folder.Path}
}

// change is a statement for some items of the group.
func (g group) change(set string, values []any, which string, args ...any) statement {
	return sqlf("UPDATE items SET "+set+" WHERE "+inGroup+" AND "+which, slices.Concat(values, g.args(), args)...)
}

// findGroup finds the group around an item. It is empty if the transfer was removed.
func findGroup(tx *sql.Tx, transfer int64, folder wire.Location, item int64) (group, error) {
	g := group{transfer: transfer, folder: folder, last: math.MaxInt64}
	const isOutside = "transfer = ? AND (source_connection <> ? OR target_path <> ?) AND n"
	ask := func(query string, end *int64) error {
		err := tx.QueryRow(query, transfer, folder.Connection, folder.Path, item).Scan(end)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // it goes to the end of the list
		}
		return err
	}
	err := ask("SELECT n + 1 FROM items WHERE "+isOutside+" < ? ORDER BY n DESC LIMIT 1", &g.first)
	if err == nil {
		err = ask("SELECT n - 1 FROM items WHERE "+isOutside+" > ? ORDER BY n LIMIT 1", &g.last)
	}
	return g, err
}

// thing is one entry of the trash in a step that deletes for good.
type thing struct {
	trashRow
	item    int64      // or 0 if the transfer was removed
	isTwice bool       // whether another entry has the same place
	inside  []trashRow // the entries that go with it
	marked  []int64    // those of its entries that say since this step that a part can be gone
	// hasEnded says that the server is done with it, and err is nil then if it is gone. partly says that a
	// part of it can be gone, and untouched that nothing of it is, although it has no end.
	hasEnded, partly, untouched bool
	isFound                     bool // the server has something else at its place
	canBeHidden                 bool // see Erased
	isWhole                     bool // nothing of it is gone for certain, also by no earlier step, see Erase.Ask
	err                         error
}

func (th *thing) end(partly bool, err error) {
	th.hasEnded, th.partly, th.err = true, partly, err
}

// erasure is what one step has to delete for good.
type erasure struct {
	group
	upload int64 // its row in uploads, or 0 as long as nothing has begun
	things []*thing
	names  map[string]*thing
	whole  bool            // see Erase
	asks   bool            // whether it only asks what is gone, of the things that nobody can see
	news   []*thing        // those that have ended, which nobody has written down yet
	noted  time.Time       // when somebody has tried that last
	fails  bool            // whether that has failed
	begun  bool            // whether something is gone since the call has begun
	from   map[string]bool // the transfers from whose trash something is gone, see tell
}

// readErase finds the things of the step: of the items for which a condition is true, or, if that is empty, all
// that the transfer still has there. missing are the others: the list does not have them there any more.
func (s *Service) readErase(tx *sql.Tx, e *erasure, which string) (missing []*thing, err error) {
	items := map[int64]*thing{} // by the number of the entry
	_, err = list(tx, func(row scanner) (n int64, err error) {
		th := &thing{}
		th.connection = e.folder.Connection
		err = row.Scan(&th.item, &th.n, &th.place)
		items[th.n] = th
		return th.n, err
	}, "SELECT n, trash, source_path FROM items WHERE "+inGroup+" AND "+cmp.Or(which, "state <> 'done'"), e.args()...)
	if err != nil {
		return nil, err
	}
	args, whole := inside(e.folder), true
	if e.first == e.last && len(items) == 1 {
		// There can be thousands of others in the folder, and each one has a step of its own.
		for _, th := range items {
			args = inside(wire.Location{Connection: e.folder.Connection, Path: th.place})
		}
		hasOthers, err := has(tx, "SELECT 1 FROM trash WHERE "+isInside+" AND NOT ("+isInside+")", append(inside(e.folder), args...)...)
		if err != nil {
			return nil, err
		}
		whole = !hasOthers
	}
	rows, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash WHERE "+isInside, args...)
	if err != nil {
		return nil, err
	}
	e.things, e.names, e.whole = nil, map[string]*thing{}, whole
	entries := map[string]int{} // by place
	for _, row := range rows {
		entries[row.place]++
	}
	for _, row := range rows {
		th := items[row.n]
		if above(row.at()) != e.folder || row.restore != e.transfer || th == nil && which != "" {
			continue
		}
		if th == nil {
			th = &thing{}
		}
		_, name := split(row.place)
		th.trashRow, th.isTwice = row, entries[row.place] > 1
		e.things, e.names[name] = append(e.things, th), th
		delete(items, row.n)
	}
	slices.SortStableFunc(e.things, func(a, b *thing) int { return cmp.Compare(a.item, b.item) })
	for _, row := range rows {
		rest, isBelow := strings.CutPrefix(row.place, e.folder.Path+"/")
		name, _, isInside := strings.Cut(rest, "/")
		switch th := e.names[name]; {
		case th == nil || !isBelow: // also if only the spelling differs: to the server it can be the same
			e.whole = false
		case isInside && canHold(th.kind) && row.goesWith(th.place):
			th.inside = append(th.inside, row)
		}
	}
	for _, th := range e.things {
		th.canBeHidden = slices.ContainsFunc(append([]trashRow{th.trashRow}, th.inside...), func(row trashRow) bool { return row.isHidden })
	}
	if e.whole && len(rows) > 0 { // what was deleted through another connection can be in the same folder
		hasOthers, err := s.hasOthersIn(tx, e.folder, rows[0].transfer)
		if err != nil {
			return nil, err
		}
		e.whole = !hasOthers
	}
	return slices.Collect(maps.Values(items)), nil
}

// eraseFolder deletes for good what a transfer has chosen in one folder of an operation.
func (s *Service) eraseFolder(ctx context.Context, r *run) {
	var it item
	var e erasure
	var all doubts
	err := s.begun(r, s.write(r, func(tx *sql.Tx) (err error) {
		if it, err = r.begin(tx, queued); err != nil {
			return err
		}
		if e.group, err = findStep(tx, it.transfer, r.folder, it.n); err != nil {
			return err
		}
		all, err = s.doubtsOf(tx, &e)
		return err
	}))
	if err != nil {
		return
	}
	defer s.tell(&e)
	s.show(r, wire.ItemErasing)
	// If the server does not answer, nothing has begun, and everything can still be put back. Whether the
	// folder is there is left to Erase.
	_, err = s.folder(ctx, r, r.folder)
	if saysNothing(err) {
		s.putOff(r, it, &e, err)
		return
	}
	answers, err := s.askAbout(ctx, r, all, it.attempts >= len(retryPauses))
	var seals map[int64]sealed
	if err == nil {
		seals, err = s.readSeals(ctx, r, e.group)
	}
	if err == nil {
		// What nobody can look at must not go, also if it is there again a moment later. So the server is only asked
		// whether it is gone.
		e.asks = seals[it.trash].asks
		err = s.beginErase(r, it, &e, answers, seals)
	}
	if err != nil {
		if !errors.Is(err, errWaits) {
			s.putOff(r, it, &e, err)
		}
		return
	}
	s.nudge() // what is queued now is in other folders
	if len(e.things) == 0 {
		s.tidyFolder(r, e.folder)
		return
	}
	s.finishErase(ctx, r, it, &e)
}

// doubtsOf returns those on which the things depend that are queued.
func (s *Service) doubtsOf(tx *sql.Tx, e *erasure) (some doubts, err error) {
	all, err := findDoubts(tx)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	if _, err := s.readErase(tx, e, "state = 'queued'"); err != nil {
		return nil, err
	}
	isNeeded := map[string]bool{}
	for _, th := range e.things {
		for _, d := range all.about(th.trashRow) {
			isNeeded[d.id] = true
		}
	}
	isNeeded = all.connected(func(d doubt) bool { return isNeeded[d.id] })
	return slices.DeleteFunc(all, func(d doubt) bool { return !isNeeded[d.id] }), nil
}

// beginErase writes down what the server is about to be asked for. From then on, a part of each folder can
// be gone, and of everything inside of it. Before that, it writes down what has turned out about the doubts.
func (s *Service) beginErase(r *run, it item, e *erasure, answers []answer, seals map[int64]sealed) error {
	busy, isNew, moved := false, false, (*doubt)(nil)
	err := s.writeNews(r, e, func(tx *sql.Tx) (err error) {
		if busy, err = s.isReserved(tx, e.folder, true, 0); err != nil || busy {
			return err
		}
		if busy, err = e.hasTheWay(tx); err != nil {
			return err
		}
		if busy { // each of the others would find the same, after one more question to the server
			later := time.Now().Add(takenPause).UnixMilli()
			return exec(tx, e.change("not_before = ?", []any{later}, "state = 'queued' AND not_before < ?", later))
		}
		var from []string
		if from, moved, err = settleAll(tx, answers); err != nil || moved != nil {
			return err
		}
		e.hasNews(from...)
		left, err := findDoubts(tx)
		if err != nil {
			return err
		}
		if _, err := s.readErase(tx, e, "state = 'queued'"); err != nil {
			return err
		}
		// By now, an original can be inside of a thing at which nobody has looked. What has turned out about the doubts is
		// kept, so the next try looks at it. What stays anyway needs no look.
		isNew = slices.ContainsFunc(e.things, func(th *thing) bool {
			return th.isUnread(seals) && th.unseen(answers) == nil && th.refuse(e.folder, left) == nil
		})
		if isNew {
			e.things = nil
			return nil
		}
		// A step is about the things that nobody can see, or about the others. What cannot be seen says nothing about those.
		hidden := []int64{}
		for n, now := range seals {
			if now.asks {
				hidden = append(hidden, n)
			}
		}
		claim := e.change("state = 'copying', starts = starts + (n <> ?)", []any{it.n}, "state = 'queued' AND (not_before <= ? OR n = ?) AND "+transferIsActive+
			" AND (trash IN (SELECT value FROM json_each(?))) = ?", time.Now().UnixMilli(), it.n, packJSON(hidden), e.asks)
		result, err := tx.Exec(claim.query, claim.args...)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n == 0 {
			return cmp.Or(err, errStale)
		}
		missing, err := s.readErase(tx, e, "state = 'copying'")
		if err != nil {
			return err
		}
		for _, th := range e.things {
			why := cmp.Or(th.unseen(answers), th.refuse(e.folder, left))
			if why == nil {
				if why, err = th.compareSeals(tx, seals, s.payload); err != nil {
					return err
				}
			}
			if err := why; err != nil {
				th.end(false, err)
				e.news = append(e.news, th)
			}
		}
		e.things = slices.DeleteFunc(e.things, func(th *thing) bool { return th.hasEnded })
		e.whole = e.whole && e.news == nil
		for _, th := range missing {
			if err := th.find(tx, answers); err != nil {
				return err
			}
			e.news = append(e.news, th)
		}
		if len(e.things) == 0 {
			return nil
		}
		for _, th := range e.things {
			if e.asks {
				break // which deletes nothing
			}
			if err := th.mark(tx); err != nil {
				return err
			}
		}
		return tx.QueryRow(`INSERT INTO uploads (id, transfer, item, step, source_connection, source_path, target_connection, target_path, target_key)
			VALUES (?, ?, ?, 'erase', ?, ?, ?, ?, ?) RETURNING n`, strings.ToLower(rand.Text()), e.transfer, it.n,
			e.folder.Connection, e.folder.Path, e.folder.Connection, e.folder.Path, key(e.folder.Path, true)).Scan(&e.upload)
	})
	switch {
	case err != nil:
		e.upload, e.things, e.news = 0, nil, nil
		return err
	case busy, isNew:
		return s.wait(r, it, 0, nil)
	case moved != nil:
		return moved.errBusy()
	}
	return nil
}

// hasTheWay reports whether the transfer still has to delete something that can only be found through a link in this
// folder. So that goes first.
func (e *erasure) hasTheWay(tx *sql.Tx) (bool, error) {
	// Hardly any folder has such things, and with the plus the items are only read if one has.
	return has(tx, "SELECT 1 FROM trash WHERE "+isInside+` AND behind <> '' AND behind > ? AND behind < ?
		AND +n IN (SELECT trash FROM items WHERE transfer = ? AND state IN ('queued', 'copying'))`,
		append(inside(e.folder), e.folder.Path+"/", e.folder.Path+"0", e.transfer)...) // which comes after the slash
}

// refuse returns an error if a thing has to stay as it is.
func (th *thing) refuse(folder wire.Location, left doubts) error {
	switch some := left.about(th.trashRow); {
	case some != nil:
		return some[0].refuse(th.trashRow)
	case !th.isInItsOperation():
		return wire.Errorf(wire.CodeChanged, "the folder %q is not the one for what was deleted together with %q, so nothing was deleted", shown(folder), shown(th.was()))
	case th.isTwice && th.way != "": // the bucket was switched between the two, and only the list knows what the markers hide
		return wire.Errorf(wire.CodeChanged, "the list has two things with the place %q, so nothing was deleted; put one of them back first, and then delete it again", shown(th.at()))
	case th.isTwice: // earlier versions have written that down
		return wire.Errorf(wire.CodeChanged, "the list has %q twice, so nothing was deleted; take one of them off the list", shown(th.at()))
	case slices.ContainsFunc(th.inside, func(e trashRow) bool { return e.restore != th.restore }): // nobody could see before that it goes too
		return wire.Errorf(wire.CodeChanged, "%q holds more than could be seen when it was chosen, namely %d other things that were deleted, so it was left alone; look at the trash again", shown(th.was()), len(th.inside))
	}
	return nil
}

// unseen returns an error if a thing is an old version that the server does not show.
func (th *thing) unseen(answers []answer) error {
	if !slices.ContainsFunc(answers, func(a answer) bool { return a.oldAt(th.at(), errUnseen) }) {
		return nil
	}
	return wire.Errorf(wire.CodeChanged, "the server shows nothing at %q, where the old version of %q should be, so nothing was deleted. It can be a symbolic link that leads nowhere from there, which this server does not show, or it has never got there. Look for it on the server itself, delete it there, and take it off the list",
		shown(th.at()), shown(th.was()))
}

// find ends a thing that the list does not have at its place any more.
func (th *thing) find(tx *sql.Tx, answers []answer) error {
	row, err := trashByNumber(tx, th.n)
	if err == nil {
		if th.trashRow = row; row.problem != nil { // see settle
			th.end(false, wire.Errorf(row.problem.Code, "%s", row.problem.Message))
			return nil
		}
		th.end(false, wire.Errorf(wire.CodeChanged, "%q is at %q by now, so nothing was deleted; look at the trash again", shown(row.was()), shown(row.at())))
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := th.at()
	if i := slices.IndexFunc(answers, func(a answer) bool { return a.oldAt(now, ErrNotMoved) }); i >= 0 {
		th.end(false, leftOut{wire.Errorf(wire.CodeChanged, "nothing is at its place in the trash, so nothing was deleted; what is at %q is still the old version, or something newer", shown(answers[i].source))})
		return nil
	}
	for _, a := range answers {
		now = a.whereIs(now)
	}
	if now == th.at() {
		th.end(false, wire.Errorf(wire.CodePathNotFound, "%q is not in the trash any more", shown(now)))
		return nil
	}
	th.end(false, leftOut{wire.Errorf(wire.CodeChanged, "it is at %q and not at its place in the trash, so nothing was deleted", shown(now))})
	return nil
}

// isInItsOperation reports whether an entry is in the folder of the transfer that has put it into the
// trash. That has the random id of the transfer in its name, so a folder at the same path on another
// disk, or of another user, is not the same.
func (e trashRow) isInItsOperation() bool {
	folder := above(e.at()).Path
	_, id, _ := strings.Cut(operationIn(folder), "_") // behind the day
	_, id, _ = strings.Cut(id, "_")
	return isOperation(folder) && isCalled(id, strings.TrimPrefix(e.transferID, "t_"))
}

// isCalled reports whether something has the name of an operation, with or without the mark that a vault puts behind it.
func isCalled(name, operation string) bool {
	return name == operation || len(name) == len(operation)+names.MarkSize && strings.HasPrefix(name, operation)
}

// operationIn is the name of the operation to which a folder in the trash belongs.
func operationIn(folder string) string {
	_, name := split(folder)
	if _, own, isOwn := strings.Cut(name, "trash-"); isOwn {
		return own
	}
	return name
}

// mark notes in the entry of a folder, and in those inside of it, that a part can be gone. In a bucket that keeps versions,
// a file has parts too: its versions.
func (th *thing) mark(tx *sql.Tx) error {
	if !canHold(th.kind) && th.way != wire.WayVersions {
		return nil
	}
	for _, e := range append([]trashRow{th.trashRow}, th.inside...) {
		if err := exec(tx, sqlf("UPDATE trash SET erased = iif(erased = 0, ?, erased), restore = ? WHERE n = ?", th.n, th.restore, e.n)); err != nil {
			return err
		}
		if e.erased == 0 {
			th.marked = append(th.marked, e.n)
		}
	}
	return nil
}

// unmark takes that back, because nothing has happened.
func (th *thing) unmark(tx *sql.Tx) error {
	for _, n := range th.marked {
		if err := exec(tx, sqlf("UPDATE trash SET erased = 0 WHERE n = ?", n)); err != nil {
			return err
		}
	}
	return nil
}

// isBack takes back also what an earlier step has marked, because nothing of the thing is gone.
func (th *thing) isBack() (changes []statement) {
	for _, e := range append([]trashRow{th.trashRow}, th.inside...) {
		changes = append(changes, sqlf("UPDATE trash SET erased = 0 WHERE n = ? AND erased = ?", e.n, th.n))
	}
	return changes
}

// finishErase has the server delete the things, and writes down what has become of them.
func (s *Service) finishErase(ctx context.Context, r *run, it item, e *erasure) {
	err := s.erase(ctx, r, e)
	changes := s.lookAgain(ctx, r, e)
	if e.asks && !e.begun && wire.CodeOf(err) == wire.CodeCannotErase {
		err = s.lookOnceMore(ctx, r, e)
	}
	if isRefused(err) && !e.begun {
		for _, th := range e.things {
			if !th.hasEnded { // also if the server was only asked
				th.end(false, err)
				e.news = append(e.news, th)
			}
		}
		err = nil
	}
	if i := slices.IndexFunc(e.things, func(th *thing) bool { return !th.hasEnded }); err == nil && i >= 0 {
		err = cmp.Or(e.things[i].err, error(wire.Errorf(wire.CodeRemoteError, "the server has not said what has become of %q", shown(e.things[i].was()))))
	}
	if err != nil {
		s.putOff(r, it, e, err, changes...)
		return
	}
	s.release(r, e, changes...)
}

// lookOnceMore looks at the things that nobody could see, where the server cannot say what is gone. A single look can miss
// one. Each one that is missing has its end, and the error is about the others.
func (s *Service) lookOnceMore(ctx context.Context, r *run, e *erasure) (err error) {
	for _, th := range e.things {
		switch _, lookErr := s.lookAt(ctx, r, th.at()); {
		case isMissing(lookErr):
			th.end(false, wire.Errorf(wire.CodePathNotFound, "%q is not at its place in the trash", shown(th.was())))
			e.news = append(e.news, th)
		case lookErr != nil:
			return lookErr
		default: // so the next try compares it
			err = wire.Errorf(wire.CodeRemoteError, "the server has not shown %q for a moment", shown(th.was()))
		}
	}
	return err
}

// isRefused is true for errors of Erase after which certainly nothing has happened, and no request is at work.
func isRefused(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound, wire.CodeChanged, wire.CodeCannotErase, wire.CodeNotFound:
		return !errors.As(err, new(held))
	}
	return false
}

// erase calls Erase for the things of a step.
func (s *Service) erase(ctx context.Context, r *run, e *erasure) error {
	call := Erase{Folder: e.folder, Operation: operationIn(e.folder.Path), Whole: e.whole, Ask: e.asks}
	for _, th := range e.things {
		_, name := split(th.place)
		one := Erased{ID: th.id, Name: name, Size: th.fileSize(), MTime: th.mtime, CanBeHidden: th.canBeHidden}
		if kind := shownKind(th.kind); kind != nil {
			one.Kind = *kind
		}
		for _, other := range th.inside {
			one.Holds = append(one.Holds, strings.TrimPrefix(above(other.at()).Path, th.place+"/"))
		}
		if th.way == wire.WayVersions {
			one.Hidden = &Hidden{Path: th.path, Known: func(part int) ([]Object, error) { return s.known(r, th.id, part) }}
		}
		slices.Sort(one.Holds)
		one.Holds = slices.Compact(one.Holds)
		call.Things = append(call.Things, one)
	}
	isAsked := false
	err := s.ask(ctx, r, func() error {
		isAsked = true
		return s.files.Erase(ctx, call, Erasing{
			Gone: func(things int64) {
				s.wentAway(r, things)
				e.begun = e.begun || things > 0
				s.note(r, e)
			},
			Ended: func(name string, partly bool, err error) {
				if th := e.names[name]; th != nil {
					s.ended(ctx, r, e, th, partly, err)
				}
				s.note(r, e)
			},
			Link: func(name, path string) error {
				if th := e.names[name]; th != nil {
					return s.isLink(r, th, strings.TrimSuffix(th.place+"/"+path, "/"))
				}
				return nil
			},
		})
	}, e.folder)
	if !isAsked { // another step has found out meanwhile that only the user can open the connection
		for _, th := range e.things {
			th.untouched = true
		}
	}
	return err
}

// isLink writes down that there is a symbolic link at a place, which the server has shown as the folder that
// it leads to. It can be a thing, or inside of one. What the list has behind it is in the trash of that
// folder, and does not go with the thing. That has to be known for ever: after an interruption, the link can be gone, and
// then nobody says it once more.
func (s *Service) isLink(r *run, th *thing, place string) error {
	err := s.write(r, func(tx *sql.Tx) error {
		return exec(tx,
			sqlf("UPDATE trash SET kind = ?, erased = iif(erased = n, 0, erased) WHERE n = ? AND place = ?", string(wire.Link), th.n, place), // a link goes as a whole
			sqlf("UPDATE trash SET erased = iif(erased = ?1, 0, erased), behind = iif(length(behind) < length(?2), ?2, behind) WHERE connection = ?3 AND place_key >= ?4 AND place_key < ?5 AND place > ?6 AND place < ?7",
				append(append([]any{th.n, place}, inside(wire.Location{Connection: th.connection, Path: place})...), place+"/", place+"0")...)) // which comes after the slash
	})
	if err != nil {
		return err
	}
	th.inside = slices.DeleteFunc(th.inside, func(e trashRow) bool { return isIn(e.place, place) })
	if place == th.place {
		th.kind, th.marked = string(wire.Link), nil
	}
	return nil
}

// wentAway counts the files and folders that a step has deleted so far.
func (s *Service) wentAway(r *run, things int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.runs[r] {
		return
	}
	s.showsLife(r, r.connections...)
	if things <= r.gone {
		return
	}
	if r.gone == 0 {
		s.advances(r, r.connections)
	}
	if m := s.memory[r.transfer]; m != nil {
		m.gone += things - r.gone
	}
	r.gone = things
	s.announce(r.id)
}

// ended is called when the server is done with a thing.
func (s *Service) ended(ctx context.Context, r *run, e *erasure, th *thing, partly bool, err error) {
	switch {
	case th.hasEnded:
		return
	case e.asks && err != nil:
		th.isWhole = errors.As(err, new(Whole))
		return
	case err != nil && WasInterrupted(ctx, err) && !(partly && wire.CodeOf(err) == wire.CodeCannotErase):
		// That is mostly not about the thing: the whole call comes to nothing. But if the server has only hidden the thing, no
		// later call could find that out.
		th.untouched, th.err = !partly, err
		return
	}
	th.end(partly, err)
	th.isFound = wire.CodeOf(err) == wire.CodeChanged
	e.begun = e.begun || partly || err == nil
	e.news = append(e.news, th)
}

const (
	notePause = time.Second // the time between two changes of the database by one step
	mostNews  = 500
)

// note writes down now and then what has ended, so that a crash does not lose it, and so that everybody can
// see it. If that fails, the next try has it too.
func (s *Service) note(r *run, e *erasure) {
	isEarly := time.Since(e.noted) < notePause
	if len(e.news) == 0 || isEarly && (e.fails || len(e.news) < mostNews) {
		return
	}
	e.noted = time.Now()
	e.fails = s.writeNews(r, e, nil) != nil
}

// hasNews notes that there is less in the trash of some transfers.
func (e *erasure) hasNews(transfers ...string) {
	if e.from == nil {
		e.from = map[string]bool{}
	}
	for _, id := range transfers {
		e.from[id] = true
	}
}

// tell says that at the end of a step. These transfers have all their sources with them, and that can be a
// megabyte.
func (s *Service) tell(e *erasure) {
	for id := range e.from {
		s.changed(id)
	}
}

// writeNews writes down what has ended. If first is not nil, it comes before that in the same change, and
// more comes afterwards.
func (s *Service) writeNews(r *run, e *erasure, first func(tx *sql.Tx) error, more ...statement) error {
	err := s.write(r, func(tx *sql.Tx) error {
		if first != nil {
			if err := first(tx); err != nil {
				return err
			}
		}
		gone := map[int64]bool{} // the transfers from whose trash something is gone
		var found []int64
		for _, th := range e.news {
			if err := s.writeEnd(tx, th, gone); err != nil {
				return err
			}
			if th.isFound {
				found = append(found, th.n)
			}
		}
		if err := exec(tx, keepNews("n IN (SELECT value FROM json_each(?))", packJSON(found))); err != nil {
			return err
		}
		for n := range gone {
			ids, err := list(tx, func(row scanner) (id string, err error) { return id, row.Scan(&id) }, "SELECT id FROM transfers WHERE n = ?", n)
			if err != nil {
				return err
			}
			e.hasNews(ids...)
		}
		// That one of the two places is empty by now does not say that the thing has ever been at the other one.
		var emptied places
		for _, th := range e.news {
			if th.err == nil {
				emptied.add(th.at())
			}
		}
		if len(gone) > 0 {
			if err := dropDoubts(tx, emptied); err != nil {
				return err
			}
		}
		return exec(tx, more...)
	})
	if err != nil {
		return err
	}
	e.news = nil
	s.changed(r.id)
	return nil
}

// writeEnd writes down what has become of one thing.
func (s *Service) writeEnd(tx *sql.Tx, th *thing, gone map[int64]bool) error {
	if th.err == nil {
		changes := []statement{sqlf("UPDATE items SET state = 'done', error = NULL, not_before = 0, starts = 0 WHERE n = ?", th.item)}
		for _, e := range append(th.inside, th.trashRow) {
			gone[e.transfer] = true
			changes = append(changes, sqlf("DELETE FROM trash WHERE n = ?", e.n))
		}
		return exec(tx, changes...)
	}
	why := s.payload(th.err)
	state, attempts, reason := failed, 1, packReason(why)
	if errors.As(th.err, new(leftOut)) {
		state, attempts = skipped, 0
	}
	if !th.partly {
		if err := th.unmark(tx); err != nil {
			return err
		}
		if errors.As(th.err, new(Whole)) {
			if err := exec(tx, th.isBack()...); err != nil {
				return err
			}
		}
	}
	entries, problem := []int64{th.n}, "?1"
	if th.partly && why.Code == wire.CodeCannotErase && why.Retryable { // the server has only hidden it, see Erasing
		problem = asHidden(problem)
		// So is what is inside, and the folder can leave the list before that.
		for _, e := range th.inside {
			entries = append(entries, e.n)
		}
	}
	// Nothing tries it again by itself: what could not be deleted once is looked at by the user.
	return exec(tx,
		sqlf("UPDATE items SET state = ?, attempts = attempts + ?, error = ?, not_before = 0, starts = 0 WHERE n = ?", state, attempts, reason, th.item),
		sqlf("UPDATE trash SET "+newProblem(problem)+" WHERE n IN (SELECT value FROM json_each(?2))", reason, packJSON(entries)))
}

// keepNews writes down that an erase has found something else at the place of some entries, if their problem says that. This comes
// together with the problem: if nobody can look at the thing afterwards, the list goes on to show the old one.
func keepNews(which string, args ...any) statement {
	return sqlf("UPDATE trash SET news = problem, news_at = max(?, "+afterAll+"), news_after = (SELECT coalesce(max(n), 0) FROM transfers) WHERE problem ->> '$.code' = 'changed' AND "+which,
		append([]any{time.Now().UnixMilli()}, args...)...)
}

// afterAll is later than every time that somebody can have seen in the list, see count. The clock can have been set back.
const afterAll = "(SELECT max(max(created_at), max(news_at)) + 1 FROM trash)"

// lookAgain looks at the things that are not what the list has. The list shows what is there from now on,
// and whoever chooses it again deletes it. What nobody has looked at any more has to be chosen once more.
func (s *Service) lookAgain(ctx context.Context, r *run, e *erasure) (changes []statement) {
	for _, th := range e.things {
		if !th.hasEnded || wire.CodeOf(th.err) != wire.CodeChanged {
			continue
		}
		found, err := s.lookAt(ctx, r, th.at())
		if saysNothing(err) {
			break
		}
		if err != nil {
			continue
		}
		var size, mtime any
		if found.Kind == wire.File {
			size, mtime = packSize(found.Size), packTime(found.MTime)
		}
		// Whoever has seen the old one has not seen this. So it is newer than everything that was there, see count.
		changes = append(changes, sqlf(`UPDATE trash SET created_at = iif(kind = ?1 AND size IS ?2 AND mtime IS ?3, created_at, max(?4, `+afterAll+`)),
			kind = ?1, size = ?2, mtime = ?3 WHERE n = ?5`, storedKind(found.Kind), size, mtime, time.Now().UnixMilli(), th.n))
	}
	return changes
}

// putOff writes down that a step has not come to its end, and when it goes on. If something has begun, the
// server is asked first whether it has ended, see settleErase.
func (s *Service) putOff(r *run, it item, e *erasure, err error, more ...statement) {
	now := time.Now()
	attempts, notBefore, asksAt, reason := "attempts", time.Time{}, now, any(nil)
	switch {
	case unsettled(err):
	case errors.As(err, new(held)): // all others go first when the gate opens
		notBefore, reason = now, packReason(s.payload(err))
	case errors.Is(err, ErrAtWork): // for as long as it takes
		asksAt = now.Add(retryPauses[len(retryPauses)-1])
		notBefore, reason = asksAt, packReason(s.payload(err))
	case wire.CodeOf(err) == wire.CodeRemoteDenied:
		attempts, reason = strconv.Itoa(len(retryPauses)+1), packReason(s.payload(err))
	default:
		attempts, reason = "attempts + 1", packReason(s.payload(err))
		notBefore = now.Add(retryPauses[min(it.attempts, len(retryPauses)-1)])
	}
	if e.begun { // a large folder can need more than three connections
		attempts = "0"
	}
	which, args := "state = 'copying'", []any(nil)
	switch {
	case e.upload != 0:
	case unsettled(err) || errors.As(err, new(held)):
		// Nothing keeps the others but the gate. There can be thousands, and the next try can fail like this one.
		which, args = "state = 'queued' AND n = ?", []any{it.n}
	default:
		which, args = "state = 'queued' AND (not_before <= ? OR n = ?)", []any{now.UnixMilli(), it.n}
	}
	changes := append(more, e.change("attempts = "+attempts+", not_before = ?, error = coalesce(?, error), starts = 0", []any{packMoment(notBefore), reason}, which, args...))
	if e.upload == 0 {
		s.release(r, e, changes...)
		return
	}
	_ = s.writeNews(r, e, func(tx *sql.Tx) error {
		for _, th := range e.things {
			if th.untouched && !th.hasEnded {
				if err := th.unmark(tx); err != nil {
					return err
				}
			}
		}
		return nil
	}, append(changes, sqlf("UPDATE uploads SET not_before = ?, starts = 0 WHERE n = ?", packMoment(asksAt), e.upload))...)
}

// release writes down that nobody is at work in the folder any more. What is left goes on, or has failed if
// it has no attempt left.
func (s *Service) release(r *run, e *erasure, more ...statement) {
	most := len(retryPauses)
	err := s.writeNews(r, e, nil, append(more,
		sqlf("DELETE FROM uploads WHERE n = ?", e.upload),
		sqlf("UPDATE trash SET "+newProblem("given_up.error")+" FROM (SELECT trash, error FROM items WHERE "+inGroup+" AND state IN ('copying', 'queued') AND attempts > ?) AS given_up WHERE trash.n = given_up.trash",
			append(e.args(), most)...),
		keepNews("n IN (SELECT trash FROM items WHERE "+inGroup+" AND state IN ('copying', 'queued') AND attempts > ?)", append(e.args(), most)...),
		e.change("starts = iif(state = 'copying', 0, starts), state = iif(attempts > ?, 'failed', 'queued')", []any{most},
			"(state = 'copying' OR state = 'queued' AND attempts > ?)", most))...)
	if err == nil {
		s.tidyFolder(r, e.folder)
	}
}

// settleErase finds out whether the last call for a folder has ended, and what is gone since. It never
// deletes anything itself: the transfer can have been cancelled.
func (s *Service) settleErase(r *run, it item, u upload) {
	e := erasure{upload: u.n, asks: true}
	defer s.tell(&e)
	err := s.read(r, func(tx *sql.Tx) (err error) {
		if e.group, err = findGroup(tx, u.transfer, u.Source, u.item); err == nil {
			_, err = s.readErase(tx, &e, "")
		}
		return err
	})
	if err != nil {
		return
	}
	// The originals of a move that nobody has begun with have a step of their own, which looks at them before anything else.
	// Only a folder has a mark that says so, see mark. A request for anything else can be on its way.
	e.things = slices.DeleteFunc(e.things, func(th *thing) bool {
		isLeft := slices.ContainsFunc(th.inside, func(e trashRow) bool { return e.isCompared(true) }) || canHold(th.kind) && th.isCompared(false)
		if isLeft {
			_, name := split(th.place)
			delete(e.names, name)
			e.whole = false
		}
		return isLeft
	})
	r.silent = true // if there is no answer about the folder, the connection can work all the same, and is asked by itself
	err = s.erase(s.ctx, r, &e)
	if waits(wire.CodeOf(err)) && !errors.As(err, new(held)) && !errors.Is(err, ErrAtWork) && u.tries >= len(retryPauses) {
		// One of the things can end the connection each time. The question that counts is not about them.
		err = s.erase(s.ctx, r, &erasure{group: e.group, asks: true})
	}
	if waits(wire.CodeOf(err)) {
		u.tries = min(u.tries, len(retryPauses)-1) // it can be silent because it is at work, so nobody gives up
	}
	// Any other error says that no request is known to be at work, see Erase.Ask. It can be the same for ever, and
	// then nothing in this folder could ever be put back. What a request can have been for keeps its mark in the
	// trash, so nobody can put that back anyhow. Only what a bucket hides can come back all the same, see canComeBack.
	// There Erase waits as long as the request can still arrive.
	var whole []statement // who has cancelled that wants to have them back
	for _, th := range e.things {
		if th.isWhole && err == nil {
			whole = append(whole, th.isBack()...)
		}
	}
	if err != nil && !isRefused(err) && s.postpone(r, u, err) {
		// After a crash, the items are in the queue again. There they would hide those of other folders.
		_ = s.writeNews(r, &e, nil, e.change("state = 'copying'", nil, "state = 'queued'"))
		return
	}
	s.release(r, &e, whole...)
}

// ForgetEntries takes entries off the list of the trash, and touches no file. Only what has a problem may
// go: everything else would stay where no list has it. What is around something that can be nowhere else stays too, see
// keepAround.
func (s *Service) ForgetEntries(ctx context.Context, f wire.ForgetTrash) (forgotten wire.ForgottenTrash, err error) {
	from := map[string]bool{} // the transfers with news
	forgotten.Entries = []wire.TrashEntry{}
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		rows, err := s.forgettable(tx, f)
		if err != nil {
			return err
		}
		doubts, err := findDoubts(tx)
		if err != nil {
			return err
		}
		var left places
		for _, e := range rows {
			id, err := takeOff(tx, e)
			if err != nil {
				return err
			}
			if err := e.keepAround(tx); err != nil {
				return err
			}
			from[id] = true
			left.add(e.at())
			one := e.show(doubts.about(e) != nil)
			one.Transfer = id
			forgotten.Entries = append(forgotten.Entries, one)
		}
		forgotten.Removed = len(rows)
		return dropDoubts(tx, left)
	})
	if err != nil {
		return wire.ForgottenTrash{}, err
	}
	for id := range from {
		s.changed(id)
	}
	return forgotten, nil
}

// forgettable returns the entries that somebody wants to have off the list. An id that is not there any more
// is no error. Of all that are missing at their places, those stay with which a transfer works.
func (s *Service) forgettable(tx *sql.Tx, f wire.ForgetTrash) ([]trashRow, error) {
	query, args := "SELECT "+trashColumns+" FROM trash WHERE problem IS NOT NULL", []any(nil)
	switch {
	case !f.Missing && len(f.IDs) == 0:
		return nil, wire.Errorf(wire.CodeBadRequest, "nothing was chosen").WithField("ids")
	case !f.Missing:
		query, args = "SELECT "+trashColumns+" FROM trash WHERE id IN (SELECT value FROM json_each(?))", append(args, packJSON(f.IDs))
	case f.Connection != nil:
		query, args = query+" AND connection = ?", append(args, *f.Connection)
	}
	rows, err := list(tx, scanTrash, query, args...)
	if err != nil {
		return nil, err
	}
	doubts, err := findDoubts(tx)
	if err != nil {
		return nil, err
	}
	if f.Missing {
		// What can also be at another place is not missing, and nor is what the server has perhaps only hidden.
		rows = slices.DeleteFunc(rows, func(e trashRow) bool {
			return e.problem.Code != wire.CodePathNotFound || e.isHidden || doubts.about(e) != nil
		})
	}
	askers, err := findAskers(tx, rows)
	if err != nil {
		return nil, err
	}
	refuse, err := s.findBusy(tx)
	if err != nil {
		return nil, err
	}
	var free []trashRow
	for _, e := range rows {
		switch err := cmp.Or(askers.refuse(e), refuse(e.at(), e.known())); {
		case err != nil && !f.Missing:
			return nil, err
		case err != nil:
		case e.shownProblem(doubts.about(e) != nil) == nil:
			return nil, wire.Errorf(wire.CodeBadRequest, "%q has no problem, so it stays in the list; put it back or delete it for good", shown(e.was())).WithField("ids")
		default:
			free = append(free, e)
		}
	}
	return free, nil
}
