package volume

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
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
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Programs save, append, cut, rename and delete in two volumes, while another computer changes the same files, the server goes away, the disk is
// full, broken or so slow that a large file needs long to get there, and the engine is killed at any call, also together with the power, or
// ends in order. Some of the programs go on with the next engine, some files of the other computer have an old time, and one of the folders can
// be a link. At the end there are four questions: is each save that a program has seen succeed at the server, in its trash or in the list,
// whole? Is nothing that only half was written at the place of a file? Was no version of the other computer replaced or deleted that nobody
// here has seen? And could nobody else ever read at the server what a program has made private?
// And at every moment, what somebody has saved is in the list of its folder. Without a crash, no version gets the name of a conflict because of another one
// of a program here.
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestWriteModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "40"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var good atomic.Int64
	t.Cleanup(func() {
		if good.Load() < int64(20*runs) && !t.Failed() {
			t.Errorf("only %d saves in %d runs", good.Load(), runs)
		}
	})
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { writeModel(t, seed, &good) })
		})
	}
}

// modelText is a content of a file.
type modelText struct {
	text     string
	path     string // where it was saved
	at       time.Time
	isOther  bool // it is from the other computer
	isWhole  bool // a program has seen that it is safe
	isSecret bool // the program has made a file for it that nobody else may read
	replaced bool // by something here that came after it, or by the other computer itself
}

type modelWorld struct {
	*testing.T
	server *coreServer
	steps  *writeSteps
	spool  *testspool.Spool
	folder string // of the database

	mu    sync.Mutex
	texts map[string]*modelText
	last  map[string]*modelText // the last save of a program here, by path
	// By path: a rename or a deletion there has ended with an error, and can have happened. Or a write has, and if another program had closed
	// the same version a moment before, all of that is in the list for the user. Or the version has got the name of a conflict, and only the
	// next list has that of somebody else. Or the engine has ended before the kernel has let go of the file, so it is interrupted.
	left  map[string]bool
	gone  map[string]bool // temporary names that nobody makes again
	late  map[string]bool // the new names of renames that have ended with an error, and can have happened
	log   []string
	seen  map[string]map[string]bool // by path: the contents that programs here have seen or could mean
	looks []modelLook
	busy  map[string]chan struct{} // by path: programs here do not write the same file at once
	overs map[string]time.Time     // by path: since when a program that has never seen a file there gives its name to another one
}

// modelLook is an answer of the server to the question what is at a place.
type modelLook struct {
	path, text string
	at         time.Time
}

// seesAll is for a rename. The caller holds the lock.
func (m *modelWorld) seesAll(from, to string) {
	for text := range m.seen[from] {
		if m.seen[to] == nil {
			m.seen[to] = map[string]bool{}
		}
		m.seen[to][text] = true
	}
}

// means notes what a program means that has seen nothing of a file: what the server has said since a moment.
func (m *modelWorld) means(path string, since time.Time) {
	m.mu.Lock()
	var texts []string
	for _, look := range m.looks {
		if look.path == path && !look.at.Before(since) {
			texts = append(texts, look.text)
		}
	}
	m.mu.Unlock()
	for _, text := range texts {
		m.sees(path, text)
	}
}

// hasOpened notes what a program has opened that cannot read it then. That counts all the same: the kernel answers reads from its cache, and nobody
// hears of them.
func (m *modelWorld) hasOpened(path string) {
	m.mu.Lock()
	last := ""
	for _, look := range m.looks {
		if look.path == path {
			last = look.text
		}
	}
	m.mu.Unlock()
	m.sees(path, last)
}

// works lets the server answer again.
func (m *modelWorld) works() {
	m.server.set(func() {
		m.server.down = nil
		if hangs := m.server.hangs[""]; hangs != nil {
			close(hangs)
			delete(m.server.hangs, "")
		}
	})
}

func (m *modelWorld) logs(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.log = append(m.log, fmt.Sprintf("%v ", time.Since(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).Round(time.Millisecond))+fmt.Sprintf(format, args...))
}

// sees notes that a program here knows of a content.
func (m *modelWorld) sees(path, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen[path] == nil {
		m.seen[path] = map[string]bool{}
	}
	m.seen[path][text] = true
}

// modelEngine is an engine from its start to its death.
type modelEngine struct {
	*modelWorld
	db      *state.DB
	common  *Common
	volumes []Writable // of everything, and of one folder
	ctx     context.Context
	kill    context.CancelFunc

	deathMu sync.Mutex
	calls   int // until it dies; 0 is never
	isDying chan struct{}
	release chan struct{}
	isDead  bool
	opened  atomic.Int64 // files of the spool
}

