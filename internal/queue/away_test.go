package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// thing is what a program wants to delete or rename, as it has seen it.
func (p *programs) thing(path string) changes.Thing {
	p.t.Helper()
	w := changes.Thing{At: at(there, path), Seen: p.seen(path)}
	p.do(func(tx *sql.Tx) error {
		c, _, err := changes.At(tx, w.At)
		if w.Change = c.N; c.Base != nil {
			w.Sent = c.Base.Version
		}
		return err
	})
	return w
}

func (p *programs) unlink(path string) error {
	p.t.Helper()
	return p.steps.Trash(p.t.Context(), theVolume, p.thing(path))
}

func (p *programs) renames(from, to string) error {
	p.t.Helper()
	return p.steps.Move(p.t.Context(), theVolume, p.thing(from), at(there, to))
}

func (p *programs) wantCode(what string, err error, want wire.Code) {
	p.t.Helper()
	if err == nil || wire.CodeOf(err) != want {
		p.t.Errorf("%s: got error %v, want %s", what, err, want)
	}
}

// putBackAll brings back what programs have deleted within the hour.
func (p *programs) putBackAll() {
	p.t.Helper()
	if _, err := p.Restore(p.t.Context(), p.work().ID); err != nil {
		p.t.Fatal(err)
	}
}

func TestProgramDeletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/a.txt", "a")
		p.put(there, "docs/b.txt", "b")
		if err := p.unlink("docs/a.txt"); err != nil {
			t.Fatal(err)
		}
		// Right after the answer, and not some time later.
		p.wantServer("one is deleted", map[string]string{"docs/": "", "docs/b.txt": "b", "trash: docs/a.txt": "a"})
		stale := p.thing("docs/b.txt")
		p.files.set(func() { p.files.servers[there].files["docs/b.txt"].text = "of somebody else" })
		p.wantCode("another version", p.steps.Trash(t.Context(), theVolume, stale), wire.CodeChanged)
		p.files.set(func() { delete(p.files.servers[there].files, "docs/b.txt") })
		p.wantCode("a missing one", p.steps.Trash(t.Context(), theVolume, stale), wire.CodePathNotFound)
		p.put(there, "docs/a.txt", "another a")
		if err := p.unlink("docs/a.txt"); err != nil {
			t.Fatal(err)
		}
		p.wantServer("the same name again", map[string]string{"docs/": "", "trash: docs/a.txt": "a", "trash: docs/a (2).txt": "another a"})
		if err := p.unlink("docs"); err != nil {
			t.Fatal(err)
		}
		p.settled()
		w := p.work()
		if w.Volume.Deleted != 3 || w.InTrash != 3 || w.Files.Total != 3 || w.Files.Failed != 0 || w.State != wire.TransferFinished {
			t.Errorf("the transfer has %+v, %+v, %d in the trash", w.Volume, w.Files, w.InTrash)
		}
		p.putBackAll()
		p.settled()
		one, other := "a", "another a" // nobody has said which of them comes first
		if p.files.is(func() bool { return p.files.servers[there].files["docs/a.txt"].text == other }) {
			one, other = other, one
		}
		p.wantServer("put back", map[string]string{"docs/": "", "docs/a.txt": one, "docs/a (2).txt": other})
		p.tidyAtLast(t)
	})
}

// The answer to a rename or a deletion is lost, and nothing has happened. The look before the next try fails too, and meanwhile somebody else saves
// the file. No program has seen that one, so it stays where it is.
func TestProgramTakesOnlyWhatItHasSeen(t *testing.T) {
	for what, does := range map[string]func(p *programs) error{
		"a rename":   func(p *programs) error { return p.renames("docs/a.txt", "docs/c.txt") },
		"a deletion": func(p *programs) error { return p.unlink("docs/a.txt") },
	} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "docs/a.txt", "a")
				p.put(there, "docs/b.txt", "b")
				p.files.failing("move c_1:docs/a.txt", 1, errBadLuck)
				looks := 0
				p.files.before("look c_1:docs/a.txt", func() error {
					if looks++; looks != 2 {
						return nil
					}
					p.files.set(func() {
						p.files.servers[there].files["docs/a.txt"] = &data{text: "of somebody else", mtime: time.Now()}
					})
					return errBadLuck
				})
				p.wantCode(what, does(p), wire.CodeChanged)
				p.settled()
				p.wantServer("afterwards", map[string]string{"docs/": "", "docs/a.txt": "of somebody else", "docs/b.txt": "b"})
				p.tidyAtLast(t)
			})
		})
	}
}

// What a program has saved and the server has never seen is only here. It can come back too, unless it was there only for a moment.
func TestProgramDeletesWhatIsOnlyHere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/", "")
		p.put(there, "docs/old.txt", "server")
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.save("docs/a.txt", "a", nil)
		p.save("docs/old.txt", "newer", p.base("docs/old.txt"))
		time.Sleep(time.Minute)
		p.save("docs/tmp", "of an editor", nil)
		gone := p.thing("docs/tmp")
		if err := p.steps.Trash(t.Context(), theVolume, gone); err != nil {
			t.Fatal(err)
		}
		a := p.thing("docs/a.txt")
		if err := p.steps.Trash(t.Context(), theVolume, a); err != nil {
			t.Fatal(err)
		}
		p.wantList("in the outage", "deleted docs/a.txt", "queued docs/old.txt, waits: remote_unreachable")
		p.wantCode("once more", p.steps.Trash(t.Context(), theVolume, a), wire.CodeChanged)
		p.wantCode("at the server", p.unlink("docs/old.txt"), wire.CodeRemoteUnreachable)
		p.files.set(func() { p.files.servers[there].down = nil })
		time.Sleep(time.Hour)
		p.put(there, "docs/b.txt", "b")
		p.files.failing("upload c_1:docs/b.txt", 3, wire.Errorf(wire.CodeRemoteDenied, "no"))
		p.save("docs/b.txt", "newer b", p.base("docs/b.txt"))
		p.settled()
		if err := p.unlink("docs/b.txt"); err != nil {
			t.Fatal(err)
		}
		p.wantServer("all is deleted", map[string]string{"docs/": "", "docs/old.txt": "newer", "trash: docs/old.txt": "server", "trash: docs/b.txt": "b"})
		p.wantList("all is deleted", "deleted docs/a.txt", "deleted docs/b.txt")
		p.settled()
		if w := p.work(); w.InTrash != 1 || w.Volume.Deleted != 1 {
			t.Errorf("%d can come back of %+v", w.InTrash, w.Volume)
		}
		p.putBackAll()
		p.settled()
		p.wantServer("put back", map[string]string{"docs/": "", "docs/old.txt": "newer", "trash: docs/old.txt": "server", "docs/b.txt": "newer b", "trash: docs/b.txt": "b"})
		p.wantList("put back", "deleted docs/a.txt")
		all, _ := p.List(t.Context())
		first := all[slices.IndexFunc(all, func(t wire.Transfer) bool { return t.Volume != nil && t.InTrash > 0 })]
		if back, err := p.Restore(t.Context(), first.ID); err != nil {
			t.Fatal(err)
		} else if back.ID != first.ID || back.InTrash != 0 {
			t.Errorf("all of it is on its way, and the answer says that %d can come back: %+v", back.InTrash, back)
		}
		p.settled()
		p.wantList("both hours")
		p.tidyAtLast(t)
	})
}

