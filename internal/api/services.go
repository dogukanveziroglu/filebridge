package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Services are what only some services can do, such as a link with which others can open a file. The errors are wire.Errors, not_found for
// an unknown connection.
type Services interface {
	// LinksAt says what a link to something can be. kind is empty if nobody knows.
	LinksAt(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.LinksAt, error)
	// MakeLink shares a file. Whoever has the address in the answer has the file, so it must not get into a log or an error.
	MakeLink(ctx context.Context, connection string, n wire.NewLink) (wire.SharedLink, error)
	// Links are those that filebridge has made and that still work. nil stands for all connections, and for all paths.
	Links(ctx context.Context, connection, path *string) ([]wire.MadeLink, error)
	// Versions lists the old versions of a file, also of one that was deleted.
	Versions(ctx context.Context, at wire.Location) (wire.FileVersions, error)
	// SaveVersion returns when the version is on this computer. If ctx ends before, nothing stays there, unless the file had its name
	// already.
	SaveVersion(ctx context.Context, connection string, v wire.SaveVersion) (wire.SavedVersion, error)
}

func (s *server) serviceRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/connections/{id}/links", status: ok, handle: s.linksAt, query: []string{"path", "kind"}},
		{pattern: "POST /v1/connections/{id}/links", status: http.StatusCreated, handle: s.makeLink, body: true},
		{pattern: "GET /v1/connections/{id}/versions", status: ok, handle: s.versions, query: []string{"path"}},
		{pattern: "POST /v1/connections/{id}/versions/save", status: http.StatusCreated, handle: s.saveVersion, body: true},
		{pattern: "GET /v1/links", status: ok, handle: s.links, query: []string{"connection", "path"}},
	}
}

func (s *server) linksAt(r *http.Request) (any, error) {
	q := r.URL.Query()
	kind := wire.EntryKind(q.Get("kind"))
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	found, err := s.Services.LinksAt(r.Context(), wire.Location{Connection: r.PathValue("id"), Path: q.Get("path")}, kind)
	found.Offer.Refused, found.Offer.Opens = s.reason(found.Offer.Refused), list(found.Offer.Opens)
	links := make([]wire.SharedLink, len(found.Links))
	for i, l := range found.Links {
		links[i] = s.link(l)
	}
	found.Links = links
	return found, err
}

func (s *server) makeLink(r *http.Request) (any, error) {
	var n wire.NewLink
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	if err := checkKind(n.Kind); err != nil {
		return nil, err
	}
	made, err := s.Services.MakeLink(r.Context(), r.PathValue("id"), n)
	return s.link(made), err
}

func (s *server) links(r *http.Request) (any, error) {
	q := r.URL.Query()
	var connection, path *string
	if q.Has("connection") {
		connection = new(q.Get("connection"))
	}
	if err := checkID(connection); err != nil {
		return nil, err
	}
	if q.Has("path") {
		path = new(q.Get("path"))
		if connection == nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "a path needs the connection that it is in").WithField("connection")
		}
	}
	all, err := s.Services.Links(r.Context(), connection, path)
	return list(all), err
}

func (s *server) versions(r *http.Request) (any, error) {
	found, err := s.Services.Versions(r.Context(), wire.Location{Connection: r.PathValue("id"), Path: r.URL.Query().Get("path")})
	found.Versions, found.Refused = list(found.Versions), s.reason(found.Refused)
	return found, err
}

func (s *server) saveVersion(r *http.Request) (any, error) {
	var v wire.SaveVersion
	if err := decode(r, &v); err != nil {
		return nil, err
	}
	return s.Services.SaveVersion(r.Context(), r.PathValue("id"), v)
}

// checkKind lets an empty kind through, which stands for one that nobody knows.
func checkKind(kind wire.EntryKind) error {
	if kind != "" && kind != wire.File && kind != wire.Folder {
		return wire.Errorf(wire.CodeBadRequest, "kind must be file or folder; leave it out if nobody knows").WithField("kind")
	}
	return nil
}

// link is l as clients may see it. They need the address as it is.
func (s *server) link(l wire.SharedLink) wire.SharedLink {
	l.Warnings = s.redacted(l.Warnings)
	return l
}
