package volume

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Fronts whose client reads no more than the size that it was told have to find that out first.
func TestIsUnmeasured(t *testing.T) {
	size, at := int64(0), time.Date(2026, 12, 24, 18, 0, 7, 0, time.UTC)
	for _, test := range []struct {
		entry   wire.Entry
		isWhole bool
		want    bool
	}{
		{wire.Entry{Kind: wire.File, MTime: &at}, false, true},
		{wire.Entry{Kind: wire.File}, false, true},
		{wire.Entry{Kind: wire.File, Size: &size, MTime: &at}, false, false},
		{wire.Entry{Kind: wire.File, Size: &size, MTime: &at}, true, false},
		{wire.Entry{Kind: wire.Folder}, false, false},
	} {
		if n := nodeOf("a", test.entry, time.Now(), test.isWhole); n.IsUnmeasured() != test.want {
			t.Errorf("%+v: %v", n, n.IsUnmeasured())
		}
	}
}

// What programs do not see, and what they see in another way.
func TestCoreNames(t *testing.T) {
	const id = "abcdefghijklmnopqrstuvwx27"
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		for _, path := range []string{"README", "readme", "docs/a", "two␊lines", ".Trashes", ".Trash-1x", "docs/.Trash/kept", "docs/.Trash-1000/kept",
			"fb-notes.partial", "filebridge-trash", // a file with that name is none of ours
			".Trash/no", ".Trash-1000/no", ".filebridge-trash/op/no", "docs/filebridge-trash-op/no", "fb-" + id + ".partial", ".fb-" + id + ".partial"} {
			b.put(path, path)
		}
		b.put("a link", "").kind = wire.Link
		b.put("a pipe", "").kind = wire.Special
		want := []string{".Trash-1x", ".Trashes", "README", "docs", "fb-notes.partial", "filebridge-trash", "readme", "two\nlines"}
		if got, err := b.names(""); err != nil || !slices.Equal(got, want) {
			t.Errorf("got %q, %v", got, err)
		}
		if got, err := b.names("docs"); err != nil || !slices.Equal(got, []string{".Trash", ".Trash-1000", "a"}) {
			t.Errorf("docs has %q, %v", got, err)
		}
		for _, name := range []string{".Trash", ".Trash-1000", ".filebridge-trash", "fb-" + id + ".partial", "a link", "a pipe", "Readme", "two␊lines", "", ".", "..", "a/b", "a\x00", strings.Repeat("x", 1025)} {
			if n, err := b.find(strings.ReplaceAll(name, "/", "\x01")); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("%.40q: got %+v, %v", name, n, err)
			}
		}
		if n := b.mustFind("two\nlines"); n.Path != "two␊lines" {
			t.Errorf("the path is %q", n.Path)
		}
		b.reads("two\nlines", "two␊lines")
		if b.warnings != nil {
			t.Errorf("got the warnings %q", b.warnings)
		}
	})
}

// A name that programs cannot get is a list that is not complete, or a program that mirrors it would delete its copy.
func TestCoreUnusableNames(t *testing.T) {
	for what, names := range map[string][]string{
		"a slash":        {"a/b"},
		"a dot":          {"."},
		"two dots":       {".."},
		"a zero":         {"a\x00b"},
		"too long":       {strings.Repeat("x", 1025)},
		"two of the one": {"a␊b", "a\nb"},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			listing := wire.Listing{Entries: []wire.Entry{{Name: "good", Kind: wire.Folder}}}
			for _, name := range names {
				listing.Entries = append(listing.Entries, wire.Entry{Name: name, Kind: wire.Folder})
			}
			b.common.files = coreListing{b.coreServer, listing}
			got, err := b.names("")
			if !slices.Equal(got, []string{"good"}) || !isCode(err, wire.CodeRemoteError) || len(b.warnings) != 1 {
				t.Errorf("%s: got %q, %v, %q", what, got, err, b.warnings)
			}
			if _, err := b.View.Look(t.Context(), b.Root(), "a\nb"); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("%s: got %v", what, err)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put(strings.Repeat("x", 1024), "long")
		b.reads(strings.Repeat("x", 1024), "long")
	})
}

// coreListing says the same of every folder.
type coreListing struct {
	Files
	listing wire.Listing
}

func (l coreListing) List(context.Context, wire.Location) (wire.Listing, error) {
	return l.listing, nil
}

func TestCoreListsThatAreNotComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("failed/a", "a")
		b.put("lost/a", "a")
		b.put("vague/a", "a")
		b.fails["failed"] = wire.Errorf(wire.CodeRemoteError, "broken")
		b.lost["lost"] = "the server has skipped a line"
		if got, err := b.names("failed"); got != nil || !isCode(err, wire.CodeRemoteError) || !strings.Contains(err.Error(), "broken") {
			t.Errorf("an error is %q, %v", got, err)
		}
		if got, err := b.names("lost"); !slices.Equal(got, []string{"a"}) || !isCode(err, wire.CodeRemoteError) {
			t.Errorf("a list with something missing is %q, %v", got, err)
		}
		if len(b.warnings) != 1 || !strings.Contains(b.warnings[0], "lost") || !strings.Contains(b.warnings[0], "the server has skipped a line") {
			t.Errorf("got the warnings %q", b.warnings)
		}
		if _, err := b.find("lost/b"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("a name that is not in such a list is %v", err)
		}
		b.reads("lost/a", "a")
		b.common.files = coreListing{b.coreServer, wire.Listing{Complete: false, Warnings: []string{"FTP proves nothing"}, Entries: []wire.Entry{{Name: "a", Kind: wire.Folder}}}}
		if got, err := b.names("vague"); !slices.Equal(got, []string{"a"}) || err != nil {
			t.Errorf("a list that nobody can prove is %q, %v", got, err)
		}
	})
}

// In a folder that nobody may list, a look asks for the one name.
func TestCoreFolderThatNobodyMayList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("home/ada/a", "a")
		b.fails["home"] = wire.Errorf(wire.CodeRemoteDenied, "no")
		if got, err := b.names("home"); got != nil || !isCode(err, wire.CodeRemoteDenied) {
			t.Errorf("got %q, %v", got, err)
		}
		b.reads("home/ada/a", "a")
		b.reads("home/ada/a", "a")
		if n := b.count("look "); n != 1 {
			t.Errorf("the server was asked %d times", n)
		}
		if _, err := b.find("home/bob"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("got %v", err)
		}
		if _, err := b.find("home/two\nlines"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("got %v", err)
		}
	})
}

// How long lists, missing names, errors and the space are remembered.
func TestCoreRemembers(t *testing.T) {
	const ms = time.Millisecond
	for _, test := range []struct {
		took                 time.Duration
		all, missing, failed time.Duration
	}{
		{0, 5 * time.Second, time.Second, 2 * time.Second},
		{100 * ms, 5 * time.Second, time.Second, 2 * time.Second},
		{2 * time.Second, 20 * time.Second, 4 * time.Second, 2 * time.Second},
		{25 * time.Second, 2 * time.Minute, 50 * time.Second, 2 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("a", "a")
			b.delay = test.took
			asks := func(what string, after time.Duration, wants bool, ask func()) {
				t.Helper()
				time.Sleep(after)
				before := b.count("list ")
				ask()
				if did := b.count("list ") > before; did != wants {
					t.Errorf("%v: %s after %v more: asked %v", test.took, what, after, did)
				}
			}
			list := func() { b.names("") }
			look := func(name string) func() { return func() { b.find(name) } }
			asks("a list", 0, true, list)
			asks("a name that is there", 0, false, look("a"))
			asks("a list", test.all-ms, false, list)
			asks("a name that is there", 0, false, look("a"))
			asks("a list", ms, true, list)
			asks("a name that is missing", test.missing-ms, false, look("b"))
			asks("a name that is missing", 2*ms, true, look("b"))
			asks("a name that is there", 0, false, look("a"))
			b.set(func() { b.fails[""] = wire.Errorf(wire.CodeRemoteError, "broken") })
			asks("a broken list", test.all, true, list)
			asks("a broken list", test.failed-ms, false, list)
			asks("a broken list", ms, true, list)
			b.gates.shut(nil) // it has opened
			b.set(func() { delete(b.fails, "") })
			asks("a broken list after the gate has opened", 0, true, list)
			asks("a list", 0, false, list)
			b.gates.shut(nil)
			asks("a list after the gate has opened", 0, false, list)
			b.common.Forget()
			asks("a list after the connection has changed", 0, true, list)
		})
	}
}

