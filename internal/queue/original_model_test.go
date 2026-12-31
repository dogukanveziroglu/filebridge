package queue

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestOriginalsModel moves things to another connection while everything around that goes on: files are written, changed
// and deleted at every moment, also in the trash, and by a program that has its file still open when the folder around it
// goes; copies disappear, some of them only for a while; servers are away, give no answer, do not show a folder for a
// request or a few, and do a rename only when nobody waits for it any more; the engine crashes; and a user pauses, cancels,
// tries again, puts back and deletes for good. In some runs both connections lead to one place, and in others the source
// has links that nobody can tell from folders.
//
// Three things always have to be true. The last version of each file is at the source, or in the trash there at a place that
// the database names. And when an original counts as gone, or is deleted for good without a word to the user, the target
// had a copy of each file that the server shows in it. The list has the size of such an original. In the end, every transfer
// has ended.
//
// FILEBRIDGE_MODEL_RUNS sets the number of runs, and FILEBRIDGE_MODEL_FIRST the first one.
func TestOriginalsModel(t *testing.T) {
	t.Parallel()
	runOriginalsModel(t, func(t *testing.T) *bench { return newBench(t, here, there, other) })
}

// The same, but each of the two servers has a second connection, and the user takes the one or the other for each request.
func TestOriginalsModelThroughLenses(t *testing.T) {
	t.Parallel()
	runOriginalsModel(t, func(t *testing.T) *bench {
		b, _ := withLenses(t, []string{here, there, other}, "twin alias c_1:", "away alias c_2:")
		return b
	})
}

func runOriginalsModel(t *testing.T, bench func(t *testing.T) *bench) {
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "24"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newOriginalsModel(t, bench(t), seed)
				defer m.pausesAtRandom(uint64(seed))()
				m.run()
			})
		})
	}
}

// These faults are known, and each has a test of its own. As long as one is true, the random test does not report it.
const (
	erasesWrittenFiles = false // see TestWrittenFileInsideOfAnErasedFolder
	losesChangedFiles  = false // see TestChangedFileWhoseRenameComesLate
	erasesUnseen       = false // see TestEraseOfAnOriginalThatIsNotShownOnce
)

type originalsModel struct {
	*bench
	source, target *server // the same one if both connections lead to one place
	random         *rand.Rand
	history        []string
	crashed        chan bool

	// The rest is guarded by files.mu.
	luck     *rand.Rand // for the calls to the servers
	versions int
	trouble  int                  // one of so many calls has some; 0 for none
	erasing  bool                 // nobody writes into the trash then: what comes after the look of an erase goes with it
	last     map[string]bool      // the last versions of the files, which have to be at the source
	copied   map[string]bool      // the versions of which the target had a copy
	lost     map[string]bool      // those of which somebody else has taken away or changed a copy
	free     map[*data]bool       // what the user may delete although nobody has a copy, because he knows that
	behind   map[*data]bool       // what is in a trash inside of an entry, and in the list only with the path through a link
	since    map[string]time.Time // when a version was written, or its copy was taken away
	proven   map[string]bool      // the entries that have counted as gone with a copy
	taken    []string             // the files that somebody has deleted in the trash
	open     map[*data]int        // the files that a program has open, and how often it writes into them yet
	acted    map[string]time.Time // when the user has last stopped a transfer, or deleted an entry
	silence  int                  // one of so many renames is a stray
	strays   []*stray
	restores []string // the transfers that put something back
}

// stray is a rename that the server does when nobody waits for it any more.
type stray struct {
	from, place, id, transfer string
	sent                      time.Time
	// isExcused is true if no list has to have what it moves: before it came, the user has stopped the transfer, tried
	// again, put the thing back, deleted the entry or asked for something else with the thing, and then the server said
	// that the thing was at its old place. See the accepted risks in docs/design/engine.md.
	isExcused bool
	isFile    bool
}

