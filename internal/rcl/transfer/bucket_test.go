package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// bucketFor returns the bucket of a server, without a connection and without a try-out.
func bucketFor(_ testing.TB, server *s3test.Server) versioned {
	client := s3.New(s3.Options{
		BaseEndpoint: &server.URL, UsePathStyle: true, Region: "us-east-1",
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "tester", SecretAccessKey: "tester"}, nil
		}),
	})
	return &bucket{s3: &rcl.S3{Client: client}, name: s3test.Bucket, state: newBucketState()}
}

// Two of the requests go wrong. The caller has to hear of the one that can still arrive, also if the other one was first.
func TestRemoveSaysWhatCanStillArrive(t *testing.T) {
	server := s3test.Start(t)
	all := []stored{{key: "a", etag: server.Put("a", "1").ETag}, {key: "b", etag: server.Put("b", "2").ETag}}
	isAnswered := make(chan struct{})
	server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		switch r.Operation + " " + r.Key {
		case "DeleteObject a":
			time.AfterFunc(200*time.Millisecond, func() { close(isAnswered) })
			return s3test.Conflict
		case "DeleteObject b":
			<-isAnswered
			return s3test.Late
		}
		return s3test.None
	})
	s := bucketFor(t, server).(*bucket)
	s.state.oneByOne = true
	if _, _, err := s.remove(t.Context(), all); !isOnItsWay(err) {
		t.Errorf("got %v, which says that nothing can happen any more", err)
	}
}

// A page ends with a version that has the id "null", and somebody writes that anew before the next page. So it is on top by
// then, and what was above it comes once more. If that counted as older, an erase would delete it with the old ones.
func TestVersionsWhileOneIsWrittenAnew(t *testing.T) {
	server := s3test.Start(t)
	server.Put("b", "1")
	server.Set(func(w *s3test.Switches) { w.Versions, w.Page = s3test.Enabled, 4 })
	for _, key := range []string{"a", "b", "b", "c"} {
		server.Put(key, "2")
	}
	suspend(server)
	isNew := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.HTTP.URL.Query().Get("version-id-marker") == "null" && !isNew {
			isNew = true
			server.Put("b", "new")
		}
		return s3test.None
	})
	got := map[string][]string{}
	err := bucketFor(t, server).versions(t.Context(), "", func(all []stored) error {
		for _, v := range all {
			got[v.key] = append(got[v.key], v.version)
		}
		return nil
	})
	want := map[string][]string{}
	for key, all := range server.Versions() {
		for _, v := range all {
			want[key] = append(want[key], v.ID)
		}
	}
	if err != nil || !isNew || !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("got %q and %v, want %q", got, err, want)
	}
}

// The same happens to one name after the other. That is no server without a second page.
func TestVersionsWhileManyAreWrittenAnew(t *testing.T) {
	server := s3test.Start(t)
	const names = 2 * mostChanges
	for _, versions := range []s3test.Versioning{s3test.Never, s3test.Enabled} {
		server.Set(func(w *s3test.Switches) { w.Versions, w.Page = versions, 2 })
		for i := range names {
			server.Put(fmt.Sprint(i), string(versions))
		}
	}
	server.Put("last", "x")
	suspend(server)
	written := map[string]bool{}
	server.Fail(func(r s3test.Request) s3test.Fault {
		q := r.HTTP.URL.Query()
		if key := q.Get("key-marker"); q.Get("version-id-marker") == "null" && !written[key] {
			written[key] = true
			server.Put(key, "new")
		}
		return s3test.None
	})
	n := 0
	err := bucketFor(t, server).versions(t.Context(), "", func(all []stored) error {
		if n++; all[0].key != "last" && (len(all) != 2 || all[0].version != noVersion) {
			t.Errorf("got %+v", all)
		}
		return nil
	})
	if err != nil || n != names+1 || len(written) != names {
		t.Errorf("got %v after %d names, and %d of %d were written", err, n, len(written), names)
	}
}

// A server that always sends the first page is not asked for ever.
func TestVersionsWhereEveryPageIsTheFirst(t *testing.T) {
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions, w.Page = s3test.Enabled, 2 })
	for range 3 {
		server.Put("a", "x")
	}
	lists := 0
	deaf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lists++
		r.URL.RawQuery = "versions&encoding-type=url"
		server.ServeHTTP(w, r)
	}))
	defer deaf.Close()
	err := bucketFor(t, &s3test.Server{URL: deaf.URL}).versions(t.Context(), "", func([]stored) error { return nil })
	if wantCode(t, err, wire.CodeCannotMove); lists > 20 {
		t.Errorf("%d lists", lists)
	}
}

// A name of which every version is an old one was deleted without a marker. If the bucket was tried out and does set markers,
// something else is wrong there. And one list alone never says that about the whole bucket.
func TestVersionsWithoutALatestOne(t *testing.T) {
	for _, isTried := range []bool{false, true} {
		server := keeping(t, func(w *s3test.Switches) { w.NoMarkers = true })
		server.Put("a", "x")
		server.Delete("a")
		s := bucketFor(t, server).(*bucket)
		s.state.hadVersions = isTried
		err := s.versions(t.Context(), "", func([]stored) error { return nil })
		if isUnknown(err) == isTried || err == nil || s.state.noMarkers {
			t.Errorf("tried out: %v, got %v, no markers: %v", isTried, err, s.state.noMarkers)
		}
		server.DeleteVersion("a", server.Versions()["a"][0].ID)
		server.Put("a", "y")
		if err := s.versions(t.Context(), "", func([]stored) error { return nil }); err != nil {
			t.Errorf("tried out: %v, and the next list has the error %v", isTried, err)
		}
	}
}

