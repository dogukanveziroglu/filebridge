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

// onItsWay is a row of the table trash, also one that nobody can see yet.
type onItsWay struct {
	place    string
	upload   int64
	replaced bool
	unclear  bool
}

func (b *bench) trashRows() (all []onItsWay) {
	b.t.Helper()
	err := b.db.Read(b.t.Context(), func(tx *sql.Tx) (err error) {
		all, err = list(tx, func(row scanner) (e onItsWay, err error) {
			return e, row.Scan(&e.place, &e.upload, &e.replaced, &e.unclear)
		}, "SELECT place, upload, replaced, id IN (SELECT id FROM doubts) FROM trash WHERE connection = ? ORDER BY n", there)
		return err
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return all
}

// accounts makes sure that the list of the trash and the server agree: each file in the trash has exactly
// one row, and each row a file, unless it says itself that nobody knows. Nothing is on its way any more,
// and each of these contents is still somewhere.
func (b *bench) accounts(contents ...string) {
	b.t.Helper()
	rows, unclear := map[string]int{}, map[string]bool{}
	for _, e := range b.trashRows() {
		unclear[e.place] = e.unclear
		if rows[e.place]++; rows[e.place] > 1 {
			b.t.Errorf("two rows name %s", plainPath(e.place))
		}
		if e.upload != 0 {
			b.t.Errorf("%s is on its way for ever", plainPath(e.place))
		}
	}
	if n := b.count("SELECT count(*) FROM uploads"); n != 0 {
		b.t.Errorf("%d uploads are left", n)
	}
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	v := b.files.servers[there]
	for place := range rows {
		if v.files[place] == nil && !unclear[place] {
			b.t.Errorf("the list of the trash has %s, which is not there", plainPath(place))
		}
	}
	found := map[string]bool{}
	for path, d := range v.files {
		found[d.text] = true
		if isInTrash(path) && rows[path] == 0 {
			b.t.Errorf("%s (%q) is in the trash, and no list has it", plainPath(path), d.text)
		}
		// The marker of a transfer that was removed stays if its disk was away at the end, see TestModel. So does a
		// copy if perhaps nothing has its name, and then the user has read where it is.
		_, name := split(path)
		isTold := slices.ContainsFunc(b.told, func(text string) bool { return strings.Contains(text, "the new one") && strings.Contains(text, name) })
		if strings.HasSuffix(path, ".partial") && d.text != markerText && !isTold {
			b.t.Errorf("%s is left", plainPath(path))
		}
	}
	for _, text := range contents {
		if !found[text] {
			b.t.Errorf("%q is lost", text)
		}
	}
	if b.files.broken != nil {
		b.t.Errorf("broken promises: %q", b.files.broken)
	}
}

// tidied makes sure that no folder of an operation is left in a trash without a file or a row of the list.
func (b *bench) tidied() {
	b.t.Helper()
	rows := b.trashRows()
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	used := slices.Collect(maps.Keys(b.files.servers[there].files))
	for _, e := range rows {
		used = append(used, e.place)
	}
	for folder := range b.files.servers[there].folders {
		if isOperation(folder) && !slices.ContainsFunc(used, func(path string) bool { return strings.HasPrefix(path, folder+"/") }) {
			b.t.Errorf("the empty folder %s is left", plainPath(folder))
		}
	}
}

// countHidden adds what the list of files does not say. The rows of unchanged files are gone when a
// transfer has ended.
func (b *bench) countHidden(files *wire.FileCounts, tr wire.Transfer) {
	b.t.Helper()
	files.Replaced = int64(b.count("SELECT count(*) FROM items WHERE transfer = (SELECT n FROM transfers WHERE id = ?) AND state = 'done' AND replaced = 1", tr.ID))
	files.Unchanged = tr.Files.Unchanged
}

// damage changes the temporary file of an upload with this content. The caller holds the lock of the files.
func (v *server) damage(content string) {
	for path, d := range v.files {
		if strings.HasSuffix(path, ".partial") && d.text == content {
			d.text = "damaged"
		}
	}
}

// TestReplaceCrashAtEveryPoint lets the engine crash at the first call to a server, then in another run at
// the second one, and so on, while other things go wrong too. In the end, every version is at exactly one
// place that the queue can name, and no name is without a file.
func TestReplaceCrashAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"replace", "update", "appears before the upload", "appears before the rename", "appears in between", "damaged before", "damaged in between", "refused in between",
		"cancelled before", "cancelled in between",
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			points := replaceWithCrash(t, scenario, "")
			if len(points) < 20 {
				t.Errorf("only %d points", len(points))
			}
			for _, point := range points {
				t.Run(point, func(t *testing.T) {
					t.Parallel()
					replaceWithCrash(t, scenario, point)
				})
			}
		})
	}
}

