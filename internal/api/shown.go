package api

import (
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Shown keeps what the screens have shown last.
type Shown interface {
	Shown() wire.Shown
	SetShown(s wire.Shown) error
}

func (s *server) shownRoutes() []route {
	return []route{
		{pattern: "GET /v1/shown", status: http.StatusOK, handle: func(*http.Request) (any, error) { return s.Shown.Shown(), nil }},
		{pattern: "PUT /v1/shown", status: http.StatusNoContent, handle: s.setShown, body: true},
	}
}

func (s *server) setShown(r *http.Request) (any, error) {
	var n wire.Shown
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return nil, s.Shown.SetShown(n)
}
