package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeQueue notes the last call and answers with the same transfer every time.
type fakeQueue struct {
	call     string
	trash    wire.Trash
	created  wire.NewTransfer
	transfer wire.Transfer
	items    wire.TransferItems
	err      error
	changed  func(wire.Transfer)
	removed  func(string)
}

func (q *fakeQueue) note(name string, args ...any) (wire.Transfer, error) {
	q.call = strings.TrimSpace(name + " " + strings.TrimSpace(fmt.Sprintln(args...)))
	return q.transfer, q.err
}

func (q *fakeQueue) Create(_ context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	q.created = n
	return q.note("create")
}
func (q *fakeQueue) List(context.Context) ([]wire.Transfer, error) {
	t, err := q.note("list")
	if t.ID == "" {
		return nil, err
	}
	return []wire.Transfer{t}, err
}
func (q *fakeQueue) Get(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("get", id)
}
func (q *fakeQueue) Items(_ context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	_, err := q.note("items", id, state, cursor)
	return q.items, err
}
func (q *fakeQueue) Pause(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("pause", id)
}
func (q *fakeQueue) Resume(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("resume", id)
}
func (q *fakeQueue) Cancel(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("cancel", id)
}
func (q *fakeQueue) Retry(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("retry", id)
}
func (q *fakeQueue) Remove(_ context.Context, id string) error {
	_, err := q.note("remove", id)
	return err
}
func (q *fakeQueue) Clear(context.Context) (int, error) {
	_, err := q.note("clear")
	return 3, err
}
func (q *fakeQueue) Subscribe(changed func(wire.Transfer), removed func(string)) {
	q.changed, q.removed = changed, removed
}

func TestTransferRoutes(t *testing.T) {
	const good = `{"sources":[{"connection":"local","path":"a"}],"target":{"connection":"c_1","path":""},"on_conflict":"skip"}`
	for _, test := range []struct {
		request, body string
		status        int
		call          string
	}{
		{"POST /v1/transfers", good, http.StatusCreated, "create"},
		{"GET /v1/transfers", "", http.StatusOK, "list"},
		{"GET /v1/transfers/t_1", "", http.StatusOK, "get t_1"},
		{"GET /v1/transfers/t_1/items", "", http.StatusOK, "items t_1"},
		{"GET /v1/transfers/t_1/items?state=failed&cursor=x%2B1", "", http.StatusOK, "items t_1 failed x+1"},
		{"POST /v1/transfers/t_1/pause", "", http.StatusOK, "pause t_1"},
		{"POST /v1/transfers/t_1/resume", "", http.StatusOK, "resume t_1"},
		{"POST /v1/transfers/t_1/cancel", "", http.StatusOK, "cancel t_1"},
		{"POST /v1/transfers/t_1/retry", "", http.StatusOK, "retry t_1"},
		{"DELETE /v1/transfers/t_1", "", http.StatusNoContent, "remove t_1"},
		{"POST /v1/transfers/clear", "", http.StatusOK, "clear"},
		{"POST /v1/transfers/t_1/restore", "", http.StatusCreated, "restore t_1"},
	} {
		t.Run(test.request, func(t *testing.T) {
			method, path, _ := strings.Cut(test.request, " ")
			for _, page := range []bool{false, true} {
				f, user := newFixture(), token
				if page {
					user = f.session(t)
				}
				f.queue.transfer.ID = "t_1"
				w := f.do(method, path, test.body, as(user))
				if w.Code != test.status || f.queue.call != test.call {
					t.Errorf("got %d and the call %q, want %d and %q; %s", w.Code, f.queue.call, test.status, test.call, w.Body)
				}
				want := `"id":"t_1"`
				if test.call == "clear" {
					want = `{"removed":3}`
				}
				if test.status != http.StatusNoContent && !strings.Contains(test.request, "items") && !strings.Contains(w.Body.String(), want) {
					t.Errorf("the answer has no %s: %s", want, w.Body)
				}
				if n := f.queue.created; test.body != "" && (len(n.Sources) != 1 || n.Sources[0].Path != "a" || n.Target.Connection != "c_1" || n.OnConflict != wire.Skip) {
					t.Errorf("decoded %+v", n)
				}
			}

			f := newFixture()
			f.queue.err = wire.Errorf(wire.CodeInUse, "in use")
			w := f.do(method, path, test.body, nil)
			if wantError(t, w, wire.CodeInUse); w.Code != http.StatusConflict {
				t.Errorf("an error gives %d", w.Code)
			}
		})
	}
	// An empty variable of a script must not remove anything.
	f := newFixture()
	wantError(t, f.do(http.MethodDelete, "/v1/transfers/", "", nil), wire.CodeBadRequest)
	wantError(t, f.do(http.MethodDelete, "/v1/transfers", "", nil), wire.CodeBadRequest)
	// A field that would change the meaning must not be ignored.
	wantError(t, f.do(http.MethodPost, "/v1/transfers", `{"sources":[],"target":{},"move":true}`, nil), wire.CodeBadRequest)
	if f.queue.call != "" {
		t.Errorf("the queue was called: %s", f.queue.call)
	}
}

