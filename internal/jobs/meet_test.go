package jobs

import (
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/net/webdav"
	"modernc.org/sqlite"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestMeet plays with all parts of a run together: the look, the plan, the choices, the start, the real queue with files on a real disk, and the
// memory. People work in both folders, lists fail or hide names, some prove nothing, a clock is shifted, the engine crashes before any of its
// transactions, and somebody chooses at random. It asks what the model of internal/compare asks:
//
//   - Is every content that was there still at one of the sides or in the trash, and is the original as it was?
//   - Does the plan name every difference, and is what it says about a file true?
//   - Has the run done exactly what its rows say, and does each step that has failed say something that has really happened?
//   - Does each line of the memory stand for two files with one content?
//   - Has a run without a person touched nothing that only the target has ever had?
//   - Is the next plan empty in the end, and are both sides the same, but for what somebody has left?
//
// FILEBRIDGE_MODEL_RUNS sets the number of worlds, and FILEBRIDGE_MODEL_FIRST the first one.
func TestMeet(t *testing.T) {
	number := func(name, usual string) int {
		n, err := strconv.Atoi(cmp.Or(os.Getenv(name), usual))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	first, runs := number("FILEBRIDGE_MODEL_FIRST", "0"), number("FILEBRIDGE_MODEL_RUNS", "12")
	runtime := meetRuntime(t)
	var met sync.Map
	t.Run("worlds", func(t *testing.T) {
		for seed := first; seed < first+runs; seed++ {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				w := newMeetWorld(t, runtime, uint64(seed), &met)
				w.plays()
			})
		}
	})
	if testing.Verbose() {
		counts := map[string]int64{}
		met.Range(func(what, n any) bool { counts[what.(string)] = n.(*atomic.Int64).Load(); return true })
		for _, what := range slices.Sorted(maps.Keys(counts)) {
			t.Logf("%6d %s", counts[what], what)
		}
	}
}

// meetServers are the backends of all worlds.
type meetServers struct {
	*rcl.Runtime
	connections *store.Memory
}

// connects makes a connection to a server for a folder of this computer. WebDAV shows the time of an upload in place of that of the file.
func (m *meetServers) connects(t *testing.T, id, kind, dir string) (s3 *s3test.Server) {
	t.Helper()
	c := store.Connection{ID: id, Label: id, Type: kind}
	switch kind {
	case "sftp":
		key := testssh.NewKey(t, ssh.KeyAlgoED25519)
		server := testssh.Start(t, testssh.Config{Dir: dir, HostKeys: []ssh.Signer{key}})
		if err := m.connections.Trust(store.TrustedKey{Address: server.Addr(), Type: key.PublicKey().Type(), Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal())}); err != nil {
			t.Fatal(err)
		}
		c.Options = server.Options()
	case "webdav":
		server := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(dir), LockSystem: webdav.NewMemLS()})
		t.Cleanup(server.Close)
		c.Options = map[string]string{"url": server.URL}
	case "s3":
		s3 = s3test.Start(t)
		c.Options = s3.Options()
	}
	var err error
	if c.Options, err = m.Prepare(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := m.connections.Add(c); err != nil {
		t.Fatal(err)
	}
	return s3
}

func meetRuntime(t *testing.T) *meetServers {
	t.Helper()
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, t.TempDir())
	}
	connections := store.NewMemory()
	runtime, err := rcl.Start(rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	return &meetServers{runtime, connections}
}

// meetCrash lets an engine crash: from one of its transactions on, nothing is written down any more.
type meetCrash struct {
	left    atomic.Int64 // transactions until then; 0 is never
	isDead  atomic.Bool
	crashed chan struct{}
}

// commits is called before each transaction ends. SQLite undoes it if the answer is not 0.
func (c *meetCrash) commits() int32 {
	if c.isDead.Load() {
		return 1
	}
	if n := c.left.Load(); n > 0 && c.left.Add(-1) == 0 && c.isDead.CompareAndSwap(false, true) {
		close(c.crashed)
		return 1
	}
	return 0
}

var (
	meetCrashes sync.Map // by the folder of the database
	meetHooks   = sync.OnceFunc(func() {
		sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, name string) error {
			meetCrashes.Range(func(dir, c any) bool {
				if strings.Contains(name, dir.(string)+"/") {
					conn.(sqlite.HookRegisterer).RegisterCommitHook(c.(*meetCrash).commits)
				}
				return true
			})
			return nil
		})
	})
)

// meetSide is one of the two folders, with what its server says otherwise than this disk.
type meetSide struct {
	full string
	at   wire.Location
	kind string // of its server, or "" for this computer
	// store has the files of a side in an object store, with the name of the side in front.
	store *s3test.Server
	// isStore: this disk counts as one that has no real folders.
	isStore bool
	// provesNot: its lists prove nothing, and nobody can ask for one name, as over FTP. hasStamps: its lists have one for each file.
	provesNot, hasStamps bool
	// hidden are names that the list of a folder lacks although it says that it is complete, lost those that it admits to lack, and denied
	// are folders that cannot be read. Their paths are relative to the side.
	hidden, lost, denied map[string]bool
}

// meetFiles are the files of this computer as the two sides show them.
type meetFiles struct {
	*transfer.Files
	queue.OnePlace
	w *meetWorld
}

func (f *meetFiles) side(at wire.Location) (*meetSide, string) {
	for _, s := range f.w.sides {
		if at.Connection == s.at.Connection && (at.Path == s.at.Path || strings.HasPrefix(at.Path, s.at.Path+"/")) {
			return s, strings.TrimPrefix(strings.TrimPrefix(at.Path, s.at.Path), "/")
		}
	}
	return &meetSide{}, at.Path
}

// stamped adds the stamp that the server of a side would show.
func (f *meetFiles) stamped(s *meetSide, e wire.Entry) wire.Entry {
	if !s.hasStamps || e.Kind != wire.File {
		return e
	}
	if text, err := os.ReadFile(f.w.fullOf(s, e.Path)); err == nil {
		sum := sha256.Sum256(text)
		e.Stamp = "s:" + hex.EncodeToString(sum[:6])
	}
	return e
}

func (f *meetFiles) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	s, path := f.side(at)
	l, err := f.Files.List(ctx, at)
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	if err != nil {
		return l, err
	}
	if s.denied[path] {
		return wire.Listing{}, wire.Errorf(wire.CodeRemoteDenied, "you may not read %q", path)
	}
	l.Complete = l.Complete && !s.provesNot
	var all []wire.Entry
	for _, e := range l.Entries {
		switch at := joined(path, e.Name); {
		case s.lost[at]:
			l.Lost, l.Complete = "one name cannot be read", false
		case !s.hidden[at]:
			all = append(all, f.stamped(s, e))
		}
	}
	l.Entries = all
	return l, nil
}

func (f *meetFiles) one(at wire.Location, e wire.Entry, err error) (wire.Entry, error) {
	s, _ := f.side(at)
	return f.stamped(s, e), err
}
func (f *meetFiles) Stat(ctx context.Context, at wire.Location) (wire.Entry, error) {
	e, err := f.Files.Stat(ctx, at)
	return f.one(at, e, err)
}
func (f *meetFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	e, err := f.Files.Look(ctx, at)
	return f.one(at, e, err)
}
func (f *meetFiles) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if s, _ := f.side(at); s.provesNot {
		return wire.Entry{}, errors.ErrUnsupported
	}
	e, err := f.Files.Detail(ctx, at)
	return f.one(at, e, err)
}
func (f *meetFiles) Upload(ctx context.Context, u queue.Upload, progress func(queue.Progress)) (queue.Receipt, error) {
	if err := f.refuses(u.Target); err != nil {
		return queue.Receipt{}, err
	}
	r, err := f.Files.Upload(ctx, u, progress)
	if s, _ := f.side(u.Target); err == nil && s.hasStamps && r.Shown != nil {
		shown := *r.Shown
		shown.Stamp = "s:" + r.Content()[:12]
		r.Shown = &shown
	}
	return r, err
}

