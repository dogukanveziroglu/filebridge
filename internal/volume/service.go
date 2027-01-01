package volume

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Config is what a Service needs.
type Config struct {
	DB     *state.DB
	Files  Files
	Gates  Gates
	Front  Front
	Logger *slog.Logger
	Folder string                                        // in which places are made if the user names none
	Mounts string                                        // the file mounts.json, see FreeDead
	Left   map[string]Leftover                           // by volume, see CleanUp
	Shown  func(name string) string                      // see NewView; internal/rcl has it
	Listed func(name string) string                      // the opposite of Shown, as far as there is one
	Label  func(connection string) (string, error)       // of a connection, for the name of a volume
	MayUse func(ctx context.Context, place string) error // refuses a place of the engine
	// Shows returns not_found if there is certainly no such connection, bad_request if its files are on this computer already, and the
	// folders of this computer on which it is built, if it is a lens on some.
	Shows func(at wire.Location) (onDisk []string, err error)
	// Locked returns why nobody can use a connection, or nil. It asks nobody for the key of the store.
	Locked func() error
	// Paused returns the reason while everything is paused, or nil. Gates.Watch tells a change of it too. It can be nil.
	Paused func() *wire.ErrorPayload
	// Writing is nil as long as every volume is read-only.
	Writing *Writing

	placeLimit, firstAnswer, closedFor time.Duration // tests change them, and also the next ones
	pauses                             []time.Duration
}

const (
	// mostWarnings is how many different ones a volume keeps.
	mostWarnings = 20
	// goneLimit is how long the system may need until its table does not have a mount any more.
	goneLimit = 10 * time.Second
	// firstAnswer is how long a mount that is done waits for the first answer of the server.
	firstAnswer = time.Second
	// closedFor is how long a folder stays closed after an unmount, before something is mounted there again. While that is done, a name in it
	// is "not there" for a moment. A mirror that knows the names from the last mount would delete its copies of them. In this time it meets
	// the closed folder, which is an error, and then it deletes nothing.
	closedFor = 500 * time.Millisecond
)

// startPauses are those between the tries to bring a volume back at the start of the engine, as long as the disk with its place does not
// answer in time.
var startPauses = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

var errClosing = wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")

// Service has the volumes of an engine. Its errors are wire.Errors, not_found for an unknown id. It implements api.Volumes.
type Service struct {
	cfg    Config
	common *Common
	unsent *Unsent
	fronts fronts
	// placing is held while a volume gets a name and a place, so that no two get the same.
	placing chan struct{}

	running context.Context // ends with Close
	stop    context.CancelFunc
	working sync.WaitGroup // mounts, and what has to be written down after one has gone

	mu        sync.Mutex
	volumes   map[string]*volume
	tops      map[wire.Location]int // how many fronts show a folder of a server, see topsOf
	listeners []*listener
	isClosed  bool
	isFull    bool // the spool could take nothing when somebody last looked, for the events
}

// volume is one of them, as the engine knows it. The lock of the service guards it, but the id, the connection, the path and turn never
// change.
type volume struct {
	row
	// turn is held while somebody mounts, unmounts, changes or removes it. It has room for one.
	turn chan struct{}

	state    wire.VolumeState // never waiting, see view
	reason   *wire.ErrorPayload
	warnings []string
	space    *wire.Space
	live     *live     // while it is in the file system
	question *question // the last one that the engine has asked its server by itself, see asks
	left     time.Time // when it was last unmounted
	coming   string    // the place at which it is just being mounted
	silent   time.Time // when the disk with its place has last given no answer, see realPlace
	// isMissed says that it was to come back with the engine, and did not. The user has to hear of it, because nobody has asked for it.
	isMissed bool
	leftover Leftover // until that is away
}

// question is one of the engine itself about a volume that is mounted.
type question struct {
	done   chan struct{} // closed when it has an answer, or the gate knows why there is none
	locked error         // why nobody could be asked
}

