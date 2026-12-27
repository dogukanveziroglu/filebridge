package rcl

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
)

// ErrLocked is the answer to a Look at a name that the server keeps for our own upload, and keeps everybody from.
var ErrLocked = errors.New("the server keeps this name for an upload")

// Look is a question about a name right before one of our uploads gives it to a new file. In an object store with the S3 protocol, such
// an upload can have a condition: that nobody has the name. Which object gets it is up to rclone, and with chunker it is not the one
// with the name. So nobody has to guess: the question notices whether an upload with the condition is on its way to the same address.
type Look struct{ kept atomic.Pointer[keptNames] }

type lookKey struct{}

// Watch returns the context for the question.
func (l *Look) Watch(ctx context.Context) context.Context {
	return context.WithValue(ctx, lookKey{}, l)
}

// IsKept reports whether the server has got the condition for the name of this question.
func (l *Look) IsKept() bool { return l.kept.Load() != nil }

// Locks says that the server does not answer before the upload has ended. The next questions of this kind get ErrLocked at once.
func (l *Look) Locks() {
	if kept := l.kept.Load(); kept != nil {
		kept.locks.Store(true)
	}
}

// keptNames sees the requests to one object store, and knows for which addresses an upload with the condition is on its way.
type keptNames struct {
	next  http.RoundTripper
	locks atomic.Bool
	mu    sync.Mutex
	names map[string]int
}

func (k *keptNames) RoundTrip(req *http.Request) (*http.Response, error) {
	address := req.URL.Host + req.URL.EscapedPath()
	if req.Method == http.MethodPut && req.Header.Get("If-None-Match") == "*" && !req.URL.Query().Has("partNumber") { // a part gives no name
		k.count(address, 1)
		defer k.count(address, -1)
	} else if look, ok := req.Context().Value(lookKey{}).(*Look); ok && k.count(address, 0) > 0 {
		if k.locks.Load() {
			return nil, final{ErrLocked}
		}
		look.kept.Store(k)
	}
	return k.next.RoundTrip(req)
}

// count changes the number of uploads to an address, and returns it.
func (k *keptNames) count(address string, by int) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := k.names[address] + by
	if n > 0 {
		k.names[address] = n
	} else {
		delete(k.names, address)
	}
	return n
}
