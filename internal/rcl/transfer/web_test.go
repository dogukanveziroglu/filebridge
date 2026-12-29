package transfer

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// webServer serves some files over HTTP in one folder, with a page that lists them. If it ignoresRanges, it answers a request for a
// part of a file with all of it, as many servers do.
func webServer(t *testing.T, ignoresRanges bool, files map[string]string) *httptest.Server {
	t.Helper()
	changed := time.Now().Add(-time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			for name := range files {
				fmt.Fprintf(w, "<a href=\"%s\">%s</a>\n", url.PathEscape(name), html.EscapeString(name))
			}
			return
		}
		content, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if ignoresRanges {
			r.Header.Del("Range")
		}
		http.ServeContent(w, r, "", changed, strings.NewReader(content))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestWebServer(t *testing.T) {
	content := strings.Repeat("0123456789", 100)
	for _, ignoresRanges := range []bool{false, true} {
		server := webServer(t, ignoresRanges, map[string]string{"a file.bin": content})
		list, err := New(runtime).List(t.Context(), wire.Location{Connection: connect(t, "http", "", map[string]string{"url": server.URL})})
		if err != nil || len(list.Entries) != 1 || list.Entries[0].Name != "a file.bin" || list.Entries[0].Size == nil || *list.Entries[0].Size != 1000 {
			t.Errorf("rclone sees %+v, %v", list, err)
		}
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/a%20file.bin", nil)
		request.Header.Set("Range", "bytes=995-")
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		want, status := "56789", http.StatusPartialContent
		if ignoresRanges {
			want, status = content, http.StatusOK
		}
		if err != nil || answer.StatusCode != status || string(got) != want {
			t.Errorf("ignoresRanges %v: got %s with %d bytes, %v", ignoresRanges, answer.Status, len(got), err)
		}
	}
}
