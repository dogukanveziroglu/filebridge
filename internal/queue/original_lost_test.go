package queue

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about what could lose the only version of a file after a move to another connection, or the knowledge
// where it is.

// The original of a single file has no seal. It is compared too if it is inside of something else that goes for good.
func TestWrittenIntoAFileInsideOfAnother(t *testing.T) {
	for _, change := range []string{"text", "time"} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take("docs/a").ID)
			b.finish(b.take("docs").ID)
			at := b.entry("docs/a").Place
			b.files.set(func() {
				if change == "text" {
					v.files[at] = &data{text: "with a line that only the original has", mtime: v.files[at].mtime}
				} else {
					v.files[at].mtime = time.Unix(90000, 0)
				}
			})
			tr := b.finish(b.erase("docs").ID)
			it := one(t, b.items(tr.ID, ""))
			wantReason(t, change, it, wire.CodeChanged, `something in "docs/a" may have been written after it was copied`)
			if e := b.entry("docs/a"); v.files[at] == nil || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
				t.Errorf("%s: got %+v", change, e)
			}
			b.left(change, 2) // a script does not delete it in the next night
			if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemDone || len(b.trash("")) != 0 {
				t.Errorf("%s: got %+v", change, it.Error)
			}
			b.clean(t)
		})
	}
}

// For one request, the server does not show an original, or one that is inside of another thing. So nobody knows whether
// something was written into it, and it must not go when it is there again a moment later.
func TestEraseOfWhatCannotBeSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		place := b.entry("docs").Place
		v.put(place+"/new", "new")
		b.once("look c_1:.filebridge-trash/op/docs", func() { v.relative = map[string]string{place: "nowhere"} })
		b.files.before("ask", func() error { b.files.set(func() { v.relative = nil }); return nil })
		b.files.before("erase", func() error { b.files.set(func() { v.relative = nil }); return nil })
		tr := b.finish(b.empty().ID)
		if v.files[place+"/new"] == nil || tr.Files.Done != 0 {
			t.Errorf("got %+v, and the server has %v", tr.Files, v.everything())
		}
		wantReason(t, "it was hidden", one(t, b.items(tr.ID, "")), wire.CodeChanged, "may have been written")
		b.clean(t)
	})
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs/sub").ID)
		b.finish(b.remove(at(there, "docs")).ID)
		place := b.entry("docs/sub").Place
		v.put(place+"/new", "new")
		hides := func() {
			b.once("look c_1:"+plainPath(place), func() { v.relative = map[string]string{place: "nowhere"} })
		}
		hides()
		b.files.before("erase", func() error { b.files.set(func() { v.relative = nil }); return nil })
		tr := b.finish(b.erase("docs").ID)
		wantReason(t, "inside of another", one(t, b.items(tr.ID, "")), wire.CodeChanged, `"docs/sub" is inside of "docs", and is not at its place there`)
		if v.files[place+"/new"] == nil {
			t.Error("it is gone")
		}
		// It is said once. Whoever chooses the folder again, although one of them is really gone, gets what he wants.
		b.files.set(func() { v.drop(place) })
		if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemDone || len(b.trash("")) != 0 {
			t.Errorf("chosen again: %+v", it.Error)
		}
		b.clean(t)
	})
}

// What is really gone counts as deleted, although it was only asked about.
func TestEraseOfAnOriginalThatIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs", "x").ID)
		b.files.set(func() { v.drop(b.placeOf("docs")) })
		if tr := b.finish(b.empty().ID); tr.Files != (wire.FileCounts{Total: 2, Done: 2}) || len(b.trash("")) != 0 {
			t.Errorf("got %+v, and the list has %q", tr.Files, b.inTrash())
		}
		b.clean(t)
	})
}

// To read the seals of many large originals takes hours. Each one goes right after somebody has looked at it. So what is
// written into one of them while another one is read is noticed.
func TestEachOriginalGoesRightAfterTheLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("photos/1", "1")
		b.finish(b.take("docs", "photos", "x").ID)
		folder := above(at("", b.entry("docs").Place)).Path
		written := 0
		for name, other := range map[string]string{"docs": "photos", "photos": "docs"} {
			b.files.before("list c_1:.filebridge-trash/op/"+name, func() error {
				time.Sleep(13 * time.Minute)
				b.files.set(func() {
					if v.folders[folder+"/"+other] && v.files[folder+"/"+other+"/new"] == nil {
						v.put(folder+"/"+other+"/new", "new")
						written++
					}
				})
				return nil
			})
		}
		tr := b.finish(b.empty().ID)
		left := 0
		for _, d := range v.files {
			if d.text == "new" {
				left++
			}
		}
		if left != written || written != 1 || tr.Files != (wire.FileCounts{Total: 3, Done: 2, Failed: 1}) {
			t.Errorf("%d files were written, and %d are left: %+v", written, left, tr.Files)
		}
		b.clean(t)
	})
}

