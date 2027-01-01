package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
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
	which    wire.TrashFilter // by the last Trash
	erase    wire.EraseTrash
	forget   wire.ForgetTrash
	created  wire.NewTransfer
	transfer wire.Transfer
	items    wire.TransferItems
	err      error
	changed  func(wire.Transfer)
	removed  func(string)
	limit    int64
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
func (q *fakeQueue) Parts(_ context.Context, run string) ([]wire.Transfer, error) {
	t, err := q.note("parts", run)
	return []wire.Transfer{t}, err
}
func (q *fakeQueue) Items(_ context.Context, id string, state wire.ItemState, cursor string) (wire.TransferItems, error) {
	_, err := q.note("items", id, state, cursor)
	return q.items, err
}
func (q *fakeQueue) Chosen(_ context.Context, id, cursor string) (wire.TransferItems, error) {
	_, err := q.note("chosen", id, cursor)
	return q.items, err
}
func (q *fakeQueue) Pause(_ context.Context, id string) (wire.Transfer, error) {
	return q.note("pause", id)
}
func (q *fakeQueue) SetSpeed(_ context.Context, id string, limit int64) (wire.Transfer, error) {
	q.limit = limit
	return q.note("speed", id)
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
		{"GET /v1/transfers/t_1/items?chosen=true&cursor=x%2B1", "", http.StatusOK, "chosen t_1 x+1"},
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
	for _, query := range []string{"chosen=1", "chosen=", "chosen=true&state=done"} {
		if e := wantError(t, f.do(http.MethodGet, "/v1/transfers/t_1/items?"+query, "", nil), wire.CodeBadRequest); e.Details == nil || e.Details.Field != "chosen" {
			t.Errorf("%s: %+v", query, e)
		}
	}
	// A field that would change the meaning must not be ignored.
	wantError(t, f.do(http.MethodPost, "/v1/transfers", `{"sources":[],"target":{},"move":true}`, nil), wire.CodeBadRequest)
	if f.queue.call != "" {
		t.Errorf("the queue was called: %s", f.queue.call)
	}
}

// secretive returns a transfer in which a server's text repeats the password.
func secretive() wire.Transfer {
	return wire.Transfer{ID: "t_1", State: wire.TransferWaiting,
		Warnings: []string{"warning " + password}, Notes: []string{"note " + password},
		Reason: &wire.ErrorPayload{Code: wire.CodeTrustRequired, Message: "reason " + password,
			Details: &wire.Details{Challenge: &wire.Challenge{ID: "ch"}, Asked: "was it " + password}}}
}

func TestSecretsInTransfers(t *testing.T) {
	f := newFixture()
	f.queue.transfer = secretive()
	f.queue.items.Items = []wire.TransferItem{{ID: "i", Error: &wire.ErrorPayload{Message: "item " + password}}, {ID: "j"}}
	for path, want := range map[string]string{
		"/v1/transfers":                       "warning [redacted]",
		"/v1/transfers/t_1":                   "reason [redacted]",
		"/v1/transfers/t_1?":                  "note [redacted]", // which was a warning before
		"/v1/transfers/t_1/items":             "item [redacted]",
		"/v1/transfers/t_1/items?chosen=true": "item [redacted]",
	} {
		w := f.do(http.MethodGet, path, "", nil)
		if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, password) || !strings.Contains(body, want) {
			t.Errorf("%s: got %d %s, want %q in it", path, w.Code, body, want)
		}
	}
	if w := f.do(http.MethodGet, "/v1/transfers/t_1", "", nil); !strings.Contains(w.Body.String(), `"challenge":{"id":"ch"`) || !strings.Contains(w.Body.String(), `"asked":"was it [redacted]"`) {
		t.Errorf("the challenge or the question is missing: %s", w.Body)
	}
	if !strings.Contains(f.queue.transfer.Reason.Message, password) || !strings.Contains(f.queue.transfer.Reason.Details.Asked, password) || !strings.Contains(f.queue.transfer.Warnings[0], password) {
		t.Error("the values of the queue were changed")
	}
}

