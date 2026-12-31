package queue

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestVolumeModel has programs that work in two volumes, with the real core and the real queue. Both show the same place, or one shows a folder of
// the other. Each step is also done on a disk in memory, and afterwards programs must find in the volumes what that disk has. The server is slow,
// so that many steps come between two requests of a sending, a rename or a deletion. In some runs requests have no answer, the server is away for
// a while, somebody else saves files there, the engine ends or crashes, or the disk of this computer refuses something. At the end the server has what
// the disk has, its trash every version that it has ever had, and no version that a program has closed is lost.
//
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one. With -v, the test says which steps have met which
// requests at the same file.
func TestVolumeModel(t *testing.T) {
	t.Parallel()
	runVolumeModels(t, "")
}

// runVolumeModels is TestVolumeModel for volumes that show the server itself, or one of the connections that are built on it, see benchFor.
func runVolumeModels(t *testing.T, through string) {
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "24"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	met := &modelMoments{all: map[string]int{}}
	t.Cleanup(func() { met.logs(t) })
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { newVolumeModel(t, seed, met, through).run() })
		})
	}
}

// modelMoments counts what all runs together have met.
type modelMoments struct {
	mu  sync.Mutex
	all map[string]int
}

func (m *modelMoments) meets(what string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.all[what]++
}

func (m *modelMoments) logs(t *testing.T) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, what := range slices.Sorted(maps.Keys(m.all)) {
		t.Logf("%6d %s", m.all[what], what)
	}
}

type volumeModel struct {
	pauses *pauser
	*programs
	random *rand.Rand // for the steps
	seed   uint64
	met    *modelMoments
	lens   *modelLens // through which the volumes show the server, or nil

	spool  *testspool.Spool
	common *volume.Common
	views  []volume.Writable
	tops   []string // which folder of the server each view shows

	disk    modelDisk
	users   []*modelUser
	open    []*modelHandle
	steps   []*modelStep // renames and deletions that have not ended, or of which nobody knows how
	nodes   []map[*modelThing]volume.Node
	numbers map[string]*modelThing // whose each number is
	last    string                 // the path of the last step
	isHalf  bool                   // the server is just at something there, of which a part is done
	texts   int
	// conflicts are the names that versions have got because of somebody else.
	conflicts  []string
	opened     int
	pid        int
	canGo      bool      // the server is away now and then
	canEnd     bool      // the engine too
	hasModes   bool      // the server keeps the permissions of files
	hidesSizes bool      // the server says no size of files that somebody else has saved
	isOpen     bool      // somebody else saves files at the server
	often      int       // and that is every second step, or every third one, ...
	ended      time.Time // when the last engine has ended
	// endOnceIn and goOnceIn say how rare it is that the engine ends or that the server is away: once in so many steps. hasFew says that programs use few names,
	// so that more of the steps are about the same file.
	endOnceIn, goOnceIn int
	hasFew              bool
	isAway              atomic.Bool // the server is, at this moment
	spoolDisk           diskTrouble // of the disk of this computer
	// mustBe are contents that a program has closed, and that have lost their place before they were sent, or in a crash, and why. They have to be in the
	// trash or in the list for the user.
	mustBe  map[string]string
	spoiled map[string]bool // what the server had when somebody else has put another file in its place
	isBlind bool            // nobody could look for the last differences
	// hasCrashed says that files of an engine that has crashed can still count as open.
	hasCrashed bool
	// hasLate says that a program has got no answer for a step with a folder. The core does not follow the numbers of folders then: another one
	// that gets the place can have the number of the first one.
	hasLate bool
	// nameless counts the times that a program has written to a file that was deleted.
	nameless int

	isChecking atomic.Bool
	reached    chan string // a request that takes a while has begun

	// files.mu guards these.
	slow    float64
	longest time.Duration
	bad     float64                        // how often a request has no answer
	trouble time.Time                      // when that has last happened, or the server was last away
	secrets map[string]bool                // see notesSecrets
	asked   map[string]int                 // how often each request was made
	paused  map[string]int                 // the requests that take a while at this moment
	hasHad  map[string]bool                // every content that the server has had under the name of a file
	hadAt   map[string]map[int64]time.Time // every size at each path as the server has said it, and when that was last

	mu    sync.Mutex
	log   []string
	told  string // see tells
	start time.Time
}

// modelStep is a step that takes something away from its place. Until it has ended, programs can find both.
type modelStep struct {
	what  string
	paths []string
	after func(modelDisk) modelDisk
	does  func() // what else it means, before the disk changes
	// stays can say that something was written meanwhile, and is still there after the step.
	stays func() bool
	// refused says whether an error is right. Then nothing has happened.
	refused func(err error) bool
	// visited hears of a file that somebody else saves at the new place meanwhile: it can be the one whose permissions the file gets.
	visited   func(is *modelThing)
	began     time.Time
	done      chan error
	isUnknown bool
	// isKnown says that its program has seen what it takes away, knowsTarget the same of what it replaces, and insists that it deletes what is
	// there, whatever it is. isVisited says that somebody else has saved something at one of its paths meanwhile.
	isKnown, knowsTarget, insists, isVisited bool
	// writes is the file that gets another name, and count what it was at the beginning, see staysBehind.
	writes   *modelThing
	count    int
	isUntold bool        // the queue does not tell of its end
	visit    *modelVisit // it is a step of somebody else at the server
	over     *modelThing // what a file replaces in a rename, or nil
	had      *data       // what the server had when a deletion has begun, or nil
}

// shows is the disk after the step for programs that do not know yet that it has ended. A file that has replaced another one can have its permissions.
func (s *modelStep) shows(d modelDisk) modelDisk {
	d = s.after(d)
	if s.over != nil && d[s.paths[1]] != nil {
		is := *d[s.paths[1]]
		is.replaces(s.over)
		d = d.with(s.paths[1], &is)
	}
	return d
}