// refuses is for what the target does not take.
func (f *meetFiles) refuses(at wire.Location) error {
	s, path := f.side(at)
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	if s != f.w.sides[1] || !f.w.refused[f.w.key(path)] {
		return nil
	}
	return wire.Errorf(wire.CodeCannotWrite, "the target does not take %q", path)
}

// lost is the error of a call that has done its work, if the answer gets lost. The caller has to find out by looking.
func (f *meetFiles) lost(what string, err error) error {
	if err != nil || f.w.answers.Load() <= 0 || f.w.answers.Add(-1) != 0 {
		return err
	}
	f.w.meets("an answer is lost: " + what)
	f.w.says("the answer to %s is lost", what)
	return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
}
func (f *meetFiles) Move(ctx context.Context, m queue.Move) error {
	if err := f.refuses(wire.Location{Connection: m.Connection, Path: m.To}); err != nil {
		return &queue.Refused{Err: err, Lasting: true}
	}
	return f.lost("a rename", f.Files.Move(ctx, m))
}
func (f *meetFiles) MakeFolder(ctx context.Context, at wire.Location) error {
	if err := f.refuses(at); err != nil {
		return err
	}
	return f.lost("a new folder", f.Files.MakeFolder(ctx, at))
}
func (f *meetFiles) Commit(ctx context.Context, u queue.Upload, r queue.Receipt) error {
	return f.lost("the new name of a copy", f.Files.Commit(ctx, u, r))
}
func (f *meetFiles) Replace(ctx context.Context, u queue.Upload, r queue.Receipt, old queue.Old) (queue.Kept, error) {
	kept, err := f.Files.Replace(ctx, u, r, old)
	return kept, f.lost("a replacement", err)
}
func (f *meetFiles) TrashFolder(ctx context.Context, folder wire.Location, operation string) (string, error) {
	path, err := f.Files.TrashFolder(ctx, folder, operation)
	return path, f.lost("a new folder in the trash", err)
}
func (f *meetFiles) Facts(ctx context.Context, at wire.Location) (queue.Facts, error) {
	facts, err := f.Files.Facts(ctx, at)
	s, _ := f.side(at)
	facts.Folders = facts.Folders && !s.isStore
	if facts.Proves = facts.Proves && !s.provesNot; s.hasStamps {
		facts.Sees = "stamp"
	}
	return facts, err
}
func (f *meetFiles) Names(ctx context.Context, at wire.Location) (queue.Names, error) {
	n, err := f.Files.Names(ctx, at)
	n.CaseUnknown = n.CaseUnknown || f.w.caseUnknown
	return n, err
}
func (f *meetFiles) Space(context.Context, wire.Location) (wire.Space, error) {
	return wire.Space{}, nil
}
func (f *meetFiles) Lists(at wire.Location) (string, int)                 { return at.Connection, 4 }
func (f *meetFiles) MayBeSide(context.Context, wire.Location, bool) error { return nil }
func (f *meetFiles) User(wire.Location) (string, error)                   { return "", nil }
func (f *meetFiles) KeepsOut(context.Context, wire.Location, []string) (map[string]string, error) {
	return nil, nil
}

// meetFile is a file on the disk.
type meetFile struct {
	text string
	time time.Time
}

// meetIsTrash reports whether a path leads through a trash of ours.
func meetIsTrash(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), names.IsTrash)
}

type meetWorld struct {
	pauses *rand.Rand // for the pauses for everything, or nil
	paused int        // how often everything was paused so far
	*testing.T
	seed    uint64
	random  *rand.Rand
	met     *sync.Map
	runtime *meetServers
	dir     string // of the database
	sides   [2]*meetSide
	mode    wire.Mode
	job     string
	clock   time.Time
	count   int
	crashes int // of the run
	// caseUnknown: nobody can say whether "a" and "A" are two names. ignoresCase: they are one on the disk of a side, as on a Mac and on Windows.
	caseUnknown bool
	ignoresCase bool
	wasInA      map[string]bool // every content that A has ever had
	old         []meetFile      // for people who put something back
	touched     map[string]bool // the keys of the paths at which somebody has done something since the last look
	during      map[string]bool // the same while the run was at work
	gone        map[string]bool // the contents that somebody has written over or deleted since the first step
	left        map[string]meetLeft
	isLarge     bool
	isShifted   bool // since the last run, the clock of the target, and nothing else has happened

	mu      sync.Mutex      // for what the calls read of the sides
	refused map[string]bool // the keys of what the target does not take
	// answers is after how many calls that change something the answer of one is lost; 0 is never.
	answers atomic.Int64

	telling sync.Mutex // for the two below
	waited  string
	history []string

	crash   *meetCrash
	db      *state.DB
	queue   *queue.Service
	service *Service
}

// meetLeft is what somebody has left as it is, by its key.
type meetLeft struct {
	is [2]*meetFile
}

// newMeetWorld makes the world of a number. Of ten of them, six have a server at one side.
func newMeetWorld(t *testing.T, runtime *meetServers, seed uint64, met *sync.Map) *meetWorld {
	kinds := [2]string{}
	if i := seed % 10; i >= 1 && i <= 6 {
		kinds[(i-1)%2] = []string{"s3", "sftp", "webdav"}[(i-1)/2]
	}
	w := makeMeetWorld(t, runtime, seed, met, kinds)
	w.mode = []wire.Mode{wire.ModeMirror, wire.ModeMirror, wire.ModeCopy}[w.random.IntN(3)]
	w.caseUnknown = w.has(20) && !w.ignoresCase
	for i, s := range w.sides {
		s.provesNot, s.hasStamps = w.has(10+5*i), w.has(20)
		if s.store != nil { // it has its own, and its lists hide nothing
			s.provesNot, s.hasStamps = false, false
		}
	}
	return w
}

func makeMeetWorld(t *testing.T, runtime *meetServers, seed uint64, met *sync.Map, kinds [2]string) *meetWorld {
	meetHooks()
	random := rand.New(rand.NewPCG(seed, 31))
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &meetWorld{T: t, seed: seed, random: random, met: met, runtime: runtime, dir: t.TempDir(), clock: time.Date(2026, 3, 1, 12, 0, 0, 123_456_700, time.UTC),
		wasInA: map[string]bool{}, touched: map[string]bool{}, during: map[string]bool{}, gone: map[string]bool{}, left: map[string]meetLeft{}}
	for i, name := range []string{"Documents", "backup"} {
		s := &meetSide{full: filepath.Join(base, name), hidden: map[string]bool{}, lost: map[string]bool{}, denied: map[string]bool{}}
		if err := os.Mkdir(s.full, 0o700); err != nil {
			t.Fatal(err)
		}
		if s.kind = kinds[i]; s.kind != "" {
			s.at = wire.Location{Connection: fmt.Sprintf("c_%s_%d_%d", s.kind, seed, i), Path: name}
			if s.store = runtime.connects(t, s.at.Connection, s.kind, base); s.store != nil {
				s.at.Path = s3test.Bucket + "/" + name
			}
			w.sides[i] = s
			w.meets("a side is a server: " + s.kind)
			continue
		}
		path, _ := names.InBuiltIn(filepath.ToSlash(s.full), names.HasDrives)
		place, err := runtime.OnDrive(wire.Location{Connection: wire.LocalID, Path: path})
		if err != nil {
			t.Fatal(err)
		}
		s.at = place.Location
		w.sides[i] = s
		is, err := transfer.New(runtime.Runtime).Names(t.Context(), s.at)
		if err != nil {
			t.Fatal(err)
		}
		w.ignoresCase = w.ignoresCase || is.IgnoreCase
	}
	t.Cleanup(func() {
		if t.Failed() || os.Getenv("FILEBRIDGE_MODEL_TELLS") != "" {
			t.Logf("world %d, %s, case unknown %v, a %v %v, b %v %v:\n%s", seed, w.mode, w.caseUnknown, w.sides[0].provesNot, w.sides[0].hasStamps, w.sides[1].provesNot, w.sides[1].hasStamps, strings.Join(w.history, "\n"))
		}
	})
	if seed%3 == 1 { // with a luck of its own, so that all else in these worlds stays as it was
		w.pauses = rand.New(rand.NewPCG(seed, 77))
	}
	w.opens()
	t.Cleanup(func() { w.closes() })
	return w
}