// A client tells a move to another connection from all other transfers by its originals, and an original by the target
// that its item does not have.
func TestOriginalsInAnswers(t *testing.T) {
	f := newFixture()
	place, there := wire.Location{Connection: "c_1", Path: "bin/a"}, wire.Location{Connection: "c_2", Path: "archive/a"}
	f.queue.transfer = wire.Transfer{ID: "t_1", Operation: wire.OperationMove, Originals: &wire.Originals{Total: 3, Done: 1, Failed: 1, Bytes: 4096}}
	f.queue.items.Items = []wire.TransferItem{{ID: "i", State: wire.ItemFailed, Trashed: &place, Error: &wire.ErrorPayload{Code: wire.CodeChanged, Message: "seen " + password}}}
	f.queue.trash = wire.Trash{Entries: []wire.TrashEntry{{ID: "e_1", MovedTo: &there, Problem: &wire.ErrorPayload{Code: wire.CodeChanged, Message: "in it: " + password}}, {ID: "e_2"}}}
	for path, wanted := range map[string][]string{
		"/v1/transfers":            {`"originals":{"total":3,"done":1,"failed":1,"unclear":0,"bytes":4096}`},
		"/v1/transfers/t_1":        {`"originals":{"total":3,"done":1,"failed":1,"unclear":0,"bytes":4096}`},
		"/v1/transfers/t_1/items":  {`"target":null`, `"trashed":{"connection":"c_1","path":"bin/a"}`, `"code":"changed","message":"seen [redacted]"`},
		"/v1/trash?transfer=t_1":   {`"moved_to":{"connection":"c_2","path":"archive/a"}`, `"moved_to":null`, `"code":"changed","message":"in it: [redacted]"`},
		"/v1/trash?connection=c_1": {`"moved_to":{"connection":"c_2","path":"archive/a"}`},
	} {
		w := f.do(http.MethodGet, path, "", nil)
		for _, want := range wanted {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s has no %s: %s", path, want, w.Body)
			}
		}
	}
	f.queue.transfer.Originals = nil
	if w := f.do(http.MethodGet, "/v1/transfers/t_1", "", nil); !strings.Contains(w.Body.String(), `"originals":null`) {
		t.Errorf("another transfer: %s", w.Body)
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
		if want := 24*60*4 + 4; r.comments < want-1 || r.comments > want {
			t.Errorf("%d heartbeats in a day, want %d, with the four right after the event", r.comments, want)
		}
	})
}

