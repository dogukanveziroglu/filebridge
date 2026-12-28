// Package signin does the one step of rclone's questions that happens in the browser: it makes the address of the sign-in
// page, waits for the answer and turns it into a token. rclone has a server for that too, but it listens only on 127.0.0.1.
// Many services send the browser to "localhost", and browsers may try ::1 first, where a program of another user could wait
// for the code. Any program and any page can also end a sign-in there. See docs/design/engine.md, section 5.
package signin

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// port is the one that the services know. It cannot be another one.
const port = "53682"

// Callback gets the answers of the services: the browser brings them to this computer. It listens only while a sign-in
// waits. Several can wait at once, because the state says which one an answer belongs to.
type Callback struct {
	limit   time.Duration // for a request, from the beginning of the connection, and for its answer
	hasIPv6 func() bool   // another one only in tests

	mu      sync.Mutex
	waiting map[string]chan<- url.Values // by state
	stop    []func()
}

// NewCallback returns a Callback that does not listen yet.
func NewCallback() *Callback {
	return &Callback{limit: 10 * time.Second, hasIPv6: hasIPv6, waiting: make(map[string]chan<- url.Values)}
}

// expect begins to wait for the answer with a state. The caller must call done when it does not need the answer any more.
func (c *Callback) expect(state string) (answer <-chan url.Values, done func(), err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waiting) == 0 {
		if err := c.listen(); err != nil {
			return nil, nil, err
		}
	}
	ch := make(chan url.Values, 1)
	c.waiting[state] = ch
	return ch, sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.waiting, state)
		if len(c.waiting) == 0 {
			c.close()
		}
	}), nil
}

// listen opens the port on both addresses that "localhost" can mean. If another program has one of them, the code could go
// there, so there is no sign-in then. The caller holds the lock.
func (c *Callback) listen() error {
	for _, host := range []string{"127.0.0.1", "::1"} {
		listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
		if err != nil {
			if host == "::1" && !c.hasIPv6() {
				continue
			}
			c.close()
			return wire.Errorf(wire.CodeInUse, "the sign-in needs the port %s, and it is taken: by a sign-in in another filebridge, for example of another user, which ends by itself when nobody goes on with it for 15 minutes, or by another program, such as rclone or an ssh tunnel; end that one, wait a minute, and try again: %w", port, err)
		}
		server := &http.Server{
			Handler:        http.HandlerFunc(c.serve),
			ReadTimeout:    c.limit,
			WriteTimeout:   c.limit,
			MaxHeaderBytes: 64 << 10,
		}
		// The browser needs one request. Without this, somebody else could hold connections as long as a sign-in waits.
		server.SetKeepAlivesEnabled(false)
		go func() { _ = server.Serve(listener) }()
		c.stop = append(c.stop, func() {
			listener.Close() // at once, so that the next sign-in can have the port
			go func() {
				// The browser is still reading the page that says that it is done.
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = server.Shutdown(ctx)
				_ = server.Close()
			}()
		})
	}
	return nil
}

// hasIPv6 reports whether this computer has the address ::1 at all. If nobody can say that at the moment, the answer is yes,
// because the browser may go there.
func hasIPv6() bool {
	addresses, err := net.InterfaceAddrs()
	return err != nil || slices.ContainsFunc(addresses, func(a net.Addr) bool {
		network, ok := a.(*net.IPNet)
		return ok && network.IP.Equal(net.IPv6loopback)
	})
}

func (c *Callback) close() {
	for _, stop := range c.stop {
		stop()
	}
	c.stop = nil
}

const (
	pageDone    = "filebridge has the answer. You can close this page and go back to filebridge."
	pageRefused = "The service did not let you in. You can close this page and go back to filebridge."
	pageBusy    = "The service has no time at the moment. You can close this page and try again in filebridge."
	// Also for somebody who opens the last page again.
	pageUnknown = "Nobody waits for this answer, or filebridge has it already. Go back to filebridge, and begin the sign-in again if it is not done there."
)

// serve is the page at which the browser ends. Whoever does not know a state changes nothing.
func (c *Callback) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer") // the address has the code in it
	h.Set("Cache-Control", "no-store")
	text := pageUnknown
	q := r.URL.Query()
	taken := false
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		_, taken = c.deliver(q)
	}
	switch {
	case !taken:
		w.WriteHeader(http.StatusBadRequest)
	case q.Get("code") == "" && IsBusy(q.Get("error")):
		text = pageBusy
	case q.Get("code") == "":
		text = pageRefused
	default:
		text = pageDone
	}
	_, _ = io.WriteString(w, "<!DOCTYPE html>\n<html lang=\"en\"><meta charset=\"utf-8\"><title>filebridge</title><p>"+text+"</p></html>\n")
}

// deliver gives an answer to the sign-in that waits for it. It reports whether there is one, and whether it has taken the
// answer. It takes only the first.
func (c *Callback) deliver(q url.Values) (waits, taken bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, ok := c.waiting[q.Get("state")]
	if !ok || q.Get("code") == "" && q.Get("error") == "" {
		return ok, false
	}
	select {
	case ch <- q:
		return true, true
	default:
		return true, false
	}
}

// answerIn returns the answer of a service in the address at which a browser has ended. People copy it with spaces around it,
// and many browsers leave out the "http://".
func answerIn(address string) (url.Values, bool) {
	_, query, found := strings.Cut(strings.TrimSpace(address), "?")
	query, _, _ = strings.Cut(query, "#")
	q, err := url.ParseQuery(query)
	return q, found && err == nil
}
