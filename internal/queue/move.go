package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A move, a delete and a restore give one thing after the other a new place, each with one rename at
// the server. Before a rename, a row in uploads says what is about to happen. It goes away together
// with the result. So a step that was interrupted, or whose answer was lost, is found again, and the
// next call finds out what has become of it. For a delete, the same transaction writes the row in the
// table trash, so that nothing is ever in the trash without the database knowing where.
//
// For a copy, the queue may try again whenever it is in doubt. Here the thing is the only one there
// is, and in doubt nothing may be done before somebody has looked at both places.

// mostMoves is the number of things that are moved side by side, beside the files that are copied.
const mostMoves = 8

// moves returns the items of a move or a delete, and those of the originals of a move to another connection.
func moves(t transfer, sources []wire.Source) []item {
	items := make([]item, len(sources))
	for i, source := range sources {
		it := item{how: byMove, state: queued, source: source.Location, kind: storedKind(source.Kind), size: source.Size}
		it.seen = seen{Kind: source.Kind, Size: source.Size}
		if source.MTime != nil {
			it.mtime, it.seen.MTime = source.MTime, packTime(source.MTime).(string)
		}
		it.targetPath = join(t.target.Path, t.nameOf(source.Location))
		if t.operation == wire.OperationDelete || t.takesAway() {
			// It keeps its name there, so that anybody can see what it was. If two names differ only in case
			// or in their Unicode form, the second one waits for the first, see beginMove.
			it.how = toTrash
			_, it.targetPath = split(source.Path)
		}
		if t.takesAway() {
			it.state, it.place = stateWaits, placeOfOriginals
		}
		items[i] = it
	}
	return items
}

// byServer is what a moved item has for the proof of a copy.
const byServer = "moved"

// onServer is what it has if an object store has copied everything itself, and each copy was proven there.
const onServer = "server"

const noteLimit = 3 * time.Second

// noteDisk writes down where the disk with the target folder of a move is mounted, if that is on this
// computer. A move can wait for hours, and by then the folder can be the empty one below that disk. A
// server is not asked, because it can be offline.
func (s *Service) noteDisk(ctx context.Context, t *transfer, items []item) error {
	if !s.files.IsLocal(t.target) || !t.takesAway() && !slices.ContainsFunc(items, t.leavesFolder) {
		return nil
	}
	// The user waits for the answer, and a dead network drive never gives one.
	ctx, cancel := context.WithTimeout(ctx, noteLimit)
	defer cancel()
	mount, err := s.files.Folder(ctx, t.target)
	switch code := wire.CodeOf(err); {
	case err == nil:
		t.mount = sql.NullString{String: mount, Valid: true}
	case ctx.Err() != nil:
		return wire.Errorf(wire.CodeRemoteTimeout, "the disk with the folder %q does not answer", shown(t.target)).WithField("target")
	case code != wire.CodePathNotFound && code != wire.CodeNotAFolder: // these turn out later, as for every other transfer
		return wire.Errorf(code, "%s", message(aboutTarget(err))).WithField("target")
	}
	return nil
}

// checkMove refuses a source that no move or delete can have.
func checkMove(n *wire.NewTransfer, source wire.Source, isApart bool) error {
	refuse := func(field, format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
	}
	switch source.Kind {
	case "", wire.File, wire.Folder, wire.Link, wire.Special:
	default:
		return refuse("sources", "there is no kind %q", source.Kind)
	}
	switch {
	case source.Path == "":
		return refuse("sources", "a whole connection cannot be moved or deleted")
	case n.Operation == wire.OperationDelete && isInTrash(source.Path):
		return refuse("sources", "%q is in the trash already", shown(source.Location))
	case isApart && isInTrash(source.Path):
		return refuse("sources", "%q is in a trash; put it back first, or copy it", shown(source.Location))
	}
	return nil
}

// checkName refuses a new name that is none, or that the engine would take for one of its own.
func checkName(n wire.NewTransfer) error {
	refuse := func(format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField("name")
	}
	_, isPartial := partialID(n.Name)
	switch {
	case n.Name == "":
	case n.Operation != wire.OperationMove:
		return refuse("only a move can give something a new name")
	case len(n.Sources) != 1:
		return refuse("only one thing at a time can get a new name")
	case n.Name == "." || n.Name == ".." || strings.ContainsAny(n.Name, "/\x00"):
		return refuse("%q is not a name", n.Name)
	case isPartial || IsTrash(n.Name):
		return refuse("the name %q is for filebridge itself", n.Name)
	}
	return nil
}

// foldersOf returns the folders in which a transfer makes something appear or disappear.
func foldersOf(t transfer, sources []wire.Location) []wire.Location {
	folders, known := []wire.Location{}, map[wire.Location]bool{}
	if t.erases() {
		return folders // what goes away is in a trash
	}
	add := func(at wire.Location) {
		if !known[at] {
			known[at] = true
			folders = append(folders, at)
		}
	}
	if !t.copies() || t.takesAway() {
		for _, at := range sources { // of a restore, these are the old places
			add(above(at))
		}
	}
	if t.target.Connection != "" {
		add(t.askedTarget())
	}
	return folders
}

// move shares the places for moves between the transfers, in the way of upload. A step that has made no
// progress for some time waits for a frozen server, and counts only for its own transfer. So does one in an object store,
// because eight large folders would hold up every rename for hours.
func (p *pass) move(jobs []job) {
	running, total := map[int64]int{}, 0
	for r := range p.runs {
		if r.kind != moving {
			continue
		}
		running[r.transfer]++
		if left := quietLimit - p.now.Sub(r.moved); left > 0 && !r.relocates {
			total++
			p.wait = min(p.wait, left)
		}
	}
	for ; total < mostMoves; total++ {
		var best *run
		for _, j := range jobs {
			if j.stage != queued || j.copies() || j.erases() || running[j.n] >= mostMoves {
				continue
			}
			i := slices.IndexFunc(j.steps, func(st step) bool { return st.kind == moving && !p.busy[st.item] && p.ready(st) })
			if i >= 0 && (best == nil || running[j.n] < running[best.transfer] ||
				running[j.n] == running[best.transfer] && p.memory[j.n].served < p.memory[best.transfer].served) {
				best = j.steps[i].run
			}
		}
		if best == nil {
			return
		}
		p.served++
		p.memory[best.transfer].served = p.served
		running[best.transfer]++
		p.busy[best.item] = true
		p.start(best, func(ctx context.Context) { p.moveItem(ctx, best) })
	}
}

// moveItem gives one thing its new place, from queued to done.
func (s *Service) moveItem(ctx context.Context, r *run) {
	var t transfer
	var it item
	var begun upload // in an object store
	err := s.begun(r, s.write(r, func(tx *sql.Tx) (err error) {
		if it, err = r.begin(tx, queued); err != nil {
			return err
		}
		if t, err = transferByNumber(tx, it.transfer); err != nil {
			return err
		}
		begun, err = relocationOf(tx, it)
		return err
	}))
	if err != nil {
		return
	}
	if t.isVolume() {
		defer s.stepped(r)
	}
	s.show(r, wire.ItemMoving)
	var row trashRow
	if begun.n == 0 {
		if it.trash != 0 {
			// It can have to wait for something around it for hours, and nobody has to be asked for that.
			if row, err = s.nextFromTrash(r, t, &it); errors.Is(err, errWaits) {
				return
			}
		}
		if err == nil && it.how != toTrash { // also if an earlier try can still happen
			err = s.staysReadable(t, it.goal(t), it.kind, row.createdAt)
			if err != nil {
				s.conclude(r, it, queued, err)
				return
			}
		}
	}
	if store, err := s.askStore(ctx, r, it.source, it.how); begun.n != 0 || !errors.Is(err, errors.ErrUnsupported) {
		s.relocateItem(ctx, r, t, it, begun, store, err)
		return
	}
	u, isTried, err := s.triedMove(ctx, r, t, &it)
	isTried = isTried && s.goesOn(r, &it, u)
	if err == nil && t.isPart() {
		err = s.asksRun(ctx, r, t, it)
	}
	if err == nil && !isTried {
		u, err = s.prepareMove(ctx, r, t, &it)
		if err == nil && it.how != toTrash && !t.unencrypted {
			if err = s.staysReadableIn(u.Target, it.kind, row.createdAt, nil); err != nil {
				// If something is there, the thing gets another name, and nothing comes into that folder.
				if isTaken, hasErr := s.has(ctx, r, u.Target); isTaken || hasErr != nil {
					err = hasErr
				}
			}
		}
	}
	if err == nil && it.isOver() {
		err = s.lookAtOver(ctx, r, &it, u)
	}
	if t.isPart() {
		err = s.sincePlan(ctx, r, t, it, err)
	}
	if err == nil {
		err = s.beginMove(r, t, &it, &u)
	}
	switch {
	case errors.Is(err, errWaits), errors.Is(err, errArrived):
		return
	case errors.Is(err, errNeverLeft):
		s.neverLeft(r, it, u)
		return
	}
	if err != nil {
		s.conclude(r, it, queued, err, sqlf("UPDATE items SET kind = ? WHERE n = ?", it.kind, it.n))
		if it.how == toTrash {
			s.tidy(r, u.Target)
		}
		if t.isPart() {
			s.leaveFolder(r, t, it, u, err)
		}
		return
	}
	if it.isOver() {
		s.moveOver(r, t, it, u, false)
		return
	}
	if isTried {
		s.settleMove(r, t, it, u)
		return
	}
	s.finishMove(r, t, it, u, false, false)
}

