package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// VolumeSteps is what the queue does for programs that write in volumes. It implements volume.Steps, where everything about it is said. See
// docs/design/volumes.md, section 11.
//
// All of it belongs to one transfer for each hour and volume, with the operation volume. Its items are the steps: how = 'copy' sends what
// a program has saved, see send.go, and how = 'trash' or 'move' is a deletion or a rename for which a program waits, see away.go.
type VolumeSteps struct{ service *Service }

// Steps returns what the queue does for the volumes.
func (s *Service) Steps() *VolumeSteps { return &VolumeSteps{s} }

// forVolumes is what the queue remembers for them. The lock of the service guards it.
type forVolumes struct {
	// ended rings after each step for a program, and awaited has the items for whose end one waits, until its context is over.
	ended   bell
	awaited map[int64]context.Context
	// held is until when nobody begins to send a change, however long it has waited: a program has stopped that, and does something with it.
	held    map[int64]time.Time
	holders map[int64]int // how many programs wait at a change that is held
	// rests is until when a program has time for its next step with a change that it has held. If it does something each second, the change is
	// sent after changes.Longest all the same.
	rests   map[int64]time.Time
	told    func(changes.News)
	news    []changes.News
	after   map[int]func() // what comes when so many of the news were told, see afterNews
	hasNews chan struct{}  // has room for one
	between halfway        // see over.go
}

func newForVolumes() forVolumes {
	return forVolumes{ended: newBell(), awaited: map[int64]context.Context{}, held: map[int64]time.Time{}, holders: map[int64]int{}, rests: map[int64]time.Time{},
		hasNews: make(chan struct{}, 1)}
}

// isHeld reports whether a change has to wait for a program. The caller holds the lock of the service.
func (v *forVolumes) isHeld(c changes.Change, now time.Time) bool {
	return !v.held[c.N].IsZero() || !v.rests[c.N].IsZero() && !c.IsLate(now)
}

// unsent is what programs have saved and nobody sends yet: the changes that can be sent, and when there are more.
type unsent struct {
	due  []changes.Change
	next time.Time
}

// IgnoresCase implements volume.Steps.
func (v *VolumeSteps) IgnoresCase(ctx context.Context, at wire.Location) (bool, error) {
	names, err := v.service.namesAt(ctx, at)
	return err != nil || names.IgnoreCase || names.CaseUnknown, err
}

// Slash implements volume.Steps.
func (v *VolumeSteps) Slash(ctx context.Context, at wire.Location) (string, error) {
	names, err := v.service.namesAt(ctx, at)
	return names.Slash, err
}

// IsLink implements volume.Steps.
func (v *VolumeSteps) IsLink(ctx context.Context, at wire.Location, child string) (bool, error) {
	var is atomic.Bool // the call can go on when nobody waits for it any more
	err := v.service.Ask(ctx, at, func(ctx context.Context) error {
		isLink, err := v.service.files.IsLink(ctx, at, child)
		is.Store(isLink)
		return err
	})
	return err == nil && is.Load(), err
}

// Seen returns what the server has at a place, or path_not_found, for whoever has to know it for certain. An FTP server never says that something is
// missing, so a list without it has to do, as in lookFor.
func (v *VolumeSteps) Seen(ctx context.Context, at wire.Location) (wire.Entry, error) {
	s, answer := v.service, make(chan wire.Entry, 1) // the call can go on when nobody waits for it any more
	err := s.Ask(ctx, at, func(ctx context.Context) error {
		found, err := s.files.Look(ctx, at)
		if err != nil && !isMissing(err) && !saysNothing(err) {
			if isThere, listErr := s.isListed(ctx, at); listErr != nil {
				err = listErr
			} else if !isThere {
				err = wire.Errorf(wire.CodePathNotFound, "%q is not there", shown(at))
			}
		}
		if err == nil {
			answer <- found
		}
		return err
	})
	if err != nil {
		return wire.Entry{}, err
	}
	return <-answer, nil
}

// namesAt is rules for a program.
func (s *Service) namesAt(ctx context.Context, at wire.Location) (Names, error) {
	names, known := s.knownNames(at)
	if known {
		return names, nil
	}
	answer := make(chan Names, 1) // the call can go on when nobody waits for it any more
	err := s.Ask(ctx, at, func(ctx context.Context) error {
		names, err := s.learnNames(ctx, at)
		if err == nil {
			answer <- names
		}
		return err
	})
	if err != nil {
		return Names{}, err
	}
	return <-answer, nil
}

