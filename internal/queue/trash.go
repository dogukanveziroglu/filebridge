package queue

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Restore makes a transfer that brings back what another one has put into the trash.
func (s *Service) Restore(ctx context.Context, id string) (wire.Transfer, error) {
	return wire.Transfer{}, wire.Errorf(wire.CodeBadRequest, "this version has no trash")
}

// RestoreTrash makes a transfer that brings back these entries of the trash.
func (s *Service) RestoreTrash(ctx context.Context, ids []string) (wire.Transfer, error) {
	return wire.Transfer{}, wire.Errorf(wire.CodeBadRequest, "this version has no trash")
}

// Trash returns one page of what is in the trash of a connection, or of all of them if it is empty.
func (s *Service) Trash(ctx context.Context, connection, cursor string) (wire.Trash, error) {
	return wire.Trash{Entries: []wire.TrashEntry{}}, nil
}

// InTrash returns how many things are in the trash of a connection.
func (s *Service) InTrash(ctx context.Context, connection string) (int, error) { return 0, nil }

// ForgetTrash removes what is in the trash of a connection from the list, and touches no file.
func (s *Service) ForgetTrash(ctx context.Context, connection string) error { return nil }