// secretive returns a transfer in which a server's text repeats the password.
func secretive() wire.Transfer {
	return wire.Transfer{ID: "t_1", State: wire.TransferWaiting,
		Warnings: []string{"warning " + password},
		Reason: &wire.ErrorPayload{Code: wire.CodeTrustRequired, Message: "reason " + password,
			Details: &wire.Details{Challenge: &wire.Challenge{ID: "ch"}}}}
}

func TestSecretsInTransfers(t *testing.T) {
	f := newFixture()
	f.queue.transfer = secretive()
	f.queue.items.Items = []wire.TransferItem{{ID: "i", Error: &wire.ErrorPayload{Message: "item " + password}}, {ID: "j"}}
	for path, want := range map[string]string{
		"/v1/transfers":           "warning [redacted]",
		"/v1/transfers/t_1":       "reason [redacted]",
		"/v1/transfers/t_1/items": "item [redacted]",
	} {
		w := f.do(http.MethodGet, path, "", nil)
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, password) || !strings.Contains(body, want) {
			t.Errorf("%s: got %d %s, want %q in it", path, w.Code, body, want)
		}
	}
	if w := f.do(http.MethodGet, "/v1/transfers/t_1", "", nil); !strings.Contains(w.Body.String(), `"challenge":{"id":"ch"`) {
		t.Errorf("the challenge is missing: %s", w.Body)
	}
	if !strings.Contains(f.queue.transfer.Reason.Message, password) || !strings.Contains(f.queue.transfer.Warnings[0], password) {
		t.Error("the values of the queue were changed")
	}
}

// The text of a server can be endless. That of a transfer is sent again and again.
func TestLongTextsAreCut(t *testing.T) {
	long := "begin " + strings.Repeat("x", 1<<20) + " " + password + " end"
	payload := &wire.ErrorPayload{Message: long}
	f := newFixture()
	f.files = func(context.Context, string, string) (wire.Listing, error) {
		return wire.Listing{Warnings: []string{long}}, nil
	}
	f.check.Warnings = []string{long}
	f.queue.transfer = wire.Transfer{ID: "t_1", Reason: payload, Warnings: []string{long}}
	f.queue.items.Items = []wire.TransferItem{{ID: "i", Error: payload}}
	short := func(where, text string) {
		t.Helper()
		if len(text) > 5000 || !strings.Contains(text, "begin xxx") || !strings.Contains(text, "xxx [redacted] end") {
			t.Errorf("%s: %d bytes: %.100s", where, len(text), text)
		}
	}
	for _, request := range []string{
		"GET /v1/connections/c_1/files", "POST /v1/connections/c_1/check",
		"GET /v1/transfers", "GET /v1/transfers/t_1", "GET /v1/transfers/t_1/items",
	} {
		method, path, _ := strings.Cut(request, " ")
		short(request, f.do(method, path, "", nil).Body.String())
	}
	f.err = wire.Errorf(wire.CodeRemoteError, "%s", long)
	short("an error", wantError(t, f.do(http.MethodPost, "/v1/connections/c_1/check", "", nil), wire.CodeRemoteError).Message)

	r, _ := f.listen(t, "")
	r.next(t)
	f.queue.changed(f.queue.transfer)
	short("an event", r.next(t).data)
}

// message is one event as a client reads it.
type message struct{ id, event, data string }

// reader reads an event stream like a browser does.
type reader struct {
	*bufio.Reader
	comments int
}

// next returns the next message. A comment is counted and skipped.
func (r *reader) next(t *testing.T) message {
	t.Helper()
	var m message
	seen := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream has ended: %v", err)
		}
		switch name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":"); {
		case line == "\n" && seen:
			return m
		case line == "\n":
		case name == "":
			r.comments++
		case name == "id":
			m.id, seen = strings.TrimPrefix(value, " "), true
		case name == "event":
			m.event, seen = strings.TrimPrefix(value, " "), true
		case name == "data":
			m.data, seen = m.data+strings.TrimPrefix(value, " "), true
		default:
			t.Fatalf("unknown line %q", line)
		}
	}
}

