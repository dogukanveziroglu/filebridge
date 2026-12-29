package queue

import (
	"context"
	"database/sql"
	"maps"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What happens at a server between a rename and the moment in which the queue hears of it. The answer is
// lost each time, and other programs do not wait for us.

// loses has do run once, right after a call has done its work, and loses the answer to that.
func (b *bench) loses(call string, do func(v *server)) {
	isDone := false
	b.files.before(call, func() error {
		b.files.mu.Lock()
		defer b.files.mu.Unlock()
		if isDone {
			return nil
		}
		isDone = true
		do(b.files.servers[there])
		return errUnreachable
	})
}

// wantDoubt makes sure that the only item has failed, and that its text does not say that nothing has
// happened.
func (b *bench) wantDoubt(id string) wire.TransferItem {
	b.t.Helper()
	it := one(b.t, b.items(id, ""))
	if it.State != wire.ItemFailed || it.Error.Code != wire.CodeRemoteError || !strings.HasPrefix(it.Error.Message, "nobody knows whether") {
		b.t.Errorf("got %+v, %+v", it, it.Error)
	}
	return it
}

// Nobody looks at the items of a cancelled transfer, so a warning says what nobody has found out. It is there too if somebody
// cancels while the last try is under way.
func TestCancelDuringTheLastTry(t *testing.T) {
	for _, what := range []string{"move", "replace"} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.put("x", "old")
				ids := make(chan string, 1)
				cancel := sync.OnceFunc(func() {
					if _, err := b.Cancel(t.Context(), <-ids); err != nil {
						t.Error(err)
					}
				})
				var id string
				if what == "move" {
					v.put("in/", "")
					b.lose(1)
					b.whenLogged("the end of a move is not known", cancel)
					id = b.move(at(there, "in"), at(there, "x")).ID
				} else {
					b.files.servers[here].put("x", "new")
					b.files.failing("second", 1000, errBadLuck)
					b.files.before("look c_1:"+TrashName, func() error { cancel(); return nil }) // the last one, as both files are gone
					id = b.create(wire.Replace, at(there, ""), at(here, "x")).ID
					time.Sleep(time.Hour)
					b.files.set(func() {
						maps.DeleteFunc(v.files, func(_ string, d *data) bool { return d.text == "new" || d.text == "old" })
					})
				}
				ids <- id
				time.Sleep(time.Hour)
				if tr := b.get(id); tr.State != wire.TransferCancelled || len(tr.Warnings) != 1 || !strings.HasPrefix(tr.Warnings[0], "Nobody knows whether") {
					t.Errorf("it is %s, and says %q", tr.State, tr.Warnings)
				}
				b.wantDoubt(id)
			})
		})
	}
}

// A program waits for new files in a folder and takes them away at once, and the next file has the old name
// already.
func TestMovedThingIsTakenAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("x", "old")
		v.put("in/", "")
		b.loses("after move", func(v *server) {
			v.rename("in/x", "processed")
			v.files["x"] = &data{text: "a new one", mtime: time.Unix(5000, 0)}
		})
		tr := b.finish(b.move(at(there, "in"), at(there, "x")).ID)
		b.wantDoubt(tr.ID)
		want := map[string]string{"in/": "", "processed": "old", "x": "a new one"}
		b.wantAll(there, want)
		// Whoever tries again means what has the name now, but only if it is what was chosen.
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		b.finish(tr.ID)
		b.wantAll(there, map[string]string{"in/": "", "processed": "old", "in/x": "a new one"})
		b.clean(t)
	})
}

// The same with folders, of which only the time shows that it is another one.
func TestMovedFolderIsTakenAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.stamps = map[string]time.Time{}
		v.put("batch/one", "old")
		v.put("in/", "")
		b.loses("after move", func(v *server) {
			v.rename("in/batch", "processed")
			v.put("batch/two", "new")
			v.stamps["batch"] = time.Unix(777777, 0)
		})
		tr := b.finish(b.move(at(there, "in"), at(there, "batch")).ID)
		b.wantDoubt(tr.ID)
		b.wantAll(there, map[string]string{"in/": "", "processed/": "", "processed/one": "old", "batch/": "", "batch/two": "new"})
		if _, err := b.Retry(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		if got := b.finish(tr.ID); got.Files.Done != 1 {
			t.Errorf("tried again: %+v", got)
		}
		b.clean(t)
	})
}

// A link leads nowhere in the trash. A server that does not show it there cannot prove that it is not there.
func TestDeletedLinkIsMadeAgain(t *testing.T) {
	for _, hidesLinks := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.names.HidesLinks = hidesLinks
			v.put("x", "old")
			call := "move"
			if hidesLinks {
				call, v.relative = "after move", map[string]string{"x": ""}
			}
			b.loses(call, func(v *server) { v.files["x"] = &data{text: "a new one", mtime: time.Unix(5000, 0)} })
			tr := b.finish(b.remove(at(there, "x")).ID)
			if !hidesLinks {
				if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodeChanged || tr.InTrash != 0 {
					t.Errorf("got %+v, %+v", it, it.Error)
				}
				return
			}
			b.wantDoubt(tr.ID)
			if entries := b.trash(there); len(entries) != 1 || v.files[entries[0].Place] == nil {
				t.Errorf("the link is in the trash, and nobody knows: %+v, %v", entries, v.everything())
			}
			b.clean(t)
		})
	}
}

