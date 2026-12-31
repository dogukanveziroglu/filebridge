package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"modernc.org/sqlite"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	here  = "local"
	there = "c_1"
)

// bench is a queue with a fake world around it. It has to be made inside of synctest.Test,
// so that its time only passes when nothing else happens.
type bench struct {
	*Service
	t     *testing.T
	dir   string
	db    *state.DB
	files *fakeFiles
	// prepare is called before the queue opens the database again.
	prepare func()
	layer   *layer   // see withLenses
	room    int64    // see Service.room; it counts from the next crash on
	told    []string // what the user has read about the copies that stay, see accounts
}

func newBench(t *testing.T, connections ...string) *bench {
	t.Helper()
	if connections == nil {
		connections = []string{here, there}
	}
	b := &bench{t: t, dir: t.TempDir(), files: newFake(connections...)}
	b.open()
	t.Cleanup(b.close)
	return b
}

func (b *bench) open() {
	b.t.Helper()
	db, err := teststate.Open(b.dir)
	if err != nil {
		b.t.Fatal(err)
	}
	b.db = db
	if b.prepare != nil {
		b.prepare()
	}
	files, places := Files(b.files), Places(OnePlace{})
	if b.layer != nil {
		files, places = b.layer, b.layer
	}
	b.files.set(func() { b.files.pausedNow = nil }) // that of the last engine
	b.Service, err = open(b.db, files, places, slog.New(slog.DiscardHandler), cmp.Or(b.room, MostObjects))
	if err != nil {
		b.t.Fatal(err)
	}
	service := b.Service
	b.files.set(func() {
		b.files.service, b.files.pausedNow = service, func() bool { return service.Paused().Paused }
	})
}

func (b *bench) close() {
	if err := b.Close(context.Background()); err != nil {
		b.t.Error(err)
	}
	if err := b.db.Close(); err != nil {
		b.t.Error(err)
	}
}

func at(connection, path string) wire.Location {
	return wire.Location{Connection: connection, Path: path}
}

func (b *bench) create(onConflict string, target wire.Location, sources ...wire.Location) wire.Transfer {
	b.t.Helper()
	t, err := b.Create(b.t.Context(), wire.NewTransfer{Sources: wire.Sources(sources...), Target: &target, OnConflict: onConflict})
	if err != nil {
		b.t.Fatal(err)
	}
	return t
}

// On a full disk nothing can be written down. The code says that it can work later: a page then keeps the files that it has handed over.
func TestCreateOnAFullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		n := wire.NewTransfer{Target: new(at(there, "")), Origin: "drop:d_1"}
		for i := range 500 {
			n.Sources = append(n.Sources, wire.Source{Location: at(here, fmt.Sprintf("%0100d", i))})
		}
		b.mustWrite("PRAGMA max_page_count = 1") // it cannot grow
		if _, err := b.Create(t.Context(), n); wire.CodeOf(err) != wire.CodeNoRoom || !state.IsFull(err) {
			t.Errorf("got %v, want %s", err, wire.CodeNoRoom)
		}
		if _, err := b.From(t.Context(), n.Origin); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("something is left of it: %v", err)
		}
		b.mustWrite("PRAGMA max_page_count = 1000000")
		if _, err := b.Create(t.Context(), n); err != nil {
			t.Errorf("with room again: %v", err)
		}
	})
}

func (b *bench) get(id string) wire.Transfer {
	b.t.Helper()
	t, err := b.Get(b.t.Context(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return t
}

// until waits for a transfer.
func (b *bench) until(id, what string, ok func(wire.Transfer) bool) wire.Transfer {
	b.t.Helper()
	begin := time.Now()
	for {
		t := b.get(id)
		if ok(t) {
			return t
		}
		if time.Since(begin) > 24*time.Hour {
			b.t.Fatalf("the transfer is never %s: %+v, %+v", what, t, t.Reason)
		}
		time.Sleep(min(50*time.Millisecond+time.Since(begin)/20, time.Minute))
	}
}

func (b *bench) finish(id string) wire.Transfer {
	b.t.Helper()
	return b.until(id, "finished", func(t wire.Transfer) bool { return t.State == wire.TransferFinished })
}

func (b *bench) items(id string, state wire.ItemState) []wire.TransferItem {
	b.t.Helper()
	page, err := b.Items(b.t.Context(), id, state, "")
	if err != nil {
		b.t.Fatal(err)
	}
	return page.Items
}

// wantTree compares everything at a connection.
func (b *bench) wantTree(connection string, want map[string]string) {
	b.t.Helper()
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	if got := b.files.servers[connection].tree(); !maps.Equal(got, want) {
		b.t.Errorf("%s has\n%v, want\n%v", connection, got, want)
	}
}

// stills has until when the disk with a database stands still, by its folder.
var stills sync.Map

func init() {
	sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, dsn string) error {
		c.(sqlite.HookRegisterer).RegisterCommitHook(func() int32 {
			stills.Range(func(dir, until any) bool {
				if strings.Contains(dsn, dir.(string)) {
					time.Sleep(time.Until(until.(time.Time)))
				}
				return true
			})
			return 0
		})
		return nil
	})
}

