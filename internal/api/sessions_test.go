package api

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// as replaces the token of a request, or removes it.
func as(token string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Del("Authorization")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
	}
}

func answer[T any](t *testing.T, w *httptest.ResponseRecorder, status int) (v T) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != status {
		t.Fatalf("got %d %s, want %d", w.Code, w.Body, status)
	}
	return v
}

func (f *fixture) ticket(t *testing.T) wire.Ticket {
	t.Helper()
	return answer[wire.Ticket](t, f.do(http.MethodPost, "/v1/ui/tickets", "", nil), http.StatusCreated)
}

// exchange sends a ticket as a page does: without a token.
func (f *fixture) exchange(ticket string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(wire.NewSession{Ticket: ticket})
	return f.do(http.MethodPost, "/v1/ui/session", string(body), func(r *http.Request) {
		as("")(r)
		r.Header.Set("Origin", "http://"+address)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	})
}

// hello asks for a proof as a page does: without a token, at the address that the browser shows.
func (f *fixture) hello(client, nonce, host string) *httptest.ResponseRecorder {
	return f.do(http.MethodGet, "/v1/hello?client="+client+"&nonce="+nonce, "", func(r *http.Request) {
		as("")(r)
		r.Host = host
	})
}

func (f *fixture) session(t *testing.T) string {
	t.Helper()
	return answer[wire.Session](t, f.exchange(f.ticket(t).Ticket), http.StatusCreated).Token
}

// warnings returns what GET /v1/engine shows, without the one of the fake backend.
func (f *fixture) warnings(t *testing.T) []string {
	t.Helper()
	return answer[wire.Engine](t, f.do(http.MethodGet, "/v1/engine", "", nil), http.StatusOK).Warnings[1:]
}

func (f *fixture) used(t *testing.T, id string) bool {
	t.Helper()
	got := answer[wire.Ticket](t, f.do(http.MethodGet, "/v1/ui/tickets/"+id, "", nil), http.StatusOK)
	if got.ID != id || got.Ticket != "" {
		t.Errorf("the state of a ticket is %+v", got)
	}
	return got.Used
}

func TestSignIn(t *testing.T) {
	f := newFixture()
	ticket := f.ticket(t)
	if len(ticket.Ticket) < 26 || strings.Contains(ticket.ID, ticket.Ticket) || f.used(t, ticket.ID) {
		t.Errorf("the new ticket is %+v", ticket)
	}
	session := answer[wire.Session](t, f.exchange(ticket.Ticket), http.StatusCreated).Token
	if !f.used(t, ticket.ID) {
		t.Error("the ticket does not count as used")
	}
	if len(session) < 40 || strings.Contains(session, ticket.Ticket) {
		t.Errorf("the token is %q", session)
	}
	if w := f.do(http.MethodDelete, "/v1/connections/c_1", "", as(session)); w.Code != http.StatusNoContent {
		t.Errorf("a request of the session: %d %s", w.Code, w.Body)
	}
	if other := f.session(t); other == session {
		t.Error("two sessions have the same token")
	}
	if w := f.do(http.MethodGet, "/v1/engine", "", as(session)); w.Code != http.StatusOK {
		t.Errorf("a second session has ended the first one: %d", w.Code)
	}
	if got := f.warnings(t); len(got) != 0 {
		t.Errorf("there are warnings: %q", got)
	}
	if log := f.log.String(); strings.Contains(log, ticket.Ticket) || strings.Contains(log, session) || !strings.Contains(log, "/v1/ui/session") {
		t.Errorf("a secret, or nothing, is in the log:\n%s", log)
	}
	if got := f.handler.(*server).Redactor.String("x " + ticket.Ticket + " " + session); strings.Contains(got, ticket.Ticket) || strings.Contains(got, session) {
		t.Errorf("other log lines would show the secrets: %s", got)
	}
}

func TestTicketIsUsedTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		ticket, bystander := f.ticket(t), f.session(t)
		session := answer[wire.Session](t, f.exchange(ticket.Ticket), http.StatusCreated).Token

		// A request that runs for a long time, such as the event stream.
		f.files = func(ctx context.Context, _, _ string) (wire.Listing, error) {
			<-ctx.Done()
			return wire.Listing{}, ctx.Err()
		}
		running := make(chan *httptest.ResponseRecorder, 1)
		go func() { running <- f.do(http.MethodGet, "/v1/connections/c_1/files", "", as(session)) }()
		synctest.Wait()

		// Also long after the ticket has expired.
		time.Sleep(time.Hour - time.Second)
		for range 3 {
			wantError(t, f.exchange(ticket.Ticket), wire.CodeUnauthorized)
		}
		if got := f.warnings(t); len(got) != 1 || !strings.Contains(got[0], "used a second time") || strings.Contains(got[0], ticket.Ticket) {
			t.Errorf("the user is told %q", got)
		}
		// Nobody knows which of the two was the user.
		wantError(t, <-running, wire.CodeUnauthorized)
		wantError(t, f.do(http.MethodGet, "/v1/engine", "", as(session)), wire.CodeUnauthorized)
		if w := f.do(http.MethodGet, "/v1/engine", "", as(bystander)); w.Code != http.StatusOK {
			t.Errorf("another session has ended, too: %d", w.Code)
		}
	})
}