// Busy implements volume.Steps.
func (v *VolumeSteps) Busy(tx *sql.Tx, at wire.Location, isWrite bool) error {
	if isWrite {
		return v.service.mayWrite(tx, at)
	}
	q := request{transfer: transfer{operation: wire.OperationVolume}, of: v.service.covering()}
	q.add(at, "", true)
	return q.refuseOthers(tx)
}

// mayWrite returns in_use if a transfer or a step puts something at a place, around it or into it, or takes it away. To read the file is
// no reason: otherwise nobody could save anything as long as a large folder is copied from the server.
func (s *Service) mayWrite(tx *sql.Tx, at wire.Location) error {
	inside, err := s.inTheWay(tx, at)
	return cmp.Or(err, inside)
}

// inTheWay is mayWrite with two answers: inside is for what is below the place, and err for everything else.
func (s *Service) inTheWay(tx *sql.Tx, at wire.Location) (inside, err error) {
	err = eachBelow(tx, at, func(c changes.Change) {
		if c.State == wire.ChangeQueued {
			inside = work{isAsked: true}.errInTheWay(at, false)
		}
	})
	if err != nil {
		return nil, err
	}
	q := s.toSave(transfer{operation: wire.OperationVolume}, at)
	q.add(at, "", false)
	err = q.others(tx, func(w work) error {
		if q.isSending(w, at) {
			return nil
		}
		for _, place := range slices.Concat(w.goals, w.goes()) {
			if q.isWithin(place) {
				return w.errInTheWay(at, false)
			} else if _, isBusy := q.meet(&q.touches, place); isBusy {
				inside = w.errInTheWay(at, false)
			}
		}
		return nil
	})
	return inside, err
}

// eachBelow calls each for the changes below a place, and not for the one at the place itself.
func eachBelow(tx *sql.Tx, at wire.Location, each func(c changes.Change)) error {
	for _, ignoreCase := range []bool{false, true} { // the rows were written with the one or the other
		below, err := changes.Below(tx, at, ignoreCase)
		if err != nil {
			return err
		}
		for _, c := range below {
			if placeOf(c.At) != placeOf(at) {
				each(c)
			}
		}
	}
	return nil
}

// isSending reports whether some work is the sending of what a program has saved at exactly this place, also through another connection:
// of two such files, the second one gets a name of its own, as beside every other program.
func (q *request) isSending(w work, at wire.Location) bool {
	return w.how == byCopy && w.source.Connection == wire.SpoolID && slices.ContainsFunc(q.of.of(w.goals[0], wire.File), func(one wire.Location) bool {
		return slices.ContainsFunc(q.of.of(at, wire.File), func(other wire.Location) bool { return placeOf(one) == placeOf(other) })
	})
}

// Wake implements volume.Steps.
func (v *VolumeSteps) Wake() {
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	v.service.nudge()
}

// MakeFolder implements volume.Steps.
func (v *VolumeSteps) MakeFolder(ctx context.Context, at wire.Location) error {
	s := v.service
	err := s.db.Read(ctx, func(tx *sql.Tx) error { return s.mayWrite(tx, at) })
	if err != nil {
		return err
	}
	return s.Ask(ctx, at, func(ctx context.Context) error {
		// A folder above it that is missing can be on a disk that is not mounted, and Files would make it too.
		if folder := above(at); folder.Path != "" {
			switch _, err := s.files.Folder(ctx, folder); {
			case wire.CodeOf(err) == wire.CodeRemoteError: // an FTP server never says for certain that something is missing
				if isThere, listErr := s.isListed(ctx, folder); listErr != nil || !isThere {
					return cmp.Or(listErr, missingFolder(folder))
				}
			case err != nil:
				return err
			}
		}
		return s.files.MakeFolder(ctx, at)
	})
}