// lookBack looks at the old place of a move whose end nobody knows, and finds out how the server shows links, see isOther.
func (s *Service) lookBack(r *run, u *upload) (found wire.Entry, err error) {
	if u.names, err = s.rules(s.ctx, r, u.Source); err != nil {
		return found, err
	}
	return s.lookAt(s.ctx, r, u.Source)
}

// alive notes that a step goes on. Which server has answered, ask has noted: the other one of the step can be silent meanwhile.
func (s *Service) alive(r *run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.showsLife(r)
}

// lookAt asks what is at a path. The error is path_not_found only if there is certainly nothing.
func (s *Service) lookAt(ctx context.Context, r *run, at wire.Location) (found wire.Entry, err error) {
	err = s.ask(ctx, r, func() (err error) {
		found, err = s.files.Look(ctx, at)
		return err
	}, at)
	if err == nil {
		s.alive(r)
	}
	return found, err
}

func isMissing(err error) bool {
	return wire.CodeOf(err) == wire.CodePathNotFound && !errors.As(err, new(held))
}

// triedMove returns the move that was given up for an item although nobody knows how it has ended, if
// there is one and the user tries it again now. It goes on where it has stopped. The error is errArrived if there is
// nothing left to do.
func (s *Service) triedMove(ctx context.Context, r *run, t transfer, it *item) (u upload, isTried bool, err error) {
	if it.seen.Tried == "" {
		return u, false, nil
	}
	goal := ""
	if it.trash != 0 {
		row, err := s.nextFromTrash(r, t, it)
		if err == nil {
			it.targetPath = row.path
			goal, err = s.triedGoal(r, *it)
		}
		if err != nil {
			return u, false, err
		}
		if !isInTrash(goal) {
			it.targetPath = goal
		}
	}
	u = moveOf(t, *it)
	if goal != "" {
		u.Target.Path = goal
	}
	u.Item, u.Seen = it.seen.Tried, entry(it.source.Path, it.size, it.mtime)
	if it.how != toTrash {
		return u, true, nil
	}
	source, isLeft, isTaken := u.Source.Path, false, false
	err = s.read(r, func(tx *sql.Tx) error {
		var isErased bool
		err := tx.QueryRow("SELECT place, erased <> 0, coalesce((SELECT source FROM doubts WHERE id = trash.id), ?) FROM trash WHERE id = ?", source, u.Item).Scan(&u.Target.Path, &isErased, &source)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // it was there and has come back since
		}
		if err != nil {
			return err
		}
		// If its erase has begun since, or if nobody knows where that place is itself, the entry stays as it is, and
		// this is a new move.
		isElsewhere, err := isInDoubt(tx, u)
		isTried = !isElsewhere && !isErased
		if isLeft = !isTried; err == nil && isTried {
			// Another move can have taken it from its old place, or from the new one, and nobody knows that either.
			isTaken, err = has(tx, "SELECT 1 FROM doubts WHERE connection = ? AND source IN (?, ?) AND id <> ?", u.Source.Connection, source, u.Target.Path, u.Item)
		}
		return err
	})
	if err == nil && isTried && (isTaken || source != u.Source.Path) {
		isTried = false
		if isLeft, err = s.hasArrived(ctx, r, *it); err == nil && !isLeft {
			s.tidy(r, u.Target)
		}
	}
	if isLeft { // see moved
		it.seen.Left, it.seen.Tried = true, ""
	}
	return u, isTried, err
}

// errArrived means that something is in the trash already, and that this is written down.
var errArrived = errors.New("it has got into the trash")

// hasArrived is for a delete that was given up, and whose thing would have another place by now if it had stayed, or
// perhaps has one: another transfer has deleted it, or a folder around it has got another name. The user has not chosen
// that place. So it only finds out about the first delete, and the error is errArrived if that has worked. Otherwise the
// old place counts again, and isLeft says that nobody knows about the first one.
func (s *Service) hasArrived(ctx context.Context, r *run, it item) (isLeft bool, err error) {
	var all doubts
	err = s.read(r, func(tx *sql.Tx) (err error) {
		all, err = findDoubts(tx)
		return err
	})
	if err != nil {
		return false, err
	}
	isNeeded := all.connected(func(d doubt) bool { return d.id == it.seen.Tried })
	answers, err := s.askAbout(ctx, r, slices.DeleteFunc(all, func(d doubt) bool { return !isNeeded[d.id] }), it.attempts >= len(retryPauses))
	if err != nil {
		return false, err
	}
	isThere, from, moved := false, []string(nil), (*doubt)(nil)
	err = s.write(r, func(tx *sql.Tx) (err error) {
		if from, moved, err = settleAll(tx, answers); err != nil || moved != nil {
			return err
		}
		if isLeft, err = has(tx, "SELECT 1 FROM doubts WHERE id = ?", it.seen.Tried); err != nil || isLeft {
			return err
		}
		if isThere, err = has(tx, "SELECT 1 FROM trash WHERE id = ?", it.seen.Tried); err != nil || !isThere {
			return err
		}
		if slices.ContainsFunc(answers, func(a answer) bool { return a.id == it.seen.Tried && a.isMissing }) {
			isThere, isLeft = false, true
			return nil
		}
		if it.isOriginal() { // it can be anywhere in the trash, so nobody compares it with its copy
			return exec(tx, sqlf("UPDATE items SET state = 'failed', error = ?, not_before = 0, starts = 0, seen = ? WHERE n = ? AND state = 'queued'",
				packReason(s.payload(errNobodyLooked(it, errTwoPlaces))), packSeen(seen{Trashed: true}), it.n))
		}
		return exec(tx, sqlf("UPDATE items SET state = 'done', verified = ?, error = NULL, not_before = 0, starts = 0, seen = NULL WHERE n = ? AND state = 'queued'", byServer, it.n))
	})
	switch {
	case err != nil:
		return false, err
	case moved != nil:
		return false, moved.errBusy()
	}
	for _, id := range from {
		s.changed(id)
	}
	if isThere {
		return false, errArrived
	}
	return isLeft, nil
}

