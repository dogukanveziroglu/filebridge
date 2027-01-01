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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestCrashAtEveryPoint lets the engine crash at the first call to a server, then in another
// run at the second one, and so on. The result is always the same.
func TestCrashAtEveryPoint(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		direct bool
		late   string // the call before which somebody else takes the name of d/a
	}{
		{"temporary names", false, ""},
		{"direct", true, ""},
		{"name taken before the upload", false, "upload c_1:d/a"},
		{"name taken before the commit", false, "commit c_1:d/a"},
		{"direct, name taken", true, "upload c_1:d/a"},
		{"halves", false, ""}, // see half.go
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			// The order of the calls changes from run to run, because files are copied side by
			// side. So a point is a call and how often it was made before.
			points := copyWithCrash(t, test.direct, test.name == "halves", test.late, "")
			if len(points) < 20 {
				t.Errorf("only %d points", len(points))
			}
			for _, point := range points {
				t.Run(point, func(t *testing.T) {
					t.Parallel()
					copyWithCrash(t, test.direct, test.name == "halves", test.late, point)
				})
			}
		})
	}
}

// copyWithCrash copies a small folder, with a crash if point is not empty, and returns the
// points that it has passed.
func copyWithCrash(t *testing.T, direct, goesOn bool, late, point string) (points []string) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source, target := b.files.servers[here], b.files.servers[there]
		target.direct, target.goesOn = direct, goesOn
		source.put("d/a", "content of a")
		source.put("d/e/b", "b")
		source.put("d/empty/", "")
		source.put("x", "ours")
		target.put("x", "theirs")

		crashed := make(chan bool, 1)
		passed := map[string]int{}
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if call == late && target.files["d/a"] == nil {
				target.put("d/a", "taken")
			}
			passed[call]++
			here := fmt.Sprint(call, " #", passed[call])
			points = append(points, here)
			if here == point {
				b.files.dead = true
				crashed <- true
			}
			return nil
		}
		tr := b.create("", at(there, ""), at(here, "d"), at(here, "x"))
		if point != "" {
			select {
			case <-crashed:
				b.crash()
			case <-time.After(time.Minute):
				// Which file is asked for depends on which one was done last.
				if !strings.HasPrefix(point, "has ") {
					t.Fatalf("the point %s was not reached", point)
				}
			}
		}
		if tr = b.finish(tr.ID); tr.Files != (wire.FileCounts{Total: 3, Done: 3}) {
			t.Errorf("after a crash at %s: %+v", point, tr.Files)
		}
		want := map[string]string{
			"x": "theirs", "x (2)": "ours", "d/": "", "d/a": "content of a", "d/e/": "", "d/e/b": "b", "d/empty/": "",
		}
		if late != "" {
			want["d/a"], want["d/a (2)"] = "taken", "content of a"
		}
		b.wantTree(there, want)
		if t.Failed() {
			t.Logf("after a crash at %s; all calls: %s", point, strings.Join(b.files.calls, ", "))
		}
	})
	return points
}

// TestModel does random things to random transfers, with servers that fail, a disk that comes
// and goes and an engine that crashes. Afterwards every file that is reported as done is at the target exactly
// once, with the right content, and nothing else has changed.
//
// The race detector makes it slow, so there are few runs by default. After a change to the
// queue, thousands of them take a minute without it: FILEBRIDGE_MODEL_RUNS=3000.
func TestModel(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "16"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { newModel(t, seed).run() })
		})
	}
}

// TestModelWithHalves is TestModel with targets at which a copy that was broken off goes on. And they forget and damage what is not whole.
func TestModelWithHalves(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "16"))
	if err != nil {
		t.Fatal(err)
	}
	var resumed atomic.Int64
	t.Run("seeds", func(t *testing.T) {
		for seed := range uint64(runs) {
			t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					m := newModel(t, seed)
					m.halves = true
					m.run()
					m.files.set(func() { resumed.Add(int64(m.files.resumed)) })
				})
			})
		}
	})
	if resumed.Load() < int64(runs)/4 {
		t.Errorf("only %d copies went on in %d runs", resumed.Load(), runs)
	}
}