// A server that deletes one file after the other needs some time for 1,000.
func TestDeletionOfManyMayTakeLonger(t *testing.T) {
	server := s3test.Start(t)
	s := bucketFor(t, server).(*bucket)
	d := deadlines{http.DefaultClient, map[string]time.Duration{}}
	s.s3.Client = s3.New(s.s3.Client.Options(), func(o *s3.Options) { o.HTTPClient = d })
	limit := func(n int) time.Duration {
		t.Helper()
		all := make([]stored, n)
		for i := range all {
			all[i] = stored{key: fmt.Sprint(i), etag: server.Put(fmt.Sprint(i), "").ETag}
		}
		if _, _, err := s.remove(t.Context(), all); err != nil {
			t.Fatal(err)
		}
		return d.each[http.MethodPost]
	}
	if one := limit(1); one > answersWithin+goesWithin {
		t.Errorf("one file may take %v", one)
	}
	// rclone gives up a silent connection after five minutes, and then nobody would hear of an answer.
	if many := limit(manyKeys); many < 4*time.Minute || many > 5*time.Minute-10*time.Second {
		t.Errorf("1,000 files may take %v", many)
	}
	// The call around it waits too, although nothing happens for longer than its own limit. To send the request needs a part of that.
	var err error
	for limit := time.Second; limit < 20*time.Second; limit *= 4 {
		server.FailAtOnce(func(r s3test.Request) s3test.Fault {
			if r.Operation == "DeleteObjects" {
				time.Sleep(2 * limit)
			}
			return s3test.None
		})
		etag := server.Put("a", "").ETag
		ctx, cancel := rcl.WithLimit(t.Context(), limit)
		_, _, err = s.remove(ctx, []stored{{key: "a", etag: etag}})
		if cancel(); err == nil {
			return
		}
	}
	t.Errorf("got %v", err)
}

// The texts of the library say nothing to a person.
func TestErrorsOfAStoreAreForPeople(t *testing.T) {
	// The reason for one of many files, which others put into a text of their own.
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Protected = []string{"a"} })
	_, refused, err := bucketFor(t, server).remove(t.Context(), []stored{{key: "a", etag: server.Put("a", "").ETag}})
	if why := refused["a"]; err != nil || !isForbidden(why) || why.Error() != `the server says "AccessDenied"` {
		t.Errorf("got %v, %v", why, err)
	}
	for _, answer := range []struct {
		status int
		code   string // or the whole answer
	}{{400, "ExpiredToken"}, {400, "InvalidArgument"}, {403, "AccessDenied"}, {403, "SignatureDoesNotMatch"}, {404, "NoSuchBucket"}, {500, "InternalError"}, {501, "NotImplemented"}, {503, "SlowDown"}, {507, "XMinioStorageFull"}, {200, "<html><body>sign in</body></html>"},
		{200, "<ListBucketResult><KeyCount>many</KeyCount></ListBucketResult>"}, {0, "no answer"}} {
		for _, versions := range []s3test.Versioning{s3test.Never, s3test.Enabled} {
			g, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.Versions = versions })
			f.server.Put("a", "content")
			for _, what := range []string{"versioning", "lifecycle", "prefix", "delete", http.MethodPut, "copy"} {
				var mu sync.Mutex
				f.answering(func(w http.ResponseWriter, r *http.Request) bool {
					mu.Lock()
					defer mu.Unlock()
					isCopy := r.Header.Get("X-Amz-Copy-Source") != ""
					if !about(r, what) && (r.Method != what || isCopy) && (what != "copy" || !isCopy) {
						return false
					}
					switch answer.status {
					case 0:
						panic(http.ErrAbortHandler)
					case http.StatusOK:
						_, _ = io.WriteString(w, answer.code)
					default:
						say(w, answer.status, answer.code)
					}
					return true
				})
				files := New(runtime)
				_, errStore := files.Store(t.Context(), g.at("a"))
				size, errSize := files.Size(t.Context(), g.at("a"), "", wire.OperationDelete)
				if size.Refused != nil {
					errStore = errors.Join(errStore, errors.New(size.Refused.Message))
				}
				q := relocates(t, g, f.server, "a", "b", "")
				q.files = files
				errs := []error{errStore, errSize, files.NewFolder(t.Context(), g.at("new "+what)), q.call(t.Context())}
				for _, text := range q.warnings {
					errs = append(errs, errors.New(text))
				}
				for i, err := range errs {
					if err == nil {
						continue
					}
					for _, raw := range []string{"operation error", "StatusCode", "RequestID", "api error", "send failed", "deserialization", f.url, "nobody needs"} {
						if strings.Contains(err.Error(), raw) {
							t.Errorf("%d %s for %s, number %d: got %v", answer.status, answer.code, what, i, err)
						}
					}
				}
				f.answering(nil)
				f.server.Delete("b")
				f.server.Put("a", "content")
			}
		}
	}
}