// triedGoal returns the place to which the last try of a restore was to bring something. It changes with the folders above
// it, and can be in the trash by now. Then the thing can have come back and be there again, but nobody brings it there.
func (s *Service) triedGoal(r *run, it item) (path string, err error) {
	path = it.targetPath
	err = s.read(r, func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT target FROM doubts WHERE id = ?", it.seen.Tried).Scan(&path)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return path, err
}

// goesOn reports whether a move that was given up goes on where it has stopped. If something else seems to
// be at the old place, or something was at both, the user has read that and wants to try again. Then it is
// a new move, unless the server has come to its end since.
func (s *Service) goesOn(r *run, it *item, u upload) bool {
	if !it.seen.Left {
		if found, err := s.lookBack(r, &u); err != nil || !u.looksOther(found, *it) {
			return true
		}
	}
	err := s.askTried(r, *it, u)
	if errors.Is(err, ErrNotMoved) {
		it.seen.Tried = "" // nothing of it is in the trash, see moved
		return false
	}
	return !errors.Is(err, ErrPartly) && !errors.Is(err, ErrExists)
}

// moveOf returns the move of an item, without its id. For a delete, the target is not yet the right one.
func moveOf(t transfer, it item) upload {
	return upload{transfer: t.n, item: it.n, step: it.how, Upload: Upload{Source: it.source, Target: it.goal(t)}}
}

// prepareMove looks at a thing and makes sure that there is a folder for its new place.
func (s *Service) prepareMove(ctx context.Context, r *run, t transfer, it *item) (u upload, err error) {
	var row trashRow
	if it.trash != 0 {
		if row, err = s.nextFromTrash(r, t, it); err != nil {
			return u, err
		}
	}
	u = moveOf(t, *it)
	found, err := s.lookAt(ctx, r, it.source)
	if isMissing(err) && t.leavesFolder(*it) {
		// If their disk has gone, the thing and its new folder are both missing, and nothing has failed.
		if gone := s.needTarget(ctx, r, t); gone != nil {
			return u, gone
		}
	}
	if isMissing(err) && it.trash != 0 {
		switch stays, err := s.hasNeverLeft(ctx, r, row); {
		case errors.Is(err, errWaits): // it has got there a moment ago
			return u, s.wait(r, *it, 0, nil)
		case err != nil:
			return u, err
		case stays:
			return upload{Upload: Upload{Item: row.id, Source: row.was(), Target: row.at()}}, errNeverLeft
		}
		return u, errNotInTrash(it.source, row.was())
	}
	hasShownTarget := false // the list of a server has: what the link led to can have gone a moment ago, with the same transfer
	if err == nil && found.Kind == wire.Link {
		var rules Names
		rules, err = s.rules(ctx, r, it.source)
		// But a run says after a rename that the file of its plan has the new name, and nobody can say that of such a link.
		hasShownTarget = !rules.ListsLinks && !(t.isPart() && it.how == byMove)
	}
	if err == nil && !hasShownTarget {
		if err = it.seen.compare(found); err != nil && t.isPart() {
			err = errOther(it.source)
		}
	}
	if err != nil {
		return u, err
	}
	it.kind, it.size, it.mtime = storedKind(found.Kind), found.Size, found.MTime
	u.Seen = entry(it.source.Path, it.size, it.mtime)

	switch {
	case it.how == toTrash:
		folder, err := s.trashFolder(ctx, r, t, above(it.source))
		if u.Target.Path = join(folder, it.targetPath); err == nil && it.seen.Left {
			err = s.otherPlace(ctx, r, it, &u)
		}
		return u, err
	case it.trash != 0:
		// Only now, because the thing in the trash proves that this is the right disk.
		if err = s.folderAgain(ctx, r, t, above(u.Target)); err == nil && row.replaced {
			err = s.besideTheNew(ctx, r, t, it, &u)
		}
		return u, err
	case !t.leavesFolder(*it):
		return u, nil
	}
	if it.kind == tree {
		// The names were compared when the transfer was made, but not by the rules of the server.
		rules, err := s.rules(ctx, r, it.source)
		if err != nil {
			return u, err
		}
		if within(t.target.Path, it.source.Path, rules.IgnoreCase) {
			return u, wire.Errorf(wire.CodeBadRequest, "%s", intoItself(it.source, t.operation))
		}
	}
	return u, s.needTarget(ctx, r, t)
}

func errNotInTrash(place, was wire.Location) error {
	return wire.Errorf(wire.CodePathNotFound,
		"%q is not at its place in the trash, which is %q; perhaps the trash was emptied, another program has renamed a folder above it, or its disk is not mounted",
		shown(was), shown(place))
}

// besideTheNew finds another name for the old version of a file if its name is taken, which is nearly always so: by the
// new version. Otherwise the server would be asked for that name first. If the engine ended meanwhile, the next one
// would find something at both places, and take that for a move that has stopped half-way.
func (s *Service) besideTheNew(ctx context.Context, r *run, t transfer, it *item, u *upload) error {
	isTaken, err := s.has(ctx, r, u.Target)
	switch {
	case unsettled(err), errors.As(err, new(held)):
		return err
	case err != nil || !isTaken:
		return nil // Move looks once more
	}
	_, name := split(u.Target.Path)
	return s.nameInUse(r, t, it, u, []string{name})
}

// errNeverLeft means that something in the list of the trash is still at its old place.
var errNeverLeft = errors.New("it has never left its old place")

// hasNeverLeft reports whether something that is not at its place in the trash is still at its old place.
// That is in the list only if nobody could say how its deletion has ended. The server can still be at it, and then a
// look at the old place proves nothing. So the error is ErrAtWork as long as that is so, and errWaits if the thing has
// arrived since.
func (s *Service) hasNeverLeft(ctx context.Context, r *run, row trashRow) (bool, error) {
	if row.replaced { // the item is about the new version, which has the old place
		return false, nil
	}
	var it item
	at, isElsewhere := row.was(), false
	u := upload{Upload: Upload{Item: row.id, Source: at, Target: row.at()}}
	err := s.read(r, func(tx *sql.Tx) (err error) {
		it, err = scanItem(tx.QueryRow("SELECT "+itemColumns+" FROM items WHERE n = (SELECT item FROM trash WHERE n = ?) AND state IN ('failed', 'waits', 'queued')", row.n))
		if errors.Is(err, sql.ErrNoRows) {
			return nil // it was removed with its transfer, or it has gone
		}
		if err != nil {
			return err
		}
		u.Seen = entry(at.Path, it.size, it.mtime)
		// It can be if nobody knows where its two places are. And whoever has tried to bring it back has seen it in the trash.
		if isElsewhere, err = isInDoubt(tx, u); err == nil && !isElsewhere {
			isElsewhere, err = has(tx, "SELECT 1 FROM doubts WHERE connection = ? AND source = ? AND id <> ?", row.connection, row.place, row.id)
		}
		return err
	})
	// After another try of the delete, the item is about what had the old name then.
	if err != nil || it.n == 0 || isElsewhere || it.seen.Tried != row.id {
		return false, err
	}
	switch a := (answer{err: s.askTried(r, it, u)}); {
	case a.err == nil:
		return false, errWaits
	case !a.isClear():
		return false, a.err
	case !errors.Is(a.err, ErrNotMoved):
		return false, nil
	}
	found, err := s.lookAt(ctx, r, at)
	if saysNothing(err) {
		return false, err
	}
	return err == nil && u.isSame(found, it), nil
}

// neverLeft writes down that there is nothing to put back, because a deletion has not happened.
func (s *Service) neverLeft(r *run, it item, u upload) {
	_, name := split(it.targetPath)
	_ = s.write(r, func(tx *sql.Tx) error {
		changed := u.places()
		if err := warn(tx, it.transfer, mostWarnings, fmt.Sprintf("%q is still at its old place, so there was nothing to put back.", name)); err != nil {
			return err
		}
		err := exec(tx,
			sqlf("UPDATE items SET state = 'done', verified = ?, error = NULL, not_before = 0, starts = 0 WHERE n = ? AND state = 'queued'", byServer, it.n),
			sqlf("DELETE FROM trash WHERE n = ?", it.trash))
		if err == nil {
			err = hasStayed(tx, u, &changed)
		}
		if err != nil {
			return err
		}
		return dropDoubts(tx, changed)
	})
	s.tidy(r, it.source)
}

// isBareLink reports whether something is a symbolic link whose target is not there, on a server that has shown the target
// in its place as long as it was. It can have gone a moment ago, with the same transfer, and the link itself has nothing
// that could have changed. Where a list shows links, as on this computer, a link is something new.
func (n Names) isBareLink(found wire.Entry) bool { return found.Kind == wire.Link && !n.ListsLinks }

// otherPlace finds another name in the trash for something of which an earlier try may have left a part
// there. The list of the trash has that part under the name that it has.
func (s *Service) otherPlace(ctx context.Context, r *run, it *item, u *upload) (err error) {
	_, name := split(it.source.Path)
	used, names := []string{it.targetPath}, &folder{} // also by the tries before the last one, whose things can be somewhere else since
	for one := name; one != it.targetPath && len(used) < 100; one = names.free(name, it.kind) {
		used = append(used, one)
		names.add(taken{name: one})
	}
	u.Target.Path, err = s.newName(ctx, r, *it, *u, name, it.kind, used, true, func(tx *sql.Tx, path, _ string) error {
		_, it.targetPath = split(path)
		it.seen.Left = false
		return exec(tx, sqlf("UPDATE items SET target_path = ?, seen = ? WHERE n = ?", it.targetPath, packSeen(it.seen), it.n))
	})
	return err
}

// compare returns an error if something is not what the client has shown.
func (c seen) compare(found wire.Entry) error {
	mtime, _ := unpackTime(sql.NullString{String: c.MTime, Valid: c.MTime != ""})
	switch {
	case c.Kind != "" && c.Kind != found.Kind:
	case found.Kind != wire.File: // the time of a folder changes with everything that is done in it
		return nil
	case c.Stamp != "" && found.Stamp != "" && c.Stamp != found.Stamp:
	case c.Size != nil && found.Size != nil && *c.Size != *found.Size:
	case mtime != nil && found.MTime != nil && !isSameTime(*mtime, *found.MTime):
	default:
		return nil
	}
	return errChanged(found.Path)
}

func errChanged(path string) error {
	_, name := split(path)
	return wire.Errorf(wire.CodeChanged, "%q is not the same any more as when it was chosen, so nothing was done with it; look at it and choose it again", name)
}

// isSameTime compares two times of one file. Some answers of a server have only full seconds.
func isSameTime(a, b time.Time) bool {
	if a.Nanosecond() != 0 && b.Nanosecond() != 0 {
		return a.Equal(b)
	}
	return a.Sub(b).Abs() < time.Second
}

// leavesFolder reports whether an item goes into another folder of its connection. Then that folder
// needs a look before and after the rename: if its disk is not mounted, the only copy of the thing would
// disappear below it. What stays in its folder proves the disk by itself.
func (t transfer) leavesFolder(it item) bool {
	into := t.target
	if t.isPart() { // its things go into any folder of that side
		into = above(it.goal(t))
	}
	return t.operation == wire.OperationMove && it.how == byMove && above(it.source) != into
}

// beginMove writes down a move before the server is asked for it.
func (s *Service) beginMove(r *run, t transfer, it *item, u *upload) error {
	rules, err := s.rules(s.ctx, r, u.Source)
	if err != nil {
		return err
	}
	var first upload // see waitForName
	err = s.write(r, func(tx *sql.Tx) (err error) {
		if s.nobodyWaits(*it) {
			return errStale // and nobody has taken the item away yet
		}
		name := key(u.Target.Path, rules.IgnoreCase)
		if first, err = s.onItsWayTo(tx, u.Target, rules.IgnoreCase, 0); err != nil || first.n != 0 {
			return cmp.Or(err, s.makeWay(tx, first))
		}
		err = expectOne(tx.Exec(`UPDATE items SET state = 'copying', error = ?, kind = ?, source_path = ?, size = ?, mtime = ? WHERE n = ? AND state = 'queued' AND `+transferIsActive,
			packReason(it.lastError()), it.kind, it.source.Path, packSize(it.size), packTime(it.mtime), it.n))
		if err != nil {
			return err
		}
		if u.Item == "" {
			u.Item = strings.ToLower(rand.Text())
		}
		err = tx.QueryRow(`INSERT INTO uploads (id, transfer, item, step, source_connection, source_path, size, mtime, target_connection, target_path, target_key, way, phase, kind, objects)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING n`,
			u.Item, u.transfer, u.item, u.step, u.Source.Connection, u.Source.Path, packSize(it.size), packTime(it.mtime),
			u.Target.Connection, u.Target.Path, name, u.way, u.phase, u.kind, packSize(u.objects)).Scan(&u.n)
		if err == nil && it.isOver() {
			u.receipt = &Receipt{Verified: byServer}
			if it.size != nil {
				u.receipt.Size = *it.size
			}
			err = exec(tx, sqlf("UPDATE uploads SET receipt = ? WHERE n = ?", packJSON(u.receipt), u.n), sqlf("UPDATE items SET seen = ? WHERE n = ?", packSeen(it.seen), it.n))
		}
		if err == nil && t.isVolume() {
			if u.version, err = changes.Last(tx); err == nil {
				err = exec(tx, sqlf("UPDATE uploads SET version = ? WHERE n = ?", u.version, u.n))
			}
		}
		if err != nil || u.step != toTrash {
			return err
		}
		return writeTrash(tx, t, *it, *u)
	})
	switch {
	case err != nil:
		return err
	case first.n != 0:
		return s.waitForName(r, t, *it, *u, first)
	}
	it.state = copying
	return nil
}

// errWaits means that something else has to happen first, and that the item has a time for its next try.
var errWaits = errors.New("something else has to happen first")

// wait gives an item that time and returns errWaits. first is the item that has to go first, or 0. In an object store that can
// take hours, and thousands of things can wait for it. So the longer somebody is at it, the longer is the pause. It is a long
// one too if nobody is, because then it is paused, has to wait itself, or is asked for again later because a server has not said
// how its rename has ended. During a long one, the user can read why, unless that is nil.
func (s *Service) wait(r *run, it item, first int64, why error) error {
	const longest = time.Minute
	s.mu.Lock()
	pause := takenPause
	if s.tooLarge[first].objects > 0 {
		pause = longest
	}
	for other := range s.runs {
		if other.item == first {
			pause = max(pause, time.Since(other.since))
		}
	}
	s.mu.Unlock()
	err := s.write(r, func(tx *sql.Tx) error {
		// The rows without an item are about the target of a transfer.
		isIdle, err := has(tx, "SELECT 1 FROM uploads WHERE item = nullif(?1, 0) AND (not_before > ?2 OR way <> '' AND (SELECT state FROM items WHERE n = ?1) = 'queued' OR "+goesOnLater+")", first, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		if isIdle {
			pause = longest
		}
		var reason *wire.ErrorPayload
		if why != nil && pause >= longest/2 {
			reason = s.payload(why)
		}
		return exec(tx, sqlf("UPDATE items SET starts = 0, not_before = ?, error = coalesce(?, error) WHERE n = ? AND state = 'queued'", time.Now().Add(min(pause, longest)).UnixMilli(), packReason(reason), it.n))
	})
	if err != nil {
		return err
	}
	return errWaits
}

// lastError returns why the last try of an item has failed, and forgets it if the item only had to wait, for something else or
// for its server: as soon as the work begins, that is over.
func (it *item) lastError() *wire.ErrorPayload {
	if it.reason != nil && (it.reason.Code == wire.CodeInUse || it.attempts == 0 && waits(it.reason.Code)) {
		it.reason = nil
	}
	return it.reason
}

// waitForName is wait for something whose new name something else is about to get.
func (s *Service) waitForName(r *run, t transfer, it item, u, first upload) error {
	_, name := split(u.Target.Path)
	why := fmt.Sprintf("something else is on its way to the name %q", name)
	switch {
	case u.step == toTrash:
		why = "something else is on its way to the same place in the trash"
	case t.name != "":
		why += "; wait until that has ended, or cancel this and choose another name"
	}
	return s.wait(r, it, first.item, wire.Errorf(wire.CodeInUse, "%q waits, because %s", shown(u.known()), why))
}

// known is the place of something that the user knows, if it comes from the trash.
func (u upload) known() wire.Location {
	if isInTrash(u.Source.Path) {
		return u.Target
	}
	return u.Source
}

// finishMove has the server give a thing its new place, and writes down what has become of it. Neither a
// pause nor a cancellation stops that. again and ask are those of Move. If the server was asked already, known is its
// answer.
func (s *Service) finishMove(r *run, t transfer, it item, u upload, again, ask bool, known ...error) {
	var taken []string // the names that somebody else has
	for {
		var err error
		if s.nobodyWaits(it) { // perhaps only since it was written down, on a disk that stands still
			if !again {
				s.notMoved(r, t, it, u, nil)
				return
			}
			ask = true
		}
		if len(known) > 0 {
			err, known = known[0], nil
		} else {
			err = s.askMove(r, it, u, again, ask)
		}
		// What was found on another disk than the right one says nothing.
		if !unsettled(err) && !errors.As(err, new(held)) && !errors.Is(err, ErrNotMoved) {
			switch isAway, gone := s.isAway(r, t, it); {
			case isAway:
				s.bringBack(r, t, it, u, gone)
				return
			case gone != nil:
				s.unclear(r, t, it, u, gone)
				return
			}
		}
		if err == nil && again {
			err = s.proveMove(r, it, u)
		}
		switch {
		case err == nil:
			s.moved(r, t, it, u, "")
			return
		case again && errors.Is(err, ErrExists) && !s.isStillThere(r, it, u):
			// It can be the thing that is at the new place, and something else has its old name.
			err = errBothPlaces
		case errors.Is(err, ErrNotMoved), ask && errors.Is(err, ErrExists):
			s.notMoved(r, t, it, u, whyAgain(t, it, u))
			return
		case errors.Is(err, ErrExists):
			_, name := split(u.Target.Path)
			taken = append(taken, name)
			if err = s.nameInUse(r, t, &it, &u, taken); err != nil {
				s.notMoved(r, t, it, u, err)
				return
			}
			if t.isVolume() { // to find another name took a while, and somebody else can have saved the file meanwhile
				found, err := s.lookAt(s.ctx, r, u.Source)
				if err == nil && u.isOther(found, it) {
					err = errOtherChange(u.Source)
				}
				if err != nil {
					s.notMoved(r, t, it, u, err)
					return
				}
			}
			again = false // nothing has happened so far
			continue
		case errors.Is(err, ErrCannotMove):
			s.notMoved(r, t, it, u, errCannotMove(t, it, u, err))
			return
		case errors.As(err, new(*Refused)):
			isLasting := isRefusedAgain(err)
			if it.isOriginal() {
				err = errStays(u, err)
			}
			if isLasting {
				err = lasting{err}
			}
			s.notMoved(r, t, it, u, err)
			return
		case isMissing(err):
			s.missing(r, t, it, u, err)
			return
		case errors.Is(err, ErrNotShown):
			s.notShown(r, t, it, u)
			return
		case errors.Is(err, ErrPartly):
			err = errBothPlaces
		}
		s.unclear(r, t, it, u, err)
		return
	}
}

// isRefusedAgain reports whether something was refused, and the next try would get the same answer. A server that has said no says that
// again, unless only somebody has a file open.
func isRefusedAgain(err error) bool {
	var refused *Refused
	if !errors.As(err, &refused) {
		return false
	}
	code := wire.CodeOf(err)
	isBadLuck := refused.Unsent && code == wire.CodeRemoteError
	return refused.Lasting || code != wire.CodeInUse && !isOutage(err) && !isBadLuck
}

// askMove calls Move for an upload. again and ask are those of Move. If it only asks, and the server can still be at the move, that says
// nothing about the connection, which has just answered other questions. So the others need not wait for that.
func (s *Service) askMove(r *run, it item, u upload, again, ask bool) error {
	defer s.alive(r)
	var atWork error
	err := s.ask(s.ctx, r, func() error {
		err := s.files.Move(s.ctx, Move{
			Item: u.Item, Connection: u.Source.Connection, From: u.Source.Path, To: u.Target.Path, Kind: it.entryKind(), Again: again, Ask: ask,
		})
		if ask && errors.Is(err, ErrAtWork) {
			atWork, err = err, nil
		}
		return err
	}, u.Source)
	return cmp.Or(err, atWork)
}

// askTried asks how a move has ended that was given up.
func (s *Service) askTried(r *run, it item, u upload) error { return s.askMove(r, it, u, true, true) }

// isStillThere is for the answer that something has the new name, some time after the move. It reports
// whether the thing is certainly at its old place. In the trash, nobody else uses the new name.
func (s *Service) isStillThere(r *run, it item, u upload) bool {
	if u.step == toTrash {
		return false
	}
	found, err := s.lookAt(s.ctx, r, u.Source)
	return err == nil && u.isSame(found, it)
}

// proveMove is for the answer that something is only at its new place, some time after the move. Without
// the disk it is on, its old place is empty too, and the new one can have something on the disk below. Then
// the old folder is missing as well.
func (s *Service) proveMove(r *run, it item, u upload) error {
	if found, err := s.lookAt(s.ctx, r, u.Target); err == nil && u.isSame(found, it) {
		return nil
	}
	folder := above(u.Source)
	_, err := s.folder(s.ctx, r, folder)
	if !isMissing(err) {
		return err
	}
	isUsed := true
	if isOperation(folder.Path) { // which goes together with the last thing that the list has in it
		if err := s.read(r, func(tx *sql.Tx) (err error) {
			isUsed, err = has(tx, "SELECT 1 FROM trash WHERE "+isInside, inside(folder)...)
			return err
		}); err != nil {
			return err
		}
	}
	if isUsed {
		return wire.Errorf(wire.CodeRemoteError, "the folder %q is missing too, so its disk may not be mounted", shown(folder))
	}
	return nil
}

// entryKind is the kind of an item that is moved, for Move.
func (it item) entryKind() wire.EntryKind {
	if kind := shownKind(it.kind); kind != nil {
		return *kind
	}
	return "" // the item is gone with its transfer, and Move is only asked how it has ended
}

func errCannotMove(t transfer, it item, u upload, err error) error {
	help := ""
	if t.leavesFolder(it) {
		help = "; you can copy it there, and then delete the original"
	}
	if wire.CodeOf(err) == wire.CodeCannotMove { // it says more
		return wire.Errorf(wire.CodeCannotMove, "%s%s", message(err), help)
	}
	if u.step == toTrash {
		return wire.Errorf(wire.CodeCannotMove, "this connection cannot rename %q, so it cannot go to the trash", shown(u.Source))
	}
	// The server does not say why, so that is only what is most likely.
	return AfterAChange{wire.Errorf(wire.CodeCannotMove, "the server cannot give %q the place %q; the two can be on different disks%s", shown(u.Source), shown(u.Target), help)}
}

// settleMove finds out what has become of a move that was interrupted or whose answer was lost. If the
// thing is still at its old place and the transfer still wants it, it is moved now.
func (s *Service) settleMove(r *run, t transfer, it item, u upload) {
	if u.step == toTrash && u.receipt != nil { // see settleOriginal; its transfer was taken off the list meanwhile
		s.moved(r, t, it, u, "")
		return
	}
	ask := t.state != active || it.n == 0 || u.step == byMove && isInTrash(u.Target.Path) ||
		t.isPart() // the last look can be days old, so the run looks once more first
	if t.isVolume() {
		defer s.stepped(r)
	}
	if u.step == toTrash {
		s.mu.Lock()
		r.folder = above(u.Target)
		s.mu.Unlock()
	}
	// See askTried. If the item is gone, nobody knows any more that the last try had no answer, and each one would hold up all others.
	r.silent = r.silent || it.reason != nil && waits(it.reason.Code) || it.seen.Tried == u.Item || it.n == 0
	if u.isOver() {
		s.moveOver(r, t, it, u, true)
		return
	}
	found, err := s.lookBack(r, &u)
	if saysNothing(err) { // after any other error, Move finds out more
		s.unclear(r, t, it, u, err)
		return
	}
	// Without the disk, a thing that has arrived looks like one that has gone.
	isStill := err == nil && u.isSame(found, it)
	// If the thing has not gone yet, nobody knows by now whether it is still the one that was seen, or that of somebody else. So this time the server
	// only says how the last call has ended, and a new try begins with a new look.
	ask = ask || err != nil && !isMissing(err)
	if t.leavesFolder(it) {
		isAway, gone := s.isAway(r, t, it)
		if gone == nil && !ask {
			gone = s.needTarget(s.ctx, r, t)
		}
		switch {
		case isAway:
			s.bringBack(r, t, it, u, gone)
			return
		case gone != nil && !isStill:
			s.unclear(r, t, it, u, gone)
			return
		case gone != nil:
			ask = true // it stays where it is until the folder is back
		}
	}
	if err == nil && !isStill {
		// Somebody can have used the old name again after the thing had gone.
		there, thereErr := s.lookAt(s.ctx, r, u.Target)
		switch {
		case saysNothing(thereErr):
			s.unclear(r, t, it, u, thereErr)
			return
		case thereErr == nil && u.isSame(there, it):
			s.moved(r, t, it, u, "")
			return
		case u.looksOther(found, it):
			s.settleChanged(r, t, it, u)
			return
		}
	}
	s.finishMove(r, t, it, u, true, ask)
}

// settleChanged is settleMove if something else seems to have the old place, and what is at the new one is
// not certainly the thing. What is at the old place now is not moved.
func (s *Service) settleChanged(r *run, t transfer, it item, u upload) {
	err := s.askMove(r, it, u, true, true) // which waits until the last call has really ended
	switch {
	case errors.Is(err, ErrNotMoved):
		rules, rulesErr := s.rules(s.ctx, r, u.Source)
		if rulesErr != nil {
			s.unclear(r, t, it, u, rulesErr)
			return
		}
		if u.step == toTrash && !rules.HidesLinks { // nobody takes anything out of there
			err = errChanged(u.Source.Path)
			if t.isPart() {
				err = errOther(u.Source)
			}
			s.notMoved(r, t, it, u, err)
			return
		}
		// It can have been moved, and then taken away by somebody who waits for new files there.
		err = wire.Errorf(wire.CodeRemoteError, "something else has its old name by now, and nothing can be seen at its new place")
	case err == nil || errors.Is(err, ErrPartly) || errors.Is(err, ErrExists):
		err = errBothPlaces
	}
	s.unclear(r, t, it, u, err)
}

// saysNothing is true for errors after which nobody knows anything about a thing, not even a guess.
func saysNothing(err error) bool {
	return unsettled(err) || isOutage(err) || errors.As(err, new(held)) || errors.Is(err, errAfterPause)
}

// canAnswerLater is true for errors of a question after which the same one can still get an answer. A server that refuses it has said enough.
func canAnswerLater(err error) bool {
	return saysNothing(err) || err != nil && wire.CodeOf(err) == wire.CodeRemoteError && !isRefusedForGood(err)
}

// isSame reports whether something is certainly what the first look has seen. A rename changes neither
// the size of a file nor the time of a file or a folder.
func (u upload) isSame(found wire.Entry, it item) bool {
	return !u.isOther(found, it) && u.Seen.MTime != nil && found.MTime != nil && isSameTime(*u.Seen.MTime, *found.MTime)
}

// isOther reports whether something is certainly not what the first look has seen. The time of a folder
// says nothing then, because it changes with everything that is done in the folder.
func (u upload) isOther(found wire.Entry, it item) bool {
	if it.kind != "" && storedKind(found.Kind) != it.kind && !u.names.isBareLink(found) { // it is empty if the item is gone
		return true
	}
	return found.Kind == wire.File && (u.Seen.Size != nil && found.Size != nil && *u.Seen.Size != *found.Size ||
		u.Seen.MTime != nil && found.MTime != nil && !isSameTime(*u.Seen.MTime, *found.MTime))
}

// looksOther reports whether something may be another thing than the first look has seen. For a folder,
// that is only a guess.
func (u upload) looksOther(found wire.Entry, it item) bool {
	return u.isOther(found, it) || u.Seen.MTime != nil && found.MTime != nil && !isSameTime(*u.Seen.MTime, *found.MTime)
}

// isAway reports whether the disk with the target folder of a move is certainly not mounted, and closes
// the gate of the transfer then. Only this computer can say so. Another error means that it cannot say so
// now.
func (s *Service) isAway(r *run, t transfer, it item) (bool, error) {
	if t.mount.String == "" || it.n == 0 || !t.leavesFolder(it) {
		return false, nil
	}
	mount, err := s.folder(s.ctx, r, t.target)
	switch {
	case t.isElsewhere(mount):
		return true, s.waitForTarget(r, t, errElsewhere(t))
	case mount == "" && err != nil:
		return false, aboutTarget(err)
	}
	return false, nil
}

// bringBack is for a move whose disk is away. If the thing has already gone to its target folder, it can
// be on the disk below, where nobody would find it once the right one is back. So it gets its old place
// again, or another name beside that. The transfer waits then, and the move begins anew. If nothing can
// be seen, the row stays until the disk is back.
func (s *Service) bringBack(r *run, t transfer, it item, u upload, gone error) {
	// Before the last call has ended, no look says anything.
	err := s.askMove(r, it, u, true, true)
	if !slices.ContainsFunc([]error{nil, ErrNotMoved, ErrNotShown, ErrExists, ErrPartly}, func(known error) bool { return errors.Is(err, known) }) {
		s.unclear(r, t, it, u, gone)
		return
	}
	found, err := s.lookAt(s.ctx, r, u.Source)
	if err == nil && u.isSame(found, it) {
		s.notMoved(r, t, it, u, gone)
		return
	}
	isTaken := err == nil
	if isTaken || isMissing(err) {
		found, err = s.lookAt(s.ctx, r, u.Target)
	}
	if err != nil || !u.isSame(found, it) {
		s.unclear(r, t, it, u, gone)
		return
	}
	if isTaken {
		beside := u
		beside.Target = u.Source
		_, name := split(u.Source.Path)
		u.Source.Path, err = s.newName(s.ctx, r, it, beside, name, it.kind, []string{name}, true, func(tx *sql.Tx, path, _ string) error {
			_, given := split(path)
			warning := fmt.Sprintf("The disk of the target was not mounted, so %q was brought back from there. Something else has its name by now, and it is called %q.", name, given)
			if err := warn(tx, u.transfer, mostWarnings, warning); err != nil {
				return err
			}
			renamed := u
			renamed.Target.Path = path
			if _, err := moveTrash(tx, renamed, it, false, nil, new(places)); err != nil {
				return err
			}
			return exec(tx,
				sqlf("UPDATE uploads SET source_path = ? WHERE n = ?", path, u.n),
				sqlf("UPDATE items SET source_path = ? WHERE n = ?", path, it.n))
		})
		if err != nil {
			s.unclear(r, t, it, u, gone)
			return
		}
		it.source = u.Source
	}
	back := u
	back.Source, back.Target = u.Target, u.Source
	if err := s.askMove(r, it, back, true, false); err != nil {
		s.log.Error("something was moved to the disk below that of its target, and cannot be brought back yet", "transfer", t.id, "error", err)
		s.unclear(r, t, it, u, gone)
		return
	}
	s.notMoved(r, t, it, u, gone)
}

// missing is for a thing that the server cannot find at its old place, or whose new folder it cannot
// find. Nothing has happened then.
func (s *Service) missing(r *run, t transfer, it item, u upload, err error) {
	if _, lookErr := s.lookAt(s.ctx, r, u.Source); lookErr != nil {
		if it.isOriginal() && isMissing(lookErr) {
			lookErr = s.errOriginalGone(r, t, it)
		}
		if t.isPart() {
			lookErr = s.sincePlan(s.ctx, r, t, it, lookErr)
		}
		s.notMoved(r, t, it, u, lookErr) // it has gone just now, or nobody can say so
		return
	}
	s.forgetFolder(t, it, u)
	var gone error
	if t.leavesFolder(it) {
		gone = s.needTarget(s.ctx, r, t)
	}
	if gone == nil && t.isVolume() && u.step == byMove { // the program has named it, and hears that there is none
		gone = missingFolder(above(u.Target))
	}
	if gone == nil && t.isPart() && u.step == byMove {
		gone = errNoFolder(above(u.Target))
	}
	if gone == nil {
		gone = wire.Errorf(wire.CodeRemoteError, "the folder for %q is gone: %s", shown(u.Target), message(err))
	}
	s.notMoved(r, t, it, u, gone)
}

// notShown is for a thing that is at neither place after the server was asked for the rename. A relative
// link leads nowhere at its new place, and then most servers do not show it. So the thing counts as
// moved, with a warning. But if its old folder has gone too, it is rather the disk that is missing, and
// so it is on this computer, where every link can be seen.
func (s *Service) notShown(r *run, t transfer, it item, u upload) {
	mount, err := s.folder(s.ctx, r, above(u.Source))
	switch {
	case err != nil:
	case mount != "":
		err = wire.Errorf(wire.CodeRemoteError, "it is at neither place, so its disk may not be mounted")
	case isInTrash(u.Source.Path) && isInTrash(u.Target.Path): // it was back, and another transfer has deleted it since
		err = wire.Errorf(wire.CodeRemoteError, "it is at neither place")
	}
	if err != nil {
		s.unclear(r, t, it, u, err)
		return
	}
	s.moved(r, t, it, u, notShownText(u))
}

func notShownText(u upload) string {
	return fmt.Sprintf("%q was moved to %q, but cannot be seen there. Most servers do not show a symbolic link that leads nowhere; otherwise its disk may not be mounted.",
		shown(u.Source), shown(u.Target))
}

// moved writes down that a thing is at its new place. More statements belong to the same change.
func (s *Service) moved(r *run, t transfer, it item, u upload, warning string, more ...statement) {
	if (u.step == toTrash && it.isOriginal() || it.isLookedInto(u)) && u.receipt == nil && u.way == "" { // a relocation has notes of its own
		// The looks can take long, and a program can make the folder again meanwhile. Without this note, nobody would know
		// then that the server has said yes. The tries so far were for the rename, and not for a look.
		err := s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE uploads SET receipt = '{}', tries = 0 WHERE n = ?", u.n))
		})
		if err != nil {
			return
		}
		u.receipt, u.tries = &Receipt{}, 0
	}
	var rules Names
	var err error
	verified := onServer
	if u.way == "" { // in an object store, a name is exactly what it is
		verified = byServer
		rules, err = s.rules(s.ctx, r, u.Source)
	}
	if err != nil {
		s.unclear(r, t, it, u, err)
		return
	}
	if it.seen.Tried == u.Item {
		u.last = it.seen.Last
	}
	others, err := s.namesakes(r, u, it, rules.IgnoreCase)
	if err != nil && u.way != "" {
		return // the row is still there, see settleRelocation
	}
	if err != nil {
		s.unclear(r, t, it, u, err)
		return
	}
	var last proof
	if u.step == toTrash {
		var hasEnded bool
		if last, hasEnded = s.lastLook(r, t, it, u); !hasEnded {
			return // the row is still there, and settle looks again
		}
		if last.isAbout && !last.isOfRun { // it has looked since
			warning = last.warning
		}
	}
	var from []string // the transfers from whose trash something has gone
	var news, seenElsewhere changes.News
	isBusy := false
	taken, brought, everywhere := s.seenAt(it.kind, u.Source), s.seenAt(it.kind, u.Target), s.seenAt(it.kind, u.Source, u.Target)
	err = s.writeOutcome(r, u, func(tx *sql.Tx) (err error) {
		changed, tried := u.places(), ""
		if u.step == toTrash {
			tried = it.seen.Tried // if that has left a part in the trash, it has an entry of its own
		}
		if u.last != 0 {
			if err := tx.QueryRow("SELECT coalesce((SELECT rowid FROM doubts WHERE id = ?), 0)", u.Item).Scan(&u.doubt); err != nil {
				return err
			}
		}
		err = exec(tx, append(more,
			sqlf("UPDATE items SET state = 'done', verified = ?, error = NULL, not_before = 0, starts = 0, seen = ? WHERE n = ?", verified, packSeen(seen{Hidden: it.seen.Hidden}), u.item),
			sqlf("DELETE FROM uploads WHERE n = ?", u.n))...)
		isLeft := warning != "" && isInTrash(u.Source.Path) // it may still be there
		switch {
		case err == nil && isLeft:
			err = leaveDoubt(tx, u, it.kind, rules.IgnoreCase)
		case err == nil:
			err = endDoubts(tx, &changed, "id IN (?, ?)", u.Item, tried)
		}
		if err == nil && u.step == toTrash {
			err = arrived(tx, u)
		}
		if err == nil && u.step == toTrash && u.way == wire.WayVersions {
			if err = u.countHidden(tx); err == nil {
				err = exec(tx, sqlf("UPDATE items SET size = (SELECT size FROM trash WHERE id = ?) WHERE n = ?", u.Item, u.item))
			}
		}
		if err == nil && last.isAbout {
			err = s.writeProof(tx, u, last, goesAlong(u, rules.IgnoreCase, others))
		}
		if err == nil && !isLeft && !(u.way == wire.WayVersions && u.step == toTrash) { // which stays where it is, behind its markers
			from, err = moveTrash(tx, u, it, rules.IgnoreCase, others, &changed)
		}
		if err == nil && (len(from) > 0 || it.seen.Last != 0) { // which it has as soon as it was given up once
			err = dropDoubts(tx, changed)
		}
		// By a retry, it can have got its own name after all.
		if _, given := split(u.Target.Path); err == nil && it.seen.Taken != "" && it.seen.Taken != given {
			err = warn(tx, u.transfer, mostNewNames, fmt.Sprintf("%q exists already there, so it is called %q now.", it.seen.Taken, given))
		}
		if err == nil && warning != "" {
			err = warn(tx, u.transfer, mostWarnings, warning)
		}
		switch {
		case err != nil:
		case t.isVolume():
			if news, isBusy, err = s.followed(tx, u, it, rules); isBusy {
				err = errStale
			} else if err == nil {
				seenElsewhere, err = elsewhere(tx, everywhere, u.Source, u.Target)
			}
		default:
			news, err = byPeople(tx, isInTrash(u.Source.Path), everywhere)
		}
		for i := 0; i < len(taken) && err == nil; i++ { // or a file that waits beside it would take its folder for that of another disk
			err = changes.TookAway(tx, taken[i])
		}
		for i := 0; i < len(brought) && err == nil; i++ {
			err = changes.CameBack(tx, brought[i])
		}
		return err
	})
	if isBusy {
		s.unclear(r, t, it, u, wire.Errorf(wire.CodeInUse, "a file in %q is just being sent", shown(u.Source)))
	}
	if err != nil {
		return // the row is still there, and settle finds the thing at its new place
	}
	if t.isVolume() {
		s.forgetFolders(t.n, u.Source)
	}
	s.report(news, seenElsewhere)
	if u.isOver() {
		s.afterNews(func() { s.volumes.between.forgets(u.n) })
	}
	for _, id := range from {
		s.changed(id)
	}
	if u.step == byMove && u.way == "" && isInTrash(u.Source.Path) {
		s.tidy(r, u.Source)
	}
}

