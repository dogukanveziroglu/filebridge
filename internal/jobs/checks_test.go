package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// checksFiles has what the fakes of all tests lack: a connection that is built on a folder, a disk in one, and a server that cannot be asked for one name.
type checksFiles struct {
	*fakeFiles
	builtOn, mounted, encrypted string // a path of B
	unasked                     bool   // A cannot be asked for one name
}

func (f *checksFiles) Exposes(at wire.Location, _ wire.EntryKind, _ time.Time) error {
	if f.encrypted != "" && at.Connection == "b" && isAtOrBelow(at.Path, []string{f.encrypted}) {
		return wire.Errorf(wire.CodeBadRequest, "This folder is encrypted. Use “Vault”.")
	}
	return nil
}

func (f *checksFiles) BuiltOn(places ...wire.Location) ([]string, error) {
	for _, at := range places {
		if f.builtOn != "" && at.Connection == "b" && isAtOrBelow(f.builtOn, []string{at.Path}) {
			return []string{"c_built"}, nil
		}
	}
	return nil, nil
}

func (f *checksFiles) CanMove(_ context.Context, at wire.Location, kind wire.EntryKind) error {
	if f.mounted != "" && isAtOrBelow(f.mounted, []string{at.Path}) {
		return wire.Errorf(wire.CodeInUse, "a disk is mounted at %q", f.mounted)
	}
	return wire.Errorf(wire.CodeCannotMove, "nobody asks for that") // as an object store
}

func (f *checksFiles) Detail(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if f.unasked && at.Connection == "a" {
		return wire.Entry{}, errors.ErrUnsupported
	}
	return f.fakeFiles.Detail(ctx, at)
}

func (f *checksFiles) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	e, err := f.fakeFiles.Look(ctx, at)
	if f.unasked && at.Connection == "a" && wire.CodeOf(err) == wire.CodePathNotFound { // as an FTP server
		err = wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen("cannot tell whether it exists"))
	}
	return e, err
}

type checksBegun struct {
	*workBegun
	with *checksFiles
}

func checksNew(t *testing.T, mode wire.Mode) *checksBegun {
	b := &checksBegun{workBegun: workNew(t, mode)}
	b.a.disks, b.b.disks = []queue.Disk{{ID: "one"}}, []queue.Disk{{ID: "one"}}
	b.with = &checksFiles{fakeFiles: b.begun.files}
	b.Service.Files = b.with
	return b
}

// before asks for the row of a path, and returns the answer and what the servers were asked for.
func (b *checksBegun) before(path string) (calls []string, err error) {
	b.t.Helper()
	b.with.mu.Lock()
	b.with.calls = nil
	b.with.mu.Unlock()
	err = b.Before(b.t.Context(), b.number(path))
	return slices.DeleteFunc(slices.Clone(b.with.calls), func(call string) bool {
		return strings.HasPrefix(call, "disks ") || strings.HasPrefix(call, "user ") || strings.HasPrefix(call, "names ")
	}), err
}

func (b *checksBegun) number(path string) int64 {
	b.t.Helper()
	is := lookRead(b.t, b.begun)
	return is.row(b.t, keyOfPath(is.run.key(), path)).n
}

func (b *checksBegun) wants(path string, code wire.Code, text string) {
	b.t.Helper()
	calls, err := b.before(path)
	if code == "" && err != nil || code != "" && (wire.CodeOf(err) != code || !strings.Contains(err.Error(), text)) {
		b.t.Errorf("%s: got %v, want %q and %q; the calls were %q", path, err, code, text, calls)
	}
}

