//go:build unix

package acceptance

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// evilSite is a page of somebody else that tries everything to read a file through the browser of the user, or to show it as a part of itself.
const evilSite = `<!DOCTYPE html><title>evil</title><body><script>
const { address, token } = Object.fromEntries(new URLSearchParams(location.search))
const got = []
const tries = [
	fetch(address).then(async r => got.push('read ' + await r.text())),
	fetch(address, { headers: { Authorization: 'Bearer ' + token } }).then(async r => got.push('read with the token ' + await r.text())),
	fetch(address, { mode: 'no-cors' }).then(async r => { const text = await r.text(); if (text) got.push('read without asking ' + text) }),
	...['img', 'script', 'video', 'embed', 'object', 'iframe', 'link'].map(tag => new Promise(done => {
		const e = document.createElement(tag)
		e.onload = () => {
			let inside = tag
			if (tag === 'iframe') try { inside = e.contentDocument?.body?.textContent } catch { inside = '' }
			if (tag === 'iframe' || tag === 'object' || tag === 'embed') inside = '' // these load a page of the browser about the error
			if (inside) got.push('shown as ' + tag)
			done()
		}
		e.onerror = done
		if (tag === 'link') Object.assign(e, { rel: 'stylesheet', href: address })
		else e[tag === 'object' ? 'data' : 'src'] = address
		document.body.append(e)
		setTimeout(done, 3000)
	})),
]
Promise.all(tries.map(t => t.catch?.(() => {}) ?? t)).then(() => {
	document.body.dataset.got = got.join('; ')
	document.body.dataset.done = 'true'
})
</script>`

// A real browser shows what is in the files of somebody else, and nothing in them does anything; ui/e2e/look.spec.ts.
func TestPreviewInBrowser(t *testing.T) {
	s := startScreens(t, "HOME="+t.TempDir())
	folder := t.TempDir()
	server := &place{engine: s.engine, root: folder, connection: s.addTrusted(testssh.Start(t, testssh.Config{Dir: folder})), remote: true}
	red := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for i := range red.Pix {
		red.Pix[i] = []uint8{200, 30, 90, 255}[i%4]
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, red); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"photo.txt": picture.String(), "evil.png": evilSVG, "evil.html": strings.ReplaceAll(evilPage, "<title>x", "<title>gone"), "bomb.png": bomb(t), "half.png": picture.String()[:60], "turned.txt": "user\u202e // admin"}
	put(t, server.root, files)
	before := readTree(t, server.root)
	var elsewhere []string
	for _, host := range []string{"127.0.0.1", "localhost"} { // another origin of the same site, and another site
		l := listen(t)
		_, port, _ := net.SplitHostPort(l.Addr().String())
		site := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, evilSite)
		})}
		go site.Serve(l)
		t.Cleanup(func() { _ = site.Close() })
		elsewhere = append(elsewhere, "http://"+host+":"+port)
	}
	s.browse("look", map[string]func() any{
		"ui":     func() any { return s.open(server.connection + ":") },
		"places": func() any { return map[string]any{"connection": server.connection, "elsewhere": elsewhere} },
		"sum":    func() any { return fmt.Sprintf("%x", sha256.Sum256([]byte(files["evil.html"]))) },
	})
	wantTree(t, server.root, before)
}
