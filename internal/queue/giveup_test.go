package queue

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// givesUp takes a part that was cancelled, as a run does it after a person has said that its server never comes back.
func (b *runBench) givesUp(id string) map[int64]Result {
	b.t.Helper()
	all := map[int64]Result{}
	err := b.db.Write(context.Background(), func(tx *sql.Tx) error {
		if err := b.GiveUp(tx, id); err != nil {
			return err
		}
		results, err := b.TakePart(tx, id)
		for _, r := range results {
			all[r.Key] = r
		}
		return err
	})
	if err != nil {
		b.t.Fatal(err)
	}
	b.Told(id)
	return all
}

// counts are those of wire.Unanswered.
type counts struct{ renames, deletions, replacements, copies int64 }

func (b *runBench) unanswered() (is counts) {
	b.t.Helper()
	err := b.db.Read(context.Background(), func(tx *sql.Tx) error {
		found, err := b.Unanswered(tx, theRun)
		if err != nil || found == nil {
			return err
		}
		is = counts{found.Renames, found.Deletions, found.Replacements, found.Copies}
		if is != (counts{}) && !slices.Equal(found.Servers, []string{other}) {
			b.t.Errorf("the servers are %q", found.Servers)
		}
		return nil
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return is
}

// The server of the target goes away for good at each point of each kind of step, before or after it has done what it was asked for. Somebody cancels the run,
// and later says that nobody shall wait any more. Then the part ends at once, and what it says is true: a thing that counts as done is done, one that counts as
// not begun is untouched, and of all others the result says that nobody knows it, and where to look. If the server comes back after all, nobody does anything
// there but to delete the unfinished copies.
func TestGiveUpAtEveryPoint(t *testing.T) {
	for _, name := range []string{"copy", "replace", "move", "delete", "folder", "store copy", "store move", "store delete", "store delete by versions"} {
		t.Run(name, func(t *testing.T) {
			var points []string
			partWithoutServer(t, name, "", &points)
			ends := map[string]int{}
			for _, point := range points {
				if strings.Contains(point, " c_2:") {
					ends[partWithoutServer(t, name, point, new([]string))]++
				}
			}
			if ends["cancelled"] == 0 || (ends["unknown"] == 0) != (name == "store copy") { // which shows the file only when it is complete
				t.Errorf("it has only ended like this: %v", ends)
			}
			t.Log(ends)
		})
	}
}

func partWithoutServer(t *testing.T, name, point string, points *[]string) (end string) {
	synctest.Test(t, func(t *testing.T) {
		b := newRunBench(t)
		b.a.put("a/x", "new")
		what := name
		if rest, isStore := strings.CutPrefix(name, "store "); isStore {
			way := wire.WayCopy
			if what, isStore = strings.CutSuffix(rest, " by versions"); isStore {
				way = wire.WayVersions
			}
			b.files.servers[there], b.files.servers[other] = b.b, b.a // bucketed is about the first one
			b.bucketed(way)
			b.files.servers[there], b.files.servers[other] = b.a, b.b
			b.b.direct = true
		}
		b.b.put("b/docs/", "")
		if what != "copy" {
			b.b.put("b/x", "old")
		}
		b.b.put("b/folder/z", "z")
		var p Part
		var asks counts // what the server can still do, if it was asked for anything
		switch what {
		case "copy":
			p, asks.copies = partOf(wire.OperationCopy, b.copies(1, "x")), 1
		case "replace":
			p, asks.replacements = partOf(wire.OperationCopy, b.copies(1, "x")), 1
		case "move":
			p, asks.renames = partOf(wire.OperationMove, b.goes(1, "x", "docs/y")), 1
		case "delete":
			p, asks.deletions = partOf(wire.OperationDelete, b.goes(1, "x", "")), 1
		case "folder":
			p, asks.deletions = partOf(wire.OperationDelete, b.goes(1, "folder", "")), 1
		}
		start, isAway, passed := b.outsideTrash(), false, map[string]int{}
		b.files.hook = func(_ context.Context, call string) error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			passed[call]++
			here := fmt.Sprint(call, " #", passed[call])
			*points = append(*points, here)
			if isAway = isAway || here == point; isAway && strings.Contains(call, " c_2:") {
				return wire.Errorf(wire.CodeRemoteUnreachable, "no route")
			}
			return nil
		}
		id := b.add(p)
		if point == "" {
			b.take(id)
			return
		}
		time.Sleep(time.Hour)
		if _, err := b.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour) // the longest pause between two tries has five minutes
		waits := b.unanswered()
		r := b.givesUp(id)[1]
		now := b.outsideTrash()
		state := func() (is string) {
			b.files.set(func() {
				all := b.b.tree()
				maps.DeleteFunc(all, func(path, _ string) bool { return strings.Contains(path, ".partial") })
				is = fmt.Sprint(all, b.b.masked)
			})
			return is
		}
		before, trash := state(), b.trash(other)
		says := func(format string, args ...any) {
			t.Helper()
			t.Errorf("%s at %s: %s; got %+v, %+v, with %+v open, and the trash has %+v", name, point, fmt.Sprintf(format, args...), r, r.Error, waits, trash)
		}
		switch {
		case r.State == wire.ItemDone:
			if end = "done"; maps.Equal(now, start) {
				says("nothing has happened, and it counts as done")
			}
		case r.State == wire.ItemCancelled:
			// A store shows a file only when it is complete, and then it is what the next comparison finds there.
			end = "cancelled"
			if maps.DeleteFunc(now, func(path, text string) bool { return name == "store copy" && path == "b/x" && text == "new" }); !maps.Equal(now, start) || r.Trash != "" || len(trash) > 0 {
				says("it counts as not begun, and there is %v", now)
			}
			if waits != (counts{}) {
				says("the question has said more than can happen")
			}
		case r.State == wire.ItemFailed && r.Error != nil && r.Error.Code == wire.CodeRemoteError:
			end = "unknown"
			if text := r.Error.Message; !strings.Contains(text, "nobody knows") && !strings.Contains(text, "perhaps") && !strings.Contains(text, "may still be") || !strings.Contains(text, "b/") {
				says("the reason does not say that nobody knows it, and where to look")
			}
			if waits == (counts{copies: 1}) && strings.HasPrefix(name, "store ") && strings.Contains(r.Error.Message, "the originals are all there") {
				for path, text := range start {
					if now[path] != text {
						says("%s is not as it was: %v", path, now)
					}
				}
			} else if waits != asks {
				says("the question has said something else")
			}
			hasEntry := what == "delete" || what == "folder" || what == "replace"
			if hasEntry != (len(trash) == 1) || hasEntry && (trash[0].ID != r.Trash || !r.IsUnclear && !strings.Contains(r.Error.Message, "perhaps") || !trash[0].Unclear && !trash[0].Unproven && trash[0].Problem == nil) {
				says("the entry in the trash does not say that nobody knows it")
			}
		default:
			says("this is no end")
		}
		// The places are free for everybody, and an erase of everything has to ask about such an entry by itself.
		if n := b.count("SELECT count(*) FROM uploads WHERE transfer <> 0 OR receipt IS NOT NULL OR step <> 'copy'"); n > 0 {
			says("%d steps are still there", n)
		}
		b.files.set(func() { b.files.hook, b.files.calls = nil, nil })
		time.Sleep(48 * time.Hour)
		if after := state(); after != before {
			says("somebody has done something after the end: %s, and before %s", after, before)
		}
		if n := b.count("SELECT count(*) FROM uploads"); n > 0 {
			says("the queue still has %d uploads", n)
		}
		b.files.set(func() {
			i := slices.IndexFunc(b.files.calls, func(call string) bool {
				return !strings.HasPrefix(call, "discard ") && !strings.HasPrefix(call, "after ") && !strings.HasPrefix(call, "tidy ")
			})
			if i >= 0 {
				says("the server was asked for %q", b.files.calls)
			}
		})
	})
	return end
}

