package copies

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

var (
	modelSeed  = flag.Uint64("model.seed", 0, "run only this one of the random tests")
	modelFirst = flag.Uint64("model.first", 1, "the first one")
	modelCount = flag.Int("model.count", 60, "how many random tests")
)

// world is a server with files, a state.db with the steps of ours, and a store beside both, with what it should have.
type world struct {
	*bench
	random *rand.Rand
	disk   *mortal
	plain  *plain
	server map[string]int // the version of each file; 0 is a folder
	// contents are those of all versions that there ever were. A version has a time of its own.
	contents []string
	written  []Step // all that state.db has
	pending  []Step // those that the store has not heard of
	when     int    // counts the requests
	saw      []moment
	readers  []held
	// gaps are versions and folders that can be missing, because they were damaged, or had to go for others.
	gaps map[string]bool
	// loose says that anything that nobody keeps can be missing.
	loose bool
	log   []string
}

// moment is one to which a failure of the power can go back.
type moment struct {
	files databaseFiles
	plain *plain
}

type held struct {
	r       *Reader
	version int
}

func newWorld(t *testing.T, seed uint64) *world {
	w := &world{random: rand.New(rand.NewPCG(seed, 1)), disk: newMortal(seed), plain: newPlain(), server: map[string]int{}, contents: []string{""}, gaps: map[string]bool{}}
	w.bench = newBench(t, func(cfg *Config) { cfg.files = w.disk.opens })
	for _, path := range []string{"docs", "docs/sub", "pics", "docs-2"} {
		w.server[path] = 0
	}
	for _, path := range []string{"a", "docs/a", "docs/b", "docs/sub/a", "docs/sub/b", "pics/a", "docs-2/a"} {
		w.saves(path)
	}
	w.plain.generation = w.generation
	return w
}

func (w *world) says(format string, args ...any) { w.log = append(w.log, fmt.Sprintf(format, args...)) }

// saves gives a file a new version.
func (w *world) saves(path string) {
	n := len(w.contents)
	size := []int{w.random.IntN(50), w.random.IntN(5000), w.random.IntN(3 * part), firstPart + w.random.IntN(part)}[w.random.IntN(4)]
	text := fmt.Sprintf("version %d of %s. ", n, path)
	w.contents = append(w.contents, strings.Repeat(text, size/len(text)+1))
	w.server[path] = n
}

// entry is what the server says of a path.
func (w *world) entry(path string) wire.Entry {
	n := w.server[path]
	if n == 0 {
		return folderEntry(path)
	}
	return w.versionAt(path, n)
}

func (w *world) versionAt(path string, n int) wire.Entry {
	_, name := split(path)
	size, at := int64(len(w.contents[n])), savedAt.Add(time.Duration(n)*time.Second)
	return wire.Entry{Name: name, Path: path, Kind: wire.File, Size: &size, MTime: &at}
}

// versionOf is the opposite.
func versionOf(e wire.Entry) int { return int(e.MTime.Sub(savedAt) / time.Second) }

func (w *world) listing(folder string) wire.Listing {
	l := wire.Listing{Complete: true}
	for _, path := range slices.Sorted(maps.Keys(w.server)) {
		if in, _ := split(path); in == folder && path != "" {
			l.Entries = append(l.Entries, w.entry(path))
		}
	}
	return l
}

func (w *world) pick(isWanted func(path string) bool) string {
	var all []string
	for _, path := range slices.Sorted(maps.Keys(w.server)) {
		if isWanted(path) {
			all = append(all, path)
		}
	}
	if len(all) == 0 {
		return ""
	}
	return all[w.random.IntN(len(all))]
}

func (w *world) aFile() string { return w.pick(func(path string) bool { return w.server[path] != 0 }) }
func (w *world) aFolder() string {
	return w.pick(func(path string) bool { return w.server[path] == 0 })
}

// ask is the moment in which a request begins.
func (w *world) ask() (began time.Time, when int) {
	w.when++
	return time.Now(), w.when
}

// follows tells the store of the steps that it has not heard of.
func (w *world) follows(steps []Step) error {
	err := w.Follow("c_nas", w.generation, steps)
	return err
}