// lives lets the engine die at some call. Whoever makes this call never comes back in its lifetime.
func (e *modelEngine) lives() error {
	e.deathMu.Lock()
	if e.isDead {
		e.deathMu.Unlock()
		return errors.New("this engine is dead")
	}
	if e.calls > 0 {
		if e.calls--; e.calls == 0 {
			close(e.isDying)
		}
	}
	isDying := false
	select {
	case <-e.isDying:
		isDying = true
	default:
	}
	e.deathMu.Unlock()
	if isDying {
		<-e.release
		return errors.New("this engine is dead")
	}
	return nil
}

// modelSpool is the spool as one engine sees it.
type modelSpool struct {
	spool.Spool
	engine *modelEngine
}

func (s modelSpool) opens(f spool.File, err error) (spool.File, error) {
	if err != nil {
		return nil, err
	}
	s.engine.opened.Add(1)
	return modelFile{f, s.engine}, nil
}

func (s modelSpool) Make(n int64) (spool.File, error) {
	if err := s.engine.lives(); err != nil {
		return nil, err
	}
	return s.opens(s.Spool.Make(n))
}

func (s modelSpool) Copy(ctx context.Context, n, from int64) (spool.File, error) {
	if err := s.engine.lives(); err != nil {
		return nil, err
	}
	return s.opens(s.Spool.Copy(ctx, n, from))
}

func (s modelSpool) Open(n int64) (spool.File, error) {
	if err := s.engine.lives(); err != nil {
		return nil, err
	}
	return s.opens(s.Spool.Open(n))
}

func (s modelSpool) Delete(n int64) error {
	if err := s.engine.lives(); err != nil {
		return err
	}
	return s.Spool.Delete(n)
}

// modelSteps are the steps of the queue as one engine sees them. It can die before each of them, and also after one is done, so that no
// program hears of it.
type modelSteps struct {
	*writeSteps
	engine *modelEngine
}

func (s modelSteps) around(do func() error) error {
	if err := s.engine.lives(); err != nil {
		return err
	}
	err := do()
	return cmp.Or(s.engine.lives(), err)
}

func (s modelSteps) Busy(tx *sql.Tx, at wire.Location, isWrite bool) error {
	return s.around(func() error { return s.writeSteps.Busy(tx, at, isWrite) })
}

func (s modelSteps) Trash(ctx context.Context, volume string, what changes.Thing) error {
	return s.around(func() error { return s.writeSteps.Trash(ctx, volume, what) })
}

func (s modelSteps) Move(ctx context.Context, volume string, what changes.Thing, to wire.Location) error {
	return s.around(func() error { return s.writeSteps.Move(ctx, volume, what, to) })
}

func (s modelSteps) Wake() {
	if s.engine.lives() == nil {
		s.writeSteps.Wake()
	}
}

type modelFile struct {
	spool.File
	engine *modelEngine
}

func (f modelFile) Close() error {
	f.engine.opened.Add(-1)
	return f.File.Close()
}

func (f modelFile) WriteAt(p []byte, off int64) (int, error) {
	if err := f.engine.lives(); err != nil {
		return 0, err
	}
	return f.File.WriteAt(p, off)
}

func (f modelFile) Sync() error {
	if err := f.engine.lives(); err != nil {
		return err
	}
	return f.File.Sync()
}

// starts is a new engine that finds what the last one has left, after a crash or not.
func (m *modelWorld) starts(gates *coreGates, random *rand.Rand, isAfterCrash bool) *modelEngine {
	e := &modelEngine{modelWorld: m, isDying: make(chan struct{}), release: make(chan struct{})}
	db, err := state.Open(m.folder)
	if err != nil {
		m.Fatal(err)
	}
	e.db = db
	e.fills(hasRoom)
	var rows []int64
	var last int64
	files := m.spool.Files()
	err = db.Write(context.Background(), func(tx *sql.Tx) (err error) {
		rows, last, err = changes.Recover(tx, func(n int64) (int64, time.Time, bool) {
			text, ok := files[n]
			return int64(len(text)), time.Now(), ok
		}, time.Now())
		return err
	})
	if err != nil {
		m.Fatal(err)
	}
	if _, err := m.spool.Tidy(rows, last); err != nil {
		m.Fatal(err)
	}
	m.steps.set(func() { m.steps.db = db })
	e.ctx, e.kill = context.WithCancel(context.Background())
	e.common = NewCommon(m.server, gates)
	with := m.steps.writing()
	with.Spool, with.Steps = modelSpool{m.spool, e}, modelSteps{m.steps, e}
	e.common.writing(with).pairs.runs = func(int) bool { return true }
	for _, path := range []string{"", "docs"} {
		if isAfterCrash { // as a Service does it
			if err := e.common.writes.hasNotSeen(wire.Location{Connection: "c_1", Path: path}); err != nil {
				m.Fatal(err)
			}
		}
		e.volumes = append(e.volumes, NewWritable(e.common, with, "v_1", wire.Location{Connection: "c_1", Path: path}, func(name string) string { return name }, func(string) {}))
	}
	// The news of the queue comes later than the end of its step, one after the other.
	news := make(chan changes.News, 10_000)
	m.steps.set(func() { m.steps.told = func(is changes.News) { news <- is } })
	go func() {
		for {
			select {
			case is := <-news:
				time.Sleep(time.Duration(random.IntN(3)) * 100 * time.Millisecond)
				if random.IntN(10) == 0 { // on a slow disk, others are before it, and it can wait for longer than the next steps take
					time.Sleep(5 * time.Second)
				}
				if e.lives() != nil {
					return
				}
				e.common.writes.told(is)
				e.hasNoGhosts()
			case <-e.release:
				return
			}
		}
	}()
	return e
}

