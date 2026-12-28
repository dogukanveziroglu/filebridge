package queue

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// wantCounted makes sure that an entry in the trash says how many files it has, and how large they are.
func (b *bench) wantCounted(what, path string, texts ...string) {
	b.t.Helper()
	e, bytes := b.entry(path), 0
	for _, text := range texts {
		bytes += len(text)
	}
	if e.Objects == nil || e.Size == nil || *e.Objects != int64(len(texts)) || *e.Size != int64(bytes) {
		b.t.Errorf("%s: the entry of %q has %v files and %v bytes, want %d and %d", what, path, value(e.Objects), value(e.Size), len(texts), bytes)
	}
}

func value(n *int64) any {
	if n == nil {
		return nil
	}
	return *n
}

// contentsIn returns the contents of what is in a folder.
func contentsIn(all map[string]string, folder string) (texts []string) {
	for path, text := range all {
		if strings.HasPrefix(path, folder+"/") {
			texts = append(texts, text)
		}
	}
	return texts
}

// A program can write into something while it is deleted. The list says what is in the trash in the end, and that comes back.
func TestStoreCountsWhatWasWrittenMeanwhile(t *testing.T) {
	const newer = "a program has written this in the last moment"
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		want := album(v)
		before := maps.Clone(want)
		v.ignores = way == wire.WayVersions // or the newer ones would stay
		request := map[wire.Way]string{wire.WayCopy: "copy", wire.WayVersions: "hide"}[way]
		write := func(path string) {
			v.put(path, newer)
			want[path] = newer
		}
		b.once(request+" c_1:b/one.txt", func() { write("b/one.txt") })
		b.once(request+" c_1:b/photos/a.jpg", func() {
			if write("b/photos/a.jpg"); way == wire.WayCopy { // and what is new goes along
				write("b/photos/new.jpg")
			}
		})
		tr := b.finish(b.remove(at(there, "b/one.txt"), at(there, "b/photos")).ID)
		if tr.Files.Done != 2 || len(tr.Warnings) != 0 {
			t.Errorf("got %+v, %q", tr, b.problems(tr.ID))
		}
		b.wantCounted("written meanwhile", "b/one.txt", newer)
		b.wantCounted("written meanwhile", "b/photos", contentsIn(want, "b/photos")...)
		for path, old := range map[string]string{"b/one.txt": before["b/one.txt"], "b/photos": before["b/photos/a.jpg"]} {
			earlier := wire.Versions{}
			if way == wire.WayVersions { // the old one is below that, and goes with it
				earlier = wire.Versions{Count: 1, Bytes: int64(len(old))}
			}
			if e := b.entry(path); e.Earlier != earlier {
				t.Errorf("%q has the earlier versions %+v, want %+v", path, e.Earlier, earlier)
			}
		}
		for _, it := range b.items(tr.ID, wire.ItemDone) {
			if e := b.entry(it.Source.Path); *it.Size != *e.Size {
				t.Errorf("%q has %d bytes, and its entry %d", it.Source.Path, *it.Size, *e.Size)
			}
		}
		if back := b.finish(b.putBack(tr.ID).ID); back.Files.Done != 2 {
			t.Errorf("got %q", b.problems(back.ID))
		}
		b.wantAll(there, want)
		b.wantNoRest("back")
	})
}

// A pause or an error after the last copy changes nothing about that.
func TestStoreCountsWhatWasWrittenBeforeAnError(t *testing.T) {
	const newer = "a program has written this in the last moment"
	for _, end := range []string{"error", "pause"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.bucketed(wire.WayCopy)
				album(v)
				b.once("copy c_1:b/one.txt", func() { v.put("b/one.txt", newer) })
				hasEnded := false
				b.files.before("remove c_1:b/one.txt", func() error {
					if hasEnded {
						return nil
					}
					hasEnded = true
					if end == "pause" {
						time.Sleep(time.Minute)
						return nil
					}
					return wire.Errorf(wire.CodeRemoteError, "try again")
				})
				id := b.remove(at(there, "b/one.txt")).ID
				if end == "pause" {
					time.Sleep(time.Second)
					for _, do := range []func(context.Context, string) (wire.Transfer, error){b.Pause, b.Resume} {
						if _, err := do(t.Context(), id); err != nil {
							t.Fatal(err)
						}
						time.Sleep(2 * time.Minute)
					}
				}
				b.finish(id)
				b.wantCounted(end, "b/one.txt", newer)
				if it := b.items(id, wire.ItemDone); len(it) != 1 || *it[0].Size != int64(len(newer)) {
					t.Errorf("got %+v, want %d bytes", it, len(newer))
				}
			})
		})
	}
}

// What somebody has written anew before its marker came stays, and is not in the trash.
func TestStoreCountsWhatStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayVersions)
		before := album(v)
		b.once("hide c_1:b/photos/a.jpg", func() { v.put("b/photos/a.jpg", "newer") })
		b.finish(b.remove(at(there, "b/photos")).ID)
		delete(before, "b/photos/a.jpg")
		b.wantCounted("one stays", "b/photos", contentsIn(before, "b/photos")...)
	})
}

