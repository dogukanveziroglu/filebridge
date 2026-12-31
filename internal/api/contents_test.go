package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeContents notes the last call and has the same file for everybody.
type fakeContents struct {
	call    string
	shown   wire.Preview
	content string
	info    wire.Info
	err     error
}

func (c *fakeContents) note(what string, at wire.Location, seen wire.Seen, more ...any) error {
	c.call = strings.TrimSpace(fmt.Sprintln(append([]any{what, at.Connection + ":" + at.Path}, more...)...))
	if seen.Size != nil {
		c.call += fmt.Sprintf(" %d", *seen.Size)
	}
	if seen.MTime != nil {
		c.call += " " + seen.MTime.UTC().Format(time.RFC3339Nano)
	}
	return c.err
}

func (c *fakeContents) Preview(_ context.Context, at wire.Location, seen wire.Seen, version string, send func(wire.Preview, []byte)) error {
	err := c.note("preview "+version, at, seen)
	if err == nil {
		send(c.shown, []byte(c.content))
	}
	return err
}
func (c *fakeContents) Content(_ context.Context, at wire.Location, seen wire.Seen, from, to int64) (wire.Content, []byte, error) {
	return wire.Content{Size: 5, From: from, To: to}, []byte(c.content), c.note("content", at, seen, from, to)
}
func (c *fakeContents) Info(_ context.Context, at wire.Location, kind wire.EntryKind) (wire.Info, error) {
	return c.info, c.note("info "+string(kind), at, wire.Seen{})
}
func (c *fakeContents) Checksum(_ context.Context, at wire.Location, seen wire.Seen) (wire.Checksum, error) {
	return wire.Checksum{SHA256: "sum"}, c.note("checksum", at, seen)
}

func TestContentRoutes(t *testing.T) {
	const at = "/v1/connections/c_1/"
	for target, want := range map[string]string{
		"preview?path=a%20b": "preview  c_1:a b", "preview?path=a&size=3&mtime=2026-12-01T10:00:00.123456789Z": "preview  c_1:a 3 2026-12-01T10:00:00.123456789Z",
		"preview?path=a&version=v1": "preview v1 c_1:a", "content?path=a&from=1&to=5&size=5": "content c_1:a 1 5 5", "info?path=a": "info  c_1:a", "info?path=a&kind=folder": "info folder c_1:a",
		"checksum?path=a&size=3": "checksum c_1:a 3",
	} {
		f := newFixture()
		if w := f.do(http.MethodGet, at+target, "", nil); w.Code != http.StatusOK || f.contents.call != want {
			t.Errorf("%s: got %d and the call %q, want %q; %s", target, w.Code, f.contents.call, want, w.Body)
		}
		f = newFixture()
		f.contents.err = wire.Errorf(wire.CodeChanged, "another file, %s", password)
		w := f.do(http.MethodGet, at+target, "", nil)
		if failed := wantError(t, w, wire.CodeChanged); failed.Message != "another file, [redacted]" || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %q, %v", target, failed.Message, w.Header())
		}
	}
	for _, target := range []string{
		"preview?path=a&size=x", "preview?path=a&size=-1", "preview?path=a&mtime=2026-12-01T10:00:00Z", "preview?path=a&size=1&mtime=yesterday", "preview?path=a&version=", "preview?path=a&version=v&size=3",
		"preview?path=a&type=text/html", "preview?path=a&path=b", "preview?path=a&name=x.html", "content?path=a", "content?path=a&from=0", "content?path=a&from=0&to=x", "info?path=a&kind=page", "info?path=a&kind=link", "checksum?path=a&size=x",
	} {
		f := newFixture()
		if wantError(t, f.do(http.MethodGet, at+target, "", nil), wire.CodeBadRequest); f.contents.call != "" {
			t.Errorf("%s: the engine was asked: %s", target, f.contents.call)
		}
	}
}