// Right before a deletion the other side is asked for this one name, in each way in which it can be written there, and then for its root. A list is no answer.
func TestChecksAskForEachWayToWriteAName(t *testing.T) {
	b := checksNew(t, wire.ModeMirror)
	b.a.put("a/Caf\u00e9/Le Th\u00e9", 7, lookNoon) // B writes both in the other form, and in small letters
	b.b.put("b/cafe\u0301/le the\u0301", 7, lookNoon)
	b.b.facts.IgnoreCase, b.b.names.IgnoreCase = true, true
	b.b.put("b/cafe\u0301/stays", 1, lookNoon)
	b.puts("plain", "AC／DC")
	b.a.names.Slash = "‛／"
	b.knows()
	b.a.drop("a/Caf\u00e9")
	b.a.drop("a/plain")
	b.a.drop("a/AC／DC")
	b.b.entries["b/cafe\u0301/fb-1.partial"] = wire.Entry{Name: "fb-1.partial", Path: "b/cafe\u0301/fb-1.partial", Kind: wire.File} // so the folder stays
	b.plans()
	calls, err := b.before("plain")
	if want := []string{"detail a:a/plain", "folder a:a"}; err != nil || !slices.Equal(calls, want) {
		t.Errorf("got %q, %v, want %q", calls, err, want)
	}
	if calls, err = b.before("AC／DC"); err != nil || !slices.Contains(calls, "detail a:a/AC‛／DC") {
		t.Errorf("got %q, %v", calls, err)
	}
	const row = "Caf\u00e9/Le Th\u00e9"
	calls, err = b.before(row)
	want := []string{"detail a:a/Caf\u00e9/Le Th\u00e9", "detail a:a/Cafe\u0301/Le The\u0301", "detail a:a/Caf\u00e9/Le The\u0301", "detail a:a/Caf\u00e9/le the\u0301", "detail a:a/Caf\u00e9/le th\u00e9", "detail a:a/Cafe\u0301/le the\u0301",
		"detail a:a/cafe\u0301/le the\u0301", "detail a:a/caf\u00e9/le th\u00e9", "detail a:a/cafe\u0301/le th\u00e9", "folder a:a"}
	if err != nil || !slices.Equal(calls, want) {
		t.Errorf("got\n%q, %v, want\n%q", calls, err, want)
	}
	for _, path := range []string{"a/Cafe\u0301/Le The\u0301", "a/caf\u00e9/le th\u00e9", "a/Caf\u00e9/Le The\u0301"} {
		b.a.put(path, 9, lookNoon)
		b.wants(row, wire.CodeChanged, "again")
		b.a.drop(path)
		b.a.drop(path[:strings.LastIndexByte(path, '/')])
	}
	b.with.unasked = true
	b.wants("plain", wire.CodeChanged, "cannot say for certain")
	b.with.unasked = false
	b.with.hook = func(call string) error {
		if strings.HasPrefix(call, "detail") {
			return wire.Errorf(wire.CodeRemoteUnreachable, "away")
		}
		return nil
	}
	b.wants("plain", wire.CodeRemoteUnreachable, "away")
}