func replaceWithCrash(t *testing.T, scenario, point string) (points []string) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, target := b.files.servers[here], b.files.servers[there]
		target.timeStep = time.Second
		source.put("d/a", "new a")
		source.put("d/n", "new n")
		target.put("d/a", "old a")
		target.put("d/b", "other")
		target.files["d/a"].mtime = time.Unix(500, 0)
		crashed := make(chan bool, 1)
		act := make(chan bool, 1)
		passed := map[string]int{}
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			passed[call]++
			first := passed[call] == 1
			now := fmt.Sprint(call, " #", passed[call])
			points = append(points, now)
			if now == point {
				b.files.dead = true
				crashed <- true
				return nil
			}
			switch {
			case !first:
			case scenario == "appears before the upload" && call == "upload c_1:d/n",
				scenario == "appears before the rename" && call == "commit c_1:d/n" && target.files["d/n"] == nil,
				scenario == "appears in between" && call == "second c_1:d/a" && target.files["d/a"] == nil:
				_, path, _ := strings.Cut(call, ":")
				target.put(path, "of somebody else")
				target.files[path].mtime = time.Unix(400, 0)
			case scenario == "damaged before" && call == "replace c_1:d/a", scenario == "damaged in between" && call == "after first c_1:d/a":
				target.damage("new a")
			case scenario == "refused in between" && call == "second c_1:d/a":
				return &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")}
			case scenario == "cancelled before" && call == "first c_1:d/a", scenario == "cancelled in between" && call == "second c_1:d/a":
				act <- true
				return errBadLuck
			}
			return nil
		}
		rule := wire.Replace
		if scenario == "update" {
			rule = wire.Update
		}
		tr := b.create(rule, at(there, ""), at(here, "d"))
		isCancelled := strings.HasPrefix(scenario, "cancelled")
		for begin := time.Now(); time.Since(begin) < time.Hour; time.Sleep(time.Second) {
			select {
			case <-crashed:
				b.crash()
			case <-act:
				// The engine can be dead by now, and then the user tries again.
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					act <- true
				}
			default:
			}
		}
		tr = b.get(tr.ID)
		if !isCancelled && (tr.State != wire.TransferFinished || tr.Files.Total != 2 || tr.Files.Done != 2) {
			t.Errorf("%s, %+v, %+v", tr.State, tr.Files, tr.Reason)
			for _, it := range b.items(tr.ID, wire.ItemFailed) {
				t.Errorf("%s: %+v", it.Source.Path, it.Error)
			}
		}
		if isCancelled && tr.State != wire.TransferCancelled && point == "" {
			t.Errorf("it is %s", tr.State)
		}
		kept := []string{"old a", "other"}
		if strings.HasPrefix(scenario, "appears") && point == "" {
			kept = append(kept, "of somebody else")
		}
		b.accounts(kept...)
		b.tidied()
		if marker := target.marker(); marker != "" {
			t.Errorf("%s is left", marker)
		}
		a, n := target.files["d/a"], target.files["d/n"]
		switch {
		case a == nil:
			t.Error("nothing has the name")
		case scenario == "cancelled before" && point == "":
			if a.text != "old a" || len(b.trashRows()) != 0 || tr.Files.Replaced != 0 {
				t.Errorf("it was cancelled before anything had happened, but d/a is %q, and %+v", a.text, tr.Files)
			}
		case isCancelled && a.text == "old a": // the crash was before the cancellation
		case a.text != "new a":
			t.Errorf("d/a is %q", a.text)
		}
		if !isCancelled && n.text != "new n" {
			t.Errorf("d/n is %q", n.text)
		}
		if t.Failed() {
			t.Logf("after a crash at %s: %v\nall calls: %s", point, target.everything(), strings.Join(b.files.calls, ", "))
		}
	})
	return points
}