func newVolumeModel(t *testing.T, seed uint64, met *modelMoments, through string) *volumeModel {
	m := &volumeModel{random: rand.New(rand.NewPCG(seed, 1)), seed: seed, met: met, asked: map[string]int{}, mustBe: map[string]string{}, spoiled: map[string]bool{}, tops: []string{"", "docs"},
		disk: modelDisk{}, numbers: map[string]*modelThing{}, reached: make(chan string), texts: 10, paused: map[string]int{}, hasHad: map[string]bool{}, hadAt: map[string]map[int64]time.Time{}, start: time.Now()}
	if seed%2 == 1 {
		m.tops = []string{"", ""}
	}
	m.programs = &programs{bench: m.benchFor(t, through), open: map[int64]bool{}, saved: map[int64]string{}}
	m.exec("INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, created_at) VALUES (?, ?, ?, 'NAS', 'nas', '/nas', 1, 0, 1, 1)",
		theVolume, m.place("").Connection, m.place("").Path)
	m.files.set(func() {
		v := m.files.servers[there]
		v.timeStep = time.Nanosecond
		for i, path := range []string{"docs/", "docs/sub/", "a", "docs/a", "docs/b", "docs/sub/a"} {
			path, text := m.stored(path, fmt.Sprintf("{%d of somebody}", i))
			if v.put(path, text); v.files[path] != nil { // a time of 1970 says nothing, see nodeOf in internal/volume
				v.files[path].mtime = time.Now().Add(-time.Duration(1000+i) * time.Hour)
			}
		}
		for path := range m.server().folders {
			if path != "" {
				m.disk[path] = &modelThing{kind: wire.Folder}
			}
		}
		for path, d := range m.server().files {
			m.disk[path] = &modelThing{kind: wire.File, text: d.text, time: d.mtime, mode: newMode, writers: map[*modelHandle]bool{}, whole: &modelVersion{text: d.text, time: d.mtime}}
		}
		m.slow = []float64{0.05, 0.3, 0.6}[m.random.IntN(3)]
		m.longest = []time.Duration{time.Second, 3 * time.Second, 6 * time.Second}[m.random.IntN(3)]
		m.bad = []float64{0, 0, 0.02, 0.1}[m.random.IntN(4)]
		v.timeStep = []time.Duration{time.Nanosecond, time.Second}[m.random.IntN(2)]
		if m.random.IntN(3) == 0 {
			v.names.IgnoreCase = true
		}
		m.hasModes = m.random.IntN(2) == 0
		if m.hidesSizes = m.random.IntN(5) == 0 && !m.isSealed(); m.hidesSizes { // in an encrypted folder, that is a damaged file
			m.hasModes = false // no server that keeps permissions hides sizes
		}
		v.hasModes, v.hidesSizes = m.hasModes, m.hidesSizes
		for _, t := range m.disk {
			t.noSize = m.hidesSizes && t.kind == wire.File
		}
		m.canGo, m.canEnd, m.isOpen = m.random.IntN(3) == 0, m.random.IntN(3) == 0, m.random.IntN(3) == 0
		m.often, m.hasFew = []int{2, 3, 6}[m.random.IntN(3)], m.random.IntN(2) == 0
		m.endOnceIn, m.goOnceIn = 20, 50
		if seed%3 == 2 { // the engine and the server have no rest, and nobody else is there
			m.canGo, m.canEnd, m.isOpen = m.random.IntN(3) > 0, m.random.IntN(4) > 0, false
			m.endOnceIn, m.goOnceIn = 2+m.random.IntN(12), 3+m.random.IntN(20)
		}
		m.files.hook, m.files.hashes = m.request, true
	})
	m.spool = testspool.New()
	if seed%6 == 2 {
		m.troubles()
	}
	m.prepare = m.recovers
	if seed%4 == 3 {
		m.pauses = newPauser(m.bench, seed)
	}
	m.begins()
	t.Cleanup(func() {
		m.common.Close()
		time.Sleep(20 * time.Second) // a file can still be on its way to a slow disk
	})
	return m
}

// begins starts the core of an engine.
func (m *volumeModel) begins() {
	m.common = volume.NewCommon(volume.Sure(modelFiles{m.shown(), m}, m.topOf(0), m.topOf(1)), m.Service)
	with := &volume.Writing{DB: m.db, Spool: sharedSpool{m.spool, m.files, m.files.era}, Steps: m.stepsOf(m.Service), MayWrite: m.mayWrite,
		KnowsModes: func(wire.Location) bool { return m.hasModes }, IsKept: func(string) bool { return false }}
	m.views, m.nodes, m.users, m.numbers = nil, nil, nil, map[string]*modelThing{}
	for range 3 {
		m.pid++
		m.users = append(m.users, &modelUser{Program: volume.Program{PID: m.pid, Start: time.Now()}, seen: map[string]modelSeen{}})
	}
	for i := range m.tops {
		m.views = append(m.views, volume.NewWritable(m.common, with, theVolume, m.topOf(i), func(name string) string { return name }, func(string) {}))
		m.nodes = append(m.nodes, map[*modelThing]volume.Node{})
	}
}

// recovers is what the engine does with the database and the spool before it opens the queue.
func (m *volumeModel) recovers() {
	files := m.spool.Files()
	m.do(func(tx *sql.Tx) error {
		rows, last, err := changes.Recover(tx, func(n int64) (int64, time.Time, bool) {
			text, isThere := files[n]
			return int64(len(text)), time.Now(), isThere
		}, time.Now())
		if err == nil {
			_, err = m.spool.Tidy(rows, last)
		}
		m.files.set(func() {
			for name := range m.files.servers[wire.SpoolID].files {
				if n, _ := strconv.ParseInt(name, 10, 64); !slices.Contains(rows, n) {
					delete(m.files.servers[wire.SpoolID].files, name)
				}
			}
		})
		return err
	})
}

// restarts ends the engine and begins the next one over the same database and spool. Other programs work there then. After a crash, what was
// just being written is in the list for the user, and at its place is what was whole before.
func (m *volumeModel) restarts(isCrash bool) {
	m.say("the engine ends, in a crash: %v", isCrash)
	if isCrash {
		m.met.meets("a crash")
		m.files.set(func() { m.files.dead = true; m.files.era++ })
		m.spool.Crash(m.random.IntN(2) == 0)
		m.hasCrashed = true
		if err := m.db.Close(); err != nil {
			m.t.Fatal(err)
		}
	} else {
		m.met.meets("an end in good order")
		for _, h := range slices.Clone(m.open) {
			m.closes(h)
		}
	}
	m.ended = time.Now()
	m.common.Close()
	if err := m.Close(context.Background()); err != nil {
		m.t.Fatal(err)
	}
	isDeleted := map[*modelThing]bool{} // before the end, and as it was then
	for _, s := range slices.Clone(m.steps) {
		if s.isUnknown {
			continue
		}
		if err := <-s.done; err == nil && s.stays == nil { // that was before the end
			m.say("the end of “%s”: %v", s.what, err)
			m.hasDone(s, true)
		} else {
			if t := m.disk[s.paths[0]]; err == nil && t != nil && t.count == s.count {
				isDeleted[t] = true
			}
			s.done <- err
		}
	}
	if !isCrash {
		if err := m.db.Close(); err != nil {
			m.t.Fatal(err)
		}
	}
	m.open = nil
	for path, t := range maps.Clone(m.disk) {
		hasClosed := len(t.writers) > 0
		for _, is := range t.writers {
			hasClosed = hasClosed && is
		}
		if hasClosed && isCrash && !isDeleted[t] {
			m.keeps(t.text, "was closed before a crash, at "+path)
		}
		if t.number = ""; len(t.writers) == 0 {
			continue
		}
		m.cutsOff(path, t)
	}
	for _, s := range m.steps {
		if s.visit != nil { // as for what is on the disk: the next engine can give the file another number
			s.visit.is.number = ""
		}
	}
	m.notesSecrets()
	m.files.set(func() { m.files.dead = false })
	m.bench.open()
	m.begins()
	m.say("the next engine is there")
}

