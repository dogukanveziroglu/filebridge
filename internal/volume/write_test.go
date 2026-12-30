package volume

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// writeBench is a volume in which programs can write, with a server in memory and a queue that sends only when a test says so.
type writeBench struct {
	*coreBench
	*writeSteps
	Writable
	started time.Time
}

func newWriteBench(t *testing.T) *writeBench {
	t.Helper()
	b := &writeBench{coreBench: newCoreBench(t, "")}
	b.writeSteps = newWriteSteps(t, b.coreServer)
	b.Writable = b.volume("")
	b.coreBench.View = b.Writable
	b.started = time.Now()
	time.Sleep(time.Minute) // so programs are younger than the engine
	t.Cleanup(func() {      // before the database is closed
		b.common.Close()
		time.Sleep(2 * time.Second)
		if n := b.spool.Opened(); n != 0 && !t.Failed() {
			t.Errorf("%d files of the spool are still open", n)
		}
	})
	return b
}

// volume is another volume with a folder of the same server.
func (b *writeBench) volume(path string) Writable {
	return NewWritable(b.common, b.writing(), "v_1", wire.Location{Connection: "c_1", Path: path}, func(name string) string { return name }, func(string) {})
}

// program is one that was started a moment ago.
func program(n int) Program {
	return Program{PID: n, Start: time.Now().Truncate(time.Minute).Add(-30 * time.Second)}
}

func (b *writeBench) folder(path string) Node {
	b.coreBench.Helper()
	if path == "" {
		return b.Writable.Root()
	}
	return b.mustFind(path)
}

// opens opens a file as the kernel does it: it looks for the name, and once more after changed.
func (b *writeBench) opens(by Program, path string, how Access) (File, error) {
	return b.opensIn(b.Writable, by, path, how)
}

// opensIn is opens through any volume.
func (b *writeBench) opensIn(w Writable, by Program, path string, how Access) (File, error) {
	for try := 0; ; try++ {
		folder, name, err := b.folderIn(w, path)
		if err != nil {
			return nil, err
		}
		n, err := w.Look(b.Context(), folder, name)
		if isCode(err, wire.CodePathNotFound) && how.Write {
			f, err := w.Create(b.Context(), folder, name, how, by)
			if isCode(err, wire.CodeChanged) && try == 0 {
				continue
			}
			return f, err
		}
		var f File
		if err == nil {
			f, err = w.OpenFor(b.Context(), n, how, by)
		}
		if isCode(err, wire.CodeChanged) && try == 0 {
			continue
		}
		return f, err
	}
}

// folderIn returns the folder of a path in a volume, and the name in it.
func (b *writeBench) folderIn(w Writable, path string) (folder Node, name string, err error) {
	above, name := split(path)
	folder = w.Root()
	for next := range strings.SplitSeq(above, "/") {
		if above == "" || err != nil {
			break
		}
		folder, err = w.Look(b.Context(), folder, next)
	}
	return folder, name, err
}

func (b *writeBench) mustOpen(by Program, path string, how Access) File {
	b.coreBench.Helper()
	f, err := b.opens(by, path, how)
	if err != nil {
		b.Fatalf("%s: %v", path, err)
	}
	return f
}

func (b *writeBench) writes(f File, text string, off int64) {
	b.coreBench.Helper()
	if f.(*handle).how.Append {
		off = AtEnd
	}
	if n, _, err := f.Write(b.Context(), []byte(text), off); err != nil || n != len(text) {
		b.Fatalf("a write of %q: %d, %v", text, n, err)
	}
}

func (b *writeBench) closes(f File) {
	b.coreBench.Helper()
	if err := f.Flush(); err != nil {
		b.Errorf("a close: %v", err)
	}
	f.Close()
}

var (
	toRead   = Access{}
	toSave   = Access{Write: true, Empty: true}
	toChange = Access{Write: true}
	toAppend = Access{Write: true, Append: true}
)

