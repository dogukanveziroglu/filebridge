package changes

import (
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What programs have seen comes back as it was, in the same order, and without what was there before.
func TestSeen(t *testing.T) {
	db := newTable(t)
	at := time.Unix(1_700_000_000, 123456789).UTC()
	all := []Seen{
		{PID: 7, Start: at.Add(time.Nanosecond), At: place("docs/b"), Base: &Base{Size: 5, MTime: &at, SHA256: "ab", IsWeak: true}, IsListed: true},
		{PID: 5, Start: at, At: place("a"), Base: &Base{Version: 12}},
		{PID: 5, Start: at, At: place("c"), Base: &Base{Unknown: true}},
		{PID: 6, Start: at},
	}
	unseen := map[wire.Location]time.Time{place(""): db.now, place("docs"): db.now.Add(time.Hour)}
	for _, one := range [][]Seen{all[:1], all} {
		db.do(func(tx *sql.Tx) error { return SaveSeen(tx, one) })
	}
	db.do(func(tx *sql.Tx) error { return SaveUnseen(tx, db.now, place(""), place("docs")) })
	db.do(func(tx *sql.Tx) error { return SaveUnseen(tx, db.now.Add(time.Hour), place("docs")) })
	db.do(func(tx *sql.Tx) error {
		got, folders, err := ReadSeen(tx)
		for i := range got {
			got[i].Start = got[i].Start.UTC()
		}
		if !reflect.DeepEqual(got, all) || !reflect.DeepEqual(folders, unseen) {
			t.Errorf("got %+v and %v", got, folders)
		}
		return err
	})
}

// People have put another file at a place, or in it. What programs have seen there in the last engine is in doubt, and nothing else. A program can write
// before the core has heard of the step, and what it has seen is in doubt then, too.
func TestTouched(t *testing.T) {
	db := newTable(t)
	base := func(change func(*Base)) *Base {
		b := &Base{Size: 4, MTime: &db.now}
		change(b)
		return b
	}
	plain, same := base(func(*Base) {}), func(*Base) {}
	hashed, ours := base(func(b *Base) { b.SHA256 = "ab" }), base(func(b *Base) { b.Version = 7 })
	all := []Seen{
		{PID: 1, At: place("docs"), Base: plain}, {PID: 2, At: place("docs/a%_"), Base: plain}, {PID: 3, At: place("Docs/a"), Base: hashed}, {PID: 4, At: place("docs/b"), Base: ours},
		{PID: 5, At: place("docs2/a"), Base: plain}, {PID: 6, At: place("more/docs/a"), Base: plain}, {PID: 7, At: wire.Location{Connection: "c_2", Path: "docs/a"}, Base: plain}, {PID: 8},
	}
	unknown, weak := func(b *Base) { b.Unknown = true }, func(b *Base) { b.IsWeak = true }
	for isBack, want := range map[bool][]func(*Base){true: {same, same, same, same, same, same, same}, false: {unknown, unknown, weak, same, same, same, same}} {
		db.do(func(tx *sql.Tx) error { return SaveSeen(tx, all) })
		db.do(func(tx *sql.Tx) error { _, err := Touched(tx, place("docs"), isBack); return err })
		db.do(func(tx *sql.Tx) error {
			got, _, err := ReadSeen(tx)
			for i, change := range want {
				is := *all[i].Base
				if change(&is); !reflect.DeepEqual(*got[i].Base, is) {
					t.Errorf("back %v: program %d has seen %+v, want %+v", isBack, all[i].PID, *got[i].Base, is)
				}
			}
			if got[7].Base != nil {
				t.Errorf("back %v: got %+v", isBack, got[7])
			}
			return err
		})
	}
	for path, known := range map[string]*Base{"docs/c": plain, "docs/d": plain.InDoubt()} {
		c := db.begin(path, plain, false)
		db.do(func(tx *sql.Tx) error { _, err := Touched(tx, place("docs"), false); return err })
		db.next(c, Beginning{Rebase: hashed, Known: known})
		db.do(func(tx *sql.Tx) (err error) {
			if c, err = Get(tx, c.N); c.Base.IsWeak != (path == "docs/c") || c.Base.Unknown {
				t.Errorf("%s has the base %+v", path, c.Base)
			}
			return err
		})
	}
}

// A late NotBegun leaves alone what has begun since then.
func TestNotBegunLater(t *testing.T) {
	db := newTable(t)
	c := db.begin("a", nil, false)
	first := db.next(c, Beginning{Empty: true})
	db.do(func(tx *sql.Tx) error {
		_, err := NotBegun(tx, c.N, first.Version+1)
		return err
	})
	db.do(func(tx *sql.Tx) (err error) {
		if c, err = Get(tx, c.N); c.Next != first.Version {
			t.Errorf("version %d is being written, and not %d", c.Next, first.Version)
		}
		return err
	})
	db.do(func(tx *sql.Tx) error {
		gone, err := NotBegun(tx, c.N, first.Version)
		if len(gone) != 1 || gone[0] != first.Version {
			t.Errorf("gone are %v", gone)
		}
		return err
	})
}
