package volume

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about the character ／ in a name. In a path of rclone, some servers have it as it is, and others with a quote sign in front.
// Programs see the same name.

// slashTest is writeTest with such names. slash is how the server writes the character.
func slashTest(t *testing.T, test func(t *testing.T, b *writeBench, slash string)) {
	for name, slash := range map[string]string{"with a quote sign": "‛／", "as it is": "／"} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				with := b.writing()
				with.Listed = func(name string) string { return strings.ReplaceAll(name, "／", "‛／") }
				b.slash = slash
				b.Writable = NewWritable(b.common, with, "v_1", wire.Location{Connection: "c_1"}, func(name string) string { return strings.ReplaceAll(name, "‛／", "／") }, func(string) {})
				b.coreBench.View = b.Writable
				test(t, b, slash)
			})
		})
	}
}

func (b *writeBench) paths() (all []string) {
	b.coreServer.set(func() {
		for path := range b.files {
			if path != "" {
				all = append(all, path)
			}
		}
	})
	slices.Sort(all)
	return all
}

// What programs save, replace, rename and delete is the file of the server, and a new name is written as the server does it.
func TestWriteNamesWithASlash(t *testing.T) {
	slashTest(t, func(t *testing.T, b *writeBench, slash string) {
		b.put("docs/1"+slash+"2.txt", "old")
		p := program(1)
		b.is("read", b.readsAs(p, "docs/1／2.txt"), "old")
		b.saves(p, "docs/1／2.txt", "something longer")
		time.Sleep(changes.Settle - time.Millisecond)
		b.is("the size before it was sent", b.mustFind("docs/1／2.txt").Size, int64(len("something longer")))
		time.Sleep(time.Millisecond)
		b.is("sent", b.send(), []string{"docs/1" + slash + "2.txt"})

		b.saves(p, "docs/tmp", "as editors save")
		b.renames(p, "docs/tmp", "docs/1／2.txt", "")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"docs/1" + slash + "2.txt"})

		b.renames(p, "docs/1／2.txt", "docs/1／2.txt~", "")
		b.saves(p, "docs/1／2.txt", "as vim does it")
		b.removes(p, "docs/1／2.txt~", "")
		b.saves(p, "docs/3／4.txt", "new")
		b.is("a new file", b.readsAs(p, "docs/3／4.txt"), "new")
		for name, want := range map[string]string{"1／2.txt": "1" + slash + "2.txt", "3／4.txt": "3" + slash + "4.txt", "none": "none"} {
			if written, ok := b.Written(b.folder("docs"), name); !ok || written != want {
				t.Errorf("the server writes %s as %q, %v", name, written, ok)
			}
		}
		if _, ok := b.Written(b.folder("docs"), "nobody／knows"); ok {
			t.Error("somebody knows how the server writes a name that is not there")
		}
		if _, err := b.Writable.MakeFolder(t.Context(), b.folder("docs"), "5／6", 0o755, p); err != nil {
			t.Error(err)
		}
		b.saves(p, "docs/5／6/7／8", "in a folder")
		time.Sleep(changes.Settle)
		b.send()
		var want []string
		for _, path := range []string{"docs", "docs/1／2.txt", "docs/3／4.txt", "docs/5／6", "docs/5／6/7／8"} {
			want = append(want, strings.ReplaceAll(path, "／", slash))
		}
		slices.Sort(want)
		b.is("the server", b.paths(), want)
		b.is("the content", b.at("docs/1"+slash+"2.txt"), "as vim does it")
		time.Sleep(time.Minute)
		b.is("read", b.readsAs(p, "docs/1／2.txt"), "as vim does it")
	})
}

// While the server is away and no list is known, programs still find what they have saved, and can delete it.
func TestWriteNamesWithASlashWithoutTheServer(t *testing.T) {
	slashTest(t, func(t *testing.T, b *writeBench, slash string) {
		b.put("5"+slash+"6/a", "a")
		p := program(1)
		b.saves(p, "3／4.txt", "mine")
		b.saves(p, "5／6/7／8", "below")
		time.Sleep(time.Hour)
		b.set(func() { b.down = wire.Errorf(wire.CodeRemoteUnreachable, "no connection") })
		b.writeSteps.set(func() { b.shut = b.down })
		b.is("read", b.readsAs(p, "3／4.txt"), "mine")
		b.is("read", b.readsAs(p, "5／6/7／8"), "below")
		b.removes(p, "3／4.txt", "")
		b.is("changes", b.rows(), []string{"deleted 3" + slash + "4.txt", "settling 5" + slash + "6/7" + slash + "8"})
	})
}

// Some services let a name have both. Only the list says how that is written, also while a change of the file waits.
func TestWriteNamesWithTwoSlashes(t *testing.T) {
	slashTest(t, func(t *testing.T, b *writeBench, _ string) {
		b.put("1／2‛／3", "old")
		b.saves(program(1), "1／2／3", "something longer")
		b.is("the size before it was sent", b.mustFind("1／2／3").Size, int64(len("something longer")))
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"1／2‛／3"})
	})
}

// What a program has seen of a file counts, and whether it insists on a deletion, also with such a name.
func TestWriteSeenWithASlash(t *testing.T) {
	slashTest(t, func(t *testing.T, b *writeBench, slash string) {
		at, p := "1"+slash+"2", program(1)
		b.put(at, "old")
		b.is("read", b.readsAs(p, "1／2"), "old")
		b.put(at, "theirs")
		b.removes(p, "1／2", wire.CodeChanged)
		b.is("read", b.readsAs(p, "1／2"), "theirs")
		b.put(at, "theirs once more")
		time.Sleep(time.Minute)
		b.removes(p, "1／2", wire.CodeChanged)
		b.removes(p, "1／2", "")
		b.is("the server", b.paths(), []string(nil))

		if err := b.common.writes.hasNotSeen(wire.Location{Connection: "c_1"}); err != nil {
			t.Fatal(err)
		}
		b.put("3"+slash+"4", "from before a crash")
		time.Sleep(time.Minute)
		b.renames(p, "3／4", "5／6", "")
		b.renames(p, "5／6", "7／8", "")
		b.removes(p, "7／8", wire.CodeChanged)
	})
}

// A program has deleted a file, and somebody else has put two back whose names look the same here. No program can have one of them, but nobody
// may say that there is nothing.
func TestWriteNamesThatLookTheSame(t *testing.T) {
	slashTest(t, func(t *testing.T, b *writeBench, slash string) {
		b.put("docs/1"+slash+"2", "old")
		docs := b.mustFind("docs")
		if _, err := b.names("docs"); err != nil {
			t.Fatal(err)
		}
		b.removes(program(1), "docs/1／2", "")
		time.Sleep(time.Minute)
		b.put("docs/1／2", "one")
		b.put("docs/1‛／2", "other")
		_, err := b.Look(t.Context(), docs, "1／2")
		b.fails("a look", err, wire.CodeRemoteError)
	})
}