// cutsOff takes the version away that programs were just writing at a path. What was whole before is there again.
func (m *volumeModel) cutsOff(path string, t *modelThing) {
	clear(t.writers)
	lost := append(slices.Clip(t.also), t.mode)
	// saysMode is for the version of the server. Until the next list, the one that was cut off can still say who may use the file.
	saysMode := func(is *modelThing, d *data) {
		if is.mode, is.also = 0, nil; m.hasModes {
			is.mode, is.also = cmp.Or(d.mode, newMode), lost
		}
	}
	t.mode, t.also, t.isSecret = 0, nil, false // what a program has said for the version that was cut off goes with that
	if t.whole != nil {
		t.text, t.time, t.isOurs, t.late = t.whole.text, t.whole.time, t.whole.isOurs, t.whole.late
		t.count++
		m.files.set(func() {
			if d := m.server().files[path]; d != nil && d.text == t.text {
				saysMode(t, d)
			}
		})
		for _, s := range m.steps {
			if s.visit != nil && s.paths[0] == path && s.visit.isThere && s.visit.had == t.text && s.visit.whole == t.whole {
				s.visit.count = t.count // that is what the server had
			}
		}
		return
	}
	m.disk = m.disk.without(path) // but a program can have given it the name of another file
	visit := slices.IndexFunc(m.steps, func(s *modelStep) bool { return s.visit != nil && s.paths[0] == path })
	if visit >= 0 && m.steps[visit].visit.count == -1 { // as in a dispute: without what the program was writing, that of somebody else has the place
		s := m.steps[visit]
		s.visit.is.number = ""
		m.disk, m.steps = m.disk.with(path, s.visit.is), slices.Delete(m.steps, visit, visit+1)
		return
	}
	m.files.set(func() {
		files := m.server().files
		d := files[path]
		for _, s := range m.inFlux(path) { // the server can have done a rename already of which nobody has heard, or a deletion
			if len(s.paths) == 2 && d == nil {
				over, came := m.disk[s.paths[1]], files[s.paths[1]+strings.TrimPrefix(path, s.paths[0])]
				if over == nil {
					d = came
				} else if over == s.over && came != nil && came.text != over.text && (over.whole == nil || came.text != over.whole.text) {
					if _, wasHere := m.hadAt[path][plainSize(came.text)]; wasHere { // and not an older version of what was to be replaced
						d = came
					}
				}
			}
			if d == nil && s.had != nil { // as during every deletion, programs find the file of the server until its answer is there
				d = s.had
				m.met.meets("a file is there once more until its deletion is over")
			}
		}
		isOurs := d != nil && !strings.HasSuffix(d.text, "somebody}")
		if visit >= 0 && !(isOurs && m.steps[visit].visit.mayGo) {
			return // what somebody else has saved is known already, unless a version that was sent before has taken its place
		}
		if d != nil {
			if i := slices.IndexFunc(m.open, func(h *modelHandle) bool {
				return h.thing.lost == "replaced" && h.thing.was == path && h.thing.text == d.text && !slices.ContainsFunc(m.open, func(other *modelHandle) bool { return other.thing == h.thing && other.how.Write })
			}); i >= 0 { // a program has it open and only reads it, and it is the same file again
				m.disk[path], m.open[i].thing.lost = m.open[i].thing, ""
			} else {
				m.disk[path] = &modelThing{kind: wire.File, text: d.text, isOurs: isOurs, writers: map[*modelHandle]bool{}, whole: &modelVersion{text: d.text, isOurs: isOurs}}
			}
			saysMode(m.disk[path], d)
		}
	})
}

// modelFiles are the servers as the core asks them. While the test compares, they answer at once.
type modelFiles struct {
	volume.Files
	model *volumeModel
}

type isAtOnce struct{}

func (f modelFiles) context(ctx context.Context) context.Context {
	if f.model.isChecking.Load() {
		return context.WithValue(ctx, isAtOnce{}, true)
	}
	return ctx
}

func (f modelFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	return f.Files.List(f.context(ctx), at)
}

func (f modelFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	return f.Files.Look(f.context(ctx), at)
}

// Open is the beginning of a stream. What it says can be from before a change by the time it arrives.
func (f modelFiles) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (s volume.Stream, e wire.Entry, err error) {
	err = f.reads(ctx, "open", at, func() error {
		s, e, err = f.Files.Open(ctx, at, seen, from)
		return err
	})
	if err != nil {
		return nil, e, err
	}
	return s, e, nil
}

func (f modelFiles) Whole(ctx context.Context, at wire.Location, most int64) (text []byte, e wire.Entry, err error) {
	err = f.reads(ctx, "whole", at, func() error {
		text, e, err = f.Files.Whole(ctx, at, most)
		return err
	})
	return text, e, err
}

func (f modelFiles) reads(ctx context.Context, what string, at wire.Location, do func() error) error {
	ctx, call := f.context(ctx), fmt.Sprintf("%s %s:%s", what, there, f.model.pathAt(at))
	if err := f.model.request(ctx, call); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	return f.model.request(ctx, "after "+call)
}

// luck is what one request meets. It depends only on that request and on how often it was made before, and not on what else is on its way: which
// of two that come in the same moment is the first is another one in each run. The caller holds the lock of the files.
func (m *volumeModel) luck(call string) *rand.Rand {
	m.asked[call]++
	h := fnv.New64()
	fmt.Fprint(h, call, m.asked[call])
	return rand.New(rand.NewPCG(m.seed, h.Sum64()))
}

// between are the requests after which something is half done at the server.
var between = []string{"after trash", "replace", "first", "after first", "second", "after second", "after replace", "commit", "rename", "after commit", "move", "after move"}

// request is the hook of the server. Many requests take a while, so that programs do something meanwhile, and some have no answer: those with
// "after" in front have done their work all the same.
func (m *volumeModel) request(ctx context.Context, call string) error {
	call, isOurs := m.asKnown(call)
	if !isOurs {
		return nil
	}
	if strings.HasPrefix(call, "mode ") { // the clock stands still otherwise, and nobody could say what was first
		time.Sleep(time.Millisecond)
	}
	m.files.mu.Lock()
	m.remembers()
	pause, err := time.Duration(0), error(nil)
	isAtOnce := ctx.Value(isAtOnce{}) != nil
	if name, _, _ := strings.Cut(call, " "+there+":"); !isAtOnce {
		luck, slow := m.luck(call), m.slow/2
		if slices.Contains(between, name) {
			slow = m.slow * 2
		}
		if luck.Float64() < slow {
			pause = time.Duration(luck.Int64N(int64(m.longest)))
			m.paused[call]++
		}
		if luck.Float64() < m.bad {
			err = []error{errBadLuck, errTimeout, errUnreachable}[luck.IntN(3)]
			m.trouble = time.Now().Add(pause)
			m.met.meets("no answer to " + name)
		}
	}
	m.files.mu.Unlock()
	if !isAtOnce {
		m.tells()
		m.say("    server: %s, %v %v", call, pause.Round(time.Millisecond), err)
	}
	if pause == 0 {
		return err
	}
	select {
	case m.reached <- call:
	default:
	}
	select {
	case <-time.After(pause):
	case <-ctx.Done():
	}
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	if m.paused[call]--; m.paused[call] == 0 {
		delete(m.paused, call)
	}
	return err
}