// If more than ten things of one folder go, one new list does it for all of them, with ten questions for names that are spread over it. If one of these is there,
// the list lies, and nothing that it lacks goes for the rest of the run.
func TestChecksAskTenNamesOfAList(t *testing.T) {
	const files = 60
	begins := func(t *testing.T, gone int) *checksBegun {
		b := checksNew(t, wire.ModeMirror)
		for i := range files {
			b.puts(fmt.Sprintf("docs/%02d", i))
		}
		b.puts("docs/stays")
		b.knows()
		for i := range gone {
			b.a.drop(fmt.Sprintf("a/docs/%02d", i))
		}
		b.plans()
		return b
	}
	all := func(b *checksBegun, gone int) (counts map[string]int, failed []string) {
		counts = map[string]int{}
		for i := range gone {
			calls, err := b.before(fmt.Sprintf("docs/%02d", i))
			for _, call := range calls {
				counts[strings.Fields(call)[0]]++
			}
			if err != nil {
				failed = append(failed, fmt.Sprintf("%02d %s", i, wire.CodeOf(err)))
			}
		}
		return counts, failed
	}
	is := func(t *testing.T, counts map[string]int, failed []string, lists, details, fail int) {
		t.Helper()
		if counts["list"] != lists || counts["detail"] != details || len(failed) != fail {
			t.Errorf("got %v and %d that have failed: %q; want %d lists, %d questions and %d", counts, len(failed), failed, lists, details, fail)
		}
	}
	t.Run("a few", func(t *testing.T) {
		counts, failed := all(begins(t, 10), 10)
		is(t, counts, failed, 0, 10, 0)
	})
	t.Run("many", func(t *testing.T) {
		b := begins(t, files)
		counts, failed := all(b, files)
		is(t, counts, failed, 1, 10, 0)
		if counts["folder"] != files+1 { // and once with the list
			t.Errorf("the root was asked for %d times", counts["folder"])
		}
		// After a minute it is made again.
		for _, l := range b.working.of(b.run).lists {
			l.at = l.at.Add(-listStays)
		}
		b.puts("a:docs/07")
		counts, failed = all(b, files)
		is(t, counts, failed, 1, 10, 1)
	})
	t.Run("one is there again in the list", func(t *testing.T) {
		b := begins(t, files)
		b.puts("a:docs/07")
		counts, failed := all(b, files)
		if is(t, counts, failed, 1, 10, 1); !slices.Equal(failed, []string{"07 changed"}) {
			t.Errorf("got %q", failed)
		}
	})
	t.Run("the list lies", func(t *testing.T) {
		b := begins(t, files)
		for i := range 15 { // of 60, so one of ten names that are spread over them is among these
			b.puts(fmt.Sprintf("a:docs/%02d", i))
		}
		b.a.list["a/docs"] = func(l *wire.Listing) error {
			l.Entries = nil
			return nil
		}
		counts, failed := all(b, files)
		if counts["list"] != 1 || len(failed) != files {
			t.Errorf("got %v, and %d have failed", counts, len(failed))
		}
		for _, l := range b.working.of(b.run).lists {
			l.at = time.Now().Add(-time.Hour)
		}
		delete(b.a.list, "a/docs")
		if counts, failed = all(b, files); counts["list"] != 0 || len(failed) != files {
			t.Errorf("later: got %v, and %d have failed", counts, len(failed))
		}
	})
	for name, list := range map[string]func(l *wire.Listing) error{
		"the list says that it lacks something": func(l *wire.Listing) error { l.Lost = "one name"; return nil },
		"the list proves nothing":               func(l *wire.Listing) error { l.Complete = false; return nil },
		"the folder is gone":                    func(*wire.Listing) error { return wire.Errorf(wire.CodePathNotFound, "no") },
	} {
		t.Run(name, func(t *testing.T) { // then each name is asked for
			b := begins(t, files)
			b.puts("a:docs/07")
			b.a.list["a/docs"] = list
			counts, failed := all(b, files)
			is(t, counts, failed, 1, files, 1)
		})
	}
	t.Run("the disk was away when the list was made", func(t *testing.T) {
		b := begins(t, files)
		was := b.a.disks
		b.a.disks = []queue.Disk{{ID: "of the empty folder"}}
		b.wants("docs/07", wire.CodePathNotFound, "another disk")
		b.a.disks = was
		b.puts("a:docs/07") // which is on the disk, and was not in that list
		b.wants("docs/07", wire.CodeChanged, "again")
		b.wants("docs/08", "", "")
	})
	t.Run("the server is away", func(t *testing.T) {
		b := begins(t, files)
		b.a.list["a/docs"] = func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteUnreachable, "away") }
		b.wants("docs/00", wire.CodeRemoteUnreachable, "")
		delete(b.a.list, "a/docs")
		b.wants("docs/00", "", "")
	})
}