func TestTicketIsUsedAtTheSameTime(t *testing.T) {
	f := newFixture()
	ticket := f.ticket(t).Ticket
	answers := make([]*httptest.ResponseRecorder, 20)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Go(func() { answers[i] = f.exchange(ticket) })
	}
	wg.Wait()
	var tokens []string
	for _, w := range answers {
		if w.Code == http.StatusCreated {
			tokens = append(tokens, answer[wire.Session](t, w, http.StatusCreated).Token)
		} else {
			wantError(t, w, wire.CodeUnauthorized)
		}
	}
	if len(tokens) != 1 {
		t.Fatalf("one ticket has opened %d sessions", len(tokens))
	}
	wantError(t, f.do(http.MethodGet, "/v1/engine", "", as(tokens[0])), wire.CodeUnauthorized)
	if got := f.warnings(t); len(got) != 1 {
		t.Errorf("the user is told %q", got)
	}
}

func TestTicketExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		inTime, tooLate := f.ticket(t), f.ticket(t)
		if left := time.Until(inTime.ExpiresAt); left != 15*time.Second {
			t.Errorf("a ticket is valid for %v", left)
		}
		time.Sleep(15*time.Second - time.Millisecond)
		session := answer[wire.Session](t, f.exchange(inTime.Ticket), http.StatusCreated).Token
		time.Sleep(time.Millisecond)
		for range 2 {
			if e := wantError(t, f.exchange(tooLate.Ticket), wire.CodeUnauthorized); !strings.Contains(e.Message, "too old") {
				t.Errorf("the message is %q", e.Message)
			}
		}
		if f.used(t, tooLate.ID) || len(f.warnings(t)) != 0 {
			t.Error("a ticket that nobody could use counts as used")
		}
		// Only the ticket is short-lived. A session that is used goes on.
		for range 30 * 24 {
			time.Sleep(time.Hour - time.Second)
			if w := f.do(http.MethodGet, "/v1/engine", "", as(session)); w.Code != http.StatusOK {
				t.Fatalf("the session has ended by itself: %d", w.Code)
			}
		}
	})
}

// Nobody tells the engine that a tab was closed, and its token can still be on the disk.
func TestSessionIsAbandoned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		ticket, bystander := f.ticket(t), f.session(t)
		session := answer[wire.Session](t, f.exchange(ticket.Ticket), http.StatusCreated).Token

		// An open request, such as the event stream, is a use for as long as it runs.
		f.delay = 5 * time.Hour
		f.files = func(context.Context, string, string) (wire.Listing, error) { return wire.Listing{}, nil }
		running := make(chan *httptest.ResponseRecorder, 1)
		go func() { running <- f.do(http.MethodGet, "/v1/connections/c_1/files", "", as(session)) }()
		time.Sleep(3 * time.Hour)
		if w := f.do(http.MethodGet, "/v1/engine", "", as(session)); w.Code != http.StatusOK {
			t.Errorf("the session has ended during a request: %d", w.Code)
		}
		wantError(t, f.do(http.MethodGet, "/v1/engine", "", as(bystander)), wire.CodeUnauthorized)
		if w := <-running; w.Code != http.StatusOK {
			t.Errorf("the request was cut short: %d %s", w.Code, w.Body)
		}

		time.Sleep(time.Hour - time.Millisecond)
		if w := f.do(http.MethodGet, "/v1/engine", "", as(session)); w.Code != http.StatusOK {
			t.Errorf("the session has ended too early: %d", w.Code)
		}
		time.Sleep(time.Hour)
		for range 2 {
			wantError(t, f.do(http.MethodGet, "/v1/engine", "", as(session)), wire.CodeUnauthorized)
		}
		// A second use of the ticket is still worth a warning.
		wantError(t, f.exchange(ticket.Ticket), wire.CodeUnauthorized)
		if got := f.warnings(t); len(got) != 1 {
			t.Errorf("the user is told %q", got)
		}
		// Programs have no session.
		time.Sleep(30 * 24 * time.Hour)
		if w := f.do(http.MethodGet, "/v1/engine", "", nil); w.Code != http.StatusOK {
			t.Errorf("the token of a program has ended: %d", w.Code)
		}
	})
}