// does is one step of the test. apply changes what should be there, when it has come through.
func (w *world) does() (apply func(p *plain)) {
	switch what := w.random.IntN(100); {
	case what < 15: // a program looks into a folder
		folder := w.pick(func(path string) bool { return w.server[path] == 0 })
		if w.random.IntN(4) == 0 {
			folder = ""
		}
		began, when := w.ask()
		l, generation := w.listing(folder), w.generation
		if w.random.IntN(6) == 0 {
			l.Lost, l.Complete = "a name", false
		}
		if w.random.IntN(3) == 0 { // the answer is late, and comes after others and after steps
			w.says("a list of %q is on its way", folder)
			w.saw = slices.Insert(w.saw, 0, moment{}) // see late
			w.late(folder, l, began, when, generation)
			return nil
		}
		w.says("a list of %q at %d: %s", folder, generation, namesOf(l))
		_ = w.Saw(nas(folder), "", l, began, generation)
		return func(p *plain) { p.saw(folder, "", l, when, generation) }
	case what < 20: // or asks for one name
		path := w.aFile()
		if path == "" {
			return nil
		}
		folder, name := split(path)
		if w.random.IntN(3) == 0 {
			name = "missing"
		}
		l := wire.Listing{}
		if name != "missing" {
			l.Entries = []wire.Entry{w.entry(path)}
		}
		began, when := w.ask()
		w.says("a look at %q in %q", name, folder)
		_ = w.Saw(nas(folder), name, l, began, w.generation)
		return func(p *plain) { p.saw(folder, name, l, when, w.generation) }
	case what < 45: // or reads a file
		path := w.aFile()
		if path == "" {
			return nil
		}
		version, e, isFirm := w.server[path], w.entry(path), w.random.IntN(3) > 0
		began, asked := w.ask()
		w.when++
		when := w.when
		first := Sight{e, began.Add(-time.Hour), began}
		if isFirm {
			first.Answered = began.Add(-2 * time.Second)
		}
		c := w.Catch(Caught{At: nas(path), Listed: e, First: first, Now: e, From: began, Generation: w.generation})
		content := w.contents[version]
		for off := 0; off < len(content); off += 50_000 {
			c.Add(int64(off), []byte(content[off:min(len(content), off+50_000)]))
		}
		isGivenUp := w.random.IntN(8) == 0
		if isGivenUp {
			c.End()
		}
		to := time.Now()
		c.Whole(to, Sight{e, time.Now(), time.Now()})
		<-c.Over()
		w.says("a read of %q, version %d, firm %t, given up %t", path, version, isFirm, isGivenUp)
		if isGivenUp || !w.disk.isDead && w.loose && !w.hasCome(path, version) {
			return nil
		}
		return func(p *plain) { p.came(path, e, version, isFirm, asked, when, w.generation) }
	case what < 52: // a program saves a file, and the version comes out of the spool
		path := w.aFile()
		if w.random.IntN(3) == 0 {
			path = join(w.aFolder(), fmt.Sprint("new", w.random.IntN(3)))
		}
		if n, isThere := w.server[path]; path == "" || isThere && n == 0 {
			return nil
		}
		w.saves(path)
		e, version := w.entry(path), w.server[path]
		apply := w.stepped(Step{Came: map[string]wire.Entry{path: e}})
		if w.disk.isDead {
			return apply
		}
		if apply != nil {
			apply(w.plain)
		}
		f, err := testspool.New().Make(1)
		if err != nil {
			w.Fatal(err)
		}
		if _, err := f.Append([]byte(w.contents[version])); err != nil {
			w.Fatal(err)
		}
		sum := sha256.Sum256([]byte(w.contents[version]))
		asked, when := w.ask()
		err = w.Take(context.Background(), f, Sent{At: nas(path), Now: e, Asked: asked, SHA256: hex.EncodeToString(sum[:]), Generation: w.generation})
		w.says("the version %d of %q comes from the spool: %v", version, path, err)
		if err != nil && !w.disk.isDead {
			if !w.loose {
				w.Errorf("version %d was not taken: %v", version, err)
			}
			return nil
		}
		return func(p *plain) { p.came(path, e, version, false, when, when, w.generation) }
	case what < 68:
		return w.steps()
	case what < 72: // others change something, and nobody hears of it
		if path := w.aFile(); path != "" && w.random.IntN(2) == 0 {
			w.saves(path)
			w.says("somebody else saves version %d of %q", w.server[path], path)
		} else if len(w.server) > 8 {
			delete(w.server, path)
			w.says("somebody else deletes %q", path)
		}
	case what < 75: // the server says no
		path := w.pick(func(path string) bool { return true })
		_, when := w.ask()
		if path != "" && w.random.IntN(3) == 0 {
			w.says("%q is erased", path)
			w.plain.ends(path, when)
			if err := w.Erase(nas(path)); err != nil && !w.disk.isDead {
				w.Errorf("erased: %v", err)
			}
			return func(p *plain) { p.erase(path, when) }
		}
		w.says("nobody may use %q", path)
		w.plain.ends(path, when) // also if the rest does not come through
		_ = w.Forget(nas(path))
		return func(p *plain) { p.forget(path, when) }
	case what < 78: // one click
		folder := w.aFolder()
		w.says("frees %q", folder)
		_, _ = w.Free(nas(folder))
		return func(p *plain) {
			maps.DeleteFunc(p.copies, func(path string, _ *plainCopy) bool { return isIn(path, folder) && !p.keeps(path) })
		}
	case what < 81: // what somebody keeps
		var pins []string
		var places []wire.Location
		for range w.random.IntN(3) {
			path := w.pick(func(path string) bool { return true })
			pins, places = append(pins, path), append(places, nas(path))
		}
		w.says("keeps %q", pins)
		w.cfg.Kept = places // as state.db has it
		_ = w.Keep(places)
		return func(p *plain) { p.kept = pins }
	case what < 84: // aside, and back
		path := w.aFile()
		c, ok := w.Find(nas(path), w.generation)
		if !ok {
			return nil
		}
		w.says("%q goes aside", path)
		_ = w.Aside(c.N)
		return func(p *plain) {
			if is := p.copies[path]; is != nil {
				p.asides[is.version] = true
				delete(p.copies, path)
			}
		}
	case what < 87: // room is needed
		need := int64(w.random.IntN(300_000))
		w.says("%d bytes have to go", need)
		w.loose = true
		w.evicts(need, w.random.IntN(2) == 0)
	case what < 90: // the disk gets full, and has room again
		w.disk.mu.Lock()
		w.disk.room = int64(w.random.IntN(400_000))
		if w.random.IntN(2) == 0 {
			w.disk.room = 1 << 40
		}
		w.says("the disk has room for %d", w.disk.room)
		w.disk.mu.Unlock()
		w.loose = true
	case what < 93: // a file changes on the disk
		if all := w.files(); len(all) > 0 {
			path := filepath.Join(w.cfg.Folder, all[w.random.IntN(len(all))])
			p, err := os.ReadFile(path)
			if err != nil {
				w.Fatal(err)
			}
			w.says("%s is damaged", filepath.Base(path))
			w.gapsIn(p)
			if len(p) > 0 {
				p[w.random.IntN(len(p))] ^= 1 << w.random.IntN(8)
			}
			if w.random.IntN(3) == 0 {
				p = p[:len(p)/2]
			}
			if err := os.WriteFile(path, p, 0o600); err != nil {
				w.Fatal(err)
			}
		}
	case what < 96: // somebody opens a copy, and keeps it open
		path := w.aFile()
		if c, ok := w.Find(nas(path), w.generation); ok {
			if r, err := w.Open(c.N, w.generation); err == nil {
				w.says("opens %q", path)
				w.readers = append(w.readers, held{r, versionOfContent(w, c)})
			}
		}
	default:
		w.says("a new engine")
		w.closesReaders()
		if err := w.Close(); err != nil && !w.disk.isDead {
			w.Errorf("the end: %v", err)
		}
		if !w.disk.isDead {
			w.starts()
		}
	}
	return nil
}

