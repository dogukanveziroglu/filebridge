package queue

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/speed"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// pageSize is the number of items in one page.
const pageSize = 500

// Service is the queue. It works from Open to Close.
type Service struct {
	db     *state.DB
	files  Files
	places Places
	log    *slog.Logger

	ctx     context.Context // ends with Close
	stop    context.CancelFunc
	working sync.WaitGroup
	wake    chan struct{} // wakes the scheduler; has room for one

	mu      sync.Mutex
	runs    map[*run]bool
	gates   map[string]*gate  // only the closed ones
	names   map[string]Names  // what the targets have said, by the way to them, see wayTo
	memory  map[int64]*memory // by the number of the transfer
	stale   map[int64]int     // how often in a row a step for an item could not begin
	readers []*reader
	served  uint64 // counts the files that were started
	// toRemove is the smallest number of objects that a relocation still had to remove, and handled the largest number of each
	// part that had a copy or a marker, both by its id, see relocating.
	toRemove map[string]int64
	handled  map[string]map[int]int
	// room is how many objects all relocations may have in memory together, and tooLarge how many of them one needs that
	// has to wait, by its item, see room.go.
	room     int64
	tooLarge map[int64]need
	// answered has the connections that have worked since the engine was started, and heard when they have last done so.
	answered map[string]bool
	heard    map[string]time.Time
	// visited is when a program has last had something of a server, through a volume. It goes by the connection that has the files.
	visited map[string]time.Time
	// kept counts the volumes whose gates the queue tries by itself, by the places that they show.
	kept map[wire.Location]int
	// turned rings when a call for a program that waits at a gate has to look again, and changes when a gate was shut or opened.
	turned, changes bell
	// passed rings after each look for steps, and every change of a gate causes one. Whoever waits in Reach looks again then.
	passed bell
	// rechecks counts how often the user has done something that can open a gate. rechecked has its
	// value when that was last done for a gate, renewed when the sign-in of a connection was last changed or something of it was last
	// mounted, and settled when the last question with a code was answered, such as the one about a server key.
	rechecks  uint64
	rechecked map[string]uint64
	renewed   map[string]uint64
	settled   map[wire.Code]uint64
	volumes   forVolumes
	checks    Checks // nil until somebody checks the steps of parts, see Use
	all       pauseForAll
}

// memory is what the queue knows about a transfer without writing it down.
type memory struct {
	id      string
	waiting *wire.ErrorPayload // why nothing happens
	// retry is retryText as clients see it, see retryFor.
	retry     *wire.ErrorPayload
	retryText string
	target    bool    // whether the target folder has been seen since the last folder was read
	top       *folder // the names in the target folder, while the planner needs them
	chosen    *chosen // what the user has chosen, just as long
	nearby    *nearby // the names in a folder of the target, after one was taken
	marks     int     // how often the target has failed to take a marker, see mark
	served    uint64  // when its last file was started
	meter     meter
	own       *pace.Pacer // its own limit for the speed
	// Only for moves: the folders that were made for them, and which thing in the trash is inside of
	// which other one, both by their items. See folderFor and outerItems.
	made  map[wire.Location]*madeFolder
	outer map[int64]int64
	// isStore has the ways that lead to an object store, see wayTo. That is all that a move has to know from Files.Store.
	isStore map[string]bool
	// gone is how many files and folders an erase has deleted since it has begun or gone on.
	gone int64
	// Only for copies that replace files: whether two folders are the same one, see proveApart; how exactly the
	// disks in the target folder keep the times of files, by the places where they are mounted, see stepIn; for an
	// item that waits for another one, the place of that, see comesAfter; and how often an item was copied once
	// more, see outlast.
	sides  map[sides]bool
	steps  map[string]time.Duration
	behind map[int64]wire.Location
	again  map[int64]int
	// anew is how often the copy of an item has begun anew although it had come some way, see keepHalf.
	anew map[int64]int
	// noLinks is when a part has last seen that a folder is no link, see isInside.
	noLinks map[wire.Location]time.Time
}

// Open goes on with everything that the database holds. An interrupted step is not special:
// the state of its item says what comes next.
func Open(db *state.DB, files Files, places Places, logger *slog.Logger) (*Service, error) {
	return open(db, files, places, logger, MostObjects)
}

// open is Open with another room, for the tests.
func open(db *state.DB, files Files, places Places, logger *slog.Logger, room int64) (*Service, error) {
	ctx, end := context.WithCancelCause(context.Background())
	stop := func() { end(ErrStops) }
	s := &Service{
		db: db, files: files, places: places, log: logger, ctx: ctx, stop: stop,
		wake: make(chan struct{}, 1),
		runs: map[*run]bool{}, gates: map[string]*gate{}, names: map[string]Names{}, memory: map[int64]*memory{},
		stale: map[int64]int{}, answered: map[string]bool{}, rechecked: map[string]uint64{}, renewed: map[string]uint64{}, settled: map[wire.Code]uint64{}, toRemove: map[string]int64{}, handled: map[string]map[int]int{},
		room: room, tooLarge: map[int64]need{},
		heard: map[string]time.Time{}, visited: map[string]time.Time{}, kept: map[wire.Location]int{}, turned: newBell(), changes: newBell(), passed: newBell(), volumes: newForVolumes(),
		all: pauseForAll{now: speed.LocalTime},
	}
	// After two crashes in the same step it may be the step that ends the engine. Then it has
	// to wait, for longer each time, so that the engine can be used and the rest goes on.
	const pause = `not_before = iif(starts < 2, 0, ? + min(? << min(starts - 2, 16), ?))`
	pauses := []any{time.Now().UnixMilli(), firstPause.Milliseconds(), longestPause.Milliseconds()}
	err := db.Write(ctx, func(tx *sql.Tx) error {
		// Only for safety, see replace.go: without its upload nobody would ask any more where a file is.
		lost := doubtOld("upload <> 0 AND replaced = 1 AND upload NOT IN (SELECT n FROM uploads WHERE receipt IS NOT NULL)")
		err := exec(tx, append(lost,
			sqlf(`UPDATE items SET state = iif(state = 'copying', 'queued', state), `+pause+`
				WHERE state = 'copying' OR starts > 0 OR not_before > 0`, pauses...),
			sqlf(`UPDATE uploads SET `+pause, pauses...),
			sqlf("DELETE FROM items WHERE "+leftItems))...) // their programs have got an error
		if err != nil {
			return err
		}
		return leaveParts(tx, "SELECT "+doubtColumns+" FROM doubts ORDER BY rowid") // a version before may have left the whole things alone
	})
	if err != nil {
		stop()
		return nil, fmt.Errorf("cannot open the list of transfers: %w", err)
	}
	if err := s.goesOnBetween(); err != nil {
		stop()
		return nil, fmt.Errorf("cannot open the list of transfers: %w", err)
	}
	if err := s.openPause(ctx); err != nil {
		stop()
		return nil, fmt.Errorf("cannot read whether everything is paused: %w", err)
	}
	s.working.Go(s.schedule)
	return s, nil
}

