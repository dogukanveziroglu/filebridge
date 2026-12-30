package walk

import (
	"encoding/json"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The web screens have the same table.
func TestNames(t *testing.T) {
	table, err := os.ReadFile("../../ui/src/lib/match.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text, Name string
		Fits       bool
	}
	if err := json.Unmarshal(table, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, test := range cases {
		if fits, isKnown := newFinder(wire.Find{Name: test.Text}).fits(wire.Entry{Name: test.Name, Kind: wire.File}); fits != test.Fits || !isKnown {
			t.Errorf("%q and %q: %v, %v", test.Text, test.Name, fits, isKnown)
		}
	}
}

func TestFilters(t *testing.T) {
	noon := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	before, after, ten := noon.Add(-time.Hour), noon.Add(time.Hour), int64(10)
	file := wire.Entry{Name: "a", Kind: wire.File, Size: &ten, MTime: &noon}
	folder := wire.Entry{Name: "b", Kind: wire.Folder, MTime: &noon}
	link := wire.Entry{Name: "c", Kind: wire.Link}
	bare := wire.Entry{Name: "d", Kind: wire.File}
	for name, test := range map[string]struct {
		find                     wire.Find
		file, folder, link, bare string // yes, no, or empty if nobody knows
	}{
		"all":             {wire.Find{}, "yes", "yes", "yes", "yes"},
		"files":           {wire.Find{Kind: wire.File}, "yes", "no", "no", "yes"},
		"folders":         {wire.Find{Kind: wire.Folder}, "no", "yes", "no", "no"},
		"larger":          {wire.Find{Larger: new(int64(9))}, "yes", "no", "no", ""},
		"not larger":      {wire.Find{Larger: &ten}, "no", "no", "no", ""},
		"smaller":         {wire.Find{Smaller: new(int64(11))}, "yes", "no", "no", ""},
		"not smaller":     {wire.Find{Smaller: &ten}, "no", "no", "no", ""},
		"after":           {wire.Find{After: &noon}, "yes", "yes", "no", ""},
		"not after":       {wire.Find{After: &after}, "no", "no", "no", ""},
		"before":          {wire.Find{Before: &after}, "yes", "yes", "no", ""},
		"not before":      {wire.Find{Before: &noon}, "no", "no", "no", ""},
		"between":         {wire.Find{After: &before, Before: &after}, "yes", "yes", "no", ""},
		"the other name":  {wire.Find{Name: "x", After: &before}, "no", "no", "no", "no"},
		"a size, no time": {wire.Find{Larger: new(int64(1)), Before: &before}, "no", "no", "no", ""},
	} {
		f := newFinder(test.find)
		for _, one := range []struct {
			entry wire.Entry
			want  string
		}{{file, test.file}, {folder, test.folder}, {link, test.link}, {bare, test.bare}} {
			fits, isKnown := f.fits(one.entry)
			if got := map[bool]string{true: "yes", false: "no"}[fits]; isKnown && got != one.want || !isKnown && one.want != "" {
				t.Errorf("%s: %s is %s, known %v", name, one.entry.Name, got, isKnown)
			}
		}
	}
}

// The list of a store says when it has got a file, and that of an FTP server the same in a time that nobody knows. A hit is shown as it was
// listed, because the queue compares it with that later.
func TestListedTimes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.stores["c_s3"] = true
		day := func(n int) *time.Time { return new(time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC)) }
		for _, folder := range []string{"c_s3:", "c_ftp:"} {
			b.folders[folder] = wire.Listing{Complete: true, Entries: []wire.Entry{
				{Name: "old", Path: "old", Kind: wire.File, Listed: day(1)}, {Name: "new", Path: "new", Kind: wire.File, Listed: day(20)}, {Name: "bare", Path: "bare", Kind: wire.File},
			}}
		}
		w, hits := b.finish(b.start(find(wire.Find{After: day(10)}, "c_s3:")))
		if b.wantHits(hits, "c_s3:new"); w.Unknown != 1 {
			t.Errorf("in a store, nobody knows the time of %d files", w.Unknown)
		}
		w, hits = b.finish(b.start(find(wire.Find{Before: day(10)}, "c_ftp:")))
		if b.wantHits(hits); w.Unknown != 3 {
			t.Errorf("at an FTP server, nobody knows the time of %d files", w.Unknown)
		}
		w = b.start(find(wire.Find{Name: "new", After: day(10)}, "c_s3:"))
		time.Sleep(time.Second)
		if w = b.get(w.ID, ""); len(w.Hits) != 1 || w.Hits[0].MTime != nil {
			t.Errorf("got %+v", w.Hits)
		}
	})
}

func TestHiddenNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		for _, place := range []string{"c_1:a", "c_1:.a", "c_1:.config/a", "c_1:docs/.git/a", "c_1:docs/a"} {
			b.put(place, 1)
		}
		_, hits := b.finish(b.start(find(wire.Find{Name: "a"}, "c_1:")))
		b.wantHits(hits, "c_1:a", "c_1:docs/a")
		_, hits = b.finish(b.start(find(wire.Find{Name: "a", Hidden: true}, "c_1:")))
		b.wantHits(hits, "c_1:a", "c_1:.a", "c_1:.config/a", "c_1:docs/.git/a", "c_1:docs/a")
		_, hits = b.finish(b.start(find(wire.Find{Name: "a"}, "c_1:.config"))) // who begins there has seen it
		b.wantHits(hits, "c_1:.config/a")
	})
}