func newOriginalsModel(t *testing.T, b *bench, seed uint64) *originalsModel {
	source, target := b.fillBetween()
	m := &originalsModel{
		bench: b, source: source, target: target, random: rand.New(rand.NewPCG(seed, 5)), luck: rand.New(rand.NewPCG(seed, 6)),
		crashed: make(chan bool, 1), trouble: 15 + int(seed%4)*20,
		last: map[string]bool{}, copied: map[string]bool{}, lost: map[string]bool{}, free: map[*data]bool{}, behind: map[*data]bool{}, since: map[string]time.Time{},
		proven: map[string]bool{}, open: map[*data]int{}, acted: map[string]time.Time{},
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	switch seed % 7 {
	case 3: // both connections lead to one place
		b.files.aliases = map[string]wire.Location{other: at(there, "")}
		m.target = source
		source.put("in/", "")
		if seed%2 == 0 { // and the server never shows the one in which the target can be
			source.put("docs/in/", "")
			source.secret = "docs/in"
		}
	case 5: // nobody can tell a link from the folder it leads to
		source.put("shared/s", "content of shared/s")
		source.put("shared/deep/t", "content of shared/deep/t")
		source.links = map[string]string{"docs/link": "shared"}
	}
	for _, d := range source.files {
		m.last[d.text] = true
	}
	m.target.direct = seed%5 == 1
	m.target.noHas, m.target.vague = seed%5 == 2, seed%5 == 2
	m.target.noMark = seed%5 == 3
	b.files.mayGo = m.mayGo
	b.files.refuse = m.sent
	b.files.hook = m.interfere
	if seed%3 == 0 {
		b.files.late, b.files.stray = m.late, m.stray
		m.silence = []int{4, 2, 1}[seed/3%3]
	}
	return m
}

// note adds to the history. The caller holds the lock of the files.
func (m *originalsModel) note(format string, args ...any) {
	m.history = append(m.history, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(format, args...))
}

// forget is for a file that somebody else deletes or changes: nobody has to have this version any more. The caller holds
// the lock of the files.
func (m *originalsModel) forget(d *data) {
	delete(m.last, d.text)
	m.lost[d.text] = true
}

// next is a new version of a file. No two are the same, and most have another size than the one before. The caller holds
// the lock of the files.
func (m *originalsModel) next() (text string, mtime time.Time) {
	m.versions++
	text = fmt.Sprintf("version %d%s", m.versions, strings.Repeat("!", m.versions%7))
	m.last[text], m.since[text] = true, time.Now()
	return text, time.Unix(int64(100000+10*m.versions), 5)
}

// write puts a new version of a file somewhere. The caller holds the lock of the files.
func (m *originalsModel) write(path string) {
	if old := m.source.files[path]; old != nil {
		m.forget(old)
	}
	m.source.makeAbove(path)
	text, mtime := m.next()
	m.source.files[path] = &data{text: text, mtime: mtime}
	m.note("written: %s, %q", plainPath(path), text)
}

// goOnWriting lets the programs write that have a file open, wherever that is by now. The caller holds the lock of the
// files.
func (m *originalsModel) goOnWriting() {
	for _, path := range slices.Sorted(maps.Keys(m.source.files)) {
		d := m.source.files[path]
		if m.open[d] == 0 || m.erasing && isInTrash(path) || m.luck.IntN(2) == 0 {
			continue
		}
		m.open[d]--
		m.forget(d)
		d.text, d.mtime = m.next()
		d.upload = ""
		m.note("still written: %s, %q", plainPath(path), d.text)
	}
}

// mayGo says why a file must not be deleted for good.
func (m *originalsModel) mayGo(v *server, path string) string {
	d := v.files[path]
	if d.upload == "" {
		defer delete(m.last, d.text)
	}
	switch {
	case v != m.source || m.free[d] || m.behind[d] || m.isSecret(path):
		m.lost[d.text] = true
		return ""
	case !m.copied[d.text]:
		return "the target never had a copy, and nobody has told the user"
	case m.lost[d.text]:
		return ""
	}
	if m.hasCopy(d, "") {
		return ""
	}
	return "nobody else has taken the copy away, and it is not there"
}

// isSecret reports whether the server never shows something. It goes with the folder around it, see the accepted risks in
// docs/design/engine.md.
func (m *originalsModel) isSecret(path string) bool {
	return m.source.secret != "" && within(path, m.source.secret, false)
}

// hasCopy reports whether the target has a copy of a file, but not in a folder that is gone, if there is one. The caller
// holds the lock of the files.
func (m *originalsModel) hasCopy(d *data, gone string) bool {
	for path, copy := range m.target.files {
		if copy != d && (gone == "" || m.target != m.source || !within(path, gone, false)) && copy.upload != "" && copy.text == d.text && !strings.HasSuffix(path, ".partial") {
			return true
		}
	}
	return false
}

// sent looks at a rename that the server gets. If it is the first one for an original, all looks were right before it. So
// what happened more than a second ago must have been seen: each file is what was copied, and its copy is there.
func (m *originalsModel) sent(u Move) error {
	isOriginal := false
	err := m.db.Read(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT moved_to IS NOT NULL FROM trash WHERE id = ? AND place = ?", u.Item, u.To).Scan(&isOriginal)
	})
	if err != nil || !isOriginal || u.Again { // without an answer it was put back, or the engine has just crashed
		return nil
	}
	for path, d := range m.source.files {
		isShown := !m.isMarked(path) && !m.isSecret(path) && !isInTrash(strings.TrimPrefix(path, u.From))
		if within(path, u.From, false) && isShown && time.Since(m.since[d.text]) > time.Second && !m.hasCopy(d, "") {
			m.t.Errorf("%s goes to the trash, and the target does not have %q at %s", plainPath(u.From), d.text, path)
		}
	}
	return nil
}