// hasNoGhosts makes sure that programs do not find a temporary name any more that has gone, whatever comes late. It looks at the lists that
// are in memory, because the next ones do not have it.
func (e *modelEngine) hasNoGhosts() {
	e.modelWorld.mu.Lock()
	gone := maps.Clone(e.gone)
	e.modelWorld.mu.Unlock()
	e.common.mu.Lock()
	lists := slices.Collect(maps.Values(e.common.lists))
	e.common.mu.Unlock()
	for _, l := range lists {
		e.common.mu.Lock()
		is := l.known()
		e.common.mu.Unlock()
		for _, v := range e.volumes {
			w := v.(*writable)
			if w.view != l.key.view || l.key.name != "" || is == nil {
				continue
			}
			for _, n := range w.over(Node{Path: l.key.path, Kind: wire.Folder}, is) {
				if path := join(l.at.Path, n.Name); gone[path] {
					e.Errorf("%s has gone, and programs still find it", path)
				}
			}
		}
	}
}

// fills makes a change to the database that lets some steps fail, or takes it back.
func (e *modelEngine) fills(statement string) {
	_ = e.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(statement)
		return err
	})
}

func (e *modelEngine) hasDied() bool {
	e.deathMu.Lock()
	defer e.deathMu.Unlock()
	return e.isDead
}

// dies is the end of an engine. The power can fail with it.
func (e *modelEngine) dies(hasNoPower bool) {
	e.logs("the engine dies, no power: %v", hasNoPower)
	e.mu.Lock()
	for path := range e.last {
		e.left[path] = true
	}
	e.mu.Unlock()
	e.deathMu.Lock()
	e.isDead = true
	select {
	case <-e.isDying:
	default:
		close(e.isDying)
	}
	e.deathMu.Unlock()
	e.db.Close()
	e.spool.Crash(hasNoPower)
	e.kill()
	close(e.release)
	e.common.Close()
}

// modelProgram is a program that uses one volume.
type modelProgram struct {
	*modelEngine
	Writable
	ctx    context.Context // of one thing that it does, which can end it
	below  string          // the folder of its volume
	by     Program
	random *rand.Rand
	count  int
	known  map[string]bool // the paths at which it has read or saved something
}

// node finds a file, or its folder with the name.
func (p *modelProgram) folderOf(path string) (Node, string, error) {
	path = strings.TrimPrefix(strings.TrimPrefix(path, p.below), "/")
	above, name := split(path)
	n := p.Writable.Root()
	if above != "" {
		var err error
		if n, err = p.Writable.Look(p.ctx, n, above); err != nil {
			return Node{}, "", err
		}
	}
	return n, name, nil
}

func (p *modelProgram) opens(path string, how Access) (File, error) {
	for try := 0; ; try++ {
		folder, name, err := p.folderOf(path)
		if err != nil {
			return nil, err
		}
		n, err := p.Writable.Look(p.ctx, folder, name)
		if isCode(err, wire.CodePathNotFound) && how.Write {
			f, err := p.Writable.Create(p.ctx, folder, name, how, p.by)
			if !isCode(err, wire.CodeChanged) || try > 0 {
				return f, err
			}
			continue
		}
		var f File
		if err == nil {
			f, err = p.Writable.OpenFor(p.ctx, n, how, p.by)
		}
		if !isCode(err, wire.CodeChanged) || try > 0 {
			return f, err
		}
	}
}

// cutTo is the size that files get from programs that cut them. What is left can be of several contents, but of none of the other computer.
const cutTo = 2

func modelRead(ctx context.Context, f File) (string, error) {
	b := make([]byte, 1000)
	n, err := f.ReadAt(ctx, b, 0)
	if err != nil && err.Error() != "EOF" {
		return "", err
	}
	return string(b[:n]), nil
}

