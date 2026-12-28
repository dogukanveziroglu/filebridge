package rcl

import (
	"context"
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

// The server can write the name of the root in another way, and send everybody to another address.
func TestDigestAtARootElsewhere(t *testing.T) {
	r, s := testRuntime(t, nil)
	var refused atomic.Int32 // requests with the password
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/my files/a？b" || r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			refused.Add(1)
		}
		w.Header().Set("WWW-Authenticate", `Digest realm="files", nonce="abc="`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, server.URL+r.URL.EscapedPath(), http.StatusFound)
	}))
	defer old.Close()
	for name, address := range map[string]string{"here": server.URL, "elsewhere": old.URL} {
		refused.Store(0)
		options := map[string]string{"url": address, "user": "u", "pass": obscure.MustObscure("dav-pass-1"), "encoding": "Question"}
		_ = s.Add(store.Connection{ID: "c_" + name, Label: name, Type: "webdav", Root: "my files/a?b", Options: options})
		_, err := r.List(t.Context(), "c_"+name, "")
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, `only as "Digest"`) {
			t.Errorf("%s: the message is %q", name, e.Message)
		}
		if n := refused.Load(); n > 1 {
			t.Errorf("%s: the server has refused the password %d times", name, n)
		}
	}
}

// The second question is only for a better text. If the server does not end its answer, everybody hears the first one in time.
func TestDigestWithoutAnAnswer(t *testing.T) {
	r, s := testRuntime(t, nil)
	for name, status := range map[string]int{"redirect": http.StatusFound, "nothing": 0} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if status != 0 {
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(status)
				_ = http.NewResponseController(w).Flush()
			}
			<-r.Context().Done()
		}))
		defer server.Close()
		options := map[string]string{"url": server.URL, "user": "u", "pass": obscure.MustObscure("dav-pass-1")}
		_ = s.Add(store.Connection{ID: "c_" + name, Label: name, Type: "webdav", Root: "files", Options: options})
		ctx, cancel := context.WithTimeout(t.Context(), 10*digestWithin)
		_, err := r.List(ctx, "c_"+name, "")
		cancel()
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "401 Unauthorized") {
			t.Errorf("%s: the message is %q", name, e.Message)
		}
	}
}
