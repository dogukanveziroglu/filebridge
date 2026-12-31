package rcl

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"

	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// atLockedName opens an S3 connection without a network and calls look with it. An upload with the condition for one name is on its way
// there, and the connection has learned that the server locks such names. answer is the server.
func atLockedName(t *testing.T, r *Runtime, s *fakeStore, options map[string]string, root, name string, answer roundTrip, look func(ctx context.Context, f fs.Fs)) {
	t.Helper()
	all := map[string]string{"provider": "Other", "access_key_id": "id", "secret_access_key": obscure.MustObscure("s3-secret-1")}
	maps.Copy(all, options)
	id := fmt.Sprintf("c_%x", sha256.Sum256([]byte(t.Name())))
	if err := s.Add(store.Connection{ID: id, Label: id, Type: "s3", Root: root, Options: all}); err != nil {
		t.Fatal(err)
	}
	if err := r.use(t.Context(), id, func(ctx context.Context, f fs.Fs) error {
		kept := httpClient(f.(*s3.Fs), "srv").Transport.(listWatcher).next.(*keptParts).next.(*keptNames)
		address := ""
		kept.next = roundTrip(func(req *http.Request) (*http.Response, error) {
			address = req.URL.Host + req.URL.EscapedPath()
			return say(req, http.StatusNotFound, ""), nil
		})
		if _, err := f.NewObject(ctx, name); !errors.Is(err, fs.ErrorObjectNotFound) {
			return fmt.Errorf("a name that nobody has: got %v", err)
		}
		kept.next = answer
		kept.count(address, 1)
		kept.locks.Store(true)
		look(ctx, f)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func say(req *http.Request, status int, text string) *http.Response {
	return &http.Response{
		StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/xml"}},
		Body: io.NopCloser(strings.NewReader(text)), Request: req,
	}
}

func listOf(encoding string, isTruncated bool, keys ...string) string {
	list := fmt.Sprintf("<ListBucketResult><EncodingType>%s</EncodingType><IsTruncated>%t</IsTruncated>", encoding, isTruncated)
	for _, key := range keys {
		list += "<Contents><Key>" + key + "</Key><Size>5</Size><LastModified>2026-01-02T03:04:05.000Z</LastModified></Contents>"
	}
	return list + "</ListBucketResult>"
}

// The list has to be about the right bucket and the right name, wherever the connection has them.
func TestLastLookAsksForAListOfTheName(t *testing.T) {
	r, s := testRuntime(t, nil)
	const odd = "ü a+b%41&c=\"d\"<e>?#;\x01"
	path, host := map[string]string{"force_path_style": "true"}, map[string]string{"force_path_style": "false"}
	for name, test := range map[string]struct {
		options                map[string]string
		endpoint, root, name   string
		wantAddress, wantNamed string
	}{
		"bucket in the path":              {path, "https://store.example:9000", "", "bucket/a", "store.example:9000/bucket", "a"},
		"bucket in the root":              {path, "https://store.example/", "bucket", "a", "store.example/bucket", "a"},
		"no protocol":                     {path, "store.example", "bucket", "b/c/a", "store.example/bucket", "b/c/a"},
		"endpoint with a path":            {path, "https://store.example/s3/v1", "bucket", "a", "store.example/s3/v1/bucket", "a"},
		"bucket in the host":              {host, "https://store.example:9000", "", "bucket/a/b", "bucket.store.example:9000/", "a/b"},
		"bucket in the host, with a path": {host, "https://store.example/s3/", "bucket", "a", "bucket.store.example/s3/", "a"},
		"bucket with dots":                {host, "http://localhost:9", "my.own.bucket", "a", "localhost:9/my.own.bucket", "a"},
		"number as the host":              {host, "http://127.0.0.1:9", "bucket", "a", "127.0.0.1:9/bucket", "a"},
		"odd name":                        {path, "https://store.example", "bucket", odd, "store.example/bucket", odd},
		"odd name, bucket in the host":    {host, "https://store.example", "bucket", odd, "bucket.store.example/", odd},
		"first form of lists":             {map[string]string{"list_version": "1"}, "https://store.example", "bucket", "a", "store.example/bucket", "a"},
		"whoever asks pays":               {map[string]string{"requester_pays": "true"}, "https://store.example", "bucket", "a", "store.example/bucket", "a"},
	} {
		for _, isTaken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, taken %t", name, isTaken), func(t *testing.T) {
				options := map[string]string{"endpoint": test.endpoint}
				maps.Copy(options, test.options)
				server := func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodHead {
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					query := req.URL.Query()
					if address := req.URL.Host + req.URL.Path; address != test.wantAddress || query.Get("prefix") != test.wantNamed || query.Get("delimiter") != "" {
						t.Errorf("asked for %s, %q", address, query)
					}
					if payer := req.Header.Get("X-Amz-Request-Payer"); payer != "" != (test.options["requester_pays"] != "") {
						t.Errorf("the one who pays is %q", payer)
					}
					keys := []string{url.QueryEscape(test.wantNamed + ".txt")}
					if isTaken {
						keys = []string{url.QueryEscape(test.wantNamed)}
					}
					// Some servers also encode the beginning that they were asked for.
					about := "<ListBucketResult><Prefix>" + url.QueryEscape(test.wantNamed) + "</Prefix>"
					return say(req, http.StatusOK, strings.Replace(listOf("url", true, keys...), "<ListBucketResult>", about, 1)), nil
				}
				atLockedName(t, r, s, options, test.root, test.name, server, func(ctx context.Context, f fs.Fs) {
					if _, err := f.NewObject(LastLook(ctx), test.name); isTaken && err != nil || !isTaken && !errors.Is(err, fs.ErrorObjectNotFound) {
						t.Errorf("got %v", err)
					}
				})
			})
		}
	}
}

