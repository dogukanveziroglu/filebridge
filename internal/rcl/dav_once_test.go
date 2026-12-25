package rcl

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rclone/rclone/fs"
)

// Only an answer that says that something is gone may end without an error, and no DELETE may be sent again:
// the server can still be at work on the first one.
func TestDeleteIsSentOnce(t *testing.T) {
	r, s := testRuntime(t, nil)
	const lost = 0
	var status, sent, others atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/elsewhere":
			others.Add(1)
		case r.Method == "PROPFIND" && r.URL.Path == "/file":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<multistatus xmlns="DAV:">`+davMember("/file", "200 OK")+`</multistatus>`)
		case r.Method != http.MethodDelete:
			http.NotFound(w, r)
		default:
			sent.Add(1)
			if status.Load() == lost {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(int(status.Load()))
		}
	}))
	defer server.Close()
	s.add("c_dav", "webdav", map[string]string{"url": server.URL, "vendor": "other"})
	for what, do := range map[string]func(ctx context.Context, f fs.Fs) error{
		"file": func(ctx context.Context, f fs.Fs) error {
			o, err := f.NewObject(ctx, "file")
			if err != nil {
				return err
			}
			return o.Remove(ctx)
		},
		"folder": func(ctx context.Context, f fs.Fs) error { return f.Features().Purge(ctx, "folder") },
	} {
		for want, isGone := range map[int]bool{
			200: true, 204: true, lost: false,
			207: false, 301: false, 302: false, 303: false, 307: false, 308: false,
			403: false, 404: false, 409: false, 423: false, 425: false, 429: false,
			500: false, 501: false, 502: false, 503: false, 504: false, 507: false,
		} {
			t.Run(fmt.Sprintf("%s %d", what, want), func(t *testing.T) {
				status.Store(int32(want))
				sent.Store(0)
				others.Store(0)
				err := r.use(t.Context(), "c_dav", do)
				if (err == nil) != isGone || sent.Load() != 1 || others.Load() != 0 {
					t.Errorf("%d requests, %d to the other address, error %v", sent.Load(), others.Load(), err)
				}
			})
		}
	}
}
