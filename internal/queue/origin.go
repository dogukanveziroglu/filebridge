package queue

import (
	"context"
	"database/sql"
	"errors"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is for those in the engine that make a transfer and wait for its end, see wire.Transfer.Origin.

// From returns the transfer with an origin. If there is none, the error is not_found.
func (s *Service) From(ctx context.Context, origin string) (wire.Transfer, error) {
	found, err := s.views(ctx, "WHERE origin = ? AND origin <> ''", origin) // the second condition is that of the index
	if err != nil {
		return wire.Transfer{}, err
	}
	if len(found) == 0 {
		return wire.Transfer{}, wire.Errorf(wire.CodeNotFound, "there is no transfer of %q", origin)
	}
	return found[0], nil
}

// Left returns what a retry of the copy with an origin would still read, the folders with all that is in them. That is only known when it
// has ended. If isThere is false, somebody has removed it from the list.
func (s *Service) Left(ctx context.Context, origin string) (left []wire.Location, hasEnded, isThere bool, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		t, err := scanTransfer(tx.QueryRow("SELECT "+transferColumns+" FROM transfers WHERE origin = ? AND origin <> ''", origin))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		isThere, hasEnded = true, t.state == finished || t.state == cancelled
		if t.state != finished {
			return nil
		}
		items, err := list(tx, scanItem, "SELECT "+itemColumns+" FROM items INDEXED BY items_by_state WHERE transfer = ? AND state = 'failed'", t.n)
		for _, it := range items {
			left = append(left, it.source)
		}
		return err
	})
	return left, hasEnded, isThere, err
}
