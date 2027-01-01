package compare_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The table of "The brakes", and what is said below it. All of these are about B, but for those that say something else.
func TestBrakes(t *testing.T) {
	type numbers = compare.Numbers
	// usual is a side on which no brake is.
	usual := numbers{Before: 1000, Now: 1000, Still: 1000}
	deleting := usual
	deleting.Deleted = 1
	limit := func(n int64) *int64 { return &n }
	for _, test := range []struct {
		name      string
		a, b      numbers
		mayDelete *int64
		want      string // each as kind:side:folder:files/of
	}{
		{"nothing", usual, usual, nil, ""},
		{"empty: no file at all", numbers{}, numbers{Now: 5, Deleted: 5}, nil, "empty:a::5/0"},
		{"empty: no file at all, and the other one loses nothing", numbers{}, numbers{Now: 5}, nil, ""},
		{"empty: none of the 10 files that it had", numbers{Before: 10, Now: 3}, deleting, nil, "empty:a::1/10"},
		{"empty: the other one would lose very many, and that is one question", numbers{}, numbers{Now: 100, Deleted: 100}, nil, "empty:a::100/0"},
		{"empty: none of the 9 files that it had", numbers{Before: 9, Now: 3}, deleting, nil, ""},
		{"empty: one of them is still there", numbers{Before: 10, Now: 3, Still: 1}, deleting, nil, ""},
		{"empty: B in both directions", deleting, numbers{Before: 10}, nil, "empty:b::1/10"},
		{"empty: a side that has other files, below the limit of the job", numbers{Before: 30, Now: 3}, deleting, limit(30), ""},
		{"empty: a side that has other files, above the limit of the job", numbers{Before: 31, Now: 3}, deleting, limit(30), "empty:a::1/31"},
		{"empty: no file at all, whatever the limit is", numbers{Before: 30}, deleting, limit(1000), "empty:a::1/30"},

		{"no_room: more is to be copied than is free", usual, numbers{Now: 1, Needs: 101, Room: limit(100)}, nil, "no_room:b::101/100"},
		{"no_room: just as much", usual, numbers{Now: 1, Needs: 100, Room: limit(100)}, nil, ""},
		{"no_room: nobody knows what is free", usual, numbers{Now: 1, Needs: 100}, nil, ""},

		{"many_deleted: more than 20 files and more than 25 %", usual, numbers{Now: 83, Deleted: 21}, nil, "many_deleted:b::21/83"},
		{"many_deleted: 25 %", usual, numbers{Now: 84, Deleted: 21}, nil, ""},
		{"many_deleted: 20 files", usual, numbers{Now: 41, Deleted: 20}, nil, ""},
		{"many_deleted: more than 5 and more than half", usual, numbers{Now: 11, Deleted: 6}, nil, "many_deleted:b::6/11"},
		{"many_deleted: half", usual, numbers{Now: 12, Deleted: 6}, nil, ""},
		{"many_deleted: 5 files", usual, numbers{Now: 5, Deleted: 5}, nil, ""},
		{"many_deleted: more than 1,000", usual, numbers{Now: 100_000, Deleted: 1001}, nil, "many_deleted:b::1001/100000"},
		{"many_deleted: 1,000", usual, numbers{Now: 100_000, Deleted: 1000}, nil, ""},
		{"many_deleted: many small runs are one large one", usual, numbers{Now: 1000, Deleted: 1, Earlier: 250}, nil, "many_deleted:b::1/1000"},
		{"many_deleted: many small runs, and this one deletes nothing", usual, numbers{Now: 1000, Earlier: 2000}, nil, ""},
		{"many_deleted: more than the limit of the job", usual, numbers{Now: 100_000, Deleted: 4, Earlier: 2}, limit(5), "many_deleted:b::4/100000"},
		{"many_deleted: with a limit of the job, the shares do not count", usual, numbers{Now: 2000, Deleted: 2000}, limit(2000), ""},

		{"many_replaced: more than 100 files and more than 50 %", usual, numbers{Now: 201, Replaced: 101}, nil, "many_replaced:b::101/201"},
		{"many_replaced: 50 %", usual, numbers{Now: 202, Replaced: 101}, nil, ""},
		{"many_replaced: 100 files", usual, numbers{Now: 100, Replaced: 100}, nil, ""},

		{"went_back: at least 3 files, and more than half of those that have changed", numbers{Now: 9, Still: 9, Changed: 5, Older: 3}, numbers{Now: 9, Replaced: 5}, nil,
			"went_back:a::3/5"},
		{"went_back: half of those that have changed", numbers{Now: 9, Still: 9, Changed: 6, Older: 3}, numbers{Now: 9, Replaced: 6}, nil, ""},
		{"went_back: 2 files", numbers{Now: 9, Still: 9, Changed: 2, Older: 2}, numbers{Now: 9, Replaced: 2}, nil, ""},
		{"went_back: nothing waits at the other side", numbers{Now: 9, Still: 9, Changed: 5, Older: 5}, numbers{Now: 9}, nil, ""},

		{"emptied_folder", numbers{Now: 9, Still: 9, Emptied: map[string]int64{"b": 10, "a": 212}}, deleting, nil, "emptied_folder:a:a:212/212 emptied_folder:a:b:10/10"},
		{"emptied_folder: nothing would be deleted", numbers{Now: 9, Still: 9, Emptied: map[string]int64{"b": 10}}, usual, nil, ""},
		{"emptied_folder: not above the limit of the job", numbers{Now: 9, Still: 9, Emptied: map[string]int64{"b": 50, "a": 51}}, deleting, limit(50),
			"emptied_folder:a:a:51/51"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got []string
			for _, b := range compare.Brakes(test.a, test.b, test.mayDelete, nil) {
				got = append(got, fmt.Sprintf("%s:%s:%s:%d/%d", b.Kind, b.Side, b.Folder, b.Files, b.Of))
				if b.Held {
					t.Errorf("%+v is held", b)
				}
			}
			if got := strings.Join(got, " "); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// "What a brake has held back stays held in every later run." "Only no_room and other_side end by themselves."
func TestHeldBrakes(t *testing.T) {
	many := wire.Brake{Kind: wire.BrakeManyDeleted, Side: "b", Files: 30, Of: 100}
	folder := wire.Brake{Kind: wire.BrakeEmptiedFolder, Side: "a", Folder: "x", Files: 12, Of: 12}
	otherFolder := wire.Brake{Kind: wire.BrakeEmptiedFolder, Side: "a", Folder: "y", Files: 12, Of: 12}
	held := []wire.Brake{many, folder, folder, otherFolder, {Kind: wire.BrakeNoRoom, Side: "b"}, {Kind: wire.BrakeOtherSide, Side: "b"}}
	asHeld := func(b wire.Brake) wire.Brake {
		b.Held = true
		return b
	}
	// 30 of 100 were too many, and 30 of 121 would not be.
	a, b := compare.Numbers{Now: 121, Still: 80}, compare.Numbers{Now: 121, Deleted: 30}
	if got, want := compare.Brakes(a, b, nil, held), []wire.Brake{asHeld(many), asHeld(folder), asHeld(otherFolder)}; !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// One that comes up by itself again has the numbers of this run.
	b.Now, a.Emptied = 110, map[string]int64{"y": 12}
	if got, want := compare.Brakes(a, b, nil, held), []wire.Brake{otherFolder, {Kind: wire.BrakeManyDeleted, Side: "b", Files: 30, Of: 110}, asHeld(folder)}; !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if held[0].Held {
		t.Error("the list of the caller has changed")
	}
}