// WebKit on Linux gives the end of an event to the page only when something else comes.
func TestAfterAnEventComesASign(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		r, _ := f.listen(t, "")
		r.next(t)
		f.queue.changed(wire.Transfer{ID: "t_1"})
		r.next(t)
		begin := time.Now()
		for _, want := range []time.Duration{afterEvent, 5 * afterEvent, 21 * afterEvent, 85 * afterEvent, heartbeat} { // four, and then silence
			line, err := r.ReadString('\n')
			if took := time.Since(begin); err != nil || line != ":\n" || took != want {
				t.Errorf("got %q, %v after %v, want a comment in %v", line, err, took, want)
			}
			r.ReadString('\n')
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
				// WebKit needs another write to see the request to reload, even when the stream is quiet.
				begin := time.Now()
				if line, err := r.ReadString('\n'); err != nil || line != ":\n" || time.Since(begin) != afterEvent {
					t.Errorf("after resync: got %q, %v after %v, want a comment in %v", line, err, time.Since(begin), afterEvent)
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

func (q *fakeQueue) Trash(_ context.Context, which wire.TrashFilter, cursor string) (wire.Trash, error) {
	q.which = which
	connection := "all"
	if which.Connection != nil {
		connection = *which.Connection
	}
	_, err := q.note("trash", connection, cursor)
	return q.trash, err
}

func (q *fakeQueue) RestoreTrash(_ context.Context, ids []string) (wire.Transfer, error) {
	return q.note("restore trash", ids)
}

func (q *fakeQueue) EraseTrash(_ context.Context, e wire.EraseTrash) (wire.Transfer, error) {
	q.erase = e
	return q.note("erase")
}

func (q *fakeQueue) ForgetEntries(_ context.Context, f wire.ForgetTrash) (wire.ForgottenTrash, error) {
	q.forget = f
	_, err := q.note("forget")
	return wire.ForgottenTrash{Removed: 7, Entries: q.trash.Entries}, err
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

// What an erase takes, nobody can bring back. So nothing in the request may be left to a guess.
func TestEraseRoutes(t *testing.T) {
	for _, page := range []bool{false, true} {
		f, user := newFixture(), token
		if page {
			user = f.session(t)
		}
		f.queue.transfer.ID = "t_2"
		send := func(path, body string) *httptest.ResponseRecorder { return f.do(http.MethodPost, path, body, as(user)) }
		made := answer[wire.Transfer](t, send("/v1/trash/erase", `{"ids":["e_1","e_2"]}`), http.StatusCreated)
		if made.ID != "t_2" || made.Sources == nil || f.queue.call != "erase" || !slices.Equal(f.queue.erase.IDs, []string{"e_1", "e_2"}) || f.queue.erase.All != nil {
			t.Errorf("got %+v after %+v", made, f.queue.erase)
		}
		answer[wire.Transfer](t, send("/v1/trash/erase", `{"all":{"connection":"c_1","before":"2026-12-23T10:00:00+03:00","seen":"9-5"}}`), http.StatusCreated)
		if all := f.queue.erase.All; all == nil || all.Connection == nil || *all.Connection != "c_1" || all.Before == nil || all.Before.UTC().Hour() != 7 || all.Seen != "9-5" || all.Replaced != nil || f.queue.erase.IDs != nil {
			t.Errorf("sent %+v", f.queue.erase)
		}
		for text, replaced := range map[string]bool{"true": true, "false": false} {
			answer[wire.Transfer](t, send("/v1/trash/erase", `{"all":{"replaced":`+text+`,"seen":"9-5"}}`), http.StatusCreated)
			if all := f.queue.erase.All; all == nil || all.Replaced == nil || *all.Replaced != replaced {
				t.Errorf("replaced is %s: sent %+v", text, all)
			}
		}
		answer[wire.Transfer](t, send("/v1/trash/erase", `{"all":{"seen":"9-5"}}`), http.StatusCreated)
		if all := f.queue.erase.All; all.TrashFilter != (wire.TrashFilter{}) {
			t.Errorf("everything: sent %+v", all)
		}
		answer[wire.Transfer](t, send("/v1/trash/erase", `{"all":{"transfer":"t_7","seen":"9-5"}}`), http.StatusCreated)
		if all := f.queue.erase.All; all.Transfer == nil || *all.Transfer != "t_7" || all.Connection != nil || all.Seen != "9-5" {
			t.Errorf("what one transfer has put there: sent %+v", all)
		}

		answer[wire.Transfer](t, send("/v1/trash/erase", `{"ids":["e_1","e_2"],"holds":{"e_1":3},"marks":{"e_2":"x"}}`), http.StatusCreated)
		if e := f.queue.erase; len(e.IDs) != 2 || len(e.Holds) != 1 || e.Holds["e_1"] != 3 || len(e.Marks) != 1 || e.Marks["e_2"] != "x" {
			t.Errorf("sent %+v", e)
		}

		for body, connection := range map[string]string{`{"missing":true}`: "", `{"missing":true,"connection":"c_1"}`: "c_1"} {
			if w := send("/v1/trash/forget", body); w.Code != http.StatusOK || w.Body.String() != `{"removed":7,"entries":[]}` {
				t.Errorf("%s: got %d %s", body, w.Code, w.Body)
			}
			if got := f.queue.forget; !got.Missing || got.IDs != nil || (got.Connection != nil) != (connection != "") || got.Connection != nil && *got.Connection != connection {
				t.Errorf("%s: sent %+v", body, got)
			}
		}
		send("/v1/trash/forget", `{"ids":["e_1"]}`)
		if got := f.queue.forget; got.Missing || !slices.Equal(got.IDs, []string{"e_1"}) {
			t.Errorf("sent %+v", got)
		}
	}

	f := newFixture()
	f.queue.err = &wire.Error{Code: wire.CodeInUse, Message: "another transfer works with it", Details: &wire.Details{Transfer: "t_3"}}
	for path, body := range map[string]string{"/v1/trash/erase": `{"ids":["e_1"]}`, "/v1/trash/forget": `{"missing":true}`} {
		if e := wantError(t, f.do(http.MethodPost, path, body, nil), wire.CodeInUse); e.Details == nil || e.Details.Transfer != "t_3" {
			t.Errorf("%s: the answer does not name the other transfer: %+v", path, e)
		}
	}

	f = newFixture()
	for _, test := range []struct{ path, body, field string }{
		{"erase", `{}`, ""},
		{"erase", `{"ids":[]}`, "ids"},
		{"erase", `{"ids":["e_1"],"all":{"seen":"9-5"}}`, ""},
		{"erase", `{"ids":[],"all":{"seen":"9-5"}}`, ""},
		// What a script sends for a variable that it has not set.
		{"erase", `{"ids":null,"all":null}`, "ids"},
		{"erase", `{"ids":null,"all":{"seen":"9-5"}}`, "ids"},
		{"erase", `{"ids":["e_1"],"all":null}`, "all"},
		{"erase", `{"ids":["e_1",null]}`, "ids"},
		{"erase", `{"all":{"connection":null,"seen":"9-5"}}`, "connection"},
		{"erase", `{"all":{"seen":"9-5","connection":"c_1","before":null}}`, "before"},
		{"erase", `{"all":{"seen":null}}`, "seen"},
		{"erase", `null`, ""},
		{"erase", `{"all":true}`, ""},
		{"erase", `{"all":{}}`, "seen"},
		{"erase", `{"all":{"connection":"c_1"}}`, "seen"},
		{"erase", `{"all":{"connection":"","seen":"9-5"}}`, "connection"},
		{"erase", `{"all":{"connection":"c_1","before":"yesterday","seen":"9-5"}}`, ""},
		{"erase", `{"all":{"connection":"c_1","before":"","seen":"9-5"}}`, ""},
		{"erase", `{"all":{"seen":"9-5","kind":"file"}}`, ""}, // a filter that is not known would make it more
		{"erase", `{"all":{"seen":"9-5","replaced":null}}`, "replaced"},
		{"erase", `{"all":{"seen":"9-5","replaced":"true"}}`, ""},
		{"erase", `{"all":{"seen":"9-5","replaced":1}}`, ""},
		{"erase", `{"all":{"seen":"9-5","Replaced":true}}`, ""},
		{"erase", `{"all":{"seen":"9-5"},"replaced":true}`, ""},
		{"erase", `{"all":{"seen":"9-5","transfer":""}}`, "transfer"},
		{"erase", `{"all":{"seen":"9-5","transfer":null}}`, "transfer"},
		{"erase", `{"all":{"seen":"9-5","Transfer":"t_1"}}`, ""},
		{"erase", `{"all":{"seen":"9-5"},"transfer":"t_1"}`, ""},
		{"erase", `{"ids":["e_1"],"transfer":"t_1"}`, ""},
		{"erase", `{"ids":["e_1"],"replaced":true}`, ""},
		{"erase", `{"all":{"seen":"9-5","Connection":"c_1"}}`, ""},
		{"erase", `{"all":{"seen":"9-5"},"connection":"c_1"}`, ""},
		{"erase", `{"ids":["e_1"],"path":"a"}`, ""},
		{"forget", `{}`, ""},
		{"forget", `{"ids":[]}`, "ids"},
		{"forget", `{"missing":false}`, ""},
		{"forget", `{"missing":null,"ids":["e_1"]}`, "missing"},
		{"forget", `{"missing":true,"ids":null}`, "ids"},
		{"forget", `{"missing":true,"connection":null}`, "connection"},
		{"forget", `{"ids":["e_1"],"missing":true}`, ""},
		{"forget", `{"ids":["e_1"],"connection":"c_1"}`, "connection"},
		{"forget", `{"missing":true,"connection":""}`, "connection"},
		{"forget", `{"missing":true,"before":"2026-12-23T10:00:00Z"}`, ""},
		{"forget", `{"missing":true,"transfer":"t_1"}`, ""},
	} {
		e := wantError(t, f.do(http.MethodPost, "/v1/trash/"+test.path, test.body, nil), wire.CodeBadRequest)
		if test.field != "" && (e.Details == nil || e.Details.Field != test.field) {
			t.Errorf("%s %s: got %+v, want the field %s", test.path, test.body, e, test.field)
		}
	}
	for _, path := range []string{"erase", "forget"} {
		wantError(t, f.do(http.MethodPost, "/v1/trash/"+path, "", nil), wire.CodeBadRequest)
		wantError(t, f.do(http.MethodPost, "/v1/trash/"+path+"?connection=c_1", `{"missing":true}`, nil), wire.CodeBadRequest)
	}
	if f.queue.call != "" {
		t.Errorf("the queue was called: %s", f.queue.call)
	}
}

func TestFilterOfTheTrash(t *testing.T) {
	f := newFixture()
	totals := wire.TrashTotals{Things: 3, Replaced: 2, Bytes: 2048, Unsized: 1, Left: 4, Holds: 5, Seen: "9-3"}
	problem := &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: "cannot open " + password}
	f.queue.trash = wire.Trash{Entries: []wire.TrashEntry{{ID: "e_1", Problem: problem}, {ID: "e_2", Replaced: true}}, Totals: &totals}
	w := f.do(http.MethodGet, "/v1/trash?before=2026-12-23T10:00:00.5%2B03:00", "", nil)
	page := answer[wire.Trash](t, w, http.StatusOK)
	if before := f.queue.which.Before; before == nil || !before.Equal(time.Date(2026, 12, 23, 7, 0, 0, 5e8, time.UTC)) || f.queue.which.Connection != nil {
		t.Errorf("asked for %+v", f.queue.which)
	}
	if page.Totals == nil || *page.Totals != totals {
		t.Errorf("got the totals %+v", page.Totals)
	}
	if page.Entries[0].Replaced || !page.Entries[1].Replaced {
		t.Errorf("got the entries %+v", page.Entries)
	}
	// The text of a problem can repeat what a server has said.
	if page.Entries[0].Problem == nil || page.Entries[0].Problem.Message != "cannot open [redacted]" || strings.Contains(w.Body.String(), password) || page.Entries[1].Problem != nil {
		t.Errorf("got %s", w.Body)
	}
	w = f.do(http.MethodPost, "/v1/trash/forget", `{"missing":true}`, nil)
	if got := answer[wire.ForgottenTrash](t, w, http.StatusOK); len(got.Entries) != 2 || got.Entries[0].Problem.Message != "cannot open [redacted]" || strings.Contains(w.Body.String(), password) {
		t.Errorf("forget says %s", w.Body)
	}
	if problem.Message != "cannot open "+password {
		t.Error("the entry of the queue was changed")
	}

	for query, replaced := range map[string]bool{"replaced=true": true, "connection=c_1&replaced=false&cursor=x": false} {
		answer[wire.Trash](t, f.do(http.MethodGet, "/v1/trash?"+query, "", nil), http.StatusOK)
		if which := f.queue.which; which.Replaced == nil || *which.Replaced != replaced || which.Before != nil {
			t.Errorf("%s: asked for %+v", query, which)
		}
	}
	answer[wire.Trash](t, f.do(http.MethodGet, "/v1/trash?transfer=t_7&cursor=x", "", nil), http.StatusOK)
	if which := f.queue.which; which.Transfer == nil || *which.Transfer != "t_7" || which.Connection != nil || which.Replaced != nil {
		t.Errorf("of one transfer: asked for %+v", which)
	}
	f.do(http.MethodGet, "/v1/trash", "", nil)
	if f.queue.which != (wire.TrashFilter{}) {
		t.Errorf("without a filter: asked for %+v", f.queue.which)
	}
	f = newFixture()
	for query, field := range map[string]string{
		"connection=": "connection", "transfer=": "transfer", "transfer=t_1&transfer=t_2": "transfer", "Transfer=t_1": "Transfer", "before=": "before", "before=30d": "before", "before=2026-12-23": "before",
		"before=2026-12-23T10:00:00+03:00": "before", // a plus sign means a space here
		"Before=2026-12-23T10:00:00Z":      "Before",
		"replaced=":                        "replaced", "replaced=1": "replaced", "replaced=True": "replaced", "replaced=no": "replaced", "replaced=true&replaced=false": "replaced", "Replaced=true": "Replaced",
	} {
		if e := wantError(t, f.do(http.MethodGet, "/v1/trash?"+query, "", nil), wire.CodeBadRequest); e.Details == nil || e.Details.Field != field {
			t.Errorf("%s: got %+v", query, e)
		}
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

func TestNewFileRoute(t *testing.T) {
	f := newFixture()
	entry := answer[wire.Entry](t, f.do(http.MethodPost, "/v1/connections/c_1/files", `{"path":"docs/new"}`, nil), http.StatusCreated)
	if entry.Name != "of c_1" || entry.Path != "docs/new" || f.file.Path != "docs/new" {
		t.Errorf("got %+v for %+v", entry, f.file)
	}
	f.err = wire.Errorf(wire.CodeExists, "it exists")
	wantError(t, f.do(http.MethodPost, "/v1/connections/c_1/files", `{"path":"docs"}`, nil), wire.CodeExists)
	f = newFixture()
	wantError(t, f.do(http.MethodPost, "/v1/connections/c_1/files", `{"path":"docs","content":"x"}`, nil), wire.CodeBadRequest)
	if f.file.Path != "" {
		t.Errorf("the backend was called with %+v", f.file)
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

// Only the queue knows which rules there are for names that exist, so the API passes on every word.
func TestRuleForNamesThatExist(t *testing.T) {
	f := newFixture()
	f.queue.transfer = wire.Transfer{ID: "t_1", OnConflict: wire.Update, Files: wire.FileCounts{Total: 12, Done: 12, Replaced: 3, Unchanged: 9988}}
	for _, rule := range []string{wire.Replace, wire.Update, "something else"} {
		body := `{"sources":[{"connection":"local","path":"a"}],"target":{"connection":"c_1","path":""},"on_conflict":"` + rule + `"}`
		made := answer[wire.Transfer](t, f.do(http.MethodPost, "/v1/transfers", body, nil), http.StatusCreated)
		if f.queue.created.OnConflict != rule || made.OnConflict != wire.Update || made.Files != f.queue.transfer.Files {
			t.Errorf("%s: sent %+v, got %+v", rule, f.queue.created, made)
		}
	}
}