// If the server gives no list that says whether somebody has the name, the look ends as on a server that does not know the condition, and
// so does the next upload with one. An answer that got lost, or that comes from a gateway, says nothing. Then only the answer to the look itself counts, however late.
func TestLastLookWithoutAUsableList(t *testing.T) {
	r, s := testRuntime(t, nil)
	const denied = "<Error><Code>AccessDenied</Code></Error>"
	for name, test := range map[string]struct {
		status int
		list   string
		waits  bool
	}{
		"refused":                    {http.StatusForbidden, denied, false},
		"not known":                  {http.StatusNotImplemented, "<Error><Code>NotImplemented</Code></Error>", false},
		"empty answer":               {http.StatusOK, "", true},
		"sign-in page":               {http.StatusOK, "<html><body>Sign in</body></html>", true},
		"not all, and nothing in it": {http.StatusOK, listOf("url", true), false},
		"does not say whether all":   {http.StatusOK, "<ListBucketResult><Prefix>a%</Prefix></ListBucketResult>", false},
		"beginning ignored":          {http.StatusOK, listOf("url", true, "other"), false},
		"about another name":         {http.StatusOK, "<ListBucketResult><Prefix>b</Prefix><IsTruncated>false</IsTruncated></ListBucketResult>", false},
		"about a name like it":       {http.StatusOK, "<ListBucketResult><Prefix>a%25%25</Prefix><IsTruncated>false</IsTruncated></ListBucketResult>", false},
		"encoded without a word":     {http.StatusOK, listOf("", false, "a%25"), false}, // or this is another name
		"says encoded, but is not":   {http.StatusOK, listOf("url", false, "a%"), false},
		"broken gateway":             {http.StatusBadGateway, "", true},
		"too many questions":         {http.StatusTooManyRequests, "", true},
		"cut off":                    {http.StatusOK, listOf("url", false, "b")[:90], true},
		"no connection":              {0, "", true},
		"too slow":                   {http.StatusRequestTimeout, "", true},
		"too slow, as S3 says it":    {http.StatusBadRequest, "<Error><Code>RequestTimeout</Code></Error>", true},
		"wrong question":             {http.StatusBadRequest, "<Error><Code>InvalidArgument</Code></Error>", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := func(req *http.Request) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPut:
					return say(req, http.StatusOK, ""), nil
				case req.Method == http.MethodGet && test.status == 0:
					return nil, io.ErrUnexpectedEOF
				case req.Method == http.MethodGet:
					return say(req, test.status, test.list), nil
				case test.waits:
					time.Sleep(time.Minute) // The S3 library asks for some lists three times. Its last error must not count either.
					return say(req, http.StatusOK, ""), nil
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			atLockedName(t, r, s, map[string]string{"endpoint": "https://store.example"}, "bucket", "a%", server, func(_ context.Context, f fs.Fs) {
				kept := httpClient(f.(*s3.Fs), "srv").Transport
				synctest.Test(t, func(t *testing.T) { // with a clock that goes on only when everybody waits
					send := func(ctx context.Context, method, name, header string) int {
						req, err := http.NewRequestWithContext(ctx, method, "https://store.example/bucket/"+name, http.NoBody)
						if err != nil {
							t.Fatal(err)
						}
						req.Header.Set(header, "*")
						resp, err := kept.RoundTrip(req)
						if err != nil {
							t.Fatal(err)
						}
						_ = resp.Body.Close()
						return resp.StatusCode
					}
					want := http.StatusNotImplemented
					if test.waits {
						want = http.StatusOK
					}
					if got := send(LastLook(t.Context()), http.MethodHead, "a%25", "X-Other"); got != want {
						t.Errorf("the look gets %d, want %d", got, want)
					}
					if got := send(NewName(t.Context()), http.MethodPut, "b", "If-None-Match"); got != want {
						t.Errorf("the next upload with the condition gets %d, want %d", got, want)
					}
					if got := send(NewName(t.Context()), http.MethodPut, "b", "X-Other"); got != http.StatusOK {
						t.Errorf("the next upload without it gets %d", got)
					}
					if got := send(t.Context(), http.MethodPut, "b/", "If-None-Match"); got != http.StatusOK {
						t.Errorf("the marker of a folder gets %d", got) // for which nobody asks for a list
					}
				})
			})
		})
	}
}