// notMoved writes down that a thing has certainly stayed at its old place, and why. Without a reason,
// nobody wants the move any more, or not now. More statements belong to the same change.
func (s *Service) notMoved(r *run, t transfer, it item, u upload, err error, more ...statement) {
	if err == nil {
		err = errInterrupted
	}
	it.seen.Tried, it.seen.Rest = "", nil
	changes := append(u.forget(),
		sqlf("UPDATE items SET seen = ? WHERE n = ?", packSeen(it.seen), it.n),
		s.outcome(it, queued, err),
	)
	changes = append(append(changes, it.tellTrash()...), more...)
	written := s.writeOutcome(r, u, func(tx *sql.Tx) error {
		changed := u.places()
		err := exec(tx, changes...)
		if err == nil {
			err = hasStayed(tx, u, &changed)
		}
		if err != nil || it.seen.Last == 0 {
			return err
		}
		return dropDoubts(tx, changed)
	})
	if written == nil && u.isOver() {
		s.tellsStayed(u)
	}
	if u.step == toTrash && u.way == "" {
		s.tidy(r, u.Target)
	}
}

// forget are the changes after which nobody knows about a move any more that has not happened.
func (u upload) forget() []statement {
	return []statement{
		sqlf("DELETE FROM uploads WHERE n = ?", u.n),
		sqlf("DELETE FROM trash WHERE id = ? AND upload = ?", u.Item, u.n),
	}
}

