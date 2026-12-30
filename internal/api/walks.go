package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Walks go through all folders below some places. The errors are wire.Errors, not_found for a walk that is over.
type Walks interface {
	// Start is in_use if there are too many walks. It asks no server.
	Start(ctx context.Context, n wire.NewWalk) (wire.Walk, error)
	// Get returns the hits behind a cursor, and forgets those before it.
	Get(id, cursor string) (wire.Walk, error)
	// GoOn says that a walk can send more requests to an object store.
	GoOn(id string) error
	// Stop also forgets the walk. It is no error if there is none.
	Stop(id string)
}

const walkPath = "/v1/walks/{id}"

func (s *server) walkRoutes() []route {
	return []route{
		{pattern: "POST /v1/walks", status: http.StatusCreated, handle: s.startWalk, body: true},
		{pattern: "GET " + walkPath, status: http.StatusOK, handle: s.walk, query: []string{"cursor"}},
		{pattern: "POST " + walkPath + "/go_on", status: http.StatusNoContent, handle: s.goOnWithWalk},
		{pattern: "DELETE " + walkPath, status: http.StatusNoContent, handle: s.stopWalk},
	}
}

func (s *server) startWalk(r *http.Request) (any, error) {
	var n wire.NewWalk
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	w, err := s.Walks.Start(r.Context(), n)
	return s.walkView(w), err
}

func (s *server) walk(r *http.Request) (any, error) {
	w, err := s.Walks.Get(r.PathValue("id"), r.URL.Query().Get("cursor"))
	return s.walkView(w), err
}

func (s *server) goOnWithWalk(r *http.Request) (any, error) {
	return nil, s.Walks.GoOn(r.PathValue("id"))
}

func (s *server) stopWalk(r *http.Request) (any, error) {
	s.Walks.Stop(r.PathValue("id"))
	return nil, nil
}

// walkView is w as clients may see it.
func (s *server) walkView(w wire.Walk) wire.Walk {
	w.Reason = s.reason(w.Reason)
	problems := make([]wire.Problem, len(w.Problems))
	for i, p := range w.Problems {
		p.Error = *s.reason(&p.Error)
		problems[i] = p
	}
	w.Problems, w.Hits = problems, list(w.Hits)
	return w
}
