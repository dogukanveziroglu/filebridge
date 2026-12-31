package queue

import (
	"context"
	"database/sql"
	"testing"
	"testing/synctest"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What a run has put into the trash can be chosen by its id, and an empty one is no filter: then everything would go.
func TestTrashOfOneRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("y", "y")
		v.put("z", "z")
		b.finish(b.remove(at(there, "y"), at(there, "z")).ID)
		if err := b.db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE trash SET run = 'r_1', job = 'j_1' WHERE path = 'y'")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"", "r_2"} {
			which := wire.TrashFilter{Run: &id}
			page, err := b.Trash(t.Context(), which, "")
			if id == "" {
				if wantCode(t, err, wire.CodeBadRequest).Details.Field != "run" {
					t.Errorf("got %v", err)
				}
				if _, err = b.EraseTrash(t.Context(), wire.EraseTrash{All: &wire.AllTrash{TrashFilter: which, Seen: "0-0-0"}}); wantCode(t, err, wire.CodeBadRequest).Details.Field != "run" {
					t.Errorf("got %v", err)
				}
			} else if err != nil || len(page.Entries) != 0 || page.Totals.Things != 0 {
				t.Errorf("a run that has deleted nothing: %+v, %v", page, err)
			}
		}
		which := wire.TrashFilter{Run: new("r_1")}
		page, err := b.Trash(t.Context(), which, "")
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "y" || page.Totals.Things != 1 {
			t.Fatalf("got %+v, %v", page, err)
		}
		tr, err := b.EraseTrash(t.Context(), b.all(which))
		if err != nil {
			t.Fatal(err)
		}
		b.finish(tr.ID)
		if left := b.trash(""); len(left) != 1 || left[0].Path != "z" {
			t.Errorf("left: %+v", left)
		}
	})
}

// The parts of a run are found by its id, also two at the same time, and nothing of them begins as long as nobody checks their steps: not even what
// a plan without a check would do right.
func TestPartsWaitForTheirChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, v, _ := newBetween(t)
		v.put("y", "y")
		tr := b.finish(b.remove(at(there, "y")).ID)
		v.put("z", "z")
		b.files.set(func() { b.files.calls = nil })
		if err := b.db.Write(t.Context(), func(tx *sql.Tx) error { // as a part that is still to be done
			if _, err := tx.Exec("UPDATE transfers SET state = 'active', origin = ? WHERE id = ?", wire.RunOrigin+"r_1", tr.ID); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE items SET state = 'queued', source_path = 'z', target_path = 'z', entry = 7")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		b.Told(tr.ID)
		synctest.Wait()
		if parts, err := b.Parts(t.Context(), "r_1"); err != nil || len(parts) != 1 || parts[0].ID != tr.ID {
			t.Errorf("the parts are %+v, %v", parts, err)
		}
		if parts, err := b.Parts(t.Context(), "r_"); err != nil || len(parts) != 0 {
			t.Errorf("another run has %+v, %v", parts, err)
		}
		b.files.set(func() {
			if len(b.files.calls) != 0 || v.files["z"] == nil {
				t.Errorf("a part has begun: %q", b.files.calls)
			}
		})
		// With a check, it asks before it does anything. What it finds out then is the work of the one who writes that.
		b.Use(nobodyChecks{})
		synctest.Wait()
		b.files.set(func() {
			if v.files["z"] == nil {
				t.Error("the file has gone without a check")
			}
		})
	})
}

type nobodyChecks struct{}

func (nobodyChecks) Before(context.Context, int64) error {
	return wire.Errorf(wire.CodeChanged, "it is not as the plan has it")
}
func (nobodyChecks) After(context.Context, int64, wire.Location) error { return nil }

func TestNews(t *testing.T) {
	if NewsOf(t.Context()) != nil {
		t.Error("nobody has asked for news")
	}
	var got int64
	NewsOf(WithNews(t.Context(), func(soFar int64) { got = soFar }))(7)
	if got != 7 {
		t.Errorf("got %d", got)
	}
}
