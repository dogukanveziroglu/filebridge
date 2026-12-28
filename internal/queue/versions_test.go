package queue

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A file that can still have its name is no old version. One that was replaced for certain is, whatever has happened to it since.
func TestOldVersionsInDoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v, w := b.files.servers[there], b.files.servers[here]
		want := func(when, path string, want ...int64) {
			t.Helper()
			for _, most := range []int{1, 10} {
				all, err := b.OldVersions(t.Context(), at(there, path), most)
				if err != nil || len(all) != min(most, len(want)) {
					t.Fatalf("%s: got %d of %q, %v, want the sizes %v", when, len(all), path, err, want)
				}
				for i, old := range all {
					if old.Size == nil || *old.Size != want[i] {
						t.Errorf("%s: %q has %+v, want the size %d", when, path, old, want[i])
					}
				}
			}
		}
		replace := func(text string) string {
			w.put("a", text)
			return b.finish(b.create(wire.Replace, at(there, "d"), at(here, "a")).ID).ID
		}
		v.put("d/a", "1")
		replace("22")
		want("once", "d/a", 1)
		b.files.failing("replace", 100, errBadLuck)
		open := replace("333")
		if e := b.trash(there)[0]; !e.Unclear || b.outside(there)["d/a"] != "22" {
			t.Fatalf("got %+v, %q", e, b.outside(there))
		}
		want("nobody knows whether it was replaced", "d/a", 1)
		b.files.set(func() { b.files.hook = nil })
		b.again(open)
		want("the next try", "d/a", 2, 1)

		b.unanswered(false)
		restored, err := b.RestoreTrash(t.Context(), []string{b.trash(there)[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		b.finish(restored.ID)
		want("nobody knows whether it has come back", "d/a", 2, 1)
		b.files.set(func() { b.files.hook = nil })
		b.again(restored.ID)
		want("it has come back under another name", "d/a", 1)

		b.unanswered(false)
		b.rename("d", "e")
		if e := b.trash(there)[0]; !e.Unclear {
			t.Fatalf("got %+v", e)
		}
		want("it was replaced, whatever has become of the folder", "d/a", 1)
	})
}

// As long as nobody knows where the folder around an old version is, the entry is in the list, and says that.
func TestOldVersionsInAFolderInDoubt(t *testing.T) {
	for _, happened := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			b.files.servers[there].put("d/a", "old")
			b.files.servers[here].put("a", "new")
			b.finish(b.create(wire.Replace, at(there, "d"), at(here, "a")).ID)
			want := func(when, path string, isUnclear bool) {
				t.Helper()
				e := b.trash(there)[0]
				if all, err := b.OldVersions(t.Context(), at(there, path), 10); err != nil || len(all) != 1 || all[0].IsUnclear != isUnclear || all[0].Place != e.Place || e.Unclear != isUnclear {
					t.Fatalf("%s, happened %v: got %+v, %v of %+v", when, happened, all, err, e)
				}
			}
			want("replaced", "d/a", false)
			b.unanswered(happened)
			renamed := b.rename("d", "e")
			want("without an answer", "d/a", true)
			b.files.set(func() { b.files.hook = nil })
			if happened { // the erase finds that out, and leaves the version alone
				if it := b.eraseEntry(b.trash(there)[0].ID); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged {
					t.Fatalf("got %+v", it)
				}
			} else {
				b.again(renamed.ID)
			}
			want("somebody has found out", "e/a", false)
		})
	}
}

// If an erase finds that a program has written into the old version, the list of the trash shows that content from then on. It is no old
// version of the file, whatever happens to the entry later.
func TestOldVersionsThatAnEraseHasNotFound(t *testing.T) {
	for what, written := range map[string]string{"as large as before": "x", "larger": "much more"} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("d/a", "0")
			for _, text := range []string{"1", "2"} {
				b.files.servers[here].put("a", text)
				b.finish(b.create(wire.Replace, at(there, "d"), at(here, "a")).ID)
			}
			want := func(when string, want ...string) {
				t.Helper()
				all, err := b.OldVersions(t.Context(), at(there, "d/a"), 10)
				var got []string
				for _, old := range all {
					got = append(got, old.ID)
				}
				if err != nil || strings.Join(got, " ") != strings.Join(want, " ") {
					t.Errorf("%s, %s: got %q, %v, want %q", what, when, got, err, want)
				}
			}
			changed, other := b.trash(there)[0], b.trash(there)[1]
			want("replaced twice", changed.ID, other.ID)
			b.files.set(func() { v.put(changed.Place, written) })
			if it := b.eraseEntry(changed.ID); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged {
				t.Fatalf("%s: got %+v", what, it)
			}
			want("after the erase", other.ID)
			b.files.failing("move", 3, errBadLuck) // the entry has another problem then
			restored, err := b.RestoreTrash(t.Context(), []string{changed.ID})
			if err != nil {
				t.Fatal(err)
			}
			b.finish(restored.ID)
			want("after a restore that has failed", other.ID)
		})
	}
}