// SetMode implements volume.Steps.
func (v *VolumeSteps) SetMode(ctx context.Context, at wire.Location, kind wire.EntryKind, mode changes.Mode) (now fs.FileMode, err error) {
	s := v.service
	// possible returns what it can get now. On a disk, a folder has everything that was written before. Here some of it can still be on its
	// way, and the owner must be able to write there until it has arrived.
	possible := func(ctx context.Context) (is changes.Mode, err error) {
		is = mode
		err = s.db.Read(ctx, func(tx *sql.Tx) error {
			inside, err := s.inTheWay(tx, at)
			if err != nil || kind != wire.Folder {
				return cmp.Or(err, inside)
			}
			waits := inside != nil
			err = eachBelow(tx, at, func(c changes.Change) { waits = waits || c.State.IsUnsent() })
			if err == nil && !waits {
				waits, err = s.waitsBelow(tx, at)
			}
			if waits {
				is.Bits |= 0o300
			}
			return err
		})
		return is, err
	}
	if _, err := possible(ctx); err != nil {
		return 0, err
	}
	var bits atomic.Uint32 // the call can go on without this one
	err = s.Ask(ctx, at, func(ctx context.Context) error {
		// The server can have been away for a while, and by now a transfer puts another file there.
		is, err := possible(ctx)
		if err != nil {
			return err
		}
		now, err := s.files.SetMode(ctx, at, is)
		bits.Store(uint32(now))
		return err
	})
	return fs.FileMode(bits.Load()), err
}

// waitsBelow reports whether something that a program has saved still has to go below a place, also through another connection.
func (s *Service) waitsBelow(tx *sql.Tx, at wire.Location) (bool, error) {
	unsent, err := changes.Unsent(tx, "")
	q := request{of: s.covering()}
	q.add(at, "", false)
	return slices.ContainsFunc(unsent, func(c changes.Change) bool {
		_, isMet := q.meet(&q.touches, c.At)
		return isMet && !q.isWithin(c.At)
	}), err
}

func missingFolder(at wire.Location) error {
	return wire.Errorf(wire.CodePathNotFound, "the folder %q is not there", shown(at))
}

// Tell implements volume.Steps.
func (v *VolumeSteps) Tell(told func(changes.News)) {
	s := v.service
	s.mu.Lock()
	s.volumes.told = told
	s.nudge()
	s.mu.Unlock()
	s.inBackground(func() {
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-s.volumes.hasNews:
			}
			s.mu.Lock()
			all, after := s.volumes.news, s.volumes.after
			s.volumes.news, s.volumes.after = nil, nil
			s.mu.Unlock()
			for i := range len(all) + 1 {
				if does := after[i]; does != nil {
					does()
				}
				if i < len(all) && s.ctx.Err() == nil {
					told(all[i])
				}
			}
		}
	})
}

// report tells the volumes what a step has changed. The first steps after a start can be faster than the volumes. Whoever comes later reads the
// tables, but no table has the files that nobody needs any more.
func (s *Service) report(all ...changes.News) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, news := range all {
		if s.volumes.told == nil {
			if news = (changes.News{Files: news.Files}); len(news.Files) == 0 {
				continue
			}
		}
		s.volumes.news = append(s.volumes.news, news)
		poke(s.volumes.hasNews)
	}
}

// afterNews does something when all has been told that was reported until now.
func (s *Service) afterNews(do func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.volumes.told == nil {
		do()
		return
	}
	n := len(s.volumes.news)
	if s.volumes.after == nil {
		s.volumes.after = map[int]func(){}
	}
	last := s.volumes.after[n]
	s.volumes.after[n] = func() {
		if last != nil {
			last()
		}
		do()
	}
	poke(s.volumes.hasNews)
}

// seenAt returns some places at which a step brings something or takes it away, with all others at which somebody can see the same. It can take a moment
// to work out the first key of an encrypted folder, so it comes before the transaction.
func (s *Service) seenAt(kind string, places ...wire.Location) (all []wire.Location) {
	for _, place := range places {
		if isInTrash(place.Path) { // which programs do not see
			continue
		}
		for _, at := range s.places.SeenAt(place, kindOf(kind)) {
			if !slices.Contains(all, at) {
				all = append(all, at)
			}
		}
	}
	return all
}

// byPeople is for the end of a step that people wanted, with the places of seenAt. It belongs into the transaction that writes that down, and the
// volumes hear of it after that.
func byPeople(tx *sql.Tx, isBack bool, seen []wire.Location) (news changes.News, err error) {
	news.IsBack, news.Touched, news.When = isBack, seen, time.Now()
	for _, at := range seen {
		touched, err := changes.Touched(tx, at, isBack)
		if err != nil {
			return news, err
		}
		news.Changes = append(news.Changes, touched...)
	}
	return news, nil
}

