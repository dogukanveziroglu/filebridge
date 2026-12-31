package api

import (
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *server) pauseRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/pause", status: ok, handle: func(*http.Request) (any, error) { return s.Pauses.Paused(), nil }},
		{pattern: "POST /v1/pause", status: ok, handle: s.pauseAll, body: true},
		{pattern: "DELETE /v1/pause", status: ok, handle: func(r *http.Request) (any, error) { return s.Pauses.ResumeAll(r.Context()) }},
	}
}

func (s *server) pauseAll(r *http.Request) (any, error) {
	var n wire.NewPause
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	return s.Pauses.PauseAll(r.Context(), n)
}