// Close stops all work and waits until it has ended, but not longer than ctx. Files that
// were being copied begin again with the next Open.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock() // see inBackground
	s.stop()
	s.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		s.working.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return errors.New("some transfers did not stop in time")
	}
}

// nudge makes the scheduler look for work.
func (s *Service) nudge() { poke(s.wake) }

// Create adds a transfer. Whether its sources and its target exist turns out later, because
// a connection can be offline now.
func (s *Service) Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	isApart, err := s.isApart(n)
	if err == nil {
		err = s.check(&n, isApart)
	}
	if err != nil {
		return wire.Transfer{}, err
	}
	q := request{transfer: transfer{operation: n.Operation, name: n.Name, targetHas: n.TargetHas, onConflict: n.OnConflict, origin: n.Origin, apart: isApart, unencrypted: n.Unencrypted, speedLimit: n.SpeedLimit}}
	if n.SpeedLimit != 0 && !q.copies() {
		return wire.Transfer{}, errNoSpeed().WithField("speed_limit")
	}
	for _, source := range n.Sources {
		q.chosen = append(q.chosen, source.Location)
	}
	if n.Target != nil {
		q.target = *n.Target
		if n.Operation == wire.OperationMove && !isApart { // a rename needs both places in one connection
			n.Sources, q.target = s.together(n.Sources, *n.Target)
			if q.target != *n.Target || !slices.EqualFunc(n.Sources, q.chosen, func(a wire.Source, b wire.Location) bool { return a.Location == b }) {
				q.asked = n.Target
			}
		}
	}
	if n.Origin != "" { // nobody has chosen these places, and each event has all of them
		q.chosen = q.chosen[:min(len(q.chosen), mostSources)]
	}
	switch {
	case q.copies():
		for _, source := range n.Sources {
			target := q.target.Path
			if _, name := split(source.Path); name != "" {
				target = join(target, name) // the planner decides whether it stays so
			}
			q.items = append(q.items, item{how: byCopy, state: stateScan, source: source.Location, targetPath: target})
		}
		if q.takesAway() {
			q.originals = moves(q.transfer, n.Sources)
			if err := s.noteDisk(ctx, &q.transfer, q.items); err != nil {
				return wire.Transfer{}, err
			}
		}
	default:
		q.items = moves(q.transfer, n.Sources)
		if err := s.noteDisk(ctx, &q.transfer, q.items); err != nil {
			return wire.Transfer{}, err
		}
	}
	if err := s.refuseBuiltOn(q); err != nil {
		return wire.Transfer{}, err
	}
	return orNoRoom(s.add(ctx, func(*sql.Tx) (request, error) { return q, nil }))
}

// orNoRoom says what add could not do on a full disk. With this code, a page keeps the files that it has handed over, and tries again.
func orNoRoom(t wire.Transfer, err error) (wire.Transfer, error) { return t, NoRoom(err) }

// NoRoom gives the error of a database on a full disk the words that a person needs. Every other one stays as it is.
func NoRoom(err error) error {
	if state.IsFull(err) {
		return wire.Errorf(wire.CodeNoRoom, "The disk of this computer is full, so filebridge cannot write down what it has to do. Make room, and try it again: %w", err)
	}
	return err
}

// add writes down a new transfer, unless another one is in its way. Whoever calls it explains a full disk.
func (s *Service) add(ctx context.Context, prepare func(*sql.Tx) (request, error)) (wire.Transfer, error) {
	id := "t_" + strings.ToLower(rand.Text()[:12])
	var q request
	err := s.db.Write(ctx, func(tx *sql.Tx) (err error) {
		if q, err = prepare(tx); err != nil {
			return err
		}
		q.of = s.covering()
		q.use()
		if err := q.refuse(tx); err != nil {
			return err
		}
		if err := s.insert(tx, id, &q); err != nil {
			return err
		}
		places := []wire.Location{q.target}
		for _, it := range q.items {
			places = append(places, it.source)
		}
		if err := exec(tx, append(q.takesAlong(), askedFor(q.n, ""))...); err != nil {
			return err
		}
		if q.also != nil {
			if err := q.also(tx); err != nil {
				return err
			}
		}
		// The user expects a try now, also if the last one has failed. Nobody else can see the transfer
		// yet: if a step of it began before this, there would be two tries.
		needed := s.needsOfAll(places)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.recheck(withStore(needed)...)
		return nil
	})
	if err != nil {
		return wire.Transfer{}, err
	}
	s.changed(id)
	s.nudge()
	return s.Get(ctx, id)
}

// insert writes down a new transfer with its items.
func (s *Service) insert(tx *sql.Tx, id string, q *request) error {
	for _, it := range q.items {
		q.connections = appendNew(q.connections, it.source.Connection)
	}
	var asked, other any
	if q.asked != nil {
		asked = packJSON(q.asked)
	}
	if q.other != nil {
		other = packJSON(q.other)
	}
	err := tx.QueryRow(`INSERT INTO transfers (id, operation, connections, target_connection, target_path, target_mount, name, target_has, on_conflict, origin, state, created_at, apart, asked, unencrypted, speed_limit, other)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, ?) RETURNING n`,
		id, q.operation, packJSON(q.connections), q.target.Connection, q.target.Path, q.mount, q.name, q.targetHas, q.onConflict, q.origin, time.Now().UnixMilli(), q.apart, asked, q.unencrypted, q.speedLimit, other).Scan(&q.n)
	if err == nil {
		err = exec(tx, sqlf("INSERT INTO sources (transfer, list) VALUES (?, ?)", q.n, packJSON(q.chosen)))
	}
	if err != nil {
		return err
	}
	insert, err := tx.Prepare(insertItem)
	if err != nil {
		return err
	}
	defer insert.Close()
	for i, it := range q.items {
		it.transfer, it.server = q.n, s.serverOf(it.source)
		if err := insert.QueryRow(it.values()...).Scan(&it.n); err != nil {
			return err
		}
		if q.originals == nil {
			continue
		}
		original := q.originals[i]
		original.transfer, original.parent, original.server = q.n, it.n, it.server
		if err := insert.QueryRow(original.values()...).Scan(&original.n); err != nil {
			return err
		}
	}
	return nil
}