// elsewhere is byPeople for a step of a program, for which the volumes know what happens at its own places: whoever looks at the same through another
// connection has to hear of it as of any other step. These are news of their own, because what is in doubt there is not so for the program itself.
func elsewhere(tx *sql.Tx, seen []wire.Location, own ...wire.Location) (changes.News, error) {
	return byPeople(tx, false, slices.DeleteFunc(slices.Clone(seen), func(at wire.Location) bool { return slices.Contains(own, at) }))
}

// longestUnseen is after how long the queue looks at the changes also if nobody has called Wake.
const longestUnseen = time.Minute

// takes starts a step that writes an item for each change that can be sent.
func (p *pass) takes(all unsent) {
	if p.volumes.told != nil {
		p.wait = min(p.wait, longestUnseen)
	}
	if !all.next.IsZero() { // it is over already if there are too many at once
		p.wait = min(p.wait, max(all.next.Sub(p.now), 100*time.Millisecond))
	}
	for _, some := range []map[int64]time.Time{p.volumes.held, p.volumes.rests} {
		for change, until := range some {
			if left := until.Sub(p.now); left <= 0 {
				delete(some, change)
			} else {
				p.wait = min(p.wait, left)
			}
		}
	}
	if !slices.ContainsFunc(all.due, func(c changes.Change) bool { return !p.volumes.isHeld(c, p.now) }) {
		return
	}
	for r := range p.runs {
		if r.kind == taking {
			return
		}
	}
	if r := (&run{kind: taking}); p.ready(step{run: r}) {
		p.start(r, func(context.Context) { p.takeChanges(r) })
	}
}

// takeChanges writes an item for each change that can be sent now.
func (s *Service) takeChanges(r *run) {
	var news changes.News
	ids := map[string]bool{}
	err := s.write(r, func(tx *sql.Tx) error {
		now := time.Now()
		some, _, err := changes.Due(tx, now)
		if err != nil {
			return err
		}
		s.mu.Lock() // only now: on a slow disk, this has waited, and a program can have come meanwhile. Nobody writes to the database with this lock
		some = slices.DeleteFunc(some, func(c changes.Change) bool { return s.volumes.isHeld(c, now) })
		s.mu.Unlock()
		transfers := map[[2]string]transfer{} // to look for one can read all of an erase, and the database belongs to nobody else meanwhile
		for _, c := range some {
			isTaken, err := changes.Take(tx, c.N, c.Whole, now)
			if err != nil {
				return err
			}
			if !isTaken {
				continue
			}
			by := [2]string{c.Volume, c.At.Connection}
			t, isKnown := transfers[by]
			if !isKnown {
				if t, err = volumeTransfer(tx, c.Volume, c.At.Connection, now); err != nil {
					return err
				}
				transfers[by] = t
			}
			v, err := changes.VersionOf(tx, c.Whole)
			if err != nil {
				return err
			}
			it := item{transfer: t.n, how: byCopy, state: queued, kind: file, source: inSpool(c.Whole), targetPath: c.At.Path, size: &v.Size, mtime: &v.MTime, change: c.N, server: s.serverOf(c.At)}
			if err := exec(tx, sqlf("DELETE FROM items WHERE change = ? AND how = 'copy' AND state = 'queued'", c.N), sqlf(insertItem, it.values()...),
				sqlf("UPDATE items SET renames = ? WHERE change = ? AND state = 'queued'", c.IsUntold, c.N)); err != nil { // see sent
				return err
			}
			news.Changes, ids[t.id] = append(news.Changes, c.N), true
		}
		return nil
	})
	if err != nil || len(ids) == 0 {
		return
	}
	for id := range ids {
		s.changed(id)
	}
	s.report(news)
}

// inSpool is where the content of a version is.
func inSpool(version int64) wire.Location {
	return wire.Location{Connection: wire.SpoolID, Path: strconv.FormatInt(version, 10)}
}

