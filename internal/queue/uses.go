package queue

import (
	"context"
	"database/sql"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Uses returns how many things in the queue name a place in a connection: transfers that have not ended or can be tried again, others of
// which something is left, and what is in the trash. If the connection leads to other files, none of them finds its place.
func (s *Service) Uses(ctx context.Context, connection string) (uses wire.Uses, err error) {
	// Nobody can try one again that was cancelled, or what programs have done in a volume.
	const goesOn = "(state IN ('active', 'paused') OR state = 'finished' AND volume = '' AND failed > 0)"
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT
			(SELECT count(*) FROM transfers WHERE `+goesOn+` AND (target_connection = ?1 OR EXISTS (SELECT 1 FROM json_each(connections) WHERE value = ?1))),
			(SELECT count(DISTINCT transfer) FROM uploads WHERE (target_connection = ?1 OR source_connection = ?1) AND transfer NOT IN (SELECT n FROM transfers WHERE `+goesOn+`)),
			(SELECT count(*) FROM trash WHERE connection = ?1)`, connection).Scan(&uses.Transfers, &uses.Unfinished, &uses.InTrash)
	})
	return uses, err
}