// check refuses what can never work, and fills in the default. isApart is that of the function of this name.
func (s *Service) check(n *wire.NewTransfer, isApart bool) error {
	refuse := func(field, format string, args ...any) error {
		return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
	}
	usable := func(at wire.Location) bool {
		return at.Connection != "" && at.Connection != wire.SpoolID && (at.Path == "" || !strings.Contains("/"+at.Path+"/", "//"))
	}
	if n.Operation == "" {
		n.Operation = wire.OperationCopy
	}
	conflicts := []string{wire.KeepBoth, wire.Skip}
	switch n.Operation {
	case wire.OperationCopy:
		conflicts = append(conflicts, wire.Replace, wire.Update)
	case wire.OperationMove:
		switch {
		case !isApart:
			conflicts = append(conflicts, wire.Fail)
		case n.Name != "":
			return refuse("name", "a move to another connection cannot give a new name; move it first, and then rename it")
		}
	case wire.OperationDelete:
		// Whoever sends one of these means something else.
		switch {
		case n.Target != nil:
			return refuse("target", "a delete has no target")
		case n.TargetHas != "":
			return refuse("target_has", "a delete has no target")
		case n.OnConflict != "":
			return refuse("on_conflict", "a delete has no on_conflict")
		}
	default:
		return refuse("operation", "operation must be %s, %s or %s", wire.OperationCopy, wire.OperationMove, wire.OperationDelete)
	}
	if n.Operation != wire.OperationDelete {
		if n.OnConflict == "" {
			n.OnConflict = wire.KeepBoth
			if n.Name != "" && n.Operation == wire.OperationMove {
				n.OnConflict = wire.Fail // nobody has asked for "name (2)"
			}
		}
		if !slices.Contains(conflicts, n.OnConflict) {
			return refuse("on_conflict", "on_conflict must be one of %s", strings.Join(conflicts, ", "))
		}
	}
	if len(n.Sources) == 0 {
		return refuse("sources", "a transfer needs at least one source")
	}
	if n.Operation != wire.OperationDelete && (n.Target == nil || !usable(*n.Target)) {
		return refuse("target", "the target needs a connection, and a path without empty names that neither begins nor ends with /")
	}
	if n.Target != nil && isInTrash(n.Target.Path) {
		return refuse("target", "%q is in a trash; only what is deleted goes there, or nobody could put it back", shown(*n.Target))
	}
	if strings.Contains(n.TargetHas, "/") {
		return refuse("target_has", "target_has must be the name of something in the target folder")
	}
	if isApart && slices.ContainsFunc(n.Sources, func(source wire.Source) bool { return source.Connection != n.Sources[0].Connection }) {
		return errManyConnections
	}
	of := s.covering()
	var sources []wire.Source
	seen, kinds := map[wire.Location]bool{}, map[wire.Location]wire.EntryKind{}
	for _, source := range n.Sources {
		if !usable(source.Location) {
			return refuse("sources", "a source needs a connection, and a path without empty names that neither begins nor ends with /")
		}
		if n.Operation != wire.OperationCopy {
			if err := checkMove(n, source, isApart); err != nil {
				return err
			}
			// An object store can have both.
			if kind := kinds[source.Location]; kind != "" && source.Kind != "" && kind != source.Kind {
				return refuse("sources", "%q was chosen twice, as a %s and as a %s, and only one of them would go; choose one after the other", shown(source.Location), kind, source.Kind)
			}
			kinds[source.Location] = cmp.Or(source.Kind, kinds[source.Location])
		}
		// The planner asks again with the rules of the target for names.
		if n.Target != nil && of.holds(source.Location, *n.Target, wire.Folder, false) {
			return refuse("target", "%s", intoItself(source.Location, n.Operation))
		}
		if isApart && source.Path != "" && of.isSame(above(source.Location), *n.Target, wire.Folder, false) {
			return refuse("target", "%q is in this folder already", shown(source.Location))
		}
		if !seen[source.Location] {
			seen[source.Location] = true
			sources = append(sources, source)
		}
	}
	if n.Operation != wire.OperationCopy {
		// What is inside of another source goes with it. But in an object store, a file and a folder can have one name.
		sources = slices.DeleteFunc(sources, func(source wire.Source) bool {
			for at := source.Location; at.Path != ""; {
				if at = above(at); seen[at] && kinds[at] != wire.File {
					return true
				}
			}
			return false
		})
	}
	n.Sources = sources
	if n.Operation != wire.OperationCopy {
		if err := s.refuseTwice(of, sources); err != nil {
			return err
		}
	}
	// The folder of a drop has a new name each time, so nothing in it has a path that leads there and could replace a part of the same drop.
	isDropped := strings.HasPrefix(n.Origin, wire.DropOrigin)
	if !isDropped && (n.OnConflict == wire.Replace || n.OnConflict == wire.Update) {
		if err := of.checkGoals(*n); err != nil {
			return err
		}
	}
	return checkName(*n)
}

var errManyConnections = wire.Errorf(wire.CodeBadRequest, "everything that goes to another connection has to come from one connection; use one transfer for each").WithField("sources")

func intoItself(source wire.Location, operation wire.Operation) string {
	what := "copied"
	if operation == wire.OperationMove {
		what = "moved"
	}
	if source.Path == "" {
		return "a whole connection cannot be " + what + " into itself"
	}
	return fmt.Sprintf("%q cannot be %s into itself", shown(source), what)
}

// List returns all transfers, the newest first.
func (s *Service) List(ctx context.Context) ([]wire.Transfer, error) {
	return s.views(ctx, "ORDER BY n DESC")
}

// Get returns one transfer.
func (s *Service) Get(ctx context.Context, id string) (wire.Transfer, error) {
	found, err := s.views(ctx, "WHERE id = ?", id)
	if err != nil {
		return wire.Transfer{}, err
	}
	if len(found) == 0 {
		return wire.Transfer{}, errUnknown(id)
	}
	return found[0], nil
}

func errUnknown(id string) error {
	return wire.Errorf(wire.CodeNotFound, "no transfer has the id %q", id)
}

