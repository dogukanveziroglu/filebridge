package volume

import (
	"context"
	"crypto/rand"
	"database/sql"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// row is a volume in the database.
type row struct {
	id, connection, path, name, place string
	isOurs, isReadOnly, atStart       bool
	mounted                           bool
	createdAt                         time.Time
}

func (r *row) at() wire.Location { return wire.Location{Connection: r.connection, Path: r.path} }

// newID returns "v_" and 12 random characters.
func newID() string { return "v_" + strings.ToLower(rand.Text()[:12]) }

// nameKey is the same for names that differ only in case or in the form of their letters.
func nameKey(name string) string { return names.Key(name, true) }

const columns = "id, connection, path, name, place, ours, read_only, at_start, mounted, created_at"

func readRows(ctx context.Context, db *state.DB, where string) (all []row, err error) {
	err = db.Read(ctx, func(tx *sql.Tx) error {
		all = nil
		found, err := tx.Query("SELECT " + columns + " FROM volumes " + where + " ORDER BY n")
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var r row
			var created int64
			if err := found.Scan(&r.id, &r.connection, &r.path, &r.name, &r.place, &r.isOurs, &r.isReadOnly, &r.atStart, &r.mounted, &created); err != nil {
				return err
			}
			r.createdAt = time.UnixMilli(created).UTC()
			all = append(all, r)
		}
		return found.Err()
	})
	return all, err
}

// save writes a new volume, or the new values of one. It leaves alone whether a volume is mounted, because that can change meanwhile, unless
// alsoMounted says that this is known.
func (s *Service) save(r row, alsoMounted bool) error {
	return s.write(`INSERT INTO volumes (id, connection, path, name, name_key, place, ours, read_only, at_start, mounted, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, name_key = excluded.name_key, place = excluded.place, ours = excluded.ours,
			read_only = excluded.read_only, at_start = excluded.at_start, mounted = iif(?, excluded.mounted, mounted)`,
		r.id, r.connection, r.path, r.name, nameKey(r.name), r.place, r.isOurs, r.isReadOnly, r.atStart, r.mounted, r.createdAt.UnixMilli(), alsoMounted)
}

// write does not end with a request: what has happened on the disk has to be written down, also if nobody waits for it any more.
func (s *Service) write(statement string, args ...any) error {
	return s.cfg.DB.WriteTogether(func(tx *sql.Tx) error {
		_, err := tx.Exec(statement, args...)
		return err
	})
}
