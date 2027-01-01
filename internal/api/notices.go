package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Notices are the settings of the notifications. The errors are wire.Errors.
type Notices interface {
	Notices() wire.Notices
	SetNotices(ctx context.Context, n wire.NewNotices) (wire.Notices, error)
	// SubscribeNotices calls changed after each change. It must not wait for anything.
	SubscribeNotices(changed func(wire.Notices))
	// SetFront is for a page that somebody begins or stops to look at, and Front says whether there is one.
	SetFront(p wire.PageInFront) error
	Front() wire.Front
}

func (s *server) noticeRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/notices", status: ok, handle: func(*http.Request) (any, error) { return s.Notices.Notices(), nil }},
		{pattern: "PUT /v1/notices", status: ok, handle: s.setNotices, body: true},
		{pattern: "GET /v1/front", status: ok, handle: func(*http.Request) (any, error) { return s.Notices.Front(), nil }},
		{pattern: "PUT /v1/front", status: http.StatusNoContent, handle: s.setFront, body: true},
	}
}

func (s *server) setNotices(r *http.Request) (any, error) {
	var n wire.NewNotices
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	return s.Notices.SetNotices(r.Context(), n)
}

func (s *server) setFront(r *http.Request) (any, error) {
	var p wire.PageInFront
	if err := decodeWithoutNull(r, &p); err != nil {
		return nil, err
	}
	return nil, s.Notices.SetFront(p)
}
