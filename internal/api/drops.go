package api

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Drops take files from a page, which can only send their content. The errors are wire.Errors, not_found for a drop that is over.
type Drops interface {
	// Create is no_room if the disk of this computer has too little of it.
	Create(ctx context.Context, n wire.NewDrop) (wire.Drop, error)
	// Write is changed if something before the piece is missing, and exists if another file has the name.
	Write(ctx context.Context, id string, p wire.DropPiece, content []byte) error
	MakeFolder(ctx context.Context, id, path string) error
	// Send begins to copy. It is changed if the engine has not as many files as the page has handed over. A second call returns the same
	// transfer.
	Send(ctx context.Context, id string, files int) (wire.Transfer, error)
	// Delete is in_use if the drop was sent, and no error if there is none.
	Delete(ctx context.Context, id string) error
}

const (
	dropPath    = "/v1/drops/{id}"
	contentPath = "/content"
	// MaxPiece is the size of the largest piece of a file, in bytes.
	MaxPiece   = 4 << 20
	pieceLimit = time.Minute // for receiving one
)

// isPiece reports whether the body of a request with this path is a piece of a file, and no JSON.
func isPiece(path string) bool {
	return strings.HasPrefix(path, "/v1/drops/") && strings.HasSuffix(path, contentPath)
}

func (s *server) dropRoutes() []route {
	return []route{
		{pattern: "POST /v1/drops", status: http.StatusCreated, handle: s.newDrop, body: true},
		{pattern: "PUT " + dropPath + contentPath, status: http.StatusNoContent, handle: s.writeDrop, body: true, query: []string{"n", "path", "from", "size", "mtime"}},
		{pattern: "POST " + dropPath + "/folders", status: http.StatusNoContent, handle: s.dropFolder, body: true},
		{pattern: "POST " + dropPath + "/send", status: http.StatusCreated, handle: s.sendDrop, body: true},
		{pattern: "DELETE " + dropPath, status: http.StatusNoContent, handle: s.deleteDrop},
	}
}

func (s *server) newDrop(r *http.Request) (any, error) {
	var n wire.NewDrop
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Drops.Create(r.Context(), n)
}

func (s *server) writeDrop(r *http.Request) (any, error) {
	q := r.URL.Query()
	p := wire.DropPiece{Path: q.Get("path")}
	for name, into := range map[string]*int64{"from": &p.From, "size": &p.Size} {
		var err error
		if *into, err = strconv.ParseInt(q.Get(name), 10, 64); err != nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "%s must be a number of bytes", name).WithField(name)
		}
	}
	var err error
	if p.N, err = strconv.Atoi(q.Get("n")); err != nil {
		return nil, wire.Errorf(wire.CodeBadRequest, "n must be the number of the file").WithField("n")
	}
	if p.MTime, err = time.Parse(time.RFC3339, q.Get("mtime")); err != nil {
		return nil, wire.Errorf(wire.CodeBadRequest, "mtime must be a time such as 2026-12-23T10:00:00Z").WithField("mtime")
	}
	content, err := io.ReadAll(r.Body) // which is in memory already, see readBody
	if err != nil {
		return nil, err
	}
	return nil, s.Drops.Write(r.Context(), r.PathValue("id"), p, content)
}

func (s *server) dropFolder(r *http.Request) (any, error) {
	var f wire.DropFolder
	if err := decode(r, &f); err != nil {
		return nil, err
	}
	return nil, s.Drops.MakeFolder(r.Context(), r.PathValue("id"), f.Path)
}

func (s *server) sendDrop(r *http.Request) (any, error) {
	var d wire.SendDrop
	if err := decode(r, &d); err != nil {
		return nil, err
	}
	t, err := s.Drops.Send(r.Context(), r.PathValue("id"), d.Files)
	return s.transfer(t), err
}

func (s *server) deleteDrop(r *http.Request) (any, error) {
	return nil, s.Drops.Delete(r.Context(), r.PathValue("id"))
}