// tells writes the tables into the log, if there is only one run, for whoever wants to follow it.
func (m *volumeModel) tells() {
	if os.Getenv("FILEBRIDGE_MODEL_RUNS") != "1" {
		return
	}
	var rows []string
	_ = m.db.Read(context.Background(), func(tx *sql.Tx) (err error) {
		rows, err = list(tx, func(row scanner) (line string, err error) { return line, row.Scan(&line) }, `
			SELECT format('change %d: %s %s, fetched %d, whole %d, next %d, base %s', n, state, path, fetched, whole, next, coalesce(base, 'nothing')) FROM changes
			UNION ALL SELECT format('step %s of %d: version %d, %s to %s, %s', step, item, version, source_path, target_path, iif(receipt IS NULL, 'not proven', 'proven')) FROM uploads
			UNION ALL SELECT format('item %d: %s %s, change %d, %s to %s, tries %d, %s', n, how, state, change, source_path, target_path, attempts, error) FROM items WHERE state <> 'done'
			UNION ALL SELECT format('doubt %s: %s to %s', step, source, target) FROM doubts`)
		return err
	})
	now := strings.Join(rows, "\n                 table: ")
	m.mu.Lock()
	isSame := now == m.told
	m.told = now
	m.mu.Unlock()
	if !isSame {
		m.say("tables:\n                 table: %s", now)
	}
}

// remembers notes what the server has. The caller holds the lock of the files.
func (m *volumeModel) remembers() {
	for path, d := range m.server().files {
		if m.hasModes && cmp.Or(d.mode, newMode) != secret && m.secrets[d.text] {
			m.wrong("everybody can read %q at the server, at %s", d.text, path)
		}
		if _, isPartial := partialID(path); isPartial || isInTrash(path) {
			continue
		}
		if m.hadAt[path] == nil {
			m.hadAt[path] = map[int64]time.Time{}
		}
		if m.hidesSizes && d.upload == "" {
			m.hadAt[path][0] = time.Now()
		}
		if m.hadAt[path][plainSize(d.text)] = time.Now(); d.text != "" {
			m.hasHad[d.text] = true
		}
	}
}

// notesSecrets writes down which contents nobody else may read.
func (m *volumeModel) notesSecrets() {
	all := map[string]bool{}
	for _, t := range m.disk {
		if t.isSecret && t.text != "" {
			all[t.text] = true
		}
	}
	m.files.set(func() { m.secrets = all })
}

func (m *volumeModel) say(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.log = append(m.log, fmt.Sprintf("%10.3f ", time.Since(m.start).Seconds())+fmt.Sprintf(format, args...))
}

// wrong is a difference between the program and the disk.
func (m *volumeModel) wrong(format string, args ...any) {
	m.t.Helper()
	m.say("WRONG: "+format, args...)
	m.t.Errorf(format, args...)
}

func (m *volumeModel) run() {
	defer m.spoolDisk.begins(true)
	defer func() {
		if m.t.Failed() {
			m.mu.Lock()
			defer m.mu.Unlock()
			last := 250
			if os.Getenv("FILEBRIDGE_MODEL_RUNS") == "1" {
				last = len(m.log)
			}
			m.t.Logf("the last steps:\n%s", strings.Join(m.log[max(0, len(m.log)-last):], "\n"))
		}
	}()
	v := m.server()
	m.say("%.2f of all requests take up to %v, and %.2f have no answer; the server keeps %v, and ignores case: %v", m.slow, m.longest, m.bad, v.timeStep, v.names.IgnoreCase)
	m.checks()
	for range 60 {
		if m.random.IntN(m.goOnceIn) == 0 && m.canGo && !m.isAway.Load() {
			m.goesAway()
		}
		if m.random.IntN(m.endOnceIn) == 0 && m.canEnd {
			m.restarts(m.random.IntN(3) > 0)
		}
		if m.lens != nil && m.random.IntN(6) == 0 {
			m.visitsBeside()
		}
		if m.random.IntN(m.often) == 0 && m.isOpen {
			m.visits()
		} else {
			m.does()
		}
		m.hears(false)
		if m.checks(); m.t.Failed() {
			return
		}
		if m.pauses.step(m.bench) {
			m.met.meets("a pause for everything")
			m.say("everything is paused: %v", m.Paused().Paused)
		}
		m.waits()
		if m.hears(false); m.t.Failed() {
			return
		}
	}
	m.ends()
}

// goesAway lets nobody reach the server for a while.
func (m *volumeModel) goesAway() {
	d := time.Duration(1+m.random.IntN([]int{3000, 30000, 300000}[m.random.IntN(3)])) * time.Millisecond
	m.isAway.Store(true)
	m.say("the server is away for %v", d)
	m.met.meets("an outage")
	m.files.set(func() { m.files.servers[there].down = errUnreachable })
	time.AfterFunc(d, func() {
		m.say("the server is there again")
		m.files.set(func() {
			m.files.servers[there].down, m.trouble = nil, time.Now()
			m.isAway.Store(false)
		})
	})
}

// waits lets time go by until the next step.
func (m *volumeModel) waits() {
	switch m.random.IntN(8) {
	case 0, 1:
	case 2:
		time.Sleep(time.Duration(m.random.IntN(2000)) * time.Millisecond)
	case 3:
		time.Sleep(time.Duration(m.random.IntN(90)) * time.Second)
	default: // until the server is just at something
		select {
		case call := <-m.reached:
			if name, path, _ := strings.Cut(call, " "+there+":"); m.disk[path] != nil && m.disk[path].kind == wire.File {
				m.last, m.isHalf = path, slices.Contains(between, name)
			}
			synctest.Wait()
		case <-time.After(5 * time.Second):
		}
	}
}