// A wrong guess tells nothing and does not harm the ticket.
func TestTicketIsGuessed(t *testing.T) {
	f := newFixture()
	ticket, session := f.ticket(t), f.session(t)
	secret := ticket.Ticket
	last := "A"
	if strings.HasSuffix(secret, last) {
		last = "B"
	}
	for _, guess := range []string{
		"", " ", "x", secret[:len(secret)-1], secret + "A", secret[:len(secret)-1] + last, strings.ToLower(secret), " " + secret, secret + "\x00",
		ticket.ID, token, session, strings.Repeat("A", len(secret)), strings.Repeat("A", 1<<19),
	} {
		e := wantError(t, f.exchange(guess), wire.CodeUnauthorized)
		if e.Message != "this is not a valid sign-in code" {
			t.Errorf("%.40q: the message is %q", guess, e.Message)
		}
	}
	for _, body := range []string{`{}`, `null`, `{"ticket":null}`} {
		wantError(t, f.do(http.MethodPost, "/v1/ui/session", body, as("")), wire.CodeUnauthorized)
	}
	for _, id := range []string{secret, "00", strings.Repeat("00", 32), strings.Repeat("0", 63), strings.Repeat("00", 33), "x"} {
		wantError(t, f.do(http.MethodGet, "/v1/ui/tickets/"+id, "", nil), wire.CodeNotFound)
	}
	// Neither a ticket nor an id is a token.
	for _, wrong := range []string{secret, ticket.ID, "", session + "x", session[:len(session)-1]} {
		wantError(t, f.do(http.MethodGet, "/v1/engine", "", as(wrong)), wire.CodeUnauthorized)
	}
	if f.used(t, ticket.ID) || len(f.warnings(t)) != 0 {
		t.Error("the guesses count as a use")
	}
	if w := f.exchange(secret); w.Code != http.StatusCreated {
		t.Errorf("the ticket does not work any more: %d %s", w.Code, w.Body)
	}
}

// Another page must neither sign in nor use a ticket up, and nobody makes a ticket without
// the token of a program.
func TestSignInFromElsewhere(t *testing.T) {
	f := newFixture()
	ticket, session := f.ticket(t), f.session(t)
	body, _ := json.Marshal(wire.NewSession{Ticket: ticket.Ticket})
	for name, test := range map[string]struct {
		change func(*http.Request)
		want   wire.Code
	}{
		"foreign host":      {func(r *http.Request) { r.Host = "evil.example" }, wire.CodeBadHost},
		"rebound host":      {func(r *http.Request) { r.Host = "evil.example"; r.Header.Set("Origin", "http://evil.example") }, wire.CodeBadHost},
		"foreign origin":    {header("Origin", "http://evil.example"), wire.CodeBadOrigin},
		"another port":      {header("Origin", "http://127.0.0.1:8080"), wire.CodeBadOrigin},
		"a file":            {header("Origin", "null"), wire.CodeBadOrigin},
		"cross-site":        {header("Sec-Fetch-Site", "cross-site"), wire.CodeBadOrigin},
		"same-site":         {header("Sec-Fetch-Site", "same-site"), wire.CodeBadOrigin},
		"a form":            {header("Content-Type", "application/x-www-form-urlencoded"), wire.CodeBadRequest},
		"text of a form":    {header("Content-Type", "text/plain"), wire.CodeBadRequest},
		"ticket in the URL": {func(r *http.Request) { r.URL.RawQuery = "ticket=" + ticket.Ticket }, wire.CodeBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			w := f.do(http.MethodPost, "/v1/ui/session", string(body), func(r *http.Request) {
				as("")(r)
				test.change(r)
			})
			wantError(t, w, test.want)
			if w := f.do(http.MethodPost, "/v1/ui/tickets", "", test.change); w.Code < 400 {
				// The two about the body do not apply to a request without one.
				if test.want != wire.CodeBadRequest {
					t.Errorf("a ticket was made: %d", w.Code)
				}
			}
		})
	}
	wantError(t, f.do(http.MethodGet, "/v1/ui/session?ticket="+ticket.Ticket, "", as("")), wire.CodeBadRequest)
	if f.used(t, ticket.ID) {
		t.Error("the ticket is used up")
	}

	wantError(t, f.do(http.MethodPost, "/v1/ui/tickets", "", as("")), wire.CodeUnauthorized)
	wantError(t, f.do(http.MethodGet, "/v1/ui/tickets/"+ticket.ID, "", as("")), wire.CodeUnauthorized)
	wantError(t, f.do(http.MethodPost, "/v1/ui/tickets", "", as(session)), wire.CodeBadRequest)

	if log := f.log.String(); strings.Contains(log, ticket.Ticket) {
		t.Errorf("the ticket is in the log:\n%s", log)
	}
}