// versionOfContent returns which content a copy has to have: its hash says it, and the version has been compared before.
func versionOfContent(w *world, c Copy) int {
	for i := range len(w.contents) + 1 {
		n := i - 1
		if i == 0 { // two versions can have one content, after a server has given the file another time
			n = versionOf(c.Listed)
		}
		content := w.contents[n]
		if sum := sha256.Sum256([]byte(content)); hex.EncodeToString(sum[:]) == c.SHA256 {
			return n
		}
	}
	w.Errorf("a copy has a content that nobody has ever written: %+v", c)
	return 0
}

// hasCome reports whether a version is here. On a disk without room, nobody is told.
func (w *world) hasCome(path string, version int) bool {
	c, ok := w.Find(nas(path), w.generation)
	return ok && versionOf(c.Listed) == version
}

// shrinks takes out of the model what had to go for others, or was damaged. What a person keeps never has to go.
func (w *world) shrinks() {
	rows := map[string]bool{}
	p := w.plain
	err := w.db.look(func(tx *transaction) error {
		return tx.each("SELECT 'copy', folder, name, firm FROM copies WHERE state = 'whole' UNION ALL SELECT iif(name = '', 'list', 'name'), folder, name, 0 FROM lists", nil, func(scan func(...any) error) error {
			var what, folder, name string
			var isFirm bool
			err := scan(&what, &folder, &name, &isFirm)
			if what != "list" {
				folder = join(folder, name)
			}
			rows[what+" "+folder] = true
			if c := p.copies[folder]; what == "copy" && c != nil && w.loose && !isFirm { // the firm one had to go for the next one
				c.isFirm = false
			}
			return err
		})
	})
	if err != nil {
		w.Error(err)
	}
	maps.DeleteFunc(p.copies, func(path string, c *plainCopy) bool {
		return !rows["copy "+path] && (w.gaps[fmt.Sprint(c.version)] || w.loose && !p.keeps(path))
	})
	maps.DeleteFunc(p.lists, func(path string, _ *plainList) bool { return !rows["list "+path] && w.loose && !p.keeps(path) })
	maps.DeleteFunc(p.names, func(path string, one *plainList) bool {
		folder, _ := split(path)
		if l := p.lists[folder]; l != nil && (one.generation > l.generation || one.generation == l.generation && one.when > l.when) {
			return false // the list is wrong without it, as the next look will show
		}
		return !rows["name "+path] && w.loose && !p.keeps(path)
	})
}

