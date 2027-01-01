package rcl

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
)

// Only the request for the folder of the file is answered here. rclone also makes one for the parts of a large file at Nextcloud, and that has to get through, also
// if the file goes to the root of the server, whose folder rclone never makes.
func TestInItsFolder(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	davAt := func(root string) fs.Fs {
		f, err := webdav.NewFs(t.Context(), "dav", root, configmap.Simple{"url": server.URL, "vendor": "nextcloud"})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, test := range map[string]struct {
		f      fs.Fs
		remote string
		want   []string
	}{
		"in a folder":                   {davAt(""), "docs/a.txt", []string{"PUT", "MKCOL"}},
		"in the root of a connection":   {davAt("docs"), "a.txt", []string{"PUT", "MKCOL"}},
		"in the root of the server":     {davAt(""), "a.txt", []string{"MKCOL", "PUT", "MKCOL"}},
		"on a server of another kind":   {nil, "docs/a.txt", []string{"MKCOL", "PUT", "MKCOL"}},
		"by somebody who makes folders": {davAt(""), "", []string{"MKCOL", "PUT", "MKCOL"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			if test.remote != "" {
				ctx = InItsFolder(ctx, test.f, test.remote)
			}
			var sent []string
			k := keepFolder{roundTrip(func(req *http.Request) (*http.Response, error) {
				sent = append(sent, req.Method)
				return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody, Request: req}, nil
			})}
			for _, method := range []string{"MKCOL", "PUT", "MKCOL"} {
				req, err := http.NewRequestWithContext(ctx, method, server.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := k.RoundTrip(req)
				if err != nil || resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusMethodNotAllowed {
					t.Errorf("%s: %+v, %v", method, resp, err)
				}
			}
			if !slices.Equal(sent, test.want) {
				t.Errorf("the server got %q, want %q", sent, test.want)
			}
		})
	}
}
