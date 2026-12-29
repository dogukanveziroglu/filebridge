package s3test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

func removeMany(ctx context.Context, c *s3.Client, objects []types.ObjectIdentifier, options ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	return c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: bucket, Delete: &types.Delete{Objects: objects}}, options...)
}

// What the bucket keeps no versions of is gone for good, although it says that it is Enabled.
func TestExceptions(t *testing.T) {
	s, c := start(t)
	s.Set(func(w *Switches) {
		w.Versions, w.ExcludedPrefixes, w.ExcludeFolders = Enabled, []string{"tmp/", "a&b"}, true
	})
	out, err := c.GetBucketVersioning(t.Context(), &s3.GetBucketVersioningInput{Bucket: bucket})
	if err != nil || out.Status != types.BucketVersioningStatusEnabled {
		t.Fatalf("got %+v, %v", out, err)
	}
	keys := map[string]bool{"tmp/a": false, "a&b": false, "photos/": false, "photos/a": true}
	for key := range keys {
		s.Put(key, "x")
	}
	for key, isKept := range keys {
		gone, err := c.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: bucket, Key: &key})
		if err != nil || aws.ToBool(gone.DeleteMarker) != isKept {
			t.Errorf("%s: got %+v, %v", key, gone, err)
		}
	}
	if got := s.Versions(); len(got) != 1 || len(got["photos/a"]) != 2 {
		t.Errorf("got %+v", got)
	}
	// MinIO does not say that about the markers of folders.
	s.Set(func(w *Switches) { w.ExcludedPrefixes, w.ExcludeFolders, w.NoFolderVersions = nil, false, true })
	s.Put("photos/", "")
	s.Delete("photos/")
	s.Put("tmp/a", "x")
	s.Delete("tmp/a")
	if got := s.Versions(); len(got) != 2 || len(got["tmp/a"]) != 2 {
		t.Errorf("got %+v", got)
	}
}

func TestRights(t *testing.T) {
	s, c := start(t)
	ctx, key := t.Context(), aws.String("k")
	s.Set(func(w *Switches) { w.Versions = Enabled })
	v := s.Put("k", "x")
	s.Put("rule/k", "x")
	head := func() error {
		_, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key})
		return err
	}
	for right, send := range map[string]func() error{
		"s3:GetBucketVersioning": func() error {
			_, err := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: bucket})
			return err
		},
		"s3:ListBucketVersions": func() error {
			_, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: bucket})
			return err
		},
		"s3:PutObject": func() error {
			_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("copy"), CopySource: source("k")})
			return err
		},
		"s3:GetObjectVersion": func() error {
			_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("copy"), CopySource: aws.String(*source("k") + "?versionId=" + v.ID)})
			return err
		},
		"s3:DeleteObject": func() error {
			_, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String("other")})
			return err
		},
		"s3:DeleteObjectVersion": func() error {
			_, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String("other"), VersionId: aws.String("v000009")})
			return err
		},
		"s3:GetObjectTagging": func() error {
			_, err := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: bucket, Key: key})
			return err
		},
		"s3:GetObjectVersionTagging": func() error {
			_, err := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: bucket, Key: key, VersionId: &v.ID})
			return err
		},
		"s3:PutObjectVersionTagging": func() error {
			_, err := c.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: bucket, Key: key, VersionId: &v.ID, Tagging: &types.Tagging{TagSet: []types.Tag{}}})
			return err
		},
	} {
		s.Set(func(w *Switches) { w.Denies = []string{right} })
		want(t, right, send(), "AccessDenied")
		want(t, "something else without "+right, head(), "")
		s.Set(func(w *Switches) { w.Denies = nil })
		want(t, "with "+right, send(), "")
	}

	// Each key of a deletion of many has an answer of its own.
	s.Set(func(w *Switches) { w.Protected = []string{"rule/"} })
	out, err := removeMany(ctx, c, []types.ObjectIdentifier{{Key: key}, {Key: aws.String("rule/k")}})
	if err != nil || len(out.Deleted) != 1 || *out.Deleted[0].Key != "k" || len(out.Errors) != 1 || *out.Errors[0].Key != "rule/k" || *out.Errors[0].Code != "AccessDenied" {
		t.Errorf("got %+v, %v", out, err)
	}
}