func (w *world) gapsIn(p []byte) {
	for n, content := range w.contents {
		if string(p) == content {
			w.gaps[fmt.Sprint(n)] = true
		}
	}
}

// late lets one of the answers that are on their way come now and then.
func (w *world) late(folder string, l wire.Listing, began time.Time, when int, generation int64) {
	w.saw = w.saw[1:]
	if w.random.IntN(2) == 0 {
		if apply := w.steps(); apply != nil {
			if w.disk.isDead {
				return
			}
			apply(w.plain)
		}
	}
	if _, isStill := w.server[folder]; !isStill && folder != "" {
		return
	}
	now, whenNow := w.ask()
	if w.random.IntN(2) == 0 {
		other := w.listing(folder)
		if w.Saw(nas(folder), "", other, now, w.generation) == nil {
			w.plain.saw(folder, "", other, whenNow, w.generation)
		}
	}
	if w.Saw(nas(folder), "", l, began, generation) == nil {
		w.plain.saw(folder, "", l, when, generation)
	}
}

// steps does something at the server through us.
func (w *world) steps() (apply func(p *plain)) {
	path := w.pick(func(path string) bool { return true })
	_, name := split(path)
	switch what := w.random.IntN(7); {
	case what == 0 && len(w.server) > 8:
		maps.DeleteFunc(w.server, func(other string, _ int) bool { return isIn(other, path) })
		return w.stepped(Step{Gone: []string{path}})
	case what == 1:
		folder := join(w.aFolder(), fmt.Sprint("made", w.random.IntN(3)))
		if _, isThere := w.server[folder]; isThere {
			return nil
		}
		w.server[folder] = 0
		return w.stepped(Step{Came: map[string]wire.Entry{folder: w.entry(folder)}})
	case what == 2: // a person, and nobody has written down what has happened
		if w.server[path] != 0 {
			w.saves(path)
		}
		return w.stepped(Step{Touched: []string{path}})
	case what == 3:
		if w.server[path] == 0 {
			return nil
		}
		w.saves(path)
		return w.stepped(Step{Touched: []string{path}, Came: map[string]wire.Entry{path: w.entry(path)}})
	case what == 4 && w.server[path] != 0: // touch, or chmod
		if w.random.IntN(3) > 0 {
			w.contents = append(w.contents, w.contents[w.server[path]])
			w.server[path] = len(w.contents) - 1
		}
		return w.stepped(Step{Came: map[string]wire.Entry{path: w.entry(path)}, Same: []string{path}})
	}
	to := join(w.aFolder(), []string{name, "moved", "a"}[w.random.IntN(3)])
	if _, isThere := w.server[to]; isIn(to, path) || isIn(path, to) || isThere && (w.server[to] == 0 || w.server[path] == 0) {
		return nil
	}
	delete(w.server, to)
	for other, n := range maps.Clone(w.server) {
		if isIn(other, path) {
			delete(w.server, other)
			w.server[to+strings.TrimPrefix(other, path)] = n
		}
	}
	if n := w.server[to]; n != 0 && w.random.IntN(3) == 0 { // a store gives it another time
		w.contents = append(w.contents, w.contents[n])
		w.server[to] = len(w.contents) - 1
	}
	s := Step{Moved: []Move{{path, to}}, Came: map[string]wire.Entry{to: w.entry(to)}}
	if w.random.IntN(4) == 0 {
		s.Came = nil
	}
	return w.stepped(s)
}