// The root of the other side is asked for after the name: if a disk goes in between, nothing is there any more, and that says nothing about the file. Then the part
// waits, and no entry fails.
func TestChecksAskForTheRootLast(t *testing.T) {
	b := checksNew(t, wire.ModeMirror)
	disk := func(id string, more ...queue.Disk) []queue.Disk { return append([]queue.Disk{{ID: id}}, more...) }
	usb := queue.Disk{Inside: "docs/usb", ID: "two"}
	b.a.disks, b.b.disks = disk("one", usb), disk("one")
	b.puts("gone", "docs/usb/gone", "docs/gone", "docs/usb/stays", "docs/stays", "old name")
	b.knows()
	for _, path := range []string{"gone", "docs/usb/gone", "docs/gone"} {
		b.a.drop("a/" + path)
	}
	b.renames("old name", "new name")
	b.plans()
	for _, path := range []string{"gone", "docs/usb/gone", "docs/gone", "new name"} {
		b.wants(path, "", "")
	}
	b.with.hook = func(call string) error {
		if strings.HasPrefix(call, "detail") {
			b.with.mu.Lock()
			defer b.with.mu.Unlock()
			b.a.entries = map[string]wire.Entry{"": {Kind: wire.Folder}}
		}
		return nil
	}
	was := b.a.entries
	for _, path := range []string{"gone", "new name"} {
		b.a.entries = was
		b.wants(path, wire.CodePathNotFound, "a (a) is not there")
	}
	b.with.hook, b.a.entries = nil, was
	b.a.put("a", 1, lookNoon) // a file in its place
	b.wants("gone", wire.CodePathNotFound, "a (a) is not there")
	b.a.put("a/", 0, lookNoon)

	b.a.disks = disk("three", usb)
	b.wants("gone", wire.CodePathNotFound, "another disk")
	b.a.disks, b.b.disks = disk("one", usb), disk("three")
	b.wants("gone", wire.CodePathNotFound, "b (b) is on another disk")
	b.a.disks, b.b.disks = disk("one"), disk("one") // that would last for ever for something that is only below the root
	b.wants("docs/usb/gone", wire.CodeChanged, "a disk in a (a)")
	b.wants("gone", "", "")
	b.wants("docs/gone", "", "")
	b.a.disks, b.a.user = disk("one", usb), "root"
	b.wants("gone", wire.CodeChanged, "the user name")
}

// A folder that goes is read once more with everything in it.
func TestChecksReadAFolderThatGoes(t *testing.T) {
	for name, c := range map[string]struct {
		change func(b *checksBegun)
		code   wire.Code
		text   string
	}{
		"nothing":                         {func(b *checksBegun) {}, "", ""},
		"less":                            {func(b *checksBegun) { b.b.drop("b/old/deep/1") }, "", ""},
		"a new file":                      {func(b *checksBegun) { b.puts("b:old/deep/new") }, wire.CodeChanged, "“old/deep/new” is not in the plan"},
		"a new folder":                    {func(b *checksBegun) { b.puts("b:old/deep/more/") }, wire.CodeChanged, "“old/deep/more” is not in the plan"},
		"another file":                    {func(b *checksBegun) { b.puts("b:old/deep/1") }, wire.CodeChanged, "“old/deep/1” was changed"},
		"a folder in the place of a file": {func(b *checksBegun) { b.b.drop("b/old/2"); b.puts("b:old/2/") }, wire.CodeChanged, "“old/2” was changed"},
		"what a system makes":             {func(b *checksBegun) { b.puts("b:old/deep/.DS_Store", "b:old/Thumbs.db") }, "", ""},
		"our trash":                       {func(b *checksBegun) { b.puts("b:old/deep/.filebridge-trash/x/1") }, "", ""},
		"a copy of ours":                  {func(b *checksBegun) { b.puts("b:old/fb-1.partial") }, wire.CodeChanged, "“old/fb-1.partial” is not in the plan"},
		"a list that lacks something": {func(b *checksBegun) {
			b.b.list["b/old/deep"] = func(l *wire.Listing) error { l.Lost = "one name cannot be read"; return nil }
		}, wire.CodeChanged, "one name cannot be read"},
		"a link that leads nowhere": {func(b *checksBegun) {
			b.b.list["b/old/deep"] = func(l *wire.Listing) error { l.Dead = []string{"dead"}; return nil }
		}, wire.CodeChanged, "dead"},
		"a folder that cannot be read": {func(b *checksBegun) {
			b.b.list["b/old/deep"] = func(*wire.Listing) error { return wire.Errorf(wire.CodeRemoteDenied, "you may not") }
		}, wire.CodeRemoteDenied, "you may not"},
		"it is gone":                {func(b *checksBegun) { b.b.drop("b/old") }, wire.CodeChanged, "cannot be found any more"},
		"a connection":              {func(b *checksBegun) { b.with.builtOn = "b/old/deep" }, wire.CodeInUse, "the folder of a connection"},
		"a disk":                    {func(b *checksBegun) { b.with.mounted = "b/old/deep" }, wire.CodeInUse, "a disk is mounted"},
		"the original has it again": {func(b *checksBegun) { b.puts("a:old/") }, wire.CodeChanged, "“old” is in a (a) again"},
		"the original gets it meanwhile": {func(b *checksBegun) {
			b.with.hook = func(call string) error {
				if call == "list b:b/old/deep" {
					b.with.mu.Lock()
					defer b.with.mu.Unlock()
					b.a.put("a/old/deep/1", 1, lookNoon)
				}
				return nil
			}
		}, wire.CodeChanged, "“old” is in a (a) again"},
	} {
		t.Run(name, func(t *testing.T) {
			b := checksNew(t, wire.ModeMirror)
			b.puts("old/deep/1", "old/deep/er/", "old/2", "stays")
			b.knows()
			b.a.drop("a/old")
			b.plans()
			c.change(b)
			b.wants("old", c.code, c.text)
		})
	}
}