// A marker can hide what is locked, and nobody can delete it for good.
func TestLocks(t *testing.T) {
	s, c := start(t)
	ctx, key, until := t.Context(), aws.String("k"), time.Date(2100, 3, 3, 12, 0, 0, 0, time.UTC)
	s.Set(func(w *Switches) { w.Versions = Enabled })
	free := s.Put("k", "x")
	s.Set(func(w *Switches) { w.LockedUntil = until })
	v := s.Put("k", "y")
	out, err := c.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: bucket, Key: key, VersionId: &v.ID})
	if err != nil || !out.Retention.RetainUntilDate.Equal(until) {
		t.Errorf("got %+v, %v", out, err)
	}
	_, err = c.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: bucket, Key: key, VersionId: &free.ID})
	want(t, "one that is not locked", err, "NoSuchObjectLockConfiguration")
	for id, code := range map[string]string{v.ID: "AccessDenied", free.ID: "", "": ""} {
		in := &s3.DeleteObjectInput{Bucket: bucket, Key: key}
		if id != "" {
			in.VersionId = &id
		}
		_, err := c.DeleteObject(ctx, in)
		want(t, "a deletion of "+id, err, code)
	}
	if got := s.Versions()["k"]; len(got) != 2 || !got[0].IsMarker || got[1].ID != v.ID {
		t.Errorf("got %+v", got)
	}
}

func TestArchives(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	for key, change := range map[string]func(*Version){
		"cold":     func(v *Version) { v.Header = http.Header{"X-Amz-Storage-Class": {"GLACIER"}} },
		"restored": func(v *Version) { v.Header, v.Restored = http.Header{"X-Amz-Storage-Class": {"GLACIER"}}, true },
		"asleep": func(v *Version) {
			v.Header, v.IsAsleep = http.Header{"X-Amz-Storage-Class": {"INTELLIGENT_TIERING"}}, true
		},
		"own": func(v *Version) { v.Header = http.Header{"X-Amz-Storage-Class": {"OWN-TIER"}} },
	} {
		s.Put(key, "x")
		s.Change(key, change)
	}
	send := func(key string, class types.StorageClass) error {
		_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("copy of " + key), CopySource: source(key), StorageClass: class})
		return err
	}
	want(t, "one in an archive", send("cold", ""), "InvalidObjectState")
	want(t, "one in a tier that no list shows", send("asleep", ""), "InvalidObjectState")
	want(t, "one that is restored", send("restored", ""), "")
	want(t, "one in a class of the server", send("own", ""), "")
	want(t, "a class of the server in a request", send("own", "OWN-TIER"), "InvalidStorageClass")
	list, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket, OptionalObjectAttributes: []types.OptionalObjectAttributes{types.OptionalObjectAttributesRestoreStatus}})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range list.Contents {
		if (o.RestoreStatus != nil) != (*o.Key == "restored") {
			t.Errorf("%s: got %+v", *o.Key, o.RestoreStatus)
		}
	}
}

// Servers that know less than others.
func TestOtherServers(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	one := []types.ObjectIdentifier{{Key: aws.String("none")}}
	s.Set(func(w *Switches) { w.WantsMD5 = true })
	_, err := removeMany(ctx, c, one)
	want(t, "DeleteObjects without Content-MD5", err, "MissingContentMD5")
	_, err = removeMany(ctx, c, one, s3.WithAPIOptions(smithyhttp.AddContentChecksumMiddleware))
	want(t, "DeleteObjects with it", err, "")
	s.Set(func(w *Switches) { w.RefusesMany = true })
	_, err = removeMany(ctx, c, one)
	want(t, "DeleteObjects", err, "NotImplemented")

	s.Set(func(w *Switches) { w.RefusesMany, w.MostDeleted = false, 2 })
	_, err = removeMany(ctx, c, slices.Repeat(one, 3), s3.WithAPIOptions(smithyhttp.AddContentChecksumMiddleware))
	want(t, "DeleteObjects with one key too many", err, "MalformedXML")
	// One that looks at the ETag in a deletion of many, but not for one alone.
	wrong := aws.String(`"0"`)
	remove := func(key string) error {
		_, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: &key, IfMatch: wrong})
		return err
	}
	s.Put("d", "x")
	want(t, "DeleteObject", remove("d"), "PreconditionFailed")
	s.Set(func(w *Switches) { w.RefusesDeleted = true })
	want(t, "DeleteObject with a condition", remove("d"), "NotImplemented")
	s.Set(func(w *Switches) { w.RefusesDeleted, w.IgnoresDeletedAlone = false, true })
	many, err := removeMany(ctx, c, []types.ObjectIdentifier{{Key: aws.String("d"), ETag: wrong}}, s3.WithAPIOptions(smithyhttp.AddContentChecksumMiddleware))
	if err != nil || len(many.Errors) != 1 || remove("d") != nil {
		t.Errorf("got %+v, %v", many, err)
	}
	want(t, "a long name", remove(strings.Repeat("n", 1024)), "")
	want(t, "a name that is too long", remove(strings.Repeat("n", 1025)), "KeyTooLongError")

	s.Put("a", "x")
	up, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: bucket, Key: aws.String("b")})
	if err != nil {
		t.Fatal(err)
	}
	part := &s3.UploadPartCopyInput{Bucket: bucket, Key: aws.String("b"), UploadId: up.UploadId, PartNumber: aws.Int32(1), CopySource: source("a"), CopySourceIfMatch: aws.String("*")}
	s.Set(func(w *Switches) { w.RefusesPartSource = true })
	_, err = c.UploadPartCopy(ctx, part)
	want(t, "a part with a condition", err, "NotImplemented")
	part.CopySourceIfMatch = nil
	_, err = c.UploadPartCopy(ctx, part)
	want(t, "a part without one", err, "")

	head := &s3.HeadObjectInput{Bucket: bucket, Key: aws.String("a"), ChecksumMode: types.ChecksumModeEnabled}
	for _, isWithout := range []bool{false, true} {
		s.Set(func(w *Switches) { w.NoChecksums = isWithout })
		if out, err := c.HeadObject(ctx, head); err != nil || (out.ChecksumCRC64NVME == nil) != isWithout {
			t.Errorf("got %+v, %v", out, err)
		}
	}

	_, err = c.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: bucket})
	want(t, "a bucket without rules", err, "NoSuchLifecycleConfiguration")
	s.Set(func(w *Switches) {
		w.Rules = "<Rule><ID>old</ID><Status>Enabled</Status><Filter><Prefix></Prefix></Filter><NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration></Rule>"
	})
	rules, err := c.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: bucket})
	if err != nil || len(rules.Rules) != 1 || *rules.Rules[0].NoncurrentVersionExpiration.NoncurrentDays != 30 {
		t.Errorf("got %+v, %v", rules, err)
	}
}