func (m *originalsModel) late(Move) time.Duration {
	if m.trouble == 0 || m.luck.IntN(6) != 0 {
		return 0
	}
	after := time.Duration(m.luck.IntN(200)) * time.Second
	m.note("the server takes %s for the next rename", after)
	return after
}

func (m *originalsModel) stray(u Move) time.Duration {
	if m.trouble == 0 || m.luck.IntN(m.silence) != 0 {
		return 0
	}
	after := time.Duration(1+m.luck.IntN(300)) * time.Second
	m.note("the server does the next rename by itself after %s: %s to %s", after, plainPath(u.From), plainPath(u.To))
	s := &stray{from: u.From, place: u.To, id: u.Item, sent: time.Now(), isFile: u.Kind == wire.File}
	_ = m.db.Read(context.Background(), func(tx *sql.Tx) error { // without an answer, the engine has just crashed
		return tx.QueryRow("SELECT transfers.id FROM uploads JOIN transfers ON transfers.n = uploads.transfer WHERE uploads.id = ?", u.Item).Scan(&s.transfer)
	})
	m.strays = append(m.strays, s)
	return after
}

// some returns one of the paths, in an order that is the same in every run.
func some(random *rand.Rand, paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	slices.Sort(paths)
	return paths[random.IntN(len(paths))]
}