// listen opens an event stream on a new connection.
func (f *fixture) listen(t *testing.T, lastID string) (*reader, net.Conn) {
	t.Helper()
	return f.listenAs(t, token, lastID)
}

func (f *fixture) listenAs(t *testing.T, user, lastID string) (*reader, net.Conn) {
	t.Helper()
	request := "GET /v1/events" + headers + "Authorization: Bearer " + user + "\r\n"
	if lastID != "" {
		request += "Last-Event-ID: " + lastID + "\r\n"
	}
	conn := f.send(t, request+"\r\n")
	conn.SetReadDeadline(time.Now().Add(48 * time.Hour))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if media := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || media != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("got %s, %v", resp.Status, resp.Header)
	}
	return &reader{Reader: bufio.NewReader(resp.Body)}, conn
}

func TestEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		f.queue.changed(wire.Transfer{ID: "t_0"}) // before anybody listens
		r, _ := f.listen(t, "")
		start := r.next(t)
		if start.id == "" || start.event != "" || start.data != "" {
			t.Errorf("the first message is %+v, want only an id", start)
		}

		f.queue.changed(secretive())
		m := r.next(t)
		var got wire.Transfer
		if err := json.Unmarshal([]byte(m.data), &got); err != nil || m.event != wire.EventTransfer || got.ID != "t_1" || got.Reason.Message != "reason [redacted]" {
			t.Errorf("got %+v, %v", m, err)
		}
		if strings.Contains(m.data, password) {
			t.Errorf("the password is in an event: %s", m.data)
		}
		f.queue.removed("t_1")
		if m := r.next(t); m.event != wire.EventRemoved || m.data != `{"id":"t_1"}` {
			t.Errorf("got %+v", m)
		}

		// Nothing happens for a day. That is longer than every time limit.
		begin := time.Now()
		time.AfterFunc(24*time.Hour, func() { f.queue.changed(wire.Transfer{ID: "t_2"}) })
		if m := r.next(t); m.event != wire.EventTransfer || !strings.Contains(m.data, `"id":"t_2"`) {
			t.Errorf("got %+v", m)
		}
		if took := time.Since(begin); took != 24*time.Hour {
			t.Errorf("the event came after %v", took)
		}
		if want := 24 * 60 * 4; r.comments < want-1 || r.comments > want {
			t.Errorf("%d heartbeats in a day, want %d", r.comments, want)
		}
	})
}

// An open page always has a stream, which keeps its session alive and ends with it.
func TestEventsOfASession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		ticket := f.ticket(t).Ticket
		listening, closed := answer[wire.Session](t, f.exchange(ticket), http.StatusCreated).Token, f.session(t)
		open := func(user string) (conn net.Conn, ended <-chan error) {
			r, conn := f.listenAs(t, user, "")
			end := make(chan error, 1)
			go func() {
				_, err := io.Copy(io.Discard, r)
				end <- err
			}()
			return conn, end
		}
		_, ended := open(listening)
		conn, _ := open(closed)
		time.Sleep(3 * time.Hour)
		select {
		case err := <-ended:
			t.Errorf("the stream has ended: %v", err)
		default:
		}
		conn.Close()
		time.Sleep(sessionIdle)
		if w := f.do(http.MethodGet, "/v1/engine", "", as(listening)); w.Code != http.StatusOK {
			t.Errorf("a session with a stream has ended: %d %s", w.Code, w.Body)
		}
		wantError(t, f.do(http.MethodGet, "/v1/events", "", as(closed)), wire.CodeUnauthorized)

		wantError(t, f.exchange(ticket), wire.CodeUnauthorized) // the second use
		if err := <-ended; err != nil {
			t.Errorf("the stream was cut off: %v", err)
		}
		wantError(t, f.do(http.MethodGet, "/v1/events", "", as(listening)), wire.CodeUnauthorized)
	})
}

func TestEventsAfterABreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		first, conn := f.listen(t, "")
		position := first.next(t).id
		conn.Close()

		// The first two are out of date by the time the client comes back.
		f.queue.changed(wire.Transfer{ID: "t_1", State: wire.TransferActive})
		f.queue.changed(wire.Transfer{ID: "t_2"})
		f.queue.changed(wire.Transfer{ID: "t_1", State: wire.TransferFinished})
		f.queue.removed("t_2")
		again, _ := f.listen(t, position)
		one, two := again.next(t), again.next(t)
		if !strings.Contains(one.data, `"state":"finished"`) || two.event != wire.EventRemoved {
			t.Errorf("got %+v and %+v", one, two)
		}
		// In the middle of the two.
		middle, _ := f.listen(t, one.id)
		if m := middle.next(t); m != two {
			t.Errorf("got %+v, want %+v", m, two)
		}
		// Whoever has everything gets only what is new.
		all, _ := f.listen(t, two.id)
		f.queue.changed(wire.Transfer{ID: "t_3"})
		if m := all.next(t); !strings.Contains(m.data, "t_3") {
			t.Errorf("got %+v", m)
		}
	})
}

func TestResync(t *testing.T) {
	// The arguments are the part that all ids of this engine share, and the first id that
	// was given out.
	for name, id := range map[string]func(run, first string) string{
		"another engine":  func(string, string) string { return "ABCDEFGH-1" },
		"only a number":   func(string, string) string { return "1" },
		"not a number":    func(run, _ string) string { return run + "-x" },
		"from the future": func(run, _ string) string { return run + "-999999" },
		"no longer known": func(_, first string) string { return first },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture()
				r, _ := f.listen(t, "")
				first := r.next(t).id
				for i := range maxEvents + 1 {
					f.queue.changed(wire.Transfer{ID: fmt.Sprint("t_", i)})
				}
				run, _, _ := strings.Cut(first, "-")
				r, _ = f.listen(t, id(run, first))
				if m := r.next(t); m.event != wire.EventResync || m.data != "" || m.id != fmt.Sprint(run, "-", maxEvents+1) {
					t.Errorf("got %+v", m)
				}
				f.queue.changed(wire.Transfer{ID: "t_new"}) // later events follow
				if m := r.next(t); m.event != wire.EventTransfer || !strings.Contains(m.data, "t_new") {
					t.Errorf("after resync: got %+v", m)
				}
			})
		})
	}
}

// A client that never reads must not hold a connection, and what it misses must not pile up.
func TestEventsThatNobodyReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		r, conn := f.listen(t, "")
		r.next(t)
		for range 100 {
			f.queue.changed(wire.Transfer{ID: "t_1"})
			time.Sleep(time.Second)
		}
		if n, err := io.Copy(io.Discard, conn); err != nil || n > 1000 {
			t.Errorf("%d bytes were waiting, %v", n, err)
		}
	})
}

// A slow client skips steps, but it gets the newest state of every transfer.
func TestEventsForASlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		r, _ := f.listen(t, "")
		r.next(t)
		for i := range 1000 {
			f.queue.changed(wire.Transfer{ID: "t_1", Speed: int64(i)})
			f.queue.changed(wire.Transfer{ID: "t_2", Speed: int64(i)})
		}
		read := 0
		for newest := map[string]bool{}; len(newest) < 2; read++ {
			var got wire.Transfer
			if err := json.Unmarshal([]byte(r.next(t).data), &got); err != nil {
				t.Fatal(err)
			}
			if got.Speed == 999 {
				newest[got.ID] = true
			}
		}
		if read > 10 {
			t.Errorf("read %d events", read)
		}
	})
}

func TestStoppingEngineHasNoEvents(t *testing.T) {
	f := newFixture()
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(wire.Errorf(wire.CodeEngineStopping, "the engine is stopping"))
	w := f.do(http.MethodGet, "/v1/events", "", func(r *http.Request) { *r = *r.WithContext(ctx) })
	wantError(t, w, wire.CodeEngineStopping)
}

func (q *fakeQueue) Restore(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("restore", id)
}

func (q *fakeQueue) Trash(_ context.Context, connection, cursor string) (wire.Trash, error) {
	_, err := q.note("trash", connection, cursor)
	return q.trash, err
}

func (q *fakeQueue) RestoreTrash(_ context.Context, ids []string) (wire.Transfer, error) {
	return q.note("restore trash", ids)
}