// Something is missing in the original, and something else in it is new. The target has what is missing, so the reason has
// to name the new one: only the original has that.
func TestReasonNamesWhatOnlyTheOriginalHas(t *testing.T) {
	for name, do := range map[string]func(v *server){
		"moved into the folder below": func(v *server) {
			delete(v.files, "docs/a")
			v.files["docs/sub/a"] = &data{text: "a, with a day of new work", mtime: time.Unix(90000, 0)}
		},
		"a whole folder is missing": func(v *server) {
			v.drop("docs/empty")
			v.put("docs/sub/a", "new")
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.once("trash", func() {})
			tries := 0
			b.files.before("trash", func() error {
				if tries++; tries == 2 { // the first one only finds out whether there can be a trash
					b.files.set(func() { do(v) })
				}
				return nil
			})
			tr := b.finish(b.take("docs").ID)
			wantReason(t, name, b.failedOriginal(tr.ID), wire.CodeChanged, `"docs/sub/a" is new, or was changed, since "docs" was copied`)
			b.clean(t)
		})
	}
}

// A trash inside of an original goes along without a copy. The user hears of that also if no list knows what is in it, but
// not if it is only an empty folder that a server keeps.
func TestTrashThatNoListKnows(t *testing.T) {
	const old = "docs/sub/.filebridge-trash/2026-01-01_000000_abcdefghijkl"
	for what, has := range map[string]bool{old + "/thesis": true, old + "/": false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			v.put(what, "thesis")
			tr := b.finish(b.take("docs").ID)
			wantOriginals(t, what, tr, 1, 1, 0)
			if got := slices.Contains(tr.Warnings, `"docs" went to the trash with a trash in it that was there already. What is in that was not copied.`); got != has {
				t.Errorf("%s: the warnings are %q", what, tr.Warnings)
			}
			b.clean(t)
		})
	}
}

// The lists of some FTP servers have no time, and the server says it only for a single file.
func TestMoveAwayFromAServerWithoutTimesInItsLists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.asksForTime = true
		b.files.failing("upload c_2:in/x", 1, errBadLuck) // so the file is looked at once more
		tr := b.finish(b.take("x", "docs/a").ID)
		wantOriginals(t, "two files", tr, 2, 2, 0)
		tr = b.finish(b.take("docs").ID)
		wantReason(t, "a folder", b.items(tr.ID, wire.ItemFailed)[0], wire.CodeCannotMove, "the server does not say when")
		b.clean(t)
	})
}

// A server at the target does not show an empty folder whose name begins with a dot. It is there all the same.
func TestFolderThatTheTargetDoesNotShow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, target := newBetween(t)
		v.put("docs/.cache/", "")
		target.secret, target.hidden = "in/docs/.cache", map[string]string{"in/docs": "names with a dot are not shown"}
		wantOriginals(t, "a hidden folder", b.finish(b.take("docs").ID), 1, 1, 0)
		b.clean(t)
	})
}

// The server has said that the original has gone. Before the last look has come to its end, a program makes the folder
// again. Nobody may take that for the original.
func TestFolderIsMadeAgainBeforeTheLastLook(t *testing.T) {
	for name, lose := range map[string]func(b *bench, target *server){
		"the target goes away": func(_ *bench, target *server) { target.down = errUnreachable },
		"the engine ends":      func(b *bench, _ *server) { b.files.dead = true },
	} {
		synctest.Test(t, func(t *testing.T) {
			b, v, target := newBetween(t)
			crashed := make(chan bool, 1)
			b.once("look c_1:.filebridge-trash/op/docs", func() {
				v.put("docs/log", "a new log")
				lose(b, target)
				crashed <- true
			})
			tr := b.take("docs")
			<-crashed
			if b.files.dead {
				b.crash()
			}
			time.Sleep(time.Hour)
			b.files.set(func() { target.down = nil })
			tr = b.finish(tr.ID)
			wantOriginals(t, name, tr, 1, 1, 0)
			if e := b.entry("docs"); e.Unclear || e.Problem != nil || v.files["docs/log"] == nil {
				t.Errorf("%s: got %+v", name, e)
			}
			if it := b.eraseOne(b.entry("docs").ID); it.State != wire.ItemDone {
				t.Errorf("%s: got %+v", name, it.Error)
			}
			b.clean(t)
		})
	}
}

