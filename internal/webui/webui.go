// Package webui serves the web screens. Their source is in ui/. After "npm run build"
// there, "go generate ./internal/webui" copies the result into dist, from where the next
// "go build" takes it into the program. Without that, a page says how to do it.
package webui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:generate go run copy.go

//go:embed all:dist
var built embed.FS

//go:embed missing.html
var missing []byte

const index = "index.html"

// policy lets the screens load their own files and talk to the engine, and nothing else.
// No page may show them in a frame, where it could trick the user into a click.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; " +
	"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// types does not come from the mime package, which asks the system: on Windows, any
// installed program can change what it says about .js files.
var types = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".txt":   "text/plain; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
}

type handler struct{ files fs.FS }

// Handler serves the screens that this program was built with. Without them, it answers
// every page with the status 503.
func Handler() http.Handler {
	files, err := fs.Sub(built, "dist")
	if err != nil {
		panic(err) // only for a name that is not valid
	}
	return handler{files}
}

// ServeHTTP answers GET and HEAD requests for a clean path.
func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Content-Security-Policy", policy)
	// Any web page can name our files in its own tags, and would learn that filebridge runs.
	header.Set("Cross-Origin-Resource-Policy", "same-origin")
	// A page that has opened the screens with window.open could change their address later.
	header.Set("Cross-Origin-Opener-Policy", "same-origin")

	name := strings.TrimPrefix(r.URL.Path, "/")
	content, err := fs.ReadFile(h.files, name)
	// The build has no files that begin with a dot, only the folder in the repository has.
	if err != nil || strings.HasPrefix(name, ".") {
		// A missing script must not become a page. Addresses inside the screens never have
		// an extension.
		if path.Ext(name) != "" || strings.HasPrefix(name, "assets/") {
			http.Error(w, "The web screens have no such file.", http.StatusNotFound)
			return
		}
		name = index
		if content, err = fs.ReadFile(h.files, name); err != nil {
			// The text is for people, the status for "filebridge ui".
			header.Set("Content-Type", types[".html"])
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write(missing)
			return
		}
	}

	kind := types[path.Ext(name)]
	if kind == "" {
		kind = "application/octet-stream"
	}
	header.Set("Content-Type", kind)
	hash := sha256.Sum256(content)
	header.Set("ETag", `"`+hex.EncodeToString(hash[:16])+`"`)
	if strings.HasPrefix(name, "assets/") {
		// Vite puts a hash of the content into these names.
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		header.Set("Cache-Control", "no-cache") // ask each time, which costs only a 304
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
}