// reads opens a file and reads it. What it gets is whole.
func (p *modelProgram) reads(path string) error {
	f, err := p.opens(path, toRead)
	if err != nil {
		return err
	}
	defer f.Close()
	text, err := modelRead(p.ctx, f)
	if err != nil {
		p.hasOpened(path)
		return err
	}
	p.sees(path, text)
	p.known[path] = true
	p.mu.Lock()
	known := p.texts[text]
	p.mu.Unlock()
	if known == nil && len(text) != cutTo {
		p.Errorf("%s has %q, which nobody has written like this", path, text)
	}
	return nil
}

// cuts gives a file another size without having it open.
func (p *modelProgram) cuts(path string) error {
	begun := time.Now()
	how := toChange
	how.Size = new(int64(cutTo))
	folder, name, err := p.folderOf(path)
	if err != nil {
		return err
	}
	n, err := p.Writable.Look(p.ctx, folder, name)
	if err != nil {
		return err
	}
	f, err := p.Writable.OpenFor(p.ctx, n, how, p.by)
	p.means(path, begun)
	isDead := p.hasDied()
	p.mu.Lock()
	if old := p.last[path]; old != nil && (err == nil || isDead) {
		old.replaced = true
		delete(p.last, path)
	}
	p.mu.Unlock()
	if err != nil {
		return err
	}
	defer f.Close()
	text, err := modelRead(p.ctx, f)
	if err == nil && len(text) > cutTo {
		p.Errorf("%s has %q after it was cut", path, text)
	}
	p.logs("%s cut %s: %q", p.name(), path, text)
	p.known[path] = true
	return cmp.Or(err, f.Flush())
}

// saves writes all of a file, or a line at its end.
func (p *modelProgram) saves(path string, how Access) error {
	p.count++
	line := fmt.Sprintf("[%d.%d.%d ", p.by.PID, p.by.Start.UnixMilli()%1e7, p.count)
	begun := time.Now()
	f, err := p.opens(path, how)
	if err != nil {
		return err
	}
	// Who has seen nothing means what is there at the open, and so does whoever appends.
	if !p.known[path] || how.Append {
		p.means(path, begun)
	}
	isClosed := false
	defer func() {
		switch {
		case isClosed:
		case p.ctx.Err() != nil: // a program that is ended in the middle; the front hears of that
			f.Abandon(nil)
		default:
			f.Close()
		}
	}()
	before := ""
	if !how.Empty {
		if before, err = modelRead(p.ctx, f); err != nil {
			return err
		}
		p.sees(path, before)
	}
	off := int64(len(before))
	for i := range 3 {
		part := line
		if i == 2 {
			part = "]"
		}
		if how.Append {
			off = AtEnd
		}
		_, at, err := f.Write(p.ctx, []byte(part), off)
		if err != nil {
			return err
		}
		off = at + int64(len(part))
		if p.random.IntN(3) == 0 {
			time.Sleep(time.Duration(p.random.IntN(3000)) * time.Millisecond)
		}
	}
	text := before + line + line + "]"
	p.mu.Lock()
	if known := p.texts[text]; known == nil {
		p.texts[text] = &modelText{text: text, path: path, at: time.Now(), isSecret: how.Mode == 0o600}
	}
	is := p.texts[text]
	p.mu.Unlock()
	if p.random.IntN(3) == 0 {
		if err := f.Sync(); err != nil {
			return err
		}
	}
	if err := f.Flush(); err != nil {
		return err
	}
	p.known[path] = true
	p.mu.Lock()
	is.isWhole = true
	if old := p.last[path]; old != nil && old != is {
		old.replaced = true
	}
	p.last[path] = is
	delete(p.left, path)
	p.mu.Unlock()
	p.logs("%s saved %s: %q (it was %q)", p.name(), path, text, before)
	// The kernel lets go of it a moment later.
	isClosed = true
	if later := time.Duration(p.random.IntN(6)-3) * 500 * time.Millisecond; later >= 0 {
		go func() {
			time.Sleep(later)
			f.Close()
		}()
	} else {
		f.Close()
	}
	return nil
}

func (p *modelProgram) name() string { return fmt.Sprintf("program %d in %q", p.by.PID, p.below) }