// errBothPlaces is for ErrPartly. A server that moves a folder file by file, or that copies a file to
// another disk and then deletes it, can take a while.
var errBothPlaces = wire.Errorf(wire.CodeRemoteError, "there is something at both places; the server may have moved only a part so far")

// unclear is for a move of which nobody knows how it has ended. The next try looks at both places. After
// the last one, the item has failed. If a thing may be in the trash, its row there stays, so that
// somebody can look for it.
func (s *Service) unclear(r *run, t transfer, it item, u upload, err error) {
	if s.postpone(r, u, err) {
		return
	}
	if t.isVolume() && s.canHaveMoved(r, it, u) {
		s.holdOn(r, u, fmt.Sprintf("nobody can say yet whether %q is at %q", shown(u.Source), shown(u.Target)), err)
		return
	}
	s.giveUp(r, t, it, u, err)
}

// canHaveMoved reports whether a rename or a deletion of a program has happened after all, as far as looks at both places say it, or whether the server
// does not even answer these. What programs have saved there has to hear of it, or it would wait for ever in a folder that has another name, or for a
// file that has gone. If something else has one of the names by now, no further try finds out more.
func (s *Service) canHaveMoved(r *run, it item, u upload) bool {
	_, isLeft, err := s.lookFor(s.ctx, r, u.Source)
	if err != nil || isLeft {
		return canAnswerLater(err)
	}
	found, isThere, err := s.lookFor(s.ctx, r, u.Target)
	if err != nil {
		return canAnswerLater(err)
	}
	return isThere && !u.isOther(found, it)
}