// ends lets everything come to rest, and compares the server with the disk.
func (m *volumeModel) ends() {
	for _, h := range slices.Clone(m.open) {
		m.closes(h)
	}
	m.say("all files are closed")
	m.spoolDisk.begins(true)
	m.pauses.end(m.bench)
	m.files.set(func() {
		if m.files.servers[there].down != nil { // the core remembers the error of a folder for a moment
			m.trouble = time.Now()
		}
		m.bad, m.files.servers[there].down = 0, nil
		if v := m.files.servers[otherServer]; v != nil {
			v.down = nil
		}
	})
	for len(m.steps) > 0 && !m.t.Failed() { // the end of one can be the beginning of a dispute
		m.hears(true)
	}
	time.Sleep(time.Hour)
	if m.triesAgain() {
		time.Sleep(time.Hour)
	}
	if m.checks(); m.t.Failed() {
		return
	}
	for _, line := range m.list() {
		if !strings.HasPrefix(line, string(wire.ChangeDeleted)) && !(m.hasCrashed && strings.HasPrefix(line, string(wire.ChangeInterrupted))) &&
			!(m.spoolDisk.bad > 0 && strings.HasPrefix(line, string(wire.ChangeIncomplete))) {
			m.wrong("at the end there is a change: %s", line)
		}
	}
	// If a version had its name already and nobody has heard of it, it stays there with the time that it had then.
	isTold := map[string]bool{} // the rests of uploads that nobody could delete, and somebody was told so
	var partial []string
	m.files.set(func() {
		for path := range m.server().files {
			if strings.Contains(path, ".partial") {
				partial = append(partial, path)
			}
		}
	})
	for _, path := range partial {
		id, _ := partialID(path)
		isTold[path] = m.count("SELECT count(*) FROM transfers WHERE more_warnings > 0 OR instr(warnings, ?) > 0", id) != 0
	}
	m.files.set(func() {
		m.remembers()
		v, kept := m.server(), map[string]bool{}
		for path, d := range v.files {
			if kept[d.text] = true; strings.Contains(path, ".partial") {
				if isTold[path] {
					m.met.meets("a temporary file that nobody could delete")
					continue
				}
				m.wrong("a temporary file is left at the server: %s", path)
			}
			if t := m.disk[path]; !isInTrash(path) && (t == nil || t.kind != wire.File || t.text != d.text) {
				m.wrong("the server has %q at %s, and the disk %v", d.text, path, t)
			} else if mode := cmp.Or(d.mode, newMode); !isInTrash(path) && m.hasModes && !t.hasMode(mode) {
				m.wrong("at the server, %s has the permissions %v, and the disk has %v (or %v)", path, mode, t.mode, t.also)
			} else if !isInTrash(path) && t.isOurs && !t.isMerged && m.trouble.IsZero() && !d.mtime.Equal(t.time.Truncate(v.timeStep)) {
				m.wrong("at the server, the time of %s is %v, and the disk has %v", path, d.mtime, t.time)
			}
		}
		for path := range v.folders {
			if t := m.disk[path]; path != "" && !isInTrash(path) && (t == nil || t.kind != wire.Folder) {
				m.wrong("the server has a folder %s, and the disk %v", path, t)
			}
		}
		for path, t := range m.disk {
			if t.kind == wire.Folder && !v.folders[path] || t.kind == wire.File && v.files[path] == nil {
				m.wrong("the server does not have %s, and the disk %v", path, t)
			}
		}
		for text := range m.hasHad {
			if !kept[text] {
				m.wrong("the server has had %q, and that is not in its trash", text)
			}
		}
	})
	texts := map[string]bool{}
	m.files.set(func() {
		for _, d := range m.server().files {
			texts[d.text] = true
		}
	})
	for _, text := range m.spool.Files() {
		texts[text] = true
	}
	for text, why := range m.mustBe {
		if m.met.meets("a version that may not be lost"); !texts[text] && !m.spoiled[text] {
			m.wrong("%q %s, and it is nowhere any more; the changes are %q", text, why, m.list())
		}
	}
	for _, path := range m.conflicts {
		_, name := split(path)
		if m.count("SELECT count(*) FROM transfers WHERE more_warnings > 0 OR instr(warnings, ?) > 0", name) == 0 {
			m.wrong("nobody was told that a version is called %q now", name)
		}
	}
	m.isBesideThere()
	m.clean(m.t)
	if n := m.spool.Opened(); n != 0 && !m.hasCrashed {
		m.wrong("%d files of the spool are still open", n)
	}
	files := m.spool.Files()
	m.do(func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			delete(files, c.Whole)
		}
		return err
	})
	if len(files) != 0 {
		m.wrong("these files of the spool belong to nothing: %v", files)
	}
	// What a program has written to a file after its deletion has a row until the next start.
	if n := m.count("SELECT count(*) FROM versions WHERE n NOT IN (SELECT whole FROM changes)"); n > m.nameless {
		m.wrong("%d versions belong to nothing, and programs have written to %d files that were deleted", n, m.nameless)
	}
	m.Service.mu.Lock()
	defer m.Service.mu.Unlock()
	if v := &m.volumes; len(v.held) != 0 || len(v.holders) != 0 || len(v.awaited) != 0 {
		m.wrong("the queue still holds %v for %v, and somebody waits for %v", v.held, v.holders, v.awaited)
	}
}

// keeps says that a content may not be lost.
func (m *volumeModel) keeps(text, why string) {
	if text != "" && m.spoolDisk.bad == 0 { // or what was deleted can have made room
		m.mustBe[text] = why
	}
}

// triesAgain lets the user send again what the server has refused for good.
func (m *volumeModel) triesAgain() (has bool) {
	m.do(func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			if err == nil && c.State == wire.ChangeFailed {
				if c.Error != nil {
					m.met.meets("failed: " + string(c.Error.Code))
					if !m.isOpen && !slices.Contains([]wire.Code{wire.CodeRemoteTimeout, wire.CodeRemoteError, wire.CodeRemoteUnreachable}, c.Error.Code) {
						m.wrong("the change at %s has failed: %+v", c.At.Path, c.Error)
					}
				}
				has, err = true, changes.Retry(tx, c.N, nil, c.IgnoreCase, false, time.Now())
			}
		}
		return err
	})
	if has {
		m.met.meets("a file that the server has refused")
		m.Steps().Wake()
	}
	return has
}

// inFlux returns the steps that are not over at a path, above it or below it.
func (m *volumeModel) inFlux(path string) (some []*modelStep) {
	for _, s := range m.steps {
		if slices.ContainsFunc(s.paths, func(other string) bool { return isBelow(path, other) || isBelow(other, path) }) || s.visit != nil && isBeside(path, s.paths[0]) || s.over != nil && s.over.noSize && isBeside(path, s.paths[1]) {
			some = append(some, s)
		}
	}
	return some
}

// allows reports whether the server can be the reason for an error: it was so slow that nobody has waited for all of it, or a request had no
// answer. For a while afterwards, nobody asks it for some folders, or at all.
func (m *volumeModel) allows(err error, began time.Time) (is bool) {
	code := wire.CodeOf(err)
	if err != nil && m.spoolDisk.has() {
		m.met.meets("an error of the disk of this computer")
		return true
	}
	if err != nil && !m.ended.Before(began) {
		return true
	}
	if err != nil && code == wire.CodeInUse && (time.Since(began) >= 29*time.Second || m.hasTrouble(began) || m.hasTwins()) { // a step has not ended yet, or only the next one finds out how it has
		m.met.meets("somebody has to wait for another step")
		if time.Since(began) >= 29*time.Second { // after that, the core leaves the folder alone for a while
			m.files.set(func() { m.trouble = time.Now() })
		}
		return true
	}
	if err == nil || !slices.Contains([]wire.Code{wire.CodeRemoteTimeout, wire.CodeRemoteError, wire.CodeRemoteUnreachable}, code) {
		return false
	}
	is = m.hasTrouble(began)
	if code == wire.CodeRemoteTimeout && time.Since(began) >= 29*time.Second {
		m.files.set(func() { m.trouble = time.Now() })
		return true
	}
	return is
}

// hasTwins reports whether two names differ only in their case. While the queue works with one of them, nobody can begin with the other one, also at
// a server for which they are two.
func (m *volumeModel) hasTwins() bool {
	paths := slices.Collect(maps.Keys(m.disk))
	for _, s := range m.steps {
		paths = append(paths, s.paths...)
	}
	names := map[string]string{}
	for _, path := range paths {
		key := strings.ToLower(path)
		if other, isKnown := names[key]; isKnown && other != path {
			return true
		}
		names[key] = path
	}
	return false
}

// hasTrouble reports whether a request had no answer since a moment, or in the last minutes before it.
func (m *volumeModel) hasTrouble(since time.Time) (has bool) {
	if m.Shut(m.place("")) != nil {
		return true
	}
	// After a step has waited in vain, the core leaves the folder alone, also before this test has heard of the end.
	if slices.ContainsFunc(m.steps, func(s *modelStep) bool { return !s.isUnknown && time.Since(s.began) >= 29*time.Second }) {
		return true
	}
	m.files.set(func() {
		has = m.files.servers[there].down != nil || !m.trouble.IsZero() && time.Since(m.trouble) < time.Since(since)+5*time.Minute
	})
	return has
}

