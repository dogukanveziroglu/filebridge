package changes

import (
	"database/sql"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The user has changed whether upper and lower case count, so the table can have two rows for one path. The newer one says which version it is, and
// whether everybody knows of the time already, in whatever order they are.
func TestTimeOfAFileWithTwoRows(t *testing.T) {
	size, was, now := int64(4), time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), time.Date(2021, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, versions := range [][]int64{{1, 2}, {2, 1}} {
		b := newTable(t)
		b.do(func(tx *sql.Tx) error {
			for i, version := range versions {
				if err := exec(tx, "INSERT INTO sent (connection, path, path_key, version, file, size, mtime, shown, sha256) VALUES ('c_1', 'Docs/A', ?, ?, 'f', 4, ?, ?, 'sum')",
					names.Key("Docs/A", i == 0), version, packTime(&was), packTime(&was)); err != nil {
					return err
				}
			}
			return nil
		})
		entry := func(at time.Time) wire.Entry { return wire.Entry{Kind: wire.File, Size: &size, MTime: &at} }
		for _, isDone := range []bool{false, true} {
			is := Timed{At: place("Docs/A"), File: "f", Was: []wire.Entry{entry(was), entry(was)}, Now: entry(now), Shown: now}
			b.do(func(tx *sql.Tx) error { _, err := HasTime(tx, &is, false); return err })
			if is.Version != 2 || is.IsOthers || is.IsDone != isDone {
				t.Errorf("%v: it is version %d, and known already: %v", versions, is.Version, is.IsDone)
			}
			b.do(func(tx *sql.Tx) error { // the older one has another time by now, as after touch -r
				return exec(tx, "UPDATE sent SET mtime = ? WHERE version = 1", packTime(new(was.Add(-time.Hour))))
			})
		}
	}
}
