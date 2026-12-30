//go:build unix

package engine

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The spool belongs to the engine. The queue may send its files, and that is all: under no name does anybody read, change or delete them.
func TestOnlyAnUploadTakesFromTheSpool(t *testing.T) {
	d := newDisk(t)
	ours := func(path string) wire.Location { return wire.Location{Connection: wire.SpoolID, Path: path} }
	target := at(d.home + "/docs/new.txt")
	upload := func(from, to wire.Location) error {
		_, err := d.files.Upload(t.Context(), queue.Upload{Item: "1", Source: from, Target: to}, nil)
		return err
	}
	if err := upload(ours("7"), target); err != nil {
		t.Errorf("the queue cannot send a file: %v", err)
	}
	for _, path := range []string{"", "database", "0", "07", "-7", "7/8", "../state.db", "7/../../state.db", "/7", "7/"} {
		if err := upload(ours(path), target); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("an upload of %q: %v", path, err)
		}
	}
	if err := upload(ours("7"), ours("7")); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("an upload into the spool: %v", err)
	}
	folder := spoolFolder(d.places[1])
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := upload(at(folder+"/7"), target); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("an upload by the path on the disk: %v", err)
	}
	seven, ctx := ours("7"), t.Context()
	things := []queue.Erased{{ID: "e", Name: "7"}}
	for name, call := range map[string]func() error{
		"List":       func() error { _, err := d.files.List(ctx, ours("")); return err },
		"MakeFolder": func() error { return d.files.MakeFolder(ctx, seven) },
		"Mark":       func() error { return d.files.Mark(ctx, queue.Upload{Target: seven}) },
		"Move from":  func() error { return d.files.Move(ctx, queue.Move{Connection: wire.SpoolID, From: "7", To: "8"}) },
		"Move, ask": func() error {
			return d.files.Move(ctx, queue.Move{Connection: wire.SpoolID, From: "7", To: "8", Ask: true})
		},
		"CanMove":     func() error { return d.files.CanMove(ctx, seven, wire.File) },
		"TrashFolder": func() error { _, err := d.files.TrashFolder(ctx, ours(""), "op"); return err },
		"Erase": func() error {
			return d.files.Erase(ctx, queue.Erase{Folder: ours(""), Things: things}, queue.Erasing{Ended: func(string, bool, error) {}})
		},
		"Stat":    func() error { _, err := d.files.Stat(ctx, seven); return err },
		"Look":    func() error { _, err := d.files.Look(ctx, seven); return err },
		"Folder":  func() error { _, err := d.files.Folder(ctx, ours("")); return err },
		"Has":     func() error { _, err := d.files.Has(ctx, seven); return err },
		"Commit":  func() error { return d.files.Commit(ctx, queue.Upload{Target: seven}, queue.Receipt{}) },
		"Discard": func() error { return d.files.Discard(ctx, queue.Upload{Target: seven}) },
		"Open":    func() error { _, _, err := d.files.Open(ctx, seven, wire.Entry{}, 0); return err },
		"Whole":   func() error { _, _, err := d.files.Whole(ctx, seven, 1); return err },
		"Space":   func() error { _, err := d.files.Space(ctx, ours("")); return err },
		"Replace": func() error {
			_, err := d.files.Replace(ctx, queue.Upload{Target: seven}, queue.Receipt{}, queue.Old{Place: "8"})
			return err
		},
	} {
		if err := call(); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// person is a program that saves, with the database and the spool of an engine.
type person struct {
	*testing.T
	db    *state.DB
	state string
	spool spool.Spool
}

func newPerson(t *testing.T) *person {
	p := &person{T: t, state: t.TempDir()}
	p.starts(0)
	return p
}

// starts is a new engine. It wants so many warnings.
func (p *person) starts(want int) []string {
	p.Helper()
	db, err := state.Open(p.state)
	if err != nil {
		p.Fatal(err)
	}
	p.db = db
	p.Cleanup(func() { db.Close() })
	var warnings []string
	if p.spool, warnings, err = openSpool(p.Context(), db, p.state); err != nil {
		p.Fatal(err)
	}
	if len(warnings) != want {
		p.Errorf("the start warns of %q", warnings)
	}
	return warnings
}

func (p *person) write(do func(tx *sql.Tx) error) {
	p.Helper()
	if err := p.db.Write(p.Context(), do); err != nil {
		p.Fatal(err)
	}
}

// writes is a program that opens a file and writes. It closes it, and the kernel lets go of it, if the caller says so.
func (p *person) writes(path, content string, isClosed, isGone bool) (c changes.Change) {
	p.Helper()
	p.write(func(tx *sql.Tx) (err error) {
		c, err = changes.Begin(tx, changes.New{Volume: "v_1", At: wire.Location{Connection: "c_nas", Path: path}, File: path, Empty: true})
		return err
	})
	f, err := p.spool.Make(c.Next)
	if err != nil {
		p.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Append([]byte(content)); err != nil {
		p.Fatal(err)
	}
	if !isClosed {
		return c
	}
	if err := f.Sync(); err != nil {
		p.Fatal(err)
	}
	now := time.Now()
	v := changes.Version{N: c.Next, Size: f.Size(), MTime: f.Time(), ClosedAt: &now}
	p.write(func(tx *sql.Tx) error { return changes.Closed(tx, c.N, v) })
	if isGone {
		p.write(func(tx *sql.Tx) error { _, err := changes.Whole(tx, c.N, v, now); return err })
	}
	return c
}

func (p *person) all() map[string]changes.Change {
	p.Helper()
	all := map[string]changes.Change{}
	p.write(func(tx *sql.Tx) error {
		rows, err := changes.All(tx)
		for _, c := range rows {
			all[c.At.Path] = c
		}
		return err
	})
	return all
}

func (p *person) content(n int64) string {
	f, err := p.spool.Open(n)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	text := make([]byte, f.Size())
	if _, err := f.ReadAt(text, 0); err != nil {
		return err.Error()
	}
	return string(text)
}

// Another engine finds what the last one has left: whole versions wait, the others are for the user, and nothing else stays.
func TestSpoolAfterACrash(t *testing.T) {
	p := newPerson(t)
	saved, closed := p.writes("saved", "all of it", true, true), p.writes("closed", "nearly", true, false)
	open := p.writes("open", "half", false, false)
	var never changes.Change
	p.write(func(tx *sql.Tx) (err error) { // the engine ends before it has made the file
		never, err = changes.Begin(tx, changes.New{At: wire.Location{Connection: "c_nas", Path: "never"}, Empty: true})
		if err == nil {
			_, err = changes.Reserve(tx) // and before a copy has its file
		}
		return err
	})
	set := time.Date(1999, 12, 31, 23, 59, 59, 5000, time.UTC) // the engine ends before the file has got the time
	p.write(func(tx *sql.Tx) error { return changes.SetTime(tx, saved.N, set) })
	if _, err := p.spool.Make(99); err != nil { // without a row, as after a crash between the end of a change and the deletion of its file
		t.Fatal(err)
	}
	p.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE sqlite_sequence SET seq = 99 WHERE name = 'versions'")
		return err
	})
	p.db.Close()
	p.starts(0)

	all := p.all()
	if is := all["saved"]; is.State != wire.ChangeSettling || p.content(is.Whole) != "all of it" {
		t.Errorf("the saved file is %+v with %q", is, p.content(is.Whole))
	}
	for c, want := range map[*changes.Change]string{&closed: "nearly", &open: "half"} {
		if is := all[c.At.Path]; is.State != wire.ChangeInterrupted || is.HasPlace() || p.content(is.Whole) != want {
			t.Errorf("%q is %+v with %q", c.At.Path, is, p.content(is.Whole))
		}
	}
	if len(all) != 3 || never.Next == 0 {
		t.Errorf("these are left: %v", all)
	}
	f, err := p.spool.Open(all["saved"].Whole)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Time().Equal(set) {
		t.Errorf("its time is %v, and the program has set %v", f.Time(), set)
	}
	f.Close()
	entries, err := os.ReadDir(spoolFolder(p.state))
	if err != nil || len(entries) != 4 { // with the name of the database
		t.Errorf("the spool has %v: %v", entries, err)
	}
}