func (m *originalsModel) interfere(_ context.Context, call string) error {
	m.check(call)
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	for path, d := range m.target.files {
		if d.upload != "" && !strings.HasSuffix(path, ".partial") {
			m.copied[d.text] = true
		}
	}
	if strings.HasPrefix(call, "move") || strings.HasPrefix(call, "after") || strings.HasPrefix(call, "erase") {
		m.note("%s", call)
	}
	if m.erasing && erasesUnseen {
		m.source.unseen, m.source.relative = "", nil
	}
	m.source.unseen, m.target.unseen = m.stillUnseen(m.source.unseen), m.stillUnseen(m.target.unseen)
	if m.trouble == 0 {
		return nil
	}
	m.goOnWriting()
	if m.luck.IntN(m.trouble) != 0 {
		return nil
	}
	var files, folders, copies []string
	for path, d := range m.source.files {
		if !m.isMarked(path) && (d.upload == "" || m.target != m.source) && (!m.erasing || !isInTrash(path)) {
			files = append(files, path)
		}
	}
	for path := range m.source.folders {
		if _, name := split(path); path != "" && !IsTrash(name) && !isOperation(path) && (!m.erasing || !isInTrash(path)) {
			folders = append(folders, path)
		}
	}
	for path, d := range m.target.files {
		if d.upload != "" && !m.isMarked(path) && (m.target != m.source || !isInTrash(path)) {
			copies = append(copies, path)
		}
	}
	switch m.luck.IntN(12) {
	case 0:
		if path := some(m.luck, files); path != "" {
			m.write(path)
		}
	case 1:
		if path := some(m.luck, folders); path != "" {
			m.write(path + fmt.Sprintf("/new%d", m.luck.IntN(3)))
		}
	case 2:
		if path := some(m.luck, files); path != "" {
			m.note("deleted by somebody: %s", plainPath(path))
			m.forget(m.source.files[path])
			if isInTrash(path) {
				m.taken = append(m.taken, path)
			}
			delete(m.source.files, path)
		}
	case 3:
		if path := some(m.luck, copies); path != "" {
			m.note("the copy is gone: %s", path)
			text := m.target.files[path].text
			m.lost[text], m.since[text] = true, time.Now()
			delete(m.target.files, path)
		}
	case 4, 5:
		m.note("no answer to %s", call)
		return errBadLuck
	case 6:
		v, name := m.source, "source"
		if m.luck.IntN(2) == 0 {
			v, name = m.target, "target"
		}
		if v.down == nil {
			after := time.Duration(m.luck.IntN(100)) * time.Second
			if m.luck.IntN(8) == 0 {
				after *= 100
			}
			m.note("the %s goes away at %s for %s", name, call, after)
			v.down = errUnreachable
			go func() {
				time.Sleep(after)
				m.files.set(func() { v.down = nil })
			}()
		}
	case 7:
		if !m.files.dead {
			m.note("crash at %s", call)
			m.files.dead = true
			m.crashed <- true
		}
	case 8:
		if m.luck.IntN(2) == 0 && !(m.erasing && erasesUnseen) { // for some time, the server does not show what is in the trash
			for path := range m.source.folders {
				if folder, _ := split(path); isOperation(folder) {
					m.note("hidden: %s", plainPath(path))
					m.source.relative = map[string]string{path: "nowhere"}
					go func() {
						time.Sleep(time.Millisecond)
						m.files.set(func() { m.source.relative = nil })
					}()
				}
			}
		}
	case 9: // one half of the calls after it do not see the folder, and then one does
		v, all := m.source, slices.Collect(maps.Keys(m.source.folders))
		if m.luck.IntN(3) == 0 {
			v, all = m.target, slices.Collect(maps.Keys(m.target.folders))
		}
		if m.erasing && erasesUnseen {
			return nil
		}
		if v.unseen = some(m.luck, slices.DeleteFunc(all, func(path string) bool { return path == "" })); v.unseen != "" {
			m.note("not shown at %s: %s", call, plainPath(v.unseen))
		}
	case 10: // the target loses a copy, and has it again later
		if path := some(m.luck, copies); path != "" {
			d, after := m.target.files[path], time.Duration(m.luck.IntN(5000))*time.Millisecond
			m.note("the copy is gone for %s: %s", after, path)
			m.lost[d.text], m.since[d.text] = true, time.Now()
			delete(m.target.files, path)
			go func() {
				time.Sleep(after)
				m.files.set(func() {
					if folder, _ := split(path); m.target.folders[folder] && m.target.holder(path) == "" {
						m.note("the copy is there again: %s", path)
						m.target.files[path] = d
					}
				})
			}()
		}
	case 11:
		if path := some(m.luck, files); path != "" {
			m.note("a program has it open: %s", plainPath(path))
			m.open[m.source.files[path]] = 1 + m.luck.IntN(12)
		}
	}
	return nil
}

// stillUnseen returns the folder that the next answer does not show either.
func (m *originalsModel) stillUnseen(path string) string {
	if path == "" || m.luck.IntN(2) == 0 {
		return ""
	}
	return path
}

// isMarked reports whether a path is that of a marker or of a half-written copy.
func (m *originalsModel) isMarked(path string) bool {
	_, name := split(path)
	return strings.HasPrefix(name, "fb-")
}

