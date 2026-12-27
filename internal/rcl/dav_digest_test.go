package rcl

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

func TestServerThatWantsDigest(t *testing.T) {
	r, s := testRuntime(t, nil)
	// As Apache says it.
	const digest, basic = `Digest realm="basic files", nonce="abc=", algorithm=MD5, qop="auth"`, `Basic realm="files"`
	for name, test := range map[string]struct {
		ways []string
		says string
	}{
		"digest": {[]string{digest}, `only as "Digest"`}, "both": {[]string{digest, basic}, "401 Unauthorized"},
		"both-in-one": {[]string{digest + ", " + basic}, "401 Unauthorized"},
		"no-space":    {[]string{digest + "," + basic}, "401 Unauthorized"}, "no-realm": {[]string{digest, "Basic"}, "401 Unauthorized"},
		"basic": {[]string{basic}, "401 Unauthorized"}, "nothing": {nil, "401 Unauthorized"},
	} {
		var refused atomic.Int32 // requests with the password
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				refused.Add(1)
			}
			w.Header()["Www-Authenticate"] = test.ways
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()
		for _, root := range []string{"", "my files/2026"} { // rclone asks about a root while it opens the connection
			refused.Store(0)
			options := map[string]string{"url": server.URL, "user": "u", "pass": obscure.MustObscure("dav-pass-1")}
			id := "c_" + name + strconv.Itoa(len(root))
			_ = s.Add(store.Connection{ID: id, Label: id, Type: "webdav", Root: root, Options: options})
			_, err := r.List(t.Context(), id, "")
			if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, test.says) {
				t.Errorf("%s, root %q: the message is %q", name, root, e.Message)
			}
			if n := refused.Load(); n != 1 {
				t.Errorf("%s, root %q: the server has refused the password %d times", name, root, n)
			}
		}
	}
}