// live is a volume that is in the file system.
type live struct {
	mounted  Mounted
	mountErr error // the mount failed and the system may still have it
	keep     func()
	isWanted bool          // that it goes
	going    int           // the unmounts that have not failed
	gone     chan struct{} // closed when that is also written down
	once     sync.Once
}

// Open mounts in the background what was mounted at the crash, and what shall be there at each start.
func Open(ctx context.Context, cfg Config) (*Service, error) {
	rows, err := readRows(ctx, cfg.DB, "")
	if err != nil {
		return nil, fmt.Errorf("cannot open the list of volumes: %w", err)
	}
	cfg.placeLimit, cfg.firstAnswer, cfg.closedFor = cmp.Or(cfg.placeLimit, placeLimit), cmp.Or(cfg.firstAnswer, firstAnswer), cmp.Or(cfg.closedFor, closedFor)
	s := &Service{cfg: cfg, fronts: fronts{path: cfg.Mounts}, placing: make(chan struct{}, 1), volumes: map[string]*volume{}, tops: map[wire.Location]int{}}
	s.common = NewCommon(topped{cfg.Files, s}, cfg.Gates)
	s.unsent = &Unsent{service: s, fills: make(chan struct{}, 1)}
	if cfg.Writing != nil {
		with := *cfg.Writing
		with.DB, with.Listed = cfg.DB, cfg.Listed
		s.cfg.Writing = &with
		w := s.common.writing(&with) // also without a volume, because the queue sends what is left
		w.hears(func(numbers ...int64) {
			s.unsent.Heard(numbers...)
			s.roomChanged()
		})
		s.unsent.told = w.told
		var left []wire.Location // by a crash, and what programs have seen there went with it
		for _, r := range rows {
			if r.mounted {
				left = append(left, r.at())
			}
		}
		if isFromAnotherBoot(cfg.Mounts) {
			left = nil // these programs have ended too
		}
		if err := w.hasNotSeen(left...); err != nil {
			cfg.Logger.Warn("cannot write down in which folders nobody knows what programs have opened", "error", err)
		}
	}
	s.running, s.stop = context.WithCancel(context.Background())
	if err := s.fronts.begin(cfg.Left); err != nil {
		cfg.Logger.Warn("cannot write down which volumes are mounted", "error", err)
	}
	var coming, off []*volume
	for _, r := range rows {
		v := newVolume(r)
		v.leftover = cfg.Left[r.id]
		s.volumes[r.id] = v
		v.turn <- struct{}{}
		if r.mounted || r.atStart {
			v.state = wire.VolumeStarting
			coming = append(coming, v)
		} else {
			off = append(off, v)
		}
	}
	for _, v := range off { // only now, because each of them looks at all volumes
		r := v.row
		s.working.Go(func() {
			defer v.free() // or it could close the folder while the user mounts it
			_ = s.onDisk(r.place, func(ctx context.Context) error { s.protect(ctx, r); return nil })
		})
	}
	cfg.Gates.Watch(s.gatesChanged)
	if cfg.pauses == nil {
		cfg.pauses = startPauses
	}
	for _, v := range coming {
		s.working.Go(func() { s.comesBack(v, cfg.pauses) })
	}
	return s, nil
}

func newVolume(r row) *volume {
	return &volume{row: r, turn: make(chan struct{}, 1), state: wire.VolumeOff}
}

func (v *volume) free() { <-v.turn }