// What a program was writing is in the list after the end of its engine. Then a failure of the power does not take it away any more. That is
// so too if the disk with the spool was missing at the first start after that.
func TestInterruptedFileStays(t *testing.T) {
	for name, isMissing := range map[string]bool{"at once": false, "after a start without its disk": true} {
		t.Run(name, func(t *testing.T) {
			p := newPerson(t)
			s := testspool.New()
			p.spool = s
			p.writes("open", "half", false, false)
			s.Crash(false)
			if isMissing {
				if _, err := settle(t.Context(), p.db, testspool.New(), false); err != nil {
					t.Fatal(err)
				}
			}
			for _, hasNoPower := range []bool{true, false} {
				if _, err := settle(t.Context(), p.db, s, true); err != nil {
					t.Fatal(err)
				}
				s.Crash(hasNoPower)
			}
			if is := p.all()["open"]; is.State != wire.ChangeInterrupted || p.content(is.Whole) != "half" {
				t.Errorf("it is %+v with %q", is, p.content(is.Whole))
			}
		})
	}
}

// A file that has disappeared, or that nobody can read, is said, and neither stops the engine.
func TestSpoolWithAMissingFile(t *testing.T) {
	p := newPerson(t)
	missing, dark := p.writes("missing", "x", true, true), p.writes("dark", "y", true, true)
	path := func(c changes.Change) string {
		return filepath.Join(spoolFolder(p.state), strconv.FormatInt(c.Next, 10))
	}
	if err := errors.Join(os.Remove(path(missing)), os.Chmod(path(dark), 0)); err != nil {
		t.Fatal(err)
	}
	p.db.Close()
	p.starts(0)
	all := p.all()
	if is := all["missing"]; is.State != wire.ChangeFailed || is.Error == nil || !strings.Contains(is.Error.Message, "not on this computer any more") {
		t.Errorf("the missing one is %+v", is)
	}
	if is := all["dark"]; is.Error != nil || is.State != wire.ChangeSettling {
		t.Errorf("the other one is still there, and it is %+v", is)
	}
	if err := os.Chmod(path(dark), 0o600); err != nil || p.content(dark.Next) != "y" {
		t.Errorf("then it has %q: %v", p.content(dark.Next), err)
	}
}