func TestCoreSpace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		total, free := int64(100), int64(40)
		b.space = wire.Space{Total: &total, Free: &free}
		is := func(what string, wantFree int64, longest time.Duration, wantCalls int) {
			t.Helper()
			begun := time.Now()
			got := b.View.Space(t.Context())
			if took := time.Since(begun); took > longest {
				t.Errorf("%s: it took %v", what, took)
			}
			if wantFree < 0 && got.Free != nil || wantFree >= 0 && (got.Free == nil || *got.Free != wantFree) {
				t.Errorf("%s: got %+v", what, got)
			}
			if n := b.count("space "); n != wantCalls {
				t.Errorf("%s: %d calls", what, n)
			}
		}
		b.freeze("")
		is("a frozen server", -1, 2*time.Second, 1)
		is("a frozen server", -1, 2*time.Second, 1)
		b.thaw("")
		synctest.Wait()
		is("after that", 40, 0, 1)
		less := int64(10)
		b.set(func() { b.space.Free = &less })
		time.Sleep(59 * time.Second)
		is("the same", 40, 0, 1)
		time.Sleep(2 * time.Second)
		is("a minute later", 10, 0, 2)
		time.Sleep(61 * time.Second)
		b.freeze("")
		is("the last one", 10, 2*time.Second, 3)
	})
	// The volume is mounted while its server waits for a password, and then the user types it.
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		free := int64(40)
		b.space = wire.Space{Free: &free}
		b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "wrong password"})
		if got := b.View.Space(t.Context()); got.Free != nil {
			t.Errorf("without a password: %+v", got)
		}
		time.Sleep(time.Second)
		b.gates.shut(nil)
		time.Sleep(3 * time.Second)
		if got := b.View.Space(t.Context()); got.Free == nil {
			t.Error("with the right password nobody knows the space")
		}
		// A server that has no answer is not asked all the time.
		b.fails[""] = wire.Errorf(wire.CodeRemoteError, "it does not know the command")
		time.Sleep(2 * time.Minute)
		before := b.count("space ")
		for range 50 {
			b.View.Space(t.Context())
			time.Sleep(time.Second)
		}
		if n := b.count("space ") - before; n != 1 {
			t.Errorf("a server that does not say it was asked %d times", n)
		}
		if got := b.View.Space(t.Context()); got.Free != nil {
			t.Errorf("it still has %d bytes, which the server has said before", *got.Free)
		}
	})
	// The user leads the connection to another server, and the last answer of the old one is still on its way then. It can also be the one
	// below an encrypted folder.
	for _, changed := range []string{"c_1", "c_below"} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			if changed != "c_1" {
				b.room.Connection, b.room.Way = changed, "c_1\nc_between\n"+changed
			}
			free := int64(1000)
			b.space = wire.Space{Free: &free}
			is := func(what string, want int64, wantCalls int) {
				t.Helper()
				got := b.View.Space(t.Context())
				if got.Free == nil && want >= 0 || got.Free != nil && *got.Free != want {
					t.Errorf("%s: got %+v", what, got)
				}
				if n := b.count("space "); n != wantCalls {
					t.Errorf("%s: %d calls", what, n)
				}
			}
			leads := func(free int64) {
				b.set(func() { b.space.Free = &free })
				time.Sleep(time.Second)
				b.common.Forget(changed)
				time.Sleep(time.Second)
			}
			is("the first server", 1000, 1)
			time.Sleep(time.Second)
			b.common.Forget("c_2")
			time.Sleep(time.Second)
			is("after a change of another connection", 1000, 1)
			leads(1)
			is("another server", 1, 2)
			leads(2)
			b.freeze("")
			is("one that does not answer", -1, 3)
			leads(3)
			is("one more, while nobody knows anything", -1, 3)
			b.thaw("")
			synctest.Wait()
			is("after the late answer", 3, 4)
			// But after a sleep, an outage or an answer about a server key, it is still the same server, and a program that asks before it copies
			// something would take "unknown" for a lot of room.
			b.freeze("")
			b.common.Sleep(true)
			time.Sleep(time.Hour)
			b.common.Sleep(false)
			is("after a sleep", 3, 5)
			time.Sleep(time.Minute)
			b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "the server did not answer in time"})
			time.Sleep(time.Minute)
			b.common.Forget("")
			is("while the server is away", 3, 5)
			b.gates.shut(nil)
			time.Sleep(3 * time.Second)
			is("when it is back, and slow", 3, 6)
		})
	}
}

// A shell that looks for a name such as .git makes a list. Whoever wants a name that is known does not wait for that.
func TestCoreListBehindAMissingName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a", "a")
		b.delay = time.Second
		b.names("")
		time.Sleep(3 * time.Second)
		go b.find(".git")
		synctest.Wait()
		before := time.Now()
		if _, err := b.find("a"); err != nil || time.Since(before) != 0 || b.count("list ") != 2 {
			t.Errorf("got %v after %v and %d lists", err, time.Since(before), b.count("list "))
		}
	})
}

// Everybody who asks for the same folder at the same time gets the same list.
func TestCoreSameList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		b.delay = time.Second
		var all sync.WaitGroup
		for range 50 {
			all.Go(func() { b.reads("docs/a", "a") })
		}
		all.Wait()
		if n := b.count("list "); n != 2 {
			t.Errorf("%d lists", n)
		}
	})
}

// The kernel asks for each name of a folder up to four times.
func TestCoreManyNames(t *testing.T) {
	const names = 250_000
	b := newCoreBench(t, "") // with the real clock, in which nobody changes anything
	listing := wire.Listing{Complete: true}
	for i := range names {
		size, mtime := int64(i), time.Unix(int64(i), 0)
		listing.Entries = append(listing.Entries, wire.Entry{Name: fmt.Sprintf("file %d", i), Kind: wire.File, Size: &size, MTime: &mtime})
	}
	calls := 0
	b.common.files = coreCounted{coreListing{b.coreServer, listing}, &calls}
	dir := Node{Kind: wire.Folder, Path: "many"}
	if all, err := b.View.List(t.Context(), dir); err != nil || len(all) != names {
		t.Fatal(len(all), err)
	}
	b.common.mu.Lock()
	for _, l := range b.common.lists { // however slow this computer is
		l.ended = l.ended.Add(time.Hour)
	}
	b.common.mu.Unlock()
	for i := range names {
		if n, err := b.View.Look(t.Context(), dir, fmt.Sprintf("file %d", i)); err != nil || n.Size != int64(i) {
			t.Fatal(n, err)
		}
	}
	if calls != 1 {
		t.Errorf("%d lists", calls)
	}
	// The next one drives it out, and then only 200,000 names stay.
	b.common.files = b.coreServer
	b.put("few/a", "a")
	b.names("few")
	if n := b.common.names; n > 10 {
		t.Errorf("%d names are left", n)
	}
}

type coreCounted struct {
	Files
	calls *int
}

func (l coreCounted) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	*l.calls++
	return l.Files.List(ctx, at)
}

func TestCoreForgetsTheOldestLists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		listing := wire.Listing{Complete: true}
		for i := range 50_000 {
			listing.Entries = append(listing.Entries, wire.Entry{Name: fmt.Sprint(i), Kind: wire.Folder})
		}
		calls := 0
		b.common.files = coreCounted{coreListing{b.coreServer, listing}, &calls}
		list := func(path string, want int) {
			t.Helper()
			if _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: path}); err != nil || calls != want {
				t.Errorf("%s: %d lists and not %d, %v", path, calls, want, err)
			}
		}
		list("1", 1)
		list("2", 2)
		list("3", 3)
		list("1", 3)
		list("4", 4) // now "2" has to go
		list("1", 4)
		list("3", 4)
		list("4", 4)
		list("2", 5)
	})
}

// A dead folder at a healthy server.
func TestCoreSilentFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("dead/deep/a", "a")
		b.put("good/a", "a")
		b.reads("dead/deep/a", "a")
		b.freeze("dead")
		time.Sleep(time.Minute)
		begun := time.Now()
		takes := func(what string, want time.Duration, do func() error) {
			t.Helper()
			before := time.Now()
			if err := do(); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("%s: got %v", what, err)
			}
			if took := time.Since(before); took != want {
				t.Errorf("%s took %v", what, took)
			}
		}
		list := func(path string) func() error {
			return func() error { _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: path}); return err }
		}
		takes("the first one", 30*time.Second, list("dead"))
		takes("the next one", 0, list("dead"))
		takes("a look", 0, func() error { _, err := b.find("dead/a"); return err })
		takes("something in it", 0, list("dead/deep"))
		b.reads("good/a", "a")
		time.Sleep(29 * time.Second)
		takes("still", 0, list("dead"))
		if n := b.count("list dead"); n != 3 { // two before it was dead
			t.Errorf("%d lists", n)
		}
		// Then one program tries again. The first list still goes on, and whichever comes first counts.
		time.Sleep(time.Until(begun.Add(70 * time.Second)))
		takes("a minute later", 30*time.Second, list("dead"))
		takes("the one after that", 0, list("dead"))
		time.Sleep(40 * time.Second)
		var all sync.WaitGroup
		all.Go(func() {
			if got, err := b.names("dead"); err != nil || len(got) != 1 {
				t.Errorf("got %q, %v", got, err)
			}
		})
		time.Sleep(time.Second)
		b.thaw("dead")
		all.Wait()
		if n := b.count("list dead"); n != 5 {
			t.Errorf("%d lists", n)
		}
	})
}