// Close takes everything away, and ends all reading.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	s.isClosed = true
	all := make([]*volume, 0, len(s.volumes))
	for _, v := range s.volumes {
		all = append(all, v)
	}
	s.mu.Unlock()
	ended := make(chan error, 1)
	go func() {
		// Where an unmount ends what programs have open, the front lets them close it first, and their writes must not be refused until then: some programs overlook
		// the error of a write.
		front, isLimited := s.cfg.Front.(Limited)
		isLater := isLimited && front.ClosesFiles()
		if !isLater {
			s.common.ending(ctx) // while programs can still reach their files
		}
		var together sync.WaitGroup
		left := make([]error, len(all))
		for i, v := range all {
			together.Go(func() {
				v.turn <- struct{}{} // a mount that is on its way sees that it is too late, and ends soon
				defer v.free()
				if err := s.unmount(ctx, v, true); err != nil {
					left[i] = err
					s.cfg.Logger.Error("cannot unmount a volume", "volume", v.id, "error", err)
				}
			})
		}
		together.Wait()
		if isLater {
			s.common.ending(ctx)
		}
		s.common.Close() // what a program still has open gets an error, and nobody waits any more
		err := errors.Join(left...)
		if err != nil {
			s.stop() // a failed unmount can leave follow waiting for ever
		}
		s.working.Wait()
		ended <- err
	}()
	defer s.stop()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
		return errors.New("some volumes did not go in time")
	}
}

// Changed forgets what is known of a connection and of all that are built on it, because the user has changed it. behind are those that need it.
func (s *Service) Changed(connection string, behind ...string) {
	s.common.Forget(append([]string{connection}, behind...)...)
	s.askAll()
}

// StoreOpened asks the servers that nobody could ask before.
func (s *Service) StoreOpened() {
	s.askAll()
	s.unsent.Heard() // what was not sent has waited for the store too
}

func (s *Service) askAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.volumes {
		if v.live != nil {
			s.asks(v)
			s.announce(v.id)
		}
	}
}

// Sleep refuses with true everything that needs a server, and returns when nobody waits any more. With false, all goes on.
func (s *Service) Sleep(isAsleep bool) { s.common.Sleep(isAsleep) }

// Warnings are about volumes that were to come back with the engine, and did not, and about what the last one has left behind.
func (s *Service) Warnings() (all []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.sorted() {
		if v.leftover.Warning != "" {
			all = append(all, v.leftover.Warning)
		}
		if v.isMissed && v.reason != nil {
			text := fmt.Sprintf("“%s” is not in %s: %s", v.name, v.place, v.reason.Message)
			if _, isDrive := driveOf(v.place); isDrive {
				text = fmt.Sprintf("“%s” did not come back as the drive %s. %s", v.name, v.place, v.reason.Message)
			}
			all = append(all, text)
		}
	}
	return all
}

// sorted returns the volumes by name. The caller holds the lock.
func (s *Service) sorted() []*volume {
	all := make([]*volume, 0, len(s.volumes))
	for _, v := range s.volumes {
		all = append(all, v)
	}
	slices.SortFunc(all, func(a, b *volume) int { return cmp.Compare(nameKey(a.name), nameKey(b.name)) })
	return all
}

// List returns all volumes, by name.
func (s *Service) List(context.Context) ([]wire.Volume, error) {
	s.mu.Lock()
	all := s.sorted()
	s.mu.Unlock()
	views := make([]wire.Volume, len(all))
	for i, v := range all {
		views[i] = s.view(v)
	}
	return views, nil
}

// Get returns one volume.
func (s *Service) Get(_ context.Context, id string) (wire.Volume, error) {
	v, err := s.find(id)
	if err != nil {
		return wire.Volume{}, err
	}
	return s.view(v), nil
}

func (s *Service) find(id string) (*volume, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.volumes[id]; v != nil {
		return v, nil
	}
	return nil, wire.Errorf(wire.CodeNotFound, "there is no %s with the id %q", s.thing(), id)
}

func (s *Service) nameOf(v *volume) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return v.name
}

// plain is a volume without what has to be looked up. The caller holds the lock.
func (v *volume) plain() wire.Volume {
	return wire.Volume{ID: v.id, Connection: v.connection, Path: v.path, Name: v.name, Place: v.place, ReadOnly: v.isReadOnly, AtStart: v.atStart,
		State: v.state, Reason: v.reason, Warnings: slices.Clone(v.warnings), Space: v.space, CreatedAt: v.createdAt}
}

