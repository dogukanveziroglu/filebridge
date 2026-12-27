package rcl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

type countedRequests struct {
	next http.RoundTripper
	n    atomic.Int32
}

func (c *countedRequests) RoundTrip(req *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.next.RoundTrip(req)
}

// The S3 library repeats what it takes for a broken connection, with longer and longer pauses. An upload must not wait for that.
func TestLookAtALockedNameIsAskedOnce(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer server.Close()
	id := s.add("c_store", "s3", map[string]string{
		"provider": "Other", "endpoint": server.URL, "access_key_id": "id", "secret_access_key": obscure.MustObscure("s3-secret-1"),
	})
	if err := r.use(t.Context(), id, func(ctx context.Context, f fs.Fs) error {
		client := httpClient(f.(*s3.Fs), "srv")
		kept := client.Transport.(listWatcher).next.(*keptNames)
		requests := &countedRequests{next: client.Transport}
		client.Transport = requests
		address := server.Listener.Addr().String() + "/bucket/a"
		kept.count(address, 1)
		for _, test := range []struct {
			name   string
			locks  bool
			want   error
			isKept bool
		}{{"bucket/a", false, fs.ErrorObjectNotFound, true}, {"bucket/a", true, ErrLocked, false}, {"bucket/b", true, fs.ErrorObjectNotFound, false}} {
			kept.locks.Store(test.locks)
			requests.n.Store(0)
			var look Look
			if _, err := f.NewObject(look.Watch(ctx), test.name); !errors.Is(err, test.want) || look.IsKept() != test.isKept {
				t.Errorf("%s, locks %t: got %v, kept %t", test.name, test.locks, err, look.IsKept())
			}
			if n := requests.n.Load(); n != 1 {
				t.Errorf("%s, locks %t: asked %d times", test.name, test.locks, n)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