// check makes sure that the last version of each file is at the source, that the database names the place of everything in
// the trash, and that what counts as gone had a copy.
func (m *originalsModel) check(when string) {
	var paths []string
	var before server // while the database is read, another step can give a link a new place
	m.files.set(func() {
		before = *m.source
		before.files, before.folders, before.others, before.links = maps.Clone(m.source.files), maps.Clone(m.source.folders), maps.Clone(m.source.others), maps.Clone(m.source.links)
		here := map[string]bool{}
		for path, d := range m.source.files {
			here[d.text] = true
			if isInTrash(path) {
				paths = append(paths, path)
			}
		}
		for text := range m.last {
			if !here[text] {
				m.t.Errorf("at %s, %q is gone", when, text)
				delete(m.last, text) // once is enough
			}
		}
	})
	if len(paths) == 0 {
		return
	}
	var places []string
	proven := map[string]trashRow{}
	err := m.db.Read(context.Background(), func(tx *sql.Tx) (err error) {
		rows, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash")
		if err != nil {
			return err
		}
		doubts, err := findDoubts(tx)
		if err != nil {
			return err
		}
		for _, e := range rows {
			places = append(places, possiblePlaces(doubts, e)...)
			isDone, err := has(tx, "SELECT 1 FROM trash JOIN items ON items.n = trash.item AND items.transfer = trash.transfer WHERE trash.n = ? AND items.state = 'done'", e.n)
			if err != nil {
				return err
			}
			if e.movedTo != nil && e.upload == 0 && (isDone || !e.isUnproven()) && e.problem == nil && doubts.about(e) == nil {
				proven[e.id] = e
			}
		}
		moves, err := list(tx, func(row scanner) (move [2]string, err error) { return move, row.Scan(&move[0], &move[1]) },
			"SELECT source_path, target_path FROM uploads WHERE step IN ('trash', 'move')")
		if err != nil {
			return err
		}
		for _, move := range moves { // until its end is known, the thing can be at both places, with everything in it
			for _, place := range places {
				if within(place, move[0], false) {
					places = append(places, rebase(place, move[0], move[1]))
				}
			}
			places = append(places, move[0], move[1])
		}
		return nil
	})
	if err != nil {
		return // the engine has just crashed
	}
	m.files.set(func() {
		for _, path := range paths {
			if m.source.files[path] == nil { // it has come back meanwhile
				continue
			}
			isNamed := slices.ContainsFunc(places, func(place string) bool {
				return within(path, m.source.actual(m.source.follow(place)), false) || within(path, before.actual(before.follow(place)), false)
			})
			if !isNamed && !m.isExcused(path) {
				m.t.Errorf("at %s, nobody knows of %s", when, path)
			}
		}
		for id, e := range proven {
			if m.proven[id] {
				continue
			}
			m.proven[id] = true
			place := e.place
			size, isKnown := int64(0), !e.isUnproven() && m.source.links == nil && !slices.ContainsFunc(m.taken, func(path string) bool { return within(path, place, false) })
			for path, d := range m.source.files {
				isInside := within(path, place, false) && !isInTrash(strings.TrimPrefix(path, place))
				if isInside && !m.isSecret(path) {
					size += int64(len(d.text))
					isKnown = isKnown && d.shownAs == d.text // nobody has written into it since the last look
				}
				if isInside && d.shownAs != "" && d.shownAs != "marker" && !m.copied[d.shownAs] {
					m.t.Errorf("at %s, %s counts as gone, and the target never had %q", when, path, d.shownAs)
				} else if isInside && d.shownAs == d.text && !m.lost[d.text] && !m.isSecret(path) && !m.isMarked(path) && !m.hasCopy(d, place) {
					m.t.Errorf("at %s, %s counts as gone, and its copy has gone with it", when, path)
				}
			}
			if isKnown && (e.size == nil || *e.size != size) {
				m.t.Errorf("at %s, %s has %d bytes, and the list says %v", when, plainPath(place), size, packSize(e.size))
			}
		}
	})
}

// hasLostLink reports whether the link was deleted, or the folder that it leads to is not at its place any more. What went
// to the trash through the link keeps that path in the list, and nobody finds it there. See the known gaps in
// docs/design/engine.md.
func (m *originalsModel) hasLostLink() bool {
	return m.source.links != nil && (len(m.source.links) == 0 || !m.source.folders["shared"])
}

// isExcused reports whether no list has to have something in the trash. The caller holds the lock of the files.
func (m *originalsModel) isExcused(path string) bool {
	if m.hasLostLink() && within(path, "shared", false) {
		return true // it is in the list, at a place to which nothing leads
	}
	for _, s := range m.strays {
		isMoved := within(path, s.place, false) || within(path, m.source.actual(m.source.follow(s.place)), false)
		for link, goal := range m.source.links { // what is in the list with the path through the link is not found there any more
			isMoved = isMoved || within(link, s.place, false) && within(path, goal, false)
		}
		if !isMoved {
			continue
		}
		if !s.isExcused && (losesChangedFiles && s.isFile || m.acted[s.transfer].After(s.sent) || m.acted[s.id].After(s.sent)) {
			s.isExcused = true
			m.note("this is in no list: %s", plainPath(s.place))
		}
		if s.isExcused {
			return true
		}
	}
	return false
}

