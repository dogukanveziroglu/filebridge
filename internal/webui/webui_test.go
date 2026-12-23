package webui

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func get(h http.Handler, method, target string, headers ...string) *http.Response {
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result()
}

func body(t *testing.T, r *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var example = handler{fstest.MapFS{
	"index.html":           {Data: []byte("<title>the page</title>")},
	"favicon.svg":          {Data: []byte("<svg/>")},
	"assets/index-AbC1.js": {Data: []byte("run()")},
	"assets/index-Xy2.css": {Data: []byte("body{}")},
	"assets/data.unknown":  {Data: []byte("<script>")},
	".gitignore":           {Data: []byte("*")},
}}

func TestFiles(t *testing.T) {
	const page, revalidate, forever = "<title>the page</title>", "no-cache", "public, max-age=31536000, immutable"
	for _, test := range []struct {
		target, content, kind, cache string
		status                       int
	}{
		{"/", page, "text/html; charset=utf-8", revalidate, 200},
		{"/index.html", page, "text/html; charset=utf-8", revalidate, 200},
		{"/connections/c_1", page, "text/html; charset=utf-8", revalidate, 200},
		{"/transfers?state=failed", page, "text/html; charset=utf-8", revalidate, 200},
		{"/favicon.svg", "<svg/>", "image/svg+xml", revalidate, 200},
		{"/assets/index-AbC1.js", "run()", "text/javascript; charset=utf-8", forever, 200},
		{"/assets/index-Xy2.css", "body{}", "text/css; charset=utf-8", forever, 200},
		{"/assets/data.unknown", "<script>", "application/octet-stream", forever, 200},

		{"/assets/index-old.js", "", "text/plain; charset=utf-8", "", 404},
		{"/assets/old", "", "text/plain; charset=utf-8", "", 404},
		{"/assets", page, "text/html; charset=utf-8", revalidate, 200},
		{"/robots.txt", "", "text/plain; charset=utf-8", "", 404},
		{"/some/where/old.js", "", "text/plain; charset=utf-8", "", 404},
		{"/.gitignore", "", "text/plain; charset=utf-8", "", 404},
	} {
		r := get(example, http.MethodGet, test.target)
		content := body(t, r)
		if r.StatusCode != test.status || r.Header.Get("Content-Type") != test.kind || r.Header.Get("Cache-Control") != test.cache {
			t.Errorf("%s: %d %v", test.target, r.StatusCode, r.Header)
		}
		if test.status == http.StatusOK && content != test.content || test.status != http.StatusOK && strings.Contains(content, "<") {
			t.Errorf("%s: %q", test.target, content)
		}
	}

	r := get(example, http.MethodHead, "/assets/index-AbC1.js")
	if got := body(t, r); r.StatusCode != http.StatusOK || got != "" || r.Header.Get("Content-Length") != "5" {
		t.Errorf("HEAD: %d %q %v", r.StatusCode, got, r.Header)
	}
}

func TestSecurityHeaders(t *testing.T) {
	for name, header := range map[string]http.Header{
		"the page":       get(example, http.MethodGet, "/").Header,
		"a script":       get(example, http.MethodGet, "/assets/index-AbC1.js").Header,
		"a missing file": get(example, http.MethodGet, "/assets/old.js").Header,
		"no screens":     get(handler{fstest.MapFS{}}, http.MethodGet, "/").Header,
	} {
		csp := header.Get("Content-Security-Policy")
		for _, rule := range []string{"default-src 'none'", "script-src 'self'", "connect-src 'self'", "base-uri 'none'", "form-action 'none'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp+";", rule+";") {
				t.Errorf("%s: %s is missing in %q", name, rule, csp)
			}
		}
		if strings.Contains(csp, "unsafe") || strings.Contains(csp, "*") || strings.Contains(csp, ":") {
			t.Errorf("%s: the policy allows too much: %q", name, csp)
		}
		if header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Errorf("%s: other pages can use it: %v", name, header)
		}
		if header.Get("Cross-Origin-Opener-Policy") != "same-origin" {
			t.Errorf("%s: a page that has opened it can change its address: %v", name, header)
		}
	}
}

// The tag follows the content, so a new version of the program shows its own page.
func TestCaching(t *testing.T) {
	tag := get(example, http.MethodGet, "/").Header.Get("ETag")
	if r := get(example, http.MethodGet, "/", "If-None-Match", tag); r.StatusCode != http.StatusNotModified || body(t, r) != "" {
		t.Errorf("the same content was sent again: %d", r.StatusCode)
	}
	if other := get(example, http.MethodGet, "/connections").Header.Get("ETag"); other != tag {
		t.Errorf("one page has the tags %s and %s", tag, other)
	}
	next := handler{fstest.MapFS{index: {Data: []byte("<title>new</title>")}}}
	if r := get(next, http.MethodGet, "/", "If-None-Match", tag); r.StatusCode != http.StatusOK {
		t.Errorf("a new page was not sent: %d", r.StatusCode)
	}
}

// What a "go build" without the screens gives.
func TestNotBuilt(t *testing.T) {
	h := handler{fstest.MapFS{".gitignore": {Data: []byte("*")}}}
	for _, target := range []string{"/", "/connections"} {
		r := get(h, http.MethodGet, target)
		content := body(t, r)
		if r.StatusCode != http.StatusServiceUnavailable || r.Header.Get("Content-Type") != types[".html"] || !strings.Contains(content, "npm run build") || !strings.Contains(content, "go generate ./internal/webui") {
			t.Errorf("%s: %d %v %s", target, r.StatusCode, r.Header, content)
		}
		if strings.Contains(content, "<style") || strings.Contains(content, "style=") || strings.Contains(content, "<script") {
			t.Error("the policy blocks a part of the page")
		}
	}
	if r := get(h, http.MethodGet, "/assets/index.js"); r.StatusCode != http.StatusNotFound {
		t.Errorf("a missing script: %d", r.StatusCode)
	}
}

// The screens as they are in this program, seen with the policy that they are served with.
func TestBuiltScreens(t *testing.T) {
	screens := Handler().(handler)
	if _, err := fs.Stat(screens.files, index); err != nil {
		t.Skip("the web screens are not built, see missing.html")
	}
	scripts, attributes := regexp.MustCompile(`<script\b[^>]*>`), regexp.MustCompile(`\s(style|on\w+)=`)
	err := fs.WalkDir(screens.files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(name, ".") {
			return err
		}
		r := get(screens, http.MethodGet, "/"+name)
		content := body(t, r)
		if r.StatusCode != http.StatusOK || types[path.Ext(name)] == "" {
			t.Errorf("%s: %d, type %s", name, r.StatusCode, r.Header.Get("Content-Type"))
		}
		if path.Ext(name) != ".html" {
			return nil
		}
		if strings.Contains(content, "<style") || attributes.MatchString(content) {
			t.Errorf("%s has styles or handlers that the policy blocks", name)
		}
		tags := scripts.FindAllString(content, -1)
		if len(tags) == 0 {
			t.Errorf("%s loads no script", name)
		}
		for _, tag := range tags {
			if !strings.Contains(tag, `src="/`) {
				t.Errorf("%s has a script that the policy blocks: %s", name, tag)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