// giveUp is unclear after the last try. More statements belong to the same change.
func (s *Service) giveUp(r *run, t transfer, it item, u upload, err error, more ...statement) {
	// As long as the disk of the target is away, the thing can be below it, and nobody but the queue
	// would bring it back.
	if isAway, gone := s.isAway(r, t, it); isAway && s.postpone(r, u, gone) {
		return
	}
	rules, rulesErr := s.rules(s.ctx, r, u.Source)
	s.log.Warn("the end of a move is not known", "transfer", t.id, "from", u.Source.Path, "to", u.Target.Path, "error", err)
	written := s.writeOutcome(r, u, func(tx *sql.Tx) error {
		if isUnseen, err := nobodyLooks(tx, u.transfer); err != nil {
			return err
		} else if isUnseen {
			if err := warn(tx, u.transfer, mostWarnings, fmt.Sprintf("Nobody knows whether %q was moved. Look for it %s.", shown(u.Source), u.whereToLook())); err != nil {
				return err
			}
		}
		return s.leaveMove(tx, it, u, err, rulesErr != nil || rules.IgnoreCase, more...)
	})
	if written == nil && u.isOver() {
		s.tellsStayed(u)
	}
}

// leaveMove writes down that nobody knows how a move has ended.
func (s *Service) leaveMove(tx *sql.Tx, it item, u upload, err error, ignoreCase bool, more ...statement) error {
	code := wire.CodeOf(err)
	if !isOutage(err) {
		code = wire.CodeRemoteError // clients take the others for a proof that nothing has happened
	}
	reason := s.payload(wire.Errorf(code, "nobody knows whether %q was moved; look for it %s: %s", shown(u.Source), u.whereToLook(), message(err)))
	it.seen.Tried, it.seen.Left = u.Item, errors.Is(err, errBothPlaces)
	if err := tx.QueryRow("SELECT coalesce(max(n), -1) FROM trash").Scan(&it.seen.Last); err != nil {
		return err
	}
	if u.step == toTrash {
		if err := arrived(tx, u); err != nil {
			return err
		}
	}
	if err := leaveDoubt(tx, u, it.kind, ignoreCase); err != nil {
		return err
	}
	return exec(tx, append(append([]statement{
		sqlf("DELETE FROM uploads WHERE n = ?", u.n),
		sqlf("UPDATE items SET state = 'failed', error = ?, attempts = ?, not_before = 0, starts = 0, seen = ? WHERE n = ?",
			packReason(reason), u.tries+1, packSeen(it.seen), u.item),
	}, it.tellTrash()...), more...)...)
}