// The user ends a move while the server is asked what has become of a rename. The answer is that the original is still at
// its place, so nobody needs to look at anything any more.
func TestCancelWhileTheServerIsAsked(t *testing.T) {
	for _, pauses := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			b, _, _ := newBetween(t)
			tries := 0
			asked := make(chan bool, 1)
			b.files.before("move c_1:docs", func() error {
				if tries++; tries == 1 {
					return errBadLuck
				}
				asked <- true
				time.Sleep(5 * time.Second)
				return nil
			})
			b.files.before("list", func() error {
				if tries > 1 {
					time.Sleep(10 * time.Minute)
				}
				return nil
			})
			tr := b.take("docs")
			<-asked
			end := b.Cancel
			if pauses {
				end = b.Pause
			}
			if _, err := end(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			// As long as nobody knows where it is, nobody may say that it is where it was.
			if got := b.get(tr.ID).Warnings; len(got) != 1 || !strings.HasPrefix(got[0], `It is not known yet whether "docs" got to the trash`) {
				t.Errorf("pauses %v: right after that, the user reads %q", pauses, got)
			}
			time.Sleep(time.Minute)
			if n := b.count("SELECT count(*) FROM uploads WHERE step = 'trash'"); n != 0 {
				t.Errorf("pauses %v: %d renames are still open, and the user reads %q", pauses, n, b.get(tr.ID).Warnings)
			}
			if pauses {
				if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
					t.Fatal(err)
				}
			}
			b.finish(b.remove(at(there, "docs")).ID)
			b.clean(t)
		})
	}
}

// A paused move does not say that everything is where it was as long as nobody knows that.
func TestPausedMoveNamesAnOpenRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.once("after move c_1:docs", func() { v.down = errUnreachable })
		tr := b.take("docs")
		time.Sleep(time.Minute)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if got := b.get(tr.ID); got.State != wire.TransferPaused || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], `It is not known yet whether "docs" got to the trash`) {
			t.Errorf("got %s, %q", got.State, got.Warnings)
		}
		b.files.set(func() { v.down = nil })
		if _, err := b.Resume(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		wantOriginals(t, "in the end", b.finish(tr.ID), 1, 1, 0)
		b.clean(t)
	})
}

// The user cancels a move that has waited for its target for a long time, also after a pause. The original is in the list
// at once: the look at it does not need the target.
func TestCancelDoesNotWaitForTheTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _, target := newBetween(t)
		b.once("after move c_1:docs", func() { target.rename("in", "elsewhere") })
		tr := b.take("docs")
		time.Sleep(time.Hour)
		if _, err := b.Pause(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour + 7*time.Second)
		if _, err := b.Cancel(t.Context(), tr.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if e := b.entry("docs"); e.ID == "" || e.Problem == nil {
			t.Errorf("the list has %+v", b.trash(""))
		}
		b.finish(b.restoreOne("docs").ID)
		b.clean(t)
	})
}

// Somebody has chosen an original with something new in it, and has read why. Then the server deletes only a part of it. From
// then on it is like every other thing of which a part is gone: the list says what could not be deleted, and another try
// goes on.
func TestRetriedEraseOfAPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		v.put(b.entry("docs").Place+"/new", "new")
		b.finish(b.erase("docs").ID) // which refuses it
		b.files.set(func() { v.stuck = map[string]bool{b.placeOf("docs") + "/new": true} })
		tr := b.finish(b.erase("docs").ID)
		if it := one(t, b.items(tr.ID, "")); it.Error == nil || it.Error.Code != wire.CodeRemoteDenied {
			t.Fatalf("got %+v", it.Error)
		}
		if e := b.entry("docs"); !e.Incomplete || e.Unproven || e.Problem == nil || e.Problem.Code != wire.CodeRemoteDenied {
			t.Errorf("got %+v, %+v", e, e.Problem)
		}
		b.files.set(func() { v.stuck = nil })
		b.again(tr.ID)
		b.clean(t)
	})
}

// An original could not be deleted. Then another erase finds something new in it, and leaves it. Another try of the first one
// is no answer to that.
func TestRetriedEraseOfAnUnprovenOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		v.cannotErase = true
		tr := b.finish(b.erase("docs").ID)
		v.put(b.entry("docs").Place+"/new", "new")
		b.finish(b.erase("docs").ID)
		b.files.set(func() { v.cannotErase = false })
		_, err := b.Retry(t.Context(), tr.ID)
		if wantCode(t, err, wire.CodeChanged); !strings.Contains(err.Error(), `somebody has to look at "docs" before it goes for good`) || !b.hasFile("new") {
			t.Error(err)
		}
		b.finish(b.erase("docs").ID)
		b.clean(t)
	})
}