// TestReplaceModel copies again and again over the same files, with answers that are lost, renames that
// come too late, a disk that comes and goes, programs that save a file in the middle, an engine that
// crashes, and a user who cancels, edits, deletes, puts back, and empties the trash. In the end, every version
// of a file that has ever been at the target is still there, under its name or at one place in the trash that
// the list names, unless the user has chosen to delete it for good. FILEBRIDGE_MODEL_RUNS sets the number of
// runs.
func TestReplaceModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "16"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newReplaceModel(t, seed)
				defer m.pausesAtRandom(uint64(seed))()
				m.run()
			})
		})
	}
}

type replaceModel struct {
	*bench
	random *rand.Rand
	luck   *rand.Rand // for the calls to the servers; guarded by files.mu
	names  []string
	clock  time.Time
	made   int
	// wanted are the contents that must not get lost at the target, and versions those of the source.
	wanted, versions map[string]bool
	below            map[string]string // what an earlier copy has left below the disk
	ids              []string
	history          []string // what has happened; guarded by files.mu
	crashAt          int      // calls until the next crash
	crashed          chan bool
	trouble          bool // whether calls may fail
	asked            bool // whether a question about the disk has failed
	away             bool // whether the disk is
}

func newReplaceModel(t *testing.T, seed uint64) *replaceModel {
	m := &replaceModel{
		bench: newBench(t), random: rand.New(rand.NewPCG(seed, 4)), luck: rand.New(rand.NewPCG(seed, 5)),
		names: []string{"a", "d/a", "d/b.txt", "d/e/f", "g"}, clock: time.Unix(100000, 0),
		wanted: map[string]bool{}, versions: map[string]bool{}, below: map[string]string{},
		crashed: make(chan bool, 1), trouble: true, crashAt: -1,
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what has happened:\n%s", strings.Join(m.history, "\n"))
		}
	})
	source, target := m.files.servers[here], m.files.servers[there]
	target.names.IgnoreCase = m.random.IntN(2) == 0
	target.names.CaseUnknown = target.names.IgnoreCase && m.random.IntN(3) == 0
	target.timeStep = []time.Duration{time.Second, 2 * time.Second, 1, 0}[m.random.IntN(4)]
	source.exact = true
	for _, name := range m.names {
		m.write(source, name)
		if m.random.IntN(3) > 0 {
			m.write(target, name)
		}
	}
	m.write(source, "D/A")
	target.below = newFake(there).servers[there]
	target.below.folders["d"] = true
	target.below.timeStep = target.timeStep
	for _, name := range m.names { // the same content as the source has now
		target.below.put(name, source.files[name].text)
		m.below[name] = source.files[name].text
	}
	if m.random.IntN(2) == 0 {
		target.mount, target.below.mount = "/usb", "/"
	}
	target.lateStep = func(string) time.Duration {
		if !m.trouble || m.luck.IntN(15) > 0 {
			return 0
		}
		return time.Duration(m.luck.IntN(60)) * time.Second
	}
	m.files.set(func() { m.files.hook, m.files.wished = m.interfere, map[*data]bool{} })
	return m
}

