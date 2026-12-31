package rcl

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/net/html"
)

// saying is a server that gives the same answer to everything.
func saying(t *testing.T, kind string, status int, answer string) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", kind)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return server
}

func fewNames(t *testing.T) {
	before := maxNames
	maxNames = 1000
	t.Cleanup(func() { maxNames = before })
}

// The memory that a list takes depends on what is in it, and can be a hundred times its length.
func TestListWithTooMuchInIt(t *testing.T) {
	fewNames(t)
	r, s := testRuntime(t, nil)
	const dav, long, many = `<multistatus xmlns="DAV:">`, "more than 1.05 MB about one name", "too many entries for one list"
	for name, c := range map[string]struct{ provider, answer, says string }{
		"an element with attributes": {"webdav", dav + `<response><href ` + strings.Repeat(`a="" `, 300_000), long},
		"the first of all":           {"webdav", `<multistatus xmlns="DAV:" ` + strings.Repeat(`a="" `, 300_000), long},
		"elements in each other":     {"webdav", dav + `<response><propstat>` + strings.Repeat(`<a>`, 400_000), long},
		"others in each other":       {"webdav", dav + strings.Repeat(`<a>`, 400_000), long},
		"too many":                   {"webdav", dav + strings.Repeat(`<response/>`, 1100), many},
		"keys with attributes":       {"s3", `<ListBucketResult><Contents ` + strings.Repeat(`a="" `, 900_000), long},
		"too many keys":              {"s3", `<ListBucketResult>` + strings.Repeat(`<Contents/>`, 400_000), many},
		"too many links":             {"http", strings.Repeat(`<a href="b">`, 1100), many},
		"a tag with attributes":      {"http", `<a ` + strings.Repeat(`a `, 9_000_000), "a piece of more than 16.8 MB"},
	} {
		t.Run(name, func(t *testing.T) {
			server := saying(t, "text/html", map[string]int{"webdav": http.StatusMultiStatus, "s3": http.StatusOK, "http": http.StatusOK}[c.provider], c.answer)
			options := map[string]string{"url": server.URL}
			if c.provider == "s3" {
				options = map[string]string{"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1"}
			}
			l, err := r.List(t.Context(), s.add("c_"+strings.ReplaceAll(name, " ", "_"), c.provider, options), "folder")
			if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, c.says) {
				t.Error(err)
			}
			if l.Complete || len(l.Entries) > 0 { // nobody may take it for an empty folder, or for all of one
				t.Errorf("%+v", l)
			}
		})
	}
}

// The first question is whether the root of a connection is a file.
func TestRootWithTooMuchInIt(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := saying(t, "text/xml", http.StatusMultiStatus, `<multistatus xmlns="DAV:"><response>`+strings.Repeat(`<a>`, 400_000))
	_ = s.Add(store.Connection{ID: "c_dav", Type: "webdav", Root: "folder", Options: map[string]string{"url": server.URL}})
	_, err := r.List(t.Context(), "c_dav", "")
	if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "about one name") {
		t.Error(err)
	}
}

// rclone finds the same links as in the page itself.
func TestLinksOfAPage(t *testing.T) {
	links := func(page []byte) (all []string) {
		tree, err := html.Parse(bytes.NewReader(page))
		if err != nil {
			t.Fatal(err)
		}
		for node := range tree.Descendants() {
			if node.Type != html.ElementNode || node.Data != "a" {
				continue
			}
			for _, a := range node.Attr {
				if a.Key == "href" {
					all = append(all, a.Val)
					break
				}
			}
		}
		return all
	}
	for _, page := range []string{
		`<html><head><title>Index of <a href="title"></title><style>a { b: c }</style><script>x = '<a href="script">'</script></head><body><table>
			<tr><td valign="top"><img src="/icons/back.gif" alt="[PARENTDIR]"></td><td><a href="/">Parent Directory</a></td></tr>
			<tr><td valign="top"><img src="/icons/text.gif" alt="[TXT]"></td><td><a class="b" href="a%20b.txt" href="other">a b.txt</a></td></tr></table></body></html>`,
		`<pre><A HREF='&quot;c&quot;&amp;d&lt;.txt'>c</A>  31-Dec-2026  5
			<a href=e.txt>e</a><!-- <a href="comment"> --><a name="f">f</a><a href="g/"/><b><i><a href="öğe.txt"><p>h<p>i`,
		`no page`, ``,
	} {
		short, lost, err := onlyLinks(nil, []byte(page))
		if err != nil || lost != nil {
			t.Fatal(err, lost)
		}
		if got, want := links(short), links([]byte(page)); !slices.Equal(got, want) {
			t.Errorf("%.40s: %q, and rclone finds %q", page, got, want)
		}
	}
}

