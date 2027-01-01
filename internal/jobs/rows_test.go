package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func openDB(t *testing.T) *state.DB {
	t.Helper()
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func write(t *testing.T, db *state.DB, f func(tx *sql.Tx) error) {
	t.Helper()
	if err := db.Write(t.Context(), f); err != nil {
		t.Fatal(err)
	}
}

// Everything comes back as it was written down: names that are not UTF-8, a year with five digits, stamps, which no JSON for clients has, and clocks,
// whose JSON only a pointer makes.
func TestRowsComeBack(t *testing.T) {
	db := openDB(t)
	const raw = "p\xff/\x00ü"
	late := time.Date(10001, 2, 3, 4, 5, 6, 789, time.UTC)
	then := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	file := func(name string) *compare.Saved {
		return compare.Save(wire.Entry{Name: name, Path: name, Kind: wire.File, Size: new(int64(5)), MTime: &late, Stamp: "etag", Hash: "md5:1"})
	}
	want := job{
		name: "Photos", a: wire.Location{Connection: wire.LocalID, Path: raw}, b: wire.Location{Connection: "c_1", Path: "b"}, seen: true, dueFrom: &then, age: 5, countedAt: &then, createdAt: then,
		asked: asked{Mode: wire.ModeMirror, LeaveOut: []string{"*.tmp"}, MayDelete: new(int64(7)), Keep: &wire.Keep{Days: 30, Versions: 3}},
		aIs:   &identity{User: "me", Disks: []queue.Disk{{ID: "one"}, {Inside: "x", ID: "other"}}}, held: []wire.Brake{{Kind: wire.BrakeEmpty, Side: "a", Files: 3}},
	}
	write(t, db, func(tx *sql.Tx) error { return insertJob(tx, &want) })
	var got job
	write(t, db, func(tx *sql.Tx) (err error) {
		got, err = scanJob(tx.QueryRow("SELECT " + jobColumns + " FROM jobs"))
		return err
	})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the job is\n%+v, want\n%+v", got, want)
	}
	if !strings.HasPrefix(got.id, "j_") || len(got.id) != 14 || got.side(compare.A).Path != raw || got.side(compare.B).Connection != "c_1" {
		t.Errorf("got %+v", got)
	}

	var begun run
	seen := &clocks{}
	for i := range 40 {
		seen.Between.Seen(compare.A, then.Add(time.Duration(i)*time.Hour))
	}
	write(t, db, func(tx *sql.Tx) (err error) {
		if begun, err = insertRun(tx, want, wire.BySchedule, then); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE runs SET clocks = ?, numbers = ?, brakes = ?, notes = ?, reason = ?, a_is = ?, ended_at = ?", pack(map[string]*clocks{"": seen}),
			pack(numbers{Look: wire.LookProgress{Folders: 2}, RoomB: new(int64(9))}), packList([]answered{{Brake: wire.Brake{Kind: wire.BrakeNoRoom}, Answer: "hold"}}), pack([]string{"a note"}),
			pack(wire.ErrorPayload{Code: wire.CodeInUse}), packNull(want.aIs), then.UnixMilli())
		return err
	})
	if begun.stage != stageLooking || !begun.isUnseen() || !reflect.DeepEqual(begun.jobAs, want.asked) || begun.aIs != nil || begun.reason != nil {
		t.Errorf("a new run is %+v", begun)
	}
	var now run
	write(t, db, func(tx *sql.Tx) (err error) {
		now, err = scanRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE id = ?", begun.id))
		return err
	})
	if now.clocks[""].Between.Times(true) != seen.Between.Times(true) || now.numbers.Look.Folders != 2 || *now.numbers.RoomB != 9 || now.brakes[0].Answer != "hold" || now.brakes[0].Kind != wire.BrakeNoRoom ||
		now.notes[0] != "a note" || now.reason.Code != wire.CodeInUse || now.aIs.Disks[1].ID != "other" || !now.endedAt.Equal(then) {
		t.Errorf("the run is %+v", now)
	}

	at := raw
	inside := folder{run: 1, depth: 3, path: "p", aPath: &at, state: folderUnread, starts: 1, why: "closed", looked: compare.Inside{HoldsB: true}, inside: compare.Inside{StaysB: true, HoldsA: true},
		aPrint: new(names.PrintOf([]wire.Entry{file("x").Entry()})), aTime: &compare.Moment{Time: late}, filesA: 4, filesB: 5}
	write(t, db, func(tx *sql.Tx) (err error) {
		if inside.above, err = insertFolder(tx, folder{run: 1, state: folderRead}); err != nil {
			return err
		}
		if inside.n, err = insertFolder(tx, inside); err != nil {
			return err
		}
		got, err := scanFolder(tx.QueryRow("SELECT "+folderColumns+" FROM folders WHERE n = ?", inside.n))
		if !reflect.DeepEqual(got, inside) || got.at(compare.B) != nil || *got.at(compare.A) != raw {
			t.Errorf("the folder is\n%+v, want\n%+v", got, inside)
		}
		return err
	})

	one := entry{run: 1, folder: inside.n, key: raw, kind: wire.File, a: compare.Found{State: compare.Changed, Entry: file(raw)}, b: compare.Found{State: compare.Unsure, Why: "two names", Others: []compare.Saved{*file("X")}},
		line: &compare.Line{Kind: wire.File, NameA: []byte(raw), Left: true}, group: compare.GroupNew, step: compare.StepCopy, to: compare.B, size: 5, trace: "5 \xff", choices: []compare.Choice{compare.ChoiceDo, compare.ChoiceNothing},
		choice: compare.ChoiceDo, state: entryDone, transfer: "t_1", result: &queue.Result{State: wire.ItemDone, Trash: "x", Source: file(raw), SHA256: "00"}}
	other := entry{run: 1, folder: inside.n, key: "none", kind: wire.File, group: compare.GroupGone, step: compare.StepNone, state: entryOpen}
	write(t, db, func(tx *sql.Tx) error {
		for _, e := range []*entry{&one, &other} {
			if err := tx.QueryRow(insertEntry, e.values()...).Scan(&e.n); err != nil {
				return err
			}
		}
		one.result.Key = one.n
		all, err := list(tx, scanEntry, "SELECT "+entryColumns+" FROM entries ORDER BY n")
		other.choices = []compare.Choice{}
		if err == nil && !reflect.DeepEqual(all, []entry{one, other}) {
			t.Errorf("the entries are\n%+v, want\n%+v", all, []entry{one, other})
		}
		return err
	})
}