func (w *meetWorld) has(percent int) bool { return w.random.IntN(100) < percent }
func (w *meetWorld) says(format string, args ...any) {
	w.telling.Lock()
	defer w.telling.Unlock()
	w.history = append(w.history, fmt.Sprintf(format, args...))
}
func (w *meetWorld) meets(what string) {
	n, _ := w.met.LoadOrStore(what, new(atomic.Int64))
	n.(*atomic.Int64).Add(1)
}
func (w *meetWorld) key(path string) string {
	return keyOfPath(compare.Key(w.caseUnknown || w.ignoresCase), path)
}

// opens starts an engine, and crashes ends one of which nothing gets into the database any more.
func (w *meetWorld) opens() {
	w.crash = &meetCrash{crashed: make(chan struct{})}
	meetCrashes.Store(w.dir, w.crash)
	var err error
	if w.db, err = teststate.Open(w.dir); err != nil {
		w.Fatal(err)
	}
	files, quiet := &meetFiles{Files: transfer.New(w.runtime.Runtime), w: w}, slog.New(slog.DiscardHandler)
	if w.queue, err = queue.Open(w.db, files, files, quiet); err != nil {
		w.Fatal(err)
	}
	s := newService(Config{DB: w.db, Files: files, Queue: w.queue, Logger: quiet, Now: time.Now})
	s.working.most = 1 + w.random.IntN(5)
	if err := s.begin(context.Background()); err != nil {
		w.Fatal(err)
	}
	w.service = s
}

func (w *meetWorld) closes() {
	if w.service == nil {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	err := errors.Join(w.service.Close(ctx), w.queue.Close(ctx), w.db.Close())
	meetCrashes.Delete(w.dir)
	if w.service = nil; err != nil && !w.crash.isDead.Load() {
		w.Errorf("the engine does not end: %v", err)
	}
}

// hears notes for what a run waits.
func (w *meetWorld) hears(reason *wire.ErrorPayload) {
	if reason == nil {
		return
	}
	w.telling.Lock()
	defer w.telling.Unlock()
	if text := string(reason.Code) + " " + reason.Message; text != w.waited {
		w.waited = text
		w.history = append(w.history, "the run waits: "+text)
	}
}

func (w *meetWorld) opensAgain() {
	w.closes()
	w.opens()
}

// survives begins a new engine if the last one has crashed.
func (w *meetWorld) survives() bool {
	select {
	case <-w.crash.crashed:
		w.meets("the engine crashes")
		w.says("the engine crashes")
		w.crashes++
		w.opensAgain()
		if w.has(30) { // once more
			w.crash.left.Store(int64(1 + w.random.IntN(20)))
		}
		return true
	default:
		return false
	}
}

func (w *meetWorld) fullOf(s *meetSide, path string) string {
	return filepath.Join(s.full, filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(path, s.at.Path), "/")))
}

// tree returns the files of a side, its folders, and the contents in its trash.
func (w *meetWorld) tree(i int) (files map[string]meetFile, folders map[string]bool, trash map[string]bool) {
	files, folders, trash = map[string]meetFile{}, map[string]bool{}, map[string]bool{}
	root := w.sides[i].full
	if store := w.sides[i].store; store != nil {
		for key, all := range store.Versions() {
			path, isOurs := strings.CutPrefix(key, filepath.Base(root)+"/")
			if !isOurs || len(all) == 0 || all[0].IsMarker {
				continue
			}
			if meetIsTrash(path) {
				trash[all[0].Content] = true
			} else {
				files[path] = meetFile{all[0].Content, all[0].Time}
			}
			for above, _ := lastOfPath(path); above != ""; above, _ = lastOfPath(above) {
				folders[above] = !meetIsTrash(above) // a folder is there as long as our trash is in it
			}
		}
		maps.DeleteFunc(folders, func(_ string, is bool) bool { return !is })
		return files, folders, trash
	}
	err := filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) { // a run is at work
			return nil
		}
		if err != nil || full == root {
			return err
		}
		path, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		path = filepath.ToSlash(path)
		if d.IsDir() {
			folders[path] = !meetIsTrash(path)
			return nil
		}
		text, err := os.ReadFile(full)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if meetIsTrash(path) {
			trash[string(text)] = true
		} else {
			files[path] = meetFile{string(text), info.ModTime()}
		}
		return nil
	})
	if err != nil {
		w.Fatal(err)
	}
	maps.DeleteFunc(folders, func(_ string, is bool) bool { return !is })
	return files, folders, trash
}

// everything returns the contents that are somewhere.
func (w *meetWorld) everything() map[string]bool {
	all := map[string]bool{}
	for i := range w.sides {
		files, _, trash := w.tree(i)
		for _, f := range files {
			all[f.text] = true
		}
		maps.Copy(all, trash)
	}
	return all
}

// People.

var meetNames = []string{"a", "b", "c", "d", "e f", "é"}

func (w *meetWorld) name() string {
	name := meetNames[w.random.IntN(len(meetNames))]
	if w.isLarge && w.has(60) {
		name = fmt.Sprintf("f%02d", w.random.IntN(60))
	}
	switch n := w.random.IntN(30); {
	case n == 0:
		return name + ".tmp" // a rule leaves these out
	case n == 1:
		return ".DS_Store"
	case n < 4 && w.caseUnknown:
		return strings.ToUpper(name)
	case n == 4 && name == "é":
		return "e\u0301"
	}
	return name
}

func (w *meetWorld) somePath() string {
	path := w.name()
	for w.has(55) && strings.Count(path, "/") < 3 {
		path = strings.TrimSuffix(path, ".tmp") + "/" + w.name()
	}
	return path
}

func (w *meetWorld) pick(all []string) string {
	if len(all) == 0 {
		return ""
	}
	return all[w.random.IntN(len(all))]
}

// touches notes where somebody does something.
func (w *meetWorld) touches(path string) {
	w.touched[w.key(path)], w.during[w.key(path)] = true, true
}

// takesAway deletes something as people do, with all that is in it.
func (w *meetWorld) takesAway(full string) {
	_ = filepath.WalkDir(full, func(at string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if text, err := os.ReadFile(at); err == nil {
				w.gone[string(text)] = true
			}
		}
		return nil
	})
	_ = os.RemoveAll(full)
}

// puts writes a file, also in the place of a folder or below a file.
func (w *meetWorld) puts(i int, path string, f meetFile) {
	if s := w.sides[i]; s.store != nil {
		for at := path; at != ""; at, _ = lastOfPath(at) {
			w.drops(s, at, at == path)
		}
		delete(w.gone, f.text)
		s.store.Put(filepath.Base(s.full)+"/"+path, f.text)
		w.notesFile(i, path, f)
		return
	}
	full := filepath.Join(w.sides[i].full, filepath.FromSlash(path))
	for above := filepath.Dir(full); above != w.sides[i].full; above = filepath.Dir(above) {
		if info, err := os.Lstat(above); err == nil && !info.IsDir() {
			w.takesAway(above)
		}
	}
	var err error
	for tries := 0; tries < 20; tries++ { // a run that is at work can put something into a folder while somebody takes that away
		w.takesAway(full)
		delete(w.gone, f.text)
		err = errors.Join(os.MkdirAll(filepath.Dir(full), 0o700), os.WriteFile(full+"~", []byte(f.text), 0o600), os.Chtimes(full+"~", f.time, f.time), os.Rename(full+"~", full))
		if info, statErr := os.Lstat(full); err == nil || statErr != nil || !info.IsDir() {
			break
		}
	}
	if err != nil {
		w.Fatal(err)
	}
	w.notesFile(i, path, f)
}

// drops takes an object away, and all that is in a folder with its name.
func (w *meetWorld) drops(s *meetSide, path string, withFolder bool) {
	for key, text := range s.store.Objects() {
		at, isOurs := strings.CutPrefix(key, filepath.Base(s.full)+"/")
		if isOurs && (at == path || withFolder && strings.HasPrefix(at, path+"/")) {
			w.gone[text] = true
			s.store.Delete(key)
		}
	}
}