// stepped writes a step down, and tells the store of it now or later.
func (w *world) stepped(s Step) (apply func(p *plain)) {
	w.generation++
	s.Generation = w.generation
	w.says("step %d: %+v", w.generation, s)
	w.written = append(w.written, s)
	if w.pending = append(w.pending, s); w.random.IntN(3) == 0 {
		return nil
	}
	return w.told()
}

func (w *world) told() (apply func(p *plain)) {
	steps := w.pending
	w.pending = nil
	if err := w.follows(steps); err != nil {
		w.pending = steps
	}
	return func(p *plain) {
		for _, s := range steps {
			p.applies(s)
		}
	}
}

// starts is the next engine, which begins with the steps in state.db.
func (w *world) starts() {
	w.when++
	w.plain.ended = []plainCut{{"", w.when}}
	if warnings := w.opens(); len(warnings) > 0 {
		w.Errorf("warnings: %q", warnings)
	}
	if apply := w.told(); apply != nil {
		apply(w.plain)
	}
}

func (w *world) closesReaders() {
	for _, h := range w.readers {
		w.reads(h)
		h.r.Close()
	}
	w.readers = nil
}

// reads compares what somebody reads who has opened a copy some time ago.
func (w *world) reads(h held) {
	w.Helper()
	got, err := io.ReadAll(io.NewSectionReader(h.r, 0, 1<<40))
	if want := w.contents[h.version]; string(got) != want && (err == nil || !strings.HasPrefix(want, string(got))) {
		w.Errorf("whoever has version %d open reads %d bytes of something else: %v", h.version, len(got), err)
	} else if err != nil && !w.gaps[fmt.Sprint(h.version)] {
		w.Errorf("whoever has version %d open gets %v", h.version, err)
	}
}