// saves writes all of a file, as most programs do.
func (b *writeBench) saves(by Program, path, text string) {
	b.coreBench.Helper()
	f := b.mustOpen(by, path, toSave)
	b.writes(f, text, 0)
	b.closes(f)
}

// readsAs opens a file and reads it as a program.
func (b *writeBench) readsAs(by Program, path string) string {
	b.coreBench.Helper()
	f := b.mustOpen(by, path, toRead)
	defer f.Close()
	got, err := b.all(f)
	if err != nil {
		b.Errorf("%s: %v", path, err)
	}
	return got
}

func (b *writeBench) is(what string, got, want any) {
	b.coreBench.Helper()
	if g, isList := got.([]string); isList {
		if w := want.([]string); !slices.Equal(g, w) {
			b.Errorf("%s: %q and not %q", what, g, w)
		}
		return
	}
	if got != want {
		b.Errorf("%s: %q and not %q", what, got, want)
	}
}

func (b *writeBench) at(path string) string {
	b.server.mu.Lock()
	defer b.server.mu.Unlock()
	if f := b.server.files[path]; f != nil {
		return string(f.data)
	}
	return "(nothing)"
}

func (b *writeBench) set(change func()) { b.coreServer.set(change) }

func writeTest(t *testing.T, test func(t *testing.T, b *writeBench)) {
	t.Helper()
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { test(t, newWriteBench(t)) })
}

// A new file is there at once, and at the server when the queue has sent it. It stays the same file for programs all the time.
func TestWriteNewFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		p := program(1)
		f := b.mustOpen(p, "docs/a.txt", toSave)
		node := f.Node()
		b.is("before the first byte", b.readsAs(program(2), "docs/a.txt"), "")
		b.writes(f, "one", 0)
		b.is("while it is written", b.readsAs(program(2), "docs/a.txt"), "one")
		b.is("the server", b.at("docs/a.txt"), "(nothing)")
		b.closes(f)
		b.is("the changes", b.rows(), []string{"settling docs/a.txt"})
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"docs/a.txt"})
		b.is("the server", b.at("docs/a.txt"), "one")
		b.is("the changes", len(b.rows()), 0)
		now := b.mustFind("docs/a.txt")
		if now.File != node.File || now.Size != 3 {
			t.Errorf("after it was sent it is %+v and not %+v", now, node)
		}
		b.is("from the server", b.readsAs(p, "docs/a.txt"), "one")
		if b.woken == 0 {
			t.Error("the queue was not woken")
		}
	})
}

// A program that saves all of a file replaces what it has read, and nothing else.
func TestWriteReplacesOnlyWhatWasRead(t *testing.T) {
	for name, isOther := range map[string]bool{"nobody else": false, "somebody else": true} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("a.txt", "old")
				p := program(1)
				b.is("read", b.readsAs(p, "a.txt"), "old")
				if isOther {
					b.put("a.txt", "theirs").mtime = new(time.Now().Add(-time.Minute))
				}
				b.saves(p, "a.txt", "mine")
				time.Sleep(changes.Settle)
				sent := b.send()
				if !isOther {
					b.is("sent", sent, []string{"a.txt"})
					b.is("the server", b.at("a.txt"), "mine")
					b.is("the trash", b.trash["a.txt"], "old")
					return
				}
				b.is("the server", b.at("a.txt"), "theirs")
				if len(sent) != 1 || !strings.HasPrefix(sent[0], "a (conflict ") || b.at(sent[0]) != "mine" {
					t.Errorf("sent %q", sent)
				}
			})
		})
	}
}

// Every way to open a file for writing begins with what the server has.
func TestWriteIntoAFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "0123456789")
		f := b.mustOpen(program(1), "a.txt", toChange)
		b.is("changes", b.rows(), []string{"open a.txt"})
		b.is("content", b.readsAs(program(2), "a.txt"), "0123456789")
		b.closes(f)
		b.is("changes after nothing was written", len(b.rows()), 0)
		f = b.mustOpen(program(1), "a.txt", toChange)
		b.writes(f, "ab", 3)
		b.closes(f)
		f = b.mustOpen(program(1), "a.txt", toAppend)
		if _, at, err := f.Write(t.Context(), []byte("!"), AtEnd); at != 10 || err != nil {
			t.Errorf("appended at %d: %v", at, err)
		}
		if err := f.Truncate(t.Context(), 5); err != nil {
			t.Error(err)
		}
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "012ab")
		b.is("the trash", b.trash["a.txt"], "0123456789")
	})
}

