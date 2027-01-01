package queue

import (
	"context"
	"database/sql"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// OldVersion is a file that filebridge has replaced.
type OldVersion struct {
	wire.FileVersion
	Place string // where it is, in the same connection
	// IsUnclear says that it can also be somewhere else, because nobody knows yet how a move of it or of a folder around it has ended.
	IsUnclear bool
}

// OldVersions returns what a copy or a program in a volume has replaced at exactly this path, the last one first, and no more than most.
// One that somebody has begun to delete for good is not in it, and neither is one of which nobody knows yet whether it has got into the
// trash: it can still have its name. If an erase has found something else at its place, that is no old version either, and the row has
// its size and its time, see lookAgain. What a bucket has only hidden is among the versions that the bucket itself lists.
func (s *Service) OldVersions(ctx context.Context, at wire.Location, most int) (all []OldVersion, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := list(tx, scanTrash, "SELECT "+trashColumns+" FROM trash WHERE connection = ? AND path = ? AND replaced = 1 AND way <> 'versions' AND kind = ? AND upload = 0 AND erased = 0 AND news IS NULL AND id NOT IN (SELECT id FROM doubts) ORDER BY n DESC LIMIT ?",
			at.Connection, at.Path, file, most)
		if err != nil {
			return err
		}
		doubts, err := findDoubts(tx)
		for _, e := range rows {
			all = append(all, OldVersion{wire.FileVersion{ID: e.id, Trash: e.id, Size: e.size, Time: e.mtime}, e.place, doubts.about(e) != nil})
		}
		return err
	})
	return all, err
}