func (w *meetWorld) notesFile(i int, path string, f meetFile) {
	if w.old = append(w.old, f); i == 0 {
		w.wasInA[f.text] = true
	}
	w.touches(path)
	w.says("%c: %s is %q, %s", 'a'+rune(i), path, f.text, f.time.Format("02 15:04:05.000"))
}

func (w *meetWorld) newFile() meetFile {
	w.count++
	w.clock = w.clock.Add(time.Duration(61+w.random.IntN(40))*time.Minute + time.Duration(w.random.IntN(60_000))*time.Millisecond)
	return meetFile{fmt.Sprintf("%04d", w.count) + strings.Repeat("x", w.random.IntN(3)), w.clock}
}

// edits is one thing that somebody does at one of the sides.
func (w *meetWorld) edits() {
	i := 0
	if w.has(30) {
		i = 1
	}
	files, folders, _ := w.tree(i)
	paths := slices.Sorted(maps.Keys(files))
	takesAway := func(path string) {
		if s := w.sides[i]; s.store != nil {
			w.drops(s, path, true)
		} else {
			w.takesAway(filepath.Join(s.full, filepath.FromSlash(path)))
		}
	}
	at := func(path string) string { return filepath.Join(w.sides[i].full, filepath.FromSlash(path)) }
	path := w.pick(paths)
	switch n := w.random.IntN(100); {
	case n < 25 || path == "":
		w.puts(i, w.somePath(), w.newFile())
	case n < 42:
		w.puts(i, path, w.newFile())
	case n < 55:
		takesAway(path)
		w.touches(path)
		w.says("%c: %s is deleted", 'a'+rune(i), path)
	case n < 68: // another name, with its time
		to := w.somePath()
		if w.has(50) && strings.Contains(to, "/") {
			_, name := lastOfPath(path)
			to = to[:strings.LastIndexByte(to, '/')+1] + name
		}
		if strings.HasPrefix(path, to+"/") {
			return // the folder would go with it
		}
		f := files[path]
		takesAway(path)
		w.touches(path)
		w.says("%c: %s goes to %s", 'a'+rune(i), path, to)
		w.puts(i, to, f)
		if twice := w.somePath(); w.has(25) && !strings.HasPrefix(twice+"/", to+"/") && !strings.HasPrefix(to, twice+"/") {
			w.puts(i, twice, f) // two new files with one content are no rename
		}
	case n < 76:
		folder := w.pick(slices.Sorted(maps.Keys(folders)))
		if folder == "" {
			return
		}
		takesAway(folder)
		w.touches(folder)
		w.says("%c: the folder %s is deleted", 'a'+rune(i), folder)
	case n < 82:
		folder, to := w.pick(slices.Sorted(maps.Keys(folders))), w.somePath()
		if folder == "" || strings.HasPrefix(to+"/", folder+"/") || w.sides[i].store != nil {
			return
		}
		if _, err := os.Lstat(at(to)); err == nil || os.MkdirAll(filepath.Dir(at(to)), 0o700) != nil {
			return
		}
		if os.Rename(at(folder), at(to)) != nil {
			return
		}
		w.touches(folder)
		w.touches(to)
		w.says("%c: the folder %s goes to %s", 'a'+rune(i), folder, to)
	case n < 88: // from a backup
		w.puts(i, w.somePath(), w.old[w.random.IntN(len(w.old))])
	case n < 92:
		f := files[path]
		f.time = w.newFile().time
		w.puts(i, path, f)
	case n < 96: // the same at the other side, with another time
		f := files[path]
		if w.has(70) {
			f.time = w.newFile().time
		}
		w.puts(1-i, path, f)
	case w.sides[i].store != nil: // which has no empty folders
	default:
		folder := w.somePath() + "/new"
		for above := filepath.Dir(at(folder)); above != w.sides[i].full; above = filepath.Dir(above) {
			if info, err := os.Lstat(above); err == nil && !info.IsDir() {
				return
			}
		}
		_ = os.MkdirAll(at(folder), 0o700)
		w.touches(folder)
		w.says("%c: the folder %s is new", 'a'+rune(i), folder)
	}
}

// lies changes what the lists of the sides show.
func (w *meetWorld) lies() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, s := range w.sides {
		s.hidden, s.lost, s.denied = map[string]bool{}, map[string]bool{}, map[string]bool{}
		files, folders, _ := w.tree(i)
		all := append(slices.Sorted(maps.Keys(files)), slices.Sorted(maps.Keys(folders))...)
		if len(all) == 0 {
			continue
		}
		for range w.random.IntN(3) {
			path := all[w.random.IntN(len(all))]
			switch w.random.IntN(3) {
			case 0:
				if s.hasStamps || s.store != nil { // a stamp is of a store, and those do not hide anything
					continue
				}
				s.hidden[path] = true
				w.meets("a list hides a name")
				w.says("%c: the lists hide %s", 'a'+rune(i), path)
			case 1:
				s.lost[path] = true
				w.meets("a list says that it lacks a name")
				w.says("%c: the lists say that they lack %s", 'a'+rune(i), path)
			default:
				if folders[path] {
					s.denied[path] = true
					w.meets("a folder cannot be read")
					w.says("%c: %s cannot be read", 'a'+rune(i), path)
				}
			}
		}
	}
}

// choosesRefused lets the target not take some of what the original has.
func (w *meetWorld) choosesRefused() {
	files, folders, _ := w.tree(0)
	target, _, _ := w.tree(1)
	old := map[string]bool{} // what the target has under another name, too
	for path, f := range target {
		old[f.text] = old[f.text] || files[path].text != f.text
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refused = map[string]bool{}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if _, isThere := target[path]; !isThere && old[files[path].text] && w.has(50) {
			w.refused[w.key(path)] = true
			w.says("b: it does not take %s", path)
		}
	}
	all := append(slices.Sorted(maps.Keys(files)), slices.Sorted(maps.Keys(folders))...)
	for range w.random.IntN(4) {
		if path := w.pick(all); path != "" {
			w.refused[w.key(path)] = true
			w.says("b: it does not take %s", path)
		}
	}
}

func (w *meetWorld) tellsTheTruth() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.sides {
		s.hidden, s.lost, s.denied = map[string]bool{}, map[string]bool{}, map[string]bool{}
	}
	w.refused = nil
}

// shifts gives all files of the target another hour, as a disk with FAT does after a journey.
func (w *meetWorld) shifts() {
	files, _, _ := w.tree(1)
	for path, f := range files {
		at := f.time.Add(time.Hour)
		if err := os.Chtimes(filepath.Join(w.sides[1].full, filepath.FromSlash(path)), at, at); err != nil {
			w.Fatal(err)
		}
	}
	w.says("b: the clock is one hour later")
}

func (w *meetWorld) plays() {
	count := 4 + w.random.IntN(14)
	if w.isLarge = w.has(20); w.isLarge {
		count = 60
	}
	for range count {
		w.puts(0, w.somePath(), w.newFile())
	}
	for range w.random.IntN(6) {
		w.edits()
	}
	j, err := w.service.Add(w.Context(), wire.NewJob{Name: "Backup", A: w.sides[0].at, B: w.sides[1].at, Mode: w.mode, LeaveOut: []string{"*.tmp"}})
	if err != nil {
		w.Fatal(err)
	}
	w.job = j.ID
	for range 2 + w.random.IntN(3) {
		if w.has(40) {
			w.lies()
		}
		if w.has(30) {
			w.choosesRefused()
		}
		w.tour(false)
		if w.Failed() {
			return
		}
		w.tellsTheTruth()
		if w.isShifted = w.isLarge && w.has(40) && w.sides[1].store == nil; w.isShifted {
			w.shifts()
			continue
		}
		for range w.random.IntN(6) {
			w.edits()
		}
	}
	w.ends()
}

// datesFolders gives each folder a time of its own. This test makes them all in one second, and two folders with the same list and the same times
// count as one that can be seen in two ways.
func (w *meetWorld) datesFolders() {
	for i, s := range w.sides {
		if s.store != nil {
			continue
		}
		_, folders, _ := w.tree(i)
		for n, path := range slices.Sorted(maps.Keys(folders)) {
			at := w.clock.Add(time.Duration(-1000*(i+1)-n) * time.Minute)
			if err := os.Chtimes(filepath.Join(s.full, filepath.FromSlash(path)), at, at); err != nil {
				w.Fatal(err)
			}
		}
	}
}