func (m *originalsModel) run() {
	defer time.Sleep(3 * time.Hour) // the longest time that a server is away or needs for a rename
	var ids []string
	for range 4 + m.random.IntN(8) {
		m.step(&ids)
		for range m.random.IntN(40) {
			m.recover()
			time.Sleep(time.Duration(m.random.IntN(3000)) * time.Millisecond)
		}
	}
	m.files.set(func() { m.trouble = 0; m.source.down, m.target.down = nil, nil; m.note("calm") })
	time.Sleep(2 * time.Minute)
	m.recover()
	for _, id := range append(ids, m.restores...) {
		tr := m.get(id)
		if tr.State == wire.TransferPaused {
			m.Resume(m.t.Context(), id)
		}
		for begin := time.Now(); tr.State != wire.TransferFinished && tr.State != wire.TransferCancelled; tr = m.get(id) {
			if time.Since(begin) > 24*time.Hour {
				m.t.Fatalf("this never ends: %+v, %+v, %+v", tr, tr.Reason, tr.Originals)
			}
			if isWaiting(tr) && time.Since(begin) > time.Hour { // only the user can say that a missing marker is right
				m.Pause(m.t.Context(), id)
				m.Resume(m.t.Context(), id)
			}
			if isWaiting(tr) && time.Since(begin) > 6*time.Hour && m.source == m.target { // its target went away with an original
				m.Cancel(m.t.Context(), id)
			}
			time.Sleep(time.Minute)
		}
	}
	time.Sleep(time.Hour)
	m.recover()
	m.check("the end")
	m.clean(m.t)
	if m.t.Failed() {
		return
	}
	// The user looks at what is left, and deletes it for good.
	for range 4 {
		var all []string
		for _, e := range m.trash("") {
			all = append(all, e.ID)
		}
		if len(all) == 0 {
			break
		}
		m.erase(all)
	}
	// What the user cannot delete, because nothing is at its place, he takes off the list.
	left := m.trash("")
	for _, e := range left {
		isThere := true
		m.files.set(func() { _, isThere = m.source.entry(m.source.actual(m.source.follow(e.Place))) })
		if isThere && m.source.links == nil { // with two ways to one folder, some doubts have no end
			m.t.Errorf("this cannot be deleted: %+v, %+v", e, e.Problem)
		} else if _, err := m.ForgetEntries(m.t.Context(), wire.ForgetTrash{IDs: []string{e.ID}}); err != nil {
			m.t.Errorf("this cannot be taken off the list: %+v, %+v: %v", e, e.Problem, err)
		}
	}
	m.clean(m.t)
}

// recover starts the engine again after a crash.
func (m *originalsModel) recover() {
	select {
	case <-m.crashed:
		m.crash()
	default:
	}
}