// The spool can be a link to another disk, and that can be missing at one start, with an empty folder in its place. Then the user reads
// what to do, and nothing is forgotten. As soon as the disk is back, everything goes on, also what a program was writing at a crash.
func TestSpoolOnAMissingDisk(t *testing.T) {
	p := newPerson(t)
	p.db.Close()
	disk := filepath.Join(t.TempDir(), "disk")
	here, away := spoolFolder(p.state), disk+".away"
	if err := errors.Join(os.Rename(here, disk), os.Symlink(disk, here)); err != nil {
		t.Fatal(err)
	}
	p.starts(0)
	p.writes("saved", "all of it", true, true)
	p.writes("open", "half", false, false)
	p.db.Close()

	if err := os.Rename(disk, away); err != nil {
		t.Fatal(err)
	}
	db, err := state.Open(p.state)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := openSpool(t.Context(), db, p.state); err == nil || !strings.Contains(err.Error(), "connect it") {
		t.Errorf("a link that leads nowhere: %v", err)
	}
	db.Close()

	if err := os.Mkdir(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	if warnings := p.starts(1); len(warnings) == 1 && !strings.Contains(warnings[0], "connect that one") {
		t.Errorf("the start warns of %q", warnings)
	}
	if is := p.all()["saved"]; is.State != wire.ChangeFailed || is.Error == nil || !strings.Contains(is.Error.Message, "disk") {
		t.Errorf("without the disk, it is %+v", is)
	}
	p.db.Close()
	p.starts(1) // nobody has to see the first warning
	p.writes("meanwhile", "new", true, true)
	p.db.Close()

	if err := errors.Join(os.RemoveAll(disk), os.Rename(away, disk)); err != nil {
		t.Fatal(err)
	}
	p.starts(0)
	all := p.all()
	if is := all["saved"]; is.State != wire.ChangeSettling || is.Error != nil || p.content(is.Whole) != "all of it" {
		t.Errorf("with the disk again, it is %+v with %q", is, p.content(is.Whole))
	}
	if is := all["open"]; is.State != wire.ChangeInterrupted || p.content(is.Whole) != "half" {
		t.Errorf("what was being written is %+v with %q", is, p.content(is.Whole))
	}
	if is := all["meanwhile"]; is.State != wire.ChangeFailed || is.Error == nil || !strings.Contains(is.Error.Message, "in the folder that the disk covers") {
		t.Errorf("what was saved without the disk is %+v", is)
	}
}

// Whatever is in the spool is sent in the name of the user. So nobody else can put something there.
func TestSpoolThatOthersCanChange(t *testing.T) {
	p := newPerson(t)
	folder := spoolFolder(p.state)
	saved := p.writes("saved", "mine", true, true)
	p.db.Close()
	above, err := filepath.EvalSymlinks(t.TempDir()) // as the error has it, and on macOS there is a link on the way
	real := filepath.Join(above, "spool")
	if err := errors.Join(err, os.Rename(folder, real), os.Symlink(real, folder), os.Chmod(real, 0o777)); err != nil {
		t.Fatal(err)
	}
	p.starts(0)
	if info, err := os.Stat(real); err != nil || info.Mode().Perm() != 0o700 || p.content(saved.Next) != "mine" {
		t.Errorf("a folder that was open to all has the mode %v, and the file %q: %v", info.Mode(), p.content(saved.Next), err)
	}
	p.db.Close()
	if err := os.Chmod(above, 0o777); err != nil {
		t.Fatal(err)
	}
	db, err := state.Open(p.state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err := openSpool(t.Context(), db, p.state); err == nil || !strings.Contains(err.Error(), above) || !strings.Contains(err.Error(), "belong only to you") {
		t.Errorf("in a place that everybody can change: %v", err)
	}

	// Others use that folder for something else, and need it as it is.
	shared := t.TempDir()
	if err := errors.Join(os.Remove(folder), os.Symlink(shared, folder), os.Chmod(shared, 0o755)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"photos", "1.jpg", "database.sqlite"} {
		if err := os.WriteFile(filepath.Join(shared, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := openSpool(t.Context(), db, p.state); err == nil || !strings.Contains(err.Error(), strconv.Quote(name)) {
			t.Errorf("in a folder with %s: %v", name, err)
		}
		if err := os.Remove(filepath.Join(shared, name)); err != nil {
			t.Error(err)
		}
	}
	if info, err := os.Stat(shared); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("that has the mode %v now: %v", info.Mode(), err)
	}
	// What an engine has moved aside there is no reason to refuse it.
	if err := os.Mkdir(filepath.Join(shared, "old-20260102-030405"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openSpool(t.Context(), db, p.state); err != nil {
		t.Errorf("in a folder with files that were moved aside: %v", err)
	}
}

// After a damage, or with an older database, there are files that nobody knows. They are kept, and a warning names them until somebody has
// deleted them. No number is given twice. That is so too if an administrator has made the folder on another disk, and nobody else can make
// one beside it.
func TestSpoolOfAnotherDatabase(t *testing.T) {
	database := func(p *person) string { return filepath.Join(p.state, "state.db") }
	for name, change := range map[string]func(p *person, old []byte){
		"damaged": func(p *person, _ []byte) {
			if err := os.WriteFile(database(p), []byte(strings.Repeat("no database ", 1000)), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"gone": func(p *person, _ []byte) {
			if err := os.Remove(database(p)); err != nil {
				t.Fatal(err)
			}
		},
		"older": func(p *person, old []byte) {
			if err := os.WriteFile(database(p), old, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPerson(t)
			p.writes("first", "one", true, true)
			p.db.Close()
			disk, here := t.TempDir(), spoolFolder(p.state)
			real := filepath.Join(disk, "spool")
			if err := errors.Join(os.Rename(here, real), os.Symlink(real, here), os.Chmod(disk, 0o500)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(disk, 0o700) })
			old, err := os.ReadFile(database(p))
			if err != nil {
				t.Fatal(err)
			}
			p.starts(0)
			lost := p.writes("second", "two", true, true)
			p.db.Close()
			change(p, old)
			if err := os.Chmod(real, 0o755); err != nil { // the user has looked into it with another program, or it was copied from another disk
				t.Fatal(err)
			}
			warnings := p.starts(1)
			folders, err := spool.Aside(spoolFolder(p.state))
			if err != nil || len(folders) != 1 || !strings.Contains(warnings[0], folders[0]) || !strings.Contains(warnings[0], "ends with the next start") {
				t.Fatalf("the warning %q is about %q: %v", warnings, folders, err)
			}
			if text, err := os.ReadFile(filepath.Join(folders[0], strconv.FormatInt(lost.Next, 10))); string(text) != "two" {
				t.Errorf("the file that nobody knows has %q: %v", text, err)
			}
			all := p.all()
			if first, ok := all["first"]; ok != (name == "older") || ok && p.content(first.Whole) != "one" {
				t.Errorf("the list has %v", all)
			}
			p.writes("third", "three", true, true)
			p.db.Close()
			p.starts(1)
			if is := p.all()["third"]; p.content(is.Whole) != "three" {
				t.Errorf("a new file has %q", p.content(is.Whole))
			}
			if err := os.RemoveAll(folders[0]); err != nil {
				t.Fatal(err)
			}
			p.db.Close()
			p.starts(0)
		})
	}
}

// A version goes from the spool to a server, with its content and its time, while a program has begun the next one.
func TestSendFromTheSpool(t *testing.T) {
	n := newShownNAS(t)
	s, _, err := openSpool(t.Context(), n.db, n.state)
	if err != nil {
		t.Fatal(err)
	}
	p := &person{T: t, db: n.db, state: n.state, spool: s}
	c := p.writes("docs/letter", strings.Repeat("Dear Ada, ", 50_000), true, false) // or the queue would send it too
	set := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	f, err := s.Open(c.Next)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := errors.Join(f.SetTime(set), f.Sync()); err != nil {
		t.Fatal(err)
	}
	next, err := s.Copy(t.Context(), c.Next+1, c.Next)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	size, at := f.Size(), time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC) // the row has a time that this disk did not take
	u := queue.Upload{Item: "one", Source: wire.Location{Connection: wire.SpoolID, Path: strconv.FormatInt(c.Next, 10)},
		Target: wire.Location{Connection: "c_nas", Path: c.At.Path}, Seen: wire.Entry{Size: &size, MTime: &at}}
	var once bool
	receipt, err := n.files.Upload(t.Context(), u, func(queue.Progress) {
		if !once {
			once = true
			_, _ = next.Append([]byte("and a new line"))
		}
	})
	if err == nil {
		err = n.files.Commit(t.Context(), u, receipt)
	}
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := n.server.ReadFile("/docs/letter"); text != p.content(c.Next) || int64(len(text)) != size {
		t.Errorf("the server has %d bytes, want %d", len(text), size)
	}
	if entry, err := transfer.New(n.runtime).Look(t.Context(), u.Target); err != nil || entry.MTime == nil || !entry.MTime.Equal(set) {
		t.Errorf("the server shows %+v: %v", entry, err)
	}
	if err := s.Delete(c.Next); err != nil {
		t.Error(err)
	}
	// Nobody finds the spool through the engine.
	if _, err := n.Files(t.Context(), wire.SpoolID, ""); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a list of it: %v", err)
	}
	if _, err := n.Transfers().Create(t.Context(), wire.NewTransfer{
		Sources: []wire.Source{{Location: wire.Location{Connection: wire.SpoolID, Path: "1"}}}, Target: &wire.Location{Connection: "c_nas", Path: "docs"},
	}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a transfer out of it: %v", err)
	}
	all, err := n.List()
	if err != nil || slices.ContainsFunc(all, func(c wire.Connection) bool { return c.ID == wire.SpoolID }) {
		t.Errorf("the list of connections has %v: %v", all, err)
	}
}

// An engine is killed at any moment while programs save. Whatever a program has seen succeed is there for the next one, whole.
func TestKilledWhileProgramsSave(t *testing.T) {
	if state := os.Getenv("FILEBRIDGE_TEST_SAVES"); state != "" {
		saveForever(t, state)
	}
	rounds := 8
	if testing.Short() {
		rounds = 3
	}
	stateDir := t.TempDir()
	saved := map[string]string{}
	random := rand.New(rand.NewPCG(1, 2))
	for range rounds {
		program := exec.Command(os.Args[0], "-test.run=^TestKilledWhileProgramsSave$")
		program.Env = append(os.Environ(), "FILEBRIDGE_TEST_SAVES="+stateDir)
		out, err := program.StdoutPipe()
		if err == nil {
			err = program.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(out)
		for n := 1 + random.IntN(30); n > 0 && lines.Scan(); n-- { // so it is at work, however slow this computer is
			note(t, saved, lines.Text())
		}
		time.Sleep(time.Duration(random.IntN(3000)) * time.Microsecond)
		_ = program.Process.Kill()
		for lines.Scan() { // what it has said before
			note(t, saved, lines.Text())
		}
		_ = program.Wait()

		p := &person{T: t, state: stateDir}
		p.starts(0)
		found := map[string]bool{}
		p.write(func(tx *sql.Tx) error {
			rows, err := changes.All(tx)
			for _, c := range rows {
				path := c.At.Path
				found[path] = found[path] || strings.HasPrefix(p.content(c.Whole), saved[path]) // the next version has more
			}
			return err
		})
		for path, want := range saved {
			if !found[path] {
				t.Errorf("%s with %q was saved and is lost", path, want)
			}
		}
		p.db.Close()
		if t.Failed() {
			return
		}
	}
	if len(saved) < rounds {
		t.Errorf("only %d files were saved", len(saved))
	}
}

func note(t *testing.T, saved map[string]string, line string) {
	t.Helper()
	if path, text, ok := strings.Cut(line, " "); ok && strings.HasPrefix(path, "file-") {
		saved[path] = text
	}
}

// saveForever is a program that saves new files, says each time that it has seen this succeed, and writes the next version of some.
func saveForever(t *testing.T, stateDir string) {
	p := &person{T: t, state: stateDir}
	db, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	p.db = db
	if p.spool, _, err = openSpool(t.Context(), db, stateDir); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		path := fmt.Sprintf("file-%d-%d", os.Getpid(), i)
		text := strings.Repeat(path+".", 1+i%2000) // of very different lengths
		c := p.writes(path, text, true, false)
		fmt.Println(path, text)
		if i%2 == 0 {
			continue // the kernel has not let go of it yet
		}
		now := time.Now()
		var b changes.Begun
		p.write(func(tx *sql.Tx) error {
			v, err := changes.VersionOf(tx, c.Next)
			if err != nil {
				return err
			}
			if _, err := changes.Whole(tx, c.N, v, now); err != nil {
				return err
			}
			b, err = changes.Next(tx, c.N, changes.Beginning{}, now)
			return err
		})
		f, err := p.spool.Copy(t.Context(), b.Version, b.From)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Append([]byte("more")); err != nil || f.Sync() != nil {
			t.Fatal(err)
		}
		v := changes.Version{N: b.Version, Size: f.Size(), MTime: f.Time(), ClosedAt: &now}
		var gone []int64
		p.write(func(tx *sql.Tx) (err error) { gone, err = changes.Whole(tx, c.N, v, now); return err })
		f.Close()
		for _, n := range gone {
			if err := p.spool.Delete(n); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Println(path, text+"more")
	}
}

// Somebody with a small home folder can put a link in the place of the spool. It works, and its real folder is as safe as the others.
func TestSpoolOnAnotherDisk(t *testing.T) {
	var other string
	n := newShownNAS(t, func(n *shownNAS) {
		other = filepath.Join(n.home, "large disk", "files")
		if err := errors.Join(os.MkdirAll(other, 0o700), os.Symlink(other, spoolFolder(n.state))); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Dir(other), 0o300); err != nil { // and only an administrator can list what is beside it
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(other), 0o700) })
	})
	s, _, err := openSpool(t.Context(), n.db, n.state)
	if err != nil {
		t.Fatal(err)
	}
	p := &person{T: t, db: n.db, state: n.state, spool: s}
	c := p.writes("docs/letter", "Dear Ada", true, false) // or the queue would send it too
	size := int64(8)
	number := strconv.FormatInt(c.Next, 10)
	u := queue.Upload{Item: "one", Source: wire.Location{Connection: wire.SpoolID, Path: number}, Target: wire.Location{Connection: "c_nas", Path: "docs/letter"},
		Seen: wire.Entry{Size: &size}}
	if _, err := n.files.Upload(t.Context(), u, func(queue.Progress) {}); err != nil {
		t.Errorf("the upload: %v", err)
	}
	if err := n.files.check(t.Context(), at(filepath.Join(other, number))); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a transfer in the real folder: %v", err)
	}
	if err := n.files.CanMove(t.Context(), at(filepath.Dir(other)), wire.Folder); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a move of the folder above it: %v", err)
	}
}