// volumeTransfer returns the transfer for what programs do in a volume within this hour, and makes it if there is none. It is active
// afterwards.
func volumeTransfer(tx *sql.Tx, volume, connection string, now time.Time) (transfer, error) {
	hour := now.Truncate(time.Hour)
	t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+` FROM transfers WHERE volume = ? AND volume <> '' AND target_connection = ? AND state IN ('active', 'finished')
		AND created_at >= ? AND created_at < ? ORDER BY n DESC LIMIT 1`, volume, connection, hour.UnixMilli(), hour.Add(time.Hour).UnixMilli()))
	isErased := false // then nothing else can go into its folders in the trash
	if err == nil {
		if isErased, err = isErasing(tx, t); err != nil {
			return transfer{}, err
		}
	}
	if err == nil && !isErased {
		t.state, t.finishedAt = active, nil
		return t, exec(tx, sqlf("UPDATE transfers SET state = 'active', finished_at = NULL WHERE n = ? AND state = 'finished'", t.n))
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return transfer{}, err
	}
	var name, path string // empty if the volume is gone by now
	if err := tx.QueryRow("SELECT name, path FROM volumes WHERE id = ?", volume).Scan(&name, &path); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return transfer{}, err
	}
	// Two versions of a file never have one name in a volume. What a rename replaces has a rule of its own, see over.go.
	t, err = scanTransfer(tx.QueryRow(`INSERT INTO transfers (id, operation, connections, target_connection, target_path, name, on_conflict, state, created_at, volume)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'active', ?, ?) RETURNING `+transferColumns,
		"t_"+strings.ToLower(rand.Text()[:12]), wire.OperationVolume, packJSON([]string{wire.SpoolID, connection}), connection, path, name, wire.Fail, now.UnixMilli(), volume))
	if err != nil {
		return transfer{}, err
	}
	return t, exec(tx, sqlf("INSERT INTO sources (transfer, list) VALUES (?, '[]')", t.n))
}

// isErasing reports whether an erase works in the folders in which a transfer has put what was deleted. Their names end with that of the
// operation, see operationIn.
func isErasing(tx *sql.Tx, t transfer) (bool, error) {
	return has(tx, `SELECT 1 FROM transfers CROSS JOIN items INDEXED BY items_by_transfer ON items.transfer = transfers.n
		WHERE transfers.operation = 'erase' AND transfers.state IN ('active', 'paused') AND substr(items.target_path, -length(?1)) = ?1 AND items.state NOT IN ('done', 'skipped', 'failed')
		UNION ALL SELECT 1 FROM uploads WHERE step = 'erase' AND substr(target_path, -length(?1)) = ?1`, t.operationName())
}

// finishVolume is finish for such a transfer. If nothing has come of any step, nobody needs to see it.
func finishVolume(tx *sql.Tx, t transfer) error {
	const isOver = " AND state = 'active' AND NOT EXISTS (" + unfinishedItems + " UNION ALL SELECT 1 FROM uploads WHERE transfer = ?)"
	const isEmpty = " AND state = 'finished' AND warnings = '[]' AND NOT EXISTS (SELECT 1 FROM items WHERE transfer = transfers.n)"
	return exec(tx,
		sqlf("UPDATE transfers SET state = 'finished', finished_at = ? WHERE n = ?"+isOver, time.Now().UnixMilli(), t.n, t.n, t.n),
		sqlf("DELETE FROM sources WHERE transfer = ?1 AND EXISTS (SELECT 1 FROM transfers WHERE n = ?1"+isEmpty+")", t.n),
		sqlf("DELETE FROM transfers WHERE n = ?"+isEmpty, t.n))
}

// showVolume adds to a transfer what it has done for the programs in a volume, and how much of that can come back.
func (t transfer) showVolume(tx *sql.Tx, v *wire.Transfer) error {
	w := &wire.VolumeWork{ID: t.volume, Name: t.name}
	v.Volume, v.Name = w, ""
	err := tx.QueryRow(`SELECT coalesce(sum(how = 'copy'), 0), coalesce(sum(how = 'trash'), 0), coalesce(sum(how = 'move'), 0), coalesce(sum(how = 'copy' AND renames > 0), 0)
		FROM items INDEXED BY items_done WHERE transfer = ? AND state = 'done'`, t.n).Scan(&w.Sent, &w.Deleted, &w.Moved, &w.Conflicts)
	if err != nil || w.Deleted == 0 {
		return err
	}
	return tx.QueryRow("SELECT count(*) FROM (SELECT item FROM trash WHERE transfer = ?1 AND "+isDeletion+" UNION SELECT item FROM changes WHERE "+isDeletedBy+")", t.n).Scan(&v.InTrash)
}

