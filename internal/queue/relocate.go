package queue

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// An object store has no rename. There, a thing gets its new place object by object, and that can take hours, see
// docs/design/objects.md. One item stands for the chosen thing, as for every move, and its row in uploads has both
// places and the phase. Nobody is ever in doubt about such a row: Relocate finds out by looking how far it has come. So
// after a pause, an outage or a crash, the item goes on with its row.
//
// Until all copies are proven, every original is where it was, and a cancellation or a failure takes the copies back.
// Then one transaction says that the originals can go. From there on everybody goes forward: also after a cancellation,
// and also with another try after a failure.

// rest is a relocation that has failed after its originals could go. Its row in uploads is gone, so that somebody can work
// with what is there. The item can have other places by the time of the next try.
type rest struct {
	Way     wire.Way `json:"way"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Objects int64    `json:"objects"`
	// Since is the time of the entry in the trash before the first object of it got there, see arrived. It is 0 if none has.
	Since int64 `json:"since,omitempty"`
}

// relocationOf returns the row of an item that has begun in an object store. Its number is 0 if there is none. As long as
// nobody has counted the objects, nothing has happened, and the item begins anew.
func relocationOf(tx *sql.Tx, it item) (upload, error) {
	u, err := scanUpload(tx.QueryRow("SELECT "+uploadColumns+" FROM uploads WHERE item = ? AND way <> ''", it.n))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return upload{}, nil
	case err != nil:
		return upload{}, err
	case u.phase == PhaseUndo: // which ends first
		return upload{}, errStale
	case u.objects == nil:
		return upload{}, exec(tx, u.forget()...)
	}
	return u, nil
}

// askStore asks how an object store keeps what is deleted. Everything else has no such answer: nobody is asked, so that
// says nothing about the connection, and the error is errors.ErrUnsupported. For a move only that counts, so one answer is
// enough for all things of a transfer: thousands of files would cost a request each.
func (s *Service) askStore(ctx context.Context, r *run, at wire.Location, how string) (store Store, err error) {
	way := s.wayTo(at)
	s.mu.Lock()
	m := s.memory[r.transfer]
	isKnown := how == byMove && m != nil && m.isStore[way]
	s.mu.Unlock()
	if isKnown {
		return store, nil
	}
	var answer error
	asked, hasAnswer := uint64(0), false
	ask := func() error {
		s.mu.Lock()
		now := s.rechecks
		s.mu.Unlock()
		if !hasAnswer || asked != now { // the user has done something since, and the answer can be out of date
			asked, hasAnswer = now, true
			store, answer = s.files.Store(ctx, at)
		}
		return answer
	}
	if s.refused(ctx, r, at) == nil && errors.Is(ask(), errors.ErrUnsupported) {
		return store, answer
	}
	if err = s.ask(ctx, r, ask, at); err == nil && m != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if m.isStore == nil {
			m.isStore = map[string]bool{}
		}
		m.isStore[way] = true
	}
	return store, err
}

// relocateItem is moveItem for an object store. The row u is the one that the item has, if any, and err what Store has said.
func (s *Service) relocateItem(ctx context.Context, r *run, t transfer, it item, u upload, store Store, err error) {
	s.mu.Lock()
	r.relocates = true
	s.nudge()
	s.mu.Unlock()
	if err == nil {
		u, err = s.beginRelocation(ctx, r, t, &it, u, store)
	}
	u.rules = store.rulesOf(u.way)
	for taken := []string(nil); err == nil; {
		if err = s.relocate(ctx, r, &it, &u, ctx.Done()); err == nil {
			s.moved(r, t, it, u, "")
			return
		}
		if !errors.Is(err, ErrExists) || u.way != wire.WayCopy || u.phase != PhaseCopy {
			break
		}
		if u.objects != nil { // the name was free when everything was counted, so copies were sent since
			if it.how == toTrash || it.seen.Sent == mostSent {
				err = errTakenAgain(it, u)
				break
			}
			it.seen.Sent++
		}
		_, name := split(u.Target.Path)
		taken, u.objects = append(taken, name), nil
		err = s.nameInUse(r, t, &it, &u, taken)
	}
	if errors.Is(err, errWaits) || errors.Is(err, errArrived) {
		return
	}
	if errors.Is(err, errors.ErrUnsupported) { // somebody has changed the connection meanwhile
		err = wire.Errorf(wire.CodeCannotMove, "filebridge cannot move or delete anything over this connection any more")
	}
	if t.isPart() && u.objects == nil {
		if wire.CodeOf(err) == wire.CodeChanged && errors.As(err, new(*Refused)) { // which speaks of what somebody has chosen, and of a deletion
			err = errOther(it.source)
		}
		err = s.sincePlan(ctx, r, t, it, err)
	}
	s.notRelocated(r, t, it, u, err)
}

// mostSent is how many times a thing gets another name after copies of it were sent. Somebody else can take a name in the
// last moment. But if that goes on, it is rather our own copy, on a server that shows new files late, and every other name
// would get one more.
const mostSent = 2

// errTakenAgain is for a name that was free, and is taken after a copy was sent there. In the trash nobody else uses any
// name, so there is no other one: the next try looks once more, with what is known about that copy.
func errTakenAgain(it item, u upload) error {
	if it.how == toTrash {
		return wire.Errorf(wire.CodeRemoteError, "%q was not deleted: the service says that something else has its place in the trash, which nobody else uses; perhaps it shows new files late", shown(u.Source))
	}
	_, name := split(it.source.Path)
	dir, last := split(u.Target.Path)
	first := wire.Location{Connection: u.Target.Connection, Path: join(dir, it.seen.Taken)}
	return lasting{wire.Errorf(wire.CodeRemoteError, "%q stays where it is: its new name was free and then taken, %d times one after the other; another program may be writing there, or the service shows new files late; what is at %q and beside it, up to %q, can be copies",
		name, mostSent+1, shown(first), last)}
}

// beginRelocation writes down what is about to happen, or that the item goes on with what it has begun. The error is
// errArrived if there is nothing to do.
func (s *Service) beginRelocation(ctx context.Context, r *run, t transfer, it *item, u upload, store Store) (upload, error) {
	if u.n != 0 {
		err := s.write(r, func(tx *sql.Tx) error {
			return expectOne(tx.Exec("UPDATE items SET state = 'copying', error = ? WHERE n = ? AND state = 'queued' AND "+transferIsActive, packReason(it.lastError()), it.n))
		})
		if err == nil {
			it.state = copying
		}
		return u, err
	}
	var row trashRow
	var err error
	if it.trash != 0 {
		if row, err = s.nextFromTrash(r, t, it); err != nil {
			return u, err
		}
	}
	if u, err = s.lastRelocation(r, t, it, row); err != nil {
		return upload{}, err
	}
	if u.Item == "" {
		if u, err = s.newRelocation(ctx, r, t, it, row, store); err != nil {
			return upload{}, err
		}
	}
	if err = s.beginMove(r, t, it, &u); err != nil {
		return upload{}, err
	}
	return u, nil
}

// lastRelocation returns the one with which the last try of an item has failed after its originals could go, if another
// try can still go on with it. Its id is empty otherwise. row is what the item brings back.
func (s *Service) lastRelocation(r *run, t transfer, it *item, row trashRow) (u upload, err error) {
	last := it.seen.Rest
	if last == nil {
		return u, nil
	}
	isThere := it.how == byMove && (it.trash == 0 || row.place == last.From)
	if it.how == toTrash {
		err = s.read(r, func(tx *sql.Tx) error {
			row, err := scanTrash(tx.QueryRow("SELECT "+trashColumns+" FROM trash WHERE id = ?", it.seen.Tried))
			if errors.Is(err, sql.ErrNoRows) {
				return nil // it has come back since, or is gone for good
			}
			if err != nil {
				return err
			}
			askers, err := findAskers(tx, []trashRow{row})
			isThere = err == nil && row.place == last.To && row.erased == 0 && row.upload == 0 && askers.refuse(row) == nil
			return err
		})
	}
	if err != nil || !isThere {
		return upload{}, err
	}
	u = moveOf(t, *it)
	u.Item, u.Source.Path, u.Target.Path = it.seen.Tried, last.From, last.To
	u.way, u.phase, u.kind, u.objects = last.Way, PhaseRemove, it.kind, &last.Objects
	if it.how == byMove && it.targetPath != last.To { // findAgain has written the place of the entry
		it.targetPath = last.To
		err = s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE items SET target_path = ? WHERE n = ?", last.To, it.n))
		})
	}
	return u, err
}

// newRelocation decides how and where a thing goes.
func (s *Service) newRelocation(ctx context.Context, r *run, t transfer, it *item, row trashRow, store Store) (u upload, err error) {
	if it.seen.Rest != nil { // what that has moved can be the only one there is, so its place in the trash is taken
		it.seen.Tried, it.seen.Rest, it.seen.Left = "", nil, it.how == toTrash
	}
	u = moveOf(t, *it)
	u.way = wire.WayCopy
	switch {
	case it.how == toTrash:
		u.way, it.size = store.Way, it.seen.Size
		folder := join(join(above(it.source).Path, TrashName), t.operationName())
		u.Target.Path = join(folder, it.targetPath)
		if u.way == wire.WayVersions {
			err = s.read(r, func(tx *sql.Tx) (err error) {
				u.Target.Path, err = freePlace(tx, u.Target, it.kind)
				return err
			})
		} else if it.seen.Left {
			err = s.otherPlace(ctx, r, it, &u)
		}
	case it.trash != 0:
		u.way, it.size = cmp.Or(row.way, wire.WayCopy), row.fileSize()
	case u.Source == u.Target:
		return u, s.stayThere(ctx, r, *it)
	default:
		it.size = it.seen.Size
		if t.leavesFolder(*it) {
			if err = s.needTarget(ctx, r, t); err == nil && !isInTrash(it.source.Path) { // which brings its folder along
				err = s.needNamedFolder(ctx, r, t)
			}
		}
	}
	u.phase, u.kind = PhaseCopy, it.kind
	if u.way == wire.WayVersions {
		u.phase = PhaseRemove
	}
	if it.kind == tree {
		it.size = nil // what a client has shown is something else
	}
	u.Seen = entry(it.source.Path, it.size, it.mtime)
	return u, err
}

// needNamedFolder refuses a move into a folder that is not there. An object store would take every name for one, so a typing
// error, or the new name of a file, would become a new folder with everything in it. One thing asks for all of its transfer:
// as soon as it is there, so is the folder.
func (s *Service) needNamedFolder(ctx context.Context, r *run, t transfer) error {
	if t.target.Path == "" {
		return nil
	}
	_, err := s.folderFor(ctx, t.n, t.target, func(string) {}, func() (string, error) {
		isThere, err := s.hasFolder(ctx, r, t.target)
		if err == nil && !isThere {
			err = aboutTarget(wire.Errorf(wire.CodePathNotFound, "%s, so make it first", message(NoFolder(t.target.Path))))
		}
		return t.target.Path, err
	})
	return err
}

func (s *Service) hasFolder(ctx context.Context, r *run, at wire.Location) (isThere bool, err error) {
	err = s.ask(ctx, r, func() (err error) {
		isThere, err = s.files.HasFolder(ctx, at)
		return err
	}, at)
	return isThere, err
}

// NoFolder is the error for a name in an object store under which there is nothing, not even a marker.
func NoFolder(path string) error {
	return wire.Errorf(wire.CodePathNotFound, "there is no folder %q; in an object store, a folder goes with the last thing in it", path)
}

// freePlace returns the place that something would have in the trash, or another name beside it if an entry has that. In a
// bucket that keeps versions nothing is there, but the entry of the older one has to stay.
func freePlace(tx *sql.Tx, at wire.Location, kind string) (string, error) {
	dir, wanted := split(at.Path)
	names := &folder{}
	for name := wanted; ; name = names.free(wanted, kind) {
		place := join(dir, name)
		isTaken, err := has(tx, "SELECT 1 FROM trash WHERE connection = ? AND place_key = ?", at.Connection, key(place, true))
		if err != nil || !isTaken {
			return place, err
		}
		names.add(taken{name: name})
	}
}

// stayThere is for something that is at its new place already. Somebody has to look, or the user would believe that it is.
func (s *Service) stayThere(ctx context.Context, r *run, it item) error {
	found, err := s.lookAt(ctx, r, it.source)
	if err == nil {
		err = it.seen.compare(found)
	}
	if err == nil {
		err = s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE items SET state = 'done', verified = ?, kind = ?, size = ?, error = NULL, not_before = 0, starts = 0 WHERE n = ? AND state = 'queued'",
				byServer, storedKind(found.Kind), packSize(found.Size), it.n))
		})
	}
	return cmp.Or(err, errArrived)
}

// relocate calls Relocate for a row, and writes down what that says. As long as something gets done, no attempt has
// failed: three errors in some hours must not take everything back.
func (s *Service) relocate(ctx context.Context, r *run, it *item, u *upload, stop <-chan struct{}) error {
	c := &relocating{Service: s, r: r, it: it, u: u, owner: u.Item, hadBegun: u.objects != nil, leave: func() {}}
	if c.hadBegun {
		s.mu.Lock()
		fits := s.hold(r, *u.objects)
		s.mu.Unlock()
		if !fits {
			return s.noRoom(*u)
		}
	} else {
		var counting context.Context
		counting, c.leave = context.WithCancel(ctx)
		defer c.leave()
		stop = counting.Done()
	}
	err := s.write(r, func(tx *sql.Tx) error {
		if u.way == wire.WayVersions && u.step == byMove { // the deletion has written down what it has hidden
			err := tx.QueryRow("SELECT id FROM trash WHERE n = ?", it.trash).Scan(&c.owner)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if c.hadBegun {
			return nil
		}
		return exec(tx, sqlf("DELETE FROM objects WHERE owner = ?", c.owner))
	})
	if err != nil {
		return err
	}
	move := Relocation{
		ID: u.Item, Connection: u.Source.Connection, Way: u.way, From: u.Source.Path, To: u.Target.Path,
		Kind: item{kind: u.kind}.entryKind(), Size: u.Seen.Size, Phase: u.phase, Begun: c.hadBegun,
	}
	switch {
	case u.way != wire.WayVersions:
	case u.step == toTrash:
		move.To = ""
	default:
		move.From = ""
	}
	var atWork error
	// A pause stops it by itself, so that the answers to what is on its way are written down.
	err = s.ask(ctx, r, func() error {
		err := s.files.Relocate(s.ctx, move, Relocating{
			Stop: stop, Counted: c.counted, Known: c.known, Save: c.save, Seal: c.seal, Moved: c.moved, Warn: c.warn,
		})
		if c.hasCome {
			r.silent = false
		}
		if err != nil && c.waits {
			return s.noRoom(*u)
		}
		if errors.Is(err, ErrAtWork) { // which is about this thing, so the others need not wait
			atWork, err = err, nil
		}
		if err != nil && c.unchecked != nil {
			atWork, err = c.unchecked, nil
		}
		return cmp.Or(err, c.unsaid)
	}, u.Source)
	err = cmp.Or(err, atWork)
	if c.hasCome {
		it.attempts, u.tries = 0, 0
	}
	if err == nil {
		s.mu.Lock()
		delete(s.toRemove, u.Item)
		delete(s.handled, u.Item)
		s.mu.Unlock()
	}
	// Nothing of it is left then, so it is as if it had never begun. But if what was written down says something else, that
	// counts: what a deletion has hidden behind markers is only in the list of the trash, and copies have to go again.
	if errors.As(err, new(*Refused)) && (u.way == wire.WayVersions && u.step == byMove || u.objects == nil || u.phase == PhaseCopy && !c.isAny(isSent) || u.way == wire.WayVersions && !c.isAny(isHidden)) {
		it.seen.Left = it.seen.Left || it.how == toTrash && u.objects != nil
		u.objects = nil
	}
	return err
}

// isAny reports whether is is true for anything that is written down, also if nobody can say so.
func (c *relocating) isAny(is func(Object) bool) bool {
	for part := 0; ; part++ {
		list, err := c.known(part)
		if err != nil || slices.ContainsFunc(list, is) {
			return true
		}
		if list == nil {
			return false
		}
	}
}

// isSent is true for every object of a copy, because it is only written down for as long as something can be at its new place.
func isSent(Object) bool { return true }

// isHidden reports whether a deletion has perhaps hidden an object that anybody has to bring back. A folder can be made
// again. The rest has neither a version nor a marker if somebody has seen that it is still there.
func isHidden(o Object) bool {
	return o.Marker != "" || o.Version != "" && !(o.Size == 0 && strings.HasSuffix(o.Name, "/"))
}

// relocating is what one call of Relocate says.
type relocating struct {
	*Service
	r     *run
	it    *item
	u     *upload
	owner string // of the parts in the table objects
	// hadBegun says that there was a call before this one, perhaps of another engine.
	hadBegun bool
	// hasCome says that the call has done something that no call has done before.
	hasCome bool
	unsaid  error // a warning that could not be written down; the next call says it again
	read    int64 // how many objects it has read of what is written down
	// leave ends a call that has not begun, and waits says that this was done because there is no room for its lists.
	leave context.CancelFunc
	waits bool
	// unchecked is why the run does not let the originals go. The outage of its other side is none of this server.
	unchecked error
}

// needsRoom notes how many objects the call has found so far, and ends it if there is no room for them. The caller holds
// the lock.
func (c *relocating) needsRoom(objects int64) {
	if c.waits = c.waits || !c.hold(c.r, objects); c.waits {
		c.leave()
	}
}

func (c *relocating) counted(n Counted) error {
	c.mu.Lock()
	c.needsRoom(n.Objects)
	c.mu.Unlock()
	if c.waits {
		return c.noRoom(*c.u)
	}
	if c.u.way == wire.WayVersions && c.u.step == toTrash { // the first marker comes next, see below
		if err := c.isChecked(); err != nil {
			return err
		}
	}
	u, kind := c.u, c.u.kind
	if n.Kind != "" {
		kind = storedKind(n.Kind)
	}
	if u.step == byMove {
		if err := c.leavesReadable(kind); err != nil {
			return err
		}
	}
	size := &n.Bytes
	if n.Bytes < 0 { // nobody knows how large the content of a damaged file is
		size = nil
	}
	err := c.write(c.r, func(tx *sql.Tx) error {
		if u.way == wire.WayVersions && u.step == toTrash { // the first marker comes next, and nobody goes back from there
			isActive, err := has(tx, "SELECT 1 FROM transfers WHERE n = ? AND state = 'active'", u.transfer)
			if err != nil || !isActive {
				return cmp.Or(err, errStale)
			}
		}
		changes := []statement{
			sqlf("UPDATE uploads SET objects = ?, kind = ? WHERE n = ?", n.Objects, kind, u.n),
			sqlf("UPDATE items SET kind = ?, size = ? WHERE n = ?", kind, packSize(size), u.item),
		}
		if u.step == toTrash {
			changes = append(changes, sqlf("UPDATE trash SET kind = ?, size = ?, objects = ?, earlier = ?, earlier_bytes = ? WHERE id = ? AND upload = ?",
				kind, packSize(size), n.Objects, n.Earlier, n.EarlierBytes, u.Item, u.n))
		}
		return exec(tx, changes...)
	})
	if err == nil && c.nobodyWaits(*c.it) {
		return errStale // the server was only asked what is there
	}
	if err == nil {
		u.objects, u.kind = &n.Objects, kind
		c.it.kind, c.it.size = kind, size
	}
	return err
}

// leavesReadable is staysReadableIn for a thing whose new name is free, or that a bucket with versions shows again. Then that joins what is
// there.
func (c *relocating) leavesReadable(kind string) error {
	var isMeant bool
	var deleted int64
	err := c.Service.read(c.r, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT coalesce((SELECT unencrypted FROM transfers WHERE n = ?), 0), coalesce((SELECT created_at FROM trash WHERE n = ?), 0)", c.u.transfer, c.it.trash).Scan(&isMeant, &deleted)
	})
	if err != nil || isMeant {
		return err
	}
	var deletedAt time.Time
	if deleted != 0 {
		deletedAt = time.UnixMilli(deleted)
	}
	var hidden func(part int) ([]Object, error)
	if c.u.way == wire.WayVersions {
		hidden = c.known
	}
	return c.staysReadableIn(c.u.Target, kind, deletedAt, hidden)
}

func (c *relocating) known(part int) ([]Object, error) {
	list, err := c.Service.known(c.r, c.owner, part)
	if c.u.objects == nil { // a way back reads what the deletion has written down before anybody counts it
		c.read += int64(len(list))
		c.mu.Lock()
		c.needsRoom(max(c.r.holds, c.read))
		c.mu.Unlock()
		if c.waits {
			return nil, c.noRoom(*c.u)
		}
	}
	return list, err
}

// known returns a part of what was written down about the objects of an upload or of an entry in the trash, and nil
// after the last one.
func (s *Service) known(r *run, owner string, part int) (list []Object, err error) {
	err = s.read(r, func(tx *sql.Tx) (err error) {
		list, err = objectsOf(tx, owner, part)
		return err
	})
	return list, err
}

func objectsOf(tx *sql.Tx, owner string, part int) ([]Object, error) {
	var data []byte
	err := tx.QueryRow("SELECT list FROM objects WHERE owner = ? AND part = ?", owner, part).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	list, err := unpackObjects(data)
	return list, damaged(err)
}

func (c *relocating) save(part int, list []Object) error {
	data, now, id := packObjects(list), handled(list), c.u.Item
	hides := c.u.way == wire.WayVersions && c.u.step == toTrash
	c.mu.Lock()
	most, isKnown := c.handled[id][part]
	c.mu.Unlock()
	err := c.write(c.r, func(tx *sql.Tx) error {
		if !isKnown || hides {
			old, err := objectsOf(tx, c.owner, part)
			if err != nil {
				return err
			}
			if !isKnown {
				most = handled(old)
			}
			if below := outdated(old, list); hides && below.Count > 0 {
				err := exec(tx, sqlf("UPDATE trash SET earlier = earlier + ?, earlier_bytes = earlier_bytes + ? WHERE id = ?", below.Count, below.Bytes, id))
				if err != nil {
					return err
				}
			}
		}
		return exec(tx, sqlf("INSERT INTO objects (owner, part, list) VALUES (?, ?, ?) ON CONFLICT (owner, part) DO UPDATE SET list = excluded.list", c.owner, part, data))
	})
	if err != nil {
		return err
	}
	// A service can say each time that it has done something, and the next list shows that it has not. If that counted again and
	// again, nobody would ever give up.
	c.hasCome = c.hasCome || now > most
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handled[id] == nil {
		c.handled[id] = map[int]int{}
	}
	c.handled[id][part] = max(now, most)
	return nil
}

// outdated returns the versions that a deletion was about before it has found that its markers hide newer ones. They are
// right below those, so they go with them if the entry is deleted for good.
func outdated(old, now []Object) (below wire.Versions) {
	for i, o := range old {
		if i < len(now) && o.Version != "" && now[i].Version != "" && o.Version != now[i].Version {
			below.Count, below.Bytes = below.Count+1, below.Bytes+o.Size
		}
	}
	return below
}

// handled returns how many objects have a copy or a marker.
func handled(list []Object) (n int) {
	for _, o := range list {
		if o.Copy != "" || o.Marker != "" {
			n++
		}
	}
	return n
}

// isChecked asks the run right before the first original of a part can go, and then looks once more at the original.
func (c *relocating) isChecked() error {
	if c.it.entry == 0 {
		return nil
	}
	var t transfer
	err := c.Service.read(c.r, func(tx *sql.Tx) (err error) {
		t, err = transferByNumber(tx, c.u.transfer)
		return err
	})
	if err != nil {
		return err
	}
	if c.unchecked = c.checkedBefore(c.ctx, c.r, t, *c.it); c.unchecked == nil {
		c.unchecked = c.isStillPlanned(c.r, *c.it)
	}
	return c.unchecked
}

// seal is the moment from which on the originals can go.
func (c *relocating) seal() error {
	if err := c.isChecked(); err != nil {
		return err
	}
	others, err := c.namesakes(c.r, *c.u, *c.it, false)
	if err != nil {
		return err
	}
	var from []string
	var size *int64
	err = c.write(c.r, func(tx *sql.Tx) (err error) {
		if err = expectOne(tx.Exec("UPDATE uploads SET phase = ?, tries = 0 WHERE n = ? AND phase = ? AND (SELECT state FROM transfers WHERE n = uploads.transfer) = 'active'",
			PhaseRemove, c.u.n, PhaseCopy)); err != nil {
			return err
		}
		// Somebody can have written since everything was counted, and the way back refuses a file with another size than this.
		objects, bytes, err := sizeOf(tx, c.owner, isSent)
		size = bytes
		if err == nil {
			err = exec(tx, sqlf("UPDATE items SET size = ? WHERE n = ?", packSize(bytes), c.u.item),
				sqlf("UPDATE trash SET objects = ?, size = ? WHERE id = ?", objects, packSize(bytes), c.u.Item))
		}
		if err != nil {
			return err
		}
		// If something stays at the old place, what is in a trash inside of the thing is at the new one all the same.
		from, err = moveTrash(tx, *c.u, *c.it, false, others, new(places))
		return err
	})
	if err != nil {
		return err
	}
	c.u.phase, c.hasCome = PhaseRemove, true
	c.it.size = size // or the next change of the item would bring the old one back, see outcome
	for _, id := range from {
		c.changed(id)
	}
	return nil
}

func (c *relocating) moved(p wire.ObjectProgress) {
	s, r := c.Service, c.r
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.objects == nil || s.tries(r, c.u.Source.Connection) { // a step can make two of these calls, see relocateItem
		s.advances(r, r.connections)
	}
	if p.Phase == wire.ObjectsCounting && c.u.objects == nil {
		c.needsRoom(max(r.holds, p.Total)) // it can have waited for more, and get there soon
	}
	if p.Phase == wire.ObjectsRemoving || p.Phase == wire.ObjectsUndoing {
		// Every call begins with what the others have left. If one object stays for ever, that must not count as progress
		// again and again, or nobody would ever give up.
		left := p.Total - p.Done
		least, isKnown := s.toRemove[c.u.Item]
		if !isKnown || left < least {
			s.toRemove[c.u.Item] = left
			// The first number of an engine can be what the one before has done.
			c.hasCome = c.hasCome || isKnown || p.Done > 0 && !c.hadBegun
		}
	}
	r.objects = &p
	s.showsLife(r, r.connections...)
	s.announce(r.id)
}

func (c *relocating) warn(text string) {
	err := c.write(c.r, func(tx *sql.Tx) error { return warn(tx, c.u.transfer, mostWarnings, text) })
	c.unsaid = cmp.Or(c.unsaid, err)
}

// notRelocated writes down that a relocation has not come to its end, and what is next. If anything was done, it goes on
// where it was, as long as another try can help.
func (s *Service) notRelocated(r *run, t transfer, it item, u upload, err error) {
	if isRefusedAgain(err) || u.phase == PhaseRemove && wire.CodeOf(err) == wire.CodeRemoteDenied && !errors.As(err, new(held)) { // then only that is left
		err = lasting{err}
	}
	switch {
	case u.n == 0:
		s.conclude(r, it, queued, err)
	case u.objects == nil:
		if isMissing(err) && it.trash != 0 && u.way == wire.WayCopy {
			err = errNotInTrash(it.source, it.goal(t))
		}
		s.notMoved(r, t, it, u, err)
	case !it.isGivenUp(err):
		s.conclude(r, it, queued, err)
	case u.phase == PhaseCopy:
		s.takeBackCopies(r, it, u, err)
	default:
		s.leaveHalfWay(r, t, it, u, err)
	}
}

// isGivenUp reports whether an error ends the last attempt of an item, see outcome.
func (it item) isGivenUp(err error) bool {
	if unsettled(err) || errors.As(err, new(held)) || errors.Is(err, ErrAtWork) {
		return false
	}
	return hopeless(wire.CodeOf(err)) || errors.As(err, new(lasting)) || it.attempts >= len(retryPauses)
}

// takeBackCopies ends an item that has failed while all its originals are where they were. settleRelocation removes the
// copies. The next try is a new one, and gets another name in the trash.
func (s *Service) takeBackCopies(r *run, it item, u upload, err error) {
	it.seen.Tried, it.seen.Rest, it.seen.Left, it.seen.Sent = "", nil, it.how == toTrash, 0
	_ = s.write(r, func(tx *sql.Tx) error {
		return cmp.Or(u.undo(tx), exec(tx, it.fail(s.payload(err), it.attempts+1)...))
	})
}

// fail are the changes for an item that has no other attempt.
func (it item) fail(reason *wire.ErrorPayload, attempts int) []statement {
	return append([]statement{
		sqlf("UPDATE items SET state = 'failed', error = ?, attempts = ?, not_before = 0, starts = 0, seen = ? WHERE n = ?", packReason(reason), attempts, packSeen(it.seen), it.n),
	}, it.tellTrash()...)
}

// undo writes down that the copies go again. After the seal, they can be the only ones there are.
func (u upload) undo(tx *sql.Tx) error {
	return expectOne(tx.Exec("UPDATE uploads SET phase = ?, tries = 0, not_before = 0, starts = 0 WHERE n = ? AND phase = ?", PhaseUndo, u.n, PhaseCopy))
}

// leaveHalfWay ends an item that has failed after its originals could go. Everything is at the new place, and what has not
// gone is at the old one too. The next try goes on with that, but not if the copies are not there any more.
func (s *Service) leaveHalfWay(r *run, t transfer, it item, u upload, err error) {
	s.log.Warn("something was moved, and not all of it is gone from its old place", "transfer", t.id, "from", u.Source.Path, "to", u.Target.Path, "error", err)
	_ = s.write(r, func(tx *sql.Tx) error { return s.isHalfWay(tx, it, u, err) })
}

// isHalfWay is leaveHalfWay in a transaction.
func (s *Service) isHalfWay(tx *sql.Tx, it item, u upload, err error) error {
	reason := s.payload(err)
	it.seen.Tried, it.seen.Rest, it.seen.Left = "", nil, it.how == toTrash
	if reason.Code != wire.CodeChanged {
		it.seen.Tried, it.seen.Rest = u.Item, &rest{Way: u.way, From: u.Source.Path, To: u.Target.Path, Objects: *u.objects}
	}
	if reason.Code != wire.CodeChanged && reason.Code != wire.CodeRemoteDenied || errors.As(err, new(*Refused)) { // which say where everything is
		code := reason.Code
		if !isOutage(err) {
			code = wire.CodeRemoteError // clients take the others for a proof that nothing has happened
		}
		reason = s.payload(wire.Errorf(code, "%s: %s", u.halfWay(), message(err)))
	}
	isUnseen, err := nobodyLooks(tx, u.transfer)
	if err != nil {
		return err
	}
	if u.step == toTrash && it.seen.Rest != nil {
		begun := *u.objects // copies are all there
		if u.way == wire.WayVersions {
			begun, _, err = sizeOf(tx, u.Item, func(o Object) bool { return o.Marker != "" || o.Parts != "" })
		}
		if err == nil && begun > 0 {
			it.seen.Rest.Since, err = begunAt(tx, u)
		}
		if err != nil {
			return err
		}
	}
	changes := append(it.fail(reason, max(it.attempts, u.tries)+1), sqlf("DELETE FROM uploads WHERE n = ?", u.n))
	if u.step == toTrash {
		if err := cmp.Or(arrived(tx, u), u.countHidden(tx)); err != nil {
			return err
		}
	}
	if it.trash != 0 && u.kind != file {
		changes = append(changes, uncounted("n", it.trash)) // some of it is back
	}
	if isUnseen { // so the entry has the reason too
		changes = append(changes, sqlf("UPDATE trash SET problem = "+theProblem("?")+" WHERE id = ? OR n = ?", packReason(reason), u.Item, it.trash))
	}
	if isUnseen && u.step != toTrash {
		if err := warn(tx, u.transfer, mostWarnings, sentence(reason.Message)); err != nil {
			return err
		}
	}
	return exec(tx, changes...)
}

// countHidden corrects the entry of a deletion by versions. Somebody can have written since everything was counted, and then
// that has stayed or is what the marker hides, and the deletion can have ended too early. What it has certainly not hidden
// has neither a version nor a marker. That can also be the marker of a folder, but then the way back makes it again.
func (u upload) countHidden(tx *sql.Tx) error {
	if u.way != wire.WayVersions {
		return nil
	}
	objects, bytes, err := sizeOf(tx, u.Item, func(o Object) bool {
		return o.Version != "" || o.Marker != "" || o.Size == 0 && strings.HasSuffix(o.Name, "/")
	})
	if err != nil {
		return err
	}
	return exec(tx, sqlf("UPDATE trash SET objects = ?, size = ? WHERE id = ?", objects, packSize(bytes), u.Item))
}

// sizeOf adds up what was written down about the objects of an upload or of an entry in the trash, but only those that count.
func sizeOf(tx *sql.Tx, owner string, counts func(Object) bool) (objects int64, size *int64, err error) {
	bytes, isDamaged := int64(0), false
	for part := 0; ; part++ {
		list, err := objectsOf(tx, owner, part)
		if err != nil || list == nil {
			if !isDamaged {
				size = &bytes
			}
			return objects, size, err
		}
		for _, o := range list {
			isDamaged = isDamaged || o.Plain != nil && *o.Plain < 0
			if counts(o) {
				size := o.Size
				if o.Plain != nil {
					size = *o.Plain
				}
				objects, bytes = objects+1, bytes+size
			}
		}
	}
}

// sentence makes a warning of the text of an error.
func sentence(text string) string {
	if first := text[:min(1, len(text))]; "a" <= first && first <= "z" {
		text = strings.ToUpper(first) + text[1:]
	}
	return strings.TrimSuffix(text, ".") + "."
}

// halfWay says where a thing is after its originals could go.
func (u upload) halfWay() string {
	switch {
	case u.way == wire.WayCopy:
		return fmt.Sprintf("all of %q is at %q, but perhaps not everything is gone from its old place", shown(u.Source), shown(u.Target))
	case u.step == toTrash:
		return fmt.Sprintf("perhaps only a part of %q is in the trash, and the rest is where it was", shown(u.Source))
	}
	return fmt.Sprintf("perhaps only a part of %q has come back, and the rest is still in the trash", shown(u.Target))
}

// relocating says what is left to do for a relocation. goesOnLater is false if its transfer was cancelled, and waits is true if
// it waits for room beside the others, see room.go.
func (u upload) relocating(goesOnLater, waits bool) string {
	goes := "are being removed"
	if waits {
		goes = "go as soon as other large folders are done"
	}
	switch {
	case u.objects == nil:
		return fmt.Sprintf("%q is being counted, and nothing has happened to it yet.", shown(u.Source))
	case u.way == wire.WayVersions && u.step == toTrash:
		return fmt.Sprintf("%q is on its way to the trash.", shown(u.Source))
	case u.way == wire.WayVersions:
		return fmt.Sprintf("%q is on its way back from the trash.", shown(u.Target))
	case u.phase == PhaseCopy && goesOnLater:
		return fmt.Sprintf("Copies of %q can be at %q already. The originals are all there.", shown(u.Source), shown(u.Target))
	case u.phase != PhaseRemove:
		return fmt.Sprintf("The copies of %q %s. The originals are all there.", shown(u.Source), goes)
	case goesOnLater:
		return fmt.Sprintf("All of %q is at its new place, and originals can still be at the old one.", shown(u.Source))
	}
	return fmt.Sprintf("All of %q is at its new place, and the originals %s.", shown(u.Source), goes)
}

// settleRelocation ends a relocation that its item does not go on with: the item has failed, or its transfer was cancelled
// or removed. Before the originals could go it takes the copies back, and afterwards it finishes.
func (s *Service) settleRelocation(r *run, t transfer, it item, u upload) {
	if u.phase != PhaseUndo && (t.state == active || t.state == paused) {
		// What the last step has found out could not be written down, so its item looks once more.
		_ = s.write(r, func(tx *sql.Tx) error {
			return exec(tx, sqlf("UPDATE items SET state = 'queued', starts = 0 WHERE n = ? AND state = 'copying'", u.item), sqlf("UPDATE uploads SET starts = 0 WHERE n = ?", u.n))
		})
		return
	}
	if u.objects == nil {
		s.undone(r, u)
		return
	}
	if u.phase == PhaseCopy {
		if err := s.write(r, u.undo); err != nil {
			return
		}
		u.phase = PhaseUndo
	}
	if it.n == 0 { // it was removed with its transfer
		it.kind, it.how = u.kind, u.step
		if u.step == byMove && isInTrash(u.Source.Path) {
			err := s.read(r, func(tx *sql.Tx) error {
				return tx.QueryRow("SELECT coalesce((SELECT n FROM trash WHERE connection = ? AND place_key = ? AND place = ? AND way = ?), 0)",
					u.Source.Connection, key(u.Source.Path, true), u.Source.Path, u.way).Scan(&it.trash)
			})
			if err != nil {
				return
			}
		}
	}
	if u.step == toTrash { // also copies can stay there, see notUndone
		if store, err := s.askStore(s.ctx, r, u.Source, u.step); err == nil {
			u.rules = store.rulesOf(u.way)
		}
	}
	r.silent = r.silent || it.reason != nil && waits(it.reason.Code)
	err := s.relocate(s.ctx, r, &it, &u, nil)
	switch {
	case u.objects == nil: // see Refused
		s.undone(r, u)
	case err == nil && u.phase == PhaseUndo:
		s.undone(r, u)
	case err == nil:
		s.moved(r, t, it, u, "")
	case s.postpone(r, u, err):
	case u.phase == PhaseUndo:
		s.notUndone(r, u, err)
	default:
		s.leaveHalfWay(r, t, it, u, err)
	}
}

// undone writes down that nothing of a relocation is left.
func (s *Service) undone(r *run, u upload) {
	_ = s.write(r, func(tx *sql.Tx) error { return isUndone(tx, u) })
}

func isUndone(tx *sql.Tx, u upload) error {
	return exec(tx, append(u.forget(), sqlf("UPDATE items SET state = 'queued', starts = 0 WHERE n = ? AND state = 'copying'", u.item))...)
}

// notUndone is for copies that cannot be taken back. The row goes all the same, or nobody could ever move the thing again.
// What is in the trash stays in its list, so that somebody can delete it for good. Nobody knows how much that is, nor whether
// a file was written anew before it was copied.
func (s *Service) notUndone(r *run, u upload, err error) {
	s.log.Warn("the copies of something cannot be removed", "from", u.Source.Path, "to", u.Target.Path, "error", err)
	_ = s.write(r, func(tx *sql.Tx) error { return s.isNotUndone(tx, u, err) })
}

// stays says what is left of copies that cannot be taken back.
func (u upload) stays(err error) string {
	return fmt.Sprintf("some copies of %q may still be at %q, because they could not be removed: %s; the originals are all there", shown(u.Source), shown(u.Target), message(err))
}

// isNotUndone is notUndone in a transaction.
func (s *Service) isNotUndone(tx *sql.Tx, u upload, err error) error {
	reason := s.payload(err)
	if reason.Code != wire.CodeRemoteDenied { // which says it itself
		reason.Message = u.stays(err)
	}
	changes := []statement{
		sqlf("DELETE FROM uploads WHERE n = ?", u.n),
		sqlf("UPDATE items SET state = 'queued', starts = 0 WHERE n = ? AND state = 'copying'", u.item),
	}
	if u.step == toTrash {
		if err := arrived(tx, u); err != nil {
			return err
		}
		changes = append(changes, uncounted("id", u.Item), sqlf("UPDATE trash SET problem = "+theProblem("?")+" WHERE id = ?", packReason(reason), u.Item))
	} else if err := warn(tx, u.transfer, mostWarnings, sentence(reason.Message)); err != nil {
		return err
	}
	return exec(tx, changes...)
}

// uncounted is the change of an entry in the trash that has only a part of what was counted.
func uncounted(column string, value any) statement {
	return sqlf("UPDATE trash SET objects = NULL, size = NULL WHERE "+column+" = ?", value)
}

// rulesOf returns the rules for something that was deleted that way. If the bucket has another one since, those that were read
// say nothing about it.
func (s Store) rulesOf(way wire.Way) Store {
	if s.Way != way {
		return Store{}
	}
	return s
}

// until is when the rules of the bucket can delete something for good, as in the table trash, if the first of it got there at a
// given time.
func (u upload) until(first time.Time) any {
	switch {
	case u.way == "":
		return nil
	case u.rules.Days == nil:
		return 0
	}
	var ends []int64
	if days := *u.rules.Days; days > 0 {
		ends = append(ends, first.UTC().AddDate(0, 0, days).UnixMilli())
	}
	if date := u.rules.Date; !date.IsZero() {
		ends = append(ends, max(date.UnixMilli(), first.UnixMilli()))
	}
	if len(ends) == 0 {
		return nil
	}
	return slices.Min(ends)
}

// together adds up how far two relocations of one transfer are. The earlier phase counts, because that takes longest.
func together(all *wire.ObjectProgress, one wire.ObjectProgress) *wire.ObjectProgress {
	order := []wire.ObjectPhase{wire.ObjectsCounting, wire.ObjectsCopying, wire.ObjectsChecking, wire.ObjectsRemoving, wire.ObjectsUndoing}
	if all == nil || slices.Index(order, one.Phase) < slices.Index(order, all.Phase) {
		return &one
	}
	if one.Phase == all.Phase {
		all.Total += one.Total
		all.Done += one.Done
		all.BytesTotal += one.BytesTotal
		all.BytesDone += one.BytesDone
	}
	return all
}

// packedObject is an Object in the database. JSON has no place for a name that is no valid UTF-8.
type packedObject struct {
	Object
	Raw []byte `json:"b,omitempty"`
}

func packObjects(list []Object) []byte {
	packed := make([]packedObject, len(list))
	for i, o := range list {
		packed[i].Object = o
		if !utf8.ValidString(o.Name) {
			packed[i].Raw = []byte(o.Name)
		}
	}
	var data bytes.Buffer
	w, _ := gzip.NewWriterLevel(&data, gzip.BestSpeed)
	_ = json.NewEncoder(w).Encode(packed) // a buffer takes everything
	_ = w.Close()
	return data.Bytes()
}

// unpackObjects never returns nil for a part that is there, see Relocating.Known.
func unpackObjects(data []byte) ([]Object, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	text, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var packed []packedObject
	if err := json.Unmarshal(text, &packed); err != nil {
		return nil, err
	}
	list := make([]Object, len(packed))
	for i, p := range packed {
		if list[i] = p.Object; p.Raw != nil {
			list[i].Name = string(p.Raw)
		}
	}
	return list, nil
}