// A server moves a folder file by file and needs longer than all tries. When the user tries again, it is
// done, and nobody begins anew.
func TestServerThatIsDoneInTheEnd(t *testing.T) {
	for _, what := range []wire.Operation{wire.OperationMove, wire.OperationDelete, wire.OperationRestore} {
		for _, isDone := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				b := newBench(t)
				v := b.files.servers[there]
				v.piecewise = true
				v.put("d/a", "content of a")
				v.put("t/", "")
				begin := func() wire.Transfer { return b.move(at(there, "t"), at(there, "d")) }
				old := "d"
				switch what {
				case wire.OperationDelete:
					begin = func() wire.Transfer { return b.remove(at(there, "d")) }
				case wire.OperationRestore:
					id := b.finish(b.remove(at(there, "d")).ID).ID
					old = b.trash(there)[0].Place
					begin = func() wire.Transfer { return b.putBack(id) }
				}
				b.loses("after move", func(v *server) { v.put(old+"/b", "content of b") }) // is still there
				tr := b.finish(begin().ID)
				b.wantDoubt(tr.ID)
				if isDone {
					b.files.set(func() {
						for path := range maps.Clone(v.folders) {
							if strings.HasSuffix("/"+path, "/d") && path != old {
								v.files[path+"/b"] = v.files[old+"/b"]
							}
						}
						delete(v.files, old+"/b")
						delete(v.folders, old)
					})
				}
				if _, err := b.Retry(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
				if tr = b.finish(tr.ID); tr.Files.Done != 1 {
					it := one(t, b.items(tr.ID, ""))
					t.Errorf("%s, done %v: got %+v, %+v", what, isDone, it, it.Error)
				}
				var found []string
				for path, d := range v.files {
					found = append(found, d.text)
					if d.text == "content of b" && what == wire.OperationMove && !strings.HasPrefix(path, "t/") {
						t.Errorf("done %v: %s is left", isDone, path)
					}
				}
				if len(found) != 2 {
					t.Errorf("%s, done %v: %v", what, isDone, v.everything())
				}
				if n := len(b.trash(there)); isDone && n != map[wire.Operation]int{wire.OperationDelete: 1}[what] {
					t.Errorf("%s: %d things are in the list of the trash", what, n)
				}
				b.clean(t)
			})
		}
	}
}

// Two folders whose names only look the same are moved by one transfer. Each of them has something in its
// trash. The first name is taken, so that they do not wait for each other, and a server needs its time.
func TestNamesThatLookAlikeSideBySide(t *testing.T) {
	const one, two = "\u00e9", "e\u0301"
	for slow := 100 * time.Millisecond; slow < 3*time.Second; slow += 200 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.exact = true
			for _, path := range []string{one + "/x", two + "/x", "t/" + one + "/"} {
				v.put(path, "in "+path)
			}
			deleted := b.finish(b.remove(at(there, one+"/x"), at(there, two+"/x")).ID)
			b.files.set(func() { b.files.hook = func(context.Context, string) error { time.Sleep(slow); return nil } })
			b.finish(b.move(at(there, "t"), at(there, one), at(there, two)).ID)
			for _, e := range b.trash(there) {
				if v.files[e.Place] == nil {
					t.Errorf("calls of %v: nothing is at %+q", slow, plainPath(e.Place))
				}
			}
			if back := b.finish(b.putBack(deleted.ID).ID); back.Files.Done != 2 || len(b.trash("")) != 0 {
				t.Errorf("calls of %v: %+v were put back", slow, back.Files)
			}
			b.clean(t)
		})
	}
}

// FTP never says for certain that something is missing. The folder has the name Docs in the list of the
// trash, and somebody writes docs.
func TestOtherSpellingWithVagueAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.names.IgnoreCase, v.vague = true, true
		v.put("Docs/x", "old")
		v.put("t/", "")
		b.finish(b.remove(at(there, "Docs/x")).ID)
		b.finish(b.move(at(there, "t"), at(there, "docs")).ID)
		if entries := b.trash(there); len(entries) != 1 || v.files[entries[0].Place] == nil {
			t.Errorf("the list has %+v, and the server %v", entries, v.everything())
		}
	})
}