// The end of one close is not that of a writer: a shell closes the file once for each of its children.
func TestWriteThroughChildren(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		f := b.mustOpen(program(1), "a.txt", toSave)
		for i, line := range []string{"one\n", "two\n", "three\n"} {
			b.writes(f, line, int64(4*i))
			if err := f.Flush(); err != nil {
				t.Error(err)
			}
			time.Sleep(3 * time.Second)
			b.is("sent in between", len(b.send()), 0)
		}
		f.Close()
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "one\ntwo\nthree\n")
	})
}

// The kernel lets go of a writer a moment after its close. A program that empties the file in this moment does not take that version away.
func TestWriteRightAfterAClose(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		first := b.mustOpen(program(1), "a.txt", toSave)
		b.writes(first, "good", 0)
		if err := first.Flush(); err != nil {
			t.Fatal(err)
		}
		second := b.mustOpen(program(2), "a.txt", toSave)
		first.Close()
		b.writes(second, "ha", 0)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = func(call string, _ int64) error { return failOn(call, "write") } })
		if _, _, err := second.Write(t.Context(), []byte("lf"), 2); err == nil {
			t.Fatal("a write without a disk has worked")
		}
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		second.Close()
		b.is("changes", b.rows(), []string{"settling a.txt", "incomplete a.txt"})
		b.is("content", b.readsAs(program(3), "a.txt"), "good")
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("a.txt"), "good")
	})
}

// The disk stands still while a program closes its file. When it has the answer, the time until the file is sent could be over already, and
// what it does next, such as giving the file its time, would come too late. That can have to wait for many others too.
func TestWriteOnASlowDisk(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		held := func(when string, want bool) {
			t.Helper()
			if (b.held > 0) != want || b.freed != b.held {
				t.Errorf("%s: held %d times, and let go %d times", when, b.held, b.freed)
			}
			b.held, b.freed = 0, 0
		}
		b.saves(program(1), "fast.txt", "text")
		held("a fast disk", false)
		b.spool.Set(func(s *testspool.Spool) { s.Slow = func(int64) { time.Sleep(changes.Settle) } })
		b.saves(program(1), "slow.txt", "text")
		held("a slow disk", true)
		n, err := b.Look(t.Context(), b.Root(), "slow.txt")
		if err == nil {
			err = b.Writable.SetTime(t.Context(), n, time.Now().Add(-time.Hour), program(1))
		}
		if err != nil {
			t.Error(err)
		}
		held("a new time", true)
	})
}

// An open file that has not written holds nothing back.
func TestWriteBesideAnOpenFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.odt", "old")
		office := program(1)
		open := b.mustOpen(office, "a.odt", toChange)
		b.saves(office, "a.odt", "new")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.odt"})
		b.is("changes", b.rows(), []string{"open a.odt"})
		got, err := b.all(open)
		b.is("the open file", got, "new")
		if err != nil {
			t.Error(err)
		}
		b.saves(office, "a.odt", "newer")
		time.Sleep(changes.Settle)
		b.is("sent again", b.send(), []string{"a.odt"})
		b.closes(open)
		b.is("changes at the end", len(b.rows()), 0)
		b.is("the server", b.at("a.odt"), "newer")
	})
}

func failOn(call, what string) error {
	if call == what {
		return errors.New("the disk is broken")
	}
	return nil
}

