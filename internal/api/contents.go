package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Contents say what is in a file, and what is known about it. They change nothing. The errors are wire.Errors: changed if the file is another one
// than the client has seen, and in_use if a transfer or a program has needed the connection all the time.
type Contents interface {
	// Preview calls send once, with what a page may show of a file. With a version, it is that old one, see wire.FileVersion.
	Preview(ctx context.Context, at wire.Location, seen wire.Seen, version string, send func(wire.Preview, []byte)) error
	// Content returns what is between two positions, up to the end of the file.
	Content(ctx context.Context, at wire.Location, seen wire.Seen, from, to int64) (wire.Content, []byte, error)
	// Info reads no file. kind is empty if nobody knows it.
	Info(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error)
	// Checksum reads the whole file.
	Checksum(ctx context.Context, at wire.Location, seen wire.Seen) (wire.Checksum, error)
}

func (s *server) contentRoutes() []route {
	return []route{
		{pattern: "GET /v1/connections/{id}/preview", stream: s.preview, query: []string{"path", "size", "mtime", "version"}},
		{pattern: "GET /v1/connections/{id}/content", stream: s.content, query: []string{"path", "size", "mtime", "from", "to"}},
		{pattern: "GET /v1/connections/{id}/info", status: http.StatusOK, handle: s.info, query: []string{"path", "kind"}},
		{pattern: "GET /v1/connections/{id}/checksum", status: http.StatusOK, handle: s.checksum, query: []string{"path", "size", "mtime"}},
	}
}

// sealOff makes an answer with bytes of a file useless for everything but the script that has asked for it. The token keeps other pages out already:
// no address, picture, frame or script can send it. If a browser came by the bytes all the same, it would save them as a file and show nothing, and
// no page of another origin, no frame and no cache would get them.
func sealOff(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
}

// sendBytes sends a line that describes some bytes, and then the bytes. With the line in front, they are no picture, no page and no script.
func (s *server) sendBytes(w http.ResponseWriter, r *http.Request, head any, content []byte) {
	line, err := json.Marshal(head)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.Logger.Debug("request", "method", r.Method, "route", r.Pattern, "status", http.StatusOK)
	sealOff(w)
	w.Header().Set("Content-Length", strconv.Itoa(len(line)+1+len(content)))
	extend(w)
	w.WriteHeader(http.StatusOK)
	if _, err := (patient{w}).Write(append(line, '\n')); err == nil {
		_, _ = patient{w}.Write(content)
	}
}

func (s *server) preview(w http.ResponseWriter, r *http.Request) {
	seen, err := seenIn(r)
	version := r.URL.Query().Get("version")
	if err == nil && r.URL.Query().Has("version") && (version == "" || seen != (wire.Seen{})) {
		err = wire.Errorf(wire.CodeBadRequest, "version must be the id of an old version, without a size and a time").WithField("version")
	}
	if err == nil {
		err = s.Contents.Preview(r.Context(), placeIn(r), seen, version, func(p wire.Preview, content []byte) {
			p.Refused = s.reason(p.Refused)
			s.sendBytes(w, r, p, content)
		})
	}
	if err != nil {
		s.failStream(w, r, err)
	}
}

// content is for programs only. A page that somebody has got hold of could read every file at every server with it, and it never needs more than a
// preview.
func (s *server) content(w http.ResponseWriter, r *http.Request) {
	if hash, _ := bearer(r); !s.isClient(hash) {
		s.fail(w, r, wire.Errorf(wire.CodeBadRequest, "the web screens get only previews of files; use: filebridge cat ID:PATH"))
		return
	}
	seen, err := seenIn(r)
	var from, to int64
	for name, into := range map[string]*int64{"from": &from, "to": &to} {
		if err == nil {
			if *into, err = strconv.ParseInt(r.URL.Query().Get(name), 10, 64); err != nil {
				err = wire.Errorf(wire.CodeBadRequest, "%s must be a number of bytes", name).WithField(name)
			}
		}
	}
	var part wire.Content
	var content []byte
	if err == nil {
		part, content, err = s.Contents.Content(r.Context(), placeIn(r), seen, from, to)
	}
	if err != nil {
		s.failStream(w, r, err)
		return
	}
	s.sendBytes(w, r, part, content)
}

// failStream is fail with the reason why the engine or the session has ended a request, as add does it for the other routes.
func (s *server) failStream(w http.ResponseWriter, r *http.Request, err error) {
	if cause := cutShort(r.Context()); cause != nil {
		err = cause
	}
	s.fail(w, r, err)
}

func (s *server) info(r *http.Request) (any, error) {
	kind := wire.EntryKind(r.URL.Query().Get("kind"))
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	found, err := s.Contents.Info(r.Context(), placeIn(r), kind)
	if found.Hashes == nil {
		found.Hashes = map[string]string{}
	}
	found.Type = s.clean(found.Type)
	more := map[string]string{}
	for n, name := range slices.Sorted(maps.Keys(found.More)) {
		if n == mostSaid {
			more["[...]"] = fmt.Sprintf("%d more", len(found.More)-n)
			break
		}
		more[s.clean(name)] = s.clean(found.More[name])
	}
	found.More = more
	return found, err
}

// mostSaid is how much of what a service says goes to a client. Whoever has written a file can choose the names and the values, and a server that
// means harm can send 10 MB of them, which would hold up a page for seconds.
const mostSaid = 200

func (s *server) checksum(r *http.Request) (any, error) {
	seen, err := seenIn(r)
	if err != nil {
		return nil, err
	}
	return s.Contents.Checksum(r.Context(), placeIn(r), seen)
}

func placeIn(r *http.Request) wire.Location {
	return wire.Location{Connection: r.PathValue("id"), Path: r.URL.Query().Get("path")}
}

// seenIn reads which version of a file the client has shown.
func seenIn(r *http.Request) (seen wire.Seen, err error) {
	q := r.URL.Query()
	if q.Has("size") {
		size, err := strconv.ParseInt(q.Get("size"), 10, 64)
		if err != nil || size < 0 {
			return seen, wire.Errorf(wire.CodeBadRequest, "size must be a number of bytes").WithField("size")
		}
		seen.Size = &size
	}
	if q.Has("mtime") {
		at, err := time.Parse(time.RFC3339, q.Get("mtime"))
		if err != nil || seen.Size == nil {
			return seen, wire.Errorf(wire.CodeBadRequest, "mtime must be a time such as 2026-12-23T10:00:00Z, beside a size").WithField("mtime")
		}
		seen.MTime = &at
	}
	return seen, nil
}
