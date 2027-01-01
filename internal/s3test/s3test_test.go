package s3test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

var bucket = aws.String(Bucket)

// start returns a server and the client of the Go library for it, which sends every request once.
func start(t *testing.T) (*Server, *s3.Client) {
	s := Start(t)
	return s, s3.New(s3.Options{
		BaseEndpoint: &s.URL, UsePathStyle: true, Region: "us-east-1", Retryer: aws.NopRetryer{},
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "tester", SecretAccessKey: "tester"}, nil
		}),
	})
}

// codeOf is what an answer says, "" for a success, and "none" if there was no answer.
func codeOf(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode()
	}
	return "none"
}

func want(t *testing.T, what string, err error, code string) {
	t.Helper()
	if got := codeOf(err); got != code {
		t.Errorf("%s: got %q (%v), want %q", what, got, err, code)
	}
}

func source(key string) *string { return aws.String(Bucket + "/" + url.PathEscape(key)) }

// Somebody can rest in the middle of a file, as with a film. How much of it is under way then is another thing on each system.
func TestNobodyWaitsForASlowReader(t *testing.T) {
	s, c := start(t)
	s.Put("film", strings.Repeat("x", 64<<20))
	s.Put("other", "hello")
	film, err := c.GetObject(t.Context(), &s3.GetObjectInput{Bucket: bucket, Key: aws.String("film")})
	if err != nil {
		t.Fatal(err)
	}
	defer film.Body.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: aws.String("other")})
	want(t, "another file", err, "")
}

func TestObjects(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	put, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("d//a+b %.txt"), Body: strings.NewReader("hello"), ContentType: aws.String("text/x-own"),
		CacheControl: aws.String("max-age=7"), Metadata: map[string]string{"colour": "blue"}, StorageClass: types.StorageClassStandardIa, Tagging: aws.String("team=red")})
	want(t, "PutObject", err, "")
	if err != nil || put.VersionId != nil {
		t.Fatalf("got %+v", put)
	}
	from := "d//a+b %.txt"
	look := func(key string) *s3.HeadObjectOutput {
		t.Helper()
		head, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: &key, ChecksumMode: types.ChecksumModeEnabled})
		if err != nil {
			t.Fatal(err)
		}
		return head
	}
	copied, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("copy"), CopySource: source(from)})
	if err != nil || *copied.CopyObjectResult.ETag != *put.ETag {
		t.Fatalf("CopyObject: got %+v, %v", copied, err)
	}
	// Everything goes along but the class.
	for key, class := range map[string]types.StorageClass{from: types.StorageClassStandardIa, "copy": ""} {
		head := look(key)
		if *head.ETag != `"5d41402abc4b2a76b9719d911017c592"` || *head.ContentLength != 5 || *head.ContentType != "text/x-own" || *head.CacheControl != "max-age=7" ||
			head.Metadata["colour"] != "blue" || head.StorageClass != class || aws.ToString(head.ChecksumCRC64NVME) == "" {
			t.Errorf("%s: got %+v", key, head)
		}
		tags, err := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: bucket, Key: &key})
		if err != nil || len(tags.TagSet) != 1 || *tags.TagSet[0].Key != "team" || *tags.TagSet[0].Value != "red" {
			t.Errorf("%s: got the tags %+v, %v", key, tags, err)
		}
		// The library compares what it reads with the checksum.
		get, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: &key, ChecksumMode: types.ChecksumModeEnabled})
		if err != nil {
			t.Fatal(err)
		}
		if text, err := io.ReadAll(get.Body); string(text) != "hello" || err != nil {
			t.Errorf("%s: got %q, %v", key, text, err)
		}
	}
	part, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: aws.String("copy"), Range: aws.String("bytes=1-2")})
	if err != nil {
		t.Fatal(err)
	}
	if text, err := io.ReadAll(part.Body); string(text) != "el" || err != nil {
		t.Errorf("a part: got %q, %v", text, err)
	}
	_, err = c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: &from})
	want(t, "DeleteObject", err, "")
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: &from})
	want(t, "a look at what is gone", err, "NotFound")
	_, err = c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("x"), CopySource: source(from)})
	want(t, "a copy of what is gone", err, "NoSuchKey")
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("other"), Key: aws.String("copy")})
	want(t, "another bucket", err, "NotFound")
	_, err = c.GetObjectAcl(ctx, &s3.GetObjectAclInput{Bucket: bucket, Key: aws.String("copy")})
	want(t, "something that nobody has built", err, "NotImplemented")
	if got := s.Objects(); !maps.Equal(got, map[string]string{"copy": "hello"}) {
		t.Errorf("got %q", got)
	}
}