// write makes a new version of a file with a content that nothing else has. The caller holds the lock of the
// files, or nobody else is there yet.
func (m *replaceModel) write(v *server, path string) {
	m.made++
	m.clock = m.clock.Add(time.Duration(m.made%3) * time.Minute)
	path = v.actual(path)
	text := fmt.Sprintf("%s %d", path, m.made)
	v.makeAbove(path)
	v.files[path] = &data{text: text, mtime: m.clock}
	if v == m.files.servers[here] {
		m.versions[text] = true
	} else {
		m.wanted[text] = true
	}
}

func (m *replaceModel) note(format string, args ...any) {
	m.history = append(m.history, time.Now().Format("04:05.000 ")+fmt.Sprintf(format, args...))
}

// interfere is called with every call to a server.
func (m *replaceModel) interfere(ctx context.Context, call string) error {
	select {
	case <-time.After(time.Duration(len(call)) * 5 * time.Millisecond):
	case <-ctx.Done():
	}
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	err := m.trouble1(call)
	m.note("%s: %v", call, err)
	return err
}

func (m *replaceModel) trouble1(call string) error {
	if m.crashAt >= 0 {
		if m.crashAt--; m.crashAt < 0 {
			m.note("CRASH")
			m.files.dead = true
			m.crashed <- true
			return nil
		}
	}
	if !m.trouble || strings.Contains(call, "discard") {
		return nil // after three errors the rest of an upload stays, with a warning; see TestModel
	}
	target := m.files.servers[there]
	kind, path, _ := strings.Cut(call, " "+there+":")
	switch {
	case kind == "second" && !m.away && target.holder(path) == "" && m.luck.IntN(6) == 0:
		m.write(target, path)
		m.note("somebody makes %s again", path)
	case kind == "replace" && m.luck.IntN(12) == 0:
		for text := range m.versions { // a server that has restarted
			target.damage(text)
		}
	}
	often := 30
	if slices.Contains([]string{"first", "second", "back", "after first", "after second", "after back"}, kind) {
		often = 10
	}
	luck := m.luck.IntN(often)
	if luck < 3 && kind == "has" {
		// If nobody can say three times whether this is the right disk, a copy takes what the server says. So
		// that question fails once, as in TestModel.
		if m.asked {
			return nil
		}
		m.asked = true
	}
	switch luck {
	case 0:
		return errBadLuck
	case 1:
		return errUnreachable
	case 2:
		return errTimeout
	case 3:
		if kind == "first" || kind == "second" {
			return &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open"), Lasting: m.luck.IntN(4) == 0}
		}
	}
	return nil
}

func (m *replaceModel) run() {
	for range 60 {
		m.step()
		time.Sleep(time.Duration(m.random.IntN(4000)) * time.Millisecond)
		m.recover()
	}
	// From now on everything works, and nobody intervenes.
	m.files.set(func() { m.trouble, m.crashAt = false, -1 })
	m.recover()
	m.files.set(func() { m.swap(false) })
	for _, id := range m.ids {
		for tries := 0; ; tries++ {
			tr := m.get(id)
			if tr.State == wire.TransferCancelled || tr.State == wire.TransferFinished {
				break
			}
			if tries == 60 {
				m.t.Errorf("%s never ends: %s, %+v, %+v", id, tr.State, tr.Reason, tr.Files)
				break
			}
			if tries > 30 {
				// Without a marker, a transfer knows its target by its files, and the user has deleted
				// them here.
				if _, err := m.Pause(m.t.Context(), id); err != nil {
					m.t.Error(err)
				}
			}
			if _, err := m.Resume(m.t.Context(), id); err != nil {
				m.t.Error(err)
			}
			time.Sleep(3 * time.Minute)
		}
	}
	time.Sleep(3 * longestPause) // the rests of cancelled transfers
	m.check()
}

func (m *replaceModel) recover() {
	select {
	case <-m.crashed:
		m.crash()
	default:
	}
}

// swap takes the disk away, or brings it back. The caller holds the lock of the files.
func (m *replaceModel) swap(away bool) {
	if away != m.away {
		m.files.servers[there].swapDisk()
		m.away = away
		m.note("the disk is away: %v", away)
	}
}

