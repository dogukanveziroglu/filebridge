package compare

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Two folders in memory, in which people write, rename, delete and put back files, also between any two steps of a run. The sides are not the
// same: they keep times more or less exactly or not at all, take "a" and "A" for one name or for two, have stamps, refuse some names, or have
// lists that prove nothing. Lists fail or lack names, and some lie about it. Runs end anywhere, also before their last result is written down,
// and the memory gets lost. Some runs have a person who takes, leaves and keeps both, and others have nobody.
//
// The rules come from this package. The work itself is a small piece of the test, as docs/design/sync.md has it in the sections 4, 5 and 8,
// and it asks after every step what the design promises:
//   - every content that was there is still at one of the sides or in the trash;
//   - nothing was deleted or replaced that the plan had not shown, or that had changed since;
//   - nothing was deleted because of a list that proves nothing;
//   - without a memory nobody has won, and a run without a person has left what rule 6 names;
//   - what the plan counts is what was done;
//   - without further edits the next plan is empty in the end, and the sides are the same, except in the mode copy.
//
// FILEBRIDGE_MODEL_RUNS sets the number of worlds, and FILEBRIDGE_MODEL_FIRST the first one. The same number is always the same world.
func TestModel(t *testing.T) {
	t.Parallel()
	number := func(name string, usual uint64) uint64 {
		n, err := strconv.ParseUint(cmp.Or(os.Getenv(name), fmt.Sprint(usual)), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	first, runs := number("FILEBRIDGE_MODEL_FIRST", 0), number("FILEBRIDGE_MODEL_RUNS", modelRuns)
	var next, bad atomic.Uint64
	var mu sync.Mutex
	met := map[string]int{}
	var all sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		all.Go(func() {
			own := map[string]int{}
			for bad.Load() < 3 {
				n := next.Add(1) - 1
				if n >= runs {
					break
				}
				if modelPlays(first+n, own, nil) == "" {
					continue
				}
				bad.Add(1)
				var steps []string // only now, because words take longer than all the rest
				why := modelPlays(first+n, own, &steps)
				t.Errorf("world %d: %s\n\n%s\n\nFILEBRIDGE_MODEL_FIRST=%d FILEBRIDGE_MODEL_RUNS=1 shows it again",
					first+n, why, strings.Join(steps, "\n"), first+n)
			}
			mu.Lock()
			defer mu.Unlock()
			for what, n := range own {
				met[what] += n
			}
		})
	}
	all.Wait()
	if testing.Verbose() {
		for _, what := range slices.Sorted(maps.Keys(met)) {
			t.Logf("%8d %s", met[what], what)
		}
	}
	if t.Failed() || runs < modelRuns {
		return
	}
	// A model that never comes to a place says nothing about it.
	for _, what := range modelMeets {
		if met[what] == 0 {
			t.Errorf("no world had this: %s", what)
		}
	}
}

// modelRuns takes about ten seconds on a small computer.
const modelRuns = 40_000

// modelMeets has the groups of the plan in each mode, and other things that have to happen in some world.
var modelMeets = []string{
	"copy: new", "copy: returns", "copy: changed", "copy: other_changed", "copy: older", "copy: unclear", "copy: gone", "copy: only_there",
	"copy: kind", "copy: left",
	"mirror: new", "mirror: returns", "mirror: changed", "mirror: other_changed", "mirror: older", "mirror: unclear", "mirror: gone",
	"mirror: only_there", "mirror: kind", "mirror: left", "mirror: moved",
	"both: new", "both: returns", "both: changed", "both: conflict", "both: unclear", "both: gone", "both: kind", "both: left", "both: moved",
	"merge: new", "merge: returns", "merge: changed", "merge: conflict", "merge: unclear", "merge: left",
	"a side is an object store", "a folder goes as a whole", "a person leaves out one file of a folder that goes",
	"a deletion waits for the new name of its file", "a run without a person leaves a question", "a run ends in the middle", "a result is lost",
	"the memory is lost", "a file takes the place of its folder", "a person leaves a file and a folder with one name",
	"a person lets a folder and a file change places in the mode copy", "a step finds something else than the plan", "a gap that the design names",
	"an edit that only a stamp shows",
}

// modelPlays is the life of one world. It returns what was wrong, or "". Every group that it met is counted in met, and steps gets its steps in
// words, unless it is nil.
func modelPlays(number uint64, met map[string]int, steps *[]string) (why string) {
	w := &modelWorld{
		random: rand.New(rand.NewPCG(number, 13)), met: met, steps: steps, now: time.Date(2026, 3, 1, 12, 0, 0, 123_456_700, time.UTC),
		memory: map[string][]byte{}, truth: map[string]modelTruth{}, hidden: map[[2]string]bool{},
	}
	defer func() {
		switch err := recover().(type) {
		case nil:
		case modelWrong:
			why = string(err)
		case modelGap:
			w.meets("a gap that the design names")
		default:
			stack := make([]byte, 4096)
			why = fmt.Sprintf("panic: %v\n%s", err, stack[:runtime.Stack(stack, false)])
		}
	}()
	w.begins(number)
	for range 2 + w.random.IntN(4) {
		for range w.random.IntN(6) {
			w.edits()
		}
		if w.has(5) {
			w.loses()
		}
		if w.has(5) {
			w.changesRules()
		}
		w.runs(w.has(60), false)
	}
	w.ends()
	return ""
}

// modelWrong ends a world, and modelGap ends it without a mistake, because from here on nobody who trusts times could be right.
type (
	modelWrong string
	modelGap   struct{}
)

type modelWorld struct {
	random *rand.Rand
	met    map[string]int
	steps  *[]string
	now    time.Time
	count  int // of the contents so far

	mode        wire.Mode
	keepBoth    bool
	movesAlways bool // renames are looked for also where nothing is deleted; the design does not say it
	savesClocks bool
	hasFolders  bool // both sides have real ones, so they are compared
	ignoreCase  bool // one of the sides takes "a" and "A" for one, or nobody knows it
	files       []string
	folders     []string
	sides       [2]*modelSide

	rules  []string          // of the job
	nevers map[string]string // by the key of a path: the line that leaves out exactly this
	memory map[string][]byte // by the key of a folder, as the database has it
	truth  map[string]modelTruth
	packed []time.Time // the times of archives, which all of their files have
	// Two contents that nobody can tell apart who trusts times, see "Known gaps". They count as one at the end.
	hidden map[[2]string]bool
	run    int
}

// modelTruth is what was really there when a line was written.
type modelTruth struct {
	at     [2]*modelNode // nil if there was nothing
	rough  [2]bool       // its time is from the receipt of a copy
	isLeft bool
}

// has says whether a side has what it had then, by its content. If the result of a copy was lost, the memory still has the file before it, and
// on a rough clock the new one can look the same. That is no danger: it came from the other side, where the memory sees the change. No person
// makes such an edit here.
func (was modelTruth) has(i int, n *modelNode) bool { return !was.isLeft && was.had(i, n) }

// had is the same also for what somebody has left as it was.
func (was modelTruth) had(i int, n *modelNode) bool {
	then := was.at[i]
	return then != nil && n != nil && then.kind == n.kind &&
		(then.text == n.text || n.isCopy && then.size == n.size && then.time.Sub(n.time).Abs() <= 2*time.Second)
}

// modelNode is something at a side.
type modelNode struct {
	kind   wire.EntryKind
	text   string // no two contents have the same, but all empty files have ""
	size   int64
	time   time.Time // as exactly as the side keeps it
	isDead bool      // a link that leads nowhere
	isCopy bool      // a run has written it, and no stamp says so
}

type modelSide struct {
	name       Side
	root       string // where it is in its connection
	step       time.Duration
	listStep   time.Duration // a list can show times less exactly
	keepsTimes bool          // of a copy
	ignoreCase bool
	proves     bool
	hasStamps  bool
	hasLinks   bool
	isStore    bool   // a folder is only there as long as a file is in it, and lists have no times
	hash       string // the type, or ""
	refuses    string // no name can have this
	nodes      map[string]*modelNode
	trash      []string
	past       map[string][]modelPast // by the key of a path: what this side has shown there
	versions   []modelVersion         // that were once there
	moved      []string               // the new names that runs have given
}

type modelPast struct {
	size  int64
	time  time.Time
	text  string
	rough bool // from the receipt of a copy, so the memory can take it for a time that is almost the same
	moved bool // by a run, so the memory has no stamp of it until the next look
}

type modelVersion struct {
	path string
	node *modelNode
}

func (w *modelWorld) has(percent int) bool { return w.random.IntN(100) < percent }

func (w *modelWorld) fails(format string, args ...any) {
	panic(modelWrong(fmt.Sprintf(format, args...)))
}

func (w *modelWorld) says(format string, args ...any) {
	if w.steps != nil {
		*w.steps = append(*w.steps, fmt.Sprintf(format, args...))
	}
}

func (w *modelWorld) key(path string) string { return names.Key(path, w.ignoreCase) }

func modelPick[T any](w *modelWorld, from []T) T { return from[w.random.IntN(len(from))] }

func modelJoin(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + "/" + name
}

func modelSplit(path string) (folder, name string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

func modelOther(s Side) Side {
	if s == A {
		return B
	}
	return A
}

func modelIndex(s Side) int {
	if s == B {
		return 1
	}
	return 0
}

// The sides.

func (n *modelNode) words() string {
	switch {
	case n == nil:
		return "nothing"
	case n.kind == wire.File:
		return fmt.Sprintf("%q with %d bytes of %s", n.text, n.size, n.time.Format("02 15:04:05.9999999"))
	case n.isDead:
		return "a link that leads nowhere"
	}
	return "a " + string(n.kind)
}

func (s *modelSide) paths() []string { return slices.Sorted(maps.Keys(s.nodes)) }

// find returns what a program finds with this name, and how it is written there.
func (s *modelSide) find(path string) (string, *modelNode) {
	if n := s.nodes[path]; n != nil || !s.ignoreCase {
		return path, n
	}
	key := names.Key(path, true)
	for is, n := range s.nodes {
		if names.Key(is, true) == key {
			return is, n
		}
	}
	return path, nil
}

// tree has a path and all that is below it.
func (s *modelSide) tree(path string) []string {
	return slices.DeleteFunc(s.paths(), func(is string) bool { return is != path && !strings.HasPrefix(is, path+"/") })
}

func (s *modelSide) shown(n *modelNode) time.Time { return n.time.Truncate(s.listStep) }

func (s *modelSide) entry(path string, n *modelNode) wire.Entry {
	_, name := modelSplit(path)
	at := s.shown(n)
	e := wire.Entry{Name: name, Path: s.root + "/" + path, Kind: n.kind}
	if !s.isStore {
		e.MTime = &at
	}
	if n.kind == wire.File {
		size := n.size
		e.Size = &size
		if s.hasStamps {
			e.Stamp = "tag-" + n.text
		}
		if s.hash != "" {
			e.Hash = s.hash + ":" + n.text
		}
	}
	return e
}

// looksLike says whether a list shows the same for both. Stamps decide, whatever the time says.
func (s *modelSide) looksLike(a, b *modelNode) bool {
	if a == nil || b == nil || a.kind != b.kind {
		return a == b
	}
	if a.kind == wire.File && s.hasStamps {
		return a.text == b.text
	}
	return a.kind != wire.File || a.size == b.size && s.shown(a).Equal(s.shown(b))
}

// inFolder returns a path with its folder as the side writes it, or "" if there is no such folder.
func (s *modelSide) inFolder(path string) string {
	folder, name := modelSplit(path)
	if is, n := s.find(folder); n != nil && n.kind == wire.Folder {
		return modelJoin(is, name)
	} else if n != nil || folder != "" && !s.isStore {
		return ""
	} else if folder != "" {
		if folder = s.inFolder(folder); folder == "" {
			return ""
		}
		return modelJoin(folder, name)
	}
	return path
}

func (s *modelSide) put(path string, n *modelNode, rough bool) {
	s.nodes[path] = n
	if s.isStore {
		s.makesFolders(path, n.time)
	}
	if n.kind == wire.File {
		key := names.Key(path, true)
		s.past[key] = append(s.past[key], modelPast{size: n.size, time: s.shown(n), text: n.text, rough: rough})
	}
}

func (s *modelSide) remove(path string) {
	if n := s.nodes[path]; n != nil && n.kind == wire.File {
		s.versions = append(s.versions, modelVersion{path, n})
	}
	delete(s.nodes, path)
	s.prunes()
}

// makesFolders makes the folders around a path, as a store does it by itself. It is false if a file is in the way.
func (s *modelSide) makesFolders(path string, at time.Time) bool {
	folder, _ := modelSplit(path)
	if folder == "" {
		return true
	}
	if _, n := s.find(folder); n != nil {
		return n.kind == wire.Folder
	}
	if !s.makesFolders(folder, at) {
		return false
	}
	above, name := modelSplit(folder)
	if above != "" {
		above, _ = s.find(above)
	}
	s.nodes[modelJoin(above, name)] = &modelNode{kind: wire.Folder, time: at}
	return true
}

// prunes takes away the folders of a store in which nothing is any more.
func (s *modelSide) prunes() {
	if !s.isStore {
		return
	}
	for _, path := range slices.Backward(s.paths()) {
		if s.nodes[path].kind == wire.Folder && len(s.tree(path)) == 1 {
			delete(s.nodes, path)
		}
	}
}

// isSeen says whether everybody who looks at a path would see that it has this content now. An edit that changes neither the size nor the time
// is a gap that the design names, and no world has one.
func (s *modelSide) isSeen(path string, n *modelNode) bool {
	if n.kind != wire.File || n.size == 0 {
		return true
	}
	return !slices.ContainsFunc(s.past[names.Key(path, true)], func(p modelPast) bool {
		return (!s.hasStamps || p.moved) && p.size == n.size && p.text != n.text &&
			(s.isStore || p.time.Equal(s.shown(n)) || p.rough && p.time.Sub(n.time).Abs() <= 3*time.Second)
	})
}

// The people.

func (w *modelWorld) begins(number uint64) {
	w.mode = []wire.Mode{wire.ModeCopy, wire.ModeMirror, wire.ModeBoth, wire.ModeMerge}[number%4]
	w.keepBoth = w.has(25) && w.mode != wire.ModeCopy && w.mode != wire.ModeMirror
	w.movesAlways, w.savesClocks = w.has(30), w.has(10)
	w.nevers = map[string]string{}
	for i, name := range []Side{A, B} {
		s := &modelSide{
			name: name, root: []string{"home/Documents", "backup"}[i], nodes: map[string]*modelNode{}, past: map[string][]modelPast{},
			step:       modelPick(w, []time.Duration{100 * time.Nanosecond, time.Microsecond, time.Millisecond, time.Second, 2 * time.Second}),
			keepsTimes: w.has(75), ignoreCase: w.has(30), proves: w.has(80), hasStamps: w.has(20), hasLinks: w.has(30),
			hash: modelPick(w, []string{"", "", "md5", "sha1"}),
		}
		if s.listStep = s.step; w.has(25) {
			s.listStep = max(s.step, time.Second)
		}
		if w.has(25) {
			s.refuses = ":"
		}
		w.sides[i] = s
	}
	if w.hasFolders = !w.has(15); !w.hasFolders {
		s := modelPick(w, w.sides[:])
		s.isStore, s.proves, s.hasStamps, s.keepsTimes, s.ignoreCase, s.hasLinks = true, true, true, false, false, false
		w.meets("a side is an object store")
	}
	for _, s := range w.sides {
		w.ignoreCase = w.ignoreCase || s.ignoreCase || !s.proves // over FTP, nobody can say it
	}
	w.files, w.folders = []string{"a", "b", "c"}, []string{"d", "e"}
	for _, name := range []string{"A", "\u00e9", "e\u0301", "c:d", "x.tmp", ".DS_Store", "fb-abcdefghijklmnopqrstuvwx27.partial", "n*[1]?", "cache"} {
		if w.has(25) {
			w.files = append(w.files, name)
		}
	}
	for _, name := range []string{"D", "a", "cache", names.Trash, "e:f"} {
		if w.has(20) {
			w.folders = append(w.folders, name)
		}
	}
	for _, rule := range []string{"*.tmp", "cache/"} {
		if w.has(50) {
			w.rules = append(w.rules, rule)
		}
	}
	for _, s := range w.sides {
		w.says("%s: steps of %v, %v in lists; copies keep their time: %v; ignores case: %v; lists prove what is gone: %v",
			s.name, s.step, s.listStep, s.keepsTimes, s.ignoreCase, s.proves)
		w.says("   stamps: %v; hashes: %q; links: %v; refuses %q; an object store: %v", s.hasStamps, s.hash, s.hasLinks, s.refuses, s.isStore)
	}
	w.says("mode %s, keep both %v, names without case %v, rules %q", w.mode, w.keepBoth, w.ignoreCase, w.rules)
	for range w.random.IntN(14) {
		w.edits()
	}
}

// passes lets some time go by. Often it is less than one step of a clock.
func (w *modelWorld) passes() {
	limit := modelPick(w, []time.Duration{time.Second, time.Second, 5 * time.Second, 100 * time.Hour})
	w.now = w.now.Add(time.Duration(1+w.random.Int64N(int64(limit/100))) * 100)
}

func (w *modelWorld) somePath(s *modelSide, from []string) string {
	folders := []string{""}
	for _, path := range s.paths() {
		if s.nodes[path].kind == wire.Folder && strings.Count(path, "/") < 2 {
			folders = append(folders, path)
		}
	}
	folder := modelPick(w, folders)
	if s.isStore && strings.Count(folder, "/") < 1 && w.has(30) {
		folder = modelJoin(folder, modelPick(w, w.folders))
	}
	return modelJoin(folder, modelPick(w, from))
}

func (w *modelWorld) someFile(s *modelSide, isAny bool) string {
	paths := slices.DeleteFunc(s.paths(), func(path string) bool { return !isAny && s.nodes[path].kind != wire.File })
	if len(paths) == 0 {
		return ""
	}
	return modelPick(w, paths)
}

func (w *modelWorld) newText() *modelNode {
	n := &modelNode{kind: wire.File, size: modelPick(w, []int64{0, 3, 3, 3, 5, 5}), time: w.now}
	if n.size > 0 {
		w.count++
		n.text = fmt.Sprint("text", w.count)
	}
	return n
}

// puts is what somebody does who saves a file at a side. It is false if the side or the world does not take it.
func (w *modelWorld) puts(s *modelSide, path string, n modelNode) bool {
	if path = s.inFolder(path); path == "" {
		return false
	}
	if s.refuses != "" && strings.Contains(path, s.refuses) || s.isStore && n.kind == wire.Folder {
		return false
	}
	path, old := s.find(path)
	if old != nil && (old.kind == wire.Folder || n.kind == wire.Folder) {
		return false
	}
	n.time, n.isCopy = n.time.Truncate(s.step), false
	for range 5 {
		if s.isSeen(path, &n) {
			break
		}
		n.time = n.time.Add(4 * time.Second)
	}
	if !s.isSeen(path, &n) {
		return false
	}
	if old != nil {
		s.remove(path)
	}
	s.put(path, &n, false)
	w.says("  at %s, %q is %s", s.name, path, n.words())
	return true
}

func (w *modelWorld) removes(s *modelSide, path string) {
	w.says("  at %s, somebody deletes %q", s.name, path)
	for _, path := range s.tree(path) {
		s.remove(path)
	}
}

func (w *modelWorld) renames(s *modelSide, from, to string) {
	is, old := s.find(to)
	if s.inFolder(to) != to || to == from || strings.HasPrefix(to+"/", from+"/") || s.refuses != "" && strings.Contains(to, s.refuses) ||
		old != nil && is != from && (old.kind != wire.File || s.nodes[from].kind == wire.Folder) {
		return
	}
	paths := s.tree(from)
	for _, path := range paths {
		if !s.isSeen(to+path[len(from):], s.nodes[path]) {
			return
		}
	}
	w.says("  at %s, %q gets the name %q", s.name, from, to)
	if old != nil && is != from {
		s.remove(is)
	}
	moved := map[string]modelNode{}
	for _, path := range paths {
		moved[path] = *s.nodes[path]
		delete(s.nodes, path)
	}
	for _, path := range paths {
		n := moved[path]
		n.isCopy = false
		s.put(to+path[len(from):], &n, false)
	}
	s.prunes()
}

// edits is one thing that somebody does at one of the sides.
func (w *modelWorld) edits() {
	w.passes()
	s := modelPick(w, w.sides[:])
	other := w.sides[1-modelIndex(s.name)]
	if s.isStore && len(s.moved) > 0 && w.has(60) { // the same size, after a run has renamed the file, and no list has a time
		path := modelPick(w, s.moved)
		if old := s.nodes[path]; old != nil && old.size > 0 {
			w.count++
			if w.puts(s, path, modelNode{kind: wire.File, text: fmt.Sprint("text", w.count), size: old.size, time: w.now}) {
				w.meets("an edit that only a stamp shows")
				return
			}
		}
	}
	switch n := w.random.IntN(100); {
	case n < 20:
		w.puts(s, w.somePath(s, w.files), *w.newText())
	case n < 32: // the same name again
		if path := w.someFile(s, false); path != "" {
			w.puts(s, path, *w.newText())
		}
	case n < 42:
		w.puts(s, w.somePath(s, w.folders), modelNode{kind: wire.Folder, time: w.now})
	case n < 52:
		if path := w.someFile(s, false); path != "" {
			w.removes(s, path)
		}
	case n < 56:
		if path := w.someFile(s, true); path != "" {
			w.removes(s, path)
		}
	case n < 66: // something from a backup, with its old time
		if len(s.versions) > 0 {
			v := modelPick(w, s.versions)
			path := v.path
			if folder, _ := modelSplit(path); folder != "" && s.nodes[folder] == nil {
				w.puts(s, folder, modelNode{kind: wire.Folder, time: w.now})
			}
			if w.has(20) {
				path = w.somePath(s, w.files)
			}
			w.puts(s, path, *v.node)
		}
	case n < 78:
		if path := w.someFile(s, w.has(40)); path != "" {
			to := w.somePath(s, w.files)
			if folder, name := modelSplit(path); w.has(40) || s.nodes[path].kind == wire.Folder {
				to = w.somePath(s, []string{name})
				if to == path {
					to = modelJoin(folder, modelPick(w, w.folders))
				}
			}
			w.renames(s, path, to)
		}
	case n < 81: // a second one, with the same time
		if path := w.someFile(s, false); path != "" {
			w.puts(s, w.somePath(s, w.files), *s.nodes[path])
		}
	case n < 84: // the same content, and another time
		if path := w.someFile(s, false); path != "" {
			n := *s.nodes[path]
			n.time = w.now
			w.puts(s, path, n)
		}
	case n < 90: // somebody takes a file to the other side
		if path := w.someFile(s, false); path != "" {
			n := *s.nodes[path]
			if !other.keepsTimes || w.has(30) {
				n.time = w.now
			}
			w.puts(other, path, n)
		}
	case n < 94: // an archive, whose files all have one time
		at := w.now.Truncate(time.Second)
		if len(w.packed) > 0 && w.has(60) {
			at = modelPick(w, w.packed)
			for _, path := range s.paths() {
				if n := s.nodes[path]; n.kind == wire.File && n.time.Equal(at.Truncate(s.step)) && w.has(70) {
					w.removes(s, path)
				}
			}
		}
		w.packed = append(w.packed, at)
		for range 2 + w.random.IntN(2) {
			n := w.newText()
			n.time = at
			w.puts(s, w.somePath(s, w.files), *n)
		}
	case n < 97: // another kind of thing
		if path := w.someFile(s, true); path != "" {
			is, content := s.nodes[path].kind, *w.newText()
			inside := slices.DeleteFunc(s.tree(path), func(path string) bool { return s.nodes[path].kind != wire.File })
			if is == wire.Folder && len(inside) > 0 && w.has(60) { // "d/a" gets the name "d"
				w.meets("a file takes the place of its folder")
				content = *s.nodes[modelPick(w, inside)]
			}
			w.removes(s, path)
			if is == wire.Folder {
				w.puts(s, path, content)
			} else if s.isStore || w.puts(s, path, modelNode{kind: wire.Folder, time: w.now}) && w.has(60) {
				w.puts(s, modelJoin(path, modelPick(w, w.files)), *w.newText())
			}
		}
	case s.hasLinks:
		w.puts(s, w.somePath(s, w.files), modelNode{kind: wire.Link, time: w.now, isDead: w.has(50)})
	}
}

// loses takes away the memory, or what it has about one folder.
func (w *modelWorld) loses() {
	w.meets("the memory is lost")
	if folders := slices.Sorted(maps.Keys(w.memory)); len(folders) > 0 && w.has(50) {
		w.says("the memory of one folder is lost")
		folder := modelPick(w, folders)
		delete(w.memory, folder)
		maps.DeleteFunc(w.truth, func(path string, _ modelTruth) bool { above, _ := modelSplit(path); return above == folder })
		return
	}
	w.says("the memory is lost")
	clear(w.memory)
	clear(w.truth)
}

func (w *modelWorld) changesRules() {
	if gone := slices.Sorted(maps.Keys(w.nevers)); len(gone) > 0 && w.has(50) {
		w.says("the rule %q goes", w.nevers[gone[0]])
		delete(w.nevers, gone[0])
	} else if i := slices.Index(w.rules, "*.tmp"); i >= 0 {
		w.says("the rule *.tmp goes")
		w.rules = slices.Delete(w.rules, i, i+1)
	} else {
		w.says("the rule *.tmp comes")
		w.rules = append(w.rules, "*.tmp")
	}
}

// isOut is what the rules of this world mean, without reading them as patterns.
func (w *modelWorld) isOut(path string, isFolder bool) Out {
	_, is := modelSplit(path)
	switch name := names.Key(is, true); {
	case names.IsTrash(name) && isFolder:
		return GoesAlong
	case names.IsTemporary(is), slices.Contains(w.rules, "*.tmp") && strings.HasSuffix(name, names.Key(".tmp", true)),
		slices.Contains(w.rules, "cache/") && isFolder && name == names.Key("cache", true), w.nevers[names.Key(path, true)] != "":
		return Holds
	case !isFolder && name == names.Key(".DS_Store", true): // nobody knows what is in a folder with this name
		return GoesAlong
	}
	return In
}

func (w *modelWorld) meets(what string) { w.met[what]++ }

// The memory. It is in the form in which the database has it, so that a line that does not come back whole is noticed.

func (w *modelWorld) lines(folder string) []Line {
	var list []Line
	if text := w.memory[folder]; text != nil {
		if err := json.Unmarshal(text, &list); err != nil {
			w.fails("the memory cannot be read: %v", err)
		}
	}
	return list
}

func (w *modelWorld) saves(folder string, list []Line) {
	text, err := json.Marshal(list)
	if err != nil {
		w.fails("the memory cannot be written: %v", err)
	}
	w.memory[folder] = text
	back := w.lines(folder)
	if !slices.EqualFunc(list, back, func(a, b Line) bool {
		return a.Kind == b.Kind && bytes.Equal(a.NameA, b.NameA) && bytes.Equal(a.NameB, b.NameB) &&
			a.Left == b.Left && a.OnlyA == b.OnlyA && a.OnlyB == b.OnlyB && a.KindB == b.KindB && modelSamePrint(a.A, b.A) && modelSamePrint(a.B, b.B)
	}) {
		w.fails("the memory of %q comes back as something else: %s", folder, text)
	}
}

func modelSamePrint(a, b Print) bool {
	return (a.Size == nil) == (b.Size == nil) && (a.Size == nil || *a.Size == *b.Size) && a.Stamp == b.Stamp && a.Rough == b.Rough &&
		(a.Time == nil) == (b.Time == nil) && (a.Time == nil || a.Time.Equal(b.Time.Time))
}

func (w *modelWorld) remembers(path string, line Line, at modelTruth) {
	folder, name := modelSplit(path)
	if line.Kind == wire.File && line.KindB == "" {
		w.forgets(path) // of a folder that was here once, nobody would read the lines any more, and they would count again when it comes back
	}
	list := slices.DeleteFunc(w.lines(folder), func(is Line) bool { return w.key(string(is.NameA)) == name })
	w.saves(folder, append(list, line))
	w.truth[path] = at
}

// forgets takes away the line of a path and all those below it.
func (w *modelWorld) forgets(path string) {
	folder, name := modelSplit(path)
	if list := w.lines(folder); slices.ContainsFunc(list, func(is Line) bool { return w.key(string(is.NameA)) == name }) {
		w.saves(folder, slices.DeleteFunc(list, func(is Line) bool { return w.key(string(is.NameA)) == name }))
	}
	maps.DeleteFunc(w.memory, func(is string, _ []byte) bool { return is == path || strings.HasPrefix(is, path+"/") })
	maps.DeleteFunc(w.truth, func(is string, _ modelTruth) bool { return is == path || strings.HasPrefix(is, path+"/") })
}

// One run.

type modelRun struct {
	*modelWorld
	isPerson bool
	isCalm   bool // nobody changes anything, all lists are right, and a person decides whatever is open
	// Something is not as the plan has it: somebody has made an edit since the look, or a list has lied. Otherwise every step has to work.
	isDisturbed bool

	key      func(name string) string
	leaveOut func(path string, isFolder bool) Out
	clocks   [3]Clock // one for B against A, and one for each side against its memory
	times    Times
	limit    time.Duration     // no step of the times can be longer than this
	listed   [2][]modelVersion // all files, also those that no run touches
	seen     [2][]time.Time    // the times of those that are compared
	top      *modelFolder
	folders  map[string]*modelFolder // all that were found, by key
	rows     []*modelRow             // each folder before what is in it
	outs     []string                // paths that a rule leaves out now
	ifLost   func()                  // what nobody can see any more if the result of the last step is lost, or nil
}

// modelFolder is a folder at one or both sides.
type modelFolder struct {
	row      *modelRow // its own; nil for the sides themselves
	path     string    // the key
	rel      string    // as compare gets it: with the names of A where A has them
	is       [2]string // as each side writes it
	has      [2]bool
	lacks    [2]bool // the side certainly does not have it
	holds    [2]bool // something in it is left out, and has to stay
	along    [2]int  // how many things in it are left out and go along
	isUnread bool
	isLost   bool // one of the lists certainly lacks something, so nobody knows what else is there
	rows     []*modelRow
}

// modelRow is one name in a folder.
type modelRow struct {
	in    *modelFolder
	below *modelFolder // what is in it, if somebody has looked
	path  string       // the key
	pair  Pair
	at    [2]*modelNode // what the lists had
	is    [2]string
	lacks [2]bool // the list proves that it is not there

	d          Decision
	step       Step // what will be done, as everybody has decided
	to         Side
	isExplicit bool // a person has chosen one of the sides
	isLeft     bool // a person wants it like this
	wants      Choice
	from, new  *modelRow // of a rename: the old name, and the new one
	waits      []*modelRow
	isDone     bool
}

type modelList struct {
	names          []string
	nodes          map[string]*modelNode
	unsure         map[string]string
	proves, isLost bool
}

func (r *modelRun) list(s *modelSide, folder string) *modelList {
	l := &modelList{nodes: map[string]*modelNode{}, unsure: map[string]string{}, proves: s.proves}
	for _, path := range s.paths() {
		if above, name := modelSplit(path); above == folder {
			l.names = append(l.names, name)
			l.nodes[name] = s.nodes[path]
		}
	}
	if !r.isCalm && r.has(10) {
		switch n := r.random.IntN(10); {
		case n < 3:
			r.says("  %q cannot be read at %s", folder, s.name)
			return nil
		case n < 7:
			l.proves, l.isLost = false, true
		}
		r.isDisturbed = true
		for range min(len(l.names), 1+r.random.IntN(2)) {
			i := r.random.IntN(len(l.names))
			r.says("  the list of %q at %s lacks %q, and says so: %v", folder, s.name, l.names[i], l.isLost)
			delete(l.nodes, l.names[i])
			l.names = slices.Delete(l.names, i, i+1)
		}
	}
	other := r.sides[1-modelIndex(s.name)]
	for _, name := range l.names {
		if l.nodes[name].kind == wire.Link {
			l.unsure[name] = "links are not copied"
		} else if other.refuses != "" && strings.Contains(name, other.refuses) {
			l.unsure[name] = "the other side cannot have this name"
		}
	}
	return l
}

func (l *modelList) listed(s *modelSide, folder string) *Listed {
	is := &Listed{Proves: l.proves, Unsure: maps.Clone(l.unsure)}
	if l.isLost {
		is.Lost = "2 names cannot be read"
	}
	for _, name := range l.names {
		if n := l.nodes[name]; n.kind == wire.Link && !n.isDead {
			delete(is.Unsure, name) // its kind says it
		}
		if n := l.nodes[name]; !n.isDead {
			is.Entries = append(is.Entries, s.entry(modelJoin(folder, name), n))
		}
	}
	return is
}

func (r *modelRun) look(f *modelFolder) {
	r.folders[f.path] = f
	var lists [2]*modelList
	var listed [2]*Listed
	for i, s := range r.sides {
		if f.has[i] {
			if lists[i] = r.list(s, f.is[i]); lists[i] == nil {
				f.isUnread = true
				return
			}
			listed[i] = lists[i].listed(s, f.is[i])
			f.holds[i], f.isLost = lists[i].isLost, f.isLost || lists[i].isLost // nobody knows what else is in it
		} else if !f.lacks[i] {
			listed[i] = &Listed{}
		}
	}
	lines := map[string]Line{}
	for _, line := range r.lines(f.path) {
		lines[r.key(string(line.NameA))] = line
	}
	have := [2]map[string][]string{{}, {}} // the names of each key
	isOut := [2]map[string]bool{{}, {}}
	for i, l := range lists {
		if l == nil {
			continue
		}
		for _, name := range l.names {
			n, rel, key := l.nodes[name], modelJoin(f.rel, name), r.key(name)
			out := r.isOut(rel, n.kind == wire.Folder)
			if got := r.leaveOut(rel, n.kind == wire.Folder); got != out {
				r.fails("the patterns say %v for %q (a folder: %v), and it is %v", got, rel, n.kind == wire.Folder, out)
			}
			switch have[i][key] = append(have[i][key], name); out {
			case Holds:
				f.holds[i] = true
			case GoesAlong:
				f.along[i] += len(r.sides[i].tree(modelJoin(f.is[i], name)))
			}
			isOut[i][key] = isOut[i][key] || out != In
			if n.kind == wire.File {
				r.listed[i] = append(r.listed[i], modelVersion{r.modelWorld.key(rel), n})
			}
		}
	}
	come := map[string]bool{}
	var rows []*modelRow
	rules := Rules{Key: r.key, LeaveOut: r.leaveOut, Folders: r.hasFolders}
	for p := range Pairs(Folder{Path: f.rel, A: listed[0], B: listed[1], Lines: lines, Rules: rules}) {
		if come[p.Key] {
			r.fails("the name %q comes out of %q twice", p.Key, f.rel)
		}
		come[p.Key] = true
		row := &modelRow{in: f, pair: r.saved(p)}
		names := [2][]string{have[0][p.Key], have[1][p.Key]}
		if isOut[0][p.Key] || isOut[1][p.Key] {
			for i, found := range []Found{p.A, p.B} {
				if isOut[i][p.Key] && !isOut[1-i][p.Key] && len(names[1-i]) > 0 && found.Entry == nil && found.State != Unsure {
					r.fails("%q is left out at %s, and counts as gone there", modelJoin(f.rel, names[i][0]), r.sides[i].name)
				}
			}
			continue
		}
		name := ""
		for i := range 2 {
			switch {
			case len(names[i]) > 0:
				name = names[i][0]
			case name == "":
				name = string(lines[p.Key].NameA)
			}
		}
		row.path = modelJoin(f.path, r.modelWorld.key(name))
		for i := range r.sides {
			r.finds(row, i, names[i], lists[i])
		}
		rows = append(rows, row)
	}
	for i := range 2 {
		for _, key := range slices.Sorted(maps.Keys(have[i])) {
			if isOut[i][key] {
				r.outs = append(r.outs, modelJoin(f.path, r.modelWorld.key(have[i][key][0])))
				f.holds[1-i] = f.holds[1-i] || len(have[1-i][key]) > 0 && !isOut[1-i][key]
			} else if !come[key] && !isOut[1-i][key] {
				r.fails("%q in %q at %s does not come out", have[i][key], f.rel, r.sides[i].name)
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(lines)) {
		if come[key] || isOut[0][key] || isOut[1][key] {
			continue
		}
		if name := string(lines[key].NameA); r.isOut(modelJoin(f.rel, name), lines[key].Kind == wire.Folder) == In {
			r.fails("the line of %q in %q does not come out", name, f.rel)
		} else { // only the memory has it, and its line goes too
			r.outs = append(r.outs, modelJoin(f.path, r.modelWorld.key(name)))
		}
	}
	for i := range r.clocks { // as after a crash, but this takes longer than all the rest
		if !r.savesClocks {
			break
		}
		text, err := json.Marshal(&r.clocks[i])
		if r.clocks[i] = (Clock{}); err != nil || json.Unmarshal(text, &r.clocks[i]) != nil {
			r.fails("the clock %s does not come back", text)
		}
	}
	slices.SortFunc(rows, func(a, b *modelRow) int { return cmp.Compare(a.path, b.path) })
	for _, row := range rows {
		f.rows, r.rows = append(f.rows, row), append(r.rows, row)
		r.descends(row)
	}
}

// saved is a pair as the database gives it back.
func (r *modelRun) saved(p Pair) Pair {
	back := Pair{Key: p.Key}
	for _, is := range []struct{ from, to any }{{p.A, &back.A}, {p.B, &back.B}, {p.Line, &back.Line}} {
		text, err := json.Marshal(is.from)
		if err == nil {
			err = json.Unmarshal(text, is.to)
		}
		if again, _ := json.Marshal(is.to); err != nil || !bytes.Equal(text, again) {
			r.fails("%s comes back as %s: %v", text, again, err)
		}
	}
	return back
}

func (row *modelRow) found(i int) *Found {
	if i == 0 {
		return &row.pair.A
	}
	return &row.pair.B
}

// finds compares what a pair says about a side with what is really in its list.
func (r *modelRun) finds(row *modelRow, i int, have []string, l *modelList) {
	s, found, f := r.sides[i], row.found(i), row.in
	was := r.truth[row.path]
	if len(have) == 0 {
		row.lacks[i] = f.lacks[i] || l != nil && l.proves
		if found.Entry != nil || found.State == Known || found.State == Changed || found.State == New {
			r.fails("%q is not in the list of %s, and is said to be there", row.path, s.name)
		}
		if found.State == Gone && !row.lacks[i] {
			r.fails("%q counts as gone at %s, and no list proves it", row.path, s.name)
		}
		if l != nil && l.isLost && (found.State != Unsure || found.Why == "") {
			r.fails("the list of %s has lost something, and %q, which it does not have, has the state %d", s.name, row.path, found.State)
		}
		return
	}
	row.is[i], row.at[i] = modelJoin(f.is[i], have[0]), l.nodes[have[0]]
	n := row.at[i]
	if len(have) > 1 {
		isDead := slices.ContainsFunc(have, func(name string) bool { return l.nodes[name].isDead }) // it has no entry
		if found.State != Unsure || !isDead && len(found.Others) != len(have)-1 {
			r.fails("%q are one name, and %s has all of them, with the state %d and %d others", have, s.name, found.State, len(found.Others))
		}
		return
	}
	if l.unsure[have[0]] != "" {
		if found.State != Unsure || found.Why == "" {
			r.fails("%q at %s cannot be used, and has the state %d and the reason %q", row.is[i], s.name, found.State, found.Why)
		}
		return
	}
	if found.Entry == nil {
		r.fails("%q is in the list of %s, and is said not to be there", row.is[i], s.name)
	}
	e, want := found.Entry.Entry(), s.entry(row.is[i], n)
	if e.Kind != want.Kind || e.Path != want.Path || e.Name != want.Name || e.Stamp != want.Stamp || e.Hash != want.Hash ||
		n.kind == wire.File && (e.Size == nil || *e.Size != n.size || (e.MTime == nil) != s.isStore || e.MTime != nil && !e.MTime.Equal(*want.MTime)) {
		r.fails("%q at %s is %+v, and comes out as %+v", row.is[i], s.name, want, e)
	}
	if n.kind == wire.Folder && !r.hasFolders {
		return // no line knows it
	}
	isAsLast := was.has(i, n)
	switch found.State {
	case Known:
		if !was.had(i, n) {
			r.fails("%q at %s counts as known, and is %s", row.is[i], s.name, n.words())
		}
	case Changed, New:
		if isAsLast && (n.kind == wire.Folder || was.at[i].text == n.text && s.shown(was.at[i]).Equal(s.shown(n))) {
			r.fails("%q at %s is as at the last run, and has the state %d", row.is[i], s.name, found.State)
		}
	default:
		r.fails("%q is in the list of %s, and has the state %d", row.is[i], s.name, found.State)
	}
}

// descends looks into a folder of the row.
func (r *modelRun) descends(row *modelRow) {
	if row.isBothFiles() && !row.isUnsure() && row.at[0].size == row.at[1].size {
		r.clocks[0].Pair(row.print(0), row.print(1))
	}
	if row.isBothFiles() && row.pair.A.State == Known && row.pair.B.State == Known && !row.pair.Line.Left {
		for i, s := range r.sides { // the look writes a line without a stamp again, so from now on every edit has to be seen
			past := s.past[names.Key(row.is[i], true)]
			for j := range past {
				past[j].moved = false
			}
		}
	}
	for i, n := range row.at {
		if n == nil || n.kind != wire.File || row.found(i).State == Unsure || row.print(i).Time == nil {
			continue
		}
		side := []Side{A, B}[i]
		r.clocks[0].Seen(side, r.sides[i].shown(n))
		r.seen[i] = append(r.seen[i], r.sides[i].shown(n))
		if line := row.pair.Line; line != nil && row.linePrint(i).Time != nil {
			r.clocks[1+i].Seen(A, row.linePrint(i).Time.Time)
			r.clocks[1+i].Seen(B, row.print(i).Time.Time)
			if size := row.linePrint(i).Size; size != nil && *size == n.size {
				r.clocks[1+i].Pair(row.linePrint(i), row.print(i))
			}
		}
	}
	var has [2]bool
	for i, n := range row.at {
		if row.found(i).State == Unsure {
			return
		}
		has[i] = n != nil && n.kind == wire.Folder
	}
	isOneWay := r.isOneWay()
	if !has[0] && !has[1] || !has[0] && isOneWay && (r.mode == wire.ModeCopy && !row.isKind() || row.pair.A.State == Absent) {
		return // nobody reads what stays anyway. A folder against a file can go also in the mode copy, if a person wants that
	}
	below := &modelFolder{row: row, path: row.path, is: row.is, has: has, rel: modelJoin(row.in.rel, row.name())}
	for i := range 2 {
		below.lacks[i] = !has[i] && (row.lacks[i] || row.at[i] != nil)
		if !has[i] {
			below.is[i] = ""
		}
	}
	row.below = below
	r.look(below)
}

// name is that of A, if A has it.
func (row *modelRow) name() string {
	_, name := modelSplit(cmp.Or(row.is[0], row.is[1]))
	return name
}

func (row *modelRow) print(i int) Print {
	e := row.found(i).Entry
	return Print{Size: e.Size, Time: e.Time, Stamp: e.Stamp}
}

func (row *modelRow) linePrint(i int) Print {
	if i == 0 {
		return row.pair.Line.A
	}
	return row.pair.Line.B
}

func (row *modelRow) isUnsure() bool { return row.pair.A.State == Unsure || row.pair.B.State == Unsure }

func (row *modelRow) isBothFiles() bool {
	return row.at[0] != nil && row.at[1] != nil && row.at[0].kind == wire.File && row.at[1].kind == wire.File
}

// isKind says whether one side has a file and the other one a folder.
func (row *modelRow) isKind() bool {
	return row.at[0] != nil && row.at[1] != nil && row.at[0].kind != row.at[1].kind && row.at[0].kind != wire.Link && row.at[1].kind != wire.Link
}

func (row *modelRow) isFolder() bool {
	if row.at[0] == nil && row.at[1] == nil {
		return row.pair.Line != nil && row.pair.Line.Kind == wire.Folder
	}
	return !row.isKind() && (row.at[0] != nil && row.at[0].kind == wire.Folder || row.at[1] != nil && row.at[1].kind == wire.Folder)
}

func (w *modelWorld) isOneWay() bool { return w.mode == wire.ModeCopy || w.mode == wire.ModeMirror }

// isLast says whether a side has what it had at the last run.
func (r *modelRun) isLast(row *modelRow, i int, n *modelNode) bool {
	return r.truth[row.path].has(i, n)
}

// isUntouched is the same for somebody who sees only lists. After a rename the line has no stamp, so the time has to be the same, too.
func (r *modelRun) isUntouched(row *modelRow, i int) bool {
	return r.isLast(row, i, row.at[i]) && r.sides[i].shown(r.truth[row.path].at[i]).Equal(r.sides[i].shown(row.at[i]))
}

// hasChanged is not the opposite: if only the time is another one, a stamp can say that the file is still the same.
func (r *modelRun) hasChanged(row *modelRow, i int) bool {
	was := r.truth[row.path]
	if !was.has(i, row.at[i]) {
		return true
	}
	return !r.sides[i].looksLike(was.at[i], row.at[i]) && !(was.rough[i] && was.at[i].time.Sub(row.at[i].time).Abs() <= 2*time.Second)
}

// canBeSame says whether the table for two sides can take two files for the same; canTell, whether it says anything at all.
func (r *modelRun) canBeSame(a, b *modelNode) (canBeSame, canTell bool) {
	x, y := r.sides[0], r.sides[1]
	switch {
	case a.size != b.size:
		return false, true
	case a.size == 0:
		return true, true
	case x.hash != "" && x.hash == y.hash:
		return a.text == b.text, true
	case x.keepsTimes && y.keepsTimes:
		return x.shown(a).Sub(y.shown(b)).Abs() < r.limit, true
	}
	return false, false
}

// measures finds the longest step that the times of the two sides can have, and the shortest one that they must have.
func (r *modelRun) measures() {
	least := time.Duration(0)
	for _, times := range r.seen {
		if len(times) == 0 {
			continue
		}
		longest := func(steps ...time.Duration) (is time.Duration) {
			for _, step := range steps {
				if !slices.ContainsFunc(times, func(t time.Time) bool { return !t.Equal(t.Truncate(step)) }) {
					is = max(is, step)
				}
			}
			return is
		}
		least = max(least, longest(100*time.Nanosecond, time.Microsecond, time.Millisecond, time.Second))
		for step := 100 * time.Nanosecond; step <= time.Second; step *= 10 {
			r.limit = max(r.limit, longest(step, 2*min(step, time.Second/2), 5*min(step, time.Second/5)))
		}
		if len(times) >= 20 {
			r.limit = max(r.limit, longest(2*time.Second))
		}
	}
	for i := range r.clocks {
		if shift := r.clocks[i].Times(true).Shift; shift != 0 {
			r.fails("no clock is wrong here, and one counts as shifted by %v", shift)
		}
	}
	r.times = r.clocks[0].Times(r.sides[0].keepsTimes && r.sides[1].keepsTimes)
	if len(r.seen[0]) == 0 || len(r.seen[1]) == 0 {
		return // nothing can be compared
	}
	if r.times.Kept && (r.times.Step > r.limit || r.times.Step < least) {
		r.fails("the times have steps of %v to %v, and count as if they had %v", least, r.limit, r.times.Step)
	}
}

// settles makes the plan.
func (r *modelRun) settles() {
	r.measures()
	for _, row := range r.rows {
		if row.isFolder() {
			if r.hasFolders && (row.at[0] == nil) != (row.at[1] == nil) && r.isPerson && !r.isCalm && r.has(12) {
				row.wants = modelPick(r.modelWorld, []Choice{"leave", "leave", "never"})
			}
			continue
		}
		answer := Unclear
		if row.isBothFiles() && !row.isUnsure() { // also if only one side has changed. Then this must not count
			answer = Between(row.print(0), row.print(1), row.pair.A.Entry.Hash, row.pair.B.Entry.Hash, r.times)
		}
		row.d = Decide(r.mode, r.keepBoth, row.pair, answer, r.times)
		r.judges(row, false)
	}
	r.findsRenames()
	for _, row := range r.rows {
		if !row.isFolder() {
			r.meets(string(r.mode) + ": " + string(row.d.Group))
			r.chooses(row)
		}
	}
	for _, row := range r.rows {
		if row.step == StepDelete {
			r.waitsForOthers(row)
		}
	}
	r.folds(r.top)
	for _, row := range r.rows {
		what := fmt.Sprintf("%s to %s,", row.step, row.to)
		switch {
		case row.isLeft:
			what = "somebody wants it as it is,"
		case row.step == StepRemember || row.step == StepForget:
			what = string(row.step)
		case row.step == "" || row.step == StepNone:
			if what = "nothing,"; row.d.Group == "" {
				continue
			}
		}
		r.says("  plan for %q: %s %s (A has %s, B has %s)", cmp.Or(row.is[0], row.is[1], row.path), what, row.d.Group, row.at[0].words(), row.at[1].words())
	}
}

// judges looks at a decision about a file with what is really known, before anybody has chosen anything. So a mistake is noticed here also if
// the question before a step would save the file.
func (r *modelRun) judges(row *modelRow, isRead bool) {
	d := row.d
	a, b := row.at[0], row.at[1]
	r.judgesStep(row, d)
	if !row.isUnsure() {
		if a == nil && b == nil && d.Step != StepForget {
			r.fails("%q is at none of the sides, and its line stays: a file that comes back would count as known", row.path)
		}
		if row.isKind() && (r.mode == wire.ModeCopy || r.mode == wire.ModeMerge) && d.Step != StepNone {
			r.fails("%q is a file at one side and a folder at the other, and the mode %s takes one of them away", row.path, r.mode)
		}
		for i, here := range row.at {
			if r.mode == wire.ModeBoth && here != nil && here.kind == wire.File && row.lacks[1-i] && r.isUntouched(row, i) && d.Step != StepDelete {
				r.fails("%q was deleted at the other side of %s, and it does not go: %s", row.path, r.sides[i].name, d.Step)
			}
			if !r.isOneWay() && here != nil && here.kind == wire.File && row.at[1-i] == nil && !row.lacks[1-i] && r.isUntouched(row, i) && d.Step != StepNone {
				r.fails("perhaps somebody has deleted %q at the other side of %s, and it gets the step %s", row.path, r.sides[i].name, d.Step)
			}
		}
	}
	if r.keepBoth && row.isBothFiles() && d.Group == "conflict" && d.Step != StepBoth {
		r.fails("this job keeps both versions of %q, and gets the step %s", row.path, d.Step)
	}
	switch d.Step {
	case StepRemember:
		if a == nil || b == nil || a.kind != wire.File || b.kind != wire.File {
			r.fails("%q is not there at both sides, and gets a line", row.path)
		}
		isKnown := r.isLast(row, 0, a) && r.isLast(row, 1, b) // and the line has no stamp
		if same, _ := r.canBeSame(a, b); !same && !isRead && !isKnown {
			r.fails("%q gets a line by a guess: %s and %s", row.path, a.words(), b.words())
		}
		if !isRead && (r.isUntouched(row, 0) && r.hasChanged(row, 1) || r.isUntouched(row, 1) && r.hasChanged(row, 0)) {
			r.fails("only one side has changed %q, and the two count as the same: %s and %s", row.path, a.words(), b.words())
		}
		return
	case StepForget:
		if a != nil || b != nil || row.isUnsure() {
			r.fails("%q is still there, and its line goes", row.path)
		}
		return
	case StepCopy, StepBoth:
	default:
		return
	}
	if d.Step == StepBoth && (!r.keepBoth || a == nil || b == nil || row.isKind()) {
		r.fails("nobody can want both versions of %q", row.path)
	}
	to := modelIndex(d.To)
	if d.Step == StepBoth || row.at[to] == nil || row.isKind() {
		return
	}
	// One file replaces the other.
	isNew := r.hasChanged(row, 0) && r.hasChanged(row, 1)
	if _, canTell := r.canBeSame(a, b); !canTell && isNew && !isRead {
		r.fails("nobody can tell whether %q is the same at both sides, and one replaces the other", row.path)
	}
	if r.mode == wire.ModeCopy && r.isUntouched(row, 0) {
		r.fails("%q was only changed in B, and is replaced there", row.path)
	}
	x, y := r.sides[1-to], r.sides[to]
	if x.keepsTimes && y.keepsTimes && y.shown(row.at[to]).Sub(x.shown(row.at[1-to])) > 2*max(r.limit, 2*time.Second) {
		if d.Group != "older" {
			r.fails("%q is replaced by an older file, and the plan does not say so", row.path)
		}
		if was, isKnown := r.truth[row.path]; r.mode == wire.ModeCopy && (!isKnown || was.isLeft) {
			r.fails("%q is newer in B, and an older one replaces it in the mode copy", row.path)
		}
	}
}

// judgesStep is for files and folders.
func (r *modelRun) judgesStep(row *modelRow, d Decision) {
	if d.Step != StepCopy && d.Step != StepDelete && d.Step != StepBoth && d.Step != StepMove {
		return
	}
	if row.isUnsure() {
		r.fails("%q is unsure (%q, %q), and gets the step %s", row.path, row.pair.A.Why, row.pair.B.Why, d.Step)
	}
	if r.isStillLeft(row.path, row.at) && !(row.isFolder() && d.Step == StepCopy) { // a new file in a folder can bring the folder along
		r.fails("somebody wants %q as it is, and it gets the step %s", row.path, d.Step)
	}
	if d.Step == StepBoth {
		return
	}
	if d.To != A && d.To != B || r.isOneWay() && d.To != B {
		r.fails("the step %s for %q changes the side %q", d.Step, row.path, d.To)
	}
	to := modelIndex(d.To)
	if d.Step == StepCopy && row.at[1-to] == nil {
		r.fails("%q is not there, and is to be copied to %s", row.path, d.To)
	}
	if d.Step == StepDelete {
		if r.mode == wire.ModeCopy || r.mode == wire.ModeMerge {
			r.fails("the mode %s deletes %q", r.mode, row.path)
		}
		if row.at[to] == nil || row.at[1-to] != nil {
			r.fails("%q is to be deleted at %s, where A has %s and B has %s", row.path, d.To, row.at[0].words(), row.at[1].words())
		}
		if !row.lacks[1-to] {
			r.fails("%q is to be deleted, and no list proves that it is gone at the other side", row.path)
		}
	}
	if row.at[to] == nil {
		return
	}
	switch isLast := r.isLast(row, to, row.at[to]); {
	case isLast:
		if d.Asks && row.at[to].kind == wire.File && r.isUntouched(row, to) && !row.isKind() {
			r.fails("%q is as at the last run at %s, and a run without a person would leave it", row.path, d.To)
		}
	case !r.isOneWay():
		r.fails("%q at %s is not as at the last run, and the other side wins", row.path, d.To)
	case !d.Asks:
		r.fails("%q at %s is not as at the last run, and a run without a person would do the step %s", row.path, d.To, d.Step)
	}
}

// isStillLeft says whether both sides are as when somebody has left them so.
func (w *modelWorld) isStillLeft(path string, now [2]*modelNode) bool {
	was := w.truth[path]
	for i, s := range w.sides {
		if !s.looksLike(was.at[i], now[i]) || now[i] != nil && now[i].text != was.at[i].text {
			return false
		}
	}
	return was.isLeft
}

// isThere has what is really at a path now.
func (w *modelWorld) isThere(path string) (at [2]*modelNode) {
	for i, s := range w.sides {
		for is, n := range s.nodes {
			if w.key(is) == path {
				at[i] = n
			}
		}
	}
	return at
}

func (r *modelRun) findsRenames() {
	for i, s := range r.sides {
		if i == 1 && r.isOneWay() {
			break
		}
		type both struct{ gone, new []*modelRow }
		traces := map[string]*both{}
		get := func(p Print) *both {
			trace := Trace(p)
			if traces[trace] == nil {
				traces[trace] = &both{}
			}
			return traces[trace]
		}
		for _, row := range r.rows {
			line, here, there := row.pair.Line, row.found(i), row.found(1-i)
			switch {
			case row.isFolder() || row.isKind():
			case line != nil && !line.Left && line.Kind == wire.File && here.State == Gone && there.State == Known:
				t := get(row.linePrint(i))
				t.gone = append(t.gone, row)
			case line == nil && here.State == New && (there.State == None || there.State == Absent):
				t := get(row.print(i))
				t.new = append(t.new, row)
			}
		}
		delete(traces, "")
		for _, trace := range slices.Sorted(maps.Keys(traces)) {
			t := traces[trace]
			if len(t.gone) != 1 || len(t.new) != 1 {
				continue
			}
			from, to := t.gone[0], t.new[0]
			if from.d.Step != StepDelete && !r.movesAlways || to.d.Step != StepCopy || from.isBelowAsk() || to.isBelowAsk() {
				continue
			}
			was, now := r.truth[from.path].at[i], to.at[i]
			others := map[string]bool{}
			for _, v := range r.listed[i] {
				others[v.path] = others[v.path] || s.shown(v.node).Equal(s.shown(now))
			}
			for path, is := range r.truth {
				if n := is.at[i]; n != nil && n.kind == wire.File && s.shown(n).Equal(s.shown(now)) {
					others[path] = true
				}
			}
			delete(others, from.path)
			delete(others, to.path)
			maps.DeleteFunc(others, func(_ string, is bool) bool { return !is })
			then := string(from.pair.Line.NameA)
			if i == 1 && from.pair.Line.NameB != nil {
				then = string(from.pair.Line.NameB)
			}
			_, name := modelSplit(to.is[i])
			if !Renamed(from.linePrint(i), then, name, int64(len(others))) {
				continue
			}
			if was.text != now.text {
				if s.hasStamps || len(others) > 0 || then != name || !s.shown(now).Equal(s.shown(now).Truncate(time.Second)) {
					r.fails("%q is not the file that was %q, and gets its content", to.path, from.path)
				}
				r.hides(i, now, from.at[1-i])
			}
			to.from, from.new = from, to
			to.d = Decision{Group: "moved", Step: StepMove, To: []Side{B, A}[i], Choices: []Choice{"do", "leave", "never"}}
		}
	}
}

// hides notes that two contents look the same, by one of the gaps that the design names.
func (r *modelRun) hides(i int, n, other *modelNode) {
	r.meets("a gap that the design names")
	r.says("  nobody can tell %s from %s", n.words(), other.words())
	pair := [2]string{n.text, other.text}
	if i == 1 {
		pair = [2]string{other.text, n.text}
	}
	r.hidden[pair] = true
}

// isBelowAsk says whether a folder around it is perhaps left as it is.
func (row *modelRow) isBelowAsk() bool {
	for above := row.in.row; above != nil; above = above.in.row {
		if above.wants != "" || above.isKind() {
			return true
		}
	}
	return false
}

// chooses says what happens with a file: what the plan proposes, or something else that a person wants.
func (r *modelRun) chooses(row *modelRow) {
	d := row.d
	if row.new != nil {
		return // the new name has the step
	}
	if d.Step == StepRemember || d.Step == StepForget {
		row.step = d.Step
		if d.Step == StepRemember && row.at[0].text != row.at[1].text {
			r.hides(0, row.at[0], row.at[1])
		}
		return
	}
	choice := Choice("")
	if len(d.Choices) > 0 {
		choice = d.Choices[0]
	}
	switch {
	case !r.isPerson:
		if d.Asks || d.Group == "conflict" && choice == "" || d.Group == "unclear" {
			r.meets("a run without a person leaves a question")
		}
		if d.Asks {
			choice = ""
		}
	case r.isCalm && d.Group == "conflict" && row.isKind():
		choice = modelPick(r.modelWorld, []Choice{"a", "b"})
	case r.isCalm && d.Group == "conflict":
		choice = modelPick(r.modelWorld, []Choice{"a", "b", "both"})
	case r.isCalm && d.Group == "unclear":
		choice = "read"
	case !r.isCalm && len(d.Choices) > 0 && r.has(35):
		choice = modelPick(r.modelWorld, d.Choices)
	}
	if choice != "" && !slices.Contains(d.Choices, choice) {
		r.fails("nobody can choose %q for %q in the group %s: %q", choice, row.path, d.Group, d.Choices)
	}
	if choice == "read" {
		if row.at[0].text != row.at[1].text {
			row.d = Decide(r.mode, r.keepBoth, row.pair, Differs, r.times)
			r.judges(row, true)
			d = row.d
			if choice = ""; len(d.Choices) > 0 && d.Choices[0] != "read" && !d.Asks {
				choice = d.Choices[0]
			}
			if r.isCalm && d.Group == "conflict" {
				choice = "both"
			} else if r.isCalm && d.Asks {
				choice = "do"
			}
		} else {
			choice = "same"
		}
	}
	switch choice {
	case "do":
		row.step, row.to, row.isExplicit = d.Step, d.To, r.isPerson && r.isOneWay()
		if d.Step == StepNone && r.isOneWay() {
			if row.step, row.to = StepCopy, B; row.isKind() {
				r.meets("a person lets a folder and a file change places in the mode copy")
			}
		}
	case "a", "b":
		row.step, row.to, row.isExplicit = StepCopy, modelOther(Side(choice)), true
	case "newer":
		if x, y := r.sides[0], r.sides[1]; x.keepsTimes && y.keepsTimes && !row.isKind() {
			switch age := x.shown(row.at[0]).Compare(y.shown(row.at[1])); {
			case age > 0:
				row.step, row.to, row.isExplicit = StepCopy, B, true
			case age < 0:
				row.step, row.to, row.isExplicit = StepCopy, A, true
			}
		}
	case "both":
		if row.step = StepBoth; row.isKind() {
			r.fails("%q is a file and a folder, and somebody can choose to keep both", row.path)
		}
	case "same":
		if row.at[0].text == row.at[1].text { // people do not lie here
			row.step = StepRemember
		}
	case "leave":
		if row.isLeft = d.Step == StepDelete || row.isBothFiles() || row.isKind(); row.isKind() {
			r.meets("a person leaves a file and a folder with one name")
		}
	case "never":
		r.never(row)
	}
}

func (r *modelRun) never(row *modelRow) {
	rel := modelJoin(row.in.rel, row.name())
	line := "/" + strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`).Replace(rel)
	r.says("  the rule %q comes", line)
	r.nevers[names.Key(rel, true)] = line
}

// waitsForOthers finds files that can be the one that is to be deleted, under a new name. Before they are at this side, it is perhaps the last copy.
func (r *modelRun) waitsForOthers(row *modelRow) {
	line, from := row.pair.Line, 1-modelIndex(row.to)
	if line == nil || line.Kind != wire.File || line.Left {
		return
	}
	trace := Trace(row.linePrint(from))
	if trace == "" {
		return
	}
	for _, n := range r.rows {
		if n == row || n.at[from] == nil || n.at[from].kind != wire.File || n.found(from).Entry == nil {
			continue
		}
		if n.pair.Line != nil || n.step == StepRemember || Trace(n.print(from)) != trace {
			continue
		}
		if row.isBelow(func(above *modelRow) bool { return above == n }) {
			continue // "d/a" got the name "d": if each of the two waits for the other, neither ever comes
		}
		r.meets("a deletion waits for the new name of its file")
		if n.isBelowAsk() || n.isKind() || n.step != StepCopy && n.step != StepMove || n.to != row.to {
			row.step = StepNone
			return
		}
		row.waits = append(row.waits, n)
	}
}

// folds decides the folders, from the deepest up.
func (r *modelRun) folds(f *modelFolder) Inside {
	stays, comes := f.holds, [2]bool{}
	if f.isUnread {
		stays = [2]bool{true, true}
	}
	holds := stays
	for _, row := range f.rows {
		var in Inside
		if row.below != nil {
			in = r.folds(row.below)
		}
		for i, is := range [2]bool{in.HoldsA, in.HoldsB} {
			holds[i] = holds[i] || row.isUnsure() || r.isStillLeft(row.path, row.at) || row.at[i] != nil && row.at[i].kind == wire.Folder && (row.below == nil || is)
		}
		if row.isFolder() && !r.hasFolders && (row.at[0] != nil || row.at[1] != nil) {
			r.foldsLoose(row, in)
			for i, is := range [2][2]bool{{in.StaysA, in.ComesToA}, {in.StaysB, in.ComesToB}} {
				stays[i], comes[i] = stays[i] || is[0] || row.found(i).State == Unsure, comes[i] || is[1]
			}
			continue
		} else if row.isFolder() {
			r.foldsFolder(row, in)
		} else if row.isKind() {
			r.foldsKind(row, in)
		}
		for i := range 2 {
			side := []Side{A, B}[i]
			goes := row.step == StepDelete && row.to == side || row.new != nil && row.new.step == StepMove && row.new.to == side
			stays[i] = stays[i] || (row.at[i] != nil || row.found(i).State == Unsure) && !goes
			comes[i] = comes[i] || row.step == StepBoth || (row.step == StepCopy || row.step == StepMove) && row.to == side
		}
	}
	return Inside{StaysA: stays[0], StaysB: stays[1], ComesToA: comes[0], ComesToB: comes[1], HoldsA: holds[0], HoldsB: holds[1]}
}

func (r *modelRun) foldsFolder(row *modelRow, in Inside) {
	d := DecideFolder(r.mode, row.pair, in)
	row.d = d
	r.judgesStep(row, d)
	stays, comes := [2]bool{in.StaysA, in.StaysB}, [2]bool{in.ComesToA, in.ComesToB}
	if row.at[0] == nil && row.at[1] == nil && !row.isUnsure() && d.Step != StepForget {
		r.fails("the folder %q is at none of the sides, and its line stays", row.path)
	}
	was, isKnown := r.truth[row.path]
	if row.at[0] != nil && row.at[1] != nil && !row.isUnsure() && (!isKnown || was.isLeft) && d.Step != StepRemember {
		r.fails("the folder %q is at both sides, and gets no line: whoever deletes it would get it back", row.path)
	}
	switch d.Step {
	case StepRemember:
		if row.at[0] == nil || row.at[1] == nil || row.at[0].kind != wire.Folder || row.at[1].kind != wire.Folder {
			r.fails("the folder %q is not there at both sides, and gets a line", row.path)
		}
		row.step = StepRemember
	case StepForget:
		if row.at[0] != nil || row.at[1] != nil || row.isUnsure() {
			r.fails("the folder %q is still there, and its line goes", row.path)
		}
		row.step = StepForget
	case StepDelete:
		if to := modelIndex(d.To); stays[to] || comes[to] || comes[1-to] {
			r.fails("the folder %q goes at %s, and something in it stays or comes: %+v", row.path, d.To, in)
		}
	}
	if d.Step == StepCopy || d.Step == StepDelete {
		if d.Step == StepDelete && row.at[modelIndex(d.To)].kind != wire.Folder || d.Step == StepCopy && row.at[modelIndex(d.To)] != nil {
			r.fails("the folder %q gets the step %s, and A has %s and B has %s", row.path, d.Step, row.at[0].words(), row.at[1].words())
		}
		r.meets(string(r.mode) + ": " + string(d.Group))
		isDone := len(d.Choices) > 0 && d.Choices[0] == "do" && (r.isPerson || !d.Asks)
		switch {
		case isDone && row.wants == "":
			row.step, row.to = d.Step, d.To
		case row.wants == "never" && slices.Contains(d.Choices, "never"):
			r.never(row)
			r.stops(row.below, false)
			return
		default:
			row.isLeft = row.wants != "" && d.Step == StepDelete
			r.stops(row.below, row.isLeft)
			return
		}
	}
	for i := range 2 {
		if comes[i] && row.at[i] == nil && (row.step != StepCopy || modelIndex(row.to) != i) {
			r.fails("something comes into %q at %s, and nobody makes this folder: %+v", row.path, r.sides[i].name, d)
		}
	}
}

// foldsLoose is for a folder if one side is a store. Nobody compares it, and it is only made for what is copied into it.
func (r *modelRun) foldsLoose(row *modelRow, in Inside) {
	d := DecideFolder(r.mode, row.pair, in)
	isNeeded := !row.isUnsure() && (row.at[0] == nil && in.ComesToA || row.at[1] == nil && in.ComesToB)
	line := row.pair.Line
	switch {
	case (d.Step == StepCopy) != isNeeded, isNeeded && row.at[modelIndex(d.To)] != nil, d.Step == StepDelete, d.Step == StepRemember:
		r.fails("nobody compares the folder %q, and it gets the step %s to %s: %+v", row.path, d.Step, d.To, in)
	case d.Step == StepForget:
		if row.isUnsure() || line == nil || line.Kind == wire.Folder {
			r.fails("the folder %q has no line about a file, and that is to go", row.path)
		}
		row.step = StepForget
	}
}

// foldsKind is for a file against a folder. Decide does not know what is in the folder, so DecideFolder has the last word.
func (r *modelRun) foldsKind(row *modelRow, in Inside) {
	var offered []Choice
	if !row.isUnsure() {
		d, to := DecideFolder(r.mode, row.pair, in), modelIndex(row.d.To)
		offered = d.Choices
		r.judgesStep(row, d)
		stays, comes := [2]bool{in.StaysA, in.StaysB}, [2]bool{in.ComesToA, in.ComesToB}
		goes := row.d.Step == StepCopy && (row.at[to].kind == wire.File || !stays[to] && !comes[1-to])
		if (d.Step == StepCopy) != goes || goes && (d.To != row.d.To || d.Asks != row.d.Asks) || !goes && d.Step != StepNone {
			r.fails("%q is a file and a folder, first with the step %s to %s, and then %s to %s: %+v", row.path, row.d.Step, row.d.To, d.Step, d.To, in)
		}
		if row.d.Step == StepCopy && !goes && d.Group != map[bool]Group{true: "left", false: "conflict"}[r.isOneWay()] {
			r.fails("%q has something that stays, and is in the group %s", row.path, d.Group)
		}
	}
	if row.isExplicit && (!r.isOneWay() || r.mode == wire.ModeCopy) {
		to, choice := modelIndex(row.to), Choice(row.to.other())
		if r.isOneWay() {
			choice = ChoiceDo
		}
		isFolder, isOffered := row.at[to].kind == wire.Folder, slices.Contains(offered, choice)
		if isFolder && isOffered != r.canAllGo(row.below, row.to) {
			r.fails("the folder %q at %s would have to go, and the choices are %q: %+v", row.path, row.to, offered, in)
		}
		if isFolder && !isOffered {
			row.step = StepNone
			r.stops(row.below, false)
			return
		}
		r.forces(row.below, row.to, row.at[to].kind == wire.Folder)
		return
	}
	if row.step == StepCopy {
		to := modelIndex(row.to)
		stays, comes := [2]bool{in.StaysA, in.StaysB}, [2]bool{in.ComesToA, in.ComesToB}
		if row.at[to].kind == wire.File || !stays[to] && !comes[1-to] {
			return
		}
		row.step, row.d.Group = StepNone, "left"
		if !r.isOneWay() {
			row.d.Group = "conflict"
			if r.isCalm && r.isPerson {
				row.isExplicit, row.step, row.to = true, StepCopy, modelPick(r.modelWorld, []Side{A, B})
				r.foldsKind(row, in)
				return
			}
		}
	}
	r.stops(row.below, row.isLeft)
}

// stops takes the steps of all that is in a folder. isLeft: somebody wants it as it is.
func (r *modelRun) stops(f *modelFolder, isLeft bool) {
	if f == nil {
		return
	}
	for _, row := range f.rows {
		row.isLeft = isLeft && row.step == StepDelete
		if row.step != StepRemember && row.step != StepForget {
			row.step = StepNone
		}
		r.stops(row.below, isLeft)
	}
}

// canAllGo is for a folder that a person has not taken.
func (r *modelRun) canAllGo(f *modelFolder, side Side) bool {
	i := modelIndex(side)
	return f != nil && !f.isUnread && !f.holds[i] && !slices.ContainsFunc(f.rows, func(row *modelRow) bool {
		return row.isUnsure() || r.isStillLeft(row.path, row.at) ||
			row.at[i] != nil && row.at[i].kind == wire.Folder && !r.canAllGo(row.below, side)
	})
}

func (r *modelRun) forces(f *modelFolder, side Side, goes bool) {
	if f == nil {
		return
	}
	i := modelIndex(side)
	for _, row := range f.rows {
		if row.isUnsure() || row.at[0] == nil && row.at[1] == nil {
			continue
		}
		row.to, row.isExplicit, row.isLeft, row.waits = side, true, false, nil
		if row.step = StepCopy; goes {
			row.step = StepDelete
		}
		if goes == (row.at[i] == nil) {
			r.fails("%q is not where it has to be", row.path)
		}
		r.forces(row.below, side, goes)
	}
}

// The work.

// modelStep is one step at the sides. It returns why it was not done, or "", and what the memory gets, which can be lost.
type modelStep struct {
	words string
	do    func() (why string, line func())
}

const modelWaits = "the new name of the file is not there yet"

// runs is one run from its look to its end. It returns how many steps the plan had.
func (w *modelWorld) runs(isPerson, isCalm bool) int {
	w.run++
	w.says("run %d, with a person: %v", w.run, isPerson)
	leaveOut, err := Patterns(append(slices.Clone(w.rules), slices.Sorted(maps.Values(w.nevers))...), false)
	if err != nil {
		w.fails("the rules cannot be read: %v", err)
	}
	r := &modelRun{modelWorld: w, isPerson: isPerson, isCalm: isCalm, key: Key(w.ignoreCase), leaveOut: leaveOut,
		top: &modelFolder{has: [2]bool{true, true}}, folders: map[string]*modelFolder{}}
	r.look(r.top)
	r.settles()
	for _, row := range r.rows {
		if row.step == StepRemember { // that is a fact, also if nobody begins the run
			r.remembers(row.path, row.line(r.lookPrint(row, 0), r.lookPrint(row, 1)), modelTruth{at: row.at})
		}
	}
	if isPerson && !isCalm && w.has(8) {
		w.says("  nobody begins it")
		return 0
	}
	count := 0
	for _, row := range r.rows {
		if row.step != "" && row.step != StepNone && row.step != StepRemember && row.step != StepForget {
			count++
		}
	}
	r.works()
	return count
}

func (r *modelRun) lookPrint(row *modelRow, i int) Print {
	if row.at[i].kind != wire.File {
		return Print{}
	}
	return row.print(i)
}

// line has the names as each side writes them.
func (row *modelRow) line(a, b Print) Line {
	_, nameA := modelSplit(cmp.Or(row.is[0], row.is[1]))
	_, nameB := modelSplit(cmp.Or(row.is[1], row.is[0]))
	line := Line{Kind: wire.File, NameA: []byte(nameA), A: a, B: b}
	if nameB != nameA {
		line.NameB = []byte(nameB)
	}
	if row.isFolder() {
		line.Kind = wire.Folder
	} else if row.isKind() {
		line.Kind, line.KindB = row.at[0].kind, row.at[1].kind
	}
	return line
}

func (r *modelRun) works() {
	var steps []modelStep
	var last []func()
	for _, row := range r.rows {
		switch path := row.path; {
		case row.step == StepForget && row.at != [2]*modelNode{}: // a folder of a store, in the place of a file
			last = append(last, func() { r.forgetsLine(path) })
		case row.step == StepForget:
			last = append(last, func() { r.forgets(path) })
		case row.isLeft:
			var a, b Print
			if row.at[0] != nil {
				a = r.lookPrint(row, 0)
			}
			if row.at[1] != nil {
				b = r.lookPrint(row, 1)
			}
			line := row.line(a, b)
			line.Left, line.OnlyA, line.OnlyB = true, row.at[1] == nil, row.at[0] == nil
			last = append(last, func() { r.remembers(path, line, modelTruth{at: row.at, isLeft: true}) })
			if row.wants == "" && row.isBelow(func(above *modelRow) bool { return above.at[0] == nil || above.at[1] == nil }) {
				r.meets("a person leaves out one file of a folder that goes")
			}
		}
	}
	for _, path := range r.outs {
		last = append(last, func() { r.forgets(path) })
	}
	isWhole := func(row *modelRow) bool {
		return row.isBelow(func(above *modelRow) bool {
			return above.step == StepDelete || above.isKind() && above.step == StepCopy && above.at[modelIndex(above.to)].kind == wire.Folder
		})
	}
	for _, is := range []func(row *modelRow) bool{
		func(row *modelRow) bool {
			return row.step == StepCopy && row.at[1-modelIndex(row.to)].kind == wire.Folder
		},
		func(row *modelRow) bool { return row.step == StepMove },
		func(row *modelRow) bool {
			return row.step == StepCopy && row.at[1-modelIndex(row.to)].kind == wire.File
		},
		func(row *modelRow) bool { return row.step == StepBoth },
		func(row *modelRow) bool { return row.step == StepDelete && !isWhole(row) },
	} {
		for _, row := range r.rows {
			if is(row) {
				steps = append(steps, r.stepsOf(row)...)
			}
		}
	}
	before := [2]map[string]*modelNode{maps.Clone(r.sides[0].nodes), maps.Clone(r.sides[1].nodes)}
	hasFailed := false
	for _, step := range steps {
		for !r.isCalm && r.has(7) {
			r.isDisturbed = true
			r.edits()
		}
		texts := r.texts()
		r.ifLost = nil
		why, line := step.do()
		r.says("  step: %s: %s", step.words, cmp.Or(why, "done"))
		now := r.texts()
		for text := range texts {
			if !now[text] {
				r.fails("%s: %q is gone from both sides and from the trash", step.words, text)
			}
		}
		if hasFailed = hasFailed || why != ""; why != "" {
			if r.meets("a step finds something else than the plan"); !r.isDisturbed && why != modelWaits {
				r.fails("%s: %s, though nobody has changed anything", step.words, why)
			}
		}
		if !r.isCalm && r.has(3) {
			r.meets("a run ends in the middle")
			if line != nil && r.has(50) {
				r.meets("a result is lost")
				r.says("  the run ends, and its last result is lost")
				if r.ifLost != nil {
					r.ifLost()
				}
			} else {
				if line != nil {
					last = append(last, line)
				}
				r.says("  the run ends")
			}
			for _, line := range last {
				line()
			}
			return
		}
		if line != nil {
			last = append(last, line)
		}
	}
	for _, line := range last {
		line()
	}
	r.tidies()
	if !r.isDisturbed && !hasFailed && r.hasFolders { // the folders of a store come and go by themselves
		r.counts(before)
	}
}

// tidies takes away what the memory has below folders that are at none of the sides any more, gone or absent. Without it nobody would read these
// lines again until such a folder comes back from a backup: then its files would count as known at one side and as gone at the other one, and go.
func (r *modelRun) tidies() {
	for _, path := range slices.Sorted(maps.Keys(r.memory)) {
		top := path
		for above := path; r.folders[above] == nil; above, _ = modelSplit(above) {
			top = above
		}
		above, _ := modelSplit(top)
		if f := r.folders[above]; top == path && r.folders[path] != nil || f.isUnread || f.isLost || slices.Contains(r.outs, top) {
			continue
		}
		if i := slices.IndexFunc(r.rows, func(row *modelRow) bool { return row.path == top }); i < 0 || r.rows[i].isBothFiles() {
			delete(r.memory, path)
			maps.DeleteFunc(r.truth, func(is string, _ modelTruth) bool { return strings.HasPrefix(is, path+"/") })
		}
	}
}

func (w *modelWorld) texts() map[string]bool {
	texts := map[string]bool{}
	for _, s := range w.sides {
		for _, n := range s.nodes {
			texts[n.text] = true
		}
		for _, text := range s.trash {
			texts[text] = true
		}
	}
	delete(texts, "") // folders, links and empty files
	return texts
}

func (row *modelRow) isBelow(is func(above *modelRow) bool) bool {
	for above := row.in.row; above != nil; above = above.in.row {
		if is(above) {
			return true
		}
	}
	return false
}

// counts compares what was done with what the plan says.
func (r *modelRun) counts(before [2]map[string]*modelNode) {
	type numbers struct{ new, gone, others int }
	var plan, done [2]numbers
	var goes func(f *modelFolder, i int) int
	goes = func(f *modelFolder, i int) int {
		n := f.along[i]
		for _, row := range f.rows {
			if row.at[i] != nil && row.new == nil {
				n++
			}
			if row.below != nil {
				n += goes(row.below, i)
			}
		}
		return n
	}
	for _, row := range r.rows {
		to := modelIndex(row.to)
		switch row.step {
		case StepCopy:
			if row.at[to] == nil {
				plan[to].new++
			} else if plan[to].others++; row.at[to].kind == wire.Folder {
				plan[to].gone += goes(row.below, to)
			}
		case StepMove:
			plan[to].new++
			plan[to].gone++
		case StepBoth:
			plan[1].others++
			plan[1].new++
			plan[0].new++
		case StepDelete:
			if row.isBelow(func(above *modelRow) bool {
				return above.step == StepDelete || above.isKind() && above.step == StepCopy
			}) {
				continue
			}
			if plan[to].gone++; row.below != nil {
				r.meets("a folder goes as a whole")
				plan[to].gone += goes(row.below, to)
			}
		}
	}
	for i, s := range r.sides {
		for path, n := range s.nodes {
			if before[i][path] == nil {
				done[i].new++
			} else if before[i][path] != n {
				done[i].others++
			}
		}
		for path := range before[i] {
			if s.nodes[path] == nil {
				done[i].gone++
			}
		}
	}
	if plan != done {
		r.fails("the plan says %+v, and what was done is %+v (new, gone and replaced at A and at B)", plan, done)
	}
}

// wouldBe is where a row is at a side, or where it would be.
func (r *modelRun) wouldBe(row *modelRow, i int) string {
	if row.is[i] != "" {
		return row.is[i]
	}
	folder := row.in.is[i]
	if folder == "" && row.in.row != nil {
		folder = r.wouldBe(row.in.row, i)
	}
	name := row.name()
	if line := row.pair.Line; line != nil {
		if name = string(line.NameA); i == 1 && line.NameB != nil {
			name = string(line.NameB)
		}
	}
	return modelJoin(folder, name)
}

func (r *modelRun) stepsOf(row *modelRow) []modelStep {
	to := modelIndex(row.to)
	words := fmt.Sprintf("%s %q to %s", row.step, cmp.Or(row.is[0], row.is[1]), row.to)
	switch {
	case row.step == StepBoth:
		return r.keepsBoth(row)
	case row.step == StepMove:
		return []modelStep{{words, func() (string, func()) { return r.moves(row, to) }}}
	case row.step == StepDelete:
		return []modelStep{{words, func() (string, func()) { return r.deletes(row, to) }}}
	case row.at[1-to].kind == wire.Folder:
		return []modelStep{{words, func() (string, func()) { return r.makes(row, to) }}}
	}
	return []modelStep{{words, func() (string, func()) { return r.copies(row, to) }}}
}

// place frees the place of a row, if something is there by the plan, and returns it. Otherwise it has to be free.
func (r *modelRun) place(row *modelRow, to int) (path, why string) {
	s := r.sides[to]
	if row.at[to] != nil {
		// A file with this name in another spelling is a reason to take the folder away only if the folder itself is not there, too.
		_, spelling := modelSplit(row.is[to])
		if is, n := r.sides[1-to].find(modelJoin(row.in.is[1-to], spelling)); row.isKind() && n != nil && is != row.is[1-to] {
			return "", fmt.Sprintf("%q is there, too", is)
		}
		if row.at[to].kind == wire.Folder {
			why = r.takesFolder(row, to)
		} else {
			why = r.takes(row, to, false)
		}
		return row.is[to], why
	}
	_, name := modelSplit(row.is[1-to])
	folder := row.in.is[to]
	if row.in.row != nil && folder == "" && !r.hasFolders { // then the folder is no step of its own
		folder = r.wouldBe(row.in.row, to)
		s.makesFolders(modelJoin(folder, name), r.now)
	}
	if row.in.row != nil && folder == "" {
		return "", "its folder is not there"
	}
	if path = s.inFolder(modelJoin(folder, name)); path == "" {
		return "", "its folder is not there"
	}
	if is, n := s.find(path); n != nil {
		return "", fmt.Sprintf("%q is there already", is)
	}
	return path, ""
}

func (r *modelRun) makes(row *modelRow, to int) (string, func()) {
	if _, n := r.sides[1-to].find(row.is[1-to]); n == nil || n.kind != wire.Folder {
		return "the folder is gone", nil
	}
	path, why := r.place(row, to)
	if why != "" {
		return why, nil
	}
	if !r.hasFolders {
		return "", func() { r.forgetsLine(row.path) } // only the file in its place had to go
	}
	n := &modelNode{kind: wire.Folder, time: r.now.Truncate(r.sides[to].step)}
	r.sides[to].put(path, n, false)
	at := modelTruth{at: row.at}
	at.at[to] = n
	line := Line{Kind: wire.Folder}
	line.NameA, line.NameB = r.names(row, to, path)
	if row.isDone = true; row.below != nil {
		row.below.is[to], row.below.has[to] = path, true
	}
	return "", func() {
		if row.isKind() { // what the memory had below or at the place of the file counts no more
			r.forgetsLine(row.path)
		}
		r.remembers(row.path, line, at)
	}
}

// names are those of a line whose thing has just come to a side.
func (r *modelRun) names(row *modelRow, to int, path string) (a, b []byte) {
	names := [2]string{}
	_, names[to] = modelSplit(path)
	_, names[1-to] = modelSplit(row.is[1-to])
	if names[0] == names[1] {
		return []byte(names[0]), nil
	}
	return []byte(names[0]), []byte(names[1])
}

// forgetsLine takes only the line itself, because those below it can be new.
func (w *modelWorld) forgetsLine(path string) {
	folder, name := modelSplit(path)
	w.saves(folder, slices.DeleteFunc(w.lines(folder), func(is Line) bool { return w.key(string(is.NameA)) == name }))
	delete(w.truth, path)
}

// arrives puts a copy of a file to a side, and returns the line of the two. isAsSeen: the source is still the one of the look.
func (r *modelRun) arrives(row *modelRow, to int, path string, source *modelNode, isAsSeen bool) func() {
	from, s := r.sides[1-to], r.sides[to]
	n := &modelNode{kind: wire.File, text: source.text, size: source.size, time: source.time, isCopy: !s.hasStamps}
	if !s.keepsTimes {
		r.passes()
		n.time = r.now
	}
	n.time = n.time.Truncate(s.step)
	for is, twin := range s.nodes { // "é" in another form, or "A" beside "a", with the same size and time: if one of them goes, the other one looks like it
		if is != path && names.Key(is, true) == names.Key(path, true) && twin.kind == wire.File && twin.text != n.text && twin.size == n.size &&
			twin.time.Sub(n.time).Abs() <= 3*time.Second {
			panic(modelGap{})
		}
	}
	s.put(path, n, true)
	print := func(s *modelSide, n *modelNode, at time.Time, isRough bool) Print {
		is := Print{Size: &n.size, Time: &Moment{at}, Rough: isRough}
		if s.hasStamps {
			is.Stamp = "tag-" + n.text
		}
		return is
	}
	at := modelTruth{}
	at.rough[to], at.rough[1-to] = !s.hasStamps, !isAsSeen && !from.hasStamps
	var prints [2]Print
	at.at[to], prints[to] = n, print(s, n, n.time, true)
	at.at[1-to], prints[1-to] = source, print(from, source, from.shown(source), false)
	if !isAsSeen { // a question for one file can say more than the list does
		prints[1-to] = print(from, source, source.time, true)
		key := names.Key(row.is[1-to], true)
		from.past[key] = append(from.past[key], modelPast{size: source.size, time: from.shown(source), text: source.text, rough: true})
	}
	line := Line{Kind: wire.File, A: prints[0], B: prints[1]}
	line.NameA, line.NameB = r.names(row, to, path)
	folder, _ := modelSplit(row.path)
	key := modelJoin(folder, r.modelWorld.key(string(line.NameA)))
	if was := r.truth[key]; was.had(to, n) && was.at[to].text != n.text && was.at[1-to] != nil {
		// The memory still has the file before this one, and here the two look the same. Should the source go back to what it was, all is as
		// at the last run for everybody who trusts times.
		r.ifLost = func() { r.hides(to, n, was.at[1-to]) }
	}
	return func() {
		if row.isKind() {
			r.forgets(key)
		}
		r.remembers(key, line, at)
	}
}

func (r *modelRun) copies(row *modelRow, to int) (string, func()) {
	_, source := r.sides[1-to].find(row.is[1-to])
	if source == nil || source.kind != wire.File {
		return "the source is gone", nil
	}
	path, why := r.place(row, to)
	if why != "" {
		return why, nil
	}
	row.isDone = true
	return "", r.arrives(row, to, path, source, r.sides[1-to].looksLike(source, row.at[1-to]))
}

func (r *modelRun) moves(row *modelRow, to int) (string, func()) {
	s, other := r.sides[to], r.sides[1-to]
	from := row.from.is[to]
	is, n := s.find(from)
	if is != from || !s.looksLike(n, row.from.at[to]) {
		return "it is not the file of the plan any more", nil
	}
	if _, n := other.find(row.is[1-to]); !other.looksLike(n, row.at[1-to]) {
		return "the new name has another file by now", nil
	}
	if is, n := other.find(r.wouldBe(row.from, 1-to)); n != nil {
		return fmt.Sprintf("%q is there again", is), nil
	}
	path, why := r.place(row, to)
	if why != "" {
		return why, nil
	}
	if _, still := other.find(r.wouldBe(row.from, 1-to)); r.truth[row.from.path].has(1-to, still) {
		r.fails("%q at %s gets another name, and the other side still has the old one", from, s.name)
	}
	if !r.isLast(row.from, to, n) {
		r.fails("%q at %s gets another name, and it is not as at the last run", from, s.name)
	}
	delete(s.nodes, from)
	s.put(path, n, false)
	s.prunes()
	past := s.past[names.Key(path, true)]
	past[len(past)-1].moved, s.moved = true, append(s.moved, path)
	row.isDone = true
	var prints [2]Print
	// What the side shows now, and not at the look: with a stamp, it is the file of the plan also if somebody has given it another time. The rename
	// can have changed the stamp.
	prints[to], prints[1-to] = Print{Size: &n.size, Time: &Moment{s.shown(n)}}, r.lookPrint(row, 1-to)
	line := Line{Kind: wire.File, A: prints[0], B: prints[1]}
	line.NameA, line.NameB = r.names(row, to, path)
	at := modelTruth{}
	at.at[to], at.at[1-to] = n, row.at[1-to]
	return "", func() {
		r.forgets(row.from.path)
		r.remembers(row.path, line, at)
	}
}

func (r *modelRun) deletes(row *modelRow, to int) (string, func()) {
	if is, n := r.sides[1-to].find(r.wouldBe(row, 1-to)); n != nil {
		return fmt.Sprintf("%q is there again", is), nil
	}
	why := ""
	if row.at[to].kind == wire.Folder {
		why = r.takesFolder(row, to)
	} else {
		why = r.takes(row, to, true)
	}
	if why != "" {
		return why, nil
	}
	return "", func() { r.forgets(row.path) }
}

// takes brings the file of a row to the trash, if it is still the one of the plan.
func (r *modelRun) takes(row *modelRow, to int, isDeletion bool) string {
	s := r.sides[to]
	is, n := s.find(row.is[to])
	if n == nil || is != row.is[to] || !s.looksLike(n, row.at[to]) {
		return "it is not the file of the plan any more"
	}
	if slices.ContainsFunc(row.waits, func(row *modelRow) bool { return !row.isDone }) {
		return modelWaits
	}
	r.mayGo(row, to, n, isDeletion)
	s.trash = append(s.trash, n.text)
	s.remove(is)
	return ""
}

// takesFolder reads all of a folder once more. Only what the plan has shown may be in it.
func (r *modelRun) takesFolder(row *modelRow, to int) string {
	s := r.sides[to]
	is, n := s.find(row.is[to])
	if n == nil || n.kind != wire.Folder || is != row.is[to] {
		return "it is not the folder of the plan any more"
	}
	planned := map[string]*modelRow{}
	waits := false
	var walk func(f *modelFolder)
	walk = func(f *modelFolder) {
		for _, row := range f.rows {
			if row.at[to] != nil && row.step == StepDelete && modelIndex(row.to) == to {
				planned[row.is[to]] = row
				waits = waits || slices.ContainsFunc(row.waits, func(row *modelRow) bool { return !row.isDone })
			}
			if row.below != nil {
				walk(row.below)
			}
		}
	}
	if row.below != nil {
		walk(row.below)
	}
	if waits {
		return modelWaits
	}
	paths := s.tree(is)[1:]
	goesAlong := func(path string) bool {
		for ; path != is; path, _ = modelSplit(path) {
			if n := s.nodes[path]; r.leaveOut(path, n.kind == wire.Folder) == GoesAlong {
				return true
			}
		}
		return false
	}
	for _, path := range paths {
		if s.nodes[path].kind == wire.Folder && !r.hasFolders {
			continue
		}
		if row := planned[path]; (row == nil || !s.looksLike(s.nodes[path], row.at[to])) && !goesAlong(path) {
			return fmt.Sprintf("%q in it is not as in the plan", path)
		}
	}
	for _, path := range paths {
		if row := planned[path]; row != nil && !goesAlong(path) { // by now it can be one of our trash folders
			r.mayGo(row, to, s.nodes[path], true)
		}
	}
	for _, path := range slices.Backward(append([]string{is}, paths...)) {
		if n := s.nodes[path]; n != nil { // in a store, the folders go by themselves
			s.trash = append(s.trash, n.text)
			s.remove(path)
		}
	}
	return ""
}

// mayGo asks once more, right when something goes, whether it may.
func (r *modelRun) mayGo(row *modelRow, to int, n *modelNode, isDeletion bool) {
	name := r.sides[to].name
	if n.text != row.at[to].text || n.kind != row.at[to].kind {
		r.fails("the plan has shown %s for %q at %s, and what goes is %s", row.at[to].words(), row.path, name, n.words())
	}
	if n.kind == wire.Link || r.leaveOut(row.is[to], n.kind == wire.Folder) != In {
		r.fails("%q at %s goes, and no run may touch it", row.path, name)
	}
	if r.isStillLeft(row.path, row.at) {
		r.fails("%q at %s goes, and somebody wants it as it is", row.path, name)
	}
	if to == 0 && r.isOneWay() {
		r.fails("%q goes from the original", row.path)
	}
	from := 1 - to
	if _, still := r.sides[from].find(r.wouldBe(row, from)); isDeletion && r.truth[row.path].has(from, still) {
		r.fails("%q goes at %s, and it is still at the other side", row.path, name)
	}
	line := row.pair.Line
	// After a rename or a copy the memory can have less, or more, than the next list shows. Then nobody can see that two files are one.
	hasTrace := line != nil && !line.Left && !row.linePrint(from).Rough && (row.linePrint(from).Stamp != "") == r.sides[from].hasStamps
	if isDeletion && n.kind == wire.File && n.size > 0 && !row.isExplicit && hasTrace {
		for _, other := range r.rows {
			at := other.at[from]
			if at == nil || other.pair.Line != nil || other.found(from).Entry == nil || other.isDone || other.step == StepRemember {
				continue
			}
			isAbove := row.isBelow(func(above *modelRow) bool { return above == other })
			if isAbove || at.text != n.text || !r.sides[from].looksLike(at, r.truth[row.path].at[from]) {
				continue
			}
			r.fails("%q goes at %s, and the other side has the file as %q, which has not come here", row.path, name, other.path)
		}
	}
	isChosen := row.isExplicit || row.isBelow(func(above *modelRow) bool { return above.isExplicit })
	if isDeletion && !isChosen && (r.mode == wire.ModeCopy || r.mode == wire.ModeMerge) {
		r.fails("%q is deleted at %s in the mode %s", row.path, name, r.mode)
	}
	if n.kind == wire.File && !row.isExplicit && !r.isLast(row, to, n) {
		r.fails("%q at %s is not as at the last run, nobody was asked, and it goes: %s", row.path, name, n.words())
	}
}

// keepsBoth has three steps, and the run can end between any two of them.
func (r *modelRun) keepsBoth(row *modelRow) []modelStep {
	a, b := r.sides[0], r.sides[1]
	name := "" // that the file of B gets
	var isOneDone bool
	return []modelStep{
		{fmt.Sprintf("give %q another name at b", row.path), func() (string, func()) {
			is, n := b.find(row.is[1])
			if n == nil || is != row.is[1] || !b.looksLike(n, row.at[1]) {
				return "it is not the file of the plan any more", nil
			}
			for i := 10 * r.run; ; i++ { // never a name that a run has just taken away
				name = fmt.Sprintf("%s (B %d)", row.is[1], i)
				_, base := modelSplit(name)
				_, atA := a.find(modelJoin(row.in.is[0], base))
				if _, atB := b.find(name); atA == nil && atB == nil {
					break
				}
			}
			delete(b.nodes, is)
			b.put(name, n, false)
			b.prunes()
			isOneDone = true
			return "", nil
		}},
		{fmt.Sprintf("copy %q to b", row.path), func() (string, func()) {
			_, source := a.find(row.is[0])
			if !isOneDone || source == nil || source.kind != wire.File {
				return "the step before has failed, or the source is gone", nil
			}
			at := b.inFolder(row.is[1])
			if at == "" {
				return "its folder is not there", nil
			}
			if is, n := b.find(at); n != nil {
				return fmt.Sprintf("%q is there already", is), nil
			}
			return "", r.arrives(row, 1, at, source, a.looksLike(source, row.at[0]))
		}},
		{fmt.Sprintf("copy the version of b of %q to a", row.path), func() (string, func()) {
			_, source := b.find(name)
			if !isOneDone || source == nil || source.kind != wire.File {
				return "the step before has failed, or the source is gone", nil
			}
			_, base := modelSplit(name)
			at := a.inFolder(modelJoin(row.in.is[0], base))
			if at == "" {
				return "its folder is not there", nil
			}
			if is, n := a.find(at); n != nil {
				return fmt.Sprintf("%q is there already", is), nil
			}
			return "", r.arrives(&modelRow{in: row.in, path: row.path, is: [2]string{at, name}}, 0, at, source, b.looksLike(source, row.at[1]))
		}},
	}
}

// The end.

// ends lets a person decide whatever is open. Then the sides have to be the same, as far as the mode and the rules want that.
func (w *modelWorld) ends() {
	w.says("from now on, nobody changes anything")
	for try := 0; w.runs(true, true) > 0; try++ {
		if try == 8 {
			w.fails("the plan does not get empty")
		}
	}
	if w.runs(false, true) > 0 {
		w.fails("a run without a person finds something to do where one with a person did not")
	}
	paths := [2]map[string][]string{{}, {}} // by key
	all := map[string]bool{}
	for i, s := range w.sides {
		for _, path := range s.paths() {
			paths[i][w.key(path)] = append(paths[i][w.key(path)], path)
			all[w.key(path)] = true
		}
	}
	if w.mode != wire.ModeCopy && (w.mode != wire.ModeMirror || w.sides[0].proves) { // otherwise nobody reads what stays anyway
		for _, path := range slices.Sorted(maps.Keys(w.truth)) {
			if w.isThere(path) == [2]*modelNode{} && !w.isInStuck(path, paths) {
				w.fails("%q is at none of the sides, and the memory still has it: a file that comes back would count as known", path)
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(all)) {
		var at [2]*modelNode
		for i, s := range w.sides {
			if is := paths[i][path]; len(is) > 0 {
				at[i] = s.nodes[is[0]]
			}
		}
		isFolder := func(n *modelNode) bool { return n == nil || n.kind == wire.Folder }
		if w.isSame(at) || !w.hasFolders && isFolder(at[0]) && isFolder(at[1]) || w.mayDiffer(path, at, paths) {
			continue
		}
		w.fails("%q is not the same in the end: A has %s, and B has %s", path, at[0].words(), at[1].words())
	}
}

func (w *modelWorld) isSame(at [2]*modelNode) bool {
	a, b := at[0], at[1]
	return a != nil && b != nil && a.kind == b.kind && (a.text == b.text || w.hidden[[2]string{a.text, b.text}])
}

// mayDiffer says whether the design has a reason why the two sides are not the same at a path.
func (w *modelWorld) mayDiffer(path string, at [2]*modelNode, paths [2]map[string][]string) bool {
	if w.isInStuck(path, paths) {
		return true
	}
	a, b := at[0], at[1]
	was, isKnown := w.truth[path]
	if w.mode == wire.ModeCopy {
		// B can have more, and what somebody has changed there stays, as long as nobody changes it in A too.
		return a == nil || b != nil && (!was.has(1, b) || was.has(0, a))
	}
	if a != nil && b != nil {
		return false
	}
	here, there := 0, 1 // where it is, and where it is missing
	if a == nil {
		here, there = 1, 0
	}
	if !w.sides[there].proves && (w.mode == wire.ModeMirror && there == 0 || isKnown) {
		return true // perhaps it is only hidden
	}
	for is := range paths[here] { // a folder with something that has to stay
		if strings.HasPrefix(is, path+"/") && w.isStuck(is, paths) {
			return true
		}
	}
	// Perhaps it has another name there, and that cannot come here.
	if isKnown && was.at[there] != nil {
		s := w.sides[there]
		for _, n := range s.nodes {
			if n.kind == wire.File && n.size > 0 && s.looksLike(n, was.at[there]) {
				return true
			}
		}
	}
	return w.waitsInside(path, here, paths)
}

// waitsInside says whether something in a folder perhaps has another name at the other side, and that cannot come here. What has the name of the
// folder itself is no reason.
func (w *modelWorld) waitsInside(folder string, here int, paths [2]map[string][]string) bool {
	there := 1 - here
	for is := range paths[here] {
		n := w.truth[is].at[there]
		if !strings.HasPrefix(is, folder+"/") || n == nil || n.kind != wire.File || n.size == 0 {
			continue
		}
		for path, other := range w.sides[there].nodes {
			if other.kind == wire.File && w.key(path) != folder && w.sides[there].looksLike(other, n) {
				return true
			}
		}
	}
	return false
}

// isInStuck says the same for a path and all folders around it.
func (w *modelWorld) isInStuck(path string, paths [2]map[string][]string) bool {
	for ; path != ""; path, _ = modelSplit(path) {
		if w.isStuck(path, paths) {
			return true
		}
	}
	return false
}

// isStuck says whether no run may touch a path.
func (w *modelWorld) isStuck(path string, paths [2]map[string][]string) bool {
	var kinds [2]wire.EntryKind
	for i, s := range w.sides {
		is := paths[i][path]
		if len(is) > 1 {
			return true
		}
		if len(is) == 0 {
			continue
		}
		_, name := modelSplit(is[0])
		n, other := s.nodes[is[0]], w.sides[1-i]
		if kinds[i] = n.kind; n.kind == wire.Link || other.refuses != "" && strings.Contains(name, other.refuses) {
			return true
		}
		if w.isOut(is[0], n.kind == wire.Folder) != In {
			return true
		}
	}
	if w.isStillLeft(path, w.isThere(path)) {
		return true
	}
	if kinds[0] == "" || kinds[1] == "" || kinds[0] == kinds[1] {
		return false
	}
	if w.mode == wire.ModeCopy {
		return true
	}
	folder := 0 // a file against a folder with something that has to stay, or to wait
	if kinds[1] == wire.Folder {
		folder = 1
	}
	if w.waitsInside(path, folder, paths) {
		return true
	}
	for is := range paths[folder] {
		if strings.HasPrefix(is, path+"/") && w.isStuck(is, paths) {
			return true
		}
	}
	return false
}