// begin does something that can take long. Meanwhile others go on.
func (m *volumeModel) begin(s *modelStep, call func(ctx context.Context) error) {
	s.began, s.done = time.Now(), make(chan error, 1)
	m.steps = append(m.steps, s)
	m.meets(s.what, s.paths...)
	m.say("%s", s.what)
	go func() { s.done <- call(m.t.Context()) }()
	if synctest.Wait(); m.random.IntN(2) == 0 {
		s.done <- <-s.done
	}
}

// isSending reports whether the queue is at work with a version for a path.
func (m *volumeModel) isSending(path string) bool {
	return m.count("SELECT count(*) FROM uploads WHERE target_path = ?", m.place(path).Path) != 0
}

// meets counts the requests about a file that are on their way while a program does something with it.
func (m *volumeModel) meets(what string, paths ...string) {
	what, _, _ = strings.Cut(what, ":")
	m.met.meets(what)
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	for call := range m.paused {
		name, of, _ := strings.Cut(call, " "+there+":")
		if slices.ContainsFunc(paths, func(path string) bool { folder, _ := split(path); return of == path || name == "trash" && of == folder }) {
			m.met.meets(what + " at " + name)
		}
	}
}

// hears looks which steps have ended, or waits for all of them.
func (m *volumeModel) hears(all bool) {
	for _, s := range slices.Clone(m.steps) {
		if !s.isUnknown {
			var err error
			if all {
				err = <-s.done
			} else {
				select {
				case err = <-s.done:
				default:
					continue
				}
			}
			m.say("the end of “%s”: %v", s.what, err)
			switch {
			case err == nil && s.stays != nil && s.stays():
				m.met.meets("a file that was written to during its deletion is still there")
				m.hasDone(s, false)
			case err == nil:
				m.hasDone(s, true)
			case s.isVisited && slices.Contains([]wire.Code{wire.CodeChanged, wire.CodeInUse, wire.CodeExists}, wire.CodeOf(err)):
				m.met.meets("refused, because somebody has saved another file: " + string(wire.CodeOf(err)))
				if time.Since(s.began) >= 29*time.Second { // see allows
					m.files.set(func() { m.trouble = time.Now() })
				}
				m.hasDone(s, false)
			case s.refused != nil && s.refused(err):
				m.met.meets("refused: " + string(cmp.Or(wire.CodeOf(err), "other")))
				m.hasDone(s, false)
			case m.allows(err, s.began):
				s.isUnknown = true
			default:
				m.wrong("%s: %v", s.what, err)
				m.hasDone(s, false)
			}
		}
	}
	for _, s := range slices.Clone(m.steps) {
		for round := 0; slices.Contains(m.steps, s) && s.isUnknown && !m.findsOut(s) && all && !m.t.Failed(); round++ {
			if time.Sleep(10 * time.Second); m.triesAgain() || round < 2000 {
				continue
			}
			m.wrong("nobody finds out about “%s”; the changes are %q", s.what, m.list())
		}
	}
}

// hasDone ends a step.
func (m *volumeModel) hasDone(s *modelStep, hasHappened bool) {
	m.steps = slices.DeleteFunc(m.steps, func(other *modelStep) bool { return other == s })
	if hasHappened {
		if s.does != nil {
			s.does()
		}
		m.disk = s.after(m.disk)
	}
}

// findsOut looks what has become of a step whose program has got no answer. As soon as the queue has nothing to do for it any more, it has
// happened, or not, and nothing in between.
func (m *volumeModel) findsOut(s *modelStep) bool {
	if s.visit != nil {
		return m.isOver(s)
	}
	if m.count("SELECT count(*) FROM uploads WHERE step <> 'copy'") != 0 {
		return false
	}
	if s.isUntold { // no news of the queue comes, so all lists have to be new
		time.Sleep(2 * time.Minute)
	}
	time.Sleep(3 * time.Second)
	if slices.ContainsFunc(m.steps, func(other *modelStep) bool { return len(other.done) > 0 }) { // the end of another one comes first
		return false
	}
	m.met.meets("no answer")
	m.isChecking.Store(true)
	for i := range m.views {
		if _, _, err := m.shows(i, m.disk); m.allows(err, time.Now()) {
			m.isChecking.Store(false)
			return false
		}
	}
	before := m.differences(m.disk, s)
	if m.isBlind {
		return false
	}
	if len(before) > 0 {
		m.forgets(s)
	}
	if m.disk[s.paths[0]] != nil && m.disk[s.paths[0]].kind == wire.Folder {
		m.hasLate = true
	}
	after := m.differences(s.shows(m.disk), s)
	if m.isBlind {
		return false
	}
	for _, other := range m.inFlux(s.paths[0]) {
		if other.visit != nil && len(s.paths) == 1 && isBelow(other.paths[0], s.paths[0]) {
			other.visit.mayBeGone = true
		}
	}
	switch {
	case len(before) == 0 && len(after) == 0: // another step is at work there too, so only the server can say it
		isThere := m.count("SELECT count(*) FROM changes WHERE path = ? AND state IN ('open', 'settling', 'queued', 'failed')", m.place(s.paths[0]).Path) > 0
		m.files.set(func() {
			_, isAtServer := m.entryAt(s.paths[0])
			d := m.server().files[s.paths[0]]
			isLater := d != nil && slices.ContainsFunc(m.steps, func(other *modelStep) bool { // somebody else has saved that where nothing was any more
				return other.visit != nil && other.paths[0] == s.paths[0] && !other.visit.isThere && other.visit.is.text == d.text
			})
			isThere = isThere || isAtServer && !isLater
		})
		if was := m.disk[s.paths[0]]; !isThere && was != nil && was.kind == wire.File { // or it was sent since, and somebody else has its name
			isThere = m.isDiverted(s.paths[0], was) != ""
		}
		m.say("“%s” has left something at its place: %v", s.what, isThere)
		hasHappened := isThere == (s.after(m.disk)[s.paths[0]] != nil)
		if len(s.paths) == 2 && m.disk[s.paths[0]] == nil { // a crash has cut off what had the old name, so only what it was to replace can say it
			_, isWaiting := m.changeAt(s.paths[1])
			hasHappened = !isWaiting && m.isDiverted(s.paths[1], m.disk[s.paths[1]]) == ""
		}
		m.hasDone(s, hasHappened)
	case len(before) == 0:
		m.say("“%s” has not happened", s.what)
		m.hasDone(s, false)
		m.keepsOnlyTheNew(s.paths[0])
	case len(after) == 0:
		m.say("“%s” has happened", s.what)
		m.hasDone(s, true)
	case m.isTakenAgain(s):
		m.say("“%s” has happened, and a version has got that name since", s.what)
		m.hasDone(s, true)
	case m.staysBehind(s):
	default:
		m.wrong("“%s” has happened in part: %q, or %q", s.what, before, after)
		m.hasDone(s, false)
	}
	return true
}

// isTakenAgain is for the deletion of a file with the name of a conflict. As soon as it has happened, the next version for which somebody else is in the
// way can get that name.
func (m *volumeModel) isTakenAgain(s *modelStep) (is bool) {
	for _, other := range m.steps {
		if t := m.disk[other.paths[0]]; len(s.paths) == 1 && other.visit != nil && isBeside(s.paths[0], other.paths[0]) && t != nil {
			m.files.set(func() {
				d := m.server().files[s.paths[0]]
				is = is || d != nil && d.text == t.text && m.disk[s.paths[0]] != nil && m.disk[s.paths[0]].text != d.text
			})
		}
	}
	return is
}