// view is a volume as clients see it.
func (s *Service) view(v *volume) wire.Volume {
	s.mu.Lock()
	one, live, asked := v.plain(), v.live, v.question
	s.mu.Unlock()
	if live == nil || one.State != wire.VolumeOn {
		return one
	}
	if !one.ReadOnly && s.hasNoRoom() {
		one.Warnings = append(one.Warnings, noRoomText)
	}
	if live.mountErr != nil {
		// It is this computer that has not done it. remote_timeout would say that the server does not answer, and an error that no other try can end would
		// make the screens offer a check of the connection.
		one.State, one.Reason = wire.VolumeWaiting, reasonOf(live.mountErr)
		one.Reason.Code, one.Reason.Retryable = wire.CodeMountUnavailable, true
	} else if shut := s.cfg.Gates.Shut(v.at()); shut != nil {
		one.State, one.Reason = wire.VolumeWaiting, shut
	} else if isAnswered, locked := asked.result(); locked != nil {
		one.State, one.Reason = wire.VolumeWaiting, reasonOf(locked)
	} else if !isAnswered { // nobody knows yet whether programs can read there
		one.State = wire.VolumeWaiting
	}
	// Whoever gives a folder above it another name takes the mount along.
	if letters := s.letters(); letters != nil {
		one.NetworkPath = letters.OnNetwork(live.mounted)
	} else if places := live.mounted.Places(); len(places) > 0 && !slices.ContainsFunc(places, func(at string) bool { return SamePlace(at, one.Place) }) {
		one.Warnings = append(one.Warnings, fmt.Sprintf("The folder is at %s for now, because a folder above it was moved or has another name.", places[0]))
	}
	return one
}

// noRoomText is the warning for a volume in which programs could save. All that a program hears is that no space is left, and the disk can have
// some that the spool must not take.
var noRoomText = "Programs cannot save anything there at the moment, because filebridge has no room for it: " + spool.Limits + "."

// hasNoRoom reports whether the spool can take nothing at all, also if it lets go what programs have deleted.
func (s *Service) hasNoRoom() bool {
	if s.cfg.Writing == nil || !s.roomChanged() {
		return false
	}
	canGo := false
	err := s.cfg.DB.Read(s.running, func(tx *sql.Tx) (err error) {
		canGo, err = changes.HasDeleted(tx, s.cfg.Writing.Spool.Frees)
		return err
	})
	return err == nil && !canGo
}

// roomChanged reports whether the spool can take nothing, and tells the listeners if that was different before. It is called after each step
// of a change and whenever somebody looks at a volume.
func (s *Service) roomChanged() (isFull bool) {
	isFull = s.cfg.Writing.Spool.Room() == 0
	s.mu.Lock()
	defer s.mu.Unlock()
	if isFull == s.isFull {
		return isFull
	}
	s.isFull = isFull
	for _, v := range s.volumes {
		if !v.isReadOnly && v.state == wire.VolumeOn {
			s.announce(v.id)
		}
	}
	return isFull
}

// gatesChanged tells the listeners of the volumes that can wait for a server now, or go on.
func (s *Service) gatesChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.volumes {
		if v.state == wire.VolumeOn {
			s.announce(v.id)
		}
	}
}

// take waits until nobody else works with a volume. The caller has to free it.
func (s *Service) take(ctx context.Context, id string) (*volume, error) {
	v, err := s.find(id)
	if err != nil {
		return nil, err
	}
	select {
	case v.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, wire.Errorf(wire.CodeInUse, "“%s” is just being mounted or unmounted. Try again.", s.nameOf(v))
	}
	s.mu.Lock()
	isClosed, isThere := s.isClosed, s.volumes[id] == v
	s.mu.Unlock()
	switch {
	case isClosed:
		v.free()
		return nil, errClosing
	case !isThere:
		v.free()
		return s.find(id)
	}
	return v, nil
}

