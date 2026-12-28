package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeDrops notes the last call.
type fakeDrops struct {
	call    string
	content []byte
	err     error
}

func (d *fakeDrops) note(args ...any) error {
	d.call = strings.TrimSpace(fmt.Sprintln(args...))
	return d.err
}

func (d *fakeDrops) Create(_ context.Context, n wire.NewDrop) (wire.Drop, error) {
	text, _ := json.Marshal(n)
	return wire.Drop{ID: "d_1"}, d.note("create", string(text))
}
func (d *fakeDrops) Write(_ context.Context, id string, p wire.DropPiece, content []byte) error {
	d.content = content
	return d.note("write", id, p.N, p.Path, p.From, p.Size, p.MTime.UTC().Format(time.RFC3339Nano))
}
func (d *fakeDrops) MakeFolder(_ context.Context, id, path string) error {
	return d.note("folder", id, path)
}
func (d *fakeDrops) Send(_ context.Context, id string, files int) (wire.Transfer, error) {
	return wire.Transfer{ID: "t_1", Origin: "drop:" + id, Warnings: []string{"warning " + password}}, d.note("send", id, files)
}
func (d *fakeDrops) Delete(_ context.Context, id string) error { return d.note("delete", id) }

func content(n, path, from, size, mtime string) string {
	return "/v1/drops/d_1/content?" + url.Values{"n": {n}, "path": {path}, "from": {from}, "size": {size}, "mtime": {mtime}}.Encode()
}

func TestDropRoutes(t *testing.T) {
	const mtime = "2026-12-01T10:00:00.123Z"
	all := `{"target":{"connection":"c_1","path":"docs"},"target_has":"a","on_conflict":"skip","files":3,"bytes":1000}`
	binary := header("Content-Type", "application/octet-stream")
	for _, test := range []struct {
		method, target, body string
		change               func(*http.Request)
		status               int
		call                 string
	}{
		{"POST", "/v1/drops", all, nil, http.StatusCreated, "create " + all},
		{"PUT", content("3", "docs/ışık & x.txt", "5", "9", mtime), "\x00\xff{\n", binary, http.StatusNoContent, "write d_1 3 docs/ışık & x.txt 5 9 2026-12-01T10:00:00.123Z"},
		{"PUT", content("1", "empty", "0", "0", mtime), "", nil, http.StatusNoContent, "write d_1 1 empty 0 0 2026-12-01T10:00:00.123Z"},
		{"POST", "/v1/drops/d_1/folders", `{"path":"docs/none"}`, nil, http.StatusNoContent, "folder d_1 docs/none"},
		{"POST", "/v1/drops/d_1/send", `{"files":3}`, nil, http.StatusCreated, "send d_1 3"},
		{"DELETE", "/v1/drops/d_1", "", nil, http.StatusNoContent, "delete d_1"},
	} {
		f := newFixture()
		w := f.do(test.method, test.target, test.body, test.change)
		if w.Code != test.status || f.drops.call != test.call {
			t.Errorf("%s %s: got %d and the call %q, want %d and %q; %s", test.method, test.target, w.Code, f.drops.call, test.status, test.call, w.Body)
		}
		if test.method == "PUT" && string(f.drops.content) != test.body {
			t.Errorf("%s: the content is %q, want %q", test.target, f.drops.content, test.body)
		}
		if body := w.Body.String(); strings.Contains(test.target, "send") && (!strings.Contains(body, `"origin":"drop:d_1"`) || !strings.Contains(body, "warning [redacted]")) {
			t.Errorf("the transfer is %s", body)
		}
		f = newFixture()
		f.drops.err = wire.Errorf(wire.CodeNoRoom, "the disk is full")
		wantError(t, f.do(test.method, test.target, test.body, test.change), wire.CodeNoRoom)
	}
	if wire.CodeNoRoom.Status() != 507 {
		t.Errorf("no_room is %d", wire.CodeNoRoom.Status())
	}

	for name, target := range map[string]string{
		"no number": content("", "a", "0", "1", mtime), "a number that is none": content("1.5", "a", "0", "1", mtime), "no beginning": content("1", "a", "", "1", mtime),
		"no size": content("1", "a", "0", "", mtime), "no time": content("1", "a", "0", "1", ""), "milliseconds": content("1", "a", "0", "1", "1764583200000"),
		"something else": content("1", "a", "0", "1", mtime) + "&rest=true", "a name twice": content("1", "a", "0", "1", mtime) + "&path=b",
	} {
		f := newFixture()
		if wantError(t, f.do("PUT", target, "x", binary), wire.CodeBadRequest); f.drops.call != "" {
			t.Errorf("%s: the drops were called: %s", name, f.drops.call)
		}
	}
	// Whoever makes a transfer cannot say that it is from a drop.
	f := newFixture()
	wantError(t, f.do("POST", "/v1/transfers", `{"sources":[{"connection":"c_1","path":"a"}],"target":{"connection":"c_1","path":""},"origin":"drop:d_1"}`, nil), wire.CodeBadRequest)
}