func TestConditions(t *testing.T) {
	nothing, wrong := aws.String("*"), aws.String(`"0"`)
	for name, test := range map[string]struct {
		ignores func(*Switches)
		send    func(ctx context.Context, c *s3.Client) error
		after   map[string]string // if the server ignores the condition
	}{
		"a new object": {func(w *Switches) { w.IgnoresNew = true }, func(ctx context.Context, c *s3.Client) error {
			_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("a"), Body: strings.NewReader("new"), IfNoneMatch: nothing})
			return err
		}, map[string]string{"a": "new", "b": "2"}},
		"a copy": {func(w *Switches) { w.IgnoresNew = true }, func(ctx context.Context, c *s3.Client) error {
			_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("a"), CopySource: source("b"), IfNoneMatch: nothing})
			return err
		}, map[string]string{"a": "2", "b": "2"}},
		"the original of a copy": {func(w *Switches) { w.IgnoresSource = true }, func(ctx context.Context, c *s3.Client) error {
			_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("c"), CopySource: source("b"), CopySourceIfMatch: wrong})
			return err
		}, map[string]string{"a": "1", "b": "2", "c": "2"}},
		"a deletion": {func(w *Switches) { w.IgnoresDeleted = true }, func(ctx context.Context, c *s3.Client) error {
			_, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String("a"), IfMatch: wrong})
			return err
		}, map[string]string{"b": "2"}},
		"a deletion of many": {func(w *Switches) { w.IgnoresDeleted = true }, func(ctx context.Context, c *s3.Client) error {
			out, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: bucket, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a"), ETag: wrong}}}})
			if err == nil && len(out.Errors) == 1 {
				return &smithy.GenericAPIError{Code: *out.Errors[0].Code}
			}
			return err
		}, map[string]string{"b": "2"}},
	} {
		s, c := start(t)
		s.Put("a", "1")
		s.Put("b", "2")
		want(t, name, test.send(t.Context(), c), "PreconditionFailed")
		if got := s.Objects(); !maps.Equal(got, map[string]string{"a": "1", "b": "2"}) {
			t.Errorf("%s: got %q", name, got)
		}
		s.Set(test.ignores)
		want(t, name+", ignored", test.send(t.Context(), c), "")
		if got := s.Objects(); !maps.Equal(got, test.after) {
			t.Errorf("%s, ignored: got %q", name, got)
		}
	}

	// What keeps its conditions does what it was asked for.
	s, c := start(t)
	a, b := s.Put("a", "1"), s.Put("b", "2")
	_, err := c.CopyObject(t.Context(), &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("c"), CopySource: source("a"), CopySourceIfMatch: &a.ETag, IfNoneMatch: nothing})
	want(t, "a copy", err, "")
	out, err := c.DeleteObjects(t.Context(), &s3.DeleteObjectsInput{Bucket: bucket, Delete: &types.Delete{Objects: []types.ObjectIdentifier{
		{Key: aws.String("a"), ETag: &a.ETag}, {Key: aws.String("b"), ETag: &b.ETag}, {Key: aws.String("<none>")}}}})
	if err != nil || len(out.Deleted) != 3 || len(out.Errors) != 0 || *out.Deleted[2].Key != "<none>" || out.Deleted[0].DeleteMarker != nil {
		t.Errorf("DeleteObjects: got %+v, %v", out, err)
	}
	if got := s.Objects(); !maps.Equal(got, map[string]string{"c": "1"}) {
		t.Errorf("got %q", got)
	}

	s.Put("a", "1")
	s.Fail(func(Request) Fault { return OneBusy })
	out, err = c.DeleteObjects(t.Context(), &s3.DeleteObjectsInput{Bucket: bucket, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a")}, {Key: aws.String("c")}}}})
	if err != nil || len(out.Deleted) != 1 || len(out.Errors) != 1 || *out.Errors[0].Key != "a" || *out.Errors[0].Code != "SlowDown" {
		t.Errorf("DeleteObjects without time for one: got %+v, %v", out, err)
	}
	if got := s.Objects(); !maps.Equal(got, map[string]string{"a": "1"}) {
		t.Errorf("got %q", got)
	}
	// That is not the fault of a request before it that comes late.
	for _, fault := range []Fault{Late, OneBusy} {
		s.Fail(func(Request) Fault { return fault })
		_, _ = removeMany(t.Context(), c, []types.ObjectIdentifier{{Key: aws.String("a")}})
	}
	if n := s.Deliver(); n != 1 || len(s.Objects()) > 0 {
		t.Errorf("%d requests came late, and then there was %q", n, s.Objects())
	}
}

func TestVersions(t *testing.T) {
	for _, test := range []struct {
		versions Versioning
		status   types.BucketVersioningStatus
		id       string // of the marker
		left     []string
	}{
		{Never, "", "", nil},
		{Enabled, types.BucketVersioningStatusEnabled, "v000005", []string{"v000005 ", "v000004 new", "v000002 b", "null a"}},
		// The marker has taken the place of what was last written.
		{Suspended, types.BucketVersioningStatusSuspended, "null", []string{"null ", "v000002 b"}},
	} {
		s, c := start(t)
		ctx := t.Context()
		s.Put("k", "a")
		if test.versions != Never {
			s.Set(func(w *Switches) { w.Versions = Enabled })
			s.Put("k", "b")
			s.Put("other", "x")
		}
		s.Set(func(w *Switches) { w.Versions = test.versions })
		state, err := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: bucket})
		if err != nil || state.Status != test.status {
			t.Errorf("%q: got the status %+v, %v", test.versions, state, err)
		}
		v := s.Put("k", "new")
		gone, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: bucket, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("k"), ETag: &v.ETag}}}})
		if err != nil || len(gone.Deleted) != 1 || aws.ToString(gone.Deleted[0].DeleteMarkerVersionId) != test.id || aws.ToBool(gone.Deleted[0].DeleteMarker) != (test.id != "") {
			t.Fatalf("%q: got %+v, %v", test.versions, gone, err)
		}
		var left []string
		for _, v := range s.Versions()["k"] {
			left = append(left, v.ID+" "+v.Content)
		}
		if !slices.Equal(left, test.left) {
			t.Errorf("%q: got %q, want %q", test.versions, left, test.left)
		}
		if _, isThere := s.Objects()["k"]; isThere {
			t.Errorf("%q: it can still be seen", test.versions)
		}
		if test.versions == Never {
			continue
		}
		_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: aws.String("k")})
		want(t, "what is hidden", err, "NoSuchKey")
		_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: aws.String("k"), VersionId: &test.id})
		want(t, "a marker", err, "MethodNotAllowed")
		copied, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: bucket, Key: aws.String("back"), CopySource: aws.String(*source("k") + "?versionId=v000002")})
		if err != nil || s.Objects()["back"] != "b" || aws.ToString(copied.VersionId) == "" {
			t.Errorf("%q: a copy of a version: got %+v, %v", test.versions, copied, err)
		}
		// Without the marker, what is below it is there again.
		out, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String("k"), VersionId: &test.id})
		if err != nil || !aws.ToBool(out.DeleteMarker) || *out.VersionId != test.id {
			t.Errorf("%q: got %+v, %v", test.versions, out, err)
		}
		if below := strings.Fields(test.left[1])[1]; s.Objects()["k"] != below {
			t.Errorf("%q: got %q, want %q", test.versions, s.Objects()["k"], below)
		}
	}
}