// A rename needs the file of the plan under its new name at the other side, and nothing under the old one.
func TestChecksOfARename(t *testing.T) {
	for name, c := range map[string]struct {
		change func(b *checksBegun)
		text   string
	}{
		"nothing":                      {func(b *checksBegun) {}, ""},
		"the old name is there again":  {func(b *checksBegun) { b.puts("a:docs/\u00f6ld") }, "“docs/\u00f6ld” is in a (a) again"},
		"in the other form":            {func(b *checksBegun) { b.puts("a:docs/o\u0308ld") }, "“docs/o\u0308ld” is in a (a) again"},
		"another file has the new one": {func(b *checksBegun) { b.puts("a:new") }, "“new” was changed"},
		"nothing has the new one":      {func(b *checksBegun) { b.a.drop("a/new") }, "“new” is not in a (a) any more"},
	} {
		t.Run(name, func(t *testing.T) {
			b := checksNew(t, wire.ModeMirror)
			b.puts("docs/\u00f6ld", "docs/stays")
			b.knows()
			b.renames("docs/\u00f6ld", "new")
			b.plans()
			if row := lookRead(t, b.begun).row(t, "new"); row.step != compare.StepMove {
				t.Fatalf("it is no rename: %+v", row)
			}
			if c.change(b); c.text == "" {
				b.wants("new", "", "")
			} else {
				b.wants("new", wire.CodeChanged, c.text)
			}
		})
	}
}

// Somebody has made an encrypted folder around the files of a plan that has waited for days. The names of an encrypted folder say nothing, so nothing is
// renamed, deleted or makes room there.
func TestChecksInANewEncryptedFolder(t *testing.T) {
	b := checksNew(t, wire.ModeMirror)
	b.puts("docs/gone", "docs/old", "docs/sub/x", "other/gone", "other/old", "stays")
	b.puts("a:kind", "b:kind/x", "a:docs/kind", "b:docs/kind/x")
	b.knows()
	b.a.drop("a/docs/gone")
	b.a.drop("a/docs/sub")
	b.a.drop("a/other/gone")
	b.renames("docs/old", "new 1")
	b.renames("other/old", "new 2")
	b.plans()
	all := []string{"docs/gone", "docs/sub", "new 1", "docs/kind"}
	for _, path := range append(all, "other/gone", "new 2", "kind") {
		b.wants(path, "", "")
	}
	b.with.encrypted = "b/docs"
	for _, path := range all {
		b.wants(path, wire.CodeChanged, "is in an encrypted folder since the comparison")
	}
	for _, path := range []string{"other/gone", "new 2", "kind"} {
		b.wants(path, "", "")
	}
}