func TestScreens(t *testing.T) {
	foreign := func(r *http.Request) {
		as("")(r)
		r.Header.Set("Origin", "null")
		r.Header.Set("Sec-Fetch-Site", "cross-site") // as after the file of "filebridge ui"
	}
	f := newFixture()
	for _, target := range []string{"/", "/connections/c_1", "/assets/index.js", "/v1x", "/v2/engine"} {
		w := f.do(http.MethodGet, target, "", foreign)
		if w.Code != http.StatusOK || w.Body.String() != screen {
			t.Errorf("%s: %d %s", target, w.Code, w.Body)
		}
		for name, value := range map[string]string{
			"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Access-Control-Allow-Origin": "", "Set-Cookie": "",
		} {
			if got := w.Header().Get(name); got != value {
				t.Errorf("%s: %s is %q", target, name, got)
			}
		}
		wantError(t, f.do(http.MethodGet, target, "", func(r *http.Request) { foreign(r); r.Host = "evil.example" }), wire.CodeBadHost)
	}
	if w := f.do(http.MethodHead, "/", "", as("")); w.Code != http.StatusOK {
		t.Errorf("HEAD: %d", w.Code)
	}

	// What belongs to the API is never a page, for nobody.
	for _, target := range []string{"/v1", "/v1/", "/v1/nothing", "/%76%31/engine", "/v1%2Fengine", "/v1/ui"} {
		wantError(t, f.do(http.MethodGet, target, "", as("")), wire.CodeUnauthorized)
		if w := f.do(http.MethodGet, target, "", nil); strings.Contains(w.Body.String(), screen) {
			t.Errorf("%s is a page", target)
		}
	}
	for _, target := range []string{"/connections/", "//evil.example", "/x/../v1/engine", "/./"} {
		wantError(t, f.do(http.MethodGet, target, "", as("")), wire.CodeBadRequest)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		wantError(t, f.do(method, "/", "", as("")), wire.CodeUnauthorized)
		wantError(t, f.do(method, "/", "", nil), wire.CodeBadRequest)
	}
}

// A page that is larger than the buffers of the connection reaches a slow browser, and one
// that never reads does not hold the connection.
func TestTimeForTheScreens(t *testing.T) {
	start := func(t *testing.T) io.Reader {
		f := newFixture()
		f.handler.(*server).Screens = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, strings.Repeat("x", 1<<20))
		})
		conn := f.send(t, "GET /assets/index.js HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(time.Hour))
		return conn
	}
	t.Run("read slowly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			resp, err := http.ReadResponse(bufio.NewReader(start(t)), nil)
			if err != nil {
				t.Fatal(err)
			}
			total := int64(0)
			for err == nil {
				time.Sleep(10 * time.Second)
				var n int64
				n, err = io.CopyN(io.Discard, resp.Body, 64<<10)
				total += n
			}
			if err != io.EOF || total != 1<<20 {
				t.Errorf("%d bytes, %v", total, err)
			}
		})
	})
	t.Run("not read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			conn := start(t)
			time.Sleep(31 * time.Second)
			if n, err := io.Copy(io.Discard, conn); n != 0 || err != nil {
				t.Errorf("the connection was still open: %d bytes, %v", n, err)
			}
		})
	})
}

// The page asks for a proof before it sends its token again, also through a forwarded port.
func TestProofForSessions(t *testing.T) {
	f := newFixture()
	ticket := f.ticket(t)
	session := answer[wire.Session](t, f.exchange(ticket.Ticket), http.StatusCreated)
	other := answer[wire.Session](t, f.exchange(f.ticket(t).Ticket), http.StatusCreated)
	key, err := hex.DecodeString(session.ProofKey)
	if err != nil || len(key) != 32 || session.ProofKey == other.ProofKey || session.Client == other.Client {
		t.Fatalf("the sessions are %+v and %+v", session, other)
	}
	nonce := strings.Repeat("ab", 32)
	for _, host := range []string{address, "localhost:9000"} {
		if got := answer[wire.Hello](t, f.hello(session.Client, nonce, host), http.StatusOK); got.Proof != Proof(key, nonce, host) {
			t.Errorf("%s: the proof is %q", host, got.Proof)
		}
	}
	wantError(t, f.hello(strings.Repeat("0", 64), nonce, address), wire.CodeNotFound)
	f.exchange(ticket.Ticket) // the second use ends the session
	wantError(t, f.hello(session.Client, nonce, address), wire.CodeNotFound)
}