// quietly makes a delete, a restore or an erase, and nothing goes wrong until that has ended: TestMoveModel is
// about these.
func (m *replaceModel) quietly(create func() (wire.Transfer, error)) (wire.Transfer, error) {
	crashAt := 0
	m.files.set(func() { m.trouble, m.crashAt, crashAt = false, -1, m.crashAt })
	m.recover()
	tr, err := create()
	if err == nil {
		m.finish(tr.ID)
	}
	m.files.set(func() { m.trouble, m.crashAt = true, crashAt })
	return tr, err
}

// eraseSome deletes for good what is in one of the lists of the trash, or one thing in it. Meanwhile, copies go
// on and put more there.
func (m *replaceModel) eraseSome() (wire.Transfer, error) {
	which := []wire.TrashFilter{{}, {Replaced: new(true)}, {Replaced: new(false)}}[m.random.IntN(3)]
	page, err := m.Trash(m.t.Context(), which, "")
	if err != nil {
		m.t.Fatal(err)
	}
	chosen, all := page.Entries, wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: page.Totals.Seen}}
	isAll := page.Totals.Things > 0 && m.random.IntN(2) == 0
	if !isAll {
		if len(chosen) == 0 {
			return wire.Transfer{}, wire.Errorf(wire.CodeNotFound, "nothing is there")
		}
		i := m.random.IntN(len(chosen))
		chosen, all = chosen[i:i+1], wire.EraseTrash{IDs: []string{chosen[i].ID}}
	}
	m.files.set(func() {
		target := m.files.servers[there]
		for _, e := range chosen {
			if isAll && e.Unclear {
				continue // this has to stay
			}
			for _, path := range target.inside(target.actual(e.Place)) {
				if d := target.files[path]; d != nil {
					m.files.wished[d] = true
				}
			}
			m.note("the user wants %s to go, replaced: %t, unclear: %t", plainPath(e.Place), e.Replaced, e.Unclear)
		}
	})
	return m.EraseTrash(m.t.Context(), all)
}