// place makes sure that names and places are given one after the other.
func (s *Service) place(ctx context.Context) (free func(), err error) {
	select {
	case s.placing <- struct{}{}:
	case <-ctx.Done():
		return nil, wire.Errorf(wire.CodeInUse, "another %s is just being made. Try again.", s.thing())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isClosed {
		<-s.placing
		return nil, errClosing
	}
	return func() { <-s.placing }, nil
}

// frontWrites returns why programs can save in no volume of this computer, or nil.
func (s *Service) frontWrites() error {
	if f, ok := s.cfg.Front.(Limited); ok {
		return wire.AboutField(f.MayWrite(), "read_only")
	}
	return nil
}

// mayWrite returns why no program can save anything at a place, or nil.
func (s *Service) mayWrite(at wire.Location) error {
	if err := s.frontWrites(); err != nil {
		return err
	}
	if s.cfg.Writing == nil {
		return wire.Errorf(wire.CodeCannotWrite, "programs can only read there").WithField("read_only")
	}
	return s.cfg.Writing.MayWrite(at)
}

// Create makes a volume that is off.
func (s *Service) Create(ctx context.Context, n wire.NewVolume) (wire.Volume, error) {
	free, err := s.place(ctx)
	if err != nil {
		return wire.Volume{}, err
	}
	defer free()
	r := row{id: newID(), connection: n.Connection, path: n.Path, isReadOnly: n.ReadOnly, atStart: n.AtStart, createdAt: time.Now().UTC().Truncate(time.Millisecond)}
	if s.cfg.Shows != nil {
		if _, err := s.cfg.Shows(r.at()); err != nil {
			return wire.Volume{}, err
		}
	}
	if !r.isReadOnly {
		if err := s.mayWrite(r.at()); err != nil {
			return wire.Volume{}, err
		}
	}
	if r.name, err = s.newName(n); err != nil {
		return wire.Volume{}, err
	}
	if r.place, r.isOurs, err = s.newPlace(ctx, n.Place, r.name, r.at(), nil); err != nil {
		return wire.Volume{}, err
	}
	// The row comes first: after a crash, the engine knows that the folder is its own.
	if err := s.save(r, true); err != nil {
		return wire.Volume{}, err
	}
	if err := s.makeOwn(r); err != nil {
		if err := s.forget(r.id); err != nil {
			s.cfg.Logger.Error("cannot forget a volume that has no folder", "volume", r.id, "error", err)
		}
		return wire.Volume{}, err
	}
	v := newVolume(r)
	s.mu.Lock()
	s.volumes[r.id] = v
	s.announce(r.id)
	s.mu.Unlock()
	return s.view(v), nil
}

// newName returns the name of a new volume. If the user gives none, it is that of the folder, or the label of the connection.
func (s *Service) newName(n wire.NewVolume) (string, error) {
	if strings.TrimSpace(n.Name) != "" {
		name, err := cleanName(n.Name)
		if err == nil {
			err = s.isFree(name, nil)
		}
		return name, err
	}
	name := n.Path[strings.LastIndex(n.Path, "/")+1:]
	if s.cfg.Shown != nil {
		name = s.cfg.Shown(name)
	}
	if name == "" && s.cfg.Label != nil {
		label, err := s.cfg.Label(n.Connection)
		if err != nil {
			return "", err
		}
		name = label
	}
	name = nameFor(name)
	chosen := name
	for number := 2; s.isFree(chosen, nil) != nil; number++ {
		chosen = fmt.Sprintf("%s %d", name, number)
	}
	return chosen, nil
}

func (s *Service) isFree(name string, except *volume) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.volumes {
		if other != except && nameKey(other.name) == nameKey(name) {
			return wire.Errorf(wire.CodeExists, "another %s has the name “%s” already", s.thing(), other.name).WithField("name")
		}
	}
	return nil
}