// listed reads all pages of a list.
func listed(t *testing.T, c *s3.Client, form, prefix string) (keys, versions []string) {
	t.Helper()
	ctx, encoded, isURL := t.Context(), types.EncodingTypeUrl, true
	name := func(text *string) string {
		if !isURL {
			return *text
		}
		plain, err := url.QueryUnescape(*text)
		if err != nil {
			t.Fatal(err)
		}
		return plain
	}
	var after, token, id *string
	for range 100 {
		var isCut *bool
		var objects []types.Object
		switch form {
		case "ListObjects":
			out, err := c.ListObjects(ctx, &s3.ListObjectsInput{Bucket: bucket, Prefix: &prefix, Marker: after, EncodingType: encoded})
			if err != nil {
				t.Fatal(err)
			}
			objects, isCut, isURL = out.Contents, out.IsTruncated, out.EncodingType == encoded
		case "ListObjectsV2":
			out, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: &prefix, ContinuationToken: token, EncodingType: encoded})
			if err != nil {
				t.Fatal(err)
			}
			objects, isCut, token, isURL = out.Contents, out.IsTruncated, out.NextContinuationToken, out.EncodingType == encoded
		default:
			out, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: bucket, Prefix: &prefix, KeyMarker: after, VersionIdMarker: id, EncodingType: encoded})
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range out.Versions {
				versions = append(versions, fmt.Sprint(name(v.Key), " ", *v.VersionId, " false ", *v.IsLatest, " ", *v.Size, " ", *v.ETag))
			}
			for _, v := range out.DeleteMarkers {
				versions = append(versions, fmt.Sprint(name(v.Key), " ", *v.VersionId, " true ", *v.IsLatest))
			}
			isCut, id = out.IsTruncated, out.NextVersionIdMarker
			if *isCut {
				after = aws.String(name(out.NextKeyMarker))
			}
		}
		for _, o := range objects {
			keys = append(keys, name(o.Key))
			after = aws.String(name(o.Key))
		}
		if !*isCut {
			slices.Sort(versions) // the library has put versions and markers into two lists
			return keys, versions
		}
	}
	t.Fatalf("%s has no end", form)
	return nil, nil
}