// A step can be on its way when nobody waits any more, and its call can even succeed after that. Then it finds that nobody wants to know it: nothing is
// written down, nothing is tried again, and what the server has done is what somebody else could have done.
func TestGiveUpWhileAStepIsAtWork(t *testing.T) {
	for name, at := range map[string]struct {
		part  func(b *runBench) Part
		call  string
		after map[string]string // outside of the trash, when the server has done it after all
	}{
		"rename":   {func(b *runBench) Part { return partOf(wire.OperationMove, b.goes(1, "x", "docs/y")) }, "move c_2:b/x", map[string]string{"b/docs/y": "old"}},
		"deletion": {func(b *runBench) Part { return partOf(wire.OperationDelete, b.goes(1, "x", "")) }, "move c_2:b/x", map[string]string{}},
		"replacement": {func(b *runBench) Part { return partOf(wire.OperationCopy, b.copies(1, "x")) }, "replace c_2:b/x",
			map[string]string{"b/x": "new"}},
		"copy": {func(b *runBench) Part { return partOf(wire.OperationCopy, b.copies(1, "y")) }, "commit c_2:b/y",
			map[string]string{"b/x": "old", "b/y": "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newRunBench(t)
				b.a.put("a/x", "new")
				b.a.put("a/y", "y")
				b.b.put("b/docs/", "")
				b.b.put("b/x", "old")
				answers := make(chan bool)
				b.files.hook = func(_ context.Context, call string) error {
					if call == at.call {
						<-answers // also when nobody waits for it any more
					}
					return nil
				}
				id := b.add(at.part(b))
				time.Sleep(time.Minute)
				if _, err := b.Cancel(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Hour)
				if _, err := b.tryTake(id); wire.CodeOf(err) != wire.CodeInUse {
					t.Fatalf("the part was taken, although a call is on its way: %v", err)
				}
				r := b.givesUp(id)[1]
				if r.State != wire.ItemFailed || r.Error == nil || !strings.Contains(r.Error.Message, "nobody knows whether") {
					t.Errorf("got %+v, %+v", r, r.Error)
				}
				trash := packJSON(b.trash(other))
				b.files.set(func() { b.files.calls = nil })
				close(answers)
				time.Sleep(48 * time.Hour)
				if now := packJSON(b.trash(other)); now != trash {
					t.Errorf("the list of the trash has changed from %v to %v", trash, now)
				}
				if n := b.count("SELECT count(*) FROM uploads"); n > 0 {
					t.Errorf("the queue still has %d uploads", n)
				}
				now := b.outsideTrash()
				maps.DeleteFunc(now, func(path, _ string) bool { return strings.HasSuffix(path, "/") || strings.Contains(path, ".partial") })
				if !maps.Equal(now, at.after) {
					t.Errorf("there is %v, and not %v; the calls were %q", now, at.after, b.files.calls)
				}
			})
		})
	}
}