func TestOtherLists(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	s.Set(func(w *Switches) { w.Versions, w.NoEncoding, w.OldestFirst = Enabled, true, true })
	for _, content := range []string{"1", "2", "3"} {
		s.Put("a b", content)
	}
	in := &s3.ListObjectVersionsInput{Bucket: bucket, EncodingType: types.EncodingTypeUrl, MaxKeys: aws.Int32(2)}
	out, err := c.ListObjectVersions(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if out.EncodingType != "" || len(out.Versions) != 2 || *out.Versions[0].Key != "a b" || *out.Versions[0].Size != 1 || *out.Versions[0].VersionId != "v000001" || *out.Versions[0].IsLatest {
		t.Fatalf("got %+v", out)
	}
	in.KeyMarker, in.VersionIdMarker = out.NextKeyMarker, out.NextVersionIdMarker
	if out, err = c.ListObjectVersions(ctx, in); err != nil || len(out.Versions) != 1 || *out.Versions[0].VersionId != "v000003" || !*out.Versions[0].IsLatest {
		t.Errorf("got %+v, %v", out, err)
	}
	s.Set(func(w *Switches) { w.NoEncoding, w.RawNext = false, true })
	in.KeyMarker, in.VersionIdMarker = nil, nil
	if out, err := c.ListObjectVersions(ctx, in); err != nil || out.EncodingType != types.EncodingTypeUrl || *out.Versions[0].Key != "a+b" || *out.NextKeyMarker != "a b" {
		t.Errorf("got %+v, %v", out, err)
	}
	s.Set(func(w *Switches) { w.Unsized = []string{"a"} })
	if out, err := c.ListObjectVersions(ctx, in); err != nil || out.Versions[0].Size != nil {
		t.Errorf("got %+v, %v", out, err)
	}
	s.Put("d", "x")
	if out, err := c.ListObjects(ctx, &s3.ListObjectsInput{Bucket: bucket}); err != nil || out.Contents[0].Size != nil || *out.Contents[1].Size != 1 {
		t.Errorf("got %+v, %v", out, err)
	}
	if out, err := c.ListObjects(ctx, &s3.ListObjectsInput{Bucket: bucket, EncodingType: types.EncodingTypeUrl, MaxKeys: aws.Int32(1)}); err != nil || *out.Contents[0].Key != "a+b" || *out.NextMarker != "a b" {
		t.Errorf("got %+v, %v", out, err)
	}
	s.Set(func(w *Switches) { w.NoNextPage = true })
	if out, err := c.ListObjectVersions(ctx, in); err != nil || !*out.IsTruncated || out.NextKeyMarker != nil {
		t.Errorf("got %+v, %v", out, err)
	}
	s.Set(func(w *Switches) { w.NoVersions = true })
	if out, err := c.ListObjectVersions(ctx, in); err != nil || len(out.Versions)+len(out.DeleteMarkers) > 0 {
		t.Errorf("got %+v, %v", out, err)
	}
	s.Put("c", "x")
	if out, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket, MaxKeys: aws.Int32(1)}); err != nil || !*out.IsTruncated || out.NextContinuationToken != nil {
		t.Errorf("got %+v, %v", out, err)
	}
}