// standsStill says that no flush to the disk of this computer ends within a time.
func (b *bench) standsStill(d time.Duration) {
	dir := filepath.ToSlash(b.dir) + "/"
	stills.Store(dir, time.Now().Add(d))
	b.t.Cleanup(func() { stills.Delete(dir) })
}

// crash ends the engine as a power failure would: from now on nothing is written, neither to
// the database nor to a server. Then the engine starts again.
func (b *bench) crash() {
	b.t.Helper()
	b.files.set(func() { b.files.dead = true; b.files.era++ })
	if err := b.db.Close(); err != nil {
		b.t.Error(err)
	}
	if err := b.Close(context.Background()); err != nil {
		b.t.Error(err)
	}
	b.files.set(func() { b.files.dead = false })
	b.open()
}

// before calls do at every call whose name begins with prefix. If do fails, the call fails.
// Otherwise everything stays as it was.
func (f *fakeFiles) before(prefix string, do func() error) {
	f.set(func() {
		hook := f.hook
		f.hook = func(ctx context.Context, call string) error {
			if strings.HasPrefix(call, prefix) {
				if err := do(); err != nil {
					return err
				}
			}
			if hook == nil {
				return nil
			}
			return hook(ctx, call)
		}
	})
}

// failing makes the calls whose name begins with prefix fail, as often as n says.
func (f *fakeFiles) failing(prefix string, n int, err error) {
	f.before(prefix, func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if n > 0 {
			n--
			return err
		}
		return nil
	})
}

// waiting makes the calls whose name begins with prefix take a second. Without it, nothing takes
// any time, and the queue can have ended a transfer before the test asks about it.
func (f *fakeFiles) waiting(prefix string) {
	f.before(prefix, func() error {
		time.Sleep(time.Second)
		return nil
	})
}

// set changes the world while the queue is running.
func (f *fakeFiles) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// count returns how many calls so far began with prefix.
func (f *fakeFiles) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// temporary returns the unfinished uploads at all servers, without the markers.
func (f *fakeFiles) temporary() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, v := range f.servers {
		for path, d := range v.files {
			if strings.HasSuffix(path, ".partial") && d.text != markerText {
				names = append(names, path)
			}
		}
	}
	return names
}

func wantCode(t *testing.T, err error, want wire.Code) *wire.Error {
	t.Helper()
	var e *wire.Error
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
	return e
}

func one[T any](t *testing.T, items []T) T {
	t.Helper()
	if len(items) != 1 {
		t.Fatalf("got %d items, want one: %+v", len(items), items)
	}
	return items[0]
}

func TestCopyFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		source.put("docs/a.txt", "content of a")
		source.put("docs/deep/er/b.txt", "content of b, which is longer")
		source.put("docs/empty/", "")
		source.put("docs/nothing.txt", "")
		b.files.servers[there].put("backup/old.txt", "old")

		tr := b.create("", at(there, "backup"), at(here, "docs"))
		tr = b.finish(tr.ID)
		if tr.Files != (wire.FileCounts{Total: 3, Done: 3}) || tr.Bytes != (wire.ByteCounts{Total: 41, Done: 41}) || !tr.Scanned || tr.FinishedAt == nil {
			t.Errorf("got %+v", tr)
		}
		b.wantTree(there, map[string]string{
			"backup/": "", "backup/old.txt": "old", "backup/docs/": "", "backup/docs/a.txt": "content of a", "backup/docs/deep/": "",
			"backup/docs/deep/er/": "", "backup/docs/deep/er/b.txt": "content of b, which is longer", "backup/docs/empty/": "", "backup/docs/nothing.txt": "",
		})
		for _, it := range b.items(tr.ID, "") {
			if it.State != wire.ItemDone || it.Verified != "readback" || it.Bytes != *it.Size {
				t.Errorf("got %+v", it)
			}
		}
	})
}

// Names and times go through the database and have to come back unchanged, or the copy would
// look for another file.
func TestOddNamesAndTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		source := b.files.servers[here]
		times := []time.Time{{}, time.Date(1601, 1, 1, 0, 0, 0, 1, time.UTC), time.Date(12345, 1, 1, 0, 0, 0, 999999999, time.UTC), time.Unix(-1, 5)}
		want := map[string]string{"d/": ""}
		for i, name := range []string{"\xff\xfe", "a\x00b", "%d ' \" ? *", " ", "\n", "e\u0301", "\u00e9"} {
			source.put("d/"+name, name)
			source.files["d/"+name].mtime = times[i%len(times)]
			want["d/"+name] = name
		}
		// The first of the last two is the same name for many servers.
		delete(want, "d/\u00e9")
		want["d/\u00e9 (2)"] = "\u00e9"
		tr := b.finish(b.create("", at(there, ""), at(here, "d")).ID)
		if tr.Files.Done != 7 {
			t.Errorf("got %+v, %+v", tr.Files, b.items(tr.ID, wire.ItemFailed))
		}
		b.wantTree(there, want)
	})
}