// A large folder can need long for a list, so nothing cancels one that is on its way: the second is only for an answer that got lost.
func TestLastLookLetsASlowListEnd(t *testing.T) {
	r, s := testRuntime(t, nil)
	second := make(chan struct{})
	n := 0
	var mu sync.Mutex
	server := func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		mu.Lock()
		n++
		isFirst := n == 1
		if n == 2 {
			close(second)
		}
		mu.Unlock()
		if isFirst {
			select {
			case <-second:
				return say(req, http.StatusOK, listOf("url", false, "a")), nil
			case <-req.Context().Done():
			}
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	atLockedName(t, r, s, map[string]string{"endpoint": "https://store.example"}, "bucket", "a", server, func(ctx context.Context, f fs.Fs) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := f.NewObject(LastLook(ctx), "a"); err != nil {
			t.Errorf("got %v", err)
		}
	})
}

// A union reads the end of a small file before its uploads have begun. The question about the name can then be on its way a moment
// earlier than the upload that keeps the name from it.
func TestLastLookNoticesAnUploadThatBeginsLater(t *testing.T) {
	r, s := testRuntime(t, nil)
	const address = "store.example/bucket/a"
	var kept *keptNames
	server := func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		if kept.count(address, 0) == 0 {
			t.Error("nothing keeps the name yet, and there is a question for a list")
		}
		return say(req, http.StatusOK, listOf("url", false)), nil
	}
	atLockedName(t, r, s, map[string]string{"endpoint": "https://store.example"}, "bucket", "a", server, func(_ context.Context, f fs.Fs) {
		kept = httpClient(f.(*s3.Fs), "srv").Transport.(listWatcher).next.(*keptParts).next.(*keptNames)
		kept.count(address, -1)
		synctest.Test(t, func(t *testing.T) { // with a clock that goes on only when everybody waits
			go func() {
				time.Sleep(secondQuestion + secondQuestion/8) // when the look has seen once that there is no upload yet
				kept.count(address, 1)
			}()
			ctx, cancel := context.WithTimeout(LastLook(t.Context()), 30*time.Second)
			defer func() { cancel(); time.Sleep(2 * lateAnswer) }() // the question to the server ends too
			req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+address, nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp, err := kept.RoundTrip(req); err != nil || resp.StatusCode != http.StatusNotFound {
				t.Errorf("got %+v, %v", resp, err)
			}
		})
	})
}