// asks makes a request, once more if the engine has crashed meanwhile.
func (w *meetWorld) asks(do func(s *Service) error) error {
	for {
		err := do(w.service)
		if err == nil || !w.survives() {
			return err
		}
	}
}

func (w *meetWorld) until(id string, is func(r wire.Run) bool) (r wire.Run) {
	w.Helper()
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(3 * time.Millisecond) {
		w.survives()
		w.pausesAll()
		err := w.asks(func(s *Service) (err error) { r, err = s.Run(w.Context(), id); return err })
		w.hears(r.Reason)
		switch {
		case err != nil:
			w.Fatal(err)
		case is(r):
			return r
		case time.Now().After(end) || r.State == wire.RunEnded:
			parts, err := w.queue.Parts(w.Context(), id)
			w.says("the parts: %s, %v", pack(parts), err)
			w.shows(w.plan(id))
			w.Fatalf("the run is %+v, %+v", r, r.Reason)
		}
	}
}

// pausesAll pauses everything now and then for a moment, and lets it go on.
func (w *meetWorld) pausesAll() {
	if w.pauses == nil || w.pauses.IntN(12) > 0 {
		return
	}
	var err error
	if is := w.queue.Paused(); is.Paused {
		_, err = w.queue.ResumeAll(w.Context())
	} else if w.paused >= 10 { // a copy over WebDAV begins anew after each one, so with one after the other it would never end
		return
	} else if _, err = w.queue.PauseAll(w.Context(), wire.NewPause{}); err == nil {
		w.paused++
		w.meets("a pause for everything")
	}
	if err != nil && !w.crash.isDead.Load() {
		w.Errorf("the pause for everything: %v", err)
	}
}

func meetIsReady(r wire.Run) bool  { return r.State == wire.RunReady || r.State == wire.RunEnded }
func meetHasEnded(r wire.Run) bool { return r.State == wire.RunEnded }

// meetPlan is what a run says about itself.
type meetPlan struct {
	run     run
	rows    []meetRow
	byKey   map[string][]meetRow
	folders map[string]folder
	leftOut func(path string, isFolder bool) compare.Out
	left    map[string]compare.Line // the lines of the memory, by the keys of their paths
	lines   map[string]compare.Line
}

type meetRow struct {
	entry
	path string // the key
}

func (r meetRow) does() bool {
	return slices.Contains([]compare.Step{compare.StepCopy, compare.StepMove, compare.StepDelete}, r.step)
}

func (w *meetWorld) plan(id string) *meetPlan {
	w.Helper()
	p := &meetPlan{byKey: map[string][]meetRow{}, folders: map[string]folder{}, left: map[string]compare.Line{}, lines: map[string]compare.Line{}}
	err := w.db.Read(w.Context(), func(tx *sql.Tx) (err error) {
		var j job
		if p.run, j, err = findRun(tx, "id = ?", id); err != nil {
			return err
		}
		all, err := list(tx, scanFolder, "SELECT "+folderColumns+" FROM folders WHERE run = ?", p.run.n)
		if err != nil {
			return err
		}
		paths := map[int64]string{}
		for _, f := range all {
			p.folders[f.path], paths[f.n] = f, f.path
		}
		rows, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries WHERE run = ? ORDER BY n", p.run.n)
		if err != nil {
			return err
		}
		for _, e := range rows {
			row := meetRow{e, joined(paths[e.folder], e.key)}
			p.rows, p.byKey[row.path] = append(p.rows, row), append(p.byKey[row.path], row)
		}
		if p.leftOut, err = compare.Patterns(p.run.jobAs.LeaveOut, p.run.jobAs.WithSystemFiles); err != nil {
			return err
		}
		folders, err := list(tx, scanOne[string], "SELECT folder FROM memory WHERE job = ?", j.n)
		for _, f := range folders {
			lines, err := readLines(tx, j.n, f, p.run.key())
			if err != nil {
				return err
			}
			for key, line := range lines {
				if p.lines[joined(f, key)] = line; line.Left {
					p.left[joined(f, key)] = line
				}
			}
		}
		return err
	})
	if err != nil {
		w.Fatal(err)
	}
	return p
}

// meetSides are both folders at one moment.
type meetSides struct {
	files   [2]map[string]meetFile
	folders [2]map[string]bool
	byKey   [2]map[string][]string // the paths of files and folders
}

func (w *meetWorld) now() (now meetSides) {
	for i := range w.sides {
		now.files[i], now.folders[i], _ = w.tree(i)
		now.byKey[i] = map[string][]string{}
		for path := range now.files[i] {
			now.byKey[i][w.key(path)] = append(now.byKey[i][w.key(path)], path)
		}
		for path := range now.folders[i] {
			now.byKey[i][w.key(path)] = append(now.byKey[i][w.key(path)], path)
		}
	}
	return now
}

// isDoubtful reports whether the lists have not said the truth about a path, or about what is around it.
func (w *meetWorld) isDoubtful(path string) bool {
	for _, s := range w.sides {
		for _, all := range []map[string]bool{s.hidden, s.lost, s.denied} {
			for at := range all {
				if key := w.key(at); path == key || strings.HasPrefix(path, key+"/") || strings.HasPrefix(key, path+"/") {
					return true
				}
			}
		}
	}
	return false
}

func meetAbove(path string) (all []string) {
	for path, _ = lastOfPath(path); path != ""; path, _ = lastOfPath(path) {
		all = append(all, path)
	}
	return all
}

// isTold checks what a new plan says about each file, before anybody has chosen anything.
func (w *meetWorld) isTold(p *meetPlan, now meetSides) {
	w.Helper()
	isAmbiguous := func(path string) bool {
		for _, at := range append(meetAbove(path), path) {
			if len(now.byKey[0][at]) > 1 || len(now.byKey[1][at]) > 1 {
				return true
			}
		}
		return false
	}
	at := func(i int, path string) (f meetFile, isFile, isFolder bool) {
		if len(now.byKey[i][path]) == 0 {
			return f, false, false
		}
		f, isFile = now.files[i][now.byKey[i][path][0]]
		return f, isFile, !isFile
	}
	isLeft := func(path string) bool { _, is := p.left[path]; return is }
	keys := map[string]string{}
	for i := range w.sides {
		for path := range now.files[i] {
			keys[w.key(path)] = path
		}
	}
	for key, path := range keys {
		if p.leftOut(path, false) != compare.In || w.isDoubtful(key) || isAmbiguous(key) {
			continue
		}
		a, inA, isFolderA := at(0, key)
		b, inB, isFolderB := at(1, key)
		rows, isAbove := p.byKey[key], false
		for _, above := range meetAbove(key) { // the row of a folder can speak for all that is in it
			_, isFileA, _ := at(0, above)
			_, isFileB, _ := at(1, above)
			isAbove = isAbove || isLeft(above) || isFileA || isFileB || slices.ContainsFunc(p.byKey[above], func(r meetRow) bool { return r.group == compare.GroupLeft || !inA && r.group != "" })
		}
		switch {
		case inA && inB && a.text != b.text && w.isUnseen(p, key, a, b): // "Known gaps"
			w.meets("an edit that nobody can see")
		case inA && inB && a.text == b.text, len(rows) > 0 && rows[0].group != "", isLeft(key), isAbove:
		case len(rows) > 0 && rows[0].step == compare.StepNone && slices.ContainsFunc(p.rows, func(r meetRow) bool { return r.other == rows[0].n }): // renamed
		default:
			w.Errorf("the plan does not name %s: A has %v %q %v, B %v %q %v, the row is %+v", path, inA, a.text, isFolderA, inB, b.text, isFolderB, rows)
		}
	}
	for _, r := range p.rows {
		if w.isDoubtful(r.path) || isAmbiguous(r.path) || r.group == "" || r.group == compare.GroupLeft {
			continue
		}
		a, inA, isFolderA := at(0, r.path)
		b, inB, isFolderB := at(1, r.path)
		isRight := false
		switch r.group {
		case compare.GroupNew, compare.GroupReturns:
			isRight = (inA || isFolderA) && !inB && !isFolderB
		case compare.GroupMoved:
			from := p.byN(r.other)
			b, _, _ := at(1, from.path)
			isRight = inA && !inB && !isFolderB && a.text == b.text
		case compare.GroupGone, compare.GroupOnlyThere:
			isRight = !inA && !isFolderA && (inB || isFolderB)
		case compare.GroupKind:
			isRight = inA && isFolderB || inB && isFolderA
		default:
			isRight = inA && inB
		}
		if !isRight {
			w.Errorf("the plan says that %s is %s: A has %v %q %v, B %v %q %v", r.path, r.group, inA, a.text, isFolderA, inB, b.text, isFolderB)
		}
	}
	if w.isShifted {
		w.isOnlyShifted(p, now)
	}
	w.isCounted(p)
}