// A program deletes what is only here, and it was sent a moment ago. Then it goes to the trash of the server.
func TestProgramDeletesWhatWasJustSent(t *testing.T) {
	for _, ignoresCase := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			p.files.set(func() { p.files.servers[there].names.IgnoreCase = ignoresCase })
			var c changes.Change
			p.do(func(tx *sql.Tx) (err error) {
				c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at(there, "Notes.txt"), IgnoreCase: ignoresCase, File: "f", Empty: true})
				return err
			})
			p.whole(c.N, c.Next, "mine")
			p.opens(c.N) // or not: the row can be gone as well
			w := p.thing("Notes.txt")
			p.wantList("before", "settling Notes.txt")
			time.Sleep(time.Minute)
			if ignoresCase {
				p.closes(c.N)
			}
			if err := p.steps.Trash(t.Context(), theVolume, w); err != nil {
				t.Error(err)
			}
			p.closes(c.N)
			p.settled()
			p.wantServer("afterwards", map[string]string{"trash: Notes.txt": "mine"})
			p.tidyAtLast(t)
		})
	}
}

// rm -r deletes the files first, and then each folder. The button for the whole hour brings all of it back.
func TestProgramDeletesATree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		for _, path := range []string{"docs/a", "docs/sub/b", "docs/sub/deep/c"} {
			p.put(there, path, path)
		}
		p.files.set(func() { p.files.servers[there].stays = nil })
		before := p.files.servers[there].tree()
		removeAll := func() {
			for _, path := range []string{"docs/a", "docs/sub/b", "docs/sub/deep/c", "docs/sub/deep", "docs/sub", "docs"} {
				if err := p.unlink(path); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
			}
		}
		removeAll()
		p.wantServer("rm -r", map[string]string{"trash: docs/a": "docs/a", "trash: docs/sub/b": "docs/sub/b", "trash: docs/sub/deep/c": "docs/sub/deep/c"})
		// The same names again, within the hour: the folders in the trash of the first ones are gone with them.
		for _, path := range []string{"docs/a", "docs/sub/b", "docs/sub/deep/c"} {
			p.put(there, path, "new "+path)
		}
		begin := time.Now()
		removeAll()
		if took := time.Since(begin); took > 100*time.Millisecond { // SQLite can wait for one, if somebody else is just writing
			t.Errorf("the second time has taken %v", took)
		}
		p.settled()
		if w := p.work(); w.Volume.Deleted != 12 || w.InTrash != 12 {
			t.Errorf("deleted %+v, in the trash %d", w.Volume, w.InTrash)
		}
		p.putBackAll()
		p.settled()
		p.files.set(func() {
			for path, text := range before {
				if got := p.files.servers[there].tree(); !strings.Contains(path, TrashName) && got[path] != text && got[path] != "new "+text {
					t.Errorf("%s has %q", path, got[path])
				}
			}
		})
		p.tidyAtLast(t)
	})
}

func TestProgramRenames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/a.txt", "a")
		p.put(there, "docs/b.txt", "b")
		if err := p.renames("docs/a.txt", "docs/c.txt"); err != nil {
			t.Fatal(err)
		}
		p.wantServer("a file", map[string]string{"docs/": "", "docs/b.txt": "b", "docs/c.txt": "a"})
		p.wantCode("over a file", p.renames("docs/b.txt", "docs/c.txt"), wire.CodeExists)
		p.wantCode("into itself", p.renames("docs", "docs/sub"), wire.CodeBadRequest)
		p.wantCode("into a folder that is not there", p.renames("docs/b.txt", "none/b.txt"), wire.CodePathNotFound)
		change := p.save("docs/new.txt", "new", nil, "b.txt")
		p.opens(change)
		p.wantCode("over what a program has saved", p.renames("docs/b.txt", "docs/new.txt"), wire.CodeExists)
		if err := p.renames("docs", "papers"); err != nil {
			t.Fatal(err)
		}
		p.wantList("in a folder with another name", "settling papers/new.txt")
		time.Sleep(time.Minute)
		p.wantServer("a folder", map[string]string{"papers/": "", "papers/b.txt": "b", "papers/c.txt": "a", "papers/new.txt": "new"})
		p.closes(change)
		p.settled()
		if w := p.work(); w.Volume.Moved != 2 || w.Volume.Sent != 1 || w.Files.Failed != 0 || w.Files.Total != 3 {
			t.Errorf("the transfer has %+v, %+v", w.Volume, w.Files)
		}
		var came, gone bool
		p.mu.Lock()
		for _, n := range p.news {
			_, isThere := n.Came[at(there, "papers")]
			came, gone = came || isThere, gone || slices.Contains(n.Gone, at(there, "docs"))
		}
		p.mu.Unlock()
		if !came || !gone {
			t.Errorf("nobody was told of the new name: %v, %v", came, gone)
		}
		p.tidyAtLast(t)
	})
}

// A program renames or deletes what is just being sent. That is given up first, or waited for if the copy is proven.
func TestProgramStopsASending(t *testing.T) {
	for _, call := range []string{"look c_1:docs/a.txt", "put c_1:docs/a.txt", "after upload c_1:docs/a.txt", "commit c_1:docs/a.txt", "after commit c_1:docs/a.txt"} {
		for _, isMove := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "docs/b.txt", "b")
				reached, goOn := make(chan bool, 1), make(chan bool)
				isFirst := true
				p.files.set(func() {
					p.files.hook = func(ctx context.Context, c string) error {
						if strings.HasPrefix(c, call) && isFirst {
							isFirst = false
							reached <- true
							select {
							case <-goOn:
							case <-ctx.Done():
							}
						}
						return nil
					}
				})
				p.save("docs/a.txt", "mine", nil, "b.txt")
				<-reached
				ended := make(chan error, 1)
				w := p.thing("docs/b.txt")
				w.At, w.Seen.Path, w.Seen.Name, w.Seen.Kind, w.Seen.Size, w.Seen.MTime, w.Change = at(there, "docs"), "docs", "docs", wire.Folder, nil, nil, 0
				go func() {
					if isMove {
						ended <- p.steps.Move(t.Context(), theVolume, w, at(there, "papers"))
						return
					}
					ended <- p.steps.Trash(t.Context(), theVolume, p.thing("docs/a.txt"))
				}()
				time.Sleep(time.Second)
				close(goOn)
				if err := <-ended; err != nil {
					t.Errorf("%s, a rename %v: %v", call, isMove, err)
				}
				p.settled()
				if isMove {
					p.wantServer(call, map[string]string{"papers/": "", "papers/a.txt": "mine", "papers/b.txt": "b"})
					p.wantList(call)
				} else {
					p.files.set(func() {
						if p.files.servers[there].files["docs/a.txt"] != nil {
							t.Errorf("%s: it was sent after its deletion", call)
						}
					})
				}
				p.tidyAtLast(t)
			})
		}
	}
}