// TestModelWithPauses is TestModel with pauses for everything at any moment, some of which end by themselves, and some in the next engine. While one
// lasts, nothing is sent and no content is read.
func TestModelWithPauses(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "16"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newModel(t, seed)
				m.halves, m.pauses = seed%2 == 0, newPauser(m.bench, seed)
				m.pauses.restart = func() { m.close(); m.open() }
				m.run()
			})
		})
	}
}

type model struct {
	*bench
	random    *rand.Rand
	luck      *rand.Rand // for the calls to the servers; guarded by files.mu
	unlucky   map[string]bool
	ids       []string
	foreign   map[string]string // files of somebody else at the target, by path
	versions  map[string]string // all contents that a source file had
	cancelled map[string]bool
	crashAt   int // calls until the next crash
	crashed   chan bool
	trouble   bool // whether calls may fail
	full      bool // whether most changes of the database fail
	unmounted bool // whether the disk of c_1 is away
	silent    bool // whether nobody can tell where the disk of c_1 is mounted, or another one takes its place
	locked    bool // whether the store of the connections is
	halves    bool // whether a copy that was broken off goes on, see half.go
	pauses    *pauser
}

func newModel(t *testing.T, seed uint64) *model {
	m := &model{
		bench: newBench(t, here, "c_1", there+"0"), random: rand.New(rand.NewPCG(seed, 0)), luck: rand.New(rand.NewPCG(seed, 1)),
		foreign: map[string]string{}, versions: map[string]string{}, cancelled: map[string]bool{}, unlucky: map[string]bool{},
		crashed: make(chan bool, 1), trouble: true, crashAt: -1,
	}
	return m
}

// The two sources have the same names, and one target is an object store.
func (m *model) run() {
	names := []string{"a", "A", "b.txt", "d/a", "d/A", "d/e/f", "d/e/g.txt", "d/h", "D/a", "D/z", "k/l/m/n", "k/o"}
	m.files.servers["c_1"].names.IgnoreCase = m.random.IntN(2) == 0
	if m.random.IntN(2) == 0 {
		m.files.servers["c_10"].names.VirtualFolders = true
		m.files.servers["c_10"].direct = true
		m.files.servers["c_10"].marks = m.random.IntN(2) == 0
	}
	m.files.servers["c_1"].goesOn, m.files.servers["c_10"].goesOn = m.halves, m.halves
	for _, name := range names {
		m.write(here, name)
	}
	m.files.servers[here].put("d/empty/", "")
	for _, target := range m.targets() {
		m.addForeign(target)
	}
	// It has the name of a folder of the source.
	m.files.servers["c_1"].put("k", "foreign")
	m.foreign["c_1:k"] = "foreign"
	disk := m.files.servers["c_1"]
	disk.mount = "/usb"
	disk.below = newFake("c_1").servers["c_1"]
	disk.below.mount = "/"
	for _, name := range names { // from an earlier copy
		disk.below.put(name, "below "+name)
	}
	switch m.random.IntN(6) {
	case 0, 1:
		m.silent = true
		disk.sayNothing()
		disk.noHas = m.random.IntN(3) == 0
	case 2:
		m.silent = true
		disk.below.mount = disk.mount
	}
	m.files.set(func() { m.files.hook = m.interfere })
	m.prepare = func() { m.fill(false) }

	for range 40 {
		m.step()
		m.pauses.step(m.bench)
		time.Sleep(time.Duration(m.random.IntN(4000)) * time.Millisecond)
		select {
		case <-m.crashed:
			m.crash()
		default:
		}
	}

	// From now on everything works, and nobody intervenes.
	m.files.set(func() {
		m.trouble, m.crashAt = false, -1
		for _, v := range m.files.servers {
			v.down = nil
		}
		m.mount()
	})
	select {
	case <-m.crashed:
		m.crash()
	default:
	}
	m.fill(false)
	m.pauses.end(m.bench)
	m.reopen()
	for _, id := range m.ids {
		for tries := 0; m.get(id).State != wire.TransferCancelled; tries++ {
			if tries == 5 {
				m.t.Errorf("%s never succeeds", id)
				break
			}
			m.Resume(m.t.Context(), id)
			tr := m.until(id, "at an end", func(t wire.Transfer) bool { return t.State == wire.TransferFinished })
			if tr.Files.Failed == 0 {
				break
			}
			m.Retry(m.t.Context(), id)
		}
	}
	time.Sleep(2 * longestPause) // the rests of cancelled transfers
	m.check()
}