// views reads transfers and adds what is only in memory.
func (s *Service) views(ctx context.Context, where string, args ...any) ([]wire.Transfer, error) {
	// First the memory, then the database: a file that is done in the meantime is counted by
	// the database, and must not count twice.
	type part struct{ item, bytes int64 }
	copying, working, objects := map[string][]part{}, map[string]bool{}, map[string]*wire.ObjectProgress{}
	waitsForRoom := map[int64]bool{} // by the item
	s.mu.Lock()
	for r := range s.runs {
		if r.objects != nil {
			objects[r.id] = together(objects[r.id], *r.objects)
		}
		if r.bytes > 0 {
			copying[r.id] = append(copying[r.id], part{r.item, r.bytes})
		}
		if r.stopped == nil && s.probed(r) == nil && time.Since(r.moved) < quietLimit {
			working[r.id] = true
		}
	}
	for item := range s.tooLarge {
		waitsForRoom[item] = true
	}
	s.mu.Unlock()

	var views []wire.Transfer
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		found, err := list(tx, scanTransfer, "SELECT "+transferColumns+" FROM transfers "+where, args...)
		if err != nil {
			return err
		}
		for _, t := range found {
			unread, err := has(tx, "SELECT 1 FROM items WHERE transfer = ? AND state = 'scan'", t.n)
			if err != nil {
				return err
			}
			waiting, err := halves(tx, t.n)
			if err != nil {
				return err
			}
			for _, p := range copying[t.id] {
				isDone, err := has(tx, "SELECT 1 FROM items WHERE n = ? AND state = 'done'", p.item)
				if err != nil {
					return err
				}
				if !isDone {
					t.bytes.Done += p.bytes
				}
				delete(waiting, p.item)
			}
			for _, bytes := range waiting {
				t.bytes.Done += bytes
			}
			v := s.view(t, !unread)
			if t.state != finished { // the last step can have ended since
				v.Objects = objects[t.id]
			}
			if v.Sources, err = t.sources(tx); err != nil {
				return err
			}
			v.Folders = foldersOf(t, v.Sources)
			if t.takesAway() {
				if v.Originals, err = countOriginals(tx, t.n); err != nil {
					return err
				}
			}
			if t.operation == wire.OperationDelete || t.takesAway() {
				err := tx.QueryRow("SELECT count(*) FROM trash WHERE transfer = ? AND upload = 0 AND "+canComeBack, t.n).Scan(&v.InTrash)
				if err != nil {
					return err
				}
			}
			if t.isVolume() {
				if err := t.showVolume(tx, &v); err != nil {
					return err
				}
			}
			if t.outdated > 0 {
				v.Warnings = append(v.Warnings, outdatedText(t))
			}
			if t.moreWarnings > 0 && !countsOnlyNames(v, t) { // see takeNotes
				v.Warnings = append(v.Warnings, fmt.Sprintf("Warnings that are not shown here: %d. All new names are listed by \"filebridge transfers %s\", and the log of the engine has all copies that could not be deleted.", t.moreWarnings, t.id))
			}
			// A pause does not end a rename that the server was asked for, and an unfinished copy goes on later. What a
			// step still works with is known in a moment. But an original that was asked for is not where it was. In an object
			// store a step can take hours, and only this says what can still be given up.
			const inStore = " AND way <> ''"
			which := map[string]string{cancelled: "", paused: " AND (step = 'trash' OR way <> '')", active: inStore}
			switch {
			case working[t.id] && t.takesAway():
				which[cancelled] = onlyOriginals
			case working[t.id]:
				which[cancelled], which[paused] = inStore, inStore
			}
			if t.takesAway() && v.State == wire.TransferWaiting { // that can last for days
				which[active] = onlyOriginals
			}
			if which, isOpen := which[t.state]; isOpen {
				rests, err := list(tx, scanUpload, "SELECT "+uploadColumns+" FROM uploads WHERE transfer = ?"+which+" ORDER BY item = 0, n", t.n)
				if err != nil {
					return err
				}
				for i, u := range rests {
					if u.way != "" {
						if u.objects != nil { // otherwise nothing has happened
							v.Warnings = append(v.Warnings, u.relocating(t.state != cancelled, waitsForRoom[u.item]))
						}
						continue
					}
					if u.item != 0 || i == 0 { // the marker is only worth a word if nothing else is left
						pending, err := s.pendingIn(tx, u)
						if err != nil {
							return err
						}
						v.Warnings = append(v.Warnings, pending)
					}
				}
			}
			takeNotes(&v, t)
			views = append(views, v)
		}
		return nil
	})
	return views, err
}

// onlyOriginals leaves only what the server was asked to give another place.
const onlyOriginals = " AND step = 'trash'"

// pending says what is left to do for an upload of a transfer that was cancelled. isOriginal is true for something whose
// copy went to another connection.
func (u upload) pending(isOriginal bool) string {
	if u.way != "" {
		return u.relocating(false, false)
	}
	if u.step == toErase {
		return fmt.Sprintf("The server may still be deleting for good what was chosen in %q. What is left of it is known as soon as that has ended.", shown(u.Source))
	}
	if u.step == toTrash && isOriginal {
		return fmt.Sprintf("It is not known yet whether %q got to the trash as it was copied. That is found out as soon as possible. Until then, look for it %s.", shown(u.Source), u.whereToLook())
	}
	if u.step != byCopy {
		return fmt.Sprintf("It is not known yet whether %q was moved. That is found out as soon as possible. Until then, look for it %s.", shown(u.Source), u.whereToLook())
	}
	if u.item == 0 {
		return fmt.Sprintf("The small file %q, by which the transfer knew its target folder, may still be there. It is deleted as soon as that is possible.", shown(u.Target))
	}
	if u.receipt != nil {
		return fmt.Sprintf("The copy of %q is complete, but does not have its name at the target yet. It gets it as soon as that is possible.", shown(u.from()))
	}
	if u.Half != nil && u.Half.Parts != "" {
		return fmt.Sprintf("The parts of an unfinished copy of %q may still be in the bucket, where no list of files shows them. They are deleted as soon as that is possible.", shown(u.from()))
	}
	return fmt.Sprintf("An unfinished copy of %q may still be at the target, with %q in its name. It is deleted as soon as that is possible.", shown(u.from()), u.Item)
}

// has reports whether a query finds anything.
func has(tx *sql.Tx, query string, args ...any) (found bool, err error) {
	err = tx.QueryRow("SELECT EXISTS ("+query+")", args...).Scan(&found)
	return found, err
}

func (s *Service) view(t transfer, scanned bool) wire.Transfer {
	v := wire.Transfer{
		ID: t.id, Operation: t.operation, Name: t.name, Origin: t.origin,
		State: wire.TransferState(t.state), Scanned: scanned, Files: t.files,
		Warnings: t.warnings, CreatedAt: t.createdAt, FinishedAt: t.finishedAt, SpeedLimit: t.speedLimit,
	}
	if t.target.Connection != "" {
		v.Target, v.OnConflict = new(t.askedTarget()), t.onConflict
	}
	if t.copies() { // the others send no bytes
		v.Bytes = t.bytes
	}
	// The size of some files is only known when they are done.
	v.Bytes.Done = min(v.Bytes.Done, v.Bytes.Total)
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.state != active {
		return v
	}
	m := s.memory[t.n]
	if m != nil {
		v.Reason = m.waiting
	}
	if g := s.gates[database]; g != nil && v.Reason == nil {
		v.Reason = g.reason // if the list cannot be read, the scheduler explains nothing
	}
	if v.Reason != nil {
		v.State = wire.TransferWaiting
	}
	if m == nil || v.Reason != nil {
		return v
	}
	v.Speed, v.Erased = m.meter.speed(time.Now()), m.gone
	if v.Speed > 0 && scanned {
		eta := int64(math.Ceil(float64(v.Bytes.Total-v.Bytes.Done) / float64(v.Speed)))
		v.ETA = &eta
	}
	return v
}

