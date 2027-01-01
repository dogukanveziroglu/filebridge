package rcl

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
)

// told are the numbers that somebody has heard while a list has come.
type told []int64

func (n *told) hear(ctx context.Context) context.Context {
	return WithNews(ctx, func(names int64) { *n = append(*n, names) })
}

// want fails unless the numbers only grow, up to the last one.
func (n told) want(t *testing.T, what string, times int, last int64) {
	t.Helper()
	if len(n) < times || !slices.IsSorted(n) || len(slices.Compact(slices.Clone(n))) != len(n) || n[len(n)-1] != last {
		t.Errorf("%s: %d numbers, the last ones %v, want at least %d up to %d", what, len(n), n[max(0, len(n)-5):], times, last)
	}
}

// slowDAV answers with a folder of many files, a part of them at a time. rest is how long it does nothing before each part.
func slowDAV(t *testing.T, names, atOnce int, rest time.Duration) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		out := bufio.NewWriter(w)
		isFolder := func(name string) {
			fmt.Fprintf(out, `<D:response><D:href>%s</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, name)
		}
		fmt.Fprint(out, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">`)
		isFolder("/big/")
		for i := range names {
			if r.Header.Get("Depth") == "0" {
				break
			}
			if i%atOnce == 0 {
				_ = out.Flush()
				w.(http.Flusher).Flush()
				time.Sleep(rest)
			}
			fmt.Fprintf(out, `<D:response><D:href>/big/%d.txt</D:href><D:propstat><D:prop><D:getcontentlength>%d</D:getcontentlength><D:getlastmodified>Mon, 02 Jan 2023 03:04:05 GMT</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, i, i)
		}
		fmt.Fprint(out, `</D:multistatus>`)
		_ = out.Flush()
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A large folder takes much longer than an answer may take. As long as more names come, that is no reason to give up.
func TestListThatTakesLong(t *testing.T) {
	const limit = 400 * time.Millisecond
	r, s := testRuntime(t, func(l *limits) { l.call = limit })
	long := func(what, id, path string, want int, times int) {
		t.Helper()
		openInTime(t, r, id)
		var names told
		begin := time.Now()
		listing, err := r.List(names.hear(t.Context()), id, path)
		if err != nil || len(listing.Entries) != want {
			t.Errorf("%s: %d entries after %v, %v", what, len(listing.Entries), time.Since(begin), err)
			return
		}
		if took := time.Since(begin); took < 2*limit {
			t.Errorf("%s: it has only taken %v", what, took)
		}
		names.want(t, what, times, int64(want))
	}
	s.add("c_dav", "webdav", map[string]string{"url": slowDAV(t, 5000, 500, limit/4), "vendor": "other"})
	long("webdav", "c_dav", "big", 5000, 8)
	var watcher listWatcher
	if err := r.use(t.Context(), "c_dav", func(_ context.Context, f fs.Fs) error {
		watcher = httpClient(f, "srv", "c").Transport.(listWatcher)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("already received", func(t *testing.T) { checkReceivedList(t, watcher, limit) })

	root := t.TempDir()
	for i := range 1200 {
		path := filepath.Join(root, "big", fmt.Sprint(i))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	trustedServer(t, s, "c_sftp", testssh.Config{Dir: root, Links: testssh.Honest, OnNames: func(string, int64) { time.Sleep(limit / 4) }})
	long("sftp", "c_sftp", inBuiltIn(filepath.Join(root, "big")), 1200, 8)

	// If nothing comes any more, the limit counts.
	s.add("c_silent", "webdav", map[string]string{"url": slowDAV(t, 100, 100, 3*limit), "vendor": "other"})
	openInTime(t, r, "c_silent")
	_, err := r.List(t.Context(), "c_silent", "big")
	wantCode(t, err, wire.CodeRemoteTimeout)
}

// A whole answer can take longer to understand than a server may be silent.
// Feed a copy of the backend's watcher a complete response. A clock of
// our own makes the reads slow even on a fast machine.
func checkReceivedList(t *testing.T, w listWatcher, limit time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := withIdleLimit(t.Context(), limit)
		defer cancel()
		body := `<multistatus xmlns="DAV:">` + fmt.Sprintf(davFolder, "") + davMember("/dav/a", "200 OK") + "</multistatus>"
		w.next = roundTrip(func(req *http.Request) (*http.Response, error) {
			return say(req, http.StatusMultiStatus, body), nil
		})
		resp, err := w.RoundTrip(httptest.NewRequestWithContext(ctx, "PROPFIND", "/dav/", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var part [16]byte
		for range 10 {
			time.Sleep(limit / 4)
			if _, err := io.ReadFull(resp.Body, part[:]); err != nil {
				t.Fatal(err)
			}
			if ctx.Err() != nil {
				t.Fatalf("while reading the answer: %v", context.Cause(ctx))
			}
		}
		time.Sleep(limit)
		synctest.Wait()
		wantCode(t, context.Cause(ctx), wire.CodeRemoteTimeout)
	})
}

// Use the ordinary time limit for the full backend. With the race detector
// a single local step on 60,000 entries can outlast the short limit above.
func TestLargeWebDAVList(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_all", "webdav", map[string]string{"url": slowDAV(t, 60_000, 60_000, 0), "vendor": "other"})
	listing, err := r.List(t.Context(), "c_all", "big")
	if err != nil || !listing.Complete || len(listing.Entries) != 60_000 {
		t.Errorf("a list that comes at once: %d entries, complete %t, %v", len(listing.Entries), listing.Complete, err)
	}
}

// A store sends a list in pages. If it says of each that there is one more, and none of them has a name, that is no sign of life.
func TestPagesWithoutAnEnd(t *testing.T) {
	const limit = 400 * time.Millisecond
	r, s := testRuntime(t, func(l *limits) { l.call = limit })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("prefix") {
			time.Sleep(limit / 20)
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0"?><ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>more</NextContinuationToken></ListBucketResult>`)
	}))
	t.Cleanup(server.Close)
	s.add("c_s3", "s3", map[string]string{"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1"})
	openInTime(t, r, "c_s3")
	ctx, cancel := context.WithTimeout(t.Context(), 10*limit)
	defer cancel()
	_, err := r.List(ctx, "c_s3", "bucket/docs")
	if wantCode(t, err, wire.CodeRemoteTimeout); ctx.Err() != nil {
		t.Errorf("only somebody who had enough has ended the list: %v", err)
	}
}