func TestPages(t *testing.T) {
	s, c := start(t)
	s.Set(func(w *Switches) { w.Versions = Enabled })
	names := []string{"d/", "d/a//b", "d/a+b", "d/a b", "d/100%", "d/line\nbreak", "d/ü", "d/<&>", "d/\x01", "d/\u00e9", "d/e\u0301", "d/x/y"}
	var versions []string
	for i, name := range names {
		for n := range i%4 + 1 {
			s.Put(name, fmt.Sprint(name, n))
		}
		if i%3 == 0 {
			s.Delete(name)
			s.Put(name, "again")
		}
	}
	s.Put("d", "not in it")
	s.Put("e", "not in it")
	s.Put("d/hidden", "x")
	s.Delete("d/hidden")
	for key, all := range s.Versions() {
		for i, v := range all {
			switch {
			case !strings.HasPrefix(key, "d/"):
			case v.IsMarker:
				versions = append(versions, fmt.Sprint(key, " ", v.ID, " true ", i == 0))
			default:
				versions = append(versions, fmt.Sprint(key, " ", v.ID, " false ", i == 0, " ", len(v.Content), " ", v.ETag))
			}
		}
	}
	slices.Sort(names)
	slices.Sort(versions)
	for _, page := range []int{0, 1, 2, 3, 7} {
		s.Set(func(w *Switches) { w.Page = page })
		for _, form := range []string{"ListObjects", "ListObjectsV2"} {
			if keys, _ := listed(t, c, form, "d/"); !slices.Equal(keys, names) {
				t.Errorf("%s, %d on a page: got %q, want %q", form, page, keys, names)
			}
		}
		s.Requests()
		if _, got := listed(t, c, "ListObjectVersions", "d/"); !slices.Equal(got, versions) {
			t.Errorf("%d on a page: got %q, want %q", page, got, versions)
		}
		if n := s.Requests()["ListObjectVersions"]; page != 0 && n != (len(versions)+page-1)/page {
			t.Errorf("%d versions came on %d pages of %d", len(versions), n, page)
		}
	}
}