func (p *modelProgram) renames(from, to string) error {
	folder, name, err := p.folderOf(from)
	if err != nil {
		return err
	}
	target, newName, err := p.folderOf(to)
	if err != nil {
		return err
	}
	begun := time.Now()
	if !p.known[to] {
		p.mu.Lock()
		p.overs[to] = begun
		p.mu.Unlock()
		defer func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			delete(p.overs, to)
		}()
	}
	err = p.Writable.Rename(p.ctx, folder, name, target, newName, false, p.by)
	if !p.known[to] {
		p.means(to, begun)
	}
	if p.hasDied() { // it can have happened
		p.mu.Lock()
		defer p.mu.Unlock()
		if old := p.last[to]; old != nil {
			old.replaced = true
		}
		p.seesAll(from, to)
		return cmp.Or(err, errors.New("the engine has died"))
	}
	if err != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.left[from], p.late[to] = true, true
		p.seesAll(from, to) // it can have happened
		return err
	}
	p.known[to] = p.known[from]
	delete(p.known, from)
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.last[to]; old != nil {
		old.replaced = true
	}
	p.last[to] = p.last[from]
	delete(p.left, to)
	p.seesAll(from, to)
	delete(p.last, from)
	p.log = append(p.log, fmt.Sprintf("%s renamed %s to %s", p.name(), from, to))
	return nil
}

func (p *modelProgram) removes(path string) error {
	folder, name, err := p.folderOf(path)
	if err != nil {
		return err
	}
	err = p.Writable.Remove(p.ctx, folder, name, p.by)
	isDead := p.hasDied()
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.last[path]; old != nil && (err == nil || isDead) { // it can die before it has said so
		old.replaced = true
	}
	if err != nil {
		p.left[path] = true
		return err
	}
	delete(p.last, path)
	p.log = append(p.log, fmt.Sprintf("%s deleted %s", p.name(), path))
	return nil
}

// lists reads the list of a folder. What somebody here has saved is in it, whatever the queue does with it at that moment.
func (p *modelProgram) lists(path string) error {
	folder, name, err := p.folderOf(path)
	if err != nil {
		return err
	}
	p.mu.Lock()
	isSaved := p.last[path] != nil && !p.left[path]
	p.mu.Unlock()
	p.Lists(folder, p.by)
	all, err := p.Writable.List(p.ctx, folder)
	if err != nil || !isSaved || p.hasDied() || slices.ContainsFunc(all, func(n Named) bool { return n.Name == name }) {
		return err
	}
	isLeft := false // the disk has refused it after its close, so all of it is in the list for the user
	err = p.db.Read(p.ctx, func(tx *sql.Tx) error {
		rows, err := changes.All(tx)
		isLeft = slices.ContainsFunc(rows, func(c changes.Change) bool { return c.At.Path == path && !c.HasPlace() })
		return err
	})
	if err == nil && !isLeft {
		p.Errorf("%s has saved %s, and it is not in its folder: %+v", p.name(), path, all)
	}
	return err
}

// waits reports whether a change is at a place that has something to send, by the tables. If nobody can say it, it is true.
func (p *modelProgram) waits(path string) (isWaiting bool) {
	err := p.db.Read(p.ctx, func(tx *sql.Tx) error {
		c, isThere, err := changes.At(tx, wire.Location{Connection: "c_1", Path: path})
		isWaiting = isThere && c.Newest() != 0
		return err
	})
	return err != nil || isWaiting
}