// If a deletion has come only half-way, and is taken off the list during another try, that still gets to its end. The entry
// has everything then.
func TestStoreCountsAfterItsTransferHasGone(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		for _, name := range []string{"a.jpg", "b.jpg", "c/d.jpg"} {
			v.kept["b/photos/"+name] = true
		}
		id := b.finish(b.remove(at(there, "b/photos")).ID).ID
		all := contentsIn(before, "b/photos")
		if hidden := all; way == wire.WayVersions {
			hidden = slices.DeleteFunc(slices.Clone(all), func(text string) bool { return v.kept[strings.TrimPrefix(text, "content of ")] })
			b.wantCounted("the first try", "b/photos", hidden...)
		}
		b.files.set(func() { clear(v.kept) })
		release := b.hold(tooLate[way] + " c_1:b/photos/a.jpg")
		if _, err := b.Retry(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if err := b.Remove(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		release()
		time.Sleep(time.Hour)
		b.wantCounted("at its end", "b/photos", all...)
		b.wantNoRest("at its end")
		if back := b.restoreAll(); back.Files.Done != 1 {
			t.Errorf("got %q", b.problems(back.ID))
		}
		b.wantAll(there, before)
	})
}

// If the copies of a cancelled deletion cannot be taken back, nobody knows how many there are. So the list has no numbers, and
// what is there can be put back although a program has written it anew since it was counted.
func TestStoreCountsNoCopiesThatStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.bucketed(wire.WayCopy)
		album(v)
		b.once("copy c_1:b/one.txt", func() { v.put("b/one.txt", "a longer text than before") })
		b.files.before("take back", func() error { return wire.Errorf(wire.CodeRemoteDenied, "it is locked") })
		release := b.hold("copy c_1:b/photos/f.jpg")
		sealing := b.hold("seal c_1:b/one.txt")
		tr := b.remove(at(there, "b/one.txt"), at(there, "b/photos"))
		time.Sleep(time.Minute)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		release()
		sealing()
		time.Sleep(time.Hour)
		for _, path := range []string{"b/one.txt", "b/photos"} {
			if e := b.entry(path); e.Problem == nil || e.Objects != nil || e.Size != nil {
				t.Errorf("got %+v with %v files and %v bytes", e, value(e.Objects), value(e.Size))
			}
		}
		if all := b.totals(wire.TrashFilter{}); all.Unsized != 2 || all.Bytes != 0 {
			t.Errorf("the totals are %+v", all)
		}
		if back := b.restoreAll(); back.Files.Done != 2 {
			t.Errorf("got %q", b.problems(back.ID))
		}
		b.wantNoRest("back")
	})
}

// If only a part of a folder comes back, the numbers of all of it say nothing about the rest. A file is there or not.
func TestStoreCountsNoRestOfAWayBack(t *testing.T) {
	eachWay(t, func(b *bench, v *server, way wire.Way) {
		t := b.t
		before := album(v)
		tr := b.finish(b.remove(at(there, "b/one.txt"), at(there, "b/photos")).ID)
		b.files.set(func() {
			for _, path := range []string{"b/one.txt", "b/photos"} {
				place, name := b.entryPlace(path), ""
				if path == "b/photos" {
					name = "/a.jpg"
				}
				if way == wire.WayVersions {
					place = path
				}
				v.kept[place+name] = true
			}
		})
		back := b.finish(b.putBack(tr.ID).ID)
		if back.Files.Failed != 2 {
			t.Errorf("got %+v", back)
		}
		if e := b.entry("b/photos"); e.Problem == nil || e.Objects != nil || e.Size != nil {
			t.Errorf("got %+v with %v files and %v bytes", e, value(e.Objects), value(e.Size))
		}
		b.wantCounted("a file", "b/one.txt", before["b/one.txt"])
		b.files.set(func() { clear(v.kept) })
		if back = b.tryAgain(back.ID); back.Files.Done != 2 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, %q", back, b.problems(back.ID))
		}
		b.wantAll(there, before)
		b.wantNoRest("back")
	})
}

// What was chosen inside of a folder goes too if a file has the name of the folder, and only the file was chosen.
func TestStoreChosenBesideAFileOfItsFolder(t *testing.T) {
	eachWay(t, func(b *bench, v *server, _ wire.Way) {
		t := b.t
		album(v)
		v.put("b/photos", "a file")
		chosen := []wire.Source{
			{Location: at(there, "b/photos"), Kind: wire.File}, {Location: at(there, "b/photos/a.jpg"), Kind: wire.File},
			{Location: at(there, "b/photos/c"), Kind: wire.Folder}, {Location: at(there, "b/photos/c/d.jpg"), Kind: wire.File},
		}
		tr := b.finish(b.request(wire.NewTransfer{Operation: wire.OperationDelete, Sources: chosen}).ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) {
			t.Errorf("got %+v, %q", tr.Files, b.problems(tr.ID))
		}
		want := map[string]string{}
		for _, path := range []string{"b/photos/b.jpg", "b/photos/f.jpg", "b/one.txt", "b/other/x"} {
			want[path] = "content of " + path
		}
		if got := b.outside(there); !maps.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}