// Items returns one page of the files of a transfer. An empty state means all, and an empty
// cursor the first page.
func (s *Service) Items(ctx context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	// An original has a line only if it has a problem. Until then, the one of its copy says everything.
	return s.page(ctx, id, "shown AND state <> 'unchanged' AND (place >= 0 OR state = 'failed')", state, cursor)
}

// Chosen returns one page of what the user has chosen, with the names that it has got. The folders are there too, which
// Items leaves out.
func (s *Service) Chosen(ctx context.Context, id, cursor string) (wire.TransferItems, error) {
	// Three states are only for the queue. A folder that was read only in part has failed too, but it was made.
	return s.page(ctx, id, "place = 0 AND parent = 0 AND state NOT IN ('scan', 'make', 'unchanged') AND (state <> 'failed' OR kind <> 'folder' OR error = problem)", "", cursor)
}

func (s *Service) page(ctx context.Context, id, which string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	page := wire.TransferItems{Items: []wire.TransferItem{}}
	var after int64
	if cursor != "" {
		var err error
		if after, err = strconv.ParseInt(cursor, 10, 64); err != nil {
			return page, wire.Errorf(wire.CodeBadRequest, "this cursor is not from an earlier page").WithField("cursor")
		}
	}
	// Two states are not in the database. Whether an upload has reached its verification is
	// known only while it runs, and the files of a cancelled transfer are those that are still
	// queued.
	stored := string(state)
	switch state {
	case "", wire.ItemQueued, wire.ItemCopying, wire.ItemCommitting, wire.ItemDone, wire.ItemSkipped, wire.ItemFailed:
	case wire.ItemVerifying, wire.ItemMoving, wire.ItemErasing:
		stored = copying
	case wire.ItemCancelled:
		stored = queued
	default:
		return page, wire.Errorf(wire.CodeBadRequest, "there is no item state %q", state).WithField("state")
	}

	var t transfer
	var rows []item
	trashed := map[int64]string{} // by the number of the item
	var waiting map[int64]int64   // see halves
	var chosen []wire.Location    // if the steps of a move have other places than the user
	before := map[int64]int{}     // how many items of the transfer come before one, for that
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		t, err = scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return errUnknown(id)
		}
		if err != nil {
			return err
		}
		if stored == queued && (state == wire.ItemCancelled) != (t.state == cancelled) {
			return nil
		}
		query := "SELECT " + itemColumns + " FROM items WHERE transfer = ? AND n > ? AND " + which
		args := []any{t.n, after}
		if stored != "" {
			query += " AND state = ?"
			args = append(args, stored)
		}
		rows, err = list(tx, scanItem, query+" ORDER BY n LIMIT ?", append(args, pageSize+1)...)
		if err == nil {
			waiting, err = halves(tx, t.n)
		}
		if err == nil && t.asked != nil {
			if chosen, err = t.sources(tx); err == nil { // each of them has one item, in the same order
				_, err = list(tx, func(row scanner) (n int64, err error) {
					err = row.Scan(&n)
					before[n] = len(before)
					return n, err
				}, "SELECT n FROM items WHERE transfer = ? ORDER BY n", t.n)
			}
		}
		if err != nil || len(rows) == 0 || t.operation != wire.OperationDelete && !t.takesAway() && !t.isVolume() {
			return err
		}
		_, err = list(tx, func(row scanner) (n int64, err error) {
			var place string
			err = row.Scan(&n, &place)
			trashed[n] = place
			return n, err
		}, "SELECT item, iif(way = 'versions', path, place) FROM trash WHERE transfer = ? AND upload = 0 AND replaced = 0 AND item BETWEEN ? AND ?", t.n, rows[0].n, rows[len(rows)-1].n)
		return err
	})
	if err != nil {
		return page, err
	}
	if len(rows) > pageSize {
		rows = rows[:pageSize]
		next := strconv.FormatInt(rows[pageSize-1].n, 10)
		page.Next = &next
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range rows {
		v := s.viewItem(t, it)
		if at := waiting[it.n]; at > 0 && v.ResumedAt == nil && (it.state == queued || it.state == copying && v.Bytes == 0) {
			v.Bytes, v.ResumedAt = at, &at
		}
		if i := before[it.n]; i < len(chosen) {
			_, name := split(it.targetPath)
			v.Source, v.Target = chosen[i], &wire.Location{Connection: t.asked.Connection, Path: join(t.asked.Path, name)}
		}
		switch place := trashed[it.n]; {
		case place != "":
			v.Trashed = &wire.Location{Connection: it.source.Connection, Path: place}
		case it.seen.Trashed && v.Error != nil: // somebody has put it back since, or has deleted it for good
			v.Error = new(*v.Error)
			v.Error.Message += " (it is not in the trash any more)"
		}
		if state == "" || v.State == state {
			page.Items = append(page.Items, v)
		}
	}
	return page, nil
}

func (s *Service) viewItem(t transfer, it item) wire.TransferItem {
	v := wire.TransferItem{
		ID: "i_" + strconv.FormatInt(it.n, 10), Kind: shownKind(it.kind), Source: it.source,
		State: wire.ItemState(it.state), Size: it.size, Verified: it.verified, Error: it.reason, Attempts: it.attempts,
	}
	if it.how != toTrash && it.how != toErase {
		v.Target = new(it.goal(t))
	}
	if it.seen.Hidden != "" {
		v.Source.Path = it.seen.Hidden
	}
	if it.source.Connection == wire.SpoolID { // nobody else knows that
		v.Source = it.goal(t)
	}
	if it.kind == tree && it.verified != onServer {
		v.Size = nil // that of the original of a move is known, but no other folder has one
	}
	switch it.state {
	case committing, done:
		if it.size != nil && it.how == byCopy {
			v.Bytes = *it.size
		}
	case queued:
		if t.state == cancelled {
			v.State, v.Error = wire.ItemCancelled, it.lastError() // it waits for nothing any more
		}
	case copying:
		if it.how == toErase {
			v.State = wire.ItemErasing
			break
		}
		if it.how != byCopy {
			v.State = wire.ItemMoving
			break
		}
		for r := range s.runs {
			if r.item == it.n && r.state != "" {
				v.State, v.Bytes = r.state, r.bytes
				if r.from > 0 {
					v.ResumedAt = new(r.from)
				}
			}
		}
	}
	return v
}

