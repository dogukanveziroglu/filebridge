package engine

import (
	"context"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/links"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins what only some services can do to the rest of the engine. See docs/design/services.md.

type services struct {
	core  *realCore
	links *links.Service
}

// Services implements core.
func (c *realCore) Services() api.Services { return services{c, c.links} }

// LinksAt implements api.Services. A client that asks gets the reason why there can be no link as a part of the answer.
func (s services) LinksAt(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.LinksAt, error) {
	if err := s.mayLink(at); wire.CodeOf(err) == wire.CodeNotSupported {
		return wire.LinksAt{Offer: wire.LinkOffer{Refused: refusal(err)}}, nil
	} else if err != nil {
		return wire.LinksAt{}, err
	}
	found, err := s.links.At(ctx, at, kind)
	if s.isFolder(ctx, at, kind, err) {
		return s.links.At(ctx, at, wire.Folder)
	}
	return found, err
}

// MakeLink implements api.Services. It holds up nobody who deletes a connection, because a service can be silent for long. If it is this
// one, the list notices that, see links.Service.Forget. A connection can also lead somewhere else meanwhile, and its paths mean other files
// there.
func (s services) MakeLink(ctx context.Context, connection string, n wire.NewLink) (wire.SharedLink, error) {
	at := wire.Location{Connection: connection, Path: n.Path}
	isSame, err := walked{through: s.core.files, connections: s.core.Service}.Follow(connection)
	if err == nil {
		err = s.mayLink(at)
	}
	if err != nil {
		return wire.SharedLink{}, err
	}
	made, err := s.links.Make(ctx, at, n)
	if s.isFolder(ctx, at, n.Kind, err) {
		n.Kind = wire.Folder
		made, err = s.links.Make(ctx, at, n)
	}
	if err != nil {
		return wire.SharedLink{}, err
	}
	// The link is in the list, so whoever changes the connection after this look is asked about it.
	s.core.using.RLock()
	defer s.core.using.RUnlock()
	if is, sameErr := isSame(); sameErr != nil {
		err = sameErr
	} else if !is {
		err = wire.Errorf(wire.CodeChanged, "this connection leads somewhere else now, so nobody gets the link; nothing is shared")
	}
	if err != nil {
		_ = s.links.Drop(made.ID) // or it is in the list until its end, although nobody has it
		return wire.SharedLink{}, err
	}
	return made, nil
}

// Links implements api.Services. An empty list would say that nothing is shared there. So nobody gets one for a connection that does not
// exist or is just being deleted, or for a path that is none.
func (s services) Links(ctx context.Context, connection, path *string) ([]wire.MadeLink, error) {
	s.core.using.RLock()
	defer s.core.using.RUnlock()
	if err := s.core.exists(connection); err != nil {
		return nil, err
	}
	if path != nil {
		if err := checkPath("path", *path); err != nil {
			return nil, err
		}
	}
	return s.links.List(ctx, connection, path)
}

// mayLink refuses what there can be no link to, as far as that is known without a question to the service.
func (s services) mayLink(at wire.Location) error {
	c, err := s.core.Get(at.Connection)
	if err == nil {
		err = checkPath("path", at.Path)
	}
	if err != nil {
		return err
	}
	switch p, err := s.core.files.Below(context.Background(), at, wire.File); {
	case err != nil:
		return err
	case p.Location != at: // the lists of links name the connection of the key that has signed them
		return wire.Errorf(wire.CodeNotSupported, "%q is built on another connection; make the link there, unless the files are encrypted: then a link would lead to something that nobody can read", c.Label)
	case c.Type != "s3":
		return wire.Errorf(wire.CodeNotSupported, "so far, filebridge can only make links to files in S3")
	case !slices.Contains(c.Can, wire.CanLinks):
		return wire.Errorf(wire.CodeNotSupported, "this connection has no access key, and without one nobody can make a link")
	case at.Path == "":
		return wire.Errorf(wire.CodeNotSupported, "a whole connection cannot be shared; choose a file in it")
	case isInTrash(at.Path):
		return wire.Errorf(wire.CodeNotSupported, "%q is in the trash; put it back, and then share it", at.Path)
	}
	return nil
}

// isFolder reports whether there was no file for a link because the name is that of a folder, if nobody has said that before.
func (s services) isFolder(ctx context.Context, at wire.Location, kind wire.EntryKind, err error) bool {
	if kind != "" || wire.CodeOf(err) != wire.CodePathNotFound {
		return false
	}
	isThere, err := s.core.files.HasFolder(ctx, at)
	return err == nil && isThere
}