// Somebody has deleted an original with another program, and with it another original that was in a trash inside of it.
// The list says at once that the outer one is not there, and lets it go. The same is so for a deleted folder, and then for
// the inner one.
func TestOriginalIsGoneWithAnotherInside(t *testing.T) {
	for _, moves := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			b, v, _ := newBetween(t)
			b.finish(b.take("docs/sub").ID)
			if moves {
				b.finish(b.take("docs").ID)
			} else {
				b.finish(b.remove(at(there, "docs")).ID)
			}
			b.files.set(func() { v.drop(above(at("", b.placeOf("docs"))).Path) })
			for _, path := range []string{"docs", "docs/sub"} {
				tr := b.finish(b.erase(path).ID)
				if it := one(t, b.items(tr.ID, "")); it.Error == nil || it.Error.Code != wire.CodePathNotFound {
					t.Errorf("moved %v: %s: got %+v", moves, path, it.Error)
				}
				if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 1 {
					t.Errorf("moved %v: %s: got %+v, %v, and the list has %q", moves, path, got, err, b.inTrash())
				}
			}
			b.clean(t)
		})
	}
}

// Somebody has looked at an original with something new in it, and has deleted it with another program. Then the list says
// that it is not there, and lets it go.
func TestUnprovenOriginalThatIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		v.put(b.entry("docs").Place+"/new", "new")
		b.finish(b.empty().ID) // which refuses it
		b.files.set(func() { v.drop(above(at("", b.placeOf("docs"))).Path) })
		b.finish(b.erase("docs").ID)
		if e := b.entry("docs"); e.Problem == nil || e.Problem.Code != wire.CodePathNotFound {
			t.Errorf("got %+v", e.Problem)
		}
		b.left("it can come back", 1)
		if got, err := b.ForgetEntries(t.Context(), wire.ForgetTrash{Missing: true}); err != nil || got.Removed != 1 {
			t.Errorf("got %+v, %v", got, err)
		}
		b.clean(t)
	})
	// The same where nothing can be deleted for good: somebody has done that on the server itself, as he was told.
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		b.finish(b.take("docs").ID)
		v.cannotErase = true
		b.finish(b.empty().ID)
		if e := b.entry("docs"); e.Problem == nil || e.Problem.Code != wire.CodeCannotErase {
			t.Errorf("got %+v", e.Problem)
		}
		b.files.set(func() { v.drop(b.placeOf("docs")) })
		b.finish(b.empty().ID)
		if e := b.entry("docs"); e.Problem == nil || e.Problem.Code != wire.CodePathNotFound {
			t.Errorf("after it was deleted there: %+v", e.Problem)
		}
		b.clean(t)
	})
}

// An original whose rename had no answer is found in the trash after something around it got another name. An erase of
// everything leaves it, so the list has to say why.
func TestLeftOriginalHasAReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("home/docs/a", "a")
		b.unanswered(true)
		tr := b.finish(b.take("home/docs").ID)
		b.rename("home", "house")
		b.again(tr.ID)
		if e := b.trash("")[0]; e.Unclear || e.Problem == nil || e.Problem.Code != wire.CodeChanged {
			t.Errorf("got %+v", e)
		}
		b.left("nobody has compared it", 1)
		b.clean(t)
	})
}

// Everybody waits for the database while a transfer is tried again. So nothing reads all items once for each original.
func TestRetryReadsNothingAgainAndAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t)
		plan := func(query string, args ...any) (all string) {
			err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
				rows, err := tx.Query("EXPLAIN QUERY PLAN "+query, args...)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var id, parent, unused int
					var text string
					if err := rows.Scan(&id, &parent, &unused, &text); err != nil {
						return err
					}
					all += text + "\n"
				}
				return rows.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			return all
		}
		if got := plan(waitAgain, "t_1", "t_1"); strings.Contains(got, "CORRELATED") {
			t.Errorf("the originals that wait again:\n%s", got)
		}
		if got := plan("SELECT 1 FROM items AS original WHERE transfer = 1 AND " + isSettled); !strings.Contains(got, "trash_by_item") {
			t.Errorf("the originals in the trash:\n%s", got)
		}
	})
}