// Most editors write a new file and give it the name of the old one. The temporary name never gets to the server.
func TestWriteRenameOverAFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "old")
		b.saves(p, ".a.txt.swp", "new")
		node := b.mustFind(".a.txt.swp")
		b.renames(p, ".a.txt.swp", "a.txt", "")
		if now := b.mustFind("a.txt"); now.File != node.File || now.Version != node.Version {
			t.Errorf("after the rename it is %+v and not %+v", now, node)
		}
		b.is("content", b.readsAs(p, "a.txt"), "new")
		if _, err := b.find(".a.txt.swp"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("the temporary file: %v", err)
		}
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the trash", b.trash["a.txt"], "old")
		// And once more over a change that waits.
		b.saves(p, "a.txt", "two")
		b.saves(p, "tmp", "three")
		b.renames(p, "tmp", "a.txt", "")
		b.is("changes", b.rows(), []string{"settling a.txt"})
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "three")
	})
}

// renames gives something another name. want is the code of the error, or empty.
func (b *writeBench) renames(by Program, from, to string, want wire.Code) {
	b.coreBench.Helper()
	above, name := split(from)
	below, newName := split(to)
	err := b.Writable.Rename(b.Context(), b.folder(above), name, b.folder(below), newName, false, by)
	b.fails("rename "+from+" "+to, err, want)
}

func (b *writeBench) removes(by Program, path string, want wire.Code) {
	b.coreBench.Helper()
	above, name := split(path)
	b.fails("remove "+path, b.Writable.Remove(b.Context(), b.folder(above), name, by), want)
}

func (b *writeBench) fails(what string, err error, want wire.Code) {
	b.coreBench.Helper()
	if want == "" && err != nil || want != "" && !isCode(err, want) {
		b.Errorf("%s: %v and not %q", what, err, want)
	}
}

// The way of vim: the old file gets another name, the new one is written, and the old one is deleted. If somebody else has saved the file
// since, the first step is refused.
func TestWriteAsVim(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "old")
		b.put("a.txt", "theirs")
		b.renames(p, "a.txt", "a.txt~", wire.CodeChanged)
		b.renames(p, "a.txt", "a.txt~", wire.CodeChanged) // each time
		b.is("the server", b.at("a.txt"), "theirs")
		b.is("read", b.readsAs(p, "a.txt"), "theirs")
		b.renames(p, "a.txt", "a.txt~", "")
		b.saves(p, "a.txt", "new")
		b.removes(p, "a.txt~", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "new")
		b.is("the trash", b.trash["a.txt~"], "theirs")
		names, err := b.names("")
		b.is("names", names, []string{"a.txt"})
		if err != nil {
			t.Error(err)
		}
	})
}

// A deletion is only for the file that the program has seen, but whoever insists means what is there.
func TestWriteRemove(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		b.put("b.txt", "b")
		p := program(1)
		b.is("read", b.readsAs(p, "a.txt"), "old")
		b.put("a.txt", "theirs")
		b.removes(p, "a.txt", wire.CodeChanged)
		b.is("the server", b.at("a.txt"), "theirs")
		b.removes(p, "a.txt", "")
		b.is("the server", b.at("a.txt"), "(nothing)")
		b.put("a.txt", "theirs once more") // of which the program was told nothing
		time.Sleep(time.Minute)
		b.removes(p, "a.txt", wire.CodeChanged)
		b.removes(p, "a.txt", "")
		// A program that has seen nothing means the file of the list, also if that is out of date.
		b.mustFind("b.txt")
		b.put("b.txt", "newer b")
		b.removes(program(2), "b.txt", "")
		b.is("the trash", b.trash["b.txt"], "newer b")
		lists := b.count("list")
		if names, err := b.names(""); len(names) != 0 || err != nil {
			t.Errorf("the folder has %q, %v", names, err)
		}
		b.removes(p, "a.txt", wire.CodePathNotFound)
		if b.count("list") > lists+1 {
			t.Errorf("a deletion makes the core read the folder again: %q", b.calls)
		}
	})
}