// A program gives a folder another name while a file in it is just being sent. As long as the queue waits for that, others can begin files in the
// folder. Then nobody can any more, and the core hears of that moment before the server does anything.
func TestProgramRenamesAFolderThatIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/b.txt", "b")
		sending, goOn := make(chan bool, 1), make(chan bool)
		p.files.before("put c_1:docs/a.txt", func() error {
			sending <- true
			<-goOn
			return nil
		})
		p.save("docs/a.txt", "mine", nil, "b.txt")
		<-sending
		hasLeft, isRenamed := false, false
		isBusy := func() bool {
			var err error
			p.do(func(tx *sql.Tx) error { err = p.steps.Busy(tx, at(there, "docs/new.txt"), true); return nil })
			return err != nil
		}
		p.files.before("move c_1:docs", func() error {
			if isRenamed = true; !hasLeft || !isBusy() {
				t.Errorf("when the server gives it another name, the core knows it: %v, and nobody can begin anything there: %v", hasLeft, isBusy())
			}
			return nil
		})
		ended := make(chan error, 1)
		go func() {
			ended <- p.steps.Move(t.Context(), theVolume, changes.Thing{At: at(there, "docs"), Seen: &wire.Entry{Name: "docs", Path: "docs", Kind: wire.Folder}, Leaves: func() { hasLeft = true }}, at(there, "papers"))
		}()
		time.Sleep(10 * time.Second)
		if hasLeft || isBusy() {
			t.Errorf("while a file is being sent, the core has heard that the folder leaves: %v, and nobody can begin anything there: %v", hasLeft, isBusy())
		}
		change := p.save("docs/new.txt", "new", nil, "b.txt")
		p.opens(change)
		close(goOn)
		if err := <-ended; err != nil || !isRenamed {
			t.Errorf("the rename: %v, at the server: %v", err, isRenamed)
		}
		if isBusy() {
			t.Error("after the end, a step is still in the way")
		}
		p.closes(change)
		p.settled()
		p.wantServer("afterwards", map[string]string{"papers/": "", "papers/a.txt": "mine", "papers/b.txt": "b", "papers/new.txt": "new"})
		p.tidyAtLast(t)
	})
}

// The same for a file that the server has in an older version. If the new one gets its name while the program waits, that is what the program
// means.
func TestProgramStopsAReplacement(t *testing.T) {
	for _, call := range []string{"put c_1:a.txt", "after upload c_1:a.txt", "first c_1:a.txt", "second c_1:a.txt", "after replace c_1:a.txt"} {
		for _, isMove := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "a.txt", "old")
				reached, goOn := make(chan bool, 1), make(chan bool)
				isFirst := true
				p.files.before(call, func() error {
					if isFirst {
						isFirst = false
						reached <- true
						<-goOn
					}
					return nil
				})
				w := p.thing("a.txt")
				w.Change = p.save("a.txt", "newer", p.base("a.txt"))
				<-reached
				time.AfterFunc(time.Second, func() { close(goOn) })
				var err error
				if isMove {
					err = p.steps.Move(t.Context(), theVolume, w, at(there, "b.txt"))
				} else {
					err = p.steps.Trash(t.Context(), theVolume, w)
				}
				if err != nil {
					t.Errorf("%s, a rename %v: %v", call, isMove, err)
				}
				p.settled()
				p.files.set(func() {
					v := p.files.servers[there]
					if v.files["a.txt"] != nil || isMove && (v.files["b.txt"] == nil || v.files["b.txt"].text != "newer") {
						t.Errorf("%s, a rename %v: the server has %v", call, isMove, v.tree())
					}
				})
				p.tidyAtLast(t)
			})
		}
	}
}

// A newer version waits while the one before it is sent, and a program stops that, or the server refuses it. Nobody needs the older one any
// more, so it does not stay in the spool until the next start.
func TestOldVersionsLeaveTheSpool(t *testing.T) {
	// The same after a crash, also if a program stops it while the server is away, or before the queue has looked how far it was.
	for _, stops := range []string{"never", "while the server is away", "at once"} {
		synctest.Test(t, func(t *testing.T) { oldVersionAfterACrash(t, stops) })
	}
	for _, isStopped := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			isFirst := true
			p.files.before("put c_1:a.txt", func() error {
				if !isFirst {
					return nil
				}
				isFirst = false
				change := p.save("a.txt", "newer", nil)
				if !isStopped {
					return errBadLuck
				}
				go func() { // it waits until the server has let go of what was sent
					if err := p.steps.Stop(t.Context(), change); err != nil {
						t.Error(err)
					}
				}()
				time.Sleep(100 * time.Millisecond)
				return nil
			})
			p.save("a.txt", "first", nil)
			time.Sleep(3 * time.Second)
			p.settled()
			p.wantServer("afterwards", map[string]string{"a.txt": "newer"})
			p.tidyAtLast(t)
		})
	}
}

// The disk is slow, so a program has the answer to its last step only now. It gets the usual time for its next one.
func TestHeldForAProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		change := p.save("a.txt", "text", nil)
		time.Sleep(changes.Settle - time.Millisecond)
		first, second := p.steps.Hold(change), p.steps.Hold(change)
		second()
		time.Sleep(10 * changes.Settle)
		first()
		time.Sleep(changes.Settle - time.Millisecond)
		p.wantServer("while the program is at it", map[string]string{})
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "text"})
	})
}

// A program comes to a file that waits in the queue already. It has its time there too, however soon there is a place for the file.
func TestHeldInTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.before("put c_1:large", func() error { time.Sleep(10 * time.Second); return nil })
		for i := range 4 {
			p.save(fmt.Sprint("large ", i), "large", nil)
		}
		change := p.save("small", "small", nil)
		time.Sleep(changes.Settle + time.Second)
		if list := p.list(); list[4] != "queued small" {
			t.Fatalf("the list has %q", list)
		}
		free := p.steps.Hold(change)
		time.Sleep(15 * time.Second)
		mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		p.do(func(tx *sql.Tx) error { return changes.SetTime(tx, change, mtime) })
		p.files.set(func() { p.files.servers[wire.SpoolID].files["5"].mtime = mtime })
		free()
		p.settled()
		if e := p.seen("small"); e == nil || !e.MTime.Equal(mtime) {
			t.Errorf("the server has %+v", e)
		}
		p.tidyAtLast(t)
	})
}

// A program saves a file every second and gives it its permissions each time, for which it holds the change, on a fast disk and on a slow one.
// The server gets it once a minute all the same.
func TestHeldAgainAndAgain(t *testing.T) {
	for _, wait := range []time.Duration{0, 700 * time.Millisecond} {
		t.Run(wait.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				var sent []time.Duration
				last := ""
				begin := time.Now()
				for second := range 130 {
					free := p.steps.Hold(p.save("a.txt", strconv.Itoa(second), p.base("a.txt")))
					time.Sleep(wait)
					free()
					time.Sleep(time.Second - wait)
					p.files.set(func() {
						if f := p.files.servers[there].files["a.txt"]; f != nil && f.text != last {
							last = f.text
							sent = append(sent, time.Since(begin))
						}
					})
				}
				if len(sent) != 2 || sent[0] < changes.Longest || sent[0] > changes.Longest+5*time.Second {
					t.Errorf("sent after %v", sent)
				}
				p.settled()
			})
		})
	}
}

func oldVersionAfterACrash(t *testing.T, stops string) {
	isAway := stops == "while the server is away"
	p := withPrograms(t)
	crashed, isFirst := make(chan bool, 1), true
	change := int64(0)
	p.files.before("put c_1:a.txt", func() error {
		if isFirst {
			isFirst = false
			change = p.save("a.txt", "newer", nil)
			p.files.set(func() { p.files.dead = true })
			crashed <- true
		}
		return nil
	})
	p.save("a.txt", "first", nil)
	<-crashed
	if isAway {
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
	}
	if stops == "at once" {
		p.do(func(tx *sql.Tx) error { return exec(tx, sqlf("UPDATE uploads SET starts = 2")) }) // after two crashes, the queue waits first
	}
	p.crashes()
	if stops == "at once" {
		if err := p.steps.Stop(t.Context(), change); err != nil {
			t.Error(err)
		}
	}
	if isAway {
		time.Sleep(time.Minute)
		if err := p.steps.Stop(t.Context(), change); err != nil {
			t.Error(err)
		}
		p.files.set(func() { p.files.servers[there].down = nil })
	}
	p.settled()
	p.wantServer("after a crash", map[string]string{"a.txt": "newer"})
	p.tidyAtLast(t)
}

