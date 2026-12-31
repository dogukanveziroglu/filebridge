package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// AtSignIn is whether the system starts this engine when the user signs in.
type AtSignIn interface {
	Get(ctx context.Context) (wire.AtSignIn, error)
	// Set returns how it is afterwards. The error is changed if somebody else has made or changed what is there.
	Set(ctx context.Context, on bool) (wire.AtSignIn, error)
}

func (s *server) atSignInRoutes() []route {
	return []route{
		{pattern: "GET /v1/at-sign-in", status: http.StatusOK, handle: s.atSignIn},
		{pattern: "PUT /v1/at-sign-in", status: http.StatusOK, handle: s.setAtSignIn, body: true},
	}
}

func (s *server) atSignIn(r *http.Request) (any, error) { return s.AtSignIn.Get(r.Context()) }

func (s *server) setAtSignIn(r *http.Request) (any, error) {
	var c wire.AtSignInChange
	if err := decodeWithoutNull(r, &c); err != nil {
		return nil, err
	}
	if c.On == nil {
		return nil, wire.Errorf(wire.CodeBadRequest, "on is missing").WithField("on")
	}
	return s.AtSignIn.Set(r.Context(), *c.On)
}