// isOnlyShifted checks that a clock is no change, if enough files show that it is one.
func (w *meetWorld) isOnlyShifted(p *meetPlan, now meetSides) {
	w.Helper()
	pairs, shifted := 0, 0
	for path, line := range p.lines {
		if line.Kind != wire.File || line.Left || len(now.byKey[1][path]) != 1 || w.isDoubtful(path) || line.B.Time == nil {
			continue
		}
		pairs++
		if b := now.files[1][now.byKey[1][path][0]]; b.time.Sub(line.B.Time.Time) == time.Hour {
			shifted++
		}
	}
	if shifted < 24 || shifted*20 < pairs*19 || w.sides[1].hasStamps {
		return
	}
	w.meets("a clock is shifted")
	for _, r := range p.rows {
		if !slices.Contains([]compare.Group{compare.GroupChanged, compare.GroupOlder, compare.GroupOtherChanged, compare.GroupUnclear}, r.group) || len(now.byKey[0][r.path]) != 1 || len(now.byKey[1][r.path]) != 1 {
			continue
		}
		a, b := now.files[0][now.byKey[0][r.path][0]], now.files[1][now.byKey[1][r.path][0]]
		// What nobody could read in the last run can be behind by two shifts.
		if a.text == b.text && r.line != nil && !r.line.Left && r.line.B.Time != nil && b.time.Sub(r.line.B.Time.Time) == time.Hour && r.line.A.Time != nil && r.line.A.Time.Equal(a.time) {
			w.Errorf("only the clock of the target is another one, and the plan has %s in the group %s", r.path, r.group)
		}
	}
}

// isAlsoThere is for a name of the target beside another one that counts as the same: then the original has only that one.
func (r meetRow) isAlsoThere(p *meetPlan) bool { return len(p.byKey[r.path]) > 1 }

// isUnseen reports whether each side still shows what the memory has, on a server that shows the time of the upload. All files of one run can have the same
// one there, so another file of the same size in their place cannot be seen.
func (w *meetWorld) isUnseen(p *meetPlan, path string, a, b meetFile) bool {
	line, isKnown := p.lines[path]
	is := isKnown && !line.Left && line.Kind == wire.File && w.sides[0].kind+w.sides[1].kind == "webdav"
	return is && compare.Again(line.A, w.print(0, a), 0) == compare.Same && compare.Again(line.B, w.print(1, b), 0) == compare.Same
}

func (p *meetPlan) byN(n int64) meetRow {
	i := slices.IndexFunc(p.rows, func(r meetRow) bool { return r.n == n })
	if i < 0 {
		return meetRow{}
	}
	return p.rows[i]
}

// isCounted compares the numbers of a plan with its rows.
func (w *meetWorld) isCounted(p *meetPlan) {
	w.Helper()
	type group struct {
		group string
		to    string
	}
	want, got, steps := map[group]int64{}, map[group]int64{}, int64(0)
	for _, r := range p.rows {
		if r.group == "" {
			continue
		}
		if r.does() && r.whole == 0 {
			steps++
		}
		at := group{string(r.group), string(r.to)}
		if want[at] += 0; r.kind != wire.Folder || r.group == compare.GroupLeft || r.group == compare.GroupKind || len(r.choices) == 0 && p.folders[r.path].n == 0 {
			want[at]++
		}
	}
	for _, g := range p.run.numbers.Groups {
		got[group{g.Group, g.To}] = g.Files
	}
	if !maps.Equal(want, got) || steps != p.run.numbers.Steps.Total {
		w.Errorf("the plan counts %v with %d steps, and its rows are %v with %d", got, p.run.numbers.Steps.Total, want, steps)
	}
}

// chooses lets a person say something about the plan.
func (w *meetWorld) chooses(id string, now meetSides) {
	w.Helper()
	for range w.random.IntN(5) {
		p := w.plan(id)
		if p.run.stage != stageReady {
			return
		}
		can := slices.DeleteFunc(slices.Clone(p.rows), func(r meetRow) bool { return len(r.choices) == 0 || r.state != entryOpen })
		if len(can) == 0 {
			return
		}
		r := can[w.random.IntN(len(can))]
		choice := r.choices[w.random.IntN(len(r.choices))]
		c := wire.Choose{IDs: []string{fmt.Sprint("e_", r.n)}, Choice: shownChoice(choice)}
		isSame := r.a.Entry != nil && r.b.Entry != nil && len(now.byKey[0][r.path]) == 1 && len(now.byKey[1][r.path]) == 1 && now.files[0][now.byKey[0][r.path][0]].text == now.files[1][now.byKey[1][r.path][0]].text
		switch {
		case choice == compare.ChoiceSame && !isSame, choice == compare.ChoiceNever && w.has(70):
			continue
		case choice != compare.ChoiceSame && choice != compare.ChoiceNever && w.has(25):
			c = wire.Choose{Group: string(r.group), To: string(r.to), Choice: c.Choice}
		}
		w.says("somebody chooses %q for %s (%s), group %q", c.Choice, r.path, r.group, c.Group)
		w.meets("somebody chooses " + c.Choice)
		if err := w.asks(func(s *Service) error { _, err := s.Choose(w.Context(), id, c); return err }); err != nil {
			if c.Group == "" && wire.CodeOf(err) == wire.CodeBadRequest && strings.Contains(err.Error(), "is left out for good") {
				continue
			}
			w.Fatalf("%+v for %+v: %v", c, r, err)
		}
		w.until(id, meetIsReady)
		after := w.plan(id)
		w.isCounted(after)
		if after.run.stage != stageReady {
			return
		}
		switch now := after.byN(r.n); {
		case c.Group != "":
		case choice == compare.ChoiceRead:
			if (now.state == entryDone) != isSame {
				w.Errorf("somebody has read %s, the two are the same: %v, and the row is %+v", r.path, isSame, now)
			}
		case now.choice == "" && now.whole == stopped: // something around it does not let it happen
		case choice == compare.ChoiceDo && now.hasFolder() && (now.group == "" || now.group == compare.GroupLeft): // somebody has left something in it, and it stays with that
		case now.choice != choice:
			w.Errorf("somebody has chosen %q for %s, and it has %q", choice, r.path, now.choice)
		}
		if (choice == compare.ChoiceLeave || choice == compare.ChoiceNever) && c.Group == "" && r.hasFolder() { // its box stands for all that is in it
			for _, in := range after.rows {
				if strings.HasPrefix(in.path, r.path+"/") && in.does() && in.state == entryOpen {
					w.Errorf("%s was left out, and %s in it has the step %s", r.path, in.path, in.step)
				}
			}
		}
		if w.Failed() {
			return
		}
	}
}

