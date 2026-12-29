package rcl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	rclone "github.com/rclone/rclone/backend/s3"
)

// withS3 calls fn with a backend for the server of s3test.
func withS3(t *testing.T, r *Runtime, id string, fn func(ctx context.Context, b *Backend)) {
	t.Helper()
	if err := r.UseSoon(t.Context(), id, func(ctx context.Context, b *Backend) error {
		fn(ctx, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// This fails when rclone gives another name to its client or its options, or to what listedTime reads.
func TestS3Options(t *testing.T) {
	if field, _ := reflect.TypeFor[rclone.Object]().FieldByName("lastModified"); field.Type != reflect.TypeFor[time.Time]() {
		t.Errorf("lastModified is %v", field.Type)
	}
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	add := func(id string, more map[string]string) {
		options := server.Options()
		for name, value := range more {
			options[name] = value
		}
		s.add(id, "s3", options)
	}
	add("c_plain", nil)
	add("c_all", map[string]string{"acl": "private", "server_side_encryption": "aws:kms", "sse_kms_key_id": "k", "requester_pays": "true", "copy_cutoff": "7Mi", "max_upload_parts": "50", "list_version": "1"})
	withS3(t, r, "c_plain", func(_ context.Context, b *Backend) {
		got, err := b.S3()
		if client, err := b.Locate(t.Context(), s3test.Bucket); err != nil || client == nil {
			t.Errorf("got the client %v, %v", client, err)
		}
		if err != nil || got.Connection != "c_plain" || got.InTheWay != "" || got.ACL != "" || got.KMSKey != "" || got.Payer != "" || got.MostParts != 10_000 || got.FirstLists || got.IsInRoot() {
			t.Errorf("got %+v, %v", got, err)
		}
		for path, want := range map[string][2]string{"photos/a/b": {"photos", "a/b"}, "photos": {"photos", ""}, "photos/a//b": {"photos", "a//b"}, "photos/a/␁": {"photos", "a/\x01"}} {
			if bucket, key := got.Key(path); [2]string{bucket, key} != want {
				t.Errorf("%s: got %q %q, want %q", path, bucket, key, want)
			}
		}
	})
	withS3(t, r, "c_all", func(_ context.Context, b *Backend) {
		got, err := b.S3()
		if err != nil || got.ACL != "private" || got.Encryption != "aws:kms" || got.KMSKey != "k" || got.Payer != "requester" || got.PartsFrom != 7<<20 || got.MostParts != 50 || !got.FirstLists {
			t.Errorf("got %+v, %v", got, err)
		}
	})
	s.add("c_disk", "local", nil)
	withS3(t, r, "c_disk", func(_ context.Context, b *Backend) {
		if got, err := b.S3(); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("a disk: got %+v, %v", got, err)
		}
	})
}

// rclone asks once for each bucket, and an answer that denies the list is one too.
func TestLocate(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	var asked atomic.Int64
	status := http.StatusForbidden
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		asked.Add(1)
		if !strings.HasPrefix(req.URL.Query().Get("prefix"), "fb-nothing") {
			t.Errorf("got %s", req.URL)
		}
		if strings.HasPrefix(req.URL.Path, "/"+s3test.Bucket) {
			server.ServeHTTP(w, req)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<Error><Code>AccessDenied</Code></Error>"))
	}))
	defer own.Close()
	options := server.Options()
	options["endpoint"] = own.URL
	s.add("c_s3", "s3", options)
	withS3(t, r, "c_s3", func(ctx context.Context, b *Backend) {
		for _, path := range []string{s3test.Bucket + "/a", s3test.Bucket + "/b/c", "secret/a", "secret/b"} {
			if _, err := b.Locate(ctx, path); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
		if n := asked.Load(); n != 2 {
			t.Errorf("%d questions for 2 buckets", n)
		}
		status = http.StatusUnauthorized
		if _, err := b.Locate(ctx, "other/a"); b.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("a wrong key: got %v", err)
		}
	})
}

// Somebody has the folder with the name that nobody should have, and a lot is in it.
func TestLocateReadsOnePage(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Page = 100 }) // as many as rclone hands on at a time
	for i := range 500 {
		server.Put(fmt.Sprint("fb-nothing/", i), "")
	}
	s.add("c_s3", "s3", server.Options())
	withS3(t, r, "c_s3", func(ctx context.Context, b *Backend) {
		server.Requests()
		if _, err := b.Locate(ctx, s3test.Bucket+"/a"); err != nil {
			t.Error(err)
		}
		if n := server.Requests(); n["ListObjectsV2"] != 1 || len(n) != 1 {
			t.Errorf("got the requests %v, want one list", n)
		}
	})
}