// If the gate is still shut, it is the server that is silent. When that is back, nobody has to wait until a memory has faded.
func TestCoreSilentServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		b.mustFind("docs/a")
		b.freeze("")
		time.Sleep(time.Minute)
		if _, err := b.names("docs"); !isCode(err, wire.CodeRemoteTimeout) {
			t.Error(err)
		}
		b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "the reason of the gate"})
		time.Sleep(3 * time.Second)
		if _, err := b.names("docs"); err == nil || !strings.Contains(err.Error(), "the reason of the gate") {
			t.Error(err)
		}
		// The request from before hangs for ever.
		b.set(func() { delete(b.hangs, "") })
		b.gates.shut(nil)
		if got, err := b.names("docs"); err != nil || len(got) != 1 {
			t.Errorf("got %q, %v", got, err)
		}
	})
}

// The first answer after an outage can be there before the gate says that it is open. Whoever asks for something else then does not wait
// for the call of another program from before the outage, which never gets an answer.
func TestCoreAnswerBeforeTheGateOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		for _, path := range []string{"first", "second", "third"} {
			b.put(path+"/a", "a")
		}
		b.put("fourth/a", "a").noSize = true
		file, unknown := b.mustFind("third/a"), b.mustFind("fourth/a")
		time.Sleep(time.Minute)
		for what, answer := range map[string]func() error{
			"a list": func() error { _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "first"}); return err },
			"a file": func() error { _, err := b.View.Open(t.Context(), file); return err },
			"a file without a size": func() error {
				if _, err := b.View.Open(t.Context(), unknown); !isCode(err, wire.CodeChanged) {
					return fmt.Errorf("got %w", err)
				}
				return nil
			},
		} {
			b.freeze("")
			old := make(chan struct{})
			go func() {
				defer close(old)
				_, _ = b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "second"})
			}()
			time.Sleep(time.Second)
			b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "no answer"})
			time.Sleep(5 * time.Second)
			b.set(func() { delete(b.hangs, "") })
			b.gates.mu.Lock()
			b.gates.reason = nil // and nobody has heard of it yet
			b.gates.mu.Unlock()
			if err := answer(); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			begun := time.Now()
			if _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "second"}); err != nil || time.Since(begun) != 0 {
				t.Errorf("after %s: %v after %v", what, err, time.Since(begun))
			}
			<-old
			b.gates.shut(nil)
			time.Sleep(10 * time.Minute)
		}
	})
}

// joinedGates and joinedServer are for a connection in which each folder of the root is at a server of its own. Only that of "off" goes away.
type joinedGates struct{ *coreGates }

func (g joinedGates) Shut(at wire.Location) *wire.ErrorPayload {
	if !strings.HasPrefix(at.Path, "off") {
		return nil
	}
	return g.coreGates.Shut(at)
}

func (g joinedGates) Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error {
	if g.Shut(at) == nil {
		return (&coreGates{}).Ask(ctx, at, call)
	}
	return g.coreGates.Ask(ctx, at, call)
}

type joinedServer struct{ *coreServer }

func (s joinedServer) Room(at wire.Location) Room {
	room := s.coreServer.Room(at)
	if part, _, _ := strings.Cut(at.Path, "/"); part != "" {
		room.Connection = "c_" + part
		room.Way = at.Connection + "\n" + room.Connection
	}
	return room
}

func newJoinedBench(t *testing.T) *coreBench {
	b := newCoreBench(t, "")
	b.common.gates, b.common.files = joinedGates{b.gates}, joinedServer{b.coreServer}
	return b
}

// One part of a joined connection was away, or the user has changed it. Nobody waits there for the call of another program from before that, as
// with every other server. What the root and the other parts have answered meanwhile says nothing about it, whoever was asked first.
func TestCoreOutageOfAPart(t *testing.T) {
	type test struct {
		opened    string // before it, with spaces
		isChanged bool
	}
	for _, test := range []test{{"on off", false}, {"on", false}, {"off", false}, {"", false}, {"on off", true}, {"off", true}} {
		t.Run(fmt.Sprintf("%+v", test), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newJoinedBench(t)
				b.put("off/docs/a", "a")
				b.put("on/a", "a")
				list := func(path string) ([]Named, error) {
					return b.View.List(t.Context(), Node{Kind: wire.Folder, Path: path})
				}
				lists := func(paths ...string) {
					for _, path := range paths {
						if _, err := list(path); err != nil {
							t.Fatal(err)
						}
					}
				}
				lists(strings.Fields(test.opened)...)
				time.Sleep(time.Minute) // so that these lists are too old
				b.freeze("off")
				old := make(chan struct{})
				go func() {
					defer close(old)
					_, _ = list("off/docs")
				}()
				time.Sleep(time.Second)
				if !test.isChanged {
					b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "no answer"})
				}
				time.Sleep(time.Second)
				lists("", "on")
				time.Sleep(4 * time.Second)
				b.set(func() { delete(b.hangs, "off") })
				if test.isChanged {
					b.common.Forget("c_off")
					<-old // that it has no answer says nothing
				} else {
					b.gates.shut(nil)
				}
				begun := time.Now()
				if got, err := list("off/docs"); err != nil || len(got) != 1 || time.Since(begun) != 0 {
					t.Errorf("got %v, %v after %v", got, err, time.Since(begun))
				}
				<-old
			})
		})
	}
}

// The user changes one part of a joined connection. The engine names that one, and then those that need it, with the joined one among them.
// Nothing has happened to the other part: a folder there that is silent stays so, and what its server has said about its room still counts.
func TestCoreChangeOfAnotherPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newJoinedBench(t)
		b.put("on/dead/a", "a")
		b.put("off/a", "a")
		looks := func(when string, wait time.Duration) {
			t.Helper()
			begun := time.Now()
			if _, err := b.names("on/dead"); !isCode(err, wire.CodeRemoteTimeout) || time.Since(begun) != wait {
				t.Errorf("%s: got %v after %v", when, err, time.Since(begun))
			}
		}
		on, total := b.view("on"), int64(1000)
		b.set(func() { b.space = wire.Space{Total: &total} })
		if got := on.Space(t.Context()); got.Total == nil {
			t.Fatal("the server says nothing about its room")
		}
		if _, err := b.names("on"); err != nil {
			t.Fatal(err)
		}
		b.freeze("on/dead")
		looks("a dead folder", answerLimit)
		b.common.Forget("c_off", "c_1")
		looks("after a change of the other part", 0)
		b.freeze("on")
		if got := on.Space(t.Context()); got.Total == nil {
			t.Error("the room of a server is unknown because another one was changed")
		}
		b.common.Forget("c_on", "c_1")
		if got := on.Space(t.Context()); got.Total != nil {
			t.Error("the room of the server from before the change is still there")
		}
		b.set(func() { delete(b.hangs, "on") })
		looks("after a change of this part", answerLimit)
	})
}

// One part comes and goes. At the servers of the others, nobody waits again for a dead folder, and a slow list goes on for all who want it.
func TestCorePartsBesideAnOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newJoinedBench(t)
		for _, path := range []string{"on/dead/a", "on/new/dead/", "on/slow/a", "off/a"} {
			b.put(path, "a")
		}
		if _, err := b.names("off"); err != nil {
			t.Fatal(err)
		}
		b.freeze("on/dead")
		b.freeze("on/slow")
		at := wire.Location{Connection: "c_1", Path: "on/new"}
		step := func() error {
			return b.common.waitsForStep(t.Context(), func(context.Context) error { time.Sleep(answerLimit); return errNoAnswer }, at)
		}
		var all sync.WaitGroup
		all.Go(func() { _ = step() })
		dead := func() error { _, err := b.names("on/dead"); return err }
		if err := dead(); !isCode(err, wire.CodeRemoteTimeout) {
			t.Fatal(err)
		}
		all.Wait()
		for range 3 {
			all.Go(func() {
				if got, err := b.names("on/slow"); err != nil || len(got) != 1 {
					t.Errorf("the slow one: %q, %v", got, err)
				}
			})
			time.Sleep(time.Second)
			b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteTimeout, Message: "no answer"})
			time.Sleep(4 * time.Second)
			b.gates.shut(nil)
			begun := time.Now()
			for what, err := range map[string]error{"the list of a dead folder": dead(), "a step in another one": step()} {
				if !isCode(err, wire.CodeRemoteTimeout) || time.Since(begun) != 0 {
					t.Errorf("%s: %v after %v", what, err, time.Since(begun))
				}
			}
		}
		b.thaw("on/slow")
		all.Wait()
		if n := b.count("list on/slow"); n != 1 {
			t.Errorf("%d lists of the slow one", n)
		}
		b.thaw("on/dead")
	})
}