// compares looks at everything. What is there has to be that of one of the models, and what is missing has to be so in one of them or has a reason.
func (w *world) compares(when string, models ...*plain) {
	w.Helper()
	folders, paths := map[string]bool{"": true}, map[string]bool{}
	for _, p := range append(models, w.plain) {
		for path := range p.lists {
			folders[path] = true
		}
		for path := range maps.Keys(p.names) {
			paths[path] = true
		}
		for path := range maps.Keys(p.copies) {
			paths[path] = true
		}
	}
	for path, n := range w.server {
		if paths[path] = true; n == 0 {
			folders[path] = true
		}
	}
	lists := func(what string, l wire.Listing, ok bool, want func(p *plain) *plainList, isKept bool) {
		got := map[string]wire.Entry{}
		for _, e := range l.Entries {
			got[e.Name] = e
		}
		isMissing := false
		for _, p := range models {
			is := want(p)
			if isMissing = isMissing || is == nil; ok && is != nil && len(got) == len(l.Entries) && is.lost == l.Lost && maps.EqualFunc(got, is.entries, isSameEntry) {
				return
			}
		}
		if ok {
			w.Errorf("%s %s has %s, and should have %s", when, what, namesOf(l), shownAs(want(models[0])))
		} else if !isMissing && (isKept || !w.loose) {
			w.Errorf("%s %s is missing", when, what)
		}
	}
	for folder := range folders {
		l, _, ok := w.List(nas(folder), "", w.generation)
		lists(fmt.Sprintf("the list of %q", folder), l, ok, func(p *plain) *plainList { return p.list(folder, w.generation) }, models[0].keeps(folder))
	}
	for path := range paths {
		folder, name := split(path)
		l, _, ok := w.List(nas(folder), name, w.generation)
		lists(fmt.Sprintf("the name %q", path), l, ok, func(p *plain) *plainList { return p.name(path, w.generation) }, models[0].keeps(path))
		w.comparesCopy(when, path, models)
	}
}

func shownAs(l *plainList) string {
	if l == nil {
		return "nothing"
	}
	return fmt.Sprint(slices.Sorted(maps.Keys(l.entries)))
}

// isSameEntry compares what matters. The paths of what was moved below another folder are those of the new one.
func isSameEntry(a, b wire.Entry) bool {
	return a.Name == b.Name && a.Kind == b.Kind && (a.Size == nil) == (b.Size == nil) && (a.Size == nil || *a.Size == *b.Size && a.MTime.Equal(*b.MTime))
}

func (w *world) comparesCopy(when, path string, models []*plain) {
	w.Helper()
	c, ok := w.Find(nas(path), w.generation)
	isMissing, isRight := false, false
	for _, p := range models {
		is := p.copy(path, w.generation)
		if is == nil {
			isMissing = true
			continue
		}
		isMissing = isMissing || w.gaps[fmt.Sprint(is.version)] || w.loose && !p.keeps(path)
		// The firm one can have gone for the next one, which has proven less.
		if !ok || !isSameEntry(c.Listed, is.entry) || c.IsFirm != is.isFirm && (c.IsFirm || !w.loose && !w.gaps[fmt.Sprint(is.version)]) {
			continue
		}
		if got, err := w.text(c.N); err == nil && got == w.contents[is.version] {
			isRight = true
		} else if err != nil && w.gaps[fmt.Sprint(is.version)] {
			isRight = true
		} else {
			w.Errorf("%s the copy of %q has not what version %d has: %v", when, path, is.version, err)
			return
		}
	}
	switch {
	case ok && !isRight:
		w.Errorf("%s the copy of %q is %s of %v, firm %t, and should be %+v", when, path, c.Listed.Name, c.Listed.MTime, c.IsFirm, models[0].copies[path])
	case !ok && !isMissing:
		w.Errorf("%s the copy of %q is missing: %+v", when, path, models[0].copies[path])
	}
}

// dies is the end of the engine in the middle of something, and perhaps of the power.
func (w *world) dies(hasNoPower bool, back moment) {
	w.disk.mu.Lock()
	w.disk.isDead = true
	w.disk.mu.Unlock()
	w.mu.Lock()
	w.isOver = true
	catches := maps.Clone(w.catches)
	w.mu.Unlock()
	for c := range catches {
		c.End()
	}
	w.mu.Lock()
	w.isClosed = true
	w.mu.Unlock()
	w.working.Wait()
	for _, h := range w.readers {
		h.r.Close()
	}
	w.readers = nil
	if err := errors.Join(w.db.close(), w.lock.Unlock()); err != nil {
		w.Fatal(err)
	}
	if hasNoPower {
		if err := errors.Join(back.files.writes(w.database()), w.disk.powerFails()); err != nil {
			w.Fatal(err)
		}
	}
	w.disk.isDead, w.disk.diesAt, w.disk.steps = false, 0, 0
}