// What was deleted before it was sent is in the list, unless it was whole only for a moment. Whoever has it open goes on with a file that
// has no name.
func TestWriteRemoveBeforeItWasSent(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "picture.jpg", "a picture")
		b.saves(p, "4913", "")
		b.removes(p, "4913", "")
		time.Sleep(changes.Settle)
		f := b.mustOpen(p, "picture.jpg", toChange)
		b.removes(p, "picture.jpg", "")
		b.is("changes", b.rows(), []string{"deleted picture.jpg"})
		b.writes(f, "A", 0)
		got, err := b.all(f)
		b.is("the open file", got, "A picture")
		if err != nil {
			t.Error(err)
		}
		if _, err := b.find("picture.jpg"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("the deleted file: %v", err)
		}
		b.closes(f)
		b.saves(p, "picture.jpg", "another one")
		time.Sleep(changes.Settle)
		b.send()
		b.is("the server", b.at("picture.jpg"), "another one")
		var texts []string
		for _, text := range b.spool.Files() {
			texts = append(texts, text)
		}
		b.is("the spool", texts, []string{"a picture"})
	})
}

// rmdir is only for a folder in which nothing is but our trash, and never for one of which something is missing.
func TestWriteFolders(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		n, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{})
		if err != nil || b.mustFind("docs").File != n.File {
			t.Fatalf("a new folder is %+v: %v", n, err)
		}
		_, err = b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{})
		b.fails("the same once more", err, wire.CodeExists)
		b.saves(p, "docs/a.txt", "a")
		remove := func(want error) {
			t.Helper()
			time.Sleep(time.Millisecond)
			if err := b.Writable.RemoveFolder(t.Context(), b.Writable.Root(), "docs", Program{}); !errors.Is(err, want) {
				t.Errorf("rmdir: %v and not %v", err, want)
			}
		}
		remove(ErrNotEmpty)
		time.Sleep(changes.Settle)
		b.send()
		remove(ErrNotEmpty)
		b.removes(p, "docs/a.txt", "")
		b.put("docs/.filebridge-trash/a.txt", "a")
		b.set(func() { b.lost["docs"] = "something" })
		time.Sleep(time.Millisecond)
		if err := b.Writable.RemoveFolder(t.Context(), b.Writable.Root(), "docs", Program{}); !isCode(err, wire.CodeRemoteError) {
			t.Errorf("rmdir of a folder that nobody knows: %v", err)
		}
		b.set(func() { delete(b.lost, "docs"); b.dead = map[string]bool{"docs/link": true} })
		remove(ErrNotEmpty)
		b.set(func() { delete(b.dead, "docs/link") })
		remove(nil)
		if _, err := b.find("docs"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("the folder: %v", err)
		}
	})
}

// A folder keeps its number after a rename, and what is in it goes along.
func TestWriteRenameAFolder(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("docs/sub/old.txt", "old")
		docs, sub := b.mustFind("docs"), b.mustFind("docs/sub")
		b.is("read", b.readsAs(p, "docs/sub/old.txt"), "old")
		f := b.mustOpen(p, "docs/sub/new.txt", toSave)
		b.writes(f, "one", 0)
		b.renames(p, "docs", "letters", "")
		b.writes(f, " two", 3)
		b.closes(f)
		if now := b.mustFind("letters"); now.File != docs.File {
			t.Errorf("the folder has the number of %q and not %q", now.File, docs.File)
		}
		if now := b.mustFind("letters/sub"); now.File != sub.File {
			t.Errorf("the folder in it has the number of %q and not %q", now.File, sub.File)
		}
		if n, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{}); err != nil || n.File == docs.File {
			t.Errorf("a new folder with the old name: %+v, %v", n, err)
		}
		// What the program has read counts at the new place.
		b.put("letters/sub/old.txt", "theirs")
		b.saves(p, "letters/sub/old.txt", "mine")
		time.Sleep(changes.Settle)
		sent := b.send()
		b.is("the server", b.at("letters/sub/old.txt"), "theirs")
		b.is("the new file", b.at("letters/sub/new.txt"), "one two")
		if len(sent) != 2 || !strings.Contains(sent[1]+sent[0], "(conflict ") {
			t.Errorf("sent %q", sent)
		}
	})
}