func TestLongListsFit(t *testing.T) {
	fewNames(t)
	bucket := `<Bucket><Name>` + strings.Repeat("b", 3000) + `</Name></Bucket>`
	for _, list := range []string{
		`<ListAllMyBucketsResult><Owner><ID>1</ID></Owner><Buckets>` + strings.Repeat(bucket, 900) + `</Buckets></ListAllMyBucketsResult>`,
		`<ListBucketResult>` + strings.Repeat(`<Contents><Key>`+strings.Repeat("k", 1024)+`</Key></Contents>`, 1000) + `</ListBucketResult>`,
		`no list`, `<a><b></a>`, ``,
	} {
		if err := fit([]byte(list)); err != nil {
			t.Errorf("%.40s: %v", list, err)
		}
	}
}

// The library for S3 reads the reason of a refusal as a whole.
func TestRefusalWithoutAnEnd(t *testing.T) {
	r, s := testRuntime(t, nil)
	const most = 64 << 20
	var sent, requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
		for text := []byte(strings.Repeat("a", 1<<20)); sent.Load() < most; {
			n, err := w.Write(text)
			if sent.Add(int64(n)); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	s.add("c_s3", "s3", map[string]string{
		"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1",
	})
	if _, err := r.List(t.Context(), "c_s3", "bucket"); err == nil || sent.Load() >= most*requests.Load() {
		t.Errorf("%d requests have taken %d bytes: %v", requests.Load(), sent.Load(), err)
	}
}

// Only what is no file ends after maxAnswer.
func TestFilesOfAStoreAreWhole(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	server.Put("large.bin", strings.Repeat("a", maxAnswer+1000))
	s.add("c_s3", "s3", server.Options())
	err := r.Use(t.Context(), []string{"c_s3"}, func(ctx context.Context, all []*Backend) error {
		object, err := all[0].Fs.NewObject(ctx, s3test.Bucket+"/large.bin")
		if err != nil {
			return err
		}
		in, err := object.Open(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		if n, err := io.Copy(io.Discard, in); err != nil || n != maxAnswer+1000 {
			t.Errorf("%d bytes, %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

type answering func(req *http.Request) (*http.Response, error)

func (a answering) RoundTrip(req *http.Request) (*http.Response, error) { return a(req) }

func TestLongAnswersOfAStore(t *testing.T) {
	for _, c := range []struct {
		name, address string
		status, size  int
		length        int // of what comes
		err           error
	}{
		{"an answer", "/b?uploads", 200, maxAnswer, maxAnswer, nil},
		{"a long one", "/b?uploads", 200, maxAnswer + 1, maxAnswer, errLongAnswer},
		{"a long refusal", "/b/a?x-id=GetObject", 403, maxAnswer + 1, maxAnswer, nil},
		{"a file", "/b/a?x-id=GetObject", 200, maxAnswer + 1, maxAnswer + 1, nil},
		{"a list", "/b?list-type=2&prefix=", 200, maxAnswer + 1, maxAnswer + 1, nil},
	} {
		resp, err := shortAnswers{answering(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: c.status, Body: io.NopCloser(bytes.NewReader(make([]byte, c.size)))}, nil
		})}.RoundTrip(httptest.NewRequest(http.MethodGet, c.address, nil))
		if err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, resp.Body); n != int64(c.length) || err != c.err {
			t.Errorf("%s: %d bytes, %v", c.name, n, err)
		}
	}
}