// erase deletes entries for good, or everything if there are none. It notes what may go without a copy: what the user has
// deleted himself, and what he chooses although the list has a problem with it, because he has read that.
func (m *originalsModel) erase(ids []string) {
	entries := m.trash("")
	question := wire.EraseTrash{IDs: ids}
	if ids == nil {
		question = m.all(wire.TrashFilter{})
	}
	for _, e := range entries {
		if slices.Contains(ids, e.ID) {
			m.asked(e.Path, e.Place)
		}
	}
	m.files.set(func() {
		m.erasing = true
		clear(m.free)
		clear(m.behind)
		for path, d := range m.source.files {
			isTold, around, own := false, 0, wire.TrashEntry{} // the entry that is the deepest one around it
			isChosen := slices.ContainsFunc(entries, func(e wire.TrashEntry) bool {
				return slices.Contains(ids, e.ID) && within(path, m.source.actual(m.source.follow(e.Place)), false)
			})
			for _, e := range entries {
				if slices.Contains(ids, e.ID) && within(path, e.Path, false) { // nobody knows whether it has gone already
					isTold = isTold || e.MovedTo == nil || e.Problem != nil && e.Problem.Code == wire.CodeChanged
				}
				if !within(path, m.source.actual(m.source.follow(e.Place)), false) {
					continue
				}
				isUnproven := e.Problem != nil && e.Problem.Code == wire.CodeChanged
				isTold = isTold || slices.Contains(ids, e.ID) && isUnproven
				isTold = isTold || isChosen && isUnproven && strings.Contains(e.Problem.Message, "so nothing was deleted") // an erase has said so
				around++
				if len(e.Place) > len(own.Place) {
					own = e
				}
			}
			isDeleted := own.ID != "" && own.MovedTo == nil // by somebody who does not want it any more
			isFileInside := around > 1 && own.Kind != nil && *own.Kind == wire.File
			m.free[d] = isTold || isDeleted || erasesWrittenFiles && isFileInside
			m.behind[d] = own.ID != "" && m.source.links != nil && isInTrash(strings.TrimPrefix(path, own.Place))
			if isInTrash(path) {
				m.note("may go: %v, %s, %q", m.free[d], plainPath(path), d.text)
			}
		}
		for _, id := range ids {
			m.acted[id] = time.Now()
		}
	})
	defer m.files.set(func() { m.erasing = false })
	tr, err := m.EraseTrash(m.t.Context(), question)
	m.files.set(func() { m.note("erase %q: %v", ids, err) })
	if err != nil {
		return
	}
	for tr.State != wire.TransferFinished {
		m.recover()
		time.Sleep(time.Second)
		tr = m.get(tr.ID)
	}
}

// asked notes that the user has asked for something with what is at some paths. If there was an earlier rename of that, the
// looks can end the doubt about it.
func (m *originalsModel) asked(paths ...string) {
	m.files.set(func() {
		for _, s := range m.strays {
			for _, path := range paths {
				if within(s.from, path, false) || within(path, s.from, false) {
					m.acted[s.id] = time.Now()
				}
			}
		}
	})
}

func sourcesOf(tr wire.Transfer) (paths []string) {
	for _, from := range tr.Sources {
		paths = append(paths, from.Path)
	}
	return paths
}

// disguised is a request with other connections to the same servers, if there are any.
func (m *originalsModel) disguised(n wire.NewTransfer) wire.NewTransfer {
	if m.layer == nil {
		return n
	}
	if m.random.IntN(2) == 0 {
		for i := range n.Sources {
			n.Sources[i].Connection = "twin"
		}
	}
	if n.Target != nil && m.random.IntN(2) == 0 {
		n.Target.Connection = "away"
	}
	return n
}

// step is something that the user does.
func (m *originalsModel) step(ids *[]string) {
	note := func(what string, err error) { m.files.set(func() { m.note("%s: %v", what, err) }) }
	id := ""
	if len(*ids) > 0 {
		id = (*ids)[m.random.IntN(len(*ids))]
	}
	kind := m.random.IntN(14)
	switch {
	case kind == 12:
		tr, err := m.Create(m.t.Context(), m.disguised(wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, []string{"docs", "docs/sub", "docs/a"}[m.random.IntN(3)]))}))
		if note("delete", err); err == nil {
			*ids = append(*ids, tr.ID)
			m.asked(sourcesOf(tr)...)
		}
	case id == "" || kind < 3:
		n := newTake([][]string{{"docs", "x"}, {"docs"}, {"docs/sub", "x"}, {"x"}}[m.random.IntN(4)]...)
		if m.source == m.target {
			n.Target = new(at(other, []string{"", "in", "docs", "docs/sub", "docs/in"}[m.random.IntN(5)]))
		} else if m.source.links != nil && m.random.IntN(3) == 0 {
			n = newTake([][]string{{"docs/link"}, {"docs/link/s"}, {"docs/link/deep", "docs/a"}, {"shared", "docs"}}[m.random.IntN(4)]...)
		}
		tr, err := m.Create(m.t.Context(), m.disguised(n))
		if note("move", err); err == nil {
			*ids = append(*ids, tr.ID)
			m.asked(sourcesOf(tr)...)
		}
	case kind < 5:
		m.files.set(func() { m.acted[id] = time.Now() }) // see TestStrayRenameAfterAnotherTry
		tr, err := m.Retry(m.t.Context(), id)
		m.asked(sourcesOf(tr)...)
		note("retry", err)
	case kind == 5:
		m.files.set(func() { m.acted[id] = time.Now() })
		_, err := m.Pause(m.t.Context(), id)
		note("pause", err)
	case kind == 6:
		_, err := m.Resume(m.t.Context(), id)
		note("resume", err)
	case kind == 7:
		m.files.set(func() { m.acted[id] = time.Now() })
		_, err := m.Cancel(m.t.Context(), id)
		note("cancel", err)
	case kind == 8:
		m.files.set(func() { m.acted[id] = time.Now() })
		tr, err := m.Restore(m.t.Context(), id)
		if note("restore", err); err == nil {
			m.restores = append(m.restores, tr.ID)
		}
	case kind == 13:
		err := m.Remove(m.t.Context(), id)
		if note("off the list", err); err == nil {
			*ids = slices.DeleteFunc(*ids, func(other string) bool { return other == id })
		}
	case kind == 9:
		m.erase(nil)
	default:
		var all []string
		for _, e := range m.trash("") {
			all = append(all, e.ID)
		}
		if one := some(m.random, all); one != "" {
			m.erase([]string{one})
		}
	}
}

