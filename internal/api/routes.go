package api

import (
	"encoding/hex"
	"net/http"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *server) routes() {
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !isScreen(r) || r.ContentLength != 0 {
			s.fail(w, r, errNoRoute)
			return
		}
		s.Screens.ServeHTTP(patient{w}, r)
	})
	const ok = http.StatusOK
	for _, rt := range []route{
		{pattern: "GET " + helloPath, status: ok, handle: s.hello, query: []string{"client", "nonce"}, always: true},
		{pattern: "GET /v1/engine", status: ok, handle: s.engine},
		{pattern: "POST /v1/engine/stop", status: http.StatusAccepted, handle: s.stop},
		{pattern: "GET /v1/providers", status: ok, handle: s.providers},
		{pattern: "GET /v1/providers/{type}", status: ok, handle: s.provider},
		{pattern: "GET /v1/connections", status: ok, handle: s.connections},
		{pattern: "POST /v1/connections", status: http.StatusCreated, handle: s.create, body: true},
		{pattern: "GET /v1/connections/{id}", status: ok, handle: s.connection},
		{pattern: "DELETE /v1/connections/{id}", status: http.StatusNoContent, handle: s.delete},
		{pattern: "POST /v1/connections/{id}/check", status: ok, handle: s.checkConnection},
		{pattern: "GET /v1/connections/{id}/files", status: ok, handle: s.files, query: []string{"path", "cursor"}},
		{pattern: "POST /v1/trust/{challenge}", status: http.StatusNoContent, handle: s.trust, body: true},
		{pattern: "POST /v1/ui/tickets", status: http.StatusCreated, handle: s.newTicket},
		{pattern: "GET /v1/ui/tickets/{id}", status: ok, handle: s.ticket},
		{pattern: "POST " + sessionPath, status: http.StatusCreated, handle: s.newSession, body: true},
	} {
		s.add(rt)
	}
}

// hello proves the engine's identity. It also answers while the engine stops, so that
// a client learns the reason from its next request.
func (s *server) hello(r *http.Request) (any, error) {
	q := r.URL.Query()
	nonce := q.Get("nonce")
	if raw, err := hex.DecodeString(nonce); err != nil || len(raw) != 32 {
		return nil, wire.Errorf(wire.CodeBadRequest, "the nonce must be 32 bytes in hex").WithField("nonce")
	}
	for _, c := range s.Credentials {
		if c.Client == q.Get("client") {
			return wire.Hello{
				Product: "filebridge",
				API:     wire.APIVersion,
				Proof:   Proof(c.ProofKey, nonce, s.Address),
			}, nil
		}
	}
	if key, ok := s.sessions.proofKey(q.Get("client")); ok {
		// Behind an SSH port forwarding, the page knows only the address that it has used. The
		// real one would add nothing: no other engine knows the session.
		return wire.Hello{Product: "filebridge", API: wire.APIVersion, Proof: Proof(key, nonce, r.Host)}, nil
	}
	return nil, wire.Errorf(wire.CodeNotFound, "unknown client")
}

func (s *server) engine(*http.Request) (any, error) {
	e := s.Backend.Engine()
	e.Warnings = s.redacted(slices.Concat(e.Warnings, s.sessions.allWarnings()))
	return e, nil
}

func (s *server) stop(*http.Request) (any, error) {
	s.Backend.Stop()
	return nil, nil
}

func (s *server) providers(*http.Request) (any, error) {
	return list(s.Backend.Providers()), nil
}

func (s *server) provider(r *http.Request) (any, error) {
	return s.Backend.Provider(r.PathValue("type"))
}

func (s *server) connections(*http.Request) (any, error) {
	all, err := s.Backend.List()
	return list(all), err
}

func (s *server) connection(r *http.Request) (any, error) {
	return s.Backend.Get(r.PathValue("id"))
}

func (s *server) create(r *http.Request) (any, error) {
	var n wire.NewConnection
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	return s.Backend.Create(r.Context(), n)
}

func (s *server) delete(r *http.Request) (any, error) {
	return nil, s.Backend.Delete(r.PathValue("id"))
}

func (s *server) checkConnection(r *http.Request) (any, error) {
	c, err := s.Backend.Check(r.Context(), r.PathValue("id"))
	c.Warnings = s.redacted(c.Warnings)
	return c, err
}

func (s *server) files(r *http.Request) (any, error) {
	q := r.URL.Query()
	// The whole folder is always sent at once, so no cursor has ever been handed out.
	if q.Get("cursor") != "" {
		return nil, wire.Errorf(wire.CodeBadRequest, "unknown cursor").WithField("cursor")
	}
	l, err := s.Backend.Files(r.Context(), r.PathValue("id"), q.Get("path"))
	l.Entries = list(l.Entries)
	l.Warnings = s.redacted(l.Warnings)
	return l, err
}

func (s *server) trust(r *http.Request) (any, error) {
	var d wire.TrustDecision
	if err := decode(r, &d); err != nil {
		return nil, err
	}
	return nil, s.Backend.Trust(r.Context(), r.PathValue("challenge"), d.Decision)
}

// list turns nil into an empty list, which JSON would otherwise send as null.
func list[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