// A change of case stops between its two steps. Until the queue knows what has become of it, everybody who
// asks hears of the name in between, also when the user cancels it and wants to remove the connection.
func TestStoppedBetweenTwoSpellings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.names.IgnoreCase = true
		v.put("readme", "old")
		between := ""
		b.files.before("move", func() error {
			b.files.mu.Lock()
			defer b.files.mu.Unlock()
			if between == "" {
				err := b.db.Read(context.Background(), func(tx *sql.Tx) error { return tx.QueryRow("SELECT id FROM uploads").Scan(&between) })
				if err != nil {
					return err
				}
				between = "fb-" + between + ".partial"
				v.rename("readme", between)
				v.down = errUnreachable
			}
			return errUnreachable
		})
		tr := b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "readme")), Target: new(at(there, "")), Name: "README"})
		time.Sleep(2 * time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		if what, err := b.Unfinished(t.Context(), there); err != nil || !strings.Contains(what, between) {
			t.Errorf("before the connection is removed: %q, %v", what, err)
		}
		b.files.set(func() { delete(b.files.servers, there) })
		time.Sleep(time.Hour)
		if tr = b.get(tr.ID); len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], between) {
			t.Errorf("the warnings are %q", tr.Warnings)
		}
	})
}

// A restore is refused, and then the folder of the thing gets another name. When the restore is tried
// again, the thing comes back into that folder, and nobody may take the folder away meanwhile.
func TestRetryOfARestoreAfterARename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		v := b.files.servers[there]
		v.put("d/x", "old")
		v.put("d/y", "y")
		deleted := b.finish(b.remove(at(there, "d/x")).ID)
		b.files.set(func() {
			b.files.refuse = func(Move) error { return &Refused{Err: wire.Errorf(wire.CodeRemoteDenied, "no")} }
		})
		back := b.finish(b.putBack(deleted.ID).ID)
		b.files.set(func() { b.files.refuse = nil })
		b.finish(b.request(wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(there, "d")), Target: new(at(there, "")), Name: "e"}).ID)
		b.files.waiting("move")
		if _, err := b.Retry(t.Context(), back.ID); err != nil {
			t.Fatal(err)
		}
		_, err := b.Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(at(there, "e"))})
		if e := wantCode(t, err, wire.CodeInUse); e.Details.Transfer != back.ID {
			t.Errorf("got %v", err)
		}
		if got := b.finish(back.ID); got.Files.Done != 1 || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and %+v is in the trash", got, b.trash(""))
		}
		got := v.everything()
		maps.DeleteFunc(got, func(path, _ string) bool { return strings.Contains(path, "trash") })
		if want := map[string]string{"e/": "", "e/x": "old", "e/y": "y"}; !maps.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
		b.clean(t)
	})
}

// All answers to a delete were lost before the server did anything. The thing is in the list of the trash,
// because it can be there. Whoever wants it back hears that it has never left, and the list forgets it.
func TestPutBackWhatHasNeverLeft(t *testing.T) {
	for _, isOther := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(t)
			v := b.files.servers[there]
			v.put("x", "old")
			b.files.set(func() { b.files.hook = lostBefore })
			tr := b.finish(b.remove(at(there, "x")).ID)
			b.wantDoubt(tr.ID)
			b.files.set(func() { b.files.hook = nil })
			if isOther {
				b.files.set(func() { v.files["x"] = &data{text: "a new one", mtime: time.Unix(5000, 0)} })
			}
			entries := b.trash(there)
			if len(entries) != 1 {
				t.Fatalf("the list has %+v", entries)
			}
			back, err := b.RestoreTrash(t.Context(), []string{entries[0].ID})
			if err != nil {
				t.Fatal(err)
			}
			back = b.finish(back.ID)
			if isOther {
				if it := one(t, b.items(back.ID, "")); it.State != wire.ItemFailed || it.Error.Code != wire.CodePathNotFound || len(b.trash(there)) != 1 {
					t.Errorf("another thing has its place: %+v, %+v", it, it.Error)
				}
				return
			}
			if back.Files.Done != 1 || len(back.Warnings) != 1 || !strings.Contains(back.Warnings[0], "still at its old place") || len(b.trash(there)) != 0 {
				t.Errorf("got %+v, and the list has %+v", back, b.trash(there))
			}
			b.wantAll(there, map[string]string{"x": "old", ".filebridge-trash/": ""})
			b.clean(t)
		})
	}
}

// lostBefore is a hook with which no rename comes to the server.
func lostBefore(_ context.Context, call string) error {
	if strings.HasPrefix(call, "move") {
		return wire.Errorf(wire.CodeRemoteError, "502 Bad Gateway")
	}
	return nil
}

// The request that makes the folder in the trash has got no answer yet, for minutes. That is no failure of
// what waits for it.
func TestTrashFolderThatHasToWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		b.files.servers[there].put("x", "old")
		begin := time.Now()
		b.files.before("trash", func() error {
			if time.Since(begin) < 6*time.Minute {
				return wire.Errorf(wire.CodeRemoteTimeout, "%w", ErrAtWork)
			}
			return nil
		})
		tr := b.remove(at(there, "x"))
		time.Sleep(3 * time.Minute)
		if it := one(t, b.items(tr.ID, "")); it.State != wire.ItemQueued || it.Attempts != 0 || it.Error == nil || !strings.Contains(it.Error.Message, "has not answered") {
			t.Errorf("meanwhile: %+v, %+v", it, it.Error)
		}
		if tr = b.finish(tr.ID); tr.Files.Done != 1 || tr.InTrash != 1 {
			t.Errorf("in the end: %+v", tr)
		}
		b.clean(t)
	})
}