// A server that does not know the question itself has said nothing about the condition, which the next uploads need.
func TestLastLookThatIsNotKnown(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut {
			return say(req, http.StatusOK, ""), nil
		}
		return say(req, http.StatusNotImplemented, ""), nil
	}
	atLockedName(t, r, s, map[string]string{"endpoint": "https://store.example"}, "bucket", "a", server, func(ctx context.Context, f fs.Fs) {
		transport := httpClient(f.(*s3.Fs), "srv").Transport
		transport.(listWatcher).next.(*keptParts).next.(*keptNames).locks.Store(false) // or it would begin with the list
		look := LastLook(ctx)
		if _, err := f.NewObject(look, "a"); err == nil || errors.Is(err, fs.ErrorObjectNotFound) || httpStatus(err) != 0 || Unanswered(look) == nil {
			t.Errorf("got %v", err) // with that status, the file would be sent again without the condition
		}
		req, err := http.NewRequestWithContext(NewName(ctx), http.MethodPut, "https://store.example/bucket/b", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("If-None-Match", "*")
		if resp, err := transport.RoundTrip(req); err != nil || resp.StatusCode != http.StatusOK {
			t.Errorf("the next upload with the condition: got %+v, %v", resp, err)
		}
	})
}

// rclone says "not found" about a name if the server does not allow the question. Only the server can say that a name is free, and what
// it has said last counts.
func TestUnansweredLook(t *testing.T) {
	r, s := testRuntime(t, nil)
	for name, test := range map[string]struct {
		statuses []int
		want     int
	}{
		"free":             {[]int{404}, 0},
		"taken":            {[]int{200}, 0},
		"not allowed":      {[]int{405}, 405},
		"refused":          {[]int{403}, 403},
		"busy, then free":  {[]int{503, 404}, 0},
		"busy, then no":    {[]int{503, 403}, 403},
		"no answer at all": {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			n := 0
			server := func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				defer mu.Unlock()
				if n++; len(test.statuses) > 0 {
					return say(req, test.statuses[min(n, len(test.statuses))-1], ""), nil
				}
				return nil, errors.New("the wire is cut")
			}
			atLockedName(t, r, s, map[string]string{"endpoint": "https://store.example"}, "bucket", "a", server, func(ctx context.Context, f fs.Fs) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				look := LastLook(ctx)
				_, _ = f.NewObject(look, "b")
				if err := Unanswered(look); (err != nil) != (test.want != 0 || test.statuses == nil) || httpStatus(err) != test.want {
					t.Errorf("got %v", err)
				}
			})
		})
	}
	if err := Unanswered(t.Context()); err != nil {
		t.Errorf("without a look: got %v", err)
	}
}