// A program waits at most 30 seconds. What has not begun by then never happens, and what has begun is found out later.
func TestProgramWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a", "a")
		p.put(there, "b", "b")
		if _, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil { // so that the gate is open
			t.Fatal(err)
		}

		p.files.failing("look c_1", 1000, errBadLuck)
		begin := time.Now()
		err := p.unlink("a")
		if took := time.Since(begin); err == nil || took > 31*time.Second {
			t.Errorf("without a look: %v after %v", err, took)
		}
		p.files.set(func() { p.files.hook = nil })
		time.Sleep(time.Hour)
		p.wantServer("it has never begun", map[string]string{"a": "a", "b": "b"})

		// The second try is on its way when the program is ended. So the reason of the first one, after which nothing had happened, says
		// too much.
		tries := 0
		p.files.before("move c_1:a", func() error {
			if tries++; tries == 1 {
				return &Refused{Err: wire.Errorf(wire.CodeInUse, "somebody has it open")}
			}
			time.Sleep(5 * time.Second)
			return nil
		})
		short, stop := context.WithTimeout(t.Context(), 7*time.Second) // the second try comes after five
		defer stop()
		if err := p.steps.Move(short, theVolume, p.thing("a"), at(there, "c")); err == nil || wire.CodeOf(err) == wire.CodeInUse {
			t.Errorf("a program hears %v, and the server is at it", err)
		}
		p.settled()
		p.files.set(func() { p.files.hook = nil })
		p.wantServer("found out later", map[string]string{"c": "a", "b": "b"})
		if err := p.renames("c", "a"); err != nil {
			t.Fatal(err)
		}
		p.settled()
		if err := p.Remove(t.Context(), p.work().ID); err != nil {
			t.Fatal(err)
		}
		if n := p.count("SELECT count(*) FROM items"); n != 0 {
			t.Errorf("%d items are left", n)
		}
		if n := p.count("SELECT count(*) FROM transfers"); n != 0 {
			t.Errorf("%d transfers without any item", n)
		}

		// The program is ended while the server takes its time.
		ctx, cancel := context.WithCancel(t.Context())
		p.files.set(func() { p.files.late = func(Move) time.Duration { return time.Minute } })
		w := p.thing("a")
		time.AfterFunc(time.Second, cancel)
		begin = time.Now()
		if err := p.steps.Trash(ctx, theVolume, w); !errors.Is(err, context.Canceled) && wire.CodeOf(err) != wire.CodeRemoteTimeout || time.Since(begin) > 2*time.Second {
			t.Errorf("a program that was ended: %v after %v", err, time.Since(begin))
		}
		p.files.set(func() { p.files.late = nil })
		p.settled()
		p.wantServer("found out later", map[string]string{"b": "b", "trash: a": "a"})

		// The request was lost on its way. The program has got an error, so nobody deletes the file later: only the end is found out.
		p.files.failing("move c_1:b", 1, errTimeout)
		if err := p.unlink("b"); err == nil {
			t.Error("a lost request looks like a deletion")
		}
		p.settled()
		time.Sleep(time.Hour)
		p.wantServer("a lost request", map[string]string{"b": "b", "trash: a": "a"})

		// A shut gate is an answer at once.
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.wantCode("in an outage", p.unlink("b"), wire.CodeRemoteUnreachable)
		begin = time.Now()
		w = changes.Thing{At: at(there, "b"), Seen: p.seen("b")}
		p.wantCode("with a shut gate", p.steps.Trash(t.Context(), theVolume, w), wire.CodeRemoteUnreachable)
		p.wantCode("a folder with a shut gate", p.steps.MakeFolder(t.Context(), at(there, "new")), wire.CodeRemoteUnreachable)
		if took := time.Since(begin); took > 3*time.Second {
			t.Errorf("the answers took %v", took)
		}
		p.files.set(func() { p.files.servers[there].down = nil })
		time.Sleep(time.Hour)
		p.wantServer("nothing happens after an error", map[string]string{"b": "b", "trash: a": "a"})
		p.tidyAtLast(t)
	})
}

// A program has got an error for a deletion, and the disk of this computer is full, so nobody can take that back. The file is not deleted
// later, as soon as there is room.
func TestProgramHasGivenUpOnAFullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a", "a")
		if _, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil { // so that the gate is open
			t.Fatal(err)
		}
		p.files.failing("look c_1", 1000, errBadLuck)
		time.AfterFunc(20*time.Second, func() {
			p.exec("CREATE TRIGGER is_full BEFORE DELETE ON items BEGIN SELECT RAISE(ABORT, 'full'); END")
		})
		p.wantCode("without a look", p.unlink("a"), wire.CodeRemoteTimeout)
		p.files.set(func() { p.files.hook = nil })
		time.Sleep(time.Second)
		p.exec("DROP TRIGGER is_full")
		time.Sleep(time.Hour)
		p.wantServer("afterwards", map[string]string{"a": "a"})
		p.settled()
		p.tidyAtLast(t)
	})
}

// The same, and nobody can take the step back for a while. It is in the way of no program: the next one can delete the file or save it.
func TestProgramComesAfterAStepThatIsGivenUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a", "a")
		p.put(there, "b", "b")
		p.files.before("look c_1", func() error { time.Sleep(20 * time.Second); return nil })
		for _, path := range []string{"a", "b"} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			what := p.thing(path)
			go func() { _ = p.steps.Trash(ctx, theVolume, what) }()
		}
		time.Sleep(500 * time.Millisecond)
		p.exec("CREATE TRIGGER is_full BEFORE DELETE ON items BEGIN SELECT RAISE(ABORT, 'full'); END")
		time.Sleep(2 * time.Second)
		p.exec("DROP TRIGGER is_full")
		if n := p.count("SELECT count(*) FROM items WHERE how = 'trash' AND state = 'queued'"); n != 2 {
			t.Fatalf("%d steps are left", n)
		}
		p.files.set(func() { p.files.hook = nil })
		if err := p.busy("b", true); err != nil {
			t.Errorf("a program cannot save: %v", err)
		}
		time.Sleep(3 * time.Second) // the queue tries whether the disk has room again
		if err := p.unlink("a"); err != nil {
			t.Errorf("a program cannot delete: %v", err)
		}
		p.settled()
		time.Sleep(time.Minute) // until the first looks have ended
		p.wantServer("afterwards", map[string]string{"b": "b", "trash: a": "a"})
		if n := p.count("SELECT seq FROM sqlite_sequence WHERE name = 'uploads'"); n != 1 {
			t.Errorf("%d steps have begun, and two of three are given up", n) // for a moment, they would be in the way
		}
		p.tidyAtLast(t)
	})
}

