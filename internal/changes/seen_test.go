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
