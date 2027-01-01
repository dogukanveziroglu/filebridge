package copies

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func sizedText(size int) string { return strings.Repeat("x", size) }

// hours makes as if so many hours had gone by since everything was used.
func (b *bench) hoursGo(hours int) {
	b.Helper()
	err := b.change(func(tx *transaction, is *result) error {
		for _, table := range []string{"copies", "lists"} {
			if _, err := tx.exec("UPDATE "+table+" SET hour = hour - ?", hours*3600); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) here(paths ...string) string {
	b.Helper()
	some := ""
	for _, path := range paths {
		if _, ok := b.Find(nas(path), b.generation); ok {
			some += path
		}
	}
	return some
}

func (b *bench) use(path string) {
	b.Helper()
	c, ok := b.Find(nas(path), b.generation)
	if !ok {
		b.Fatalf("no copy of %q", path)
	}
	if _, err := b.text(c.N); err != nil {
		b.Fatal(err)
	}
}

// What was used in one hour goes first, the longest unused before all others, then what was used in several, then what is aside. What is open or kept never goes.
func TestOrder(t *testing.T) {
	b := newBench(t, func(cfg *Config) { cfg.Kept = []wire.Location{nas("k")} })
	for _, path := range []string{"a", "b", "c", "d", "e", "f", "g", "k"} {
		b.caught(path, sizedText(1000)+path)
	}
	b.hoursGo(1)
	b.use("b") // in another hour
	b.hoursGo(1)
	b.use("c")
	b.use("c") // twice in one
	b.again()  // which an engine writes down before it ends
	b.use("a") // in another hour too, and later than the others
	asides := map[string]int64{}
	for _, path := range []string{"g", "f"} {
		c, _ := b.Find(nas(path), 1)
		if err := b.Aside(c.N); err != nil {
			t.Fatal(err)
		}
		asides[path] = c.N
	}
	d, _ := b.Find(nas("d"), 1)
	open, err := b.Open(d.N, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"abcdk", "acdk", "adk", "dk", "dk", "dk"} {
		freed := b.evicts(b.sum-b.sum+1, true)
		if got := b.here("a", "b", "c", "d", "e", "f", "g", "k"); got != want {
			t.Errorf("after %d bytes, %q is left, want %q", freed, got, want)
		}
	}
	all, err := b.Asides("c_nas")
	if err != nil || len(all) != 0 {
		t.Errorf("aside are %+v: %v", all, err)
	}
	if freed := b.evicts(1, true); freed != 0 {
		t.Errorf("%d bytes have gone", freed)
	}
	open.Close()
	if freed := b.evicts(1, true); freed != 1001 || b.here("d", "k") != "k" {
		t.Errorf("after it was closed, %d bytes have gone, and %q is left", freed, b.here("d", "k"))
	}
	b.wantSum()
}

// The limit counts what nobody keeps, for all connections together, and a new file pushes out an old one.
func TestLimit(t *testing.T) {
	b := newBench(t, func(cfg *Config) {
		cfg.Limits.Most = 100_000
		cfg.Kept = []wire.Location{nas("kept")}
	})
	for i := range 20 {
		b.caught(fmt.Sprintf("kept/%d", i), sizedText(20_000))
	}
	for i := range 20 {
		b.caught(fmt.Sprintf("a/%d", i), sizedText(20_000))
		b.rested()
		if b.sum > 100_000 {
			t.Errorf("%d bytes count", b.sum)
		}
	}
	if is, err := b.Sums(nas("kept")); err != nil || is.Files != 20 || is.CanGo != 0 {
		t.Errorf("kept: %+v: %v", is, err)
	}
	if is, err := b.Sums(nas("a")); err != nil || is.Files != 5 || is.CanGo != 100_000 {
		t.Errorf("the others: %+v: %v", is, err)
	}
	if got := b.here("a/14", "a/15", "a/19"); got != "a/15a/19" {
		t.Errorf("%q is here", got)
	}
	if c := b.reads("a/film", sizedText(25_001), true); c != nil {
		t.Error("more than a quarter of the limit has come for one file")
	}
	b.caught("kept/film", sizedText(200_000)) // which a person wants
	b.wantCopy("of what is kept", "kept/film", sizedText(200_000))
	b.SetLimits(Limits{Most: 40_000, Days: 30})
	b.rested()
	if got := b.here("a/17", "a/18", "a/19"); got != "a/18a/19" {
		t.Errorf("with a lower limit, %q is here", got)
	}
	if freed, err := b.Free(nas("")); err != nil || freed != 40_000 || b.here("a/19", "kept/1") != "kept/1" {
		t.Errorf("freed %d, and %q is left: %v", freed, b.here("a/19", "kept/1"), err)
	}
	b.wantSum()
}

// A program that reads everything once does not push out what was used in two hours.
func TestReadEverything(t *testing.T) {
	b := newBench(t, func(cfg *Config) { cfg.Limits.Most = 200_000 })
	for i := range 5 {
		b.caught(fmt.Sprintf("work/%d", i), sizedText(10_000))
	}
	b.hoursGo(1)
	for i := range 5 {
		b.use(fmt.Sprintf("work/%d", i))
	}
	for i := range 100 {
		b.caught(fmt.Sprintf("all/%d", i), sizedText(10_000))
	}
	b.rested()
	if is, err := b.Sums(nas("work")); err != nil || is.Files != 5 {
		t.Errorf("%+v is left of what people use: %v", is, err)
	}
	b.use("all/99") // within the same hour
	if err := b.writesUses(); err != nil {
		t.Fatal(err)
	}
	var hours int
	if err := b.db.look(func(tx *transaction) error {
		_, err := tx.first("SELECT hours FROM copies WHERE name = '99'", nil, &hours)
		return err
	}); err != nil || hours != 1 {
		t.Errorf("it was used in %d hours: %v", hours, err)
	}
}

// Lists count too. That of a folder goes only after everything below it, because nothing there could be found without it.
func TestListsGoToo(t *testing.T) {
	b := newBench(t)
	b.saw("", "", list(folderEntry("a"), folderEntry("b")))
	b.saw("a", "", list(folderEntry("a/deep")))
	b.saw("a/deep", "", list(file("a/deep/x", "x")))
	b.saw("b", "", list(file("b/y", "y")))
	b.saw("home", "ada", wire.Listing{Entries: []wire.Entry{folderEntry("home/ada")}})
	b.saw("home/ada", "", list(file("home/ada/z", "z")))
	b.caught("a/deep/x", "x")
	b.caught("home/ada/z", "z")
	for _, path := range []string{"", "a", "a/deep"} { // after the copies
		b.saw(path, "", list(folderEntry(join(path, "new"))))
	}
	if err := b.writesUses(); err != nil {
		t.Fatal(err)
	}
	known := func() (all []string) {
		for _, path := range []string{"", "a", "a/deep", "b", "home/ada"} {
			if _, _, ok := b.List(nas(path), "", 1); ok {
				all = append(all, "/"+path)
			}
		}
		b.mu.Lock()
		clear(b.uses) // which these looks were
		b.mu.Unlock()
		return all
	}
	var seen []string
	for range 20 {
		before := b.sum
		b.SetLimits(Limits{Most: b.sum - 1, Days: 30})
		b.rested()
		if b.sum == before {
			t.Fatalf("nothing goes of %v", known())
		}
		for _, path := range []string{"a/deep/x", "home/ada/z"} {
			folder, _ := split(path)
			if b.here(path) != "" && !slices.Contains(known(), "/"+folder) {
				t.Errorf("%q is here, and the list of its folder is not", path)
			}
		}
		seen = append(seen, strings.Join(known(), " "))
		if b.sum == 0 {
			break
		}
	}
	if b.sum != 0 {
		t.Errorf("%d bytes stay: %q", b.sum, seen)
	}
	for _, now := range seen {
		if strings.Contains(now, "/a") && !strings.HasPrefix(now, "/ ") || strings.Contains(now, "/a/deep") && !strings.Contains(now, "/a ") {
			t.Errorf("without the way: %q", now)
		}
	}
}

// What our own steps have said corrects a list, and never goes before it, whatever was used last and however old it is.
func TestCorrectionsStayWithTheirList(t *testing.T) {
	b := newBench(t)
	b.saw("docs", "", list(file("docs/a", "old"), file("docs/b", "b")))
	b.step(Step{Came: came(file("docs/a", "new")), Gone: []string{"docs/b"}})
	check := func(when string) (isHere bool) {
		t.Helper()
		l, _, isHere := b.List(nas("docs"), "", b.generation)
		if isHere && (len(l.Entries) != 1 || !isSameVersion(l.Entries[0], file("docs/a", "new"))) {
			t.Errorf("%s the list is %+v", when, l.Entries)
		}
		b.mu.Lock()
		clear(b.uses)
		b.mu.Unlock()
		return isHere
	}
	if err := b.change(func(tx *transaction, is *result) error { // the list is used all the time
		_, err := tx.exec("UPDATE lists SET used = used + 1000, age = ? WHERE name = ''", int64(40*24*time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.used += 2000
	if err := b.Passed("c_nas", 50*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if !check("after the corrections had become old") {
		t.Error("the list has gone too")
	}
	for _, path := range []string{"docs/a", "docs/b"} {
		if err := b.Forget(nas(path)); err != nil {
			t.Fatal(err)
		}
		if !check("after the server has refused " + path) {
			t.Error("the list has gone too")
		}
	}
	for b.sum > 0 {
		before := b.sum
		b.SetLimits(Limits{Most: b.sum - 1, Days: 30})
		if b.rested(); b.sum == before {
			t.Fatalf("%d bytes stay", b.sum)
		}
		check(fmt.Sprintf("with room for %d bytes", b.sum))
	}
}

// Between the choice of what goes and the moment in which it goes, something else can have its number, or be what it was not before.
func TestWhatGoesIsWhatWasChosen(t *testing.T) {
	b := newBench(t)
	b.saw("docs", "", list(file("docs/a", "old")))
	b.saw("pics", "", list(file("pics/p", "p")))
	b.caught("x", "x")
	some, err := b.candidates(candidates, false, -1, b.used)
	if err != nil || len(some) != 3 {
		t.Fatalf("%+v can go: %v", some, err)
	}
	if err := b.Erase(nas("pics")); err != nil {
		t.Fatal(err)
	}
	b.step(Step{Came: came(file("docs/a", "new"))}) // which gets the number of the list that has just gone
	c := b.wantCopy("at first", "x", "x")
	if err := b.Aside(c.N); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.goesFor(some[1:], 1<<40, false); err != nil {
		t.Fatal(err)
	}
	b.wantList("after that", "docs", "", list(file("docs/a", "new")))
	if all, err := b.Asides("c_nas"); err != nil || len(all) != 1 || len(b.going) != 0 {
		t.Errorf("aside are %+v, and %v are going: %v", all, b.going, err)
	}
	b.wantSum()
}

// Nothing of a place that was erased is left, also not its name.
func TestErase(t *testing.T) {
	b := newBench(t)
	b.saw("", "", list(folderEntry("docs"), folderEntry("hidden")))
	b.saw("docs", "", list(file("docs/a", "a")))
	b.saw("hidden", "", list(file("hidden/name", "x")))
	b.saw("hidden/deep", "", list())
	b.caught("hidden/name", "x")
	b.caught("docs/a", "a")
	if err := b.Erase(nas("hidden")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		b.wantNoList("after that", "", "")
		b.wantNoList("after that", "hidden", "")
		b.wantNoList("after that", "hidden/deep", "")
		b.wantNoCopy("after that", "hidden/name")
		b.wantList("after that", "docs", "", list(file("docs/a", "a")))
		b.wantCopy("after that", "docs/a", "a")
		b.again()
	}
	if got := b.files(); len(got) != 1 {
		t.Errorf("the files %v", got)
	}
}

// Neither a name nor a byte of it is in any file of the store.
func TestErasedNames(t *testing.T) {
	b := newBench(t)
	isAnywhere := func() (where []string) {
		for _, name := range entriesOf(t, b.cfg.Folder) {
			if text, err := os.ReadFile(filepath.Join(b.cfg.Folder, name)); err != nil || strings.Contains(string(text), "needle") {
				where = append(where, name)
			}
		}
		return where
	}
	for i := range 50 {
		b.saw(fmt.Sprintf("hay/needle %d", i), "", manyEntries(20))
		b.caught(fmt.Sprintf("hay/needle %d/needle", i), "the needle")
	}
	b.saw("other", "", manyEntries(20))
	if len(isAnywhere()) < 50 {
		t.Errorf("it is only in %v", isAnywhere())
	}
	if err := b.Erase(nas("hay")); err != nil {
		t.Fatal(err)
	}
	if where := isAnywhere(); len(where) > 0 {
		t.Errorf("it is still in %v", where)
	}
	b.wantList("of the others", "other", "", manyEntries(20))
}

// Only the time in which a server was reachable makes something old, and never the clock on the wall.
func TestAge(t *testing.T) {
	const day = 24 * time.Hour
	b := newBench(t, func(cfg *Config) { cfg.Kept = []wire.Location{nas("kept")} })
	passes := func(connection string, days int) {
		t.Helper()
		for range days {
			if err := b.Passed(connection, day); err != nil {
				t.Fatal(err)
			}
		}
	}
	b.saw("", "", list(file("a", "a"), file("b", "b"), folderEntry("kept")))
	b.saw("old", "", list(file("old/x", "x")))
	b.saw("kept", "", list(file("kept/k", "k")))
	for _, path := range []string{"a", "b", "c", "old/x", "kept/k"} {
		b.caught(path, path)
	}
	c, _ := b.Find(nas("c"), 1)
	if err := b.Aside(c.N); err != nil {
		t.Fatal(err)
	}
	passes("c_other", 100)
	if err := b.db.change(func(tx *transaction) error { // a year later by the clock on the wall
		_, err := tx.exec("UPDATE copies SET hour = hour - 365 * 86400, said = said - 365 * 86400 * 1000000000")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.again()
	passes("c_nas", 7)
	if all, err := b.Asides("c_nas"); err != nil || len(all) != 1 {
		t.Errorf("after a week, %+v is aside: %v", all, err)
	}
	passes("c_nas", 1)
	if all, err := b.Asides("c_nas"); err != nil || len(all) != 0 {
		t.Errorf("after eight days, %+v is aside: %v", all, err)
	}
	b.use("a")
	passes("c_nas", 22)
	if got := b.here("a", "b", "old/x", "kept/k"); got != "abold/xkept/k" {
		t.Errorf("after 30 days, %q is here", got)
	}
	r, err := b.Open(4, 1)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	clear(b.uses) // it was opened long ago
	b.mu.Unlock()
	if passes("c_nas", 1); b.here("a", "b", "old/x", "kept/k") != "aold/xkept/k" {
		t.Errorf("after 31 days, %q is here", b.here("a", "b", "old/x", "kept/k"))
	}
	r.Close()
	b.wantList("as long as something is there", "old", "", list(file("old/x", "x")))
	b.mu.Lock()
	clear(b.uses)
	b.mu.Unlock()
	if passes("c_nas", 1); b.here("a", "b", "old/x", "kept/k") != "akept/k" {
		t.Errorf("after 32 days, %q is here", b.here("a", "b", "old/x", "kept/k"))
	}
	b.wantNoList("when nothing is there any more", "old", "")
	b.wantList("on the way to a file", "", "", list(file("a", "a"), file("b", "b"), folderEntry("kept")))
	if passes("c_nas", 400); b.here("a", "kept/k") != "kept/k" {
		t.Errorf("after a year, %q is here", b.here("a", "kept/k"))
	}
	b.wantList("of what is kept", "kept", "", list(file("kept/k", "k")))
	b.wantList("on the way there", "", "", list(file("a", "a"), file("b", "b"), folderEntry("kept")))
	b.wantSum()
}

// What a person wants to keep can change at any time, and while no engine runs too.
func TestKeep(t *testing.T) {
	b := newBench(t)
	paths := []string{"a", "docs/a", "docs/sub/b", "docs-2/c", "docs/sub", "pics/p"}
	for _, folder := range []string{"", "docs", "docs/sub", "docs-2", "pics", "pics/more"} {
		b.saw(folder, "", list())
	}
	b.saw("pics", "p", wire.Listing{})
	for _, path := range paths {
		b.caught(path, path)
	}
	random := rand.New(rand.NewPCG(1, 2))
	places := append([]string{"", "docs", "docs-2", "pics", "pics/more/x", "nothing"}, paths...)
	for i := range 60 {
		var pins []wire.Location
		for _, path := range places[min(1, i%7):] {
			if random.IntN(5) == 0 {
				pins = append(pins, nas(path))
			}
		}
		if random.IntN(3) == 0 {
			b.cfg.Kept = pins
			b.again()
		} else if err := b.Keep(pins); err != nil {
			t.Fatal(err)
		}
		isKept := func(path string) bool {
			return slices.ContainsFunc(pins, func(pin wire.Location) bool { return isIn(path, pin.Path) })
		}
		isOnTheWay := func(path string) bool {
			return slices.ContainsFunc(pins, func(pin wire.Location) bool { return isIn(pin.Path, path) })
		}
		got, want := map[string]bool{}, map[string]bool{}
		for _, path := range paths {
			want["copy "+path] = isKept(path)
		}
		for _, folder := range []string{"", "docs", "docs/sub", "docs-2", "pics", "pics/more"} {
			want["list "+folder] = isKept(folder) || slices.ContainsFunc(pins, func(pin wire.Location) bool { return pin.Path != folder && isIn(pin.Path, folder) })
		}
		want["name pics/p"] = isKept("pics/p") || isOnTheWay("pics/p")
		if err := b.db.look(func(tx *transaction) error {
			return tx.each(`SELECT 'copy ' || iif(folder = '', '', folder || '/') || name, kept FROM copies
				UNION ALL SELECT iif(name = '', 'list ' || folder, 'name ' || folder || '/' || name), kept FROM lists`, nil, func(scan func(...any) error) error {
				var name string
				var is bool
				err := scan(&name, &is)
				got[name] = is
				return err
			})
		}); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%v is kept:\ngot  %v\nwant %v", pins, got, want)
		}
		b.wantSum()
	}
}

// When the disk has no room for what programs save, copies go for that, but only from the same disk, and no more than is missing.
func TestFrees(t *testing.T) {
	parent := t.TempDir()
	b := newBench(t, func(cfg *Config) { cfg.Spool, cfg.Kept = parent, []wire.Location{nas("kept")} })
	b.saw("", "", list(file("a", "a")))
	for _, path := range []string{"a", "b", "c", "kept"} {
		b.caught(path, sizedText(100_000))
	}
	if freed := b.Frees(100_001); freed < 200_000 || b.here("a", "b", "c", "kept") != "ckept" {
		t.Errorf("freed %d, and %q is left", freed, b.here("a", "b", "c", "kept"))
	}
	if freed := b.Frees(1 << 40); freed != 0 || b.here("c", "kept") != "ckept" { // which would be for nothing
		t.Errorf("freed %d, and %q is left", freed, b.here("c", "kept"))
	}
	if freed := b.Frees(100_000); freed < 100_000 || b.here("c", "kept") != "kept" {
		t.Errorf("freed %d, and %q is left", freed, b.here("c", "kept"))
	}
	if freed := b.Frees(1); freed != 0 {
		t.Errorf("freed %d of nothing", freed)
	}
	b.wantList("which takes no room", "", "", list(file("a", "a")))
	b.caught("a", sizedText(100_000))
	for _, elsewhere := range []string{"", filepath.Join(parent, "missing"), "/proc"} {
		b.cfg.Spool = elsewhere
		b.again()
		if freed := b.Frees(1); freed != 0 {
			t.Errorf("freed %d for a spool in %q", freed, elsewhere)
		}
	}
}

// tightSpool has a disk with little room, as others fill it.
type tightSpool struct {
	spool.Spool
	room int64
	used map[int64]int64
}

type tightFile struct {
	spool.File
	of *tightSpool
	n  int64
}

func (s *tightSpool) Make(n int64) (spool.File, error) {
	f, err := s.Spool.Make(n)
	return &tightFile{f, s, n}, err
}

func (s *tightSpool) Delete(n int64) error {
	s.room += s.used[n]
	delete(s.used, n)
	return s.Spool.Delete(n)
}

func (f *tightFile) Append(p []byte) (int64, error) {
	if missing := int64(len(p)) - f.of.room; missing > 0 {
		return 0, &spool.FullError{Missing: missing, Disk: missing}
	}
	f.of.room -= int64(len(p))
	f.of.used[f.n] += int64(len(p))
	return f.File.Append(p)
}

// A file that comes needs room on the disk too. Others go for it, and if that is not enough, it does not come, and the program reads on.
func TestFullDiskWhileAFileComes(t *testing.T) {
	disk := &tightSpool{room: 1_000_000, used: map[int64]int64{}}
	b := newBench(t, func(cfg *Config) {
		cfg.files = func(cfg spool.Config) (s spool.Spool, aside string, err error) {
			disk.Spool, aside, err = spool.Open(cfg)
			return disk, aside, err
		}
	})
	for i := range 4 {
		b.caught(fmt.Sprint(i), sizedText(300_000))
	}
	if got := b.here("0", "1", "2", "3"); got != "123" {
		t.Errorf("%q is here", got)
	}
	disk.room -= 1_000_000
	b.caught("4", sizedText(300_000))
	if got := b.here("0", "1", "2", "3", "4"); got != "123" { // all of them would not have been enough
		t.Errorf("%q is here", got)
	}
	b.caught("5", sizedText(1_000_000))
	b.wantNoCopy("without room", "5")
	if b.coming != 0 || b.buffered != 0 {
		t.Errorf("%d bytes are coming, and %d in memory", b.coming, b.buffered)
	}
	b.wantSum()
}

// The database finds everything in an index. Otherwise one file that comes would take as long as all that are here.
func TestPlans(t *testing.T) {
	b := newBench(t)
	at, place := []any{"c", "docs"}, []any{"c", "docs", "", "docs"}
	for query, args := range map[string][]any{
		selectList: {"c", "docs", ""}, readList: at, readName: {"c", "docs", "a"}, findCopy: {"c", "docs", "a"}, findCopies: at, openCopy: {1}, selectNames: {"c", "docs", 1, 1, 1},
		candidates: {1, 2, 3}, candidatesAside: {0, 2, 3}, useCopy: {1, 2, 3}, useList: {1, 2, "c", "docs", ""},
		"SELECT 1 FROM copies WHERE connection = ?1 AND state = 'whole' AND " + below("docs") + " LIMIT 1":                 at,
		"SELECT 1 FROM lists WHERE connection = ?1 AND " + below("docs") + " AND NOT (folder = ?2 AND name = '') LIMIT 1":  at,
		"SELECT n, size, kept FROM lists WHERE connection = ?1 AND " + below("docs") + " AND generation < ?3":              {"c", "docs", 1},
		"SELECT n, size, kept FROM lists WHERE " + orAt("lists", "docs"):                                                   place,
		"SELECT n, iif(kept, 0, size) FROM copies WHERE " + atOrBelow("docs") + " AND state = 'whole' AND generation < ?5": append(place, 1),
		"UPDATE copies SET doubt = 1 WHERE " + atOrBelow("docs") + " AND state = 'whole'":                                  place,
		"UPDATE copies SET firm = 0 WHERE " + atOrBelow("docs") + " AND generation < ?5":                                   append(place, 1),
		"SELECT n, size, kept FROM lists WHERE connection = ? AND folder = ? AND name IN ('', ?) AND generation < ?":       {"c", "", "docs", 1},
		"SELECT max(generation) FROM lists WHERE connection = ? AND folder = ? AND name IN ('', ?) HAVING count(*) > 0":    {"c", "", "docs"},
	} {
		var plan []string
		if err := b.db.look(func(tx *transaction) error {
			return tx.each("EXPLAIN QUERY PLAN "+query, args, func(scan func(...any) error) error {
				var text string
				err := scan(new(any), new(any), new(any), &text)
				plan = append(plan, text)
				return err
			})
		}); err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		for _, line := range plan {
			// The root of a connection is all that it has. And SQLite merges two lists that are in order.
			isAll := strings.HasPrefix(line, "SCAN") || strings.Contains(line, "TEMP B-TREE") || strings.HasSuffix(line, "(connection=?)") && !strings.HasPrefix(line, "SEARCH f ")
			if isAll {
				t.Errorf("%s\n%s", query, strings.Join(plan, "\n"))
				break
			}
		}
	}
}

// What the server does not have any more is in no folder, has a list of its own, and can come back.
func TestAside(t *testing.T) {
	b := newBench(t)
	b.caught("docs/a", "first")
	b.caught("docs/b", "b")
	c := b.wantCopy("at first", "docs/a", "first")
	if err := b.Aside(c.N); err != nil {
		t.Fatal(err)
	}
	if err := b.Aside(c.N); !errors.Is(err, ErrGone) {
		t.Errorf("twice: %v", err)
	}
	b.again()
	b.wantNoCopy("aside", "docs/a")
	b.caught("docs/a", "second") // another file with this name
	second := b.wantCopy("of the next file", "docs/a", "second")
	all, err := b.Asides("c_nas")
	if err != nil || len(all) != 1 || all[0].N != c.N || all[0].At != nas("docs/a") || all[0].SHA256 != c.SHA256 {
		t.Errorf("aside are %+v: %v", all, err)
	}
	if got, err := b.text(c.N); err != nil || got != "first" {
		t.Errorf("it has %q: %v", got, err)
	}
	if err := b.Back(c.N); !errors.Is(err, ErrGone) {
		t.Errorf("back at a place that is taken: %v", err)
	}
	if freed, err := b.Free(wire.Location{}); err != nil || freed != int64(len("secondb")) {
		t.Errorf("one click frees %d: %v", freed, err)
	}
	if err := b.Back(c.N); err != nil {
		t.Errorf("back: %v", err)
	}
	b.wantNoCopy("before a list has shown it", "docs/a")
	b.saw("docs", "", list(file("docs/a", "first")))
	if back := b.wantCopy("after a list", "docs/a", "first"); back.IsFirm {
		t.Error("it is firm")
	}
	if err := b.Remove(c.N); err != nil {
		t.Error(err)
	}
	if got := b.files(); len(got) != 0 || second.N == 0 {
		t.Errorf("the files %v are left", got)
	}
	if is, err := b.Sums(nas("")); err != nil || is.Files+is.Aside != 0 {
		t.Errorf("%+v: %v", is, err)
	}
	if err := b.Keep([]wire.Location{nas("docs")}); err != nil {
		t.Fatal(err)
	}
	// What a person keeps stays until the new version is here, but not if nobody could tell the two apart.
	b.caught("docs/a", "first")
	b.step(Step{Came: came(file("docs/a", "the next"))})
	if c := b.wantCopy("before the next version is here", "docs/a", "first"); c.IsFirm {
		t.Error("the old version is firm")
	}
	b.caught("docs/a", "the next")
	b.step(Step{Came: came(file("docs/a", "the next"))})
	b.wantNoCopy("after another content with the same size and time", "docs/a")
	b.caught("docs/a", "first")
	b.step(Step{Came: came(folderEntry("docs/a"))})
	if all, err := b.Asides("c_nas"); err != nil || len(all) != 1 || b.Remove(all[0].N) != nil {
		t.Errorf("after a folder has its name, aside are %+v: %v", all, err)
	}
	// And what he deletes through us stays aside until he says something else.
	b.caught("docs/a", "kept")
	b.step(Step{Gone: []string{"docs"}})
	if all, err := b.Asides("c_nas"); err != nil || len(all) != 1 || b.here("docs/a") != "" {
		t.Errorf("aside are %+v: %v", all, err)
	}
	b.wantSum()
}