// Only a piece of a file may be no JSON, and larger than other bodies.
func TestBodyOfAPiece(t *testing.T) {
	largest, binary := strings.Repeat("x", MaxPiece), header("Content-Type", "application/octet-stream")
	piece := content("1", "a", "0", "9999999", "2026-12-01T10:00:00Z")
	f := newFixture()
	if w := f.do("PUT", piece, largest, binary); w.Code != http.StatusNoContent || string(f.drops.content) != largest {
		t.Errorf("the largest piece: %d %s, and %d bytes have arrived", w.Code, w.Body, len(f.drops.content))
	}
	for name, test := range map[string]struct {
		method, target, body string
		change               func(*http.Request)
		code                 wire.Code
	}{
		"one byte too much":  {"PUT", piece, largest + "x", binary, wire.CodeBadRequest},
		"a piece as JSON":    {"PUT", piece, "{}", nil, wire.CodeBadRequest},
		"a form":             {"PUT", piece, "a=b", header("Content-Type", "application/x-www-form-urlencoded"), wire.CodeBadRequest},
		"bytes for others":   {"POST", "/v1/drops", "{}", binary, wire.CodeBadRequest},
		"a large other body": {"POST", "/v1/drops/d_1/send", `{"files":1` + strings.Repeat(" ", maxBody) + "}", nil, wire.CodeBadRequest},
		"another page": {"PUT", piece, "x", func(r *http.Request) {
			binary(r)
			r.Header.Set("Origin", "http://evil.example")
		}, wire.CodeBadOrigin},
		"no token": {"PUT", piece, "x", func(r *http.Request) {
			binary(r)
			r.Header.Del("Authorization")
		}, wire.CodeUnauthorized},
	} {
		f := newFixture()
		if wantError(t, f.do(test.method, test.target, test.body, test.change), test.code); f.drops.call != "" {
			t.Errorf("%s: the drops were called: %s", name, f.drops.call)
		}
	}
}

// A slow page has a minute for a piece. Without a token, nobody holds a connection for longer than before.
func TestTimeForAPiece(t *testing.T) {
	request := "PUT " + content("1", "a", "0", "100", "2026-12-01T10:00:00Z") + " HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/octet-stream\r\n"
	const body = "Content-Length: 100\r\n\r\n"
	for name, test := range map[string]struct {
		request string
		status  int
		after   time.Duration
	}{"with a token": {request + login + body, 400, time.Minute}, "without a token": {request + body, 401, 5 * time.Second}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				conn := newFixture().send(t, test.request)
				conn.SetReadDeadline(start.Add(24 * time.Hour))
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatal(err)
				}
				if took := time.Since(start); resp.StatusCode != test.status || took != test.after {
					t.Errorf("got %s after %v, want %d after %v", resp.Status, took, test.status, test.after)
				}
			})
		})
	}
}