// keepsOnlyTheNew is for a file that programs still find after a deletion or a rename without an answer. What they have written since the beginning
// can be all that is left of it, so a crash does not bring back the version before that.
func (m *volumeModel) keepsOnlyTheNew(path string) {
	t := m.disk[path]
	if c, _ := m.changeAt(path); t == nil || t.kind != wire.File || t.whole == nil || c.Whole != 0 {
		return
	}
	m.files.set(func() {
		if d := m.server().files[path]; d == nil || d.text != t.whole.text {
			t.whole = nil
		}
	})
}

// staysBehind is for a rename whose program has got an error, and which has happened all the same. What programs have written to the file since
// the beginning stays under the old name, see "What a crash leaves" in docs/design/volumes.md, and the version before that has the new one.
func (m *volumeModel) staysBehind(s *modelStep) (is bool) {
	if s.writes == nil || s.writes.count == s.count {
		return false
	}
	var d *data
	m.files.set(func() { d = m.server().files[s.paths[1]] })
	if d == nil {
		return false
	}
	now := m.disk.with(s.paths[1], &modelThing{kind: wire.File, text: d.text, isOurs: true, writers: map[*modelHandle]bool{}, whole: &modelVersion{text: d.text, isOurs: true}})
	if len(m.differences(now, s)) > 0 || m.isBlind {
		return false
	}
	m.say("“%s” has happened, and what was written since is under the old name", s.what)
	m.met.meets("what was written after a rename without an answer has the old name")
	m.steps = slices.DeleteFunc(m.steps, func(other *modelStep) bool { return other == s })
	m.disk = now
	m.keepsOnlyTheNew(s.paths[0])
	return true
}

// forgets is for a rename whose program has got an error. Nobody has told the kernel, and memory does not have what it knew of the old place: a
// folder has another number, and so has a file that nobody here has written.
func (m *volumeModel) forgets(s *modelStep) {
	for path, t := range m.disk {
		if len(s.paths) == 2 && isBelow(path, s.paths[0]) && !t.isOurs {
			m.isAnother(t)
			t.names++
		}
	}
}

// differences compares the volumes with a disk, but not where another step than s is at work.
func (m *volumeModel) differences(d modelDisk, s *modelStep) (all []string) {
	isOthers := func(path string) bool {
		return slices.ContainsFunc(m.inFlux(path), func(other *modelStep) bool {
			// A file that already has the name of a conflict is not the one that a visit beside it can still make.
			return other != s && !(other.visit != nil && slices.Contains(s.paths, path) && path != other.paths[0] && isBeside(path, other.paths[0]))
		})
	}
	m.isChecking.Store(true)
	defer m.isChecking.Store(false)
	m.isBlind = false
	for i := range m.views {
		listed, looked, err := m.shows(i, d)
		if m.allows(err, time.Now()) {
			m.isBlind = true
			return nil
		}
		if err != nil {
			return []string{err.Error()}
		}
		for path := range d {
			if !m.isIn(i, path) || isOthers(path) {
				continue
			}
			for _, nodes := range []map[string]volume.Node{listed, looked} {
				if is := m.differs(nodes, path, d[path]); is != "" {
					all = append(all, is)
				}
			}
		}
		for _, nodes := range []map[string]volume.Node{listed, looked} {
			for path := range nodes {
				if d[path] == nil && !isOthers(path) {
					all = append(all, m.differs(nodes, path, nil))
				}
			}
		}
	}
	return all
}

// shows returns everything that a volume lists, and what it says to a question about each name. The paths are those of the server.
func (m *volumeModel) shows(i int, d modelDisk) (listed, looked map[string]volume.Node, err error) {
	for range 5 { // one of the questions can wait for a list that is on its way already, and then the answers before it are older than those after it
		synctest.Wait() // a rename that has waited for the same list can go on right now, and half of it would be here and the other half there
		began := time.Now()
		if listed, looked, err = m.showsAtOnce(i, d); err != nil {
			break
		}
		if !time.Now().Equal(began) {
			continue
		}
		// A conflict can get its name between the list and the look, even at the same
		// instant. The old list did not give us that name to look up. Ask for both again.
		if !slices.ContainsFunc(m.steps, func(s *modelStep) bool {
			if s.visit == nil {
				return false
			}
			path := s.paths[0]
			return m.isAt(listed, path, d[path]) && m.isAt(looked, path, s.visit.is)
		}) {
			break
		}
		m.met.meets("a file has got its name between a list and a look")
	}
	return listed, looked, err
}

func (m *volumeModel) showsAtOnce(i int, d modelDisk) (listed, looked map[string]volume.Node, err error) {
	listed, looked = map[string]volume.Node{}, map[string]volume.Node{}
	var folders func(n volume.Node) error
	v := m.views[i]
	folders = func(n volume.Node) error {
		all, err := v.List(m.t.Context(), n)
		if wire.CodeOf(err) == wire.CodePathNotFound && len(m.inFlux(m.outOfView(i, n.Path))) > 0 {
			return nil // a list from before still has it
		} else if err != nil {
			return fmt.Errorf("the list of %q: %w", n.Path, err)
		}
		names := map[string]bool{}
		for path := range d {
			if dir, name := split(path); dir == strings.TrimSuffix(m.outOfView(i, n.Path), "/") {
				names[name] = true
			}
		}
		for _, one := range all {
			path := m.outOfView(i, one.Path)
			if _, isTwice := listed[path]; isTwice {
				return fmt.Errorf("%s is in the list twice", path)
			}
			listed[path], names[one.Name] = one.Node, true
		}
		for name := range names {
			is, err := v.Look(m.t.Context(), n, name)
			if wire.CodeOf(err) == wire.CodePathNotFound && err != nil {
				continue
			} else if err != nil {
				return fmt.Errorf("a look at %q in %q: %w", name, n.Path, err)
			}
			looked[m.outOfView(i, is.Path)] = is
		}
		for _, one := range all {
			if one.Kind == wire.Folder {
				if err := folders(one.Node); err != nil {
					return err
				}
			}
		}
		return nil
	}
	root, err := m.root(i)
	if err != nil {
		return nil, nil, err
	}
	return listed, looked, folders(root)
}

// isIn reports whether a volume shows a path.
func (m *volumeModel) isIn(i int, path string) bool {
	return path != m.tops[i] && (m.tops[i] == "" || isBelow(path, m.tops[i]))
}