// A folder that needs a minute is an error once, and is there at the next try.
func TestCoreSlowFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a", "a")
		b.delay = 50 * time.Second
		if _, err := b.names(""); !isCode(err, wire.CodeRemoteTimeout) {
			t.Error(err)
		}
		time.Sleep(21 * time.Second)
		if got, err := b.names(""); err != nil || len(got) != 1 || b.count("list ") != 1 {
			t.Errorf("got %q, %v after %d lists", got, err, b.count("list "))
		}
		// Who tries again after a minute takes the list that was begun first, or the second one if that is lost.
		for _, isLost := range []bool{false, true} {
			time.Sleep(5 * time.Minute)
			b.set(func() { b.delay = 80 * time.Second })
			if _, err := b.names(""); !isCode(err, wire.CodeRemoteTimeout) {
				t.Error(err)
			}
			if isLost {
				b.set(func() { b.delay = 5 * time.Second })
			}
			time.Sleep(31 * time.Second)
			before := time.Now()
			if got, err := b.names(""); err != nil || len(got) != 1 || time.Since(before) > 20*time.Second {
				t.Errorf("with the first one lost %v: got %q, %v after %v", isLost, got, err, time.Since(before))
			}
		}
	})
}

func TestCoreLeadsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		mtime := time.Now().Add(-time.Hour)
		size := int64(1)
		b.common.files = coreListing{b.coreServer, wire.Listing{Complete: true, Entries: []wire.Entry{
			{Name: "file", Kind: wire.File, Size: &size, MTime: &mtime}, {Name: "loop", Kind: wire.Folder, MTime: &mtime},
		}}}
		if got, err := b.names(""); err != nil || len(got) != 2 {
			t.Fatalf("got %q, %v", got, err)
		}
		// The content of the volume itself is found again in the first folder.
		if got, err := b.names("loop"); err != ErrLeadsBack || got != nil {
			t.Errorf("got %q, %v", got, err)
		}
		if _, err := b.find("loop/loop"); err != ErrLeadsBack {
			t.Errorf("got %v", err)
		}
		// Without the times of folders, only a server that has links can have shown one.
		for _, followsLinks := range []bool{false, true} {
			b := newCoreBench(t, "")
			b.common.files = coreListing{b.coreServer, wire.Listing{Complete: true, FollowsLinks: followsLinks, Entries: []wire.Entry{
				{Name: "copy", Kind: wire.Folder}, {Name: "file", Kind: wire.File, Size: &size, MTime: &mtime},
			}}}
			if _, err := b.names(""); err != nil {
				t.Fatal(err)
			}
			if _, err := b.names("copy"); (err == ErrLeadsBack) != followsLinks {
				t.Errorf("a server with links %v: %v", followsLinks, err)
			}
		}
		for i := range mostPrints + 100 {
			b.View.List(t.Context(), Node{Kind: wire.Folder, Path: fmt.Sprintf("folder %d", i)})
		}
		if n, m := len(b.common.prints), b.common.oldest.Len(); n != mostPrints || m != mostPrints {
			t.Errorf("%d fingerprints are kept, in a line of %d", n, m)
		}
	})
}

func TestCoreVersions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "docs")
		f := b.put("docs/a", "one")
		first := b.mustFind("a")
		if first.IsWeak || first.Size != 3 || first.Path != "a" || !first.MTime.Equal(*f.mtime) {
			t.Errorf("got %+v", first)
		}
		time.Sleep(time.Minute)
		if again := b.mustFind("a"); again.Version != first.Version || again.File != first.File {
			t.Errorf("got %+v and then %+v", first, again)
		}
		// Somebody replaces it right after the list, and the program notices nothing.
		b.put("docs/a", "two and more")
		if _, err := b.View.Open(t.Context(), first); !isCode(err, wire.CodeChanged) {
			t.Errorf("got %v", err)
		}
		second := b.mustFind("a")
		if second.Version == first.Version || second.File == first.File || second.Size != 12 {
			t.Errorf("got %+v after %+v", second, first)
		}
		b.reads("a", "two and more")
		if n := b.count("list "); n != 2 {
			t.Errorf("%d lists", n)
		}
		// A new time, or none.
		time.Sleep(time.Second)
		now := time.Now()
		b.put("docs/new", "x").mtime = &now
		b.put("docs/none", "x").mtime = nil
		late := time.Now().Add(time.Hour)
		b.put("docs/late", "x").mtime = &late
		time.Sleep(2 * time.Second)
		for _, name := range []string{"new", "none", "late"} {
			if n := b.mustFind(name); !n.IsWeak || n.Version == "" {
				t.Errorf("%s: got %+v", name, n)
			}
			b.reads(name, "x")
		}
		weak := b.mustFind("new")
		time.Sleep(10 * time.Second)
		if n := b.mustFind("new"); n.IsWeak || n.Version != weak.Version {
			t.Errorf("got %+v after %+v", n, weak)
		}
		// A time of a full minute, or of a full day, can be one that was cut off, and that of a clock which is hours behind.
		time.Sleep(time.Until(time.Now().Truncate(24 * time.Hour).Add(35 * time.Hour)))
		for name, step := range map[string]time.Duration{"minute": time.Minute, "day": 24 * time.Hour} {
			rough := time.Now().Truncate(step)
			b.put("docs/"+name, "x").mtime = &rough
			b.put("docs/listed "+name, "x").rough = &rough
			for _, test := range []struct {
				at     time.Time
				isWeak bool
			}{{rough.Add(max(time.Minute, step)), true}, {rough.Add(max(24*time.Hour, 2*step)), true}, {rough.Add(max(24*time.Hour, 2*step) + time.Minute), false}} {
				time.Sleep(time.Until(test.at))
				for _, name := range []string{name, "listed " + name} {
					if n := b.mustFind(name); n.IsWeak != test.isWeak || n.MTime == nil || !n.MTime.Equal(rough) {
						t.Errorf("%s at %v: got %+v", name, test.at, n)
					}
				}
			}
		}
		if root := b.Root(); root.Kind != wire.Folder || root.Path != "" || root.File == "" {
			t.Errorf("the root is %+v", root)
		}
	})
}

// Over FTP lists have only minutes, and a question about one file has seconds.
func TestCoreMoreThanTheListSays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		f := b.put("a", "one")
		exactly := f.mtime.Add(17*time.Minute + 5*time.Second)
		rough := exactly.Truncate(time.Hour)
		f.mtime, f.listed = &exactly, &rough
		b.reads("a", "one")
		exact := b.mustFind("a")
		if !exact.MTime.Equal(*f.mtime) {
			t.Errorf("got %+v", exact)
		}
		time.Sleep(time.Minute)
		if n := b.mustFind("a"); n.File != exact.File || b.count("list ") != 2 {
			t.Errorf("after the next list it is %+v and not %+v", n, exact)
		}
		// Another size in the list is news.
		b.set(func() { f.data = []byte("four") })
		time.Sleep(time.Minute)
		if n := b.mustFind("a"); n.Size != 4 {
			t.Errorf("got %+v", n)
		}
		b.reads("a", "four")
		// It is gone: the next look does not find it, and the next list may show it again.
		b.set(func() { delete(b.files, "a") })
		if _, err := b.content("a"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("got %v", err)
		}
		if _, err := b.find("a"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("got %v", err)
		}
		b.set(func() { b.files["a"] = f })
		time.Sleep(2 * time.Second)
		b.reads("a", "four")
	})
}

// With the size 0, programs would make an empty copy without any error.
func TestCoreFileWithoutASize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("doc", "the text").noSize = true
		n := b.mustFind("doc")
		if n.Size != 0 {
			t.Errorf("got %+v", n)
		}
		if _, err := b.View.Open(t.Context(), n); !isCode(err, wire.CodeChanged) {
			t.Errorf("got %v", err)
		}
		if n = b.mustFind("doc"); n.Size != 8 {
			t.Errorf("got %+v", n)
		}
		b.reads("doc", "the text")
		if n := b.count("whole "); n != 1 {
			t.Errorf("it was read %d times", n)
		}
		time.Sleep(2 * time.Minute) // the content is gone, but the size is not
		if again := b.mustFind("doc"); again.File != n.File {
			t.Errorf("got %+v after %+v", again, n)
		}
		r, err := b.View.Open(t.Context(), n)
		if err != nil || b.count("whole ") != 2 {
			t.Errorf("got %v after %d reads", err, b.count("whole "))
		}
		b.put("doc", "another text").noSize = true
		time.Sleep(2 * time.Minute)
		if got, err := b.all(r); err != nil || got != "the text" {
			t.Errorf("the open file has %q, %v", got, err)
		}
		b.reads("doc", "another text")

		b.put("empty", "").noSize = true
		b.put("large", string(make([]byte, 64<<20+1))).noSize = true
		time.Sleep(2 * time.Second)
		b.reads("empty", "")
		for range 3 {
			if _, err := b.content("large"); !errors.Is(err, ErrTooLarge) {
				t.Errorf("got %v", err)
			}
		}
		if n := b.count("whole large"); n != 1 || len(b.warnings) != 1 || !strings.Contains(b.warnings[0], "filebridge cp") {
			t.Errorf("it was read %d times, with the warnings %q", n, b.warnings)
		}
		for i := range 5 {
			b.put(fmt.Sprintf("part%d", i), string(make([]byte, 50<<20))).noSize = true
			time.Sleep(2 * time.Second)
			if _, err := b.View.Open(t.Context(), b.mustFind(fmt.Sprintf("part%d", i))); !isCode(err, wire.CodeChanged) {
				t.Errorf("got %v", err)
			}
			if b.common.kept > mostWholes {
				t.Errorf("%d bytes are kept", b.common.kept)
			}
		}
	})
}

