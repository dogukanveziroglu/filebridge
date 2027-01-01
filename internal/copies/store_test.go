package copies

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// bench is a store in a folder of its own, and a connection with one generation.
type bench struct {
	*testing.T
	*Store
	cfg        Config
	generation int64
}

func isPlainForTests(at wire.Location) bool { return !strings.Contains(at.Path, "secret") }

func newBench(t *testing.T, change ...func(cfg *Config)) *bench {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "kept")
	id, isNew, err := Make(folder)
	if err != nil || !isNew {
		t.Fatalf("made %t: %v", isNew, err)
	}
	b := &bench{T: t, cfg: Config{Folder: folder, ID: id, IsPlain: isPlainForTests, Limits: Limits{Most: 1 << 30, Days: 30}, leave: 1, patience: time.Minute}, generation: 1}
	for _, change := range change {
		change(&b.cfg)
	}
	b.opens()
	t.Cleanup(func() { b.Store.Close() })
	return b
}

func (b *bench) opens() (warnings []string) {
	b.Helper()
	s, warnings, err := Open(b.cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Store = s
	return warnings
}

// again is the next engine.
func (b *bench) again() {
	b.Helper()
	if err := b.Close(); err != nil {
		b.Fatal(err)
	}
	if warnings := b.opens(); len(warnings) > 0 {
		b.Errorf("warnings: %q", warnings)
	}
}

// beforeChanges calls something before each change of the tables, and its error is that of the change.
func (b *bench) beforeChanges(do func() error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	b.db.before = do
}

func nas(path string) wire.Location { return wire.Location{Connection: "c_nas", Path: path} }

var savedAt = time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

// file is what a list says of a file whose content is a text. The time is another one for another text.
func file(path, content string) wire.Entry {
	_, name := split(path)
	size, at := int64(len(content)), savedAt
	for _, c := range []byte(content[:min(len(content), 100)]) {
		at = at.Add(time.Duration(c) * time.Second)
	}
	return wire.Entry{Name: name, Path: path, Kind: wire.File, Size: &size, MTime: &at}
}

func folderEntry(path string) wire.Entry {
	_, name := split(path)
	return wire.Entry{Name: name, Path: path, Kind: wire.Folder}
}

func list(entries ...wire.Entry) wire.Listing { return wire.Listing{Entries: entries, Complete: true} }

func (b *bench) saw(at, only string, l wire.Listing) {
	b.Helper()
	if err := b.Saw(nas(at), only, l, time.Now(), b.generation); err != nil {
		b.Errorf("the list of %q: %v", at, err)
	}
}

func (b *bench) wantList(when, at, only string, want wire.Listing) {
	b.Helper()
	got, _, ok := b.List(nas(at), only, b.generation)
	if !ok {
		b.Errorf("%s nothing is known of %q %q", when, at, only)
	} else if !reflect.DeepEqual(got, want) {
		b.Errorf("%s %q %q has %s, want %s", when, at, only, namesOf(got), namesOf(want))
	}
}

func (b *bench) wantNoList(when, at, only string) {
	b.Helper()
	if got, _, ok := b.List(nas(at), only, b.generation); ok {
		b.Errorf("%s %q %q has %s", when, at, only, namesOf(got))
	}
}

func namesOf(l wire.Listing) string {
	all := []string{}
	for _, e := range l.Entries {
		all = append(all, e.Name)
	}
	return "[" + strings.Join(all, " ") + "]"
}

// caught reads a file at the server, and returns when its copy is there or will never be.
func (b *bench) caught(path, content string) {
	b.Helper()
	b.reads(path, content, true)
}

func (b *bench) reads(path, content string, isFirm bool) *Catch {
	e, now := file(path, content), time.Now()
	first := Sight{e, now.Add(-3 * time.Second), now.Add(-3 * time.Second)}
	if !isFirm {
		first.Answered = now
	}
	c := b.Catch(Caught{At: nas(path), Listed: e, First: first, Now: e, From: now, Generation: b.generation})
	for off := 0; off < len(content); off += 100_000 {
		c.Add(int64(off), []byte(content[off:min(len(content), off+100_000)]))
	}
	to := time.Now()
	c.Whole(to, Sight{e, to, to})
	<-c.Over()
	return c
}

func (b *bench) wantCopy(when, path, content string) Copy {
	b.Helper()
	c, ok := b.Find(nas(path), b.generation)
	if !ok {
		b.Errorf("%s there is no copy of %q", when, path)
		return c
	}
	if got, err := b.text(c.N); err != nil || got != content {
		b.Errorf("%s the copy of %q has %.50q: %v", when, path, got, err)
	}
	sum := sha256.Sum256([]byte(content))
	if c.SHA256 != hex.EncodeToString(sum[:]) || c.Size != int64(len(content)) {
		b.Errorf("%s the copy of %q says that it has %d bytes with the hash %s", when, path, c.Size, c.SHA256)
	}
	return c
}

func (b *bench) text(n int64) (string, error) {
	r, err := b.Open(n, b.generation)
	if err != nil {
		return "", err
	}
	defer r.Close()
	all, err := io.ReadAll(io.NewSectionReader(r, 0, 1<<40))
	return string(all), err
}

func (b *bench) wantNoCopy(when, path string) {
	b.Helper()
	if c, ok := b.Find(nas(path), b.generation); ok {
		b.Errorf("%s there is a copy of %q: %+v", when, path, c)
	}
}

// files returns the numbers of the files on the disk.
func (b *bench) files() (all []string) {
	b.Helper()
	entries, err := os.ReadDir(b.cfg.Folder)
	if err != nil {
		b.Fatal(err)
	}
	for _, e := range entries {
		if strings.Trim(e.Name(), "0123456789") == "" {
			all = append(all, e.Name())
		}
	}
	return all
}

// rested waits until nothing happens behind everybody.
func (b *bench) rested() {
	b.Helper()
	for range 10_000 {
		b.mu.Lock()
		isResting := b.isResting
		b.mu.Unlock()
		if !isResting {
			break
		}
		time.Sleep(time.Millisecond)
	}
	b.wantSum()
}

// wantSum compares what memory counts with the tables.
func (b *bench) wantSum() {
	b.Helper()
	var sum int64
	b.writing.Lock()
	err := b.db.look(func(tx *transaction) error {
		_, err := tx.first("SELECT (SELECT coalesce(sum(size), 0) FROM copies WHERE NOT kept) + (SELECT coalesce(sum(size), 0) FROM lists WHERE NOT kept)", nil, &sum)
		return err
	})
	b.mu.Lock()
	got := b.sum
	b.mu.Unlock()
	b.writing.Unlock()
	if err != nil || got != sum {
		b.Errorf("memory counts %d bytes, and the tables %d: %v", got, sum, err)
	}
}

// What a server has said is there for the next engine, as it came.
func TestLists(t *testing.T) {
	b := newBench(t)
	next := "page 2"
	docs := wire.Listing{Entries: []wire.Entry{file("docs/a", "one"), folderEntry("docs/b"), {Name: "\xffc", Path: "docs/\xffc", PathB64: inBase64("docs/\xffc"), Kind: wire.File}},
		Warnings: []string{"careful"}, Next: &next, Lost: "two names", Unseen: true, FollowsLinks: true, NoLoops: true}
	b.saw("docs", "", docs)
	b.saw("", "", list(folderEntry("docs")))
	b.saw("home", "ada", wire.Listing{Entries: []wire.Entry{folderEntry("home/ada")}})
	b.saw("home", "bob", wire.Listing{})
	for _, when := range []string{"at once", "after a restart"} {
		b.wantList(when, "docs", "", docs)
		b.wantList(when, "", "", list(folderEntry("docs")))
		b.wantList(when, "home", "ada", wire.Listing{Entries: []wire.Entry{folderEntry("home/ada")}})
		b.wantList(when, "home", "bob", wire.Listing{})
		b.wantNoList(when, "home", "")
		b.wantNoList(when, "home", "eve")
		b.wantNoList(when, "docs/b", "")
		b.wantNoList(when, "docs", "a") // whoever wants to know a name asks for the list
		if _, _, ok := b.List(wire.Location{Connection: "c_other", Path: "docs"}, "", b.generation); ok {
			t.Errorf("%s another connection has it", when)
		}
		b.again()
	}
	b.saw("home", "", list(folderEntry("home/ada"), folderEntry("home/eve"))) // and now somebody may list it
	b.wantNoList("after a list", "home", "bob")
	b.wantList("after a list", "home", "", list(folderEntry("home/ada"), folderEntry("home/eve")))
}

// Of two requests, the one that began later counts, whichever is answered first. The clock on the wall says nothing.
func TestLateAnswers(t *testing.T) {
	b := newBench(t)
	first := time.Now()
	second := first.Add(time.Millisecond)
	old, now := list(file("a", "old")), list(file("a", "now"), file("b", "b"))
	see := func(began time.Time, l wire.Listing) {
		t.Helper()
		if err := b.Saw(nas(""), "", l, began, b.generation); err != nil {
			t.Error(err)
		}
	}
	see(second, now)
	see(first, old)
	b.wantList("after an old answer", "", "", now)
	see(second.Add(time.Millisecond), now) // the same once more
	see(second, old)
	b.wantList("after an old answer behind a new one that said the same", "", "", now)
	see(time.Now().Add(-time.Hour), old)
	b.wantList("after one from before the engine", "", "", now)
	before := time.Now()
	b.again()
	see(before, old)
	b.wantList("after an answer that was asked for before the restart", "", "", now)
	see(time.Now(), old) // whatever the clock says
	b.wantList("after a restart", "", "", old)
	// An answer about one name is newer than the list, and the next list knows more than that.
	if err := b.Saw(nas(""), "b", wire.Listing{Entries: []wire.Entry{file("b", "new")}}, time.Now(), b.generation); err != nil {
		t.Error(err)
	}
	b.wantList("after a look at one name", "", "", list(file("a", "old"), file("b", "new")))
	b.saw("", "", now)
	b.wantList("after the next list", "", "", now)
}

// Nobody has said that a place is plain, so nothing of it is there, whatever was there before.
func TestOnlyPlainPlaces(t *testing.T) {
	b := newBench(t)
	b.saw("secret", "", list(file("secret/a", "a")))
	b.saw("", "secret", wire.Listing{Entries: []wire.Entry{folderEntry("secret")}})
	b.caught("secret/a", "a")
	b.saw("docs", "", list(file("docs/a", "a")))
	b.caught("docs/a", "a")
	b.wantNoList("of a secret place", "secret", "")
	b.wantNoList("of a secret name", "", "secret")
	b.wantNoCopy("of a secret place", "secret/a")
	b.wantCopy("of a plain place", "docs/a", "a")
	if len(b.files()) != 1 {
		t.Errorf("the files %v", b.files())
	}
	for _, isPlain := range []func(wire.Location) bool{nil, func(at wire.Location) bool { return !isIn(at.Path, "docs") }} {
		b.cfg.IsPlain = isPlain
		b.again()
		b.wantNoList("of a place of which nobody says it", "docs", "")
		b.wantNoCopy("of a place of which nobody says it", "docs/a")
		if _, err := b.Open(1, b.generation); !errors.Is(err, ErrGone) {
			t.Errorf("opened: %v", err)
		}
		b.saw("docs", "", list())
		if c := b.Catch(Caught{At: nas("docs/a"), Listed: file("docs/a", "a"), Now: file("docs/a", "a"), From: time.Now(), Generation: 1}); c != nil {
			t.Error("a file of it is coming")
		}
	}
	b.cfg.IsPlain = isPlainForTests
	b.again()
	b.wantList("of a plain place once more", "docs", "", list(file("docs/a", "a"))) // and not the empty one
}

// A file that a program reads from its start is there for the next engine, and nobody can take half of one for it.
func TestCatch(t *testing.T) {
	b := newBench(t)
	large := strings.Repeat("0123456789abcdef", 100_000)
	b.caught("docs/a", "hello")
	b.caught("docs/large", large)
	b.caught("docs/empty", "")
	for _, when := range []string{"at once", "after a restart"} {
		c := b.wantCopy(when, "docs/a", "hello")
		if !c.IsFirm || !c.Matches(file("docs/a", "hello")) || c.At != nas("docs/a") || time.Since(c.Said) > time.Minute {
			t.Errorf("%s: %+v", when, c)
		}
		b.wantCopy(when, "docs/large", large)
		b.wantCopy(when, "docs/empty", "")
		if here := b.Here(nas("docs"), b.generation); len(here) != 3 || here["large"].Size != int64(len(large)) {
			t.Errorf("%s in the folder: %+v", when, here)
		}
		if here := b.Here(nas(""), b.generation); len(here) != 0 {
			t.Errorf("%s above it: %+v", when, here)
		}
		b.again()
	}
	b.caught("docs/a", "hello again") // a new version takes its place
	b.wantCopy("after the next version", "docs/a", "hello again")
	if c := b.reads("docs/b", "b", false); c == nil {
		t.Error("nobody has caught it")
	}
	if c := b.wantCopy("of a young version", "docs/b", "b"); c.IsFirm {
		t.Error("a version that was just saved is firm")
	}
	if got := b.files(); len(got) != 4 {
		t.Errorf("the files %v", got)
	}
	if is, err := b.Sums(nas("docs")); err != nil || is.Files != 4 || is.Bytes != int64(len(large)+len("hello again")+1) || is.CanGo != is.Bytes {
		t.Errorf("%+v: %v", is, err)
	}
	b.wantSum()
}

// What is not read from its start to its end, or what is another version by then, leaves nothing.
func TestCatchThatIsNotWhole(t *testing.T) {
	content := strings.Repeat("x", 3*firstPart)
	e := file("a", content)
	other := file("a", content)
	*other.MTime = other.MTime.Add(time.Second)
	for name, do := range map[string]func(c *Catch){
		"a gap":            func(c *Catch) { c.Add(0, []byte("xx")); c.Add(3, []byte(content[3:])) },
		"not its start":    func(c *Catch) { c.Add(1, []byte(content[1:])) },
		"too little":       func(c *Catch) { c.Add(0, []byte(content[1:])) },
		"too much":         func(c *Catch) { c.Add(0, []byte(content+"x")) },
		"nothing":          func(c *Catch) {},
		"given up":         func(c *Catch) { c.Add(0, []byte(content)); c.End() },
		"before its start": func(c *Catch) { c.Add(-1, []byte(content)) },
		"another version": func(c *Catch) {
			c.Add(0, []byte(content))
			c.Whole(time.Now(), Sight{other, time.Now(), time.Now()})
		},
		"a look before the last byte": func(c *Catch) {
			c.Add(0, []byte(content))
			c.Whole(time.Now(), Sight{e, time.Now().Add(-time.Second), time.Now()})
		},
		"deleted meanwhile": func(c *Catch) {
			c.Add(0, []byte(content))
			if err := c.store.Erase(nas("")); err != nil {
				panic(err)
			}
		},
		"refused meanwhile": func(c *Catch) {
			c.Add(0, []byte(content))
			if err := c.store.Forget(nas("")); err != nil {
				panic(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			now := time.Now()
			c := b.Catch(Caught{At: nas("a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
			do(c)
			c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
			<-c.Over()
			b.wantNoCopy("after that", "a")
			if got := b.files(); len(got) > 0 {
				t.Errorf("the files %v are left", got)
			}
			if b.coming != 0 || b.buffered != 0 || len(b.catches) != 0 || len(b.going) != 0 {
				t.Errorf("%d bytes are coming, %d in memory, for %d files", b.coming, b.buffered, len(b.catches))
			}
		})
	}
	t.Run("another content than the server says", func(t *testing.T) {
		b := newBench(t)
		for hash, isThere := range map[string]bool{"sha256:" + strings.Repeat("0", 64): false, "md5:0": true} {
			e, now := stamped(file("a", "text"), "", hash), time.Now()
			c := b.Catch(Caught{At: nas("a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
			c.Add(0, []byte("text"))
			c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
			<-c.Over()
			if _, ok := b.Find(nas("a"), 1); ok != isThere {
				t.Errorf("with the hash %s: %t", hash, ok)
			}
			if err := b.Erase(nas("")); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("twice the same part", func(t *testing.T) {
		b := newBench(t)
		now := time.Now()
		c := b.Catch(Caught{At: nas("a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
		c.Add(0, []byte(content[:firstPart+5]))
		c.Add(0, []byte(content[:firstPart]))
		c.Add(10, []byte(content[10:]))
		c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
		<-c.Over()
		b.wantCopy("after that", "a", content)
	})
	for name, change := range map[string]func(c *Caught){
		"no size":      func(c *Caught) { c.Now.Size, c.Listed.Size = nil, nil },
		"a folder":     func(c *Caught) { c.Now.Kind = wire.Folder },
		"too large":    func(c *Caught) { size := int64(1<<28 + 1); c.Now.Size = &size },
		"another name": func(c *Caught) { c.At = nas("b") },
	} {
		b := newBench(t)
		c := Caught{At: nas("a"), Listed: e, Now: e, From: time.Now(), Generation: 1}
		if change(&c); b.Catch(c) != nil {
			t.Errorf("%s: it is coming", name)
		}
	}
	var none *Catch
	none.Add(0, []byte("x"))
	none.Whole(time.Now(), Sight{})
	none.End()
	<-none.Over()
}

// A film on a slow line takes hours, and is there all the same. But not if everything at its place has ended meanwhile, however long ago.
func TestReadThatTakesHours(t *testing.T) {
	b := newBench(t)
	e := file("docs/film", "scene one, scene two")
	for _, isErased := range []bool{false, true} {
		now := time.Now()
		c := b.Catch(Caught{At: nas("docs/film"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
		c.Add(0, []byte("scene one, "))
		if isErased {
			if err := b.Erase(nas("docs")); err != nil {
				t.Fatal(err)
			}
		}
		c.of.From = c.of.From.Add(-3 * time.Hour)
		b.mu.Lock()
		b.opened = b.opened.Add(-4 * time.Hour)
		for i := range b.cuts {
			b.cuts[i].when = b.cuts[i].when.Add(-2 * time.Hour)
		}
		b.mu.Unlock()
		b.cutsAt(nas("elsewhere"))()
		c.Add(11, []byte("scene two"))
		c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
		<-c.Over()
		if _, ok := b.Find(nas("docs/film"), 1); ok == isErased {
			t.Errorf("it is there: %t, and its place was erased: %t", ok, isErased)
		}
	}
	if len(b.arriving) != 0 {
		t.Errorf("%d files are still coming", len(b.arriving))
	}
}

// Two programs read a file, and it changes in between. The version at which somebody has looked last stays, whichever is done first.
func TestReadsThatEndInAnotherOrder(t *testing.T) {
	b := newBench(t)
	begins := func(content string) *Catch {
		e, now := file("a", content), time.Now()
		c := b.Catch(Caught{At: nas("a"), Listed: e, First: Sight{e, now, now}, Now: e, From: now, Generation: 1})
		c.Add(0, []byte(content))
		return c
	}
	ends := func(c *Catch, looked time.Time) {
		c.Whole(looked, Sight{c.of.Now, looked, looked})
		<-c.Over()
	}
	old, now := begins("old"), begins("now")
	first := time.Now()
	ends(now, time.Now())
	ends(old, first)
	b.wantCopy("after the old one", "a", "now")
	ends(begins("next"), time.Now())
	b.wantCopy("after the next one", "a", "next")
	if got := b.files(); len(got) != 1 {
		t.Errorf("the files %v", got)
	}
}

// The bytes of a stream that only looks at a file are never written down.
func TestLookAtManyFiles(t *testing.T) {
	b := newBench(t)
	size := int64(10 << 20)
	e := timed(size, savedAt)
	for range 1000 {
		c := b.Catch(Caught{At: nas("a"), Listed: e, Now: e, From: time.Now(), Generation: 1})
		c.Add(0, make([]byte, 4096))
		c.End()
		<-c.Over()
	}
	if b.last != 0 || len(b.files()) > 0 || b.buffered != 0 {
		t.Errorf("%d files were made", b.last)
	}
}

// A version of the spool comes as it was sent, or not at all.
func TestTake(t *testing.T) {
	b := newBench(t)
	from := testspool.New()
	content := strings.Repeat("saved ", 300_000)
	f, err := from.Make(7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Append([]byte(content)); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	sent := Sent{At: nas("docs/a"), Now: file("docs/a", content), Asked: time.Now(), SHA256: hex.EncodeToString(sum[:]), Generation: 1}
	if err := b.Take(context.Background(), f, sent); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := from.Delete(7); err != nil {
		t.Fatal(err)
	}
	if c := b.wantCopy("after the upload", "docs/a", content); c.IsFirm {
		t.Error("it is firm, although somebody else can have replaced it in the same second")
	}
	b.caught("docs/a", content)
	firm := b.wantCopy("after a read", "docs/a", content)
	if !firm.IsFirm {
		t.Error("it is not firm after a read")
	}
	if f, err = from.Make(8); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Append([]byte(content)); err != nil {
		t.Fatal(err)
	}
	sent.Asked = time.Now()
	if err := b.Take(context.Background(), f, sent); err != nil {
		t.Error(err)
	}
	if c := b.wantCopy("after the same once more", "docs/a", content); c.N != firm.N || !c.IsFirm {
		t.Errorf("the firm one has gone for one that is not: %+v", c)
	}
	for name, change := range map[string]func(s *Sent){
		"another content":       func(s *Sent) { s.SHA256 = strings.Repeat("0", 64) },
		"no hash":               func(s *Sent) { s.SHA256 = "" },
		"another size":          func(s *Sent) { s.Now = file("docs/b", "short") },
		"a secret place":        func(s *Sent) { s.At, s.Now = nas("secret/b"), file("secret/b", content) },
		"another name":          func(s *Sent) { s.Now.Name = "c" },
		"before something else": func(s *Sent) { s.Asked = time.Now().Add(-time.Hour) },
	} {
		s := sent
		s.At, s.Now, s.Asked = nas("docs/b"), file("docs/b", content), time.Now()
		if change(&s); !errors.Is(b.Take(context.Background(), f, s), ErrNotKept) {
			t.Errorf("%s: it was taken", name)
		}
		b.wantNoCopy(name, "docs/b")
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	sent.At, sent.Now = nas("docs/b"), file("docs/b", content)
	if err := b.Take(ended, f, sent); !errors.Is(err, context.Canceled) {
		t.Errorf("nobody waits for it any more: %v", err)
	}
	if got := b.files(); len(got) != 1 || b.coming != 0 {
		t.Errorf("the files %v, and %d bytes are coming", got, b.coming)
	}
	b.wantSum()
}

// A disk that has changed something says nothing of that. Nobody gets a byte of such a part, and the copy goes.
func TestChangedOnTheDisk(t *testing.T) {
	content := strings.Repeat("0123456789abcdef", 20_000)
	for name, change := range map[string]func(p []byte) []byte{
		"a byte":     func(p []byte) []byte { p[part+5]++; return p },
		"the last":   func(p []byte) []byte { p[len(p)-1]++; return p },
		"shorter":    func(p []byte) []byte { return p[:len(p)-1] },
		"longer":     func(p []byte) []byte { return append(p, 'x') },
		"empty":      func(p []byte) []byte { return nil },
		"gone":       nil,
		"two places": func(p []byte) []byte { copy(p[:part], p[part:2*part]); p[0]++; return p },
	} {
		for _, isOpen := range []bool{false, true} {
			b := newBench(t)
			b.caught("a", content)
			c := b.wantCopy("at first", "a", content)
			path := filepath.Join(b.cfg.Folder, b.files()[0])
			var r *Reader
			var err error
			if isOpen {
				if r, err = b.Open(c.N, b.generation); err != nil {
					t.Fatal(err)
				}
			}
			p, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if change == nil {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, change(p), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !isOpen {
				if r, err = b.Open(c.N, b.generation); err != nil {
					if !errors.Is(err, ErrGone) {
						t.Errorf("%s: %v", name, err)
					}
				}
			}
			if r != nil {
				got := make([]byte, len(content))
				for off := 0; off < len(content); off += 10_000 {
					p := got[off:min(len(got), off+10_000)]
					n, err := r.ReadAt(p, int64(off))
					if !bytes.Equal(p[:n], []byte(content[off:off+n])) || n < len(p) && !errors.Is(err, ErrGone) {
						t.Errorf("%s (open %t): other bytes at %d: %v", name, isOpen, off, err)
					}
				}
				r.Close()
			}
			if isOpen && change == nil {
				continue // whoever has it open has all that he should have
			}
			b.Close()
			b.opens()
			if name == "longer" { // only the next engine sees that
				if _, err := b.Open(c.N, b.generation); !errors.Is(err, ErrGone) {
					t.Errorf("%s: %v", name, err)
				}
				b.Close()
				b.opens()
			}
			if c, ok := b.Find(nas("a"), b.generation); ok {
				t.Errorf("%s (open %t): it is still there: %+v", name, isOpen, c)
			}
			if got := b.files(); len(got) > 0 {
				t.Errorf("%s (open %t): the files %v", name, isOpen, got)
			}
		}
	}
}

// Every part of a file can be read, however somebody asks for it.
func TestReadParts(t *testing.T) {
	b := newBench(t)
	content := make([]byte, 3*part+1234)
	for i := range content {
		content[i] = byte(i * 7 >> 3)
	}
	b.caught("a", string(content))
	r, err := b.Open(b.wantCopy("at first", "a", string(content)).N, b.generation)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, off := range []int{0, 1, part - 1, part, part + 1, 2*part - 10, 3 * part, 3*part + 1233, len(content), len(content) + 5} {
		for _, length := range []int{0, 1, 4096, part - 1, part, part + 1, 2 * part, len(content), len(content) + 1} {
			p := make([]byte, length)
			n, err := r.ReadAt(p, int64(off))
			want := content[min(off, len(content)):min(off+length, len(content))]
			if !bytes.Equal(p[:n], want) || (err == io.EOF) != (len(want) < length) || err != nil && err != io.EOF {
				t.Errorf("%d bytes at %d: got %d, want %d: %v", length, off, n, len(want), err)
			}
		}
	}
	if _, err := r.ReadAt(make([]byte, 1), -1); err == nil {
		t.Error("something is before the start")
	}
}

// Two programs read a copy that is thrown away. They read on, its room is there when both have closed it, and nobody else gets it.
func TestReadersOfACopyThatGoes(t *testing.T) {
	b := newBench(t)
	content := strings.Repeat("film ", 100_000)
	b.caught("a", content)
	n := b.wantCopy("at first", "a", content).N
	one, err := b.Open(n, 1)
	if err != nil {
		t.Fatal(err)
	}
	two, err := b.Open(n, 1)
	if err != nil {
		t.Fatal(err)
	}
	if freed := b.evicts(1<<40, false); freed > 1000 { // the lists
		t.Errorf("%d bytes have gone to make room, although it is open", freed)
	}
	if freed, err := b.Free(wire.Location{}); err != nil || freed != int64(len(content)) {
		t.Errorf("freed %d: %v", freed, err)
	}
	b.wantNoCopy("after that", "a")
	if _, err := b.Open(n, 1); !errors.Is(err, ErrGone) {
		t.Errorf("opened once more: %v", err)
	}
	for _, r := range []*Reader{one, two} {
		got := make([]byte, len(content))
		if n, err := r.ReadAt(got, 0); n != len(got) || err != nil || string(got) != content {
			t.Errorf("read %d bytes: %v", n, err)
		}
		if err := errors.Join(r.Close(), r.Close()); err != nil {
			t.Error(err)
		}
	}
	if len(b.holds) != 0 || b.sum != 0 || b.files() != nil {
		t.Errorf("%v are held, %d bytes count, and %v is there", b.holds, b.sum, b.files())
	}
	// A new version comes while somebody reads the old one.
	b.caught("a", "old")
	r, err := b.Open(b.wantCopy("before the new one", "a", "old").N, 1)
	if err != nil {
		t.Fatal(err)
	}
	b.caught("a", "new one")
	b.wantCopy("after it", "a", "new one")
	if got, err := io.ReadAll(io.NewSectionReader(r, 0, 100)); err != nil || string(got) != "old" {
		t.Errorf("whoever reads the old one has %q: %v", got, err)
	}
	b.Close()
	if got, err := io.ReadAll(io.NewSectionReader(r, 0, 100)); err != nil || string(got) != "old" {
		t.Errorf("after the end of the store he has %q: %v", got, err)
	}
	r.Close()
}

// Nobody has chosen anything, so there is no folder, no database and no goroutine. And a store leaves none behind.
func TestNothingIsLeft(t *testing.T) {
	before := runtime.NumGoroutine()
	b := newBench(t)
	b.saw("", "", list(file("a", "a")))
	b.caught("a", "a")
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if runtime.NumGoroutine() <= before {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if now := runtime.NumGoroutine(); now > before {
		t.Errorf("%d goroutines, and %d before", now, before)
	}
	b.wantNoList("after the end", "", "")
	b.wantNoCopy("after the end", "a")
	if err := b.Saw(nas(""), "", list(), time.Now(), 1); err == nil {
		t.Error("a list was stored after the end")
	}
	if c := b.Catch(Caught{At: nas("a"), Listed: file("a", "a"), Now: file("a", "a"), From: time.Now()}); c != nil {
		t.Error("a file is coming after the end")
	}
	if err := b.Close(); err != nil {
		t.Errorf("the second end: %v", err)
	}
	entries, err := os.ReadDir(b.cfg.Folder)
	if err != nil {
		t.Fatal(err)
	}
	left := []string{}
	for _, e := range entries {
		left = append(left, e.Name())
		if info, err := e.Info(); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s has the mode %v: %v", e.Name(), info.Mode(), err)
		}
	}
	if want := []string{"1", tagName, databaseName, lockName, "database"}; !slices.Equal(slices.Sorted(slices.Values(left)), slices.Sorted(slices.Values(want))) {
		t.Errorf("in the folder are %v, want %v", left, want)
	}
	if info, err := os.Stat(b.cfg.Folder); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("the folder has the mode %v: %v", info.Mode(), err)
	}
}