// newPlace checks a place that somebody has chosen, or chooses one if it is empty. isOurs says that the engine has to make the folder, or has
// once made it.
func (s *Service) newPlace(ctx context.Context, place, name string, at wire.Location, v *volume) (real string, isOurs bool, err error) {
	if s.letters() != nil {
		drive, err := s.newLetter(ctx, place, at, v)
		return drive, false, err
	}
	if place == "" {
		if s.cfg.Folder == "" {
			return "", false, badPlace("the system does not say where your home folder is, so choose a place")
		}
		place = filepath.Join(s.cfg.Folder, name)
	}
	var found string
	var ours bool
	closed := s.closedOthers(v)
	err = s.onDiskOf(place, func(ctx context.Context) (err error) {
		found, ours, err = s.checkPlace(ctx, place, at, v, closed)
		ours = ours || err == nil && s.isOwn(found, v)
		return err
	})
	if err != nil {
		return "", false, err
	}
	return found, ours, nil
}

// makeOwn makes the folder of a volume, if that is the work of the engine.
func (s *Service) makeOwn(r row) error {
	if !r.isOurs || s.isElsewhere(r.place) {
		return nil
	}
	return s.onDiskOf(r.place, func(ctx context.Context) error {
		if isClosed(r.place) {
			return nil // see isOwn
		}
		return s.makePlace(ctx, r.place)
	})
}

// removeOwn takes the folder of a volume away again. It never takes a file along. On a disk that does not answer, the folder stays: nobody has
// to keep a volume there because of that.
func (s *Service) removeOwn(r row) {
	if !r.isOurs || s.isElsewhere(r.place) {
		return
	}
	err := s.onDiskOf(r.place, func(context.Context) error {
		place, ok := s.folder(&r)
		if !ok || syscall.Rmdir(place) == nil { // not os.Remove, which would also take a file
			return nil
		}
		own, err := OpenOwn(place)
		if err != nil { // what is there does not belong to the engine
			if !errors.Is(err, fs.ErrNotExist) {
				s.cfg.Logger.Warn("the place of a volume stays as it is", "volume", r.id, "error", err)
			}
			return nil
		}
		defer own.Close()
		if info, err := own.Stat(); err == nil && info.Mode().Perm()&0o700 != 0o700 {
			_ = own.Chmod(0o700) // somebody has put something there, and has to get at it
		}
		return nil
	})
	if err != nil {
		s.cfg.Logger.Warn("the folder of a volume stays", "volume", r.id, "error", err)
	}
}