// A program is ended while the disk of this computer stands still, and another change is before its own. It does not hang until the disk goes
// on. What has not begun by then does not happen.
func TestProgramIsEndedOnASlowDisk(t *testing.T) {
	for call, want := range map[string]string{"look c_1:a": "a", "move c_1:a": "b"} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			p.put(there, "a", "text")
			p.files.before(call, func() error { time.Sleep(10 * time.Second); return nil })
			time.AfterFunc(2*time.Second, func() {
				p.do(func(*sql.Tx) error { time.Sleep(25 * time.Second); return nil })
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			begin := time.Now()
			if err := p.steps.Move(ctx, theVolume, p.thing("a"), at(there, "b")); err == nil || time.Since(begin) > 5*time.Second {
				t.Errorf("%s: %v after %v", call, err, time.Since(begin))
			}
			p.settled()
			p.wantServer(call, map[string]string{want: "text"})
			p.tidyAtLast(t)
		})
	}
}

// Nobody can end a flush. A program that is ended during one does not wait for it either, and has got an error. So from then on, nobody asks
// the server for what it wanted. As soon as the disk goes on, the same can be done again.
func TestProgramIsEndedDuringAFlush(t *testing.T) {
	const still = 25 * time.Second
	for name, test := range map[string]struct {
		isMove bool
		begins func(p *programs) // before the step
	}{
		"a deletion is written down": {false, func(p *programs) { p.standsStill(still) }},
		"a rename is written down":   {true, func(p *programs) { p.standsStill(still) }},
		"a deletion begins":          {false, func(p *programs) { time.AfterFunc(time.Second, func() { p.standsStill(still) }) }},
		"a rename begins":            {true, func(p *programs) { time.AfterFunc(time.Second, func() { p.standsStill(still) }) }},
		"a deletion gets another name in the trash": {false, func(p *programs) {
			p.files.failing("move c_1:a", 1, ErrExists)
			p.files.before("move c_1:a", func() error { p.standsStill(still); return nil })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "a", "text")
				if _, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil {
					t.Fatal(err)
				}
				p.files.before("look c_1:a", func() error { time.Sleep(2 * time.Second); return nil })
				what := p.thing("a")
				does := func(ctx context.Context) error {
					if test.isMove {
						return p.steps.Move(ctx, theVolume, what, at(there, "b"))
					}
					return p.steps.Trash(ctx, theVolume, what)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				test.begins(p)
				begin := time.Now()
				err := does(ctx)
				if took := time.Since(begin); !errors.Is(err, context.DeadlineExceeded) || took > 5*time.Second {
					t.Errorf("%v after %v", err, took)
				}
				asked := p.files.count("move ")
				time.Sleep(time.Hour)
				p.wantServer("nobody waits", map[string]string{"a": "text"})
				if now := p.files.count("move "); now != asked {
					t.Errorf("the server was asked for %d renames after the error", now-asked)
				}
				p.settled()
				p.files.set(func() { p.files.hook = nil })
				if err := does(t.Context()); err != nil {
					t.Error(err)
				}
				p.settled()
				p.tidyAtLast(t)
			})
		})
	}
}

// The same, and the program tries once more at once. What it has given up is still about to be written down then.
func TestProgramIsEndedAndTriesAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a", "text")
		if _, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil {
			t.Fatal(err)
		}
		what := p.thing("a")
		p.standsStill(20 * time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := p.steps.Trash(ctx, theVolume, what); err == nil {
			t.Error("a deletion that nobody has written down")
		}
		if err := p.steps.Trash(t.Context(), theVolume, what); err != nil {
			t.Errorf("once more: %v", err)
		}
		p.settled()
		p.wantServer("afterwards", map[string]string{"trash: a": "text"})
		p.tidyAtLast(t)
	})
}

// A program deletes what it has saved, or writes it anew, while that is on its way and the disk stands still.
func TestProgramStopsOnASlowDisk(t *testing.T) {
	for name, does := range map[string]func(ctx context.Context, p *programs, what changes.Thing) error{
		"a deletion": func(ctx context.Context, p *programs, what changes.Thing) error {
			return p.steps.Trash(ctx, theVolume, what)
		},
		"a stop": func(ctx context.Context, p *programs, what changes.Thing) error {
			return p.steps.Stop(ctx, what.Change)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.files.before("put c_1:a", func() error { time.Sleep(10 * time.Second); return nil })
				p.save("a", "mine", nil)
				what := p.thing("a")
				time.Sleep(changes.Settle + time.Second)
				p.standsStill(20 * time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				begin := time.Now()
				if err := does(ctx, p, what); !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 5*time.Second {
					t.Errorf("%v after %v", err, time.Since(begin))
				}
				p.settled()
				p.wantServer("nothing is lost", map[string]string{"a": "mine"})
				p.tidyAtLast(t)
			})
		})
	}
}

// The time of a program is over while its own transaction is on its way. It hears that, and not what the database says about it. The number of
// its item was never written down, so the next program can get it, and is not given up with the first one.
func TestProgramIsEndedDuringItsTransaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second, errNoAnswer)
		defer cancel()
		err := p.db.Write(ctx, func(tx *sql.Tx) error {
			time.Sleep(2 * time.Second)
			return exec(tx, sqlf("DELETE FROM items"))
		})
		if got := endOf(ctx, err); got != errNoAnswer {
			t.Errorf("a program hears %v", got)
		}
		if _, got := p.endOfItem(ctx, item{n: 7}); got != errNoAnswer { // which was taken away at the same moment
			t.Errorf("a program hears %v about its item", got)
		}
		p.volumes.awaited[7] = t.Context()
		if p.isOver(ctx, 7); !p.isAwaited(7) {
			t.Error("the program with the same number is given up too")
		}
		p.isOver(t.Context(), 7)
	})
}

// A program is ended before anybody has counted what is in its folder in an object store, or while that is written down. Then nothing was
// copied, and nothing is.
func TestProgramIsEndedBeforeARelocation(t *testing.T) {
	for name, begins := range map[string]func(p *programs){
		"a slow server": func(p *programs) {
			p.files.before("look for", func() error { time.Sleep(10 * time.Second); return nil })
		},
		"it begins": func(p *programs) {
			p.files.before("store", func() error { p.standsStill(20 * time.Second); return nil })
		},
		"it is counted": func(p *programs) {
			p.files.before("counted", func() error { p.standsStill(20 * time.Second); return nil })
		},
	} {
		for _, way := range []wire.Way{wire.WayCopy, wire.WayVersions} {
			t.Run(name+", "+string(way), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := withPrograms(t)
					v := p.bucketed(way)
					want := album(v)
					what := p.thing("b/one.txt")
					begins(p)
					ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
					defer cancel()
					if err := p.steps.Trash(ctx, theVolume, what); err == nil {
						t.Error("it has ended before the program")
					}
					time.Sleep(time.Hour)
					p.settled()
					p.wantAll(there, want)
				})
			})
		}
	}
}

// A program is ended while its folder gets another name in an object store, one file after the other, and a request fails. That goes on: a
// half of the folder at each name would be worse.
func TestProgramIsEndedDuringARelocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		v := p.bucketed(wire.WayCopy)
		want := movedIn(album(v), "b/photos", "b/pictures")
		p.files.failing("copy", 1, errBadLuck)
		p.files.waiting("copy")
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		if err := p.steps.Move(ctx, theVolume, p.thing("b/photos"), at(there, "b/pictures")); err == nil {
			t.Error("it has ended before the program")
		}
		p.settled()
		p.wantAll(there, want)
	})
}

func TestProgramMakesAFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		for range 2 {
			if err := p.steps.MakeFolder(t.Context(), at(there, "docs")); err != nil {
				t.Fatal(err)
			}
		}
		p.wantCode("below one that is not there", p.steps.MakeFolder(t.Context(), at(there, "none/new")), wire.CodePathNotFound)
		p.files.set(func() { p.files.servers[there].noHas, p.files.servers[there].vague = true, true })
		p.wantCode("at a server that never says so", p.steps.MakeFolder(t.Context(), at(there, "none/new")), wire.CodePathNotFound)
		p.wantServer("afterwards", map[string]string{"docs/": ""})
		p.put(here, "big/x", "x")
		p.files.waiting("upload c_1:docs/big/x")
		tr := p.create("", at(there, "docs"), at(here, "big"))
		p.wantCode("where a copy is to go", p.steps.MakeFolder(t.Context(), at(there, "docs/big")), wire.CodeInUse)
		p.finish(tr.ID)
	})
}

// The engine crashes at each call of a deletion or a rename. Then its program has got no answer. It has happened or not, and what the
// program had saved there is where the file is.
func TestProgramCrash(t *testing.T) {
	t.Parallel()
	for _, isMove := range []bool{false, true} {
		run := func(t *testing.T, point string) (points []string) {
			synctest.Test(t, func(t *testing.T) {
				p := withPrograms(t)
				p.put(there, "docs/a.txt", "old")
				p.put(there, "docs/b.txt", "b")
				p.files.failing("upload", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
				p.save("docs/a.txt", "newer", p.base("docs/a.txt"), "b.txt")
				time.Sleep(10 * time.Minute)
				p.wantList("before", "failed docs/a.txt: remote_denied")
				crashed := p.crashAt(point, &points)
				w := p.thing("docs/a.txt")
				ended := make(chan error, 1)
				go func() {
					if isMove {
						ended <- p.steps.Move(context.Background(), theVolume, w, at(there, "docs/c.txt"))
					} else {
						ended <- p.steps.Trash(context.Background(), theVolume, w)
					}
				}()
				if point != "" {
					select {
					case <-crashed:
						p.crashes()
					case <-time.After(time.Minute):
						t.Fatalf("the point %s was not reached", point)
					}
				}
				if err := <-ended; err != nil && point == "" {
					t.Fatal(err)
				}
				time.Sleep(time.Hour)
				p.settled()
				stays := map[string]string{"docs/": "", "docs/a.txt": "old", "docs/b.txt": "b"}
				goes, list := map[string]string{"docs/": "", "docs/b.txt": "b", "trash: docs/a.txt": "old"}, "deleted docs/a.txt"
				if isMove {
					goes, list = map[string]string{"docs/": "", "docs/b.txt": "b", "docs/c.txt": "old"}, "failed docs/c.txt: remote_denied"
				}
				if p.seen("docs/a.txt") != nil {
					p.wantServer("it has stayed after "+point, stays)
					p.wantList("it has stayed after "+point, "failed docs/a.txt: remote_denied")
				} else {
					p.wantServer("it has gone after "+point, goes)
					p.wantList("it has gone after "+point, list)
				}
				p.tidyAtLast(t)
			})
			return points
		}
		t.Run(map[bool]string{false: "deletion", true: "rename"}[isMove], func(t *testing.T) {
			t.Parallel()
			points := run(t, "")
			if len(points) < 3 {
				t.Errorf("only %q", points)
			}
			for _, point := range points {
				t.Run(point, func(t *testing.T) {
					t.Parallel()
					run(t, point)
				})
			}
		})
	}
}

// What was saved after a deletion or a rename has begun does not go along: its program has got an error for that.
func TestProgramSavesAfterALostStep(t *testing.T) {
	for _, isMove := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			p.put(there, "a.txt", "old")
			if _, err := p.steps.IgnoresCase(t.Context(), at(there, "")); err != nil {
				t.Fatal(err)
			}
			base, w := p.base("a.txt"), p.thing("a.txt")
			p.files.set(func() { p.files.late = func(Move) time.Duration { return 20 * time.Second } })
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var err error
			want := map[string]string{"a.txt": "saved later"}
			if isMove {
				err = p.steps.Move(ctx, theVolume, w, at(there, "b.txt"))
				want["b.txt"] = "old"
			} else {
				err = p.steps.Trash(ctx, theVolume, w)
				want["trash: a.txt"] = "old"
			}
			if err == nil {
				t.Fatal("the server has not answered yet")
			}
			p.do(func(tx *sql.Tx) error { err = p.steps.Busy(tx, at(there, "a.txt"), true); return nil })
			p.wantCode("to write there meanwhile", err, wire.CodeInUse)
			// It has begun before that, so nobody has asked.
			p.do(func(tx *sql.Tx) error {
				c, err := changes.Begin(tx, changes.New{Volume: theVolume, At: at(there, "a.txt"), File: "f", Base: base, Empty: true})
				w.Change = c.N
				return err
			})
			p.whole(w.Change, 1, "saved later")
			p.settled()
			p.wantServer("afterwards", want)
			p.tidyAtLast(t)
		})
	}
}

// Nobody can stop, repeat or cancel what programs do.
func TestTransferOfAVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.save("a.txt", "mine", nil)
		time.Sleep(time.Minute)
		w := p.work()
		for what, do := range map[string]func(context.Context, string) (wire.Transfer, error){"pause": p.Pause, "cancel": p.Cancel, "resume": p.Resume, "retry": p.Retry} {
			_, err := do(t.Context(), w.ID)
			p.wantCode(what, err, wire.CodeBadRequest)
			p.wantWords(what, err, "in the folder “NAS”")
		}
		p.exec("UPDATE transfers SET name = '' WHERE id = ?", w.ID) // as if the volume had gone before it began
		for what, do := range map[string]func() error{
			"pause":  func() error { _, err := p.Pause(t.Context(), w.ID); return err },
			"resume": func() error { _, err := p.Resume(t.Context(), w.ID); return err },
			"remove": func() error { return p.Remove(t.Context(), w.ID) },
		} {
			p.wantWords(what+" without a name", do(), "in a folder that is not in the list any more, ")
		}
		p.exec("UPDATE transfers SET name = 'NAS' WHERE id = ?", w.ID)
		// Nobody can cancel it, so nobody is told to.
		err := p.Remove(t.Context(), w.ID)
		p.wantCode("remove", err, wire.CodeInUse)
		p.wantWords("remove", err, "in the folder “NAS”", "was not sent yet")
		if w.State != wire.TransferWaiting || w.Reason.Code != wire.CodeRemoteUnreachable {
			t.Errorf("it is %s, because of %+v", w.State, w.Reason)
		}
		for _, it := range p.items(w.ID, "") {
			if it.Source != at(there, "a.txt") {
				t.Errorf("a client sees %v", it.Source)
			}
		}
		_, err = p.Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(wire.SpoolID, "1")), Target: new(at(there, ""))})
		p.wantCode("a copy from the spool", err, wire.CodeBadRequest)
		p.files.set(func() { p.files.servers[there].down = nil })
		p.settled()
		// The next hour has another one.
		time.Sleep(time.Hour)
		p.save("b.txt", "mine", nil)
		p.settled()
		if next := p.work(); next.ID == w.ID {
			t.Error("two hours have one transfer")
		}
		if err := p.Remove(t.Context(), w.ID); err != nil {
			t.Error(err)
		}
	})
}

// wantWords checks a message for people. They know folders, and not volumes, and nobody can cancel what programs do.
func (p *programs) wantWords(what string, err error, words ...string) {
	p.t.Helper()
	text := err.Error()
	for _, word := range words {
		if !strings.Contains(text, word) {
			p.t.Errorf("%s: %q does not say %q", what, text, word)
		}
	}
	for _, word := range []string{"volume", "cancel"} {
		if strings.Contains(text, word) {
			p.t.Errorf("%s: %q speaks of %q", what, text, word)
		}
	}
}