func TestTrashRoutes(t *testing.T) {
	f := newFixture()
	next := "x+1"
	f.queue.trash = wire.Trash{Entries: []wire.TrashEntry{{ID: "e_1", Connection: "c_1", Path: "a.txt", Place: "bin/a.txt", Restoring: true}}, Next: &next}
	page := answer[wire.Trash](t, f.do(http.MethodGet, "/v1/trash?connection=c_1&cursor=x%2B0", "", nil), http.StatusOK)
	if f.queue.call != "trash c_1 x+0" || len(page.Entries) != 1 || page.Entries[0].Place != "bin/a.txt" || !page.Entries[0].Restoring || page.Next == nil || *page.Next != next {
		t.Errorf("got %+v after the call %q", page, f.queue.call)
	}
	f.queue.err = wire.Errorf(wire.CodeNotFound, "no such connection")
	wantError(t, f.do(http.MethodGet, "/v1/trash?connection=c_2", "", nil), wire.CodeNotFound)

	f = newFixture()
	f.queue.transfer.ID = "t_2"
	back := answer[wire.Transfer](t, f.do(http.MethodPost, "/v1/trash/restore", `{"ids":["e_1","e_2"]}`, nil), http.StatusCreated)
	if back.ID != "t_2" || f.queue.call != "restore trash [e_1 e_2]" {
		t.Errorf("got %+v after the call %q", back, f.queue.call)
	}
	f.queue.err = &wire.Error{Code: wire.CodeInUse, Message: "on its way", Details: &wire.Details{Transfer: "t_3"}}
	if e := wantError(t, f.do(http.MethodPost, "/v1/trash/restore", `{"ids":["e_1"]}`, nil), wire.CodeInUse); e.Details == nil || e.Details.Transfer != "t_3" {
		t.Errorf("the answer does not name the other transfer: %+v", e)
	}

	// Without ids, a client could believe that everything comes back.
	f = newFixture()
	for _, body := range []string{`{}`, `{"ids":[]}`, `{"ids":["e_1"],"to":"x"}`, `{"id":"e_1"}`} {
		wantError(t, f.do(http.MethodPost, "/v1/trash/restore", body, nil), wire.CodeBadRequest)
	}
	if f.queue.call != "" {
		t.Errorf("the queue was called: %s", f.queue.call)
	}
}

func TestNewFolderRoute(t *testing.T) {
	f := newFixture()
	entry := answer[wire.Entry](t, f.do(http.MethodPost, "/v1/connections/c_1/folders", `{"path":"docs/new","parents":true}`, nil), http.StatusCreated)
	if entry.Name != "of c_1" || entry.Path != "docs/new" || !f.folder.Parents {
		t.Errorf("got %+v for %+v", entry, f.folder)
	}
	f.err = wire.Errorf(wire.CodeExists, "it exists")
	wantError(t, f.do(http.MethodPost, "/v1/connections/c_1/folders", `{"path":"docs"}`, nil), wire.CodeExists)
	f = newFixture()
	wantError(t, f.do(http.MethodPost, "/v1/connections/c_1/folders", `{"path":"docs","mode":"0700"}`, nil), wire.CodeBadRequest)
	if f.folder.Path != "" {
		t.Errorf("the backend was called with %+v", f.folder)
	}
}

// Everything that a move or a delete needs gets through.
func TestDecodeMove(t *testing.T) {
	f := newFixture()
	body := `{"operation":"move","sources":[{"connection":"c_1","path":"a.txt","kind":"file","size":3,"mtime":"2026-12-23T10:00:00Z"}],
		"target":{"connection":"c_1","path":""},"target_has":"b.txt","name":"c.txt","on_conflict":"fail"}`
	if w := f.do(http.MethodPost, "/v1/transfers", body, nil); w.Code != http.StatusCreated {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	n := f.queue.created
	if n.Operation != wire.OperationMove || n.Target == nil || n.TargetHas != "b.txt" || n.Name != "c.txt" || n.OnConflict != wire.Fail || len(n.Sources) != 1 {
		t.Fatalf("decoded %+v", n)
	}
	if s := n.Sources[0]; s.Kind != wire.File || s.Size == nil || *s.Size != 3 || s.MTime == nil || s.MTime.Hour() != 10 {
		t.Errorf("decoded the source %+v", s)
	}
	// A misspelled field must not turn a careful move into a careless one.
	for _, body := range []string{
		`{"operation":"delete","sources":[{"connection":"c_1","path":"a","mtimes":"2026-12-23T10:00:00Z"}]}`,
		`{"operation":"delete","sources":[{"connection":"c_1","path":"a"}],"for_good":true}`,
	} {
		f := newFixture()
		wantError(t, f.do(http.MethodPost, "/v1/transfers", body, nil), wire.CodeBadRequest)
		if f.queue.call != "" {
			t.Errorf("the queue was called: %s", f.queue.call)
		}
	}
}