// The parts of an upload can be on their way for long after the last look. So right before the request that gives it the name, there is
// one more question, with what the connection needs to be allowed to ask. If nobody has the name, that request goes on.
func TestLookBeforeAnUploadInPartsEnds(t *testing.T) {
	r, s := testRuntime(t, nil)
	encrypted := map[string]string{"sse_customer_algorithm": "AES256", "sse_customer_key": strings.Repeat("k", 32), "requester_pays": "true"}
	for name, test := range map[string]struct {
		options   map[string]string
		ctx       func(context.Context) context.Context
		status    int // the answer to the question
		want      int // and to the request, or 0 for an error
		questions int
	}{
		"free":            {nil, NewName, http.StatusNotFound, http.StatusOK, 1},
		"taken":           {nil, NewName, http.StatusOK, http.StatusPreconditionFailed, 1},
		"no answer":       {nil, NewName, http.StatusServiceUnavailable, 0, 1}, // whoever has sent the request tries it again
		"own key":         {encrypted, NewName, http.StatusOK, http.StatusPreconditionFailed, 1},
		"not a new name":  {nil, func(ctx context.Context) context.Context { return ctx }, http.StatusOK, http.StatusOK, 0},
		"no endpoint":     {map[string]string{"endpoint": "", "provider": "AWS", "region": "us-east-1"}, NewName, http.StatusOK, http.StatusOK, 0},
		"another address": {map[string]string{"endpoint": "https://other.example"}, NewName, http.StatusOK, http.StatusOK, 0},
	} {
		t.Run(name, func(t *testing.T) {
			options := map[string]string{"endpoint": "https://store.example"}
			maps.Copy(options, test.options)
			questions := 0
			server := func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost {
					return say(req, http.StatusOK, ""), nil
				}
				questions++
				if address := req.URL.Host + req.URL.Path; req.Method != http.MethodHead || address != "store.example/bucket/b c" {
					t.Errorf("%s %s", req.Method, address)
				}
				has := req.Header.Get("X-Amz-Server-Side-Encryption-Customer-Key") != "" && req.Header.Get("X-Amz-Server-Side-Encryption-Customer-Key-Md5") != "" &&
					req.Header.Get("X-Amz-Server-Side-Encryption-Customer-Algorithm") == "AES256" && req.Header.Get("X-Amz-Request-Payer") == "requester"
				if has != (test.options["requester_pays"] != "") {
					t.Errorf("asked with %v", req.Header)
				}
				return say(req, test.status, ""), nil
			}
			atLockedName(t, r, s, options, "bucket", "a", server, func(ctx context.Context, f fs.Fs) {
				const address = "https://store.example/bucket/b%20c?uploadId=1"
				req, err := http.NewRequestWithContext(test.ctx(ctx), http.MethodPost, address, strings.NewReader("<parts/>"))
				if err != nil {
					t.Fatal(err)
				}
				got := 0
				resp, err := httpClient(f.(*s3.Fs), "srv").Transport.RoundTrip(req)
				if err == nil {
					got = resp.StatusCode
					_ = resp.Body.Close()
				}
				if got != test.want || questions != test.questions {
					t.Errorf("got %d (%v) after %d questions", got, err, questions)
				}
			})
		})
	}
}

// Only the last look at the name of an upload gets an answer that is made of a list. Whoever wants to know more about a file has to hear
// it from the server, and Amazon, which needs no endpoint, keeps nobody waiting.
func TestOtherQuestionsAreNoList(t *testing.T) {
	r, s := testRuntime(t, nil)
	other := map[string]string{"endpoint": "https://store.example"}
	for name, test := range map[string]struct {
		options map[string]string
		ctx     func(context.Context) context.Context
		name    string
	}{
		"no last look":       {other, func(ctx context.Context) context.Context { return ctx }, "a"},
		"no upload to it":    {other, LastLook, "b"},
		"no endpoint at all": {map[string]string{"provider": "AWS", "region": "us-east-1"}, LastLook, "a"},
	} {
		t.Run(name, func(t *testing.T) {
			server := func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodHead {
					t.Errorf("%s %s", req.Method, req.URL)
				}
				return say(req, http.StatusOK, ""), nil
			}
			atLockedName(t, r, s, test.options, "bucket", "a", server, func(ctx context.Context, f fs.Fs) {
				if _, err := f.NewObject(test.ctx(ctx), test.name); err != nil {
					t.Errorf("got %v", err)
				}
			})
		})
	}
}

// The question to the server may go on after the upload, but not for ever.
func TestLastLookEndsWithItsCall(t *testing.T) {
	r, s := testRuntime(t, nil)
	for name, isFree := range map[string]bool{"no answer": false, "a list has answered": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked, ended := make(chan struct{}), make(chan struct{})
			server := func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodHead && isFree {
					return say(req, http.StatusOK, listOf("url", false)), nil
				}
				if req.Method == http.MethodHead {
					close(asked)
					defer close(ended)
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			atLockedName(t, r, s, map[string]string{"endpoint": "https://store.example"}, "bucket", "a", server, func(ctx context.Context, f fs.Fs) {
				httpClient(f.(*s3.Fs), "srv").Transport.(listWatcher).next.(*keptParts).next.(*keptNames).locks.Store(false)
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				if !isFree {
					go func() { <-asked; cancel() }()
				}
				if _, err := f.NewObject(LastLook(ctx), "a"); isFree != errors.Is(err, fs.ErrorObjectNotFound) {
					t.Errorf("got %v", err)
				}
				cancel()
				select {
				case <-ended:
				case <-time.After(20 * time.Second):
					t.Error("the question goes on")
				}
			})
		})
	}
}