// isDeletion is true for what a program has deleted, and not for the old versions of what it has saved. isDeletedBy is that for files that
// the server has never had, or a newer version of, with the number of the transfer.
const (
	isDeletion  = "upload = 0 AND replaced = 0 AND " + canComeBack
	isDeletedBy = "state = 'deleted' AND item IN (SELECT n FROM items WHERE transfer = ?1 AND how = 'trash')"
)

// errOfPrograms is for whoever wants to pause, cancel or repeat such a transfer.
func errOfPrograms(volume, name string) error {
	return wire.Errorf(wire.CodeBadRequest, "this is what programs have done in %s, and they wait for it, so nobody else can stop or repeat it; what was not sent yet has a list of its own", folderNamed(volume, name))
}

// folderNamed is a volume for people. Something can be put back after its volume was removed, and then nobody knows the name.
func folderNamed(volume, name string) string {
	if volume == wire.EditsID {
		return "the files of servers that are open in programs"
	}
	if name == "" {
		return "a folder that is not in the list any more"
	}
	return "the folder “" + name + "”"
}

// refuseChanges returns in_use if the request works at a place where a program has saved something that is not at the server yet, above it
// or below it.
func (q *request) refuseChanges(tx *sql.Tx) error { return q.refuseSaved(tx, "") }

// refuseSaved is refuseChanges without what was saved through a connection, or for all if that is empty.
func (q *request) refuseSaved(tx *sql.Tx, but string) error {
	return refuseUnsent(tx, but, func(at wire.Location) bool {
		_, isMet := q.meet(&q.touches, at)
		return isMet
	})
}

// IsFree returns the same for a new file or a new folder that somebody makes without a transfer. What the program has saved would get the name
// of a conflict, although nobody else has changed anything. But the folder in which it has saved something can be missing at the server, and
// everybody may make that.
func (s *Service) IsFree(ctx context.Context, at wire.Location, kind wire.EntryKind) error {
	var it places
	of := s.covering()
	for _, place := range of.of(at, kind) {
		it.addAs(place, at)
	}
	meets := it.within
	if kind == wire.File {
		meets = it.meet
	}
	return s.db.Read(ctx, func(tx *sql.Tx) error {
		return refuseUnsent(tx, "", func(other wire.Location) bool {
			return slices.ContainsFunc(of.of(other, ""), func(place wire.Location) bool {
				_, isMet := meets(place)
				return isMet
			})
		})
	})
}

// refuseUnsent returns in_use if isMet is true for the place of something that was not sent. but is that of changes.Unsent.
func refuseUnsent(tx *sql.Tx, but string, isMet func(at wire.Location) bool) error {
	all, err := changes.Unsent(tx, but)
	if err != nil {
		return err
	}
	for _, c := range all {
		if isMet(c.At) {
			err := wire.Errorf(wire.CodeInUse, "a program has saved %q in a mounted folder, and that is not at the server yet; wait until it was sent, or look at what was not sent and decide there", shown(c.At))
			if c.Edit != "" {
				err = wire.Errorf(wire.CodeInUse, "%q is open in a program, and its last save is not at the server yet; wait until it is there, or decide below the panes or with “filebridge edits” what becomes of it", shown(c.At))
			}
			err.Details = &wire.Details{Changes: []string{c.ID}}
			return err
		}
	}
	return nil
}

// retryDeleted lets the queue send again what programs have deleted within a transfer, except where something else has the place by now.
func retryDeleted(tx *sql.Tx, id string) (news changes.News, err error) {
	var transfer int64
	if err := tx.QueryRow("SELECT n FROM transfers WHERE id = ?", id).Scan(&transfer); err != nil {
		return news, err
	}
	some, err := list(tx, scanNumber, "SELECT n FROM changes WHERE "+isDeletedBy+" ORDER BY n", transfer)
	if err != nil {
		return news, err
	}
	for _, change := range some {
		c, err := changes.Get(tx, change)
		if err != nil {
			return news, err
		}
		switch err := changes.Retry(tx, change, nil, c.IgnoreCase, false, time.Now()); {
		case err == nil:
			news.Changes = append(news.Changes, change)
		case wire.CodeOf(err) != wire.CodeExists:
			return news, err
		}
	}
	return news, nil
}