// Change gives a volume another name or place, or says whether it comes back at each start.
func (s *Service) Change(ctx context.Context, id string, c wire.VolumeChange) (wire.Volume, error) {
	v, err := s.take(ctx, id)
	if err != nil {
		return wire.Volume{}, err
	}
	defer v.free()
	free, err := s.place(ctx)
	if err != nil {
		return wire.Volume{}, err
	}
	defer free()
	s.mu.Lock()
	old, state := v.row, v.state
	s.mu.Unlock()
	r := old
	if c.AtStart != nil {
		r.atStart = *c.AtStart
	}
	if c.Name != nil {
		if r.name, err = cleanName(*c.Name); err != nil {
			return wire.Volume{}, err
		}
		if err := s.isFree(r.name, v); err != nil {
			return wire.Volume{}, err
		}
	}
	isMoved := c.Place != nil && *c.Place != old.place
	if c.ReadOnly != nil {
		r.isReadOnly = *c.ReadOnly
	}
	if old.isReadOnly && !r.isReadOnly {
		if err := s.frontWrites(); err != nil { // before anybody unmounts it for nothing
			return wire.Volume{}, err
		}
	}
	switch isOn := state != wire.VolumeOff; {
	case isOn && (r.name != old.name || isMoved):
		return wire.Volume{}, wire.Errorf(wire.CodeInUse, "“%s” has to be unmounted before it gets another name or place", old.name)
	case isOn && r.isReadOnly != old.isReadOnly:
		return wire.Volume{}, wire.Errorf(wire.CodeInUse, "“%s” has to be unmounted before programs can save there, or can only read", old.name)
	case old.isReadOnly && !r.isReadOnly:
		if err := s.mayWrite(old.at()); err != nil {
			return wire.Volume{}, err
		}
	}
	if isMoved {
		if r.place, r.isOurs, err = s.newPlace(ctx, *c.Place, r.name, old.at(), v); err != nil {
			return wire.Volume{}, err
		}
		if isMoved = r.place != old.place; !isMoved {
			r.isOurs = old.isOurs
		}
	}
	// After a crash between any two of these steps, the next mount makes the folder that is missing.
	if isMoved {
		if _, err := s.cleanUp(v); err != nil {
			return wire.Volume{}, err
		}
		s.removeOwn(old)
	}
	givenUp := old.atStart && !r.atStart && old.mounted && state == wire.VolumeOff // it did not come back after a crash, see Unmount
	r.mounted = old.mounted && !givenUp
	err = s.save(r, givenUp)
	if err == nil && isMoved {
		if err = s.makeOwn(r); err != nil {
			err = errors.Join(err, s.save(old, givenUp))
		}
	}
	if err != nil {
		if isMoved {
			_ = s.onDisk(old.place, func(ctx context.Context) error { s.protect(ctx, old); return nil })
		}
		return wire.Volume{}, err
	}
	s.mu.Lock()
	v.name, v.place, v.isOurs, v.isReadOnly, v.atStart = r.name, r.place, r.isOurs, r.isReadOnly, r.atStart
	if givenUp {
		v.mounted = false
	}
	if isMoved {
		v.reason, v.isMissed = nil, false // they are about the old place
	}
	if old.atStart && !r.atStart {
		v.isMissed = false // nobody waits for it any more, see triesAgain
	}
	s.announce(id)
	s.mu.Unlock()
	return s.view(v), nil
}

// Remove forgets a volume that is off. in_use with details.changes: something that programs have written there was not sent yet.
func (s *Service) Remove(ctx context.Context, id string) error {
	v, err := s.take(ctx, id)
	if err != nil {
		return err
	}
	defer v.free()
	s.mu.Lock()
	r, state := v.row, v.state
	s.mu.Unlock()
	if state != wire.VolumeOff {
		return wire.Errorf(wire.CodeInUse, "“%s” has to be unmounted first", r.name)
	}
	if err := s.unsent.mayGo(ctx, r.name, func(c changes.Change) bool { return c.Volume == r.id }); err != nil {
		return err
	}
	if _, err := s.cleanUp(v); err != nil { // afterwards, nobody would know of it any more
		return err
	}
	return s.remove(r)
}

// remove takes the folder away before the row, so that no folder stays that nobody knows of.
func (s *Service) remove(r row) error {
	s.removeOwn(r)
	if err := s.forget(r.id); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.volumes, r.id)
	s.announce(r.id)
	s.mu.Unlock()
	s.unsent.forgetKept(r.at())
	return nil
}

func (s *Service) forget(id string) error { return s.write("DELETE FROM volumes WHERE id = ?", id) }

// Of returns the volumes of a connection, for its deletion.
func (s *Service) Of(connection string) (volumes []wire.Volume, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.sorted() {
		if v.connection == connection {
			volumes = append(volumes, v.plain())
		}
	}
	return volumes, nil
}

// Forget takes the volumes of a connection off the list, after it was deleted.
func (s *Service) Forget(ctx context.Context, connection string) error {
	all, err := s.Of(connection)
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range all {
		err := s.Remove(ctx, v.ID)
		if wire.CodeOf(err) == wire.CodeInUse { // all were off, and the engine has just brought this one back, see triesAgain
			if _, err = s.Unmount(ctx, v.ID, true); err == nil {
				err = s.Remove(ctx, v.ID)
			}
		}
		if wire.CodeOf(err) != wire.CodeNotFound {
			errs = append(errs, err)
		}
	}
	s.unsent.forgetKept(wire.Location{Connection: connection}) // also what no volume shows, because a program still had it open when that went
	return errors.Join(errs...)
}