func coreBytes(n int, seed uint64) string {
	r := rand.New(rand.NewPCG(seed, 0))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return string(b)
}

// Of files with the time that programs for packages give all of them, two versions can have the same size and time.
func TestCoreFixedTimes(t *testing.T) {
	day := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	for what, test := range map[string]struct {
		mtime  time.Time
		isWeak bool
	}{
		"no time at all":                 {time.Unix(0, 0), true},
		"Nix":                            {time.Unix(1, 0), true},
		"the first day of ZIP":           {day(1980, 1, 1), true},
		"the same in New York":           {day(1980, 1, 1).Add(5 * time.Hour), true},
		"npm":                            {time.Date(1985, 10, 26, 8, 15, 0, 0, time.UTC), true},
		"a second later":                 {time.Date(1985, 10, 26, 8, 15, 1, 0, time.UTC), false},
		"a file from the first computer": {day(1981, 8, 12), false},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("conf", "allow 10.0.0.1").mtime = &test.mtime
			if n := b.mustFind("conf"); n.IsWeak != test.isWeak || !n.MTime.Equal(test.mtime) {
				t.Errorf("%s: got %+v", what, n)
			}
			r := b.open("conf") // which reads the beginning already
			b.put("conf", "allow 10.0.0.9").mtime = &test.mtime
			if test.isWeak {
				b.reads("conf", "allow 10.0.0.9")
			}
			r.Close()
		})
	}
}

// A file gets longer, somebody opens it, and then it is the old one again. The next list says the same as before the open, and is right.
func TestCoreOldFileIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		put := func(data string) {
			now := time.Now()
			f := b.put("notes", data)
			f.mtime, f.listed = &now, &time.Time{}
		}
		sizes := func(what string, want int) {
			t.Helper()
			if n := b.mustFind("notes"); n.Size != int64(want) {
				t.Errorf("%s, it has %d bytes and not %d", what, n.Size, want)
			}
		}
		for range 3 {
			put("short")
			time.Sleep(6 * time.Second)
			sizes("at the beginning", 5)
			put("much longer")
			b.reads("notes", "much longer")
			sizes("after an open", 11)
			put("short")
			time.Sleep(6 * time.Second)
			sizes("with the old file", 5)
			b.reads("notes", "short")
			time.Sleep(6 * time.Second)
			sizes("later", 5)
		}
	})
}

// The list of an FTP server never has the size of a file to which a link leads. A program that copies it must not hear after each list that
// the file has changed.
func TestCoreListThatNeverHasTheSize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		wrong := int64(0)
		f := b.put("link", "all of it")
		f.says = &wrong
		b.reads("link", "all of it")
		time.Sleep(6 * time.Second)
		b.reads("link", "all of it") // once more, because it could be the old file
		file := b.mustFind("link").File
		for range 10 {
			time.Sleep(6 * time.Second)
			n := b.mustFind("link")
			if n.Size != 9 || n.File != file {
				t.Fatalf("after another list it is %+v", n)
			}
			if _, err := b.View.Open(t.Context(), n); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Now()
		b.set(func() { f.data, f.mtime = []byte("something else"), &now })
		time.Sleep(6 * time.Second)
		b.reads("link", "something else")
	})
	// The answer to an open comes after another list, which says the same as before.
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		wrong := int64(0)
		b.put("link", "all of it").says = &wrong
		n := b.mustFind("link")
		b.freeze("link")
		ended := make(chan error)
		go func() { _, err := b.View.Open(t.Context(), n); ended <- err }()
		time.Sleep(6 * time.Second)
		b.names("")
		b.thaw("link")
		if err := <-ended; !isCode(err, wire.CodeChanged) {
			t.Error(err)
		}
		if n := b.mustFind("link"); n.Size != 9 {
			t.Errorf("after an open that took longer than the list, it is %+v", n)
		}
	})
}

// The way to a name goes through the lists of all folders above it. In a folder with more names than all volumes may remember, they must
// not drive each other out.
func TestCoreLargeFolderAndItsWay(t *testing.T) {
	large := wire.Listing{Complete: true}
	for i := range mostNames + 1000 {
		large.Entries = append(large.Entries, wire.Entry{Name: fmt.Sprint(i), Kind: wire.Folder})
	}
	b := newCoreBench(t, "") // with the real clock, because this takes some time
	b.put("top/large/", "")
	b.put("top/large.old/a", "a")
	b.put("top/large/7/a", "a")
	calls := 0
	b.common.files = coreOneLarge{b.coreServer, "top/large", large, &calls}
	age := func(isLarge bool, by time.Duration) {
		b.common.mu.Lock()
		defer b.common.mu.Unlock()
		for key, l := range b.common.lists {
			if (key.path == "top/large") == isLarge {
				l.ended = l.ended.Add(by)
			}
		}
	}
	b.names("top/large")
	age(true, time.Hour) // however slow this computer is
	for range 3 {
		age(false, -time.Hour)
		if _, err := b.find("top/large/7"); err != nil {
			t.Fatal(err)
		}
		if got, err := b.names("top/large/7"); err != nil || len(got) != 1 {
			t.Fatal(got, err)
		}
	}
	if calls != 1 {
		t.Errorf("the large list was read %d times", calls)
	}
	b.names("top/large.old")
	if n := b.common.names; n > 10 {
		t.Errorf("a folder beside it leaves %d names", n)
	}
}

// coreOneLarge has one large folder.
type coreOneLarge struct {
	*coreServer
	path  string
	large wire.Listing
	calls *int
}

func (l coreOneLarge) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if at.Path != l.path {
		return l.coreServer.List(ctx, at)
	}
	*l.calls++
	return l.large, nil
}

// A web page without a size and without a time. No open could see that it has changed, so its content is kept only for the next one.
func TestCorePageWithoutSizeAndTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		put := func(data string) {
			f := b.put("page", data)
			f.noSize, f.mtime = true, nil
		}
		for i := range 5 {
			put(fmt.Sprintf("report %d", i))
			time.Sleep(6 * time.Second)
			b.reads("page", fmt.Sprintf("report %d", i))
			if _, err := b.View.Open(t.Context(), b.mustFind("page")); err != nil {
				t.Error(err)
			}
		}
		if n := b.count("whole "); n != 5 {
			t.Errorf("it was read %d times", n)
		}
		// The first program does not wait for a slow one, and the next one comes a little later.
		b.common.files = coreSlowWhole{b.coreServer}
		put("a slow one")
		time.Sleep(time.Minute)
		n := b.mustFind("page")
		if _, err := b.View.Open(t.Context(), n); !isCode(err, wire.CodeRemoteTimeout) {
			t.Errorf("got %v", err)
		}
		time.Sleep(30 * time.Second)
		before := b.count("whole ")
		b.reads("page", "a slow one")
		if n := b.count("whole "); n != before {
			t.Errorf("it was read %d times more", n-before)
		}
	})
}

// coreSlowWhole needs longer for a whole file than a program waits.
type coreSlowWhole struct{ *coreServer }

func (l coreSlowWhole) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	time.Sleep(40 * time.Second)
	return l.coreServer.Whole(ctx, at, most)
}

// A link leads to a folder on another disk, and after a restart of the server the disk is missing. Whoever mirrors the volume must not
// delete the copies of what was there.
func TestCoreLinkThatLeadsNowhereAnyMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		b.put("photos/a", "a")
		b.dead = map[string]bool{"old": true}
		is := func(what string, isLost bool, want ...string) {
			t.Helper()
			for range 3 {
				time.Sleep(time.Minute)
				if got, err := b.names(""); !slices.Equal(got, want) || isCode(err, wire.CodeRemoteError) != isLost || !isLost && err != nil {
					t.Errorf("%s: got %q, %v", what, got, err)
				}
			}
		}
		is("one that never led anywhere", false, "docs", "photos")
		if len(b.warnings) == 0 || !strings.Contains(b.warnings[0], "old") {
			t.Errorf("got the warnings %q", b.warnings)
		}
		photos := b.files["photos"]
		dies := func() {
			delete(b.files, "photos")
			b.dead["photos"] = true
		}
		b.set(dies)
		is("the disk is missing", true, "docs")
		if last := b.warnings[len(b.warnings)-1]; !strings.Contains(last, "photos") {
			t.Errorf("got the warning %q", last)
		}
		b.set(func() { b.files["photos"] = photos; delete(b.dead, "photos") })
		is("the disk is back", false, "docs", "photos")

		// The server is started again in between, and somebody has asked meanwhile.
		for what, reason := range map[string]error{"unreachable": errCoreDown, "an error": wire.Errorf(wire.CodeRemoteError, "broken")} {
			b.set(func() { b.fails[""] = reason })
			time.Sleep(time.Minute)
			if _, err := b.names(""); err == nil {
				t.Errorf("%s: no error", what)
			}
			b.gates.shut(&wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "the gate is shut"})
			time.Sleep(time.Minute)
			b.names("")
			b.set(func() { delete(b.fails, ""); dies() })
			b.gates.shut(nil)
			is(what, true, "docs")
			b.set(func() { b.files["photos"] = photos; delete(b.dead, "photos") })
			is("back after "+what, false, "docs", "photos")
		}

		// The user signs in again, or changes something else.
		b.common.Forget()
		b.set(dies)
		is("a connection has changed", true, "docs")
		b.View.(*view).finds("docs", "", wire.Entry{}, time.Now(), false) // an open has found something, and nobody knows what
		is("the list is read anew", true, "docs")
		b.common.Forget()
		is("another one has changed", true, "docs")
		b.set(func() { b.files["photos"] = photos; delete(b.dead, "photos") })
		is("back once more", false, "docs", "photos")

		b.set(func() { delete(b.files, "docs"); dies(); b.dead["docs"] = true })
		is("nothing is left", true)
		b.set(func() { clear(b.dead) })
		is("the links are deleted", false)
	})
}