// tour is one run with everything around it. It returns what the plan was before anybody has chosen.
func (w *meetWorld) tour(isCalm bool) *meetPlan {
	w.Helper()
	isUnseen := !isCalm && w.has(20)
	w.says("a run, without a person: %v", isUnseen)
	// After a crash, a request to a server can still be on its way, and the queue waits for minutes before it asks for the same again.
	if hasServer := w.sides[0].kind+w.sides[1].kind != ""; !isCalm && w.has(50) && !hasServer {
		w.crash.left.Store(int64(1 + w.random.IntN(70)))
	}
	// Neither does it here with a server whose answer was lost. On this computer it asks again after some seconds.
	if w.answers.Store(0); !isCalm && w.has(20) && w.sides[0].kind+w.sides[1].kind == "" {
		w.answers.Store(int64(1 + w.random.IntN(6)))
	}
	if isCalm {
		w.tellsTheTruth()
	}
	w.touched, w.during, w.gone, w.crashes = map[string]bool{}, map[string]bool{}, map[string]bool{}, 0
	w.datesFolders()
	then, before := w.now(), w.everything()
	var begun wire.Run
	if err := w.asks(func(s *Service) (err error) { begun, err = s.Compare(w.Context(), w.job, isUnseen); return err }); err != nil {
		w.Fatal(err)
	}
	var first *meetPlan
	if !isUnseen {
		r := w.until(begun.ID, meetIsReady)
		first = w.plan(begun.ID)
		if r.Result == wire.ResultStopped {
			w.crash.left.Store(0)
			w.says("it is stopped: %+v", r.Reason)
			w.meets("a run is stopped before its plan")
			if r.Reason != nil && !(r.Reason.Code == wire.CodeInternal && w.crashes >= mostStarts) {
				w.Errorf("nothing was wrong: %+v", r.Reason)
			}
			return first
		}
		if r.State == wire.RunReady {
			w.isTold(first, then)
			if w.Failed() {
				w.shows(first)
				return first
			}
			if !isCalm {
				w.chooses(begun.ID, then)
			}
			if !isCalm && w.has(30) {
				for range 1 + w.random.IntN(3) {
					w.edits()
				}
				then, before = w.now(), w.everything()
			}
			w.during, w.gone = map[string]bool{}, map[string]bool{}
			w.starts(begun.ID, isCalm)
		}
	}
	r := w.until(begun.ID, meetHasEnded)
	w.crash.left.Store(0)
	w.survives()
	p := w.plan(begun.ID)
	w.says("it has ended as %s, %d done, %d failed, brakes %+v", r.Result, r.Steps.Done, r.Steps.Failed, r.Brakes)
	w.isDone(p, then, before, isUnseen)
	if w.isRemembered(p); w.Failed() {
		w.shows(p)
	}
	return first
}

// starts begins the work, and now and then pauses it or gives it up.
func (w *meetWorld) starts(id string, isCalm bool) {
	w.Helper()
	p := w.plan(id)
	if p.run.stage != stageReady {
		return
	}
	c := wire.StartRun{Seen: seenOf(p.run)}
	for _, b := range p.run.brakes {
		w.meets("the brake " + b.Kind)
		if slices.Contains(c.Accept, b.Kind) || slices.Contains(c.Hold, b.Kind) {
			continue
		}
		if isCalm || isForAll(b.Brake) || w.has(50) {
			c.Accept = append(c.Accept, b.Kind)
		} else {
			c.Hold = append(c.Hold, b.Kind)
		}
	}
	if isForAny := slices.ContainsFunc(p.run.brakes, func(b answered) bool { return isForAll(b.Brake) }); !isCalm && (w.has(5) || isForAny && w.has(50)) {
		w.says("somebody gives it up")
		if err := w.asks(func(s *Service) error { _, err := s.Cancel(w.Context(), id); return err }); err != nil {
			w.Fatal(err)
		}
		return
	}
	w.says("it begins, %+v", c)
	err := w.asks(func(s *Service) error { _, err := s.Start(w.Context(), id, c); return err })
	if err != nil {
		if now := w.plan(id); now.run.stage == stageReady {
			w.Fatal(err)
		}
	}
	if !isCalm && w.has(30) {
		w.meets("somebody works in the folders during the run")
		w.says("while it is at work:")
		for range 1 + w.random.IntN(4) {
			time.Sleep(time.Duration(w.random.IntN(8000)) * time.Microsecond)
			w.edits()
		}
	}
	if !isCalm && w.has(20) {
		time.Sleep(time.Duration(w.random.IntN(20_000)) * time.Microsecond)
		does := []func(s *Service) error{
			func(s *Service) error { _, err := s.Pause(w.Context(), id); return err },
			func(s *Service) error { _, err := s.Resume(w.Context(), id); return err },
		}
		w.says("somebody pauses it")
		if w.has(30) {
			w.says("and gives it up")
			does[1] = func(s *Service) error { _, err := s.Cancel(w.Context(), id); return err }
		}
		for _, do := range does {
			if err := w.asks(do); err != nil {
				w.Fatal(err)
			}
		}
	}
}

// isDone compares both sides with what the rows of a run say, beginning with how they were right before the first step.
func (w *meetWorld) isDone(p *meetPlan, then meetSides, before map[string]bool, isUnseen bool) {
	w.Helper()
	now := w.now()
	isAt := func(all map[string]bool, path string) bool {
		for at := range all {
			if at == path || strings.HasPrefix(at, path+"/") || strings.HasPrefix(path, at+"/") {
				return true
			}
		}
		return false
	}
	for _, both := range [][2]meetSides{{then, now}, {now, then}} {
		for path, f := range both[0].files[0] {
			if other := both[1].files[0][path]; (other.text != f.text || !other.time.Equal(f.time)) && !isAt(w.during, w.key(path)) {
				w.Errorf("the original has changed: %s was %+v, and is %+v", path, then.files[0][path], now.files[0][path])
			}
		}
	}
	is := w.everything()
	for text := range before {
		if !is[text] && !w.gone[text] {
			w.Errorf("%q is nowhere any more", text)
		}
	}
	files := maps.Clone(then.files[1])
	in := func(path string) string { return strings.TrimPrefix(strings.TrimPrefix(path, w.sides[1].at.Path), "/") }
	from := func(s *compare.Saved) string {
		return strings.TrimPrefix(strings.TrimPrefix(string(s.Path), w.sides[0].at.Path), "/")
	}
	goes := func(path string) {
		maps.DeleteFunc(files, func(at string, _ meetFile) bool { return at == path || strings.HasPrefix(at, path+"/") })
	}
	hasHappened := func(r meetRow) bool { // also if it was in the trash when somebody has found something new in it
		return r.whole == 0 && (r.state == entryDone || r.state == entryFailed && r.step == compare.StepDelete && r.result != nil && r.result.Trash != "")
	}
	checksOld := func(r meetRow, path string) {
		if old, isThere := then.files[1][path]; isUnseen && isThere && !w.wasInA[old.text] {
			w.Errorf("nobody has looked, and %s with %q goes, which only the target has ever had", r.path, old.text)
		}
	}
	for _, step := range []compare.Step{compare.StepMove, compare.StepCopy, compare.StepDelete} {
		for _, r := range p.rows {
			if r.step != step || !hasHappened(r) && !(r.step == compare.StepCopy && r.whole == 0 && r.result != nil && r.result.Trash != "") {
				continue
			}
			w.meets("done: " + string(r.group))
			switch {
			case step == compare.StepMove:
				old := in(string(p.byN(r.other).b.Entry.Path))
				files[from(r.a.Entry)] = files[old]
				delete(files, old)
			case step == compare.StepDelete:
				if r.kind == wire.Folder {
					w.meets("a folder goes as a whole")
				}
				checksOld(r, in(string(r.b.Entry.Path)))
				goes(in(string(r.b.Entry.Path)))
				if len(then.byKey[0][r.path]) > 0 && len(now.byKey[0][r.path]) > 0 && !isAt(w.during, r.path) && !r.isAlsoThere(p) {
					w.Errorf("%s was deleted, and the original has it", r.path)
				}
			default:
				path := from(r.a.Entry)
				if r.b.Entry != nil {
					path = in(string(r.b.Entry.Path))
					checksOld(r, path)
					goes(path)
				}
				if r.state == entryDone && r.a.Entry.Kind == wire.File {
					files[path] = then.files[0][from(r.a.Entry)]
				}
			}
		}
	}
	texts := func(files map[string]meetFile) map[string]string {
		all := map[string][]string{}
		for path, f := range files {
			all[w.key(path)] = append(all[w.key(path)], f.text)
		}
		is := map[string]string{}
		for key, texts := range all {
			slices.Sort(texts)
			is[key] = strings.Join(texts, ", ")
		}
		return is
	}
	want, got := texts(files), texts(now.files[1])
	isLoose := func(key string) bool { // somebody has been there, or at the old name of a file
		return isAt(w.during, key) || slices.ContainsFunc(p.byKey[key], func(r meetRow) bool { return r.other != 0 && isAt(w.during, p.byN(r.other).path) }) ||
			slices.ContainsFunc(p.rows, func(r meetRow) bool { return r.other != 0 && p.byN(r.other).path == key && isAt(w.during, r.path) })
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if want[key] != got[key] && !isLoose(key) {
			w.Errorf("the target has %q as %s, and by its rows it should have %q", got[key], key, want[key])
		}
	}
	for key, text := range got {
		if _, isWanted := want[key]; !isWanted && !isLoose(key) {
			w.Errorf("the target has %s with %q, and no row says that", key, text)
		}
	}

	isTouched := func(path string) bool { return isAt(w.touched, path) || w.isDoubtful(path) }
	w.keepsLastCopies(p)
	hasEnded := p.run.result == wire.ResultDone || p.run.result == wire.ResultNeedsYou
	failed := map[string]bool{}
	for _, r := range p.rows {
		if r.state == entryFailed {
			failed[r.path] = true
		}
	}
	for _, r := range p.rows {
		path := r.path
		isExplained := isTouched(path) || w.refused[path] || r.other != 0 && isTouched(p.byN(r.other).path) || slices.ContainsFunc(meetAbove(path), func(at string) bool { return failed[at] }) ||
			slices.ContainsFunc(p.rows, func(o meetRow) bool { // a file in it should have got another name, and has not
				return o.state == entryFailed && o.other != 0 && strings.HasPrefix(p.byN(o.other).path, path+"/")
			})
		switch {
		case r.state == entryFailed && (r.result == nil || r.result.Error == nil):
			w.Errorf("%s has failed, and nobody knows why", path)
		case r.state == entryFailed && !isExplained:
			w.Errorf("%s has failed, and nobody has done anything there: %+v", path, r.result.Error)
		case r.state == entryFailed:
			w.meets("a step finds something else than the plan")
		case r.state == entryGiven:
			w.Errorf("%s is still given to a part", path)
		case r.state == entryLeft:
			if w.meets("a last copy stays"); r.result == nil || r.result.Error == nil || !failed[path] && !slices.ContainsFunc(p.rows, func(o meetRow) bool { return o.n != r.n && o.state != entryDone && o.trace != "" }) {
				w.Errorf("%s is left, and nobody knows why: %+v", path, r.entry)
			}
		case hasEnded && r.state == entryOpen && r.does() && r.whole == 0:
			isHeld := slices.ContainsFunc(p.run.brakes, func(b answered) bool { return b.Answer != answerAccept })
			isWaiting := r.trace != "" && slices.ContainsFunc(p.rows, func(o meetRow) bool { return o.trace == r.trace && o.n != r.n && o.state != entryDone })
			if !isHeld && !isWaiting {
				w.Errorf("%s was not done, and nobody knows why: %+v", path, r.entry)
			}
			if w.meets("a brake holds something back"); isWaiting {
				w.meets("a deletion waits for the new name of its file")
			}
		}
	}
}

