package copies

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
)

func entriesOf(t *testing.T, folder string) (all []string) {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		all = append(all, e.Name())
	}
	return all
}

// A store is made once, in a folder of its own, and never by itself in the place of one that is missing.
func TestMake(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "kept")
	id, isNew, err := Make(folder)
	if err != nil || !isNew || len(id) != 32 {
		t.Fatalf("made %q (%t): %v", id, isNew, err)
	}
	if again, isNew, err := Make(folder); again != id || isNew || err != nil {
		t.Errorf("made %q once more (%t): %v", again, isNew, err)
	}
	if text, err := os.ReadFile(filepath.Join(folder, tagName)); err != nil || !strings.HasPrefix(string(text), "Signature: 8a477f597d28d172789f06886806bc55\n") {
		t.Errorf("the mark for backups is %q: %v", text, err)
	}
	if _, _, err := Make(filepath.Join(folder, "missing", "kept")); err == nil {
		t.Error("the folder above it was made too, although its disk can be missing")
	}
	other := withFile(t, "letter.odt")
	if _, _, err := Make(other); !errors.Is(err, ErrTaken) || !slices.Equal(entriesOf(t, other), []string{"letter.odt"}) {
		t.Errorf("a folder with something else in it: %v, and then it has %v", err, entriesOf(t, other))
	}
	if _, isNew, err := Make(withFile(t, ".DS_Store")); err != nil || !isNew {
		t.Errorf("a folder that somebody has just made in the Finder: %v", err)
	}
	if runtime.GOOS != "windows" {
		open := filepath.Join(t.TempDir(), "open")
		if err := errors.Join(os.Mkdir(open, 0o777), os.Chmod(open, 0o777)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Make(open); err != nil {
			t.Error(err)
		}
		if info, err := os.Stat(open); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("others can still look into it: %v, %v", info.Mode(), err)
		}
	}
	// An engine can have ended at any moment of this. The next one makes it anew.
	for _, left := range [][]string{{}, {lockName}, {lockName, tagName, databaseName}, {lockName, tagName, databaseName, databaseName + "-wal", "database.new"}} {
		folder := filepath.Join(t.TempDir(), "kept")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range left {
			if err := os.WriteFile(filepath.Join(folder, name), []byte("half"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		id, isNew, err := Make(folder)
		if err != nil || !isNew {
			t.Errorf("after %v: %v", left, err)
			continue
		}
		s, warnings, err := Open(Config{Folder: folder, ID: id})
		if err != nil || len(warnings) > 0 {
			t.Errorf("after %v: %q, %v", left, warnings, err)
			continue
		}
		s.Close()
	}
}

func withFile(t *testing.T, name string) (folder string) {
	t.Helper()
	folder = t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return folder
}

// If the folder is missing, or an empty one or another store is in its place, nothing is made and nothing is changed.
func TestStoreThatIsNotThere(t *testing.T) {
	b := newBench(t)
	b.caught("a", "a")
	b.Close()
	folder, away := b.cfg.Folder, filepath.Join(t.TempDir(), "disk")
	if err := os.Rename(folder, away); err != nil {
		t.Fatal(err)
	}
	wantNotThere := func(when string) {
		t.Helper()
		if s, _, err := Open(b.cfg); !errors.Is(err, ErrNotThere) || s != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	wantNotThere("without the folder")
	if _, err := os.Stat(folder); err == nil {
		t.Error("it was made")
	}
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	wantNotThere("with an empty folder")
	if got := entriesOf(t, folder); len(got) > 0 {
		t.Errorf("in the empty folder are %v", got)
	}
	if info, err := os.Stat(folder); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Errorf("it has another mode: %v, %v", info.Mode(), err)
	}
	if _, _, err := Make(folder); err != nil {
		t.Fatal(err)
	}
	before := entriesOf(t, folder)
	wantNotThere("with another store")
	if got := entriesOf(t, folder); !slices.Equal(got, before) {
		t.Errorf("the other store has %v, and %v before", got, before)
	}
	b.cfg.Folder = away
	b.opens()
	b.wantCopy("when the disk is back", "a", "a")
	if runtime.GOOS == "windows" {
		return
	}
	// The disk is pulled out while the store is open, and an empty folder is below it. What is open there can still be used for a while.
	gone := away + "-gone"
	if err := errors.Join(os.Rename(away, gone), os.Mkdir(away, 0o700)); err != nil {
		t.Fatal(err)
	}
	b.caught("b", sizedText(firstPart+1))
	b.caught("c", "small")
	if got := entriesOf(t, away); len(got) > 0 {
		t.Errorf("below the place of the disk are %v", got)
	}
	if !errors.Is(b.Problem(), ErrNotThere) {
		t.Errorf("the problem is %v", b.Problem())
	}
}

// Two engines never have one store at the same time.
func TestSecondEngine(t *testing.T) {
	b := newBench(t)
	b.saw("", "", list(file("a", "a")))
	if _, _, err := Open(b.cfg); !errors.Is(err, ErrInUse) {
		t.Errorf("opened twice: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(b.cfg.Folder, link); err == nil {
		cfg := b.cfg
		cfg.Folder = link
		if _, _, err := Open(cfg); !errors.Is(err, ErrInUse) {
			t.Errorf("opened twice by a link: %v", err)
		}
	}
	b.wantList("after that", "", "", list(file("a", "a")))
	b.again()
	b.wantList("for the next one", "", "", list(file("a", "a")))
}

// A database that is damaged, missing or of another store is set aside with all files. Nobody deletes anything on a guess, and the warning stays until somebody has looked.
func TestDamagedDatabase(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string){
		"missing": func(t *testing.T, path string) { os.Remove(path) },
		"empty":   func(t *testing.T, path string) { os.Truncate(path, 0) },
		"cut": func(t *testing.T, path string) {
			info, _ := os.Stat(path)
			os.Truncate(path, info.Size()/2)
		},
		"no database": func(t *testing.T, path string) {
			os.WriteFile(path, []byte(strings.Repeat("no database ", 1000)), 0o600)
		},
		"a page": func(t *testing.T, path string) {
			p, _ := os.ReadFile(path)
			for i := range p {
				if i >= 4096 && i%4096 < 200 {
					p[i] = 0xff
				}
			}
			os.WriteFile(path, p, 0o600)
		},
		"found while it was open": func(t *testing.T, path string) { os.WriteFile(path+damagedMark, nil, 0o600) },
		"of another store": func(t *testing.T, path string) {
			other := filepath.Join(t.TempDir(), "kept")
			if _, _, err := Make(other); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(other, databaseName), path); err != nil {
				t.Fatal(err)
			}
		},
		"without one of its tables": func(t *testing.T, path string) {
			d := openDatabase(path)
			if _, err := d.write.Exec("DROP TABLE facts"); err != nil {
				t.Fatal(err)
			}
			d.close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			for i := range 200 {
				b.saw(fmt.Sprint("docs/", i), "", list(file(fmt.Sprintf("docs/%d/a", i), "a")))
			}
			b.caught("a", "the only one")
			b.Close()
			damage(t, b.database())
			warnings := b.opens()
			if len(warnings) == 0 {
				t.Error("nobody is told")
			}
			b.wantNoCopy("after that", "a")
			b.wantNoList("after that", "docs/1", "")
			aside, err := spool.Aside(b.cfg.Folder)
			if err != nil || len(aside) != 1 {
				t.Fatalf("aside are %v: %v", aside, err)
			}
			if text, err := os.ReadFile(filepath.Join(aside[0], "1")); err != nil || string(text) != "the only one" {
				t.Errorf("the file has %q: %v", text, err)
			}
			b.caught("a", "new")
			b.Close()
			if again := b.opens(); len(again) != len(warnings) {
				t.Errorf("at the next start: %q, and before %q", again, warnings)
			}
			b.wantCopy("of the new store", "a", "new")
		})
	}
}

