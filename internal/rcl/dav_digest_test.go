package rcl

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Www-Authenticate"] = test.ways
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()
		id := s.add("c_"+name, "webdav", map[string]string{"url": server.URL, "user": "u", "pass": obscure.MustObscure("dav-pass-1")})
		_, err := r.List(t.Context(), id, "")
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, test.says) {
			t.Errorf("%s: the message is %q", name, e.Message)
		}
	}
}