// Somebody empties the trash of this hour while a program deletes something else: that goes into another folder.
func TestProgramDeletesDuringAnErase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a", "a")
		p.put(there, "b", "b")
		if err := p.unlink("a"); err != nil {
			t.Fatal(err)
		}
		p.settled()
		first := p.work().ID
		p.files.waiting("erase")
		tr := p.empty()
		if err := p.unlink("b"); err != nil {
			t.Fatal(err)
		}
		if p.work().ID == first {
			t.Error("the deletion belongs to the transfer that is just erased")
		}
		p.finish(tr.ID)
		p.settled()
		p.wantServer("afterwards", map[string]string{"trash: b": "b"})
	})
}

// Programs delete, rename and save the same few files at the same moment. Each content is there exactly once afterwards, and each program has
// heard the truth.
func TestProgramsAtOnce(t *testing.T) {
	for seed := range uint64(20) {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			random := rand.New(rand.NewPCG(seed, 1))
			paths := []string{"a", "b", "docs/a", "docs/b"}
			for _, path := range paths {
				p.put(there, path, "content of "+path)
			}
			p.put(there, "docs/z", "beside")
			p.files.set(func() {
				luck := rand.New(rand.NewPCG(seed, 2))
				p.files.hook = func(context.Context, string) error {
					p.files.mu.Lock()
					pause := time.Duration(luck.IntN(300)) * time.Millisecond
					p.files.mu.Unlock()
					time.Sleep(pause)
					return nil
				}
			})
			var working sync.WaitGroup
			for i := range 12 {
				from, to, isMove, after := paths[random.IntN(4)], paths[random.IntN(4)]+"2", random.IntN(2) == 0, time.Duration(random.IntN(2000))*time.Millisecond
				working.Go(func() {
					time.Sleep(after)
					w := changes.Thing{At: at(there, from), Seen: p.seen(from)}
					if w.Seen == nil {
						return
					}
					if i%6 == 0 { // a folder, and what is in it
						w = changes.Thing{At: at(there, "docs"), Seen: p.seen("docs")}
						if to = "papers"; w.Seen == nil {
							return
						}
						isMove = true
					}
					var err error
					if isMove {
						err = p.steps.Move(t.Context(), theVolume, w, at(there, to))
					} else {
						err = p.steps.Trash(t.Context(), theVolume, w)
					}
					if code := wire.CodeOf(err); err != nil && !slices.Contains([]wire.Code{wire.CodeInUse, wire.CodeChanged, wire.CodeExists, wire.CodePathNotFound}, code) {
						t.Errorf("a program hears %v", err)
					}
				})
			}
			working.Wait()
			p.settled()
			p.files.set(func() {
				found := map[string]int{}
				for _, d := range p.files.servers[there].files {
					found[d.text]++
				}
				for _, path := range paths {
					if found["content of "+path] != 1 {
						t.Errorf("seed %d: %s is there %d times", seed, path, found["content of "+path])
					}
				}
			})
			p.tidyAtLast(t)
		})
	}
}

// A copy that is complete gets its name whatever anybody does. As long as the server does not answer, a program hears that at once.
func TestProgramMeetsACompleteCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.before("commit c_1:a.txt", func() error {
			p.files.set(func() { p.files.servers[there].down = errUnreachable })
			return errUnreachable
		})
		change := p.save("a.txt", "mine", nil)
		time.Sleep(time.Minute)
		begin := time.Now()
		p.wantCode("in an outage", p.steps.Stop(t.Context(), change), wire.CodeInUse)
		p.do(func(tx *sql.Tx) error { // so that nobody asks for that who does not have to, see Unsent.Retry
			c, err := changes.Get(tx, change)
			if step, stepErr := changes.StepOf(tx, c); stepErr != nil || !step.IsAtWork || !step.IsComplete {
				t.Errorf("the step is %+v, %v", step, stepErr)
			}
			return err
		})
		p.wantCode("a deletion in an outage", p.steps.Trash(t.Context(), theVolume, changes.Thing{At: at(there, "a.txt"), Change: change}), wire.CodeInUse)
		if took := time.Since(begin); took > 3*time.Second {
			t.Errorf("a program has waited for %v", took)
		}
		p.files.set(func() { p.files.hook, p.files.servers[there].down = nil, nil })
		p.settled()
		p.wantServer("afterwards", map[string]string{"a.txt": "mine"})
		p.tidyAtLast(t)
	})
}

// The answer of a server that nobody has asked yet takes a while, and a program wants to change who may use a file there. Meanwhile somebody
// copies another file to its place. No program has seen that one, so its permissions stay as they are.
func TestProgramChangesTheModeOfAFileThatGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a.txt", "old")
		p.put(here, "a.txt", "new")
		mode := *changes.NewMode(0o644, changes.ModeSet)
		var isLate atomic.Bool
		isLate.Store(true)
		p.files.set(func() {
			p.files.hook = func(_ context.Context, call string) error {
				if isLate.Swap(false) {
					time.Sleep(5 * time.Second)
				} else if strings.HasPrefix(call, "upload ") {
					time.Sleep(10 * time.Second) // or it could have come before the program has its answer
				}
				return nil
			}
		})
		done := make(chan error, 1)
		go func() {
			_, err := p.steps.SetMode(t.Context(), at(there, "a.txt"), wire.File, mode)
			done <- err
		}()
		synctest.Wait()
		if isLate.Load() || len(done) > 0 {
			t.Fatal("the program does not wait for the server, so this proves nothing")
		}
		p.create("replace", at(there, ""), at(here, "a.txt"))
		p.wantCode("another file is on its way there", <-done, wire.CodeInUse)
		p.settled()
		if n := p.files.count("mode c_1:a.txt"); n != 0 {
			t.Errorf("the server was asked %d times to change its permissions", n)
		}
		if _, err := p.steps.SetMode(t.Context(), at(there, "a.txt"), wire.File, mode); err != nil {
			t.Error(err)
		}
	})
}

// `tar` and `cp -a` set the permissions of a folder last, and what they have written into it is just on its way then. That is not in the way. But as
// long as something has to get in, the owner can write there, or the server would refuse all of it.
func TestProgramChangesTheModeOfAFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/", "")
		p.put(here, "more/b.txt", "b")
		set := func(bits fs.FileMode) (fs.FileMode, error) {
			return p.steps.SetMode(t.Context(), at(there, "docs"), wire.Folder, *changes.NewMode(bits, changes.ModeSet))
		}
		want := func(when string, bits, want fs.FileMode) {
			t.Helper()
			if got, err := set(bits); err != nil || got != want {
				t.Errorf("%s: %o became %o, %v, want %o", when, bits, got, err, want)
			}
		}
		want("nothing waits", 0o550, 0o550)
		want("nothing waits", 0o700, 0o700)

		goOn := make(chan bool)
		p.files.before("put c_1", func() error { <-goOn; return nil })
		p.save("docs/a.txt", "mine", nil)
		want("a program has just saved something in it", 0o550, 0o750)
		time.Sleep(time.Minute)
		if p.files.count("upload c_1:docs/a.txt") == 0 {
			t.Fatal("the file is not on its way, so this proves nothing")
		}
		want("it is on its way", 0o550, 0o750)
		want("it is on its way", 0o755, 0o755)
		goOn <- true
		p.settled()
		want("it is there", 0o550, 0o550)

		p.create("skip", at(there, "docs"), at(here, "more/b.txt"))
		time.Sleep(time.Minute)
		want("somebody copies something into it", 0o500, 0o700)
		goOn <- true
		p.settled()

		// Whoever moves the folder itself takes the place away.
		p.files.before("move c_1:docs", func() error { <-goOn; return nil })
		p.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "docs")), Target: new(at(there, "")), Name: "papers"})
		time.Sleep(time.Minute)
		_, err := set(0o755)
		p.wantCode("the folder is just being moved", err, wire.CodeInUse)
		goOn <- true
		p.settled()
	})
}