// shuts closes a file for others. If the server has all of it, that has happened there. Otherwise it goes along with the next version.
func (p *modelProgram) shuts(path string) error {
	folder, name, err := p.folderOf(path)
	if err != nil {
		return err
	}
	n, err := p.Writable.Look(p.ctx, folder, name)
	if err != nil {
		return err
	}
	isWaiting := p.waits(path)
	if err := p.Writable.SetMode(p.ctx, n, 0o600, p.by); err != nil || isWaiting || p.hasDied() || p.waits(path) {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.server.mu.Lock()
	defer p.server.mu.Unlock()
	if f, last := p.server.files[path], p.last[path]; f != nil && last != nil && string(f.data) == last.text && f.mode&0o077 != 0 {
		p.Errorf("%s has closed %s with %q for others, and at the server it has the mode %o", p.name(), path, last.text, f.mode)
	}
	return nil
}

// touches gives a file another time, sometimes one that another one has already. Its content is still the same.
func (p *modelProgram) touches(path string) error {
	folder, name, err := p.folderOf(path)
	if err != nil {
		return err
	}
	n, err := p.Writable.Look(p.ctx, folder, name)
	if err != nil {
		return err
	}
	begun := time.Now()
	err = p.Writable.SetTime(p.ctx, n, packed.Add(time.Duration(p.random.IntN(3))*time.Hour), p.by)
	if !p.known[path] { // then it means what is there
		p.means(path, begun)
	}
	p.logs("%s has set the time of %s with %d bytes: %v", p.name(), path, n.Size, err)
	return err
}

func (m *modelWorld) alone(path string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy[path] == nil {
		m.busy[path] = make(chan struct{}, 1)
	}
	return m.busy[path]
}

// works is what a program does until its engine dies.
func (p *modelProgram) works(paths []string, all *sync.WaitGroup, good *atomic.Int64) {
	p.ctx = p.modelEngine.ctx
	for p.ctx.Err() == nil {
		time.Sleep(time.Duration(p.random.IntN(4000)) * time.Millisecond)
		path := paths[p.random.IntN(len(paths))]
		if !isIn(path, p.below) {
			continue
		}
		lock := p.alone(path)
		lock <- struct{}{}
		var err error
		cancel := func() {}
		if p.ctx = p.modelEngine.ctx; p.random.IntN(5) == 0 {
			p.ctx, cancel = context.WithTimeout(p.ctx, time.Duration(p.random.IntN(500))*time.Millisecond)
		}
		switch what := p.random.IntN(19); {
		case what < 3:
			err = p.reads(path)
		case what < 6: // as nano and most scripts
			err = p.saves(path, toSave)
		case what < 7:
			err = p.saves(path, toAppend)
		case what < 9: // as most editors
			temporary := fmt.Sprintf("%s.%d.%d", path, p.by.PID, p.count)
			how := toSave
			how.Mode = []fs.FileMode{0o600, 0o644}[p.random.IntN(2)]
			if err = p.saves(temporary, how); err == nil {
				if p.random.IntN(4) == 0 {
					time.Sleep(3 * time.Second) // on a slow disk, the server has it by then
				}
				if p.random.IntN(3) == 0 { // as rsync
					if err = p.touches(temporary); err != nil {
						p.logs("%s has an error at the time of %s: %v", p.name(), temporary, err)
					}
				}
				if err = p.renames(temporary, path); err == nil || p.removes(temporary) == nil {
					p.mu.Lock()
					p.gone[temporary] = true
					p.mu.Unlock()
				}
			}
		case what < 11: // as vim
			if err = p.reads(path); err != nil {
				break
			}
			if err = p.renames(path, path+"~"); err != nil {
				break
			}
			if err = p.saves(path, toSave); err == nil {
				err = p.removes(path + "~")
			}
		case what < 12:
			if err = p.reads(path); err == nil {
				err = p.removes(path)
			}
		case what < 13:
			err = p.cuts(path)
		case what >= 17:
			err = p.touches(path)
		case what >= 15:
			err = p.lists(path)
		case what < 14:
			if err = p.shuts(path); err == nil {
				err = p.lists(path) // the server can just have got it
			}
		default: // as an office program, which keeps the file open and writes to it once more much later, or never
			var f File
			if f, err = p.opens(path, toChange); err != nil {
				break
			}
			all.Go(func() {
				select {
				case <-time.After(20 * time.Second):
				case <-p.modelEngine.ctx.Done():
				}
				f.Close()
			})
		}
		<-lock
		cancel()
		p.ctx = p.modelEngine.ctx
		if err == nil {
			good.Add(1)
		} else {
			p.mu.Lock()
			p.left[path] = true
			p.mu.Unlock()
			p.logs("%s has an error at %s: %v", p.name(), path, err)
		}
	}
}

func writeModel(t *testing.T, seed uint64, good *atomic.Int64) {
	random := rand.New(rand.NewPCG(seed, 7))
	m := &modelWorld{T: t, server: newCoreServer(), folder: t.TempDir(), texts: map[string]*modelText{"": {}}, last: map[string]*modelText{}, left: map[string]bool{}, gone: map[string]bool{}, late: map[string]bool{}, seen: map[string]map[string]bool{}, busy: map[string]chan struct{}{}, overs: map[string]time.Time{}}
	m.steps = &writeSteps{t: t, server: m.server, spool: testspool.New(), busy: map[string]bool{}, trash: map[string]string{}, told: func(changes.News) {}}
	m.spool = m.steps.spool
	m.server.delay = time.Duration(random.IntN(100)) * time.Millisecond
	trash := []string{} // every content that went there
	m.steps.replaces = func(path, old, by string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		trash = append(trash, old)
		since, isOver := m.overs[path] // then it means what the server has
		isMeant := isOver && slices.ContainsFunc(m.looks, func(look modelLook) bool { return look == modelLook{path, old, look.at} && !look.at.Before(since) })
		if is := m.texts[old]; is != nil && is.isOther && !m.seen[path][old] && !isMeant && !(isOver && is.at.After(since)) { // which a list can say too
			t.Errorf("%s: %q of the other computer was replaced by %q, and nobody here has seen it", path, old, by)
		}
		m.log = append(m.log, fmt.Sprintf("%q replaced %q at %s", by, old, path))
	}
	m.steps.deletes = func(path, old string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		trash = append(trash, old)
		if is := m.texts[old]; is != nil && is.isOther && !m.seen[path][old] {
			t.Errorf("%s: %q of the other computer was deleted, and nobody here has seen it", path, old)
		}
		m.log = append(m.log, fmt.Sprintf("%q was deleted at %s", old, path))
	}
	m.steps.sentAs = func(text string, mode fs.FileMode) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if is := m.texts[text]; is != nil && is.isSecret && mode&0o077 != 0 {
			t.Errorf("everybody can read %q at the server, which has the mode %o", text, mode)
		}
	}
	hasCrashed := false // then nobody knows what programs have seen
	m.steps.diverts = func(path, text string, base *changes.Base) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.left[path] = true
		if is := m.texts[text]; is != nil && !is.isOther && !hasCrashed && !m.late[path] {
			t.Errorf("%s: a conflict with %q, which was saved here; the base is %+v", path, text, base)
		}
	}
	m.steps.links = map[string]bool{"docs": seed%4 == 3}
	m.server.looked = func(path, text string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.looks = append(m.looks, modelLook{path, text, time.Now()})
	}
	paths := []string{"a", "b", "docs/c", "docs/d"}
	m.server.put("docs/", "")
	other := 0
	puts := func(path string) {
		other++
		text := fmt.Sprintf("{%d}", other)
		m.server.mu.Lock()
		var old string
		if f := m.server.files[path]; f != nil {
			old = string(f.data)
		}
		m.server.files[path] = &coreFile{kind: wire.File, data: []byte(text), mtime: new(time.Now().Add(-time.Duration(other%2) * 24 * time.Hour))}
		m.server.mu.Unlock()
		m.mu.Lock()
		if is := m.texts[old]; is != nil {
			is.replaced = true // by the other computer
		}
		m.texts[text] = &modelText{text: text, path: path, at: time.Now(), isOther: true}
		m.mu.Unlock()
		m.logs("the other computer saved %s: %q (it was %q)", path, text, old)
	}
	for _, path := range paths {
		puts(path)
	}
	gates := &coreGates{}
	var stay [2]*modelProgram // those that go on with the next engine
	isInOrder := false        // how an engine ends
	for life := range 4 {
		e := m.starts(gates, rand.New(rand.NewPCG(seed, uint64(1000+life))), !isInOrder)
		if isInOrder = random.IntN(3) == 0; life < 3 && !isInOrder {
			e.calls = 1 + random.IntN(400)
		}
		var all sync.WaitGroup
		for i := range 4 {
			p := &modelProgram{modelEngine: e, Writable: e.volumes[i%2], by: Program{PID: 10*life + i + 1, Start: time.Now().Add(time.Second)}, known: map[string]bool{}, random: rand.New(rand.NewPCG(seed, uint64(10*life+i)))}
			if i%2 == 1 {
				p.below = "docs"
			}
			if i < len(stay) {
				if stay[i] != nil {
					p.by, p.count, p.known = stay[i].by, stay[i].count, stay[i].known
				}
				stay[i] = p
			}
			all.Go(func() { p.works(paths, &all, good) })
		}
		all.Go(func() { // the queue
			for e.ctx.Err() == nil {
				time.Sleep(time.Second)
				if e.lives() == nil {
					if sent, _ := m.steps.sends(); len(sent) > 0 {
						m.logs("sent %q", sent)
					}
				}
			}
		})
		all.Go(func() { // the user, who changes this connection or another one
			random := rand.New(rand.NewPCG(seed, uint64(200+life)))
			for e.ctx.Err() == nil {
				time.Sleep(time.Duration(random.IntN(4000)) * time.Millisecond)
				e.common.Forget([]string{"c_1", "c_2"}[random.IntN(2)])
			}
		})
		all.Go(func() { // everything else
			random := rand.New(rand.NewPCG(seed, uint64(100+life)))
			for e.ctx.Err() == nil {
				time.Sleep(time.Duration(random.IntN(6000)) * time.Millisecond)
				switch what := random.IntN(14); {
				case what >= 12:
					m.logs("the disk is slow")
					m.spool.Set(func(s *testspool.Spool) { s.Slow = func(n int64) { time.Sleep(time.Duration(n%8) * 2 * time.Second) } })
				case what < 4:
					puts(paths[random.IntN(len(paths))])
				case what < 5:
					m.logs("no server")
					m.server.set(func() { m.server.down = errCoreDown })
					m.steps.set(func() { m.steps.shut = errCoreDown })
				case what < 6:
					m.logs("the disk is broken")
					m.spool.Set(func(s *testspool.Spool) {
						call, isMissing := []string{"write", "sync", "copy", "make"}[random.IntN(4)], random.IntN(2) == 0
						s.Fail = func(is string, _ int64) error {
							err := failOn(is, call)
							if err != nil && is == "sync" && isMissing { // the rest of a copy that has come behind its program
								err = fmt.Errorf("%w: %w", spool.ErrMissing, err)
							}
							return err
						}
					})
				case what < 7:
					m.logs("the disk is full")
					m.spool.Set(func(s *testspool.Spool) { s.Most = 1 + int64(random.IntN(300)) })
				case what < 8:
					m.logs("the server is frozen")
					m.server.set(func() {
						if m.server.hangs[""] == nil {
							m.server.hangs[""] = make(chan struct{})
						}
					})
				case what < 9:
					m.logs("the database is full")
					e.fills(noRoom)
				default:
					m.works()
					m.steps.set(func() { m.steps.shut = nil })
					e.fills(hasRoom)
					m.spool.Set(func(s *testspool.Spool) { s.Fail, s.Most, s.Slow = nil, 0, nil })
				}
			}
		})
		if life < 3 {
			select {
			case <-e.isDying:
			case <-time.After(2 * time.Minute):
			}
			if isInOrder {
				e.kill() // the programs, and not the engine
				m.works()
				all.Wait()
				e.fills(hasRoom)
				m.spool.Set(func(s *testspool.Spool) { s.Fail, s.Most, s.Slow = nil, 0, nil })
				time.Sleep(20 * time.Second)
				if err := e.common.writes.savesSeen(); err != nil {
					t.Error(err)
				}
			}
			m.mu.Lock()
			hasCrashed = hasCrashed || !isInOrder
			m.mu.Unlock()
			e.dies(!isInOrder && random.IntN(2) == 0)
			m.works()
			all.Wait()
			time.Sleep(time.Minute)
			continue
		}
		time.Sleep(time.Minute)
		e.kill() // the programs, and not the engine
		m.works()
		all.Wait()
		m.works()
		e.fills(hasRoom)
		m.steps.set(func() { m.steps.shut = nil })
		m.spool.Set(func(s *testspool.Spool) { s.Fail, s.Most, s.Slow = nil, 0, nil })
		time.Sleep(20 * time.Second)
		for range 3 {
			if _, err := m.steps.sends(); err != nil {
				t.Error(err)
			}
			time.Sleep(changes.Longest)
		}
		m.checks(e, trash)
		e.common.mu.Lock()
		if w := e.common.writes; len(w.edits) != 0 || len(w.contents) != 0 || len(w.readers) != 0 || e.opened.Load() != 0 {
			t.Errorf("%d changes, %d contents, %d readers and %d files are left", len(w.edits), len(w.contents), len(w.readers), e.opened.Load())
		}
		for n, one := range e.common.writes.contents {
			t.Errorf("file %d of %s: %d handles, placed %v, nameless %v, %v, %+v", n, one.row.At.Path, len(one.handles), one.isPlaced, one.isNameless, one.failed, one.row)
		}
		e.common.mu.Unlock()
		e.common.Close()
		close(e.release)
		time.Sleep(5 * time.Second)
		e.db.Close()
	}
	time.Sleep(time.Hour)
	if t.Failed() {
		t.Log(strings.Join(m.log, "\n"))
	}
}