// update runs statements for one transfer. An error of the function changes nothing.
func (s *Service) update(ctx context.Context, id string, statements func(tx *sql.Tx, t transfer) ([]statement, error)) error {
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return errUnknown(id)
		}
		if err != nil {
			return err
		}
		all, err := statements(tx, t)
		if err != nil {
			return err
		}
		return exec(tx, all...)
	})
	if err != nil {
		return err
	}
	s.changed(id)
	s.nudge()
	return nil
}

// change is update with fixed statements, and returns the transfer as it is afterwards.
func (s *Service) change(ctx context.Context, id string, statements ...statement) (wire.Transfer, error) {
	if err := s.update(ctx, id, func(*sql.Tx, transfer) ([]statement, error) { return statements, nil }); err != nil {
		return wire.Transfer{}, err
	}
	return s.Get(ctx, id)
}

// Pause stops a transfer until Resume. A file that is being copied begins again then.
func (s *Service) Pause(ctx context.Context, id string) (wire.Transfer, error) {
	// This and Resume together are the answer to errEmptied.
	s.mu.Lock()
	g := s.gates[id]
	answers := g != nil && g.emptied
	s.mu.Unlock()
	return s.halt(ctx, id, sqlf("UPDATE transfers SET state = 'paused', emptied = iif(? AND emptied = 0, 1, emptied) WHERE id = ? AND state = 'active'", answers, id))
}

// Cancel ends a transfer. Files that are done stay; what an unfinished upload has left at
// the target is deleted soon after. What has been moved or deleted so far stays at its new place, and
// what is deleted for good is gone.
func (s *Service) Cancel(ctx context.Context, id string) (wire.Transfer, error) {
	t, err := s.halt(ctx, id, sqlf("UPDATE transfers SET state = 'cancelled', finished_at = ? WHERE id = ? AND state IN ('active', 'paused')",
		time.Now().UnixMilli(), id),
		sqlf("DELETE FROM items WHERE state = 'unchanged' AND transfer = (SELECT n FROM transfers WHERE id = ? AND state = 'cancelled')", id)) // see finish
	if err == nil { // what is still open does not wait for the target any more
		s.mu.Lock()
		delete(s.gates, id)
		maps.DeleteFunc(s.tooLarge, func(_ int64, n need) bool { return n.transfer == id })
		s.nudge()
		s.mu.Unlock()
	}
	return t, err
}

func errNoSpeed() *wire.Error {
	return wire.Errorf(wire.CodeBadRequest, "the server does this by itself, so there is no speed to limit")
}