// Only the answer itself says what is on top of what.
func TestOrderOfVersions(t *testing.T) {
	s, _ := start(t)
	s.Set(func(w *Switches) { w.Versions = Enabled })
	var want []string
	for _, key := range []string{"a", "b"} {
		s.Put(key, "1")
		s.Delete(key)
		s.Put(key, "2")
		s.Put(key, "3")
		s.Delete(key)
		for _, v := range s.Versions()[key] {
			want = append(want, fmt.Sprintf("<Key>%s</Key><VersionId>%s</VersionId>", key, v.ID))
		}
	}
	resp, err := http.Get(s.URL + "/" + Bucket + "?versions")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := regexp.MustCompile("<Key>[^<]*</Key><VersionId>[^<]*</VersionId>").FindAllString(string(body), -1); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// With a delimiter, which programs use that show one folder, what is below it comes as one name.
func TestFolders(t *testing.T) {
	s, c := start(t)
	for _, key := range []string{"a", "d/1", "d/2", "d/e/3", "e/4", "z"} {
		s.Put(key, key)
	}
	for _, page := range []int{0, 1, 2} {
		s.Set(func(w *Switches) { w.Page = page })
		for prefix, want := range map[string]string{"": "a [d/] [e/] z", "d/": "d/1 d/2 [d/e/]"} {
			var got []string
			pages := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: &prefix, Delimiter: aws.String("/")})
			for pages.HasMorePages() {
				out, err := pages.NextPage(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				for _, o := range out.Contents {
					got = append(got, *o.Key)
				}
				for _, p := range out.CommonPrefixes {
					got = append(got, "["+*p.Prefix+"]")
				}
			}
			slices.SortFunc(got, func(a, b string) int { return strings.Compare(strings.Trim(a, "[]"), strings.Trim(b, "[]")) })
			if text := strings.Join(got, " "); text != want {
				t.Errorf("%q, %d on a page: got %s, want %s", prefix, page, text, want)
			}
		}
	}
}

func TestParts(t *testing.T) {
	s, c := start(t)
	ctx := t.Context()
	from := s.Put("big", "0123456789")
	begin := func() *string {
		t.Helper()
		out, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: bucket, Key: aws.String("copy"), ContentType: aws.String("text/x-own"),
			Metadata: map[string]string{"colour": "blue"}, Tagging: aws.String("team=red")})
		if err != nil {
			t.Fatal(err)
		}
		return out.UploadId
	}
	part := func(id *string, number int32, of, etag string) (types.CompletedPart, error) {
		out, err := c.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: bucket, Key: aws.String("copy"), UploadId: id, PartNumber: &number,
			CopySource: source("big"), CopySourceRange: &of, CopySourceIfMatch: &etag})
		if err != nil {
			return types.CompletedPart{}, err
		}
		return types.CompletedPart{PartNumber: &number, ETag: out.CopyPartResult.ETag}, nil
	}
	id := begin()
	one, err := part(id, 1, "bytes=0-6", from.ETag)
	want(t, "the first part", err, "")
	two, err := part(id, 2, "bytes=7-9", from.ETag)
	want(t, "the second part", err, "")
	_, err = part(id, 3, "bytes=7-10", from.ETag)
	want(t, "more than there is", err, "InvalidArgument")
	_, err = part(id, 3, "bytes=0-9", `"0"`)
	want(t, "a part of something else", err, "PreconditionFailed")
	end := func(id *string, parts ...types.CompletedPart) error {
		_, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: bucket, Key: aws.String("copy"), UploadId: id, IfNoneMatch: aws.String("*"),
			MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
		return err
	}
	want(t, "the wrong order", end(id, two, one), "InvalidPartOrder")
	s.Put("copy", "somebody else")
	want(t, "a name that is taken", end(id, one, two), "PreconditionFailed")
	s.Delete("copy")
	s.Set(func(w *Switches) { w.SmallestPart = 8 })
	want(t, "a first part of 7 bytes", end(id, one, two), "EntityTooSmall")
	s.Set(func(w *Switches) { w.SmallestPart = 7 })
	if got := s.Unfinished(); !slices.Equal(got, []string{"copy"}) {
		t.Errorf("got %q", got)
	}
	want(t, "the end", end(id, one, two), "")
	want(t, "the end once more", end(id, one, two), "NoSuchUpload")
	v := s.Versions()["copy"][0]
	if v.Content != "0123456789" || !strings.HasSuffix(v.ETag, `-2"`) || v.Header.Get("Content-Type") != "text/x-own" || v.Header.Get("X-Amz-Meta-Colour") != "blue" || v.Tags != "team=red" {
		t.Errorf("got %+v", v)
	}
	id = begin()
	_, err = c.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: bucket, Key: aws.String("copy"), UploadId: id})
	want(t, "AbortMultipartUpload", err, "")
	if got := s.Unfinished(); len(got) != 0 {
		t.Errorf("got %q", got)
	}
}