func (m *replaceModel) step() {
	ctx, id := m.t.Context(), ""
	if len(m.ids) > 0 {
		id = m.ids[m.random.IntN(len(m.ids))]
	}
	source, target := m.files.servers[here], m.files.servers[there]
	var tr wire.Transfer
	var err error
	n := m.random.IntN(30)
	switch {
	case n < 6 || id == "":
		if len(m.ids) >= 8 || m.away {
			return
		}
		choice := [][]string{{"d"}, {"a", "g"}, {"D", "d"}, {"d/a", "d/b.txt"}, {"d/e", "a"}}[m.random.IntN(5)]
		var sources []wire.Location
		for _, path := range choice {
			sources = append(sources, at(here, path))
		}
		rule := []string{wire.Replace, wire.Replace, wire.Update}[m.random.IntN(3)]
		tr, err = m.Create(ctx, wire.NewTransfer{Sources: wire.Sources(sources...), Target: new(at(there, "")), OnConflict: rule})
		if err == nil {
			m.ids = append(m.ids, tr.ID)
		}
	case n < 8:
		if m.away && target.mount == "" {
			return // it can mean that the user has taken the files away
		}
		_, err = m.Pause(ctx, id)
	case n < 11:
		if m.away && target.mount == "" && m.get(id).State == wire.TransferPaused {
			return // the same
		}
		_, err = m.Resume(ctx, id)
	case n < 13:
		_, err = m.Cancel(ctx, id)
	case n < 14:
		if m.away {
			return // like a new transfer, it could not know that the disk is missing
		}
		_, err = m.Retry(ctx, id)
	case n < 15:
		if m.away {
			return // nobody would know any more where its rest is
		}
		before := m.get(id).Warnings
		if err = m.Remove(ctx, id); err == nil {
			m.told = append(m.told, before...)
			m.ids = slices.DeleteFunc(m.ids, func(other string) bool { return other == id })
		}
	case n < 18:
		calls := m.random.IntN(25)
		m.files.set(func() { m.crashAt = calls })
	case n < 20:
		// Every transfer that goes there has to have its marker, or nothing more to do.
		if m.count(`SELECT count(*) FROM transfers WHERE state <> 'finished' AND NOT EXISTS (SELECT 1 FROM uploads WHERE transfer = transfers.n AND item = 0 AND receipt IS NOT NULL)
			AND NOT (state = 'cancelled' AND NOT EXISTS (SELECT 1 FROM uploads WHERE transfer = transfers.n))`) == 0 &&
			m.count("SELECT count(*) FROM uploads WHERE transfer NOT IN (SELECT n FROM transfers)") == 0 {
			m.files.set(func() { m.swap(true) })
		}
	case n < 23:
		m.files.set(func() { m.swap(false) })
	case n < 24:
		m.files.set(func() { m.write(source, m.names[m.random.IntN(len(m.names))]) })
	case n < 25: // the user edits a file at the target
		m.files.set(func() {
			path := m.names[m.random.IntN(len(m.names))]
			if d := target.files[path]; d != nil && !m.away {
				if m.wanted[d.text] {
					delete(m.wanted, d.text) // that version is gone, and the user has wanted it so
				}
				m.write(target, path)
				m.note("somebody edits %s", path)
			}
		})
	case m.away:
	case n < 26:
		tr, err = m.quietly(func() (wire.Transfer, error) {
			return m.Create(ctx, wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, m.names[m.random.IntN(len(m.names))]))})
		})
	case n < 28:
		tr, err = m.quietly(m.eraseSome)
		if wire.CodeOf(err) == wire.CodeChanged { // a copy has put more there since
			err = nil
		}
	default:
		if all := m.trash(there); len(all) > 0 {
			tr, err = m.quietly(func() (wire.Transfer, error) { return m.RestoreTrash(ctx, []string{all[m.random.IntN(len(all))].ID}) })
		}
	}
	m.files.set(func() { m.note("STEP %d: %s %s %+v %s, %v", n, id, tr.OnConflict, tr.Sources, tr.ID, err) })
	switch wire.CodeOf(err) {
	case wire.CodeInUse, wire.CodeNotFound:
	default:
		if err != nil {
			m.t.Error(err)
		}
	}
}

func (m *replaceModel) check() {
	m.files.set(func() {
		for d := range m.files.erased { // only what the user has chosen, see unlink
			delete(m.wanted, d.text)
		}
	})
	for _, id := range m.ids {
		m.told = append(m.told, m.get(id).Warnings...)
	}
	m.accounts(slices.Collect(maps.Keys(m.wanted))...)
	m.files.set(func() {
		target := m.files.servers[there]
		for path, d := range target.files {
			// If a file is damaged right before it gets its name, only the next look can see it.
			if !m.versions[d.text] && !m.wanted[d.text] && d.text != "damaged" && d.text != markerText {
				m.t.Errorf("%s has %q, which nobody has written", plainPath(path), d.text)
			}
		}
		for path, d := range target.below.files {
			if m.below[path] != d.text && !strings.HasSuffix(path, ".partial") {
				m.t.Errorf("%s has got %q below the disk", plainPath(path), d.text)
			}
		}
	})
	for _, id := range m.ids {
		tr := m.get(id)
		var files wire.FileCounts
		for _, it := range m.items(id, "") {
			files.Total++
			switch it.State {
			case wire.ItemDone:
				files.Done++
			case wire.ItemSkipped:
				files.Skipped++
			case wire.ItemFailed:
				files.Failed++
			case wire.ItemCancelled:
				if tr.State != wire.TransferCancelled {
					m.t.Errorf("%+v is cancelled in a transfer that is %s", it, tr.State)
				}
			default:
				m.t.Errorf("%+v is still to do", it)
			}
		}
		m.countHidden(&files, tr)
		if files != tr.Files {
			m.t.Errorf("%s counts %+v, but its items are %+v", id, tr.Files, files)
		}
	}
}
