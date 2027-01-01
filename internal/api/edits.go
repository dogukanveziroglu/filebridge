package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/desktop"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Edits are the files of servers that are open in programs of this computer. The errors are wire.Errors, not_found for one that has ended.
type Edits interface {
	List(ctx context.Context) (wire.Edits, error)
	Get(ctx context.Context, id string) (wire.Edit, error)
	// Create fetches a copy, or returns the edit that is there. With Start, on is the desktop on which the program appears: cannot_open with
	// details.missing if there is none, or without it if the file is a program.
	Create(ctx context.Context, n wire.NewEdit, on desktop.Session) (e wire.Edit, isNew bool, err error)
	// Open starts the program again, or shows the folder of the copy.
	Open(ctx context.Context, id string, how wire.OpenEdit, on desktop.Session) error
	// Show shows the folder of something that the list names in Left or Strays.
	Show(ctx context.Context, file string, on desktop.Session) error
	// Answer is changed if the question is another one by now. After theirs and again, the result is a new edit, and its program appears on the desktop.
	Answer(ctx context.Context, id string, a wire.EditAnswer, on desktop.Session) (wire.Edit, error)
	// End is changed if the last save is not at the server. With keep, a folder of this computer, the copy goes there instead.
	End(ctx context.Context, id string, keep *wire.Location) (wire.EndedEdit, error)
	// Subscribe calls changed after one has changed, and removed after one has ended.
	Subscribe(changed func(wire.Edit), removed func(id string))
}

const editPath = "/v1/edits/{id}"

func (s *server) editRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/edits", status: ok, handle: s.edits},
		{pattern: "POST /v1/edits", status: http.StatusCreated, handle: s.newEdit, body: true},
		{pattern: "POST /v1/edits/show", status: http.StatusNoContent, handle: s.showLeft, body: true},
		{pattern: "GET " + editPath, status: ok, handle: s.oneEdit},
		{pattern: "POST " + editPath + "/open", status: http.StatusNoContent, handle: s.openEdit, body: true},
		{pattern: "POST " + editPath + "/answer", status: ok, handle: s.answerEdit, body: true},
		{pattern: "DELETE " + editPath, status: ok, handle: s.endEdit, query: []string{"connection", "keep"}},
	}
}

func (s *server) edit(e wire.Edit) wire.Edit {
	e.Reason = s.reason(e.Reason)
	return e
}

func (s *server) edits(r *http.Request) (any, error) {
	all, err := s.Edits.List(r.Context())
	for i, e := range all.Edits {
		all.Edits[i] = s.edit(e)
	}
	all.HasDesktop = s.desktopOf(r) != nil
	return all, err
}

func (s *server) showLeft(r *http.Request) (any, error) {
	var which wire.ShowLeft
	if err := decode(r, &which); err != nil {
		return nil, err
	}
	return nil, s.Edits.Show(r.Context(), which.File, s.desktopOf(r))
}

func (s *server) newEdit(r *http.Request) (any, error) {
	var n wire.NewEdit
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	e, _, err := s.Edits.Create(r.Context(), n, s.desktopOf(r))
	return s.edit(e), err
}

func (s *server) oneEdit(r *http.Request) (any, error) {
	e, err := s.Edits.Get(r.Context(), r.PathValue("id"))
	return s.edit(e), err
}

func (s *server) openEdit(r *http.Request) (any, error) {
	var how wire.OpenEdit
	if err := decode(r, &how); err != nil {
		return nil, err
	}
	return nil, s.Edits.Open(r.Context(), r.PathValue("id"), how, s.desktopOf(r))
}

func (s *server) answerEdit(r *http.Request) (any, error) {
	var a wire.EditAnswer
	if err := decode(r, &a); err != nil {
		return nil, err
	}
	e, err := s.Edits.Answer(r.Context(), r.PathValue("id"), a, s.desktopOf(r))
	return s.edit(e), err
}

// endEdit keeps the copy in a folder if the request names one. The root of a connection is an empty path, so the connection says whether it does.
func (s *server) endEdit(r *http.Request) (any, error) {
	q := r.URL.Query()
	var keep *wire.Location
	if q.Has("connection") || q.Has("keep") {
		keep = &wire.Location{Connection: q.Get("connection"), Path: q.Get("keep")}
	}
	return s.Edits.End(r.Context(), r.PathValue("id"), keep)
}