// reopen tries all connections again, as if the user had resumed a transfer at each of them.
func (m *model) reopen() {
	m.Service.mu.Lock()
	defer m.Service.mu.Unlock()
	m.recheck(slices.Collect(maps.Keys(m.gates))...)
}

func (m *model) targets() []string { return []string{"c_1", "c_10"} }

// mount brings the disk back. The caller holds the lock of the files.
func (m *model) mount() {
	if m.unmounted {
		m.files.servers["c_1"].swapDisk()
	}
	m.unmounted = false
}

// unmount takes the disk away, if every transfer that goes there has seen it. If the disk says
// nothing, it has to have a marker there too, or nothing more to do.
func (m *model) unmount() {
	new, known := false, "target_mount IS NOT NULL"
	if m.silent {
		known = `state = 'finished' OR state = 'cancelled' AND NOT EXISTS (SELECT 1 FROM uploads WHERE transfer = transfers.n)
			OR EXISTS (SELECT 1 FROM uploads WHERE transfer = transfers.n AND item = 0 AND receipt IS NOT NULL)`
	}
	if err := m.db.Read(m.t.Context(), func(tx *sql.Tx) (err error) {
		new, err = has(tx, "SELECT 1 FROM transfers WHERE target_connection = 'c_1' AND NOT ("+known+")")
		return err
	}); err != nil {
		m.t.Fatal(err)
	}
	m.files.set(func() {
		if !new && !m.unmounted {
			m.files.servers["c_1"].swapDisk()
			m.unmounted = true
		}
	})
}

// write makes a new version of a source file.
func (m *model) write(connection, path string) {
	text := fmt.Sprintf("%s version %d %s", path, m.random.IntN(1000), strings.Repeat("x", m.random.IntN(20)))
	m.files.set(func() { // also for versions, which damage looks at
		m.files.servers[connection].put(path, text)
		m.versions[text] = path
	})
}

// addForeign makes somebody else write a file at the target.
func (m *model) addForeign(target string) {
	if m.unmounted && target == "c_1" {
		return
	}
	names := []string{"a", "a (2)", "d/a", "d/e/f", "b.txt", "z", "D/z", "d (2)/a"}
	path := names[m.random.IntN(len(names))]
	m.files.set(func() {
		v := m.files.servers[target]
		// Somebody else does not replace anything either.
		dir, _ := split(path)
		if v.holder(path) != "" || !v.folders[dir] && dir != "" {
			return
		}
		v.put(path, "foreign "+path)
		m.foreign[target+":"+path] = "foreign " + path
	})
}

// interfere is called with every call to a server.
func (m *model) interfere(ctx context.Context, call string) error {
	time.Sleep(time.Duration(len(call)) * 7 * time.Millisecond)
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	if m.crashAt >= 0 {
		if m.crashAt--; m.crashAt < 0 {
			m.files.dead = true
			m.crashed <- true
			return nil
		}
	}
	if !m.trouble {
		return nil
	}
	if m.halves && m.luck.IntN(60) == 0 {
		m.damage()
	}
	for name, v := range m.files.servers {
		if v.down != nil && strings.Contains(call, " "+name+":") {
			return nil // it gives no other answer
		}
	}
	luck := m.luck.IntN(40)
	if luck < 3 {
		// The queue gives up a rename or a deletion after three errors, and says so. Then
		// something can stay at the target, which check could not tell from a mistake. So each of
		// them fails once, and once the questions that come before.
		call := strings.TrimPrefix(call, "after ")
		kinds := []string{"commit", "rename", "discard", "has", "stat c_", "names"}
		if m.files.servers["c_1"].noHas {
			kinds = append(kinds, "list c_1:") // which comes instead
		}
		for _, kind := range kinds {
			if !strings.HasPrefix(call, kind) {
				continue
			}
			switch kind {
			case "rename":
				call = "commit" + strings.TrimPrefix(call, kind)
			case "has", "stat c_", "names", "list c_1:":
				call = "question"
			}
			if m.unlucky[call] {
				return nil
			}
			m.unlucky[call] = true
		}
	}
	switch luck {
	case 0:
		return wire.Errorf(wire.CodeRemoteError, "bad luck")
	case 1:
		return wire.Errorf(wire.CodeRemoteUnreachable, "connection lost")
	case 2:
		return wire.Errorf(wire.CodeRemoteTimeout, "no answer")
	}
	return nil
}