// Something makes room only for what is still there. If the original tells d and D apart, its list can lack the folder D and show a new file d.
func TestChecksOfWhatMakesRoom(t *testing.T) {
	b := checksNew(t, wire.ModeMirror)
	b.b.facts.IgnoreCase, b.b.names.IgnoreCase = true, true
	b.puts("a:folder", "b:Folder/in", "a:file/in", "b:FILE")
	b.plans()
	b.wants("folder", "", "")
	b.wants("file", "", "")
	b.a.put("a/Folder/in", 1, lookNoon)
	b.a.put("a/FILE", 1, lookNoon)
	b.wants("folder", wire.CodeChanged, "“Folder” is something else in a (a)")
	b.wants("file", wire.CodeChanged, "“FILE” is something else in a (a)")
	for _, path := range []string{"a/Folder", "a/FILE", "a/folder", "a/file"} {
		b.a.drop(path)
	}
	b.wants("folder", wire.CodeChanged, "“folder” is not in a (a) any more")
	b.wants("file", wire.CodeChanged, "“file” is not in a (a) any more")

	// In a store, each file that gets a new version. The other side can be one that nobody can ask for one name. Then the other form of the name is in none of
	// its lists, and it never says more than that.
	b = checksNew(t, wire.ModeMirror)
	b.b.facts.Folders = false
	b.puts("x", "Caf\u00e9/\u00fc")
	b.knows()
	b.puts("a:x", "a:Caf\u00e9/\u00fc")
	b.plans()
	for _, unasked := range []bool{false, true} {
		b.with.unasked = unasked
		b.wants("x", "", "")
		b.wants("Caf\u00e9/\u00fc", "", "")
	}
	b.a.drop("a/x")
	b.wants("x", wire.CodeChanged, "“x” is not in a (a) any more")
	b.with.unasked = false
	b.wants("x", wire.CodeChanged, "“x” is not in a (a) any more")
}

// A folder in the trash is read once more. If the original has gone with it, the run stops.
func TestChecksAfterAFolderWent(t *testing.T) {
	b := checksNew(t, wire.ModeMirror)
	b.puts("old/deep/1", "old/2", "stays")
	b.knows()
	b.a.drop("a/old")
	b.plans()
	place := wire.Location{Connection: "b", Path: "b/.filebridge-trash/x/old"}
	b.b.put(place.Path+"/deep/1", 101, lookNoon.Add(time.Minute))
	b.b.put(place.Path+"/2", 102, lookNoon.Add(2*time.Minute))
	number := b.number("old")
	if err := b.After(t.Context(), number, place); err != nil {
		t.Errorf("got %v", err)
	}
	b.b.put(place.Path+"/2", 102, lookNoon.Add(3*time.Minute))
	if err := b.After(t.Context(), number, place); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), "“old/2” was changed") {
		t.Errorf("a file that somebody has changed: %v", err)
	}
	b.b.facts.KeepsTimes = false // the rename was a copy there, and each file has a new time
	write(t, b.DB, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE runs SET numbers = json_set(numbers, '$.facts_b.keeps_times', json('false')) WHERE n = ?", b.run.n)
		return err
	})
	if err := b.After(t.Context(), number, place); err != nil {
		t.Errorf("a server with times of its own: %v", err)
	}
	b.b.put(place.Path+"/deep/new", 1, lookNoon)
	if err := b.After(t.Context(), number, place); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), "“old/deep/new” is not in the plan") {
		t.Errorf("a new file: %v", err)
	}
	b.b.drop(place.Path)
	if err := b.After(t.Context(), number, place); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("the folder is not in the trash any more: %v", err)
	}

	b.a.drop("a")
	b.q.waits = true
	b.a.put("a/", 0, lookNoon)
	ends := b.begins()
	b.has(1)
	b.a.drop("a")
	if err := b.After(t.Context(), number, place); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), "a (a) is not there any more") {
		t.Errorf("the original is gone: %v", err)
	}
	if err := ends(); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("the run goes on: %v", err)
	}
	b.wantStates(map[string]string{"old": "given"})
	if err := b.takeBack(t.Context(), b.run.n); err != nil {
		t.Errorf("the parts do not come back: %v", err)
	}
	b.wantStates(map[string]string{"old": "open"})
}

// A row that nobody knows any more is no reason to do anything.
func TestChecksOfARunThatIsGone(t *testing.T) {
	b := checksNew(t, wire.ModeMirror)
	if err := b.Before(t.Context(), 4711); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("got %v", err)
	}
	if err := b.After(t.Context(), 4711, wire.Location{Connection: "b"}); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("got %v", err)
	}
}