func TestMoreFaults(t *testing.T) {
	for fault, code := range map[Fault]string{Denied: "AccessDenied", Broken: "InternalError", Conflict: "ConditionalRequestConflict", Hollow: "InternalError", Late: "none", Hangs: "none"} {
		s, c := start(t)
		s.Put("a", "x")
		s.Fail(func(Request) Fault { return fault })
		ctx, cancel := context.WithCancel(t.Context())
		if fault == Hangs {
			ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
		}
		_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("b"), CopySource: source("a")})
		cancel()
		want(t, "a copy", err, code)
		if got := s.Objects(); !maps.Equal(got, map[string]string{"a": "x"}) {
			t.Errorf("fault %d: got %q", fault, got)
		}
		s.Fail(nil)
		// What is late finds the server as it is by then.
		s.Put("a", "y")
		if n := s.Deliver(); (n == 1) != (fault == Late) || s.Objects()["b"] != map[bool]string{true: "y"}[fault == Late] {
			t.Errorf("fault %d: %d requests came late, and then there was %q", fault, n, s.Objects())
		}
	}
}

// A deletion hides the version on top, and the service does not say how.
func TestHiddenMarkers(t *testing.T) {
	for _, isSilent := range []bool{true, false} {
		s, c := start(t)
		s.Set(func(w *Switches) { w.Versions, w.SilentMarkers, w.NoMarkers = Enabled, isSilent, !isSilent })
		s.Put("k", "x")
		s.Put("many", "y")
		one, err := c.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String("k")})
		if err != nil || one.DeleteMarker != nil || one.VersionId != nil {
			t.Errorf("one: got %+v, %v", one, err)
		}
		many, err := removeMany(t.Context(), c, []types.ObjectIdentifier{{Key: aws.String("many")}})
		if err != nil || len(many.Deleted) != 1 || many.Deleted[0].DeleteMarker != nil {
			t.Errorf("many: got %+v, %v", many, err)
		}
		if left := s.Objects(); len(left) != 0 {
			t.Errorf("got %q", left)
		}
		out, err := c.ListObjectVersions(t.Context(), &s3.ListObjectVersionsInput{Bucket: bucket})
		if err != nil || len(out.Versions) != 2 || aws.ToBool(out.Versions[0].IsLatest) || len(out.DeleteMarkers) == 2 != isSilent {
			t.Errorf("silent %t: got %+v, %v", isSilent, out, err)
		}
	}
}

func TestPoorServers(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	s.Put("a", "x")
	s.Put("b", "x")
	s.Set(func(w *Switches) { w.OnlyFirst, w.Page, w.NoListETags = true, 1, true })
	page, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket})
	if err != nil || !aws.ToBool(page.IsTruncated) || page.NextContinuationToken != nil || len(page.Contents) != 1 || aws.ToString(page.Contents[0].ETag) != "" {
		t.Errorf("the second form of a list: got %+v, %v", page, err)
	}
	put := func(key string) (*s3.PutObjectOutput, error) {
		return c.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: &key})
	}
	if made, err := put("c"); err != nil || aws.ToString(made.ETag) == "" {
		t.Errorf("a new object: got %+v, %v", made, err)
	}
	s.Set(func(w *Switches) { w.NoETags = true })
	if made, err := put("c"); err != nil || aws.ToString(made.ETag) != "" {
		t.Errorf("a new object without an ETag: got %+v, %v", made, err)
	}
	// An object in parts replaces another one, but no upload with one request does.
	s.Set(func(w *Switches) { w.NoETags, w.IgnoresNewInParts, w.MostParts = false, true, 2 })
	_, err = c.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("b"), IfNoneMatch: aws.String("*")})
	want(t, "a name that is taken", err, "PreconditionFailed")
	begun, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: bucket, Key: aws.String("b")})
	if err != nil {
		t.Fatal(err)
	}
	part := func(number int32) (*s3.UploadPartCopyOutput, error) {
		return c.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: bucket, Key: aws.String("b"), UploadId: begun.UploadId, PartNumber: &number, CopySource: source("a")})
	}
	_, err = part(3)
	want(t, "the third of two parts", err, "InvalidArgument")
	first, err := part(1)
	if err != nil {
		t.Fatal(err)
	}
	end := &s3.CompleteMultipartUploadInput{Bucket: bucket, Key: aws.String("b"), UploadId: begun.UploadId, IfNoneMatch: aws.String("*"),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: first.CopyPartResult.ETag}}}}
	s.Set(func(w *Switches) { w.RefusesNewInParts = true })
	_, err = c.CompleteMultipartUpload(ctx, end)
	want(t, "the end of the parts with a condition", err, "NotImplemented")
	s.Set(func(w *Switches) { w.RefusesNewInParts = false })
	_, err = c.CompleteMultipartUpload(ctx, end)
	want(t, "the end of the parts", err, "")
	s.Set(func(w *Switches) { w.IsFull = true })
	_, err = put("d")
	want(t, "a full storage", err, "XMinioStorageFull")
	_, err = c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String("a")})
	want(t, "a deletion there", err, "")
}

