package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Changes are the files that programs have written in volumes and that are not at the server yet. The errors are wire.Errors, not_found
// for an unknown id, also if the change was sent a moment ago.
type Changes interface {
	// List returns all of them, the oldest first, but none that no program has written to.
	List(ctx context.Context) ([]wire.Change, error)
	Get(ctx context.Context, id string) (wire.Change, error)
	// Retry lets the queue send one again that has failed, was not whole or was deleted. It asks no server. exists: another change has
	// the place.
	Retry(ctx context.Context, id string, how wire.RetryChange) (wire.Change, error)
	// Send sends a copy of what a program is writing, or one that would wait for a moment.
	Send(ctx context.Context, id string) (wire.Change, error)
	// Save copies the content into a folder of this computer, under a free name. The change stays as it is.
	Save(ctx context.Context, id string, folder wire.Location) (wire.Entry, error)
	// GiveUp forgets a change with its content. changed: it does not have this version any more. in_use: a program is writing.
	GiveUp(ctx context.Context, id string, version int64) error
	// Subscribe calls changed after a change has got another state, but at most four times a second for each one, and removed after one was
	// sent or given up. The calls come one after the other.
	Subscribe(changed func(wire.Change), removed func(id string))
	// Room says how much of the room for them is used, and SubscribeRoom calls changed when that gets low or lower, and when it is not low any more.
	Room(ctx context.Context) (wire.UnsentRoom, error)
	SubscribeRoom(changed func(wire.UnsentRoom))
}

const changePath = "/v1/changes/{id}"

func (s *server) changeRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/changes", status: ok, handle: s.changes},
		{pattern: "GET /v1/changes/room", status: ok, handle: func(r *http.Request) (any, error) { return s.Changes.Room(r.Context()) }},
		{pattern: "GET " + changePath, status: ok, handle: s.oneChange(s.Changes.Get)},
		{pattern: "POST " + changePath + "/retry", status: ok, handle: s.retryChange, body: true},
		{pattern: "POST " + changePath + "/send", status: ok, handle: s.oneChange(s.Changes.Send)},
		{pattern: "POST " + changePath + "/save", status: http.StatusCreated, handle: s.saveChange, body: true},
		{pattern: "DELETE " + changePath, status: http.StatusNoContent, handle: s.giveUpChange, query: []string{"version"}},
	}
}

func (s *server) changes(r *http.Request) (any, error) {
	all, err := s.Changes.List(r.Context())
	views := make([]wire.Change, len(all))
	for i, c := range all {
		views[i] = s.change(c)
	}
	return views, err
}

func (s *server) retryChange(r *http.Request) (any, error) {
	var how wire.RetryChange
	if err := decode(r, &how); err != nil {
		return nil, err
	}
	c, err := s.Changes.Retry(r.Context(), r.PathValue("id"), how)
	return s.change(c), err
}

func (s *server) saveChange(r *http.Request) (any, error) {
	var folder wire.Location
	if err := decode(r, &folder); err != nil {
		return nil, err
	}
	return s.Changes.Save(r.Context(), r.PathValue("id"), folder)
}

// giveUpChange needs the version that the user has seen, so that nobody gives up what was saved since. 0 is one that is still being written.
func (s *server) giveUpChange(r *http.Request) (any, error) {
	version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if err != nil || version < 0 {
		return nil, wire.Errorf(wire.CodeBadRequest, "version must be the number that the change has").WithField("version")
	}
	return nil, s.Changes.GiveUp(r.Context(), r.PathValue("id"), version)
}

// oneChange makes the handler for a call that needs only an id and returns the change.
func (s *server) oneChange(call func(ctx context.Context, id string) (wire.Change, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		c, err := call(r.Context(), r.PathValue("id"))
		return s.change(c), err
	}
}

// change is c as clients may see it.
func (s *server) change(c wire.Change) wire.Change {
	c.Reason = s.reason(c.Reason)
	return c
}