// keepsLastCopies asks for each file that was deleted whether one with its trace has not come to the target: it could have been the last copy of that one.
func (w *meetWorld) keepsLastCopies(p *meetPlan) {
	w.Helper()
	inKind := func(r meetRow) bool { // it needs a place that has to be made free, so nobody can wait for it
		return r.group == compare.GroupKind || slices.ContainsFunc(meetAbove(r.path), func(at string) bool {
			return slices.ContainsFunc(p.byKey[at], func(r meetRow) bool { return r.group == compare.GroupKind })
		})
	}
	for _, o := range p.rows {
		if o.trace == "" || o.state != entryFailed || o.step != compare.StepCopy && o.step != compare.StepMove {
			continue
		}
		for _, r := range p.rows {
			if r.trace != o.trace || r.step != compare.StepDelete || strings.HasPrefix(r.path, o.path+"/") {
				continue
			}
			if r.state != entryDone {
				w.meets("a file does not come, and what can be its last copy stays")
				continue
			}
			if by := p.byN(r.whole); r.whole == 0 || by.step == compare.StepDelete || !inKind(o) && w.sides[1].store == nil && !w.sides[1].isStore {
				w.Errorf("%s was deleted, and it can be the last copy of %s, which has not come", r.path, o.path)
			}
		}
	}
}

// print is what the list of a side shows of a file.
func (w *meetWorld) print(i int, f meetFile) compare.Print {
	size, s := int64(len(f.text)), w.sides[i]
	if s.store != nil { // the time in its lists is that of the upload, and nobody compares it
		sum := md5.Sum([]byte(f.text))
		return compare.Print{Size: &size, Stamp: rcl.TagStamp(hex.EncodeToString(sum[:]))}
	}
	print := compare.Print{Size: &size, Time: &compare.Moment{Time: f.time}}
	if s.kind != "" { // these show whole seconds
		print.Time.Time = f.time.Truncate(time.Second)
	}
	if s.hasStamps {
		sum := sha256.Sum256([]byte(f.text))
		print.Stamp = "s:" + hex.EncodeToString(sum[:6])
	}
	return print
}

// isRemembered checks the memory: if both sides still show what a line says, they have one content.
func (w *meetWorld) isRemembered(p *meetPlan) {
	w.Helper()
	now := w.now()
	for path, line := range p.lines {
		if line.Left || line.Kind != wire.File || len(now.byKey[0][path]) != 1 || len(now.byKey[1][path]) != 1 {
			continue
		}
		a, inA := now.files[0][now.byKey[0][path][0]]
		b, inB := now.files[1][now.byKey[1][path][0]]
		if !inA || !inB || a.text == b.text {
			continue
		}
		if compare.Again(line.A, w.print(0, a), 0) == compare.Same && compare.Again(line.B, w.print(1, b), 0) == compare.Same && !w.isUnseen(p, path, a, b) {
			w.Errorf("the memory says that %s is the same, and A has %q and B %q", path, a.text, b.text)
		}
	}
}

// ends lets some calm runs do what is left to do. Then nothing is left, or the plan says why.
func (w *meetWorld) ends() {
	w.Helper()
	w.says("the end")
	for range 3 {
		if w.tour(true); w.Failed() {
			return
		}
	}
	last := w.tour(true)
	if w.Failed() || last == nil {
		return
	}
	if n := last.run.numbers.Steps.Total; n != 0 {
		w.Errorf("there is still something to do in the end: %d", n)
		w.shows(last)
	}
}

// shows writes down all rows, for whoever has to find out what was wrong.
func (w *meetWorld) shows(p *meetPlan) {
	found := func(f compare.Found) string {
		if f.Entry == nil {
			return fmt.Sprintf("{%d %q}", f.State, f.Why)
		}
		size, at := int64(-1), ""
		if f.Entry.Size != nil {
			size = *f.Entry.Size
		}
		if f.Entry.Time != nil {
			at = f.Entry.Time.Format("02 15:04:05.000")
		}
		return fmt.Sprintf("{%d %s %d %s %s %q}", f.State, f.Entry.Kind, size, at, f.Entry.Stamp, f.Why)
	}
	for _, path := range slices.Sorted(maps.Keys(p.folders)) {
		f := p.folders[path]
		w.says("  folder %d %q a=%v b=%v %s %q looked=%+v inside=%+v", f.n, f.path, f.aPath != nil, f.bPath != nil, f.state, f.why, f.looked, f.inside)
	}
	for _, r := range p.rows {
		why := ""
		if r.result != nil && r.result.Error != nil {
			why = r.result.Error.Message
		}
		w.says("  row %d %s %s a=%s b=%s line=%v group=%s step=%s to=%s choice=%q of %q whole=%d other=%d %s %s trace=%q", r.n, r.path, r.kind, found(r.a), found(r.b), pack(r.line), r.group, r.step, r.to, r.choice, r.choices, r.whole, r.other, r.state, why, r.trace)
	}
}