// whereToLook names the places at which a thing can be if nobody knows how its move has ended.
func (u upload) whereToLook() string {
	_, from := split(u.Source.Path)
	_, to := split(u.Target.Path)
	if above(u.Source) != above(u.Target) || key(from, true) != key(to, true) {
		return fmt.Sprintf("at its old place and at %q", shown(u.Target))
	}
	// Only the spelling changes. On some servers, that takes a name in between.
	between := "fb-" + u.Item + ".partial"
	if strings.HasPrefix(to, ".") {
		between = "." + between
	}
	return fmt.Sprintf("at its old place, at %q, and under the name %q in the same folder", shown(u.Target), between)
}

// places are both places of a move, for dropDoubts.
func (u upload) places() (all places) {
	all.add(u.Source)
	all.add(u.Target)
	return all
}

// nameInUse finds another name for a thing whose name is taken, or returns an error if it must not have
// another one.
func (s *Service) nameInUse(r *run, t transfer, it *item, u *upload, taken []string) error {
	if t.leavesFolder(*it) {
		// It can be a name on the disk below that of the target.
		if gone := s.needTarget(s.ctx, r, t); gone != nil {
			return gone
		}
	}
	var wanted string
	switch {
	case it.how == toTrash:
		_, wanted = split(it.source.Path)
	case it.trash != 0:
		_, wanted = split(it.targetPath)
		if err := s.read(r, func(tx *sql.Tx) error {
			row, err := trashByNumber(tx, it.trash)
			_, wanted = split(row.path)
			return err
		}); err != nil {
			return err
		}
	case t.isPart():
		return errTaken(u.Target)
	default:
		wanted = t.nameOf(it.source)
		if t.onConflict != wire.KeepBoth {
			err := wire.Errorf(wire.CodeExists, "%q exists already", shown(u.Target))
			if rules, rulesErr := s.rules(s.ctx, r, u.Target); rulesErr == nil && rules.ShortNames {
				_, lookErr := s.lookAt(s.ctx, r, u.Target)
				if short, ok := errors.AsType[names.ShortName](lookErr); ok { // no list shows it, so the user would look for it in vain
					err = wire.Errorf(wire.CodeExists, "%w", short)
				}
			}
			if t.onConflict == wire.Skip {
				return leftOut{err}
			}
			return err
		}
	}
	if len(taken) > mostNames {
		return errNoName(*u)
	}
	kind := it.kind
	if u.way != "" && shownKind(kind) == nil {
		// Only a file keeps its ending. The item does not get this kind: if a folder has the name too, nobody has said which one
		// is meant.
		isFolder, err := s.hasFolder(s.ctx, r, it.source)
		if err != nil {
			return err
		}
		if !isFolder {
			kind = file
		}
	}
	path, err := s.newName(s.ctx, r, *it, *u, wanted, kind, taken, len(taken) > 1, func(tx *sql.Tx, path, targetKey string) error {
		_, given := split(path)
		target := path
		if it.how == toTrash {
			target = given // see item.targetPath
			if err := exec(tx, sqlf("UPDATE trash SET place = ?, place_key = ? WHERE id = ?", path, key(path, true), u.Item)); err != nil {
				return err
			}
		} else {
			it.seen.Taken = wanted
		}
		// If the transfer was paused or cancelled meanwhile, the thing stays where it is.
		if err := expectOne(tx.Exec("UPDATE items SET target_path = ?, seen = ? WHERE n = ? AND "+transferIsActive, target, packSeen(it.seen), it.n)); err != nil {
			return err
		}
		// In an object store, somebody has to find out whether that is free too.
		return exec(tx, sqlf("UPDATE uploads SET target_path = ?, target_key = ?, objects = NULL WHERE n = ?", path, targetKey, u.n))
	})
	if err != nil {
		return err
	}
	u.Target.Path = path
	if it.targetPath = path; it.how == toTrash {
		_, it.targetPath = split(path)
	}
	return nil
}

// leftOut marks an error after which the item is skipped and has not failed.
type leftOut struct{ error }

func (l leftOut) Unwrap() error { return l.error }

// nameOf is the name that something gets in the target folder of a move, if it is free.
func (t transfer) nameOf(source wire.Location) string {
	if t.name != "" && !t.isVolume() {
		return t.name
	}
	_, name := split(source.Path)
	return name
}