// When nobody waits for a list any more, nobody wants to hear of names that come after all.
func TestNoNewsAfterTheEnd(t *testing.T) {
	const limit = 400 * time.Millisecond
	r, s := testRuntime(t, func(l *limits) { l.call = limit })
	root, came := t.TempDir(), make(chan bool, 1)
	if err := os.WriteFile(filepath.Join(root, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	trustedServer(t, s, "c_sftp", testssh.Config{Dir: root, Links: testssh.Honest, OnNames: func(string, int64) {
		time.Sleep(2 * limit)
		select {
		case came <- true:
		default:
		}
	}})
	openInTime(t, r, "c_sftp")
	var late atomic.Int64
	_, err := r.List(WithNews(t.Context(), func(names int64) { late.Store(names) }), "c_sftp", inBuiltIn(root))
	wantCode(t, err, wire.CodeRemoteTimeout)
	<-came
	time.Sleep(limit)
	if n := late.Load(); n != 0 {
		t.Errorf("heard of %d names after the end", n)
	}
}

// rclone says nothing about a folder of this computer before it has looked at each file in it.
func TestNewsOfALargeFolderHere(t *testing.T) {
	r, _ := testRuntime(t, nil)
	root := t.TempDir()
	const files = 4*1024 + 7
	for i := range files {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprint(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var names told
	at, ok := r.FromDisk(root)
	if !ok {
		t.Fatal(root)
	}
	listing, err := r.List(names.hear(t.Context()), at.Connection, at.Path)
	if err != nil || len(listing.Entries) != files {
		t.Fatalf("%d entries, %v", len(listing.Entries), err)
	}
	names.want(t, "here", 5, files)

	// Each of them is a sign of life, so a slow disk has all the time that it needs.
	ctx, cancel := withIdleLimit(t.Context(), 200*time.Millisecond)
	defer cancel()
	slow := &perThousand{Context: ctx}
	for range 8 {
		time.Sleep(50 * time.Millisecond)
		if err := slow.Err(); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if slow.Err() == nil {
		t.Error("a disk that says nothing has no limit")
	}

	// But a folder that never ends must not fill the memory with names.
	before := maxNames
	maxNames = 1500
	t.Cleanup(func() { maxNames = before })
	names = nil
	_, err = r.List(names.hear(t.Context()), at.Connection, at.Path)
	wantCode(t, err, wire.CodeRemoteError)
	names.want(t, "a folder with too many names", 2, 1025)
}

// An answer can end in the middle of a word at any place.
func TestCountOfMembers(t *testing.T) {
	const text = `<multistatus xmlns="DAV:"><response><href>/a</href></response><D:response xmlns:D="DAV:"><D:href>/a/response&gt;</D:href></D:response><lp1:response>
</lp1:response><responsedescription>no response></responsedescription></multistatus>`
	for name, in := range map[string]*members{
		"at once":      {Reader: strings.NewReader(text), ctx: t.Context()},
		"by the half":  {Reader: iotest.HalfReader(strings.NewReader(text)), ctx: t.Context()},
		"byte by byte": {Reader: iotest.OneByteReader(strings.NewReader(text)), ctx: t.Context()},
	} {
		if err := iotest.TestReader(in, []byte(text)); err != nil && !strings.Contains(err.Error(), "Seek") {
			t.Errorf("%s: %v", name, err)
		}
		if in.names != 3 {
			t.Errorf("%s: %d members", name, in.names)
		}
	}
}