// checks looks for everything that somebody has saved.
func (m *modelWorld) checks(e *modelEngine, trash []string) {
	files := m.spool.Files()
	listed := []string{}
	err := e.db.Read(context.Background(), func(tx *sql.Tx) error {
		all, err := changes.All(tx)
		for _, c := range all {
			listed = append(listed, files[c.Whole])
			if c.HasPlace() {
				m.Errorf("%s is still %s: %+v", c.At.Path, c.State, c)
			}
		}
		return err
	})
	if err != nil {
		m.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.server.mu.Lock()
	defer m.server.mu.Unlock()
	have := map[string]bool{}
	for path, f := range m.server.files {
		if f.kind != wire.File {
			continue
		}
		text := string(f.data)
		have[text] = true
		if is := m.texts[text]; is == nil && len(text) != cutTo || is != nil && !is.isOther && !is.isWhole && text != "" && !slices.Contains(listed, text) {
			m.Errorf("the server has %q at %s, which nobody has written like this", text, path)
		}
	}
	for _, text := range slices.Concat(trash, listed) {
		have[text] = true
	}
	for text, is := range m.texts {
		if (is.isWhole || is.isOther) && !is.replaced && !have[text] {
			m.Errorf("%q, saved at %v at %s, is lost (of the other computer: %v)", text, is.at, is.path, is.isOther)
		}
	}
}