// watches lets the database end with the disk.
func (w *world) watches() { w.beforeChanges(func() error { _, err := w.disk.step(); return err }) }

func (w *world) moment() moment {
	w.rested()
	files, err := readDatabase(w.database())
	if err != nil {
		w.Fatal(err)
	}
	return moment{files, w.plain.clone()}
}

// A random model: programs look, read and save, people change things, files are damaged, room is needed, the engine or the power ends. Each answer of the store is
// that of the model, or there is none and a reason for it.
func TestModel(t *testing.T) {
	if isRace {
		*modelCount = min(*modelCount, 12)
	}
	seeds := make([]uint64, *modelCount)
	for i := range seeds {
		seeds[i] = uint64(i) + *modelFirst
	}
	if *modelSeed != 0 {
		seeds = []uint64{*modelSeed}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			w := newWorld(t, seed)
			defer func() {
				if t.Failed() {
					t.Logf("-model.seed=%d:\n%s", seed, strings.Join(w.log[max(0, len(w.log)-40):], "\n"))
				}
			}()
			var moments []moment
			for i := range 80 {
				w.watches()
				moments = append(moments[max(0, len(moments)-4):], w.moment())
				if w.random.IntN(12) == 0 {
					w.disk.diesAt = w.disk.steps + 1 + w.random.IntN(8)
				}
				apply := w.does()
				after := w.plain.clone()
				if apply != nil {
					apply(after)
				}
				if !w.disk.isDead && w.random.IntN(25) != 0 {
					w.plain, w.disk.diesAt = after, 0
					w.shrinks()
					w.compares(fmt.Sprintf("after %d steps", i+1), w.plain)
					for _, h := range w.readers {
						w.reads(h)
					}
					w.wantSum()
				} else {
					hasNoPower := w.random.IntN(2) == 0
					back := moments[w.random.IntN(len(moments))]
					w.says("the engine ends, without power: %t", hasNoPower)
					w.dies(hasNoPower, back)
					w.survives(hasNoPower, back, after)
				}
				if t.Failed() {
					return
				}
			}
			w.closesReaders()
		})
	}
}

// survives starts the next engine after the end of one, and looks at what is there.
func (w *world) survives(hasNoPower bool, back moment, after *plain) {
	w.Helper()
	before := w.plain
	ended, kept := before.ended, after.kept
	if hasNoPower {
		before, after = back.plain.clone(), back.plain.clone()
		// A deletion of the disk is no less there than one in the database.
		for _, c := range before.copies {
			w.gaps[fmt.Sprint(c.version)] = true
		}
	}
	w.pending = nil
	w.cfg.Kept = nil
	for _, path := range kept {
		w.cfg.Kept = append(w.cfg.Kept, nas(path))
	}
	w.when++
	w.opens()
	if err := w.follows(w.written); err != nil {
		w.Errorf("after the end: %v", err)
	}
	for _, p := range []*plain{before, after} {
		p.ended, p.kept = append(slices.Clone(ended), plainCut{"", w.when}), kept
		for _, s := range w.written {
			if s.Generation > p.generation {
				p.applies(s)
			}
		}
	}
	w.compares("after the end", after, before)
	w.wantSum()
	// From now on the store is what it is, and the model goes on with that.
	for _, all := range []func(p *plain) map[string]*plainList{func(p *plain) map[string]*plainList { return p.lists }, func(p *plain) map[string]*plainList { return p.names }} {
		maps.DeleteFunc(all(after), func(string, *plainList) bool { return true })
	}
	clear(after.copies)
	w.plain = after
	w.adopts(before)
	for try := 0; w.rowsOfCopies() != len(w.files()); try++ { // a damaged one goes behind whoever has read it
		if time.Sleep(time.Millisecond); try == 1000 {
			w.Errorf("%d rows, and the files %v", w.rowsOfCopies(), w.files())
			break
		}
	}
}

func (w *world) rowsOfCopies() (n int) {
	err := w.db.look(func(tx *transaction) error { _, err := tx.first("SELECT count(*) FROM copies", nil, &n); return err })
	if err != nil {
		w.Error(err)
	}
	return n
}