// differs compares one thing. The answer is empty if programs find what the disk has.
func (m *volumeModel) differs(nodes map[string]volume.Node, path string, t *modelThing) string {
	n, isThere := nodes[path]
	switch {
	case t == nil && !isThere:
		return ""
	case t == nil:
		return fmt.Sprintf("%s is there with %d bytes, and the disk has nothing", path, n.Size)
	case !isThere:
		return fmt.Sprintf("%s is not there, and the disk has %v", path, t)
	case n.Kind != t.kind:
		return fmt.Sprintf("%s is a %s, and the disk has %v", path, n.Kind, t)
	case t.kind == wire.File && !t.hasSize(n.Size):
		return fmt.Sprintf("%s has %d bytes, and the disk has %v", path, n.Size, t)
	case t.kind == wire.File && !t.hasTime(n.MTime):
		return fmt.Sprintf("%s has the time %v, and the disk has %v", path, n.MTime, t)
	case m.hasModes && t.kind == wire.File && !t.hasMode(n.Mode) && !(n.Mode == 0 && m.hasTrouble(time.Now())): // the queue has asked for them in vain
		return fmt.Sprintf("%s has the permissions %v, and the disk has %v (or %v) for %v", path, n.Mode, t.mode, t.also, t)
	case t.number != "" && n.File != t.number && !(m.hasLate && t.kind == wire.Folder):
		return fmt.Sprintf("%s has the number %q, and before it was %q", path, n.File, t.number)
	}
	return ""
}

// checks compares everything that programs can ask with the disk.
func (m *volumeModel) checks() {
	m.t.Helper()
	m.notesSecrets()
	m.isChecking.Store(true)
	defer m.isChecking.Store(false)
	for i, v := range m.views { // before anybody asks for a list, because the kernel asks for this without one
		for path, t := range m.disk {
			if n, isKnown := m.nodes[i][t]; isKnown && t.kind == wire.File && m.isIn(i, path) && len(m.inFlux(path)) == 0 {
				n.Path = m.inView(i, path)
				if now := v.Now(n); !t.hasSize(now.Size) || !t.hasTime(now.MTime) {
					m.wrong("Now says %d bytes and %v for %s, and the disk has %v", now.Size, now.MTime, path, t)
				}
			}
		}
	}
	for _, h := range m.open {
		if n := h.Node(); h.how.Write && n.Size != int64(len(h.thing.text)) {
			m.wrong("%v has %d bytes open, and on the disk it has %v", h, n.Size, h.thing)
		}
	}
	for i := range m.views {
		listed, looked, err := m.shows(i, m.disk)
		if m.allows(err, time.Now()) {
			m.met.meets("nobody can look")
			return
		} else if err != nil {
			m.wrong("in volume %d: %v", i, err)
			return
		}
		paths := map[string]bool{}
		for _, some := range []func(func(string) bool){keys(m.disk), keys(listed), keys(looked)} {
			for path := range some {
				paths[path] = m.isIn(i, path)
			}
		}
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			for how, nodes := range map[string]map[string]volume.Node{"the list": listed, "a look": looked} {
				if !paths[path] {
					continue
				}
				is := m.differs(nodes, path, m.disk[path])
				for _, s := range m.inFlux(path) {
					if is == "" {
						break
					} else if s.over != nil && s.over.noSize && isBeside(path, s.paths[1]) && m.isAt(nodes, path, m.disk[s.paths[0]]) {
						is = "" // see renames
					} else if s.visit == nil {
						is = m.differs(nodes, path, s.shows(m.disk)[path])
					} else if s.visit.allows(m, nodes, path, s.paths[0]) {
						is = ""
					}
				}
				if n, isThere := nodes[path]; is != "" && !(isThere && m.isArriving(path, n)) {
					m.wrong("volume %d, %s: %s", i, how, is)
					for _, path := range slices.Sorted(maps.Keys(nodes)) {
						m.say("  %s has %s: %d bytes of %v", how, path, nodes[path].Size, nodes[path].MTime)
					}
				}
			}
			t := m.disk[path]
			n, isThere := looked[path]
			if m.t.Failed() || t == nil || !isThere || len(m.inFlux(path)) > 0 {
				continue
			}
			m.nodes[i][t] = n
			if t.number = n.File; n.MTime != nil && (t.time.IsZero() || !n.MTime.Equal(t.time)) {
				if t.time, t.late = *n.MTime, nil; t.whole != nil && len(t.writers) == 0 { // it comes back if the next one is given up
					t.whole.time, t.whole.late = t.time, t.late
				}
			}
			if t.noSize { // it is another one for programs as soon as somebody has read it, and again when that is forgotten
				t.number = ""
			}
			if t.mode == 0 && t.kind == wire.File {
				t.mode = cmp.Or(n.Mode, newMode)
			}
			if other := m.numbers[n.File]; other != nil && other != t && m.isKept(other) && !(m.hasLate && t.kind == wire.Folder) {
				m.wrong("%s has the number of another thing", path)
			}
			m.numbers[n.File] = t
			if t.kind == wire.File && (path == m.last || m.random.IntN(4) == 0) {
				if text, err := m.content(i, n); t.isDamaged() && err != nil && wire.CodeOf(err) == wire.CodeRemoteError {
					m.met.meets("nobody can read a damaged file")
				} else if m.allows(err, time.Now()) {
					m.met.meets("nobody can look")
				} else if err != nil || text != t.text {
					m.wrong("volume %d: %s has %q (%v), and the disk has %v", i, path, text, err, t)
				}
			}
		}
	}
}

// isKept reports whether something still has a name, or a program has it open. The number of a file of the server comes from its path, so after it
// has gone, the next one there has the same.
func (m *volumeModel) isKept(t *modelThing) bool {
	return m.pathOf(t) != "" || slices.ContainsFunc(m.open, func(h *modelHandle) bool { return h.thing == t })
}

// isArriving reports whether something is just getting this path, and programs see it as the server has it. As soon as that has done the
// rename, a list can show it there. But what only this computer knows comes along when the program hears of the end: what was not sent yet, the
// time that a program has set, and the number.
func (m *volumeModel) isArriving(path string, n volume.Node) (is bool) {
	if !slices.ContainsFunc(m.inFlux(path), func(s *modelStep) bool { return len(s.paths) == 2 && isBelow(path, s.paths[1]) }) {
		return false
	}
	m.files.set(func() {
		e, isThere := m.entryAt(path)
		is = isThere && e.Kind == n.Kind && (e.Kind == wire.Folder || e.Size == nil || *e.Size == n.Size)
	})
	if is {
		m.met.meets("something arrives before its rename has ended")
	}
	return is
}

// content reads a file, for a program that nobody can name. After changed it looks once more, as the kernel does.
func (m *volumeModel) content(i int, n volume.Node) (string, error) {
	path := m.outOfView(i, n.Path)
	f, err := m.views[i].Open(m.t.Context(), n)
	for tries := 1; wire.CodeOf(err) == wire.CodeChanged && err != nil && tries < 3; tries++ {
		if tries == 2 {
			// Known, and not corrected: the size of such a file is found out by reading it, and if the news of a rename come right after that, it is unknown
			// again. Then a program hears that the file is stale.
			if t := m.disk[path]; t == nil || !t.noSize {
				break
			}
			m.met.meets("a file without a size is another one twice")
		}
		folder, name, lookErr := m.at(i, path)
		if lookErr == nil {
			n, lookErr = m.views[i].Look(m.t.Context(), folder, name)
		}
		if err = lookErr; err == nil {
			f, err = m.views[i].Open(m.t.Context(), n)
		}
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	return contentOf(m.t.Context(), f)
}

// changeAt returns the change at a path, if it has something to send.
func (m *volumeModel) changeAt(path string) (c changes.Change, isThere bool) {
	m.t.Helper()
	m.do(func(tx *sql.Tx) (err error) {
		c, isThere, err = changes.At(tx, m.place(path))
		return err
	})
	return c, isThere && c.Newest() != 0
}