// Names that filebridge keeps for itself, names that stay here, and names that are taken.
func TestWriteNames(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("Readme", "read me")
		for _, name := range []string{".Trash-1000", ".filebridge-trash", "fb-abcdefghijklmnopqrstuvwxyz.partial"} {
			if _, err := b.Writable.Create(t.Context(), b.Writable.Root(), name, toSave, p); !errors.Is(err, ErrName) {
				t.Errorf("a file %s: %v", name, err)
			}
			if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), name, 0o755, Program{}); !errors.Is(err, ErrName) {
				t.Errorf("a folder %s: %v", name, err)
			}
			if err := b.Writable.Rename(t.Context(), b.Writable.Root(), "Readme", b.Writable.Root(), name, false, p); !errors.Is(err, ErrName) {
				t.Errorf("the new name %s: %v", name, err)
			}
		}
		_, err := b.Writable.Create(t.Context(), b.Writable.Root(), "Readme", Access{Write: true, IsNew: true}, p)
		b.fails("a new file that is there", err, wire.CodeExists)
		b.saves(p, "readme", "another one") // the server knows them apart
		b.writeSteps.set(func() { b.ignoresCase = true })
		_, err = b.Writable.Create(t.Context(), b.Writable.Root(), "README", toSave, p)
		b.fails("another spelling", err, wire.CodeExists)

		b.saves(p, ".~lock.a#", "me")
		b.is("a lock file", b.readsAs(program(2), ".~lock.a#"), "me")
		time.Sleep(time.Minute)
		b.is("sent", b.send(), []string{"readme"})
		b.is("the server", b.at(".~lock.a#"), "(nothing)")
		if err := b.Writable.Rename(t.Context(), b.Writable.Root(), "Readme", b.Writable.Root(), ".~lock.b#", false, p); !errors.Is(err, ErrElsewhere) {
			t.Errorf("a rename to a name that stays here: %v", err)
		}
		b.renames(p, ".~lock.a#", "b.txt", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"b.txt"})
		b.removes(p, "readme", "")
	})
}

// gives lets the user give the change at a place up. Without isTold, the core does not hear of it.
func (b *writeBench) gives(path string, isTold bool) {
	b.coreBench.Helper()
	var news changes.News
	err := b.db.Write(b.Context(), func(tx *sql.Tx) error {
		c, _, err := changes.At(tx, wire.Location{Connection: "c_1", Path: path})
		if err == nil {
			news.Changes = []int64{c.N}
			news.Files, err = changes.GiveUp(tx, c.N, c.Whole)
		}
		return err
	})
	if err != nil {
		b.Fatal(err)
	}
	if isTold {
		b.told(news)
	}
}

// noRoom lets every step of a change fail, as if the disk with the database were full, and hasRoom takes that back.
const (
	noRoom = `CREATE TRIGGER IF NOT EXISTS no_room_1 BEFORE UPDATE ON versions BEGIN SELECT RAISE(ABORT, 'no room'); END;
		CREATE TRIGGER IF NOT EXISTS no_room_2 BEFORE UPDATE ON changes BEGIN SELECT RAISE(ABORT, 'no room'); END;
		CREATE TRIGGER IF NOT EXISTS no_room_3 BEFORE INSERT ON changes BEGIN SELECT RAISE(ABORT, 'no room'); END;
		CREATE TRIGGER IF NOT EXISTS no_room_4 BEFORE DELETE ON changes BEGIN SELECT RAISE(ABORT, 'no room'); END`
	hasRoom = `DROP TRIGGER IF EXISTS no_room_1; DROP TRIGGER IF EXISTS no_room_2; DROP TRIGGER IF EXISTS no_room_3; DROP TRIGGER IF EXISTS no_room_4`
)

func (b *writeBench) breaksTable(isBroken bool) {
	b.coreBench.Helper()
	statement := hasRoom
	if isBroken {
		statement = noRoom
	}
	err := b.db.Write(b.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(statement)
		return err
	})
	if err != nil {
		b.Fatal(err)
	}
}