// adopts reads all rows into the model. They were compared before, as far as anybody can see them, and the rest is what the next lists show.
func (w *world) adopts(before *plain) {
	err := w.db.look(func(tx *transaction) error {
		w.when++ // the first of these, in the order in which they were asked
		err := tx.each("SELECT folder, name, generation, session, record FROM lists JOIN records USING (n) ORDER BY session, turn", nil, func(scan func(...any) error) error {
			var folder, name string
			var record []byte
			var session int64
			is := &plainList{entries: map[string]wire.Entry{}}
			if err := scan(&folder, &name, &is.generation, &session, &record); err != nil {
				return err
			}
			l, err := unpackListing(folder, name, record)
			if err != nil {
				return err
			}
			if is.lost = l.Lost; session > 0 { // or a step has said it
				w.when++
				is.when = w.when
			}
			for _, e := range l.Entries {
				is.entries[e.Name] = e
			}
			if name == "" {
				w.plain.lists[folder] = is
			} else {
				w.plain.names[join(folder, name)] = is
			}
			return nil
		})
		if err != nil {
			return err
		}
		clear(w.plain.asides)
		return tx.each("SELECT "+ofCopy+", 0, state, doubt FROM copies", nil, func(scan func(...any) error) error {
			var c copyRow
			var state string
			is := &plainCopy{}
			if err := c.reads(scan, &state, &is.doubts); err != nil {
				return err
			}
			is.version, is.entry, is.isFirm, is.generation = versionOfContent(w, c.Copy), c.Listed, c.IsFirm, c.generation
			if state == "aside" {
				w.plain.asides[is.version] = true
				return nil
			}
			w.plain.copies[c.At.Path] = is
			return nil
		})
	})
	if err != nil {
		w.Error(err)
	}
}

// An engine ends before each step of what it does to the disk and to the database, and after the last one, with and without the power.
func TestEndAtEveryPoint(t *testing.T) {
	scripts := uint64(6)
	if isRace {
		scripts = 2
	}
	for script := range scripts {
		hasNoPower := script%2 == 0
		for at := 1; ; at++ {
			w := newWorld(t, script)
			w.random = rand.New(rand.NewPCG(script/2, 7))
			w.watches()
			back := []moment{w.moment()}
			w.disk.steps, w.disk.diesAt = 0, at
			after := w.plain
			for range 40 {
				apply := w.does()
				if after = w.plain.clone(); apply != nil {
					apply(after)
				}
				if w.disk.isDead {
					break
				}
				w.plain = after
				back = append(back, w.moment())
			}
			isOver := !w.disk.isDead
			to := back[w.random.IntN(len(back))]
			w.dies(hasNoPower, to)
			w.survives(hasNoPower, to, after)
			if t.Failed() {
				t.Fatalf("at step %d, without power %t:\n%s", at, hasNoPower, strings.Join(w.log, "\n"))
			}
			w.caught("after", "all")
			w.wantCopy("after all", "after", "all")
			if w.Close(); isOver {
				t.Logf("%d steps", at-1)
				break
			}
		}
	}
}

// A row says whole only when all of its file is on the disk. Otherwise a failure of the power would take half of the copies away.
func TestSyncedBeforeItsRow(t *testing.T) {
	disk := newMortal(1)
	b := newBench(t, func(cfg *Config) { cfg.files = disk.opens })
	synced := 0
	b.beforeChanges(func() error { disk.mu.Lock(); synced = len(disk.synced); disk.mu.Unlock(); return nil })
	f, err := testspool.New().Make(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Append([]byte("sent")); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("sent"))
	for i, comes := range []func(path string) error{
		func(path string) error { b.caught(path, "small"); return nil },
		func(path string) error { b.caught(path, strings.Repeat("large", firstPart)); return nil },
		func(path string) error {
			return b.Take(context.Background(), f, Sent{At: nas(path), Now: file(path, "sent"), Asked: time.Now(), SHA256: hex.EncodeToString(sum[:]), Generation: 1})
		},
	} {
		if err := comes(fmt.Sprint(i)); err != nil || synced != i+1 {
			t.Errorf("when the row of file %d was written, %d files were on the disk: %v", i+1, synced, err)
		}
	}
}