// What a newer version has written stays as it is, and is not used.
func TestNewerStore(t *testing.T) {
	b := newBench(t)
	b.caught("a", "a")
	b.Close()
	d := openDatabase(b.database())
	if _, err := d.write.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	d.close()
	before := entriesOf(t, b.cfg.Folder)
	if _, _, err := Open(b.cfg); !errors.Is(err, ErrNewer) {
		t.Errorf("opened: %v", err)
	}
	if got := entriesOf(t, b.cfg.Folder); !slices.Equal(got, before) {
		t.Errorf("the folder has %v, and %v before", got, before)
	}
}

// A record that cannot be read is no answer, and never an empty list. The next list puts it right.
func TestDamagedRecords(t *testing.T) {
	b := newBench(t)
	change := func(query string) {
		t.Helper()
		if err := b.db.change(func(tx *transaction) error { _, err := tx.exec(query); return err }); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{
		"UPDATE records SET record = substr(record, 1, length(record) - 1)", "UPDATE records SET record = x''", "UPDATE records SET record = CAST(x'02' || substr(record, 2) AS BLOB)",
		"UPDATE records SET record = (SELECT record FROM records ORDER BY n DESC LIMIT 1)", "DELETE FROM records", "UPDATE lists SET print = x'00'",
	} {
		b.saw("docs", "", list(file("docs/a", "a"), file("docs/b", "b")))
		b.saw("other", "", list(file("other/x", "x")))
		change(query)
		b.wantNoList("after "+query, "docs", "")
		change("DELETE FROM lists")
		change("DELETE FROM records")
	}
	for _, query := range []string{
		"UPDATE copies SET version = substr(version, 1, length(version) - 1)", "UPDATE copies SET version = (SELECT version FROM copies WHERE name = 'b')", "UPDATE copies SET size = size + 1",
		"UPDATE sums SET sums = (SELECT sums FROM sums JOIN copies USING (n) WHERE name = 'b')", "UPDATE sums SET sums = x''", "DELETE FROM sums",
	} {
		b.caught("docs/a", "a")
		b.caught("docs/b", "b")
		change(query + " WHERE n = (SELECT n FROM copies WHERE name = 'a')")
		c, ok := b.Find(nas("docs/a"), b.generation)
		if ok {
			if got, err := b.text(c.N); err == nil || got != "" {
				t.Errorf("after %s, the copy has %q", query, got)
			}
		}
		b.wantCopy("after "+query, "docs/b", "b")
		b.Close()
		b.opens()
	}
}

// The disk stands still. Whoever asks first waits for a moment, all others not at all, and when it goes on, the store does too.
func TestDiskThatStandsStill(t *testing.T) {
	b := newBench(t, func(cfg *Config) { cfg.patience = time.Second })
	b.saw("docs", "", list(file("docs/a", "a")))
	b.caught("docs/a", "a")
	on := make(chan struct{})
	b.beforeChanges(func() error { <-on; return nil })
	began := time.Now()
	if err := b.Saw(nas("docs"), "", list(file("docs/b", "b")), time.Now(), 1); !errors.Is(err, ErrSlow) || time.Since(began) > 30*time.Second {
		t.Errorf("after %v: %v", time.Since(began), err)
	}
	began = time.Now()
	for range 100 {
		b.wantNoList("while it stands still", "docs", "")
		b.wantNoCopy("while it stands still", "docs/a")
		if _, err := b.Open(1, 1); err == nil {
			t.Error("opened")
		}
		b.Frees(1)
	}
	if took := time.Since(began); took > 30*time.Second { // each of the 400 calls would have waited for a second
		t.Errorf("the next hundred have waited %v", took)
	}
	if !errors.Is(b.Problem(), ErrSlow) {
		t.Errorf("the problem is %v", b.Problem())
	}
	close(on)
	for range 1000 {
		if b.Problem() == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	b.wantCopy("when it goes on", "docs/a", "a")
	b.wantList("when it goes on, because that was the last answer", "docs", "", list(file("docs/b", "b")))
	b.saw("docs", "", list(file("docs/c", "c")))
	b.wantList("after the next list", "docs", "", list(file("docs/c", "c")))
}

// A file that comes does not make the program wait either, whatever the disk does.
func TestSlowDiskWhileAFileComes(t *testing.T) {
	on := make(chan struct{})
	b := newBench(t, func(cfg *Config) {
		cfg.files = func(cfg spool.Config) (spool.Spool, string, error) {
			s, aside, err := spool.Open(cfg)
			return &slowSpool{s, on}, aside, err
		}
	})
	size := int64(2 * mostWaiting)
	e := timed(size, savedAt)
	c := b.Catch(Caught{At: nas("a"), Listed: e, Now: e, From: time.Now(), Generation: 1})
	began := time.Now()
	for off := int64(0); off < size; off += 64 << 10 {
		c.Add(off, make([]byte, min(64<<10, size-off)))
	}
	c.Whole(time.Now(), Sight{e, time.Now(), time.Now()})
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("the program has waited %v", took)
	}
	close(on)
	<-c.Over()
	b.wantNoCopy("after that", "a")
	if b.buffered != 0 || b.coming != 0 || len(b.files()) > 0 {
		t.Errorf("%d bytes are in memory, %d are coming, and there are %v", b.buffered, b.coming, b.files())
	}
}

type slowSpool struct {
	spool.Spool
	on chan struct{}
}

func (s *slowSpool) Make(n int64) (spool.File, error) { <-s.on; return s.Spool.Make(n) }