// inTheWest lets a connection to Amazon end in a server of the test. That says to everybody who comes with another region that the
// bucket is in the west of Europe. first is called before each such answer to a list, with its number.
func inTheWest(b *Backend, server *s3test.Server, first func(n int64)) {
	var number atomic.Int64
	httpClient(b.Fs.(*rclone.Fs), "srv").Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		out := httptest.NewRecorder()
		if strings.Contains(req.Header.Get("Authorization"), "/eu-west-1/s3/") {
			req = req.Clone(req.Context())
			req.URL.Path, req.Body = "/"+s3test.Bucket+req.URL.Path, http.NoBody // the bucket is in the name of the host there
			server.ServeHTTP(out, req)
			return out.Result(), nil
		}
		if req.Method == http.MethodGet {
			first(number.Add(1))
		}
		out.Header().Set("X-Amz-Bucket-Region", "eu-west-1")
		out.WriteHeader(http.StatusMovedPermanently)
		if req.Method != http.MethodHead {
			_, _ = out.WriteString("<Error><Code>PermanentRedirect</Code><Message>The bucket is elsewhere.</Message></Error>")
		}
		return out.Result(), nil
	})
}

// Several files are the first ones in a bucket of another region, and the user looks at it at the same time. rclone changes the region
// for one of them, and tells all others that nothing is to be done.
func TestLocateSideBySide(t *testing.T) {
	old := turnWithin
	turnWithin = time.Minute // nobody is silent here, however slow the computer is
	defer func() { turnWithin = old }()
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	server.Put("a", "x")
	for _, id := range []string{"c_calls", "c_list"} {
		_ = s.Add(store.Connection{ID: id, Label: id, Type: "s3", Root: s3test.Bucket,
			Options: map[string]string{"provider": "AWS", "access_key_id": "tester", "secret_access_key": "tester"}})
	}
	withS3(t, r, "c_calls", func(ctx context.Context, b *Backend) {
		inTheWest(b, server, func(int64) { time.Sleep(20 * time.Millisecond) }) // so that all of them ask before the first answer
		before, _ := b.S3()
		var calls sync.WaitGroup
		for range 4 {
			calls.Go(func() {
				_, _ = b.S3()
				client, err := b.Locate(ctx, "a")
				if err == nil {
					_, err = client.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String(s3test.Bucket), Key: aws.String("a")})
				}
				if err != nil {
					t.Error(err)
				}
			})
		}
		calls.Wait()
		if after, _ := b.S3(); after.ID != before.ID {
			t.Error("the connection counts as another one")
		}
	})
	withS3(t, r, "c_list", func(ctx context.Context, b *Backend) {
		inTheWest(b, server, func(n int64) {
			if n == 1 {
				if _, err := b.Fs.List(ctx, ""); err != nil {
					t.Error(err)
				}
			}
		})
		if _, err := b.Locate(ctx, "a"); err != nil {
			t.Errorf("beside a list: %v", err)
		}
	})
}

// The first question gets no answer. Those who come meanwhile do not wait for it, or not for long.
func TestLocateBehindASilentOne(t *testing.T) {
	oldLimit, oldTurn := locatesWithin, turnWithin
	defer func() { locatesWithin, turnWithin = oldLimit, oldTurn }()
	turnWithin = time.Millisecond
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	var asked atomic.Int64
	isSilent, goesOn := make(chan struct{}), make(chan struct{})
	server.Fail(func(s3test.Request) s3test.Fault {
		if asked.Add(1) == 1 {
			close(isSilent)
			return s3test.Hangs
		}
		return s3test.None
	})
	s.add("c_s3", "s3", server.Options())
	withS3(t, r, "c_s3", func(ctx context.Context, b *Backend) {
		silent, stop := context.WithCancel(ctx)
		var first sync.WaitGroup
		first.Go(func() {
			if _, err := b.Locate(silent, s3test.Bucket+"/a"); err == nil {
				t.Error("the silent one has found something")
			}
		})
		<-isSilent
		var others sync.WaitGroup
		for _, path := range []string{s3test.Bucket + "/a", s3test.Bucket + "/b", "another/a", "one more/a"} {
			others.Go(func() {
				if _, err := b.Locate(ctx, path); err != nil {
					t.Errorf("%s: %v", path, err)
				}
			})
		}
		others.Wait()
		stop()
		first.Wait()

		isSilent, locatesWithin = make(chan struct{}), 50*time.Millisecond
		asked.Store(0)
		if _, err := b.Locate(ctx, "silent/a"); wire.CodeOf(err) != wire.CodeRemoteTimeout {
			t.Errorf("got %v", err)
		}
		locatesWithin = oldLimit
		if _, err := b.Locate(ctx, "silent/a"); err != nil {
			t.Errorf("after that: %v", err)
		}
	})
	// Where rclone can change the region, they ask one after another.
	_ = s.Add(store.Connection{ID: "c_west", Label: "c_west", Type: "s3", Root: s3test.Bucket,
		Options: map[string]string{"provider": "AWS", "access_key_id": "tester", "secret_access_key": "tester"}})
	withS3(t, r, "c_west", func(ctx context.Context, b *Backend) {
		isSilent := make(chan struct{})
		inTheWest(b, server, func(n int64) {
			if n == 1 {
				close(isSilent)
				<-goesOn
			}
		})
		var first sync.WaitGroup
		first.Go(func() {
			if _, err := b.Locate(ctx, "a"); err != nil {
				t.Errorf("a late answer: %v", err)
			}
		})
		<-isSilent
		if _, err := b.Locate(ctx, "a"); err != nil {
			t.Errorf("behind a silent one: %v", err)
		}
		close(goesOn)
		first.Wait()
	})
}