// A folder in which something waits to be sent stays, and what comes back does not take a place that somebody else has by now.
func TestProgramFindsThePlaceTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/", "")
		p.files.failing("upload c_1", 1000, wire.Errorf(wire.CodeRemoteDenied, "no"))
		p.save("docs/a.txt", "first", nil)
		time.Sleep(10 * time.Minute)
		p.wantCode("a folder with something in it", p.unlink("docs"), wire.CodeInUse)
		if err := p.unlink("docs/a.txt"); err != nil {
			t.Fatal(err)
		}
		p.save("docs/a.txt", "second", nil)
		time.Sleep(10 * time.Minute)
		_, err := p.Restore(t.Context(), p.work().ID)
		p.wantCode("put back over another one", err, wire.CodeBadRequest)
		p.wantList("both are there", "deleted docs/a.txt", "failed docs/a.txt: remote_denied")
		if err := p.unlink("docs/a.txt"); err != nil {
			t.Fatal(err)
		}
		p.files.set(func() { p.files.hook = nil })
		p.putBackAll()
		p.settled()
		p.wantServer("one can come back", map[string]string{"docs/": "", "docs/a.txt": "first"})
		p.wantList("the other one stays", "deleted docs/a.txt")
		p.tidyAtLast(t)
	})
}

// A program saves a new file twice and deletes it, while the server is just giving the first version its name. It waits for that, and then
// both versions have to go: with the last one alone, the first one would be there again.
func TestProgramDeletesWhileTheVersionBeforeGetsItsName(t *testing.T) {
	for _, isOpen := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			isNamed := make(chan bool, 1)
			p.files.set(func() {
				p.files.hook = func(_ context.Context, call string) error {
					if strings.HasPrefix(call, "commit c_1:a.txt") {
						isNamed <- true
						time.Sleep(3 * time.Second)
					}
					return nil
				}
			})
			change := p.save("a.txt", "one", nil)
			if isOpen {
				p.opens(change)
			}
			<-isNamed
			p.save("a.txt", "two", nil)
			w := p.thing("a.txt")
			w.Seen = nil // the server has not said yet that it has one
			if err := p.steps.Trash(t.Context(), theVolume, w); err != nil {
				t.Fatal(err)
			}
			p.settled()
			p.wantServer("after the deletion", map[string]string{"trash: a.txt": "one"})
			p.wantList("the last version", "deleted a.txt")
			p.closes(change)
			p.putBackAll()
			p.settled()
			p.wantServer("put back", map[string]string{"a.txt": "two", "trash: a.txt": "one"})
			p.tidyAtLast(t)
		})
	}
}

// As above, and the program has seen what the server had before both versions. The deletion takes the first one as soon as that has its name, and the
// second one never gets to the server.
func TestProgramDeletesBetweenTwoVersions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "a.txt", "old")
		isNamed, uploads := make(chan bool, 9), 0
		p.files.set(func() {
			p.files.hook = func(_ context.Context, call string) error {
				switch {
				case strings.HasPrefix(call, "first c_1:a.txt"):
					isNamed <- true
					time.Sleep(3 * time.Second)
				case strings.HasPrefix(call, "after upload c_1:a.txt"):
					uploads++
				}
				return nil
			}
		})
		p.save("a.txt", "one", p.base("a.txt"))
		seen := p.thing("a.txt")
		<-isNamed
		p.save("a.txt", "two", p.base("a.txt"))
		if err := p.steps.Trash(t.Context(), theVolume, seen); err != nil {
			t.Fatal(err)
		}
		p.settled()
		if uploads != 1 {
			t.Errorf("%d versions were sent", uploads)
		}
		var texts []string
		p.files.set(func() {
			for path, d := range p.files.servers[there].files {
				if texts = append(texts, d.text); !isInTrash(path) {
					t.Errorf("the server has %q at %s", d.text, path)
				}
			}
		})
		if slices.Sort(texts); !slices.Equal(texts, []string{"old", "one"}) {
			t.Errorf("the trash has %q", texts)
		}
		p.wantList("the last version", "deleted a.txt")
		p.tidyAtLast(t)
	})
}

// A large file is on its way for ten minutes. Nine minutes before its end, a program saves it once more. While the copy is just getting its
// name, a program deletes the file: what was closed nine minutes ago can come back.
func TestProgramDeletesWhatHasWaitedForALongCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		isNamed := make(chan bool, 1)
		p.files.set(func() {
			p.files.hook = func(_ context.Context, call string) error {
				switch {
				case strings.HasPrefix(call, "after upload c_1:a.txt") && len(isNamed) == 0:
					time.Sleep(10 * time.Minute)
				case strings.HasPrefix(call, "commit c_1:a.txt"):
					isNamed <- true
					time.Sleep(time.Second)
				}
				return nil
			}
		})
		p.opens(p.save("a.txt", "one", nil))
		time.Sleep(time.Minute)
		p.save("a.txt", "of nine minutes ago", nil)
		<-isNamed
		w := p.thing("a.txt")
		w.Seen = nil
		if err := p.steps.Trash(t.Context(), theVolume, w); err != nil {
			t.Fatal(err)
		}
		p.wantList("after the deletion", "deleted a.txt")
		p.settled()
		p.wantServer("after the deletion", map[string]string{"trash: a.txt": "one"})
	})
}

// Somebody has deleted at the server what a program has sent, and a newer version waits here. Then the deletion is only about that one.
func TestProgramDeletesWhatIsGoneAtTheServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		change := p.save("a.txt", "one", nil)
		p.opens(change)
		p.wantAfter(time.Minute, "open a.txt")
		p.save("a.txt", "two", nil)
		p.files.set(func() { delete(p.files.servers[there].files, "a.txt") })
		if err := p.unlink("a.txt"); err != nil {
			t.Error(err)
		}
		p.closes(change)
		p.settled()
		p.wantServer("after the deletion", map[string]string{})
	})
}

func (p *programs) wantAfter(d time.Duration, want ...string) {
	p.t.Helper()
	time.Sleep(d)
	p.wantList("after "+d.String(), want...)
}

// A program deletes what only this computer has. That has its turn at the place like every other step, so whoever gives another file the name right after it
// hears of its own end later. A refusal has none.
func TestProgramDeletesAChangeInTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.put(there, "docs/b", "b")
		p.save("docs/new", "new", nil, "b")
		turns := 0
		w := p.thing("docs/new")
		w.Leaves = func() { turns++ }
		if err := p.steps.Trash(t.Context(), theVolume, w); err != nil || turns != 1 {
			t.Errorf("%v, after %d turns", err, turns)
		}
		if err := p.steps.Trash(t.Context(), theVolume, w); err == nil || turns != 1 {
			t.Errorf("once more: %v, after %d turns", err, turns)
		}
		p.settled()
		p.tidyAtLast(t)
	})
}
