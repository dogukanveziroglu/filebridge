package transfer

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
)

// visibleIn returns all objects without the empty ones that a try-out can leave.
func visibleIn(server *s3test.Server) map[string]string {
	all := server.Objects()
	maps.DeleteFunc(all, func(key, content string) bool { return isTrial(key) })
	return all
}

func isTrial(key string) bool {
	name := key[strings.LastIndex(key, "/")+1:]
	return strings.HasPrefix(name, "fb-") && strings.HasSuffix(name, ".partial")
}

func wantObjects(t testing.TB, server *s3test.Server, want map[string]string) {
	t.Helper()
	if got := visibleIn(server); !maps.Equal(got, want) {
		t.Errorf("got the objects %q, want %q", got, want)
	}
	if left := server.Unfinished(); len(left) > 0 {
		t.Errorf("copies in parts of %q have not ended", left)
	}
}

func fill(server *s3test.Server, objects map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(objects)) {
		server.Put(key, objects[key])
	}
}

// mishap is what happens to one request.
type mishap int

const (
	noMishap           mishap = iota
	crashBefore               // the engine ends before the request arrives
	crashAfter                // or before the answer does
	answerLost                // the request has happened, and nobody says so
	comesLater                // the connection ends, and the request happens later
	answersBusy               // 503
	answersError              // 500
	answersOther              // 409
	answersDenied             // 403
	signInEnds                // 400, and the next request works again
	answersBusyWith200        // the error of answersBusy, but with the status 200
)

// front stands before a server and makes trouble.
type front struct {
	server  *s3test.Server
	own     *httptest.Server
	running atomic.Int64 // connections, including those whose request has not reached ServeHTTP yet
	url     string

	mu   sync.Mutex
	hook func(r *http.Request) mishap // one call at a time
	last string                       // what the hook has made trouble with
	// instead answers some of the requests itself, and says so.
	instead func(w http.ResponseWriter, r *http.Request) bool
	crash   func()
	waiting []func()
}

func inFront(t testing.TB, server *s3test.Server) *front {
	t.Helper()
	f := &front{server: server}
	f.start(t, f)
	return f
}

func (f *front) start(t testing.TB, handler http.Handler) {
	t.Helper()
	f.own = httptest.NewUnstartedServer(handler)
	f.own.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			f.running.Add(1)
		case http.StateClosed, http.StateHijacked:
			f.running.Add(-1)
		}
	}
	f.own.Start()
	t.Cleanup(f.own.Close)
	f.url = f.own.URL
}

// rest waits until nothing of an engine that has ended is still at work here, or on its way.
func (f *front) rest(t testing.TB) {
	t.Helper()
	eventually(t, "the end of the last requests", func() bool {
		f.own.CloseClientConnections()
		return f.running.Load() == 0
	})
}

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	r = r.Clone(context.WithoutCancel(r.Context()))
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	f.mu.Lock()
	what := noMishap
	if f.hook != nil {
		if what = f.hook(r); what != noMishap {
			f.last = r.Method + " " + r.URL.String() + " " + r.Header.Get("x-amz-copy-source")
		}
	}
	crash, instead := f.crash, f.instead
	if what == comesLater {
		f.waiting = append(f.waiting, func() { f.server.ServeHTTP(httptest.NewRecorder(), r) })
	}
	f.mu.Unlock()
	if instead != nil && instead(w, r) {
		return
	}
	switch what {
	case noMishap:
		f.server.ServeHTTP(w, r)
		return
	case crashBefore, crashAfter, answerLost, comesLater:
		if what == crashAfter || what == answerLost {
			f.server.ServeHTTP(httptest.NewRecorder(), r)
		}
		if what == crashAfter || what == crashBefore {
			crash()
		}
		panic(http.ErrAbortHandler)
	}
	say(w, map[mishap]int{answersBusy: 503, answersError: 500, answersOther: 409, answersDenied: 403, signInEnds: 400, answersBusyWith200: 200}[what],
		map[mishap]string{answersBusy: "SlowDown", answersError: "InternalError", answersOther: "OperationAborted", answersDenied: "AccessDenied", signInEnds: "ExpiredToken", answersBusyWith200: "SlowDown"}[what])
}

// say answers a request with an error.
func say(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code><Message>the server says %[1]s</Message></Error>", code)
}

// answering lets a function answer requests in place of the server. It returns true for those that it has answered.
func (f *front) answering(instead func(w http.ResponseWriter, r *http.Request) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instead = instead
}

// set returns the request with which the last hook has made trouble, or nothing.
func (f *front) set(hook func(r *http.Request) mishap) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.last
	f.hook, f.last = hook, ""
	return last
}

// crashWith sets what ends the engine.
func (f *front) crashWith(crash func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.crash = crash
}

// arrive lets all requests happen that are late.
func (f *front) arrive() {
	f.mu.Lock()
	all := f.waiting
	f.waiting = nil
	f.mu.Unlock()
	for _, request := range all {
		request()
	}
}

// connectAgain is a second connection to a server, with other options.
func connectAgain(t testing.TB, g *target, server *s3test.Server, options map[string]string) *target {
	t.Helper()
	all := server.Options()
	maps.Copy(all, options)
	other := *g
	other.id = connect(t, "s3", s3test.Bucket, all)
	return &other
}

// saysAll answers all requests of a kind with an error.
func saysAll(is func(r *http.Request) bool, status int, code string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !is(r) {
			return false
		}
		say(w, status, code)
		return true
	}
}

// withoutLength answers each HeadObject without the length of the object, like some proxies.
func withoutLength(server *s3test.Server) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodHead {
			return false
		}
		got := httptest.NewRecorder()
		server.ServeHTTP(got, r)
		got.Header().Del("Content-Length")
		maps.Copy(w.Header(), got.Header())
		w.WriteHeader(got.Code)
		return true
	}
}