// The bytes of a file come in an answer that is good for nothing but the script that has asked for them.
func TestBytesOfAFileAreSealedOff(t *testing.T) {
	const page = "<script>alert(1)</script>"
	for _, target := range []string{"preview?path=a", "content?path=a&from=0&to=5"} {
		f := newFixture()
		f.contents.content = page
		f.contents.shown = wire.Preview{Kind: wire.PreviewText, Refused: &wire.ErrorPayload{Code: wire.CodeNotSupported, Message: "said " + password}}
		w := f.do(http.MethodGet, "/v1/connections/c_1/"+target, "", nil)
		for name, want := range map[string]string{
			"Content-Type": "application/octet-stream", "Content-Disposition": "attachment", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store",
			"Content-Security-Policy": "default-src 'none'; sandbox; frame-ancestors 'none'", "X-Frame-Options": "DENY", "Cross-Origin-Resource-Policy": "same-origin",
			"Cross-Origin-Opener-Policy": "same-origin", "Access-Control-Allow-Origin": "", "ETag": "", "Last-Modified": "",
		} {
			if got := w.Header().Get(name); got != want {
				t.Errorf("%s: %s is %q, want %q", target, name, got, want)
			}
		}
		line, content, isThere := bytes.Cut(w.Body.Bytes(), []byte("\n"))
		if !isThere || !json.Valid(line) || line[0] != '{' || string(content) != page || bytes.Contains(line, []byte(password)) {
			t.Errorf("%s: the answer is %s", target, w.Body)
		}
		if strings.Contains(f.log.String(), "script") {
			t.Errorf("the file is in the log: %s", f.log.String())
		}
	}
}

// A page that somebody has got hold of sees previews, and cannot read the files of all servers.
func TestOnlyProgramsReadWholeFiles(t *testing.T) {
	f := newFixture()
	session := f.session(t)
	as := header("Authorization", "Bearer "+session)
	if w := f.do(http.MethodGet, "/v1/connections/c_1/preview?path=a", "", as); w.Code != http.StatusOK {
		t.Errorf("a preview: %d %s", w.Code, w.Body)
	}
	f.contents.call = ""
	failed := wantError(t, f.do(http.MethodGet, "/v1/connections/c_1/content?path=a&from=0&to=5", "", as), wire.CodeBadRequest)
	if f.contents.call != "" || !strings.HasSuffix(failed.Message, "use: filebridge cat ID:PATH") {
		t.Errorf("the call %q, %s", f.contents.call, failed.Message)
	}
}

func TestInfoHasNoSecret(t *testing.T) {
	f := newFixture()
	f.contents.info = wire.Info{Entry: wire.Entry{Name: "a"}, More: map[string]string{"note": "it is " + password}}
	w := f.do(http.MethodGet, "/v1/connections/c_1/info?path=a", "", nil)
	if body := w.Body.String(); !strings.Contains(body, `"note":"it is [redacted]"`) || !strings.Contains(body, `"hashes":{}`) {
		t.Errorf("the answer is %s", body)
	}

	// All of this is written by others, also the names, and a page has to show it.
	long := strings.Repeat("x", 50_000)
	more := map[string]string{password: "a", "a" + long: long}
	for n := range 100_000 {
		more[fmt.Sprintf("n%06d", n)] = "b"
	}
	f.contents.info = wire.Info{Type: long + password, More: more}
	w = f.do(http.MethodGet, "/v1/connections/c_1/info?path=a", "", nil)
	var got wire.Info
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Body.Len() > 20_000 || strings.Contains(w.Body.String(), password) || got.More["n000000"] != "b" || got.More["[...]"] != "99802 more" {
		t.Errorf("%v; %d bytes: %.200s, and %q", err, w.Body.Len(), w.Body, got.More["[...]"])
	}
}

// Whoever goes through a list leaves most previews before their answer. That is no fault of the engine, and does not belong among them in the log.
func TestLeavingAPreviewIsNoFault(t *testing.T) {
	for _, route := range []string{"preview", "info", "checksum"} {
		for _, hasLeft := range []bool{true, false} {
			f := newFixture()
			f.contents.err = context.Canceled
			f.do(http.MethodGet, "/v1/connections/c_1/"+route+"?path=a", "", func(r *http.Request) {
				ctx, leave := context.WithCancel(r.Context())
				if t.Cleanup(leave); hasLeft {
					leave()
				}
				*r = *r.WithContext(ctx)
			})
			if isFault := strings.Contains(f.log.String(), "level=ERROR"); isFault == hasLeft {
				t.Errorf("%s, the client has left: %t: the log is %s", route, hasLeft, f.log.String())
			}
		}
	}
}