// A file is a link to another disk at the server, and the disk goes before a program opens the file. A program that mirrors the volume would
// put an empty folder into the place of its copy.
func TestCoreFileBehindALinkThatLeadsNowhere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("film", "a film")
		b.put("text", "text")
		b.reads("film", "a film")
		old := b.mustFind("film")
		back := b.goes("film", true)
		if _, err := b.View.Open(t.Context(), old); !isCode(err, wire.CodeChanged) {
			t.Errorf("an open is %v", err)
		}
		for range 3 {
			if n, err := b.find("film"); !isCode(err, wire.CodeRemoteError) {
				t.Errorf("a look is %+v, %v", n, err)
			}
			if got, err := b.names(""); !isCode(err, wire.CodeRemoteError) || !slices.Equal(got, []string{"text"}) {
				t.Errorf("the folder has %q, %v", got, err)
			}
			time.Sleep(time.Minute)
		}
		if _, err := b.find("something else"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("a name that was never there is %v", err)
		}
		back()
		time.Sleep(3 * time.Second)
		b.reads("film", "a film")
		if got, err := b.names(""); err != nil || len(got) != 2 {
			t.Errorf("with the disk the folder has %q, %v", got, err)
		}
		b.goes("film", false)
		time.Sleep(time.Minute)
		if _, err := b.find("film"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("a look at a link that was deleted is %v", err)
		}
	})
}

// A program has seen a name in a list, and looks at it when the next list is not complete.
func TestCoreNameMissingInAListThatIsNotComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		b.put("docs/b/deep", "deep")
		b.names("docs")
		b.set(func() { b.lost["docs"] = "the server could not read one of them" })
		back := b.goes("docs/b", false)
		is := func(what, name string, want wire.Code) {
			t.Helper()
			time.Sleep(time.Minute)
			if _, err := b.find("docs/" + name); !isCode(err, want) {
				t.Errorf("%s: %s is %v", what, name, err)
			}
		}
		is("the first list", "b", wire.CodeRemoteError)
		is("the next one", "b", wire.CodeRemoteError)
		is("the next one", "c", wire.CodePathNotFound)
		b.common.Forget()
		is("after a change of the connection", "b", wire.CodeRemoteError)
		// What comes and goes meanwhile was never in a complete list, or there would be more and more of them.
		for _, isForgotten := range []bool{false, true} {
			b.put("docs/new", "new")
			time.Sleep(time.Minute)
			b.reads("docs/new", "new")
			if isForgotten {
				b.common.Forget()
			}
			b.goes("docs/new", false)
			is("a new file", "new", wire.CodePathNotFound)
		}
		b.set(func() { delete(b.lost, "docs") })
		is("a complete list", "b", wire.CodePathNotFound)
		back()
		time.Sleep(3 * time.Second)
		b.reads("docs/b/deep", "deep")
	})
}

// In an encrypted folder, the name of something that does not open is that at the server. If one of our files had the same one, that is not what
// has become of it.
func TestCoreNamesThatDoNotOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		b.put("docs/b", "b")
		b.names("docs")
		b.goes("docs/a", false)
		b.put("docs/a", "of somebody without the password").kind = wire.Foreign
		time.Sleep(time.Minute)
		if got, err := b.names("docs"); err != nil || !slices.Equal(got, []string{"b"}) {
			t.Errorf("the folder has %q, %v", got, err)
		}
		if _, err := b.find("docs/a"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("a look at our file is %v", err)
		}
	})
}

// Two lists in a row are not complete, and the second one lacks more than the first.
func TestCoreNamesOfTheLastCompleteList(t *testing.T) {
	for _, isLink := range []bool{false, true} { // of the first one, only a link is missing that leads nowhere by now
		t.Run(fmt.Sprint("only a link: ", isLink), inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			for _, path := range []string{"docs/a", "docs/b/deep", "docs/c/deep"} {
				b.put(path, path)
			}
			b.names("docs")
			b.goes("docs/c", isLink)
			loses := func() { b.lost["docs"] = "the server could not read all of them" }
			if !isLink {
				b.set(loses)
			}
			b.put("docs/new", "new")
			time.Sleep(time.Minute)
			b.names("docs")
			b.set(loses)
			b.goes("docs/b", false)
			b.goes("docs/new", false)
			for range 2 {
				time.Sleep(time.Minute)
				if n := b.common.names; n < 2+4 { // those of the folder above, and three here
					t.Errorf("only %d names count", n)
				}
				for name, want := range map[string]wire.Code{"b": wire.CodeRemoteError, "c": wire.CodeRemoteError, "d": wire.CodePathNotFound} {
					if _, err := b.find("docs/" + name); !isCode(err, want) {
						t.Errorf("a look at %s is %v", name, err)
					}
				}
				want := wire.CodePathNotFound // it was never in a list in which nothing else was missing
				if isLink {
					want = wire.CodeRemoteError
				}
				if _, err := b.find("docs/new"); !isCode(err, want) {
					t.Errorf("a look at the new file is %v", err)
				}
				b.common.Forget()
			}
			b.set(func() { delete(b.lost, "docs"); clear(b.dead) })
			time.Sleep(time.Minute)
			if _, err := b.find("docs/b"); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("with a complete list, a look at b is %v", err)
			}
		}))
	}
}

// coreSlowLists needs some time for each list, one after the other, and shows the folder as it was at the start.
type coreSlowLists struct {
	*coreServer
	takes []time.Duration
	fails []error // or nil
}

func (l *coreSlowLists) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	is, err := l.coreServer.List(ctx, at)
	var takes time.Duration
	l.set(func() {
		if len(l.takes) > 0 {
			takes, l.takes = l.takes[0], l.takes[1:]
		}
		if len(l.fails) > 0 {
			err, l.fails = cmp.Or(l.fails[0], err), l.fails[1:]
		}
	})
	time.Sleep(takes)
	return is, err
}

// The first list of a folder takes long, and a second one has shown a new file. Then the first one comes, while a third one is on its way,
// or after that has failed, or after an open has found out that the list is wrong.
func TestCoreLateListAfterANewerOne(t *testing.T) {
	const second = time.Second
	for what, third := range map[string]struct {
		takes time.Duration
		fails error
	}{
		"on its way": {takes: 5 * second},
		"failed":     {fails: wire.Errorf(wire.CodeRemoteError, "something went wrong")},
		"not asked":  {},
	} {
		t.Run(what, inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("docs/a", "a")
			b.put("docs/link", "link")
			docs, link := b.mustFind("docs"), b.mustFind("docs/link")
			b.common.Forget()
			b.common.files = &coreSlowLists{b.coreServer, []time.Duration{75 * second, second, third.takes}, []error{nil, nil, third.fails}}
			begun := time.Now()
			if _, err := b.View.List(t.Context(), docs); !isCode(err, wire.CodeRemoteTimeout) {
				t.Errorf("the first list is %v", err)
			}
			b.put("docs/new", "new")
			time.Sleep(time.Until(begun.Add(61 * second)))
			if list, err := b.View.List(t.Context(), docs); err != nil || len(list) != 3 {
				t.Errorf("the second list is %v, %v", list, err)
			}
			time.Sleep(time.Until(begun.Add(74 * second)))
			var all sync.WaitGroup
			if what == "not asked" {
				b.goes("docs/link", true)
				if _, err := b.View.Open(t.Context(), link); !isCode(err, wire.CodeChanged) {
					t.Errorf("an open is %v", err)
				}
			} else {
				all.Go(func() {
					if list, err := b.View.List(t.Context(), docs); err != third.fails || err == nil && len(list) != 3 {
						t.Errorf("the third list is %v, %v", list, err)
					}
				})
			}
			time.Sleep(time.Until(begun.Add(75*second + second/2)))
			if n, err := b.View.Look(t.Context(), docs, "new"); err != third.fails || err == nil && n.Size != 3 {
				t.Errorf("the new file is %+v, %v", n, err)
			}
			all.Wait()
		}))
	}
}