// A value that nobody here has written down is a damaged file, and not the fault of a run.
func TestRowsOfADamagedFile(t *testing.T) {
	db := openDB(t)
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		j := job{asked: asked{Mode: wire.ModeCopy}}
		if err := insertJob(tx, &j); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE jobs SET held = '[{'"); err != nil {
			return err
		}
		_, err := scanJob(tx.QueryRow("SELECT " + jobColumns + " FROM jobs"))
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("got %v", err)
	}
	if got := fmt.Sprint(unpackInside(packInside(compare.Inside{ComesToA: true, HoldsB: true}))); got != fmt.Sprint(compare.Inside{ComesToA: true, HoldsB: true}) {
		t.Errorf("got %s", got)
	}
}

// Whoever goes up from a folder comes to the sides, also if the rows of a damaged file lead round in a circle.
func TestWayUpEnds(t *testing.T) {
	b := newBegun(t, asked{Mode: wire.ModeMirror})
	for name, walk := range map[string]func(tx *sql.Tx, p *plan, n int64) error{
		"a choice":         func(tx *sql.Tx, _ *plan, n int64) error { return b.resettle(tx, b.run.n, n) },
		"many choices":     func(tx *sql.Tx, _ *plan, n int64) error { _, err := lowest(tx, []int64{n}); return err },
		"a link":           func(tx *sql.Tx, p *plan, n int64) error { _, err := p.isBehindLink(tx, compare.B, n); return err },
		"the place of one": func(tx *sql.Tx, p *plan, n int64) error { _, err := p.wouldBe(tx, n, compare.B); return err },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		err := b.DB.Write(ctx, func(tx *sql.Tx) error {
			one, err1 := insertFolder(tx, folder{run: b.run.n, path: "one", aPath: new("one"), state: folderRead})
			two, err2 := insertFolder(tx, folder{run: b.run.n, above: one, path: "one/two", aPath: new("one/two"), state: folderRead})
			// As a disk can do it: the table itself can refuse such a row.
			_, err3 := tx.Exec("PRAGMA ignore_check_constraints = ON")
			_, err4 := tx.Exec("UPDATE folders SET above = ? WHERE n = ?", two, one)
			_, err5 := tx.Exec("PRAGMA ignore_check_constraints = OFF")
			p, err6 := b.planOf(tx, b.run.n)
			if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
				t.Fatal(err)
			}
			p.behind[behindLink{0, compare.B}] = "another one"
			return walk(tx, p, two)
		})
		isLate := ctx.Err() != nil
		if cancel(); err == nil || isLate {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// labels are files that only know the names of the connections.
type labels struct{ Files }

func (labels) Label(connection string) string {
	return map[string]string{"c_1": "NAS", "c_2": "NAS", "c_3": "Box"}[connection]
}

func TestNamesOfTheSides(t *testing.T) {
	s := newService(Config{Files: labels{}, Logger: slog.New(slog.DiscardHandler)})
	at := func(connection, path string) wire.Location {
		return wire.Location{Connection: connection, Path: path}
	}
	here := func(path string) string { return names.OnThisComputer(path) }
	for _, test := range []struct {
		a, b         wire.Location
		wantA, wantB string
	}{
		{at(wire.LocalID, "home/me/Documents"), at("c_1", "x/backup"), "Documents", "backup (NAS)"},
		{at(wire.LocalID, "a/Photos"), at(wire.LocalID, "b/Photos"), here("a/Photos"), here("b/Photos")},
		{at("c_1", ""), at("c_3", ""), "all of NAS", "all of Box"},
		{at("c_1", "a/x"), at("c_1", "b/x"), "NAS:a/x", "NAS:b/x"},
		{at("c_1", "x"), at("c_2", "x"), "c_1:x", "c_2:x"},
		{at(wire.LocalID, ""), at("c_1", "x"), here(""), "x (NAS)"},
	} {
		if a, b := s.named(test.a, test.b); a != test.wantA || b != test.wantB {
			t.Errorf("%v and %v are %q and %q, want %q and %q", test.a, test.b, a, b, test.wantA, test.wantB)
		}
	}
	if got := s.name(job{a: at(wire.LocalID, "a"), b: at("c_1", "b")}, compare.B); got != "b (NAS)" {
		t.Errorf("got %q", got)
	}
}

// The memory of a folder is one row. A line that somebody has left at B alone has no name at A.
func TestMemoryOfAFolder(t *testing.T) {
	db, key := openDB(t), compare.Key(true)
	lines := map[string]compare.Line{}
	for i, line := range []compare.Line{
		{Kind: wire.File, NameA: []byte("A\xff.txt"), NameB: []byte("a\xff.TXT"), A: compare.Print{Size: new(int64(5)), Stamp: "etag"}},
		{Kind: wire.File, NameB: []byte("only B"), Left: true, OnlyB: true},
		{Kind: wire.Folder, NameA: []byte("folder")},
	} {
		lines[key(nameOf(line))] = line
		write(t, db, func(tx *sql.Tx) error { return writeLines(tx, 7, "x", lines) })
		var got map[string]compare.Line
		write(t, db, func(tx *sql.Tx) (err error) {
			got, err = readLines(tx, 7, "x", key)
			return err
		})
		if !reflect.DeepEqual(got, lines) || len(got) != i+1 {
			t.Errorf("got %+v, want %+v", got, lines)
		}
	}
	write(t, db, func(tx *sql.Tx) error {
		var files int
		if err := tx.QueryRow("SELECT files FROM memory").Scan(&files); err != nil || files != 1 {
			t.Errorf("%d files count as known, want 1, %v", files, err)
		}
		if err := writeLines(tx, 7, "x", nil); err != nil {
			return err
		}
		if none, err := readLines(tx, 7, "x", key); len(none) != 0 || err != nil {
			t.Errorf("got %v, %v", none, err)
		}
		if _, err := tx.Exec("INSERT INTO memory (job, folder, files, lines) VALUES (7, 'x', 1, x'00')"); err != nil {
			return err
		}
		if _, err := readLines(tx, 7, "x", key); err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Errorf("a damaged row: %v", err)
		}
		return nil
	})
}

// A disk that is not there, one in its place and one more are all other sides, and so is another user. Without a memory there is nothing to compare.
func TestAnotherSide(t *testing.T) {
	disks := func(all ...string) *identity {
		i := &identity{User: "me"}
		for _, one := range all {
			inside, id, _ := strings.Cut(one, "=")
			i.Disks = append(i.Disks, queue.Disk{Inside: inside, ID: id})
		}
		return i
	}
	for _, test := range []struct {
		name      string
		then, now *identity
		want      []string
	}{
		{"nothing is known yet", nil, disks("=one"), nil},
		{"the same", disks("=one", "usb=two"), disks("usb=two", "=one"), nil},
		{"another user", disks("=one"), &identity{User: "you", Disks: []queue.Disk{{ID: "one"}}}, []string{""}},
		{"another disk below it", disks("=one", "usb=two"), disks("=one", "usb=three"), []string{"usb"}},
		{"none any more below it", disks("=one", "usb=two"), disks("=one"), []string{"usb"}},
		{"one more below it", disks("=one"), disks("=one", "usb=two", "more=three"), []string{"more", "usb"}},
		{"another one with the root", disks("=one", "usb=two"), disks("=other"), []string{""}},
	} {
		if got := test.then.others(test.now); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}