// SetSpeed gives a copy a limit of its own, for what it reads and for what it sends, or takes it away with 0. It holds at once.
func (s *Service) SetSpeed(ctx context.Context, id string, limit int64) (wire.Transfer, error) {
	err := s.update(ctx, id, func(_ *sql.Tx, t transfer) ([]statement, error) {
		switch {
		case t.isVolume():
			return nil, errOfPrograms(t.volume, t.name)
		case !t.copies():
			return nil, errNoSpeed()
		case t.state == finished || t.state == cancelled:
			return nil, wire.Errorf(wire.CodeChanged, "this transfer has ended")
		}
		return []statement{sqlf("UPDATE transfers SET speed_limit = ? WHERE n = ?", limit, t.n)}, nil
	})
	if err != nil {
		return wire.Transfer{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) halt(ctx context.Context, id string, changes ...statement) (wire.Transfer, error) {
	if t, err := s.Get(ctx, id); err != nil {
		return t, err
	} else if t.Volume != nil {
		return wire.Transfer{}, errOfPrograms(t.Volume.ID, t.Volume.Name)
	}
	// The first time, so that the change does not wait until the planner has written a large
	// folder. The second time for steps that have begun in between; later ones see the change.
	s.interrupt(id)
	defer s.interrupt(id)
	return s.change(ctx, id, changes...)
}

// interrupt stops the steps of a transfer that can begin again without a loss.
func (s *Service) interrupt(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.runs {
		if r.id == id && (r.kind != settling || r.looks) {
			r.cancel()
		}
	}
}

// Resume goes on with a paused transfer. If the transfer waits, it tries again at once.
func (s *Service) Resume(ctx context.Context, id string) (wire.Transfer, error) {
	return s.goOn(ctx, id, nil, sqlf("UPDATE transfers SET state = 'active' WHERE id = ? AND state = 'paused'", id))
}

// Retry puts the failed items back into the queue. A folder is read again, and what was not
// known of it is added.
func (s *Service) Retry(ctx context.Context, id string) (wire.Transfer, error) {
	check := func(tx *sql.Tx, t transfer) error {
		if t.state == cancelled {
			return nil
		}
		hasFailed, err := has(tx, "SELECT 1 FROM items INDEXED BY items_by_state WHERE transfer = ? AND state = 'failed'", t.n)
		if err != nil || !hasFailed {
			return err
		}
		// An original that has only stayed because of its files goes as soon as those are copied, and not before.
		canHelp, err := has(tx, "SELECT 1 FROM items WHERE transfer = ? AND "+failedAgain+" AND NOT (place = -1 AND coalesce(error ->> '$.code', '') = 'not_copied')", t.n)
		if err != nil {
			return err
		}
		isDamaged, err := has(tx, "SELECT 1 FROM items WHERE transfer = ? AND state = 'failed' AND how = 'copy' AND NOT "+failedAgain, t.n)
		if err != nil {
			return err
		}
		if !canHelp && isDamaged {
			return wire.Errorf(wire.CodeChanged, "another try would leave what has failed as it is, because something has its name at the target; look at that, delete it if it is no good, and copy the file again")
		}
		// Another transfer can have been made for the same things meanwhile. What has failed inside of
		// a folder counts with the folder.
		again, err := t.chosenAgain(tx)
		if err != nil {
			return err
		}
		if t.takesAway() {
			canTry, err := has(tx, "SELECT 1 FROM items AS original WHERE transfer = ? AND "+failedAgain+" AND NOT (place = -1 AND "+isSettled+")", t.n)
			if err != nil {
				return err
			}
			if !canTry { // it is in the trash, and another try would change nothing there
				it, err := scanItem(tx.QueryRow("SELECT "+itemColumns+" FROM items INDEXED BY items_by_state WHERE transfer = ? AND state = 'failed' ORDER BY n LIMIT 1", t.n))
				if err != nil {
					return err
				}
				return wire.Errorf(wire.CodeChanged, "somebody has to look at what has failed first: %s", it.reason.Message)
			}
		}
		if len(again) == 0 && t.operation == wire.OperationErase {
			return wire.Errorf(wire.CodeChanged, "somebody has to look at what has failed first, so nothing was deleted; look at the trash, and choose it there again")
		}
		rows, err := findAgain(tx, again)
		if err != nil {
			return err
		}
		if t.operation == wire.OperationRestore {
			if err := refuseTooEarly(tx, rows); err != nil {
				return err
			}
		}
		q := request{transfer: t, items: again, of: s.covering()}
		q.use()
		if err := q.refuse(tx); err != nil {
			return err
		}
		chosen := chosenBy{}
		for i, e := range rows { // as long as another transfer works there, only that one counts
			if again[i].how == toErase && e.n != 0 {
				if err := again[i].isStillChosen(tx, t, e, chosen); err != nil {
					return err
				}
			}
		}
		q.items = slices.DeleteFunc(q.items, func(it item) bool { return it.state != failed })
		return exec(tx, append(q.takesAlong(), askedFor(t.n, " AND "+failedAgain))...)
	}
	err := s.mayGo(ctx, func(tx *sql.Tx) (q request, err error) {
		q.transfer, err = scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) || err == nil && (q.state == cancelled || q.isVolume()) {
			return request{}, nil // goOn says why not
		}
		if err == nil {
			q.items, err = q.chosenAgain(tx)
		}
		return q, err
	})
	if err != nil {
		return wire.Transfer{}, err
	}
	return s.goOn(ctx, id, check,
		// If something is to be copied again, all originals wait for that.
		sqlf(waitAgain, id, id),
		// In a move to another connection, everything that has failed below a chosen thing was found. So a folder is only
		// missing at the target. An original that is certainly in the trash needs no other try.
		sqlf(`UPDATE items AS original SET state = CASE
				WHEN place = -1 THEN 'waits'
				WHEN kind = 'file' OR how <> 'copy' THEN 'queued'
				WHEN kind = 'folder' AND EXISTS (SELECT 1 FROM items AS other WHERE other.transfer = original.transfer AND other.place = -1) THEN 'make'
				ELSE 'scan' END, attempts = 0, renames = 0, not_before = 0, starts = 0, error = NULL, problem = NULL,
				seen = iif(place = -1, nullif(json_remove(seen, '$.trashed'), '{}'), seen)
			WHERE `+failedAgain+` AND transfer = (SELECT n FROM transfers WHERE id = ? AND state <> 'cancelled') AND NOT (place = -1 AND `+isSettled+`)`, id),
		sqlf(`UPDATE transfers SET state = 'active', finished_at = NULL WHERE id = ? AND state = 'finished'
			AND (EXISTS (SELECT 1 FROM items WHERE transfer = transfers.n AND state IN ('scan', 'make', 'queued')) OR EXISTS (`+readyOriginals+` = transfers.n))`, id))
}

// chosenAgain returns the items of what the user has chosen as far as another try is about them.
func (t transfer) chosenAgain(tx *sql.Tx) ([]item, error) {
	which := "(" + failedAgain + " OR how = 'copy' AND kind = 'folder')"
	if t.takesAway() {
		// All that it still wants to take away, also if its copy is good.
		which = "state <> 'skipped' AND n NOT IN (SELECT parent FROM items AS original WHERE transfer = ?1 AND place = -1 AND (state = 'done' OR " + isSettled + "))"
	}
	return list(tx, scanItem, "SELECT "+itemColumns+" FROM items WHERE transfer = ?1 AND place = 0 AND parent = 0 AND "+which, t.n)
}

// failedAgain are the items that another try is for. If something in the trash is not what the user has chosen to delete
// for good, he has to look at it and choose it again: another try of the transfer does not say that he has. If the server
// has damaged a copy under its name, a try that replaces nothing would leave that there as a file that exists already, and an
// update could take it for unchanged. Then nothing would have failed any more.
const failedAgain = `(state = 'failed' AND NOT (coalesce(error ->> '$.code', '') = 'changed' AND (how = 'erase' OR how = 'copy' AND
	(SELECT on_conflict FROM transfers WHERE transfers.n = transfer) IN ('skip', 'update'))))`

// waitAgain puts the originals back with which nobody has begun, if something else is copied again before. It looks for
// that only once: a transfer can have thousands of originals and of files, and everybody else waits for the database.
const waitAgain = `UPDATE items SET state = 'waits' WHERE place = -1 AND state = 'queued' AND transfer = (SELECT n FROM transfers WHERE id = ? AND state <> 'cancelled')
	AND transfer IN (SELECT transfer FROM items INDEXED BY items_by_state WHERE transfer = (SELECT n FROM transfers WHERE id = ?) AND state = 'failed' AND place >= 0)`

// isSettled is true for an original in the trash that somebody has looked at there. The rest is up to the user. If only a
// part of an earlier try is there, see goesOn, the original can still go.
const isSettled = `coalesce(original.seen ->> '$.trashed', 0) AND coalesce(original.seen ->> '$.tried', '') = '' AND EXISTS (SELECT 1 FROM trash WHERE trash.transfer = original.transfer AND trash.item = original.n AND trash.upload = 0)`

// askedFor writes a transfer down as the last one that was asked to bring back what is in the trash, or to
// delete it for good. Its items can be limited to some of them.
func askedFor(transfer int64, some string) statement {
	return sqlf("UPDATE trash SET restore = ?, problem = "+lastingProblem+" WHERE n IN (SELECT trash FROM items WHERE transfer = ?"+some+")", transfer, transfer)
}

// chosenBy has the entries that some erases were asked for, by the numbers of the transfers.
type chosenBy map[int64]map[int64]bool

// has reports whether an erase was asked for an entry. It reads the items of each transfer only once.
func (c chosenBy) has(tx *sql.Tx, transfer, entry int64) (bool, error) {
	if c[transfer] == nil {
		entries, err := list(tx, scanNumber, "SELECT trash FROM items WHERE transfer = ? AND how = 'erase'", transfer)
		if err != nil {
			return false, err
		}
		c[transfer] = make(map[int64]bool, len(entries))
		for _, n := range entries {
			c[transfer][n] = true
		}
	}
	return c[transfer][entry], nil
}

// isStillChosen returns an error if another try of an erase would delete something that nobody has chosen for this
// transfer. The entry can have what another erase has found at its place since, and other things can be inside of it.
func (it item) isStillChosen(tx *sql.Tx, t transfer, e trashRow, chosen chosenBy) error {
	isSame := e.news == nil || t.n > e.newsAfter // and not the times, because somebody can set the clock back
	if e.erased == 0 {                           // otherwise there is nothing to compare any more
		isOpen := e.movedTo != nil && e.news == nil && e.problem != nil && e.problem.Code == wire.CodeChanged // nobody has compared the original
		isSame = isSame && !isOpen && e.forgotten == ""
	}
	// Something else has another kind. But the list can have had a link as a folder, see isLink, and of an unknown thing nobody
	// can say more.
	isSame = isSame && (it.kind == e.kind || it.kind == unknown || it.kind == tree && e.kind == string(wire.Link))
	if e.kind == file || it.kind == file {
		isSame = isSame && it.kind == e.kind && it.size != nil == (e.size != nil) && (it.size == nil || *it.size == *e.size) &&
			it.mtime != nil == (e.mtime != nil) && (it.mtime == nil || isSameTime(*it.mtime, *e.mtime))
	}
	if !isSame && (e.movedTo != nil || e.forgotten != "") { // see lastingProblem and keepAround
		return wire.Errorf(wire.CodeChanged, "somebody has to look at %q before it goes for good, so nothing was deleted; look at the trash, and choose it there again", shown(e.was()))
	}
	if !isSame {
		return wire.Errorf(wire.CodeChanged, "something else is in the place of %q since it was chosen, so nothing was deleted; look at the trash, and choose it there again", shown(e.was()))
	}
	goesAlong, args := goesWith(e.at())
	others, err := list(tx, scanNumber, "SELECT DISTINCT restore FROM trash WHERE "+goesAlong+" AND restore <> ?", append(args, t.n)...) // see takesAlong
	if err != nil {
		return err
	}
	for _, other := range others {
		// What goes along was seen as well if a later erase was asked for the same thing.
		isSeen, err := chosen.has(tx, other, e.n)
		if err != nil {
			return err
		}
		if !isSeen {
			return wire.Errorf(wire.CodeChanged, "by now, other things that were deleted would go with %q than when it was chosen, so nothing was deleted; look at the trash, and choose it there again", shown(e.was()))
		}
	}
	return nil
}

// findAgain brings the places of what some items of a transfer have in the trash up to date, and returns the entries.
// The places change with the folders above them.
func findAgain(tx *sql.Tx, items []item) ([]trashRow, error) {
	rows := make([]trashRow, len(items))
	for i, it := range items {
		if it.trash == 0 {
			continue
		}
		var err error
		if rows[i], err = trashByNumber(tx, it.trash); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	inside, err := holds(tx, rows)
	if err != nil {
		return nil, err
	}
	for i, e := range rows {
		it, holds, target := &items[i], int64(0), e.path
		switch {
		case e.n == 0:
			continue // if it is gone, that turns out later
		case it.how == toErase:
			holds, target = inside[e.at()], above(e.at()).Path
		case it.seen.Tried != "":
			// The last try can have got there, also if that is another name.
			if err := tx.QueryRow("SELECT target FROM doubts WHERE id = ?", it.seen.Tried).Scan(&target); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if isInTrash(target) { // but what it got there was deleted since, see triedGoal
				target = e.path
			}
		}
		if it.source.Path == e.place && it.targetPath == target && it.inside == holds {
			continue
		}
		it.source.Path, it.targetPath, it.inside = e.place, target, holds
		if err := exec(tx, sqlf("UPDATE items SET source_path = ?, target_path = ?, inside = ? WHERE n = ?", e.place, target, it.inside, it.n)); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// goOn changes a transfer whose user wants to see something happen now, if check does not refuse that.
// So its pauses end, and its connections are tried again, whether or not it has worked with them since
// the start.
func (s *Service) goOn(ctx context.Context, id string, check func(*sql.Tx, transfer) error, changes ...statement) (wire.Transfer, error) {
	err := s.update(ctx, id, func(tx *sql.Tx, t transfer) ([]statement, error) {
		if t.isVolume() {
			return nil, errOfPrograms(t.volume, t.name)
		}
		needed, err := s.neededBy(tx, t)
		if err != nil {
			return nil, err
		}
		if check != nil {
			if err := check(tx, t); err != nil {
				return nil, err
			}
		}
		if t.state != cancelled {
			// Before anybody can see the change, as in add.
			s.lookFirst(t.n)
			s.mu.Lock()
			defer s.mu.Unlock()
			s.recheck(append(withStore(needed), database, t.id)...)
		}
		return append(changes, sqlf("UPDATE items SET not_before = 0 WHERE transfer = ? AND state IN ('scan', 'make', 'queued') AND not_before > 0", t.n),
			sqlf("UPDATE uploads SET not_before = 0 WHERE transfer = ? AND not_before > 0", t.n)), nil
	})
	if err != nil {
		return wire.Transfer{}, err
	}
	return s.Get(ctx, id)
}

// Remove takes a transfer that has ended from the list. It touches no file, except for what
// an unfinished upload has left. What it has put into the trash can still be brought back from there.
func (s *Service) Remove(ctx context.Context, id string) error {
	s.mu.Lock()
	g := s.gates[id] // which is about the target folder, see waitForTarget
	isLost := g != nil && g.reason != nil && g.reason.Code == wire.CodePathNotFound
	s.mu.Unlock()
	return s.update(ctx, id, func(tx *sql.Tx, t transfer) ([]statement, error) {
		switch {
		case t.state == finished || t.state == cancelled:
		case t.isVolume(): // nobody can cancel that
			return nil, wire.Errorf(wire.CodeInUse, "this has not ended: programs still work in %s, or something that they have saved there was not sent yet", folderNamed(t.volume, t.name))
		default:
			return nil, wire.Errorf(wire.CodeInUse, "the transfer has not ended; cancel it first")
		}
		if err := s.leaveReplacements(tx, t, isLost); err != nil {
			return nil, err
		}
		if t.mount.String != "" {
			// Only the transfer knows the disk of its target. Without it, something that has gone below
			// that disk would stay there.
			isOpen, err := has(tx, "SELECT 1 FROM uploads WHERE transfer = ? AND step = 'move'", t.n)
			if err != nil {
				return nil, err
			}
			if isOpen {
				return nil, wire.Errorf(wire.CodeInUse, "it is not known yet whether everything has arrived; the disk at %q may not be mounted", t.mount.String)
			}
		}
		return []statement{
			sqlf("DELETE FROM items WHERE transfer = ?", t.n),
			sqlf("DELETE FROM sources WHERE transfer = ?", t.n),
			sqlf("DELETE FROM transfers WHERE n = ?", t.n),
		}, nil
	})
}

// Unfinished says what the queue still has to do at a connection, as a text for the user, or "" if that is
// nothing. The transfer can have been cancelled or removed. What nobody could find again without the queue
// comes first, and a marker last.
func (s *Service) Unfinished(ctx context.Context, connection string) (what string, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		u, err := scanUpload(tx.QueryRow("SELECT "+uploadColumns+` FROM uploads WHERE target_connection = ?
			ORDER BY step = 'copy' AND n NOT IN (SELECT upload FROM trash WHERE upload <> 0), item = 0, n LIMIT 1`, connection))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			what, err = s.pendingIn(tx, u)
		}
		return err
	})
	return what, err
}