// Two lists of a folder take long. The first one is complete and has a new name, and the second one, in which something is missing, comes
// when a third one is on its way.
func TestCoreLateListThatIsNotComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/a", "a")
		b.names("docs")
		b.put("docs/b/deep", "b")
		docs := Node{Kind: wire.Folder, Path: "docs"}
		time.Sleep(time.Minute)
		b.common.files = &coreSlowLists{b.coreServer, []time.Duration{100 * time.Second, 170 * time.Second, time.Minute}, nil}
		begun := time.Now()
		at := func(seconds time.Duration) { time.Sleep(time.Until(begun.Add(seconds * time.Second))) }
		lists := func(want wire.Code) {
			t.Helper()
			if _, err := b.View.List(t.Context(), docs); wire.CodeOf(err) != want {
				t.Errorf("a list is %v", err)
			}
		}
		lists(wire.CodeRemoteTimeout)
		at(61)
		b.set(func() {
			b.lost["docs"] = "the server could not read all of them"
			b.skips = func(path string) bool { return path == "docs/b" }
		})
		lists(wire.CodeRemoteTimeout)
		at(101)
		if _, err := b.View.List(t.Context(), docs); err != nil {
			t.Errorf("the first list is %v", err)
		}
		at(225)
		lists(wire.CodeRemoteError)
		if since := time.Since(begun); since != 231*time.Second {
			t.Errorf("the second list came after %v", since)
		}
		if _, err := b.View.Look(t.Context(), docs, "b"); !isCode(err, wire.CodeRemoteError) {
			t.Errorf("a look at b is %v", err)
		}
	})
}

// One program opens a file while somebody replaces it, and the answer "does not exist" takes a while. Meanwhile another one gets a list that
// has the new file.
func TestCoreLateAnswerAboutAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a", "one")
		b.put("b", "b")
		old := b.mustFind("a")
		late := &coreLateOpen{coreServer: b.coreServer, answer: make(chan error)}
		var first, second sync.WaitGroup
		opens := func(all *sync.WaitGroup, want wire.Code) {
			all.Go(func() {
				if _, err := b.View.Open(t.Context(), old); !isCode(err, want) {
					t.Errorf("a late open is %v", err)
				}
			})
			synctest.Wait()
		}
		isNew := func(what string) {
			t.Helper()
			if n, err := b.find("a"); err != nil || n.Size != 5 {
				t.Errorf("%s: a look is %+v, %v", what, n, err)
			}
			if got, err := b.names(""); err != nil || !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("%s: the folder has %q, %v", what, got, err)
			}
		}
		b.common.files = late
		opens(&first, wire.CodePathNotFound)
		time.Sleep(6 * time.Second)
		b.put("a", "three")
		isNew("the new list")
		late.answer <- missing("a")
		first.Wait()
		isNew("after nothing")
		// The same with the size of the file between the two.
		size := int64(2)
		late.now = wire.Entry{Name: "a", Path: "a", Kind: wire.File, Size: &size, MTime: old.MTime}
		opens(&second, wire.CodeChanged)
		time.Sleep(6 * time.Second)
		isNew("another list")
		late.answer <- wire.Errorf(wire.CodeChanged, "it has two bytes")
		second.Wait()
		isNew("after another size")
		if n := b.count("list "); n != 3 {
			t.Errorf("%d lists", n)
		}

		// An open that was asked later knows more, also if it is answered first.
		b.names("")
		opens(&first, wire.CodeChanged)
		b.common.files = b.coreServer
		b.put("a", "fourth")
		time.Sleep(time.Second)
		if _, err := b.View.Open(t.Context(), old); !isCode(err, wire.CodeChanged) {
			t.Error(err)
		}
		late.answer <- wire.Errorf(wire.CodeChanged, "it has two bytes")
		first.Wait()
		if n := b.mustFind("a"); n.Size != 6 {
			t.Errorf("after two opens it is %+v", n)
		}

		// What is gone is not in a list any more. But a list that programs get has to be from after that.
		b.goes("b", false)
		if _, err := b.content("b"); !isCode(err, wire.CodePathNotFound) {
			t.Error(err)
		}
		b.put("b", "new")
		if got, err := b.names(""); err != nil || !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("after a file was away for a moment, the folder has %q, %v", got, err)
		}
	})
}

// coreLateOpen has its answer about each file from the test.
type coreLateOpen struct {
	*coreServer
	now    wire.Entry
	answer chan error
}

func (l *coreLateOpen) Open(context.Context, wire.Location, wire.Entry, int64) (Stream, wire.Entry, error) {
	now := l.now
	return nil, now, <-l.answer
}

// A list names the size of a page that the server does not know when it is asked for this page alone.
func TestCoreSizeThatOnlyTheListHas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		wrong := int64(3)
		f := b.put("page", "the text")
		f.noSize, f.says = true, &wrong
		for range 3 {
			if _, err := b.content("page"); err != nil && !isCode(err, wire.CodeChanged) {
				t.Error(err)
			}
		}
		b.reads("page", "the text")
		if n := b.count("whole "); n != 1 {
			t.Errorf("it was read %d times", n)
		}
	})
}

// In a folder that nobody may list, one name leads to a dead disk. Only the first program waits for that.
func TestCoreSilentNameInAFolderThatNobodyMayList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("home/ada/a", "a")
		b.put("home/bob/a", "a")
		b.fails["home"] = wire.Errorf(wire.CodeRemoteDenied, "no")
		b.freeze("home/ada")
		for i, want := range []time.Duration{30 * time.Second, 0, 0} {
			before := time.Now()
			if _, err := b.find("home/ada"); !isCode(err, wire.CodeRemoteTimeout) || time.Since(before) != want {
				t.Errorf("program %d: %v after %v", i+1, err, time.Since(before))
			}
		}
		b.reads("home/bob/a", "a")
		b.thaw("home/ada")
		time.Sleep(30 * time.Second)
		b.reads("home/ada/a", "a")
	})
}

// A list had a folder that is a link to another disk. Then the server is started again without the disk, and nobody may list the folder
// above it any more.
func TestCoreLinkInAFolderThatNobodyMayListAnyMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("home/photos/a", "a")
		b.names("home")
		b.dead["home/old"] = true
		back := b.goes("home/photos", true)
		b.set(func() { b.fails["home"] = wire.Errorf(wire.CodeRemoteDenied, "no") })
		is := func(what, name string, want wire.Code) {
			t.Helper()
			for range 2 {
				time.Sleep(time.Minute)
				if _, err := b.find("home/" + name); !isCode(err, want) {
					t.Errorf("%s: %s is %v", what, name, err)
				}
			}
		}
		is("the disk is missing", "photos", wire.CodeRemoteError)
		is("the disk is missing", "old", wire.CodePathNotFound)
		b.common.Forget()
		is("after a change of the connection", "photos", wire.CodeRemoteError)
		back()
		time.Sleep(time.Minute)
		b.reads("home/photos/a", "a")
		b.goes("home/photos", false)
		is("it is deleted", "photos", wire.CodePathNotFound)
	})
}

// The same, but before the list there was a look at the name alone, which was not there yet.
func TestCoreListAfterALookAtOneName(t *testing.T) {
	for _, isChanged := range []bool{false, true} {
		t.Run(fmt.Sprint("the connection has changed: ", isChanged), inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("home/other", "other")
			denied := wire.Errorf(wire.CodeRemoteDenied, "no")
			b.set(func() { b.fails["home"] = denied })
			if _, err := b.find("home/photos"); !isCode(err, wire.CodePathNotFound) {
				t.Errorf("before it is there, a look is %v", err)
			}
			b.put("home/photos/a", "a")
			b.set(func() { delete(b.fails, "home") })
			time.Sleep(time.Minute)
			if got, err := b.names("home"); err != nil || len(got) != 2 {
				t.Errorf("the folder has %q, %v", got, err)
			}
			b.goes("home/photos", true)
			b.set(func() { b.fails["home"] = denied })
			if isChanged {
				b.common.Forget()
			}
			for range 2 {
				time.Sleep(time.Minute)
				if _, err := b.find("home/photos"); !isCode(err, wire.CodeRemoteError) {
					t.Errorf("with a link that leads nowhere, a look is %v", err)
				}
			}
		}))
	}
}

// The same with a look that takes so long that it counts for a while. The list after it has the name, and is newer.
func TestCoreListAfterASlowLookAtOneName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("home/other", "other")
		b.names("")
		denied := wire.Errorf(wire.CodeRemoteDenied, "no")
		b.set(func() { b.fails["home"], b.delay = denied, 10*time.Second })
		if _, err := b.find("home/photos"); !isCode(err, wire.CodePathNotFound) {
			t.Errorf("before it is there, a look is %v", err)
		}
		b.put("home/photos/a", "a")
		b.set(func() { delete(b.fails, "home"); b.delay = 0 })
		time.Sleep(3 * time.Second)
		if got, err := b.names("home"); err != nil || len(got) != 2 {
			t.Errorf("the folder has %q, %v", got, err)
		}
		b.set(func() { b.fails["home"] = denied })
		time.Sleep(6 * time.Second)
		b.reads("home/photos/a", "a")
	})
}

