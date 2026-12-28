package rcl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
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

// This fails when rclone gives another name to its client or its options.
func TestS3Options(t *testing.T) {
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
		if err != nil || got.Client == nil || got.Connection != "c_plain" || got.InTheWay != "" || got.ACL != "" || got.KMSKey != "" || got.Payer != "" || got.MostParts != 10_000 || got.FirstLists || got.IsInRoot() {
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
			if err := b.Locate(ctx, path); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
		if n := asked.Load(); n != 2 {
			t.Errorf("%d questions for 2 buckets", n)
		}
		status = http.StatusUnauthorized
		if err := b.Locate(ctx, "other/a"); b.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("a wrong key: got %v", err)
		}
	})
}