// How servers that people run themselves differ from AWS.
func TestServersOfOthers(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	put := func(key string, ifNew bool) (version string, err error) {
		in := &s3.PutObjectInput{Bucket: bucket, Key: &key, Body: strings.NewReader("")}
		if ifNew {
			in.IfNoneMatch = aws.String("*")
		}
		out, err := c.PutObject(ctx, in)
		if err != nil {
			return "", err
		}
		return aws.ToString(out.VersionId), nil
	}

	s.Set(func(w *Switches) { w.RealFolders = true })
	s.Put("d/a", "x")
	_, err := put("d/", true)
	want(t, "the marker of a folder with something in it", err, "PreconditionFailed")
	_, err = put("d/", false)
	want(t, "the same without a condition", err, "")
	_, err = c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("e/"), CopySource: source("d/")})
	want(t, "a copy of a marker", err, "NoSuchKey")
	_, err = put("e/", true)
	want(t, "the marker of a new folder", err, "")

	s.Set(func(w *Switches) { *w = Switches{AnyVersion: true} })
	version, err := put("any", false)
	if err != nil || version == "" {
		t.Errorf("a version without versions: %q, %v", version, err)
	}
	if _, err := removeMany(ctx, c, []types.ObjectIdentifier{{Key: aws.String("any"), VersionId: aws.String("another one")}}); err != nil {
		t.Error(err)
	}
	if _, isThere := s.Objects()["any"]; isThere {
		t.Error("the server has looked at the version")
	}

	// Nobody hears anything about the name of an upload before it has ended.
	s.Set(func(w *Switches) { *w = Switches{LocksUploads: true} })
	body, end := io.Pipe()
	upload, err := http.NewRequest(http.MethodPut, s.URL+"/"+Bucket+"/locked", body)
	if err != nil {
		t.Fatal(err)
	}
	upload.Header.Set("If-None-Match", "*")
	uploaded, looked := make(chan error, 1), make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(upload)
		if err == nil {
			_ = resp.Body.Close()
		}
		uploaded <- err
	}()
	for isLocked := false; !isLocked; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		isLocked = s.locked["locked"] != nil
		s.mu.Unlock()
	}
	go func() {
		resp, err := http.Head(s.URL + "/" + Bucket + "/locked")
		if err != nil {
			looked <- 0
			return
		}
		_ = resp.Body.Close()
		looked <- resp.StatusCode
	}()
	select {
	case status := <-looked:
		t.Errorf("a look during the upload has got %d", status)
	case <-time.After(100 * time.Millisecond):
	}
	_, _ = io.WriteString(end, "x")
	_ = end.Close()
	if err := <-uploaded; err != nil {
		t.Error(err)
	}
	if status := <-looked; status != http.StatusOK {
		t.Errorf("a look after the upload has got %d", status)
	}

	s.Set(func(w *Switches) { *w = Switches{Versions: Suspended, NoNullID: true} })
	if version, err := put("null", false); version != "" || err != nil {
		t.Errorf("the server has named the version %q, %v", version, err)
	}

	s.Set(func(w *Switches) { *w = Switches{Versions: Enabled, MarkersFirst: true} })
	s.Put("mixed", "1")
	s.Delete("mixed")
	s.Put("mixed", "2")
	resp, err := http.Get(s.URL + "/" + Bucket + "?versions&prefix=mixed")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	list, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(regexp.MustCompile("<(DeleteMarker|Version)>").FindAllString(string(list), -1), ""); got != "<DeleteMarker><Version><Version>" {
		t.Errorf("the list has %s", got)
	}
	if all := s.Versions()["mixed"]; !(all[0].ID > all[1].ID && all[1].ID > all[2].ID) || !all[0].Time.Equal(all[2].Time) {
		t.Errorf("the versions are %+v", all)
	}
}