// The original of a single file is in the trash of a folder that goes to the trash too, and a program goes on writing into
// it. Whoever deletes the folder for good has not seen that, so nothing may go before he was told.
func TestWrittenFileInsideOfAnErasedFolder(t *testing.T) {
	for _, isMoved := range []bool{true, false} {
		for _, isAll := range []bool{true, false} {
			what := fmt.Sprintf("moved %v, everything %v", isMoved, isAll)
			t.Run(what, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b, v, _ := newBetween(t)
					b.finish(b.take("docs/a").ID)
					if isMoved {
						b.finish(b.take("docs").ID)
					} else {
						b.finish(b.remove(at(there, "docs")).ID)
					}
					place := v.atTrash("a")
					b.files.set(func() { v.put(place, "a version that nobody has copied") })
					var tr wire.Transfer
					if isAll {
						tr = b.finish(b.empty().ID)
					} else {
						tr = b.finish(b.erase("docs").ID)
					}
					if got := b.without(there)[plainPath(place)]; got != "a version that nobody has copied" {
						t.Errorf("it was deleted, and nobody was told: %+v", tr.Files)
					}
				})
			})
		}
	}
}

// The rename of a single file has no answer, and somebody writes into the file before the queue asks where it is. The
// server can still do the rename. So the list has to have the file, as it has a folder in the same case, see
// TestChangedWhileTheRenameIsOpen.
func TestChangedFileWhoseRenameComesLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		place := ""
		b.files.refuse = func(m Move) error {
			if m.Ask || m.From != "x" || place != "" {
				return nil
			}
			place = m.To
			v.files["x"] = &data{text: "a version that nobody has copied", mtime: time.Unix(80000, 0)}
			return errBadLuck
		}
		tr := b.finish(b.take("x", "docs").ID) // with something else in it, the new folder in the trash stays
		wantOriginals(t, "x", tr, 2, 1, 1)
		b.files.set(func() {
			if v.files[place] != nil || v.files["x"] == nil {
				t.Errorf("it was renamed all the same: %v", v.everything())
			}
			if _, isPossible := v.check(Move{}, "x", place); !isPossible {
				t.Error("the server cannot do it any more")
			}
			v.rename("x", place)
		})
		if got := b.trash(""); len(got) != 2 {
			t.Errorf("the file is at %s, the list has %+v, and the item says: %s", plainPath(place), got, b.failedOriginal(tr.ID).Error.Message)
		}
	})
}

// Somebody has written into an original in the trash, and right when an erase looks at it, the server does not show it.
// Then nobody has compared anything, so nothing may go.
func TestEraseOfAnOriginalThatIsNotShownOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		place := v.atTrash("docs")
		b.files.set(func() { v.put(place+"/new", "a file that nobody has copied") })
		looks := 0
		b.files.before("", func() error {
			b.files.set(func() {
				if v.unseen = ""; strings.HasPrefix(b.files.calls[len(b.files.calls)-1], "look") && looks == 0 {
					looks++
					v.unseen = place
				}
			})
			return nil
		})
		tr := b.finish(b.erase("docs").ID)
		if b.without(there)[plainPath(place)+"/new"] == "" || looks != 1 {
			t.Errorf("after %d looks it was deleted, and nobody was told: %+v", looks, tr.Files)
		}
	})
}