func TestFaults(t *testing.T) {
	s, c := start(t)
	var seen []string
	s.Fail(func(r Request) Fault {
		seen = append(seen, fmt.Sprint(r.Number, " ", r.Operation, " ", r.Key))
		switch r.Number {
		case 1:
			return Busy
		case 2:
			s.Put("c", "somebody else") // right before the request
			return Lost
		}
		return None
	})
	put := func(key string) error {
		_, err := c.PutObject(t.Context(), &s3.PutObjectInput{Bucket: bucket, Key: &key, Body: strings.NewReader("x")})
		return err
	}
	want(t, "busy", put("a"), "SlowDown")
	want(t, "lost", put("b"), "none")
	want(t, "fine", put("d"), "")
	if want := []string{"1 PutObject a", "2 PutObject b", "3 PutObject d"}; !slices.Equal(seen, want) {
		t.Errorf("got %q, want %q", seen, want)
	}
	if got, want := s.Objects(), (map[string]string{"b": "x", "c": "somebody else", "d": "x"}); !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := s.Requests(), (map[string]int{"PutObject": 3}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Requests come at once, and a function that counts them needs no lock. One that waits for another request has to say so.
func TestFaultsOfRequestsAtOnce(t *testing.T) {
	s, c := start(t)
	puts := func(n int) {
		var all sync.WaitGroup
		for i := range n {
			all.Go(func() {
				if _, err := c.PutObject(t.Context(), &s3.PutObjectInput{Bucket: bucket, Key: aws.String(fmt.Sprint(i)), Body: strings.NewReader("x")}); err != nil {
					t.Error(err)
				}
			})
		}
		all.Wait()
	}
	n := 0
	s.Fail(func(Request) Fault {
		before := n
		time.Sleep(time.Millisecond) // the others come meanwhile
		if n = before + 1; n == 20 { // and those that come after this one are asked nothing
			s.Fail(nil)
		}
		return None
	})
	puts(40)
	if n != 20 {
		t.Errorf("the function was asked %d times", n)
	}
	var begun atomic.Int32
	both := make(chan struct{})
	s.FailAtOnce(func(Request) Fault {
		if begun.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(20 * time.Second):
			t.Error("the second request waits for the first one")
		}
		return None
	})
	puts(2)
}

func TestRandomETags(t *testing.T) {
	s, _ := start(t)
	s.Set(func(w *Switches) { w.RandomETags = true })
	if a, b := s.Put("a", "x"), s.Put("b", "x"); a.ETag == b.ETag || len(a.ETag) != 34 {
		t.Errorf("got %s and %s", a.ETag, b.ETag)
	}
}