// damage does something to a half: a server that starts again can lose its end, or keep zeros in the place of what it had not written yet, and somebody
// can delete it.
func (m *model) damage() {
	for _, target := range m.targets() {
		for _, path := range slices.Sorted(maps.Keys(m.files.servers[target].files)) {
			d := m.files.servers[target].files[path]
			if _, name := split(path); !strings.HasPrefix(name, "fb-") || len(d.text) < 2 || d.text == markerText || m.versions[d.text] != "" {
				continue // or it is whole, and then somebody has to look at what became of it
			}
			switch at := m.luck.IntN(len(d.text)); m.luck.IntN(3) {
			case 0:
				d.text = d.text[:at]
			case 1:
				d.text = d.text[:at] + "0" + d.text[at+1:]
			case 2:
				delete(m.files.servers[target].files, path)
			}
			return
		}
	}
}

func (m *model) step() {
	ctx := m.t.Context()
	id := ""
	if len(m.ids) > 0 {
		id = m.ids[m.random.IntN(len(m.ids))]
	}
	server := m.files.servers[m.targets()[m.random.IntN(2)]]
	var err error
	switch n := m.random.IntN(26); {
	case n < 4 || id == "":
		target := m.targets()[m.random.IntN(2)]
		if len(m.ids) >= 6 || m.unmounted && target == "c_1" {
			return
		}
		choice := [][]string{{"d"}, {"D", "a"}, {"d", "D"}, {"k", "A", "a"}, {""}, {"d/e", "b.txt"}}[m.random.IntN(6)]
		var sources []wire.Location
		for _, path := range choice {
			sources = append(sources, at(here, path))
		}
		conflict := []string{wire.KeepBoth, wire.Skip}[m.random.IntN(2)]
		var tr wire.Transfer
		tr, err = m.Create(ctx, wire.NewTransfer{Sources: wire.Sources(sources...), Target: new(at(target, "")), OnConflict: conflict})
		m.ids = append(m.ids, tr.ID)
	case n < 6:
		if m.silent && m.unmounted {
			return // it can mean that the user has taken the files away
		}
		_, err = m.Pause(ctx, id)
	case n < 9:
		_, err = m.Resume(ctx, id)
	case n < 10:
		_, err = m.Cancel(ctx, id)
		m.cancelled[id] = true
	case n < 11:
		if m.silent && m.unmounted {
			return // like a new transfer, it could not know that the disk is missing
		}
		_, err = m.Retry(ctx, id)
	case n < 12:
		m.files.set(func() { server.down = errUnreachable })
	case n < 13:
		m.files.set(func() { server.down = wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password") })
	case n < 15:
		m.files.set(func() { server.down = nil })
		m.reopen()
	case n < 16:
		m.addForeign(m.targets()[m.random.IntN(2)])
	case n < 17:
		m.write(here, []string{"a", "d/a", "k/o"}[m.random.IntN(3)])
	case n < 19:
		calls := m.random.IntN(30)
		m.files.set(func() { m.crashAt = calls })
	case n < 20:
		m.fill(!m.full)
	case n < 22:
		m.unmount()
	case n < 23:
		m.files.set(m.mount)
	case n < 25: // the store of the connections is locked, or opens again
		m.locked = !m.locked
		m.files.set(func() {
			for _, target := range m.targets() {
				m.files.servers[target].down = nil
				if m.locked {
					m.files.servers[target].down = wire.Errorf(wire.CodeStoreLocked, "locked")
				}
			}
		})
		if !m.locked {
			m.StoreOpened()
		}
	default: // an end in good order
		m.close()
		m.open()
	}
	if err != nil && !m.full && wire.CodeOf(err) != wire.CodeBadRequest {
		m.t.Error(err)
	}
}

// fill makes the database refuse changes, as if the disk was full, or stops that.
func (m *model) fill(full bool) {
	m.full = full
	statement := "DROP TRIGGER IF EXISTS full"
	if full {
		table := []string{"items", "uploads"}[m.random.IntN(2)]
		statement = "CREATE TRIGGER full BEFORE UPDATE ON " + table + " BEGIN SELECT raise(ABORT, 'the disk is full'); END"
	}
	if err := m.db.Write(m.t.Context(), func(tx *sql.Tx) error { return exec(tx, sqlf(statement)) }); err != nil {
		m.t.Fatal(err)
	}
}

func (m *model) check() {
	want := maps.Clone(m.foreign)
	for _, id := range m.ids {
		tr := m.get(id)
		if m.cancelled[id] != (tr.State == wire.TransferCancelled) && tr.State != wire.TransferFinished {
			m.t.Errorf("%s has ended as %s", id, tr.State)
		}
		for _, warning := range tr.Warnings {
			// If the disk of a server was away at the end, the marker is left and told.
			isLeft := m.silent && strings.HasPrefix(warning, "The small file")
			if warning != noEmptyFolders && !strings.Contains(warning, "already at the target") && !isLeft {
				m.t.Errorf("%s: %q", id, tr.Warnings)
			}
		}
		var files wire.FileCounts
		for _, it := range m.items(id, "") {
			files.Total++
			switch it.State {
			case wire.ItemDone:
				files.Done++
				v := m.files.servers[it.Target.Connection]
				path := it.Target.Connection + ":" + v.actual(it.Target.Path)
				got := v.files[v.actual(it.Target.Path)]
				// Without temporary names, two transfers that have planned the same name for the
				// same content share the file.
				if want[path] != "" && !(v.direct && !v.marks && got != nil && got.text == want[path]) {
					m.t.Errorf("%s is there twice", path)
				}
				if got == nil {
					m.t.Errorf("%s is reported as done, but it is missing", path)
					continue
				}
				if m.versions[got.text] != it.Source.Path || int64(len(got.text)) != *it.Size || it.Verified == "" {
					m.t.Errorf("%s has %q, which is not %+v", path, got.text, it)
				}
				want[path] = got.text
			case wire.ItemSkipped:
				files.Skipped++
				if !strings.Contains(it.Error.Message, "exists already") {
					m.t.Errorf("%+v was skipped: %+v", it, it.Error)
				}
			case wire.ItemCancelled:
				if tr.State != wire.TransferCancelled {
					m.t.Errorf("%+v is cancelled in a transfer that is %s", it, tr.State)
				}
			case wire.ItemFailed:
				files.Failed++
				if tr.State != wire.TransferCancelled {
					m.t.Errorf("%+v has failed: %+v", it, it.Error)
				}
			default:
				m.t.Errorf("%+v is still to do", it)
			}
		}
		if files != tr.Files {
			m.t.Errorf("%s counts %+v, but its items are %+v", id, tr.Files, files)
		}
	}
	got := map[string]string{}
	for _, target := range m.targets() {
		v := m.files.servers[target]
		for path, d := range v.files {
			if d.text == markerText && m.silent && target == "c_1" {
				continue // or not even told, if the disk went away in the last moment
			}
			path = target + ":" + path
			// An upload that has ended at the moment of a crash stays if nobody can tell whose it
			// is. It is complete, but its transfer may be cancelled or have a newer version.
			if _, known := want[path]; !known && v.direct && !v.marks && m.versions[d.text] != "" {
				continue
			}
			got[path] = d.text
		}
	}
	for path, d := range m.files.servers["c_1"].below.files {
		if !strings.HasSuffix(path, ".partial") && d.text != "below "+path {
			m.t.Errorf("%s went to the disk below", path)
		}
	}
	for path, text := range want {
		if got[path] != text {
			m.t.Errorf("%s has %q, want %q", path, got[path], text)
		}
	}
	for path, text := range got {
		if _, known := want[path]; !known {
			m.t.Errorf("nobody knows where %s comes from: %q; %+v", path, text, m.files.calls)
		}
	}
	if m.files.broken != nil {
		m.t.Errorf("broken promises: %v", m.files.broken)
	}
}