// The server takes no more connections, because other programs have all of them. That says nothing about what somebody asks for, so when
// there is room again nobody has to wait.
func TestCoreServerIsFull(t *testing.T) {
	full := wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")})
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		text := coreBytes(3<<20, 9)
		b.put("docs/text", "text")
		b.put("docs/film", text)
		b.put("page", "a page").noSize = true
		b.mustFind("page")
		film := b.open("docs/film")
		file, page := b.mustFind("docs/text"), b.mustFind("page")
		time.Sleep(time.Minute)
		b.set(func() { b.down = full })
		for what, ask := range map[string]func() error{
			"a list":          func() error { _, err := b.View.List(t.Context(), Node{Kind: wire.Folder, Path: "docs"}); return err },
			"an open":         func() error { _, err := b.View.Open(t.Context(), file); return err },
			"a whole file":    func() error { _, err := b.View.Open(t.Context(), page); return err },
			"a read":          func() error { _, err := b.part(film, 1<<20, 1000); return err },
			"the next stream": func() error { _, err := b.part(film, 2<<20+5, 1000); return err },
		} {
			if err := ask(); !isCode(err, wire.CodeRemoteUnreachable) {
				t.Errorf("%s: got %v", what, err)
			}
		}
		b.names("docs")
		before := b.count("list docs")
		b.names("docs")
		if n := b.count("list docs"); n != before {
			t.Error("the error of a list is not remembered")
		}
		b.set(func() { b.down = nil })
		if got, err := b.part(film, 2<<20, 1000); err != nil || got != text[2<<20:2<<20+1000] {
			t.Errorf("a read of the film is %v", err)
		}
		if _, err := b.View.Open(t.Context(), file); err != nil {
			t.Errorf("an open is %v", err)
		}
		time.Sleep(3 * time.Second)
		if got, err := b.names("docs"); err != nil || len(got) != 2 {
			t.Errorf("the folder has %q, %v", got, err)
		}
		b.reads("docs/text", "text")
		b.reads("page", "a page")
	})
}

// Two volumes show the same document, and programs open it in both at the same time.
func TestCoreFileWithoutASizeInTwoVolumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("docs/page", "the text").noSize = true
		b.delay = time.Second
		other := *b
		other.View = b.view("docs")
		var all sync.WaitGroup
		all.Go(func() { b.reads("docs/page", "the text") })
		all.Go(func() {
			time.Sleep(1500 * time.Millisecond)
			other.reads("page", "the text")
		})
		all.Wait()
		if n := b.count("whole "); n != 1 {
			t.Errorf("it was read %d times", n)
		}
	})
}

// An open finds out that a file is gone. The folder does not show it any more, whether its list had the size or not.
func TestCoreFileIsGone(t *testing.T) {
	for _, noSize := range []bool{false, true} {
		t.Run(fmt.Sprint("without a size: ", noSize), inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			b.put("docs/page", "the text").noSize = noSize
			b.put("docs/other", "other")
			b.names("docs")
			back := b.goes("docs/page", false)
			for range 2 {
				if _, err := b.content("docs/page"); !isCode(err, wire.CodePathNotFound) {
					t.Errorf("got %v", err)
				}
			}
			if n := b.count("whole ") + b.count("open "); n != 1 {
				t.Errorf("the server was asked %d times", n)
			}
			if got, err := b.names("docs"); err != nil || !slices.Equal(got, []string{"other"}) {
				t.Errorf("the folder has %q, %v", got, err)
			}
			back()
			time.Sleep(3 * time.Second)
			b.reads("docs/page", "the text")
		}))
	}
}

// The list of an FTP server is in a time zone of its own, so only an open finds out the time of a file. If that is one second after somebody
// has saved it, nobody can tell whether it is saved again in the same second. But a later open can.
func TestCoreYoungFileGetsOlder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(12*time.Hour + 34*time.Minute + 5*time.Second) // no full minute, see isYoung
		b := newCoreBench(t, "")
		saved := time.Now()
		listed := saved.Add(-3 * time.Hour).Truncate(time.Minute)
		f := b.put("page", "the text")
		f.mtime, f.listed = &saved, &listed
		time.Sleep(time.Second)
		b.reads("page", "the text")
		young := b.mustFind("page")
		if !young.IsWeak {
			t.Errorf("a second after it was saved it is %+v", young)
		}
		time.Sleep(time.Minute)
		if n := b.mustFind("page"); !n.IsWeak { // a list says nothing new about it
			t.Errorf("after another list it is %+v", n)
		}
		b.reads("page", "the text")
		if n := b.mustFind("page"); n.IsWeak || n.File != young.File {
			t.Errorf("after another open it is %+v and not %+v", n, young)
		}
	})
}

// A list from before the connection has changed comes after the first one from the new server. A folder there that looks like the old root
// does not lead back into the new one.
func TestCoreLeadsBackOnlyIntoTheNewServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a/", "")
		x := b.put("x", "x")
		b.common.files = &coreSlowLists{coreServer: b.coreServer, takes: []time.Duration{3 * time.Second}} // while the new list is good
		var all sync.WaitGroup
		all.Go(func() {
			if got, err := b.names(""); err != nil || !slices.Equal(got, []string{"a", "x"}) {
				t.Errorf("the old list is %q, %v", got, err)
			}
		})
		time.Sleep(time.Second)
		b.goes("x", false)
		b.put("y", "y")
		b.put("a/x", "x")
		b.put("a/a/", "")
		b.set(func() {
			b.files["a/x"].mtime = x.mtime
			b.files["a/a"].mtime = b.files["a"].mtime
		})
		b.common.Forget("c_1")
		if got, err := b.names(""); err != nil || !slices.Equal(got, []string{"a", "y"}) {
			t.Errorf("the new list is %q, %v", got, err)
		}
		all.Wait()
		if got, err := b.View.List(t.Context(), b.mustFind("a")); err != nil || len(got) != 2 {
			t.Errorf("the folder has %v, %v", got, err)
		}
	})
}

// The user leads the connection to a folder further down while a program waits for the list of that one. It looks like the new root, because it
// is the same folder, and does not lead back into it.
func TestCoreOldListBesideTheNewRoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCoreBench(t, "")
		b.put("a/", "")
		b.put("a/a/", "")
		x := b.put("a/x", "x")
		b.set(func() { b.files["a/a"].mtime = b.files["a"].mtime })
		a := b.mustFind("a")
		b.common.files = &coreSlowLists{coreServer: b.coreServer, takes: []time.Duration{3 * time.Second}}
		var all sync.WaitGroup
		all.Go(func() {
			if got, err := b.View.List(t.Context(), a); err != nil || len(got) != 2 {
				t.Errorf("the old list is %v, %v", got, err)
			}
		})
		time.Sleep(time.Second)
		f := b.put("x", "x")
		b.set(func() { f.mtime = x.mtime })
		b.common.Forget("c_1")
		if got, err := b.names(""); err != nil || !slices.Equal(got, []string{"a", "x"}) {
			t.Errorf("the new list is %q, %v", got, err)
		}
		all.Wait()
	})
}

// What a server says about a file comes when the connection leads to another one, where the list says the same about its own file.
func TestCoreLateAnswerOfTheOldServer(t *testing.T) {
	size := int64(2)
	for what, test := range map[string]struct {
		hasSize bool
		files   func(b *coreBench, answer chan error) Files
	}{
		"an open": {true, func(b *coreBench, answer chan error) Files {
			return &coreLateOpen{b.coreServer, wire.Entry{Name: "a", Path: "a", Kind: wire.File, Size: &size}, answer}
		}},
		"a whole file": {false, func(b *coreBench, answer chan error) Files { return coreLateWhole{b.coreServer, answer} }},
	} {
		t.Run(what, inBubble(func(t *testing.T) {
			b := newCoreBench(t, "")
			puts := func(text string) {
				f := b.put("a", text)
				b.set(func() { f.mtime, f.noSize = nil, !test.hasSize })
			}
			puts("one")
			old, answer := b.mustFind("a"), make(chan error)
			b.common.files = test.files(b, answer)
			var all sync.WaitGroup
			all.Go(func() {
				if _, err := b.View.Open(t.Context(), old); !isCode(err, wire.CodeChanged) {
					t.Errorf("the open is %v", err)
				}
			})
			time.Sleep(time.Second)
			puts("two")
			b.common.Forget("c_1")
			isNew := func(when string) {
				t.Helper()
				if n := b.mustFind("a"); n.Version != old.Version || n.Size != old.Size {
					t.Errorf("%s the old server has answered, the file is %+v", when, n)
				}
			}
			isNew("before")
			answer <- wire.Errorf(wire.CodeChanged, "it has two bytes")
			all.Wait()
			isNew("after")
		}))
	}
}

// coreLateWhole gives a whole file as it was at the beginning when the test says so.
type coreLateWhole struct {
	*coreServer
	answer chan error
}

func (l coreLateWhole) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	text, now, err := l.coreServer.Whole(ctx, at, most)
	<-l.answer
	return text, now, err
}
