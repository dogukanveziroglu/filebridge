package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// This file is about services that differ from what S3 says, and about keys that lose a right.

// wantNoTrial fails if a try-out has left something, also behind a marker.
func wantNoTrial(t testing.TB, server *s3test.Server) {
	t.Helper()
	for key, versions := range server.Versions() {
		if isTrial(key) {
			t.Errorf("%d versions of %s are left", len(versions), key)
		}
	}
}

var errEnds = errors.New("the engine ends")

// Before the seal, the next engine shall take the copies away, although it could make no new ones.
func TestUndoAfterALostRight(t *testing.T) {
	g, server := objectStore(t, nil)
	fill(server, photos)
	q := relocates(t, g, server, "photos", "pictures", wire.Folder)
	q.before = func(what string) error {
		if what == "Seal" {
			return errEnds
		}
		return nil
	}
	if err := q.call(t.Context()); err == nil {
		t.Fatal("the first call has come to its end")
	}
	if _, isThere := server.Objects()["pictures/a.jpg"]; !isThere {
		t.Fatal("there is no copy")
	}
	q.before = func(string) error { return nil }
	q.restart()
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:PutObject"} })
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, photos)
}

// A service without markers has kept old versions, and does not keep new ones any more. The list of a name that was deleted
// has only old ones then, and none of them is in the way of anything.
func TestRelocateBesideWhatWasDeletedWithoutMarkers(t *testing.T) {
	begin := func(t *testing.T) (*target, *s3test.Server) {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.Versions, w.NoMarkers = s3test.Enabled, true })
		fill(server, map[string]string{"photos/a": "a", "photos/b": "b"})
		server.Delete("photos/b")
		suspend(server)
		return g, server
	}
	for _, way := range [][2]string{{"photos", trashedPhotos}, {"photos", "pictures"}, {trashedPhotos, "photos"}} {
		g, server := begin(t)
		if way[0] == trashedPhotos {
			server.Delete("photos/a")
			server.Put(trashedPhotos+"/a", "a")
		}
		if err := relocates(t, g, server, way[0], way[1], "").finish(); err != nil {
			t.Errorf("%s to %s: %v", way[0], way[1], err)
		}
		wantObjects(t, server, map[string]string{way[1] + "/a": "a"})
	}
	// Here the way back ends in the middle, and an engine goes on that has not tried anything out. Its first list has a file
	// before the name that was deleted, and that counts only once.
	g, server := begin(t)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	fill(server, map[string]string{trashedPhotos + "/0": "0", trashedPhotos + "/a": "a", trashedPhotos + "/c": "c", "photos/0": "0", "photos/c": "c"})
	server.Delete(trashedPhotos + "/a")
	q := relocates(t, g, server, trashedPhotos, "photos", wire.Folder)
	q.r.Phase, q.r.Begun = queue.PhaseRemove, true
	if err := q.finish(); err != nil {
		t.Error(err)
	}
	wantObjects(t, server, map[string]string{"photos/0": "0", "photos/a": "a", "photos/c": "c"})
	for _, p := range q.progress {
		if p.Phase == wire.ObjectsRemoving && p.Total-p.Done > 2 {
			t.Errorf("two files have the numbers %+v", p)
		}
	}
}

// A server that keeps the condition for a copy with one request, and forgets it at the end of one in parts. That can take
// hours, and meanwhile somebody writes at the new place.
func TestCopyInPartsLooksAtItsEnd(t *testing.T) {
	g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
	f.server.Set(func(w *s3test.Switches) { w.IgnoresNewInParts = true })
	f.server.Put("a", "a large file")
	f.set(func(r *http.Request) mishap {
		if r.URL.Query().Get("partNumber") == "2" {
			f.server.Put("b", "of somebody else")
		}
		return noMishap
	})
	q := relocates(t, g, f.server, "a", "b", wire.File)
	wantExists(t, q.call(t.Context()))
	wantObjects(t, f.server, map[string]string{"a": "a large file", "b": "of somebody else"})
	if keeps := q.files.Conditions(g.id, "a"); keeps == nil || !*keeps {
		t.Error("the try-out has found it, so this test is about something else")
	}
}

func TestListsInTheFirstForm(t *testing.T) {
	// For this provider, rclone uses the first form itself.
	g, server := objectStore(t, map[string]string{"provider": "Other"})
	server.Set(func(w *s3test.Switches) { w.OnlyFirst, w.Page = true, 3 })
	want := map[string]string{}
	for i, name := range strange {
		want["d/"+name] = fmt.Sprint(i)
	}
	fill(server, want)
	server.Requests()
	if err := relocates(t, g, server, "d", "e", wire.Folder).call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, movedTo(want, "d/", "e/"))
	if n := server.Requests(); n["ListObjectsV2"] > 0 || n["ListObjects"] < len(want)/3 {
		t.Errorf("got the requests %v", n)
	}
	// Every other server gets the second form.
	h, other := objectStore(t, nil)
	fill(other, want)
	if err := relocates(t, h, other, "d", "e", wire.Folder).call(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := other.Requests(); n["ListObjectsV2"] == 0 || n["ListObjects"] > 0 {
		t.Errorf("got the requests %v", n)
	}
}

// A deletion needs room for its copy, and waiting does not make any.
func TestTryOutOnAFullStorage(t *testing.T) {
	for _, isLate := range []bool{false, true} { // the storage is full only after the first file of the try-out
		g, f := storeWithFront(t, nil)
		f.server.Put("a", "content")
		if !isLate {
			f.server.Set(func(w *s3test.Switches) { w.IsFull = true })
		} else {
			f.set(func(r *http.Request) mishap {
				if r.Header.Get("X-Amz-Copy-Source") != "" {
					f.server.Set(func(w *s3test.Switches) { w.IsFull = true })
				}
				return noMishap
			})
		}
		q := relocates(t, g, f.server, "a", ".filebridge-trash/op1/a", wire.File)
		wantRefusal(t, q.call(t.Context()), wire.CodeRemoteError, "this storage is full")
		wantObjects(t, f.server, map[string]string{"a": "content"})
		wantNoTrial(t, f.server)
	}
	// After the try-out it is no reason to wait for the service either.
	g, server := objectStore(t, nil)
	fill(server, photos)
	first := relocates(t, g, server, "z", "y", wire.File)
	if err := first.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.Set(func(w *s3test.Switches) { w.IsFull = true })
	q := relocates(t, g, server, "photos", trashedPhotos, wire.Folder)
	q.files = first.files
	if err := q.call(t.Context()); wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(err.Error(), "XMinioStorageFull") {
		t.Errorf("got %v", err)
	}
}

func TestStoreWithoutETags(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.NoETags = true })
	server.Put("d/a", "content")
	for range 3 {
		err := relocates(t, g, server, "d", "e", wire.Folder).call(t.Context())
		wantRefusal(t, err, wire.CodeCannotMove, "ETag")
	}
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		wantRefusal(t, asRefused(s.tryOut(ctx, "d/a", false)), wire.CodeCannotMove, "ETag")
	})
	if n := len(server.Objects()); n != 1 {
		t.Errorf("%d files of the try-out are left", n-1)
	}
	// Some know that only of what they have got themselves, so the try-out finds nothing.
	server.Set(func(w *s3test.Switches) { w.NoETags, w.NoListETags = false, true })
	server.Requests()
	wantRefusal(t, relocates(t, g, server, "d", "e", wire.Folder).call(t.Context()), wire.CodeCannotMove, `"d/a"`)
	if n := server.Requests()["CopyObject"]; n > 0 {
		t.Errorf("%d copies of something that nobody could prove", n)
	}
	size, err := New(runtime).Size(t.Context(), g.at("d"), wire.Folder, wire.OperationMove)
	if err != nil || size.Refused == nil || size.Refused.Code != wire.CodeCannotMove {
		t.Errorf("got %+v, %v", size, err)
	}
}

// The key may not delete the objects of the try-out, although it could delete a name that nobody has.
func TestTryOutNamesWhatStays(t *testing.T) {
	for _, versions := range []s3test.Versioning{s3test.Never, s3test.Enabled} {
		t.Run("versions "+string(versions), func(t *testing.T) {
			g, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.Versions = versions })
			f.server.Put("a", "content")
			// Where the bucket keeps versions, it can only set the marker with which the way back is tried.
			denies := func(body string) bool {
				return versions == s3test.Never && len(f.server.Objects()) > 1 || versions != s3test.Never && !strings.Contains(body, "<ETag>")
			}
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				return denies(string(body)) && keepsEach("<Key>", "AccessDenied")(w, r)
			})
			err := relocates(t, g, f.server, "a", "d/b", wire.File).call(t.Context())
			wantRefusal(t, err, wire.CodeRemoteDenied, fmt.Sprint(map[s3test.Versioning]string{s3test.Never: "2 files", s3test.Enabled: "1 file"}[versions], " that it cannot delete"))
			named := false
			for key := range f.server.Objects() {
				named = named || isTrial(key) && strings.Contains(err.Error(), fmt.Sprintf("%q", key))
			}
			if !named {
				t.Errorf("got %v, and there are %v", err, f.server.Objects())
			}
		})
	}
}

// Two requests of a try-out go wrong, one after the other, so perhaps also the first one that takes away what is there. The
// next try-out does that, and nothing stays to see.
func TestTryOutLeavesNothingAfterAFault(t *testing.T) {
	for _, versions := range []s3test.Versioning{s3test.Never, s3test.Enabled} {
		for _, what := range []mishap{answerLost, answersError, answersBusy} {
			for n := 1; n < 60; n++ {
				g, f := storeWithFront(t, nil)
				f.server.Set(func(w *s3test.Switches) { w.Versions = versions })
				f.server.Put("a", "content")
				i, isBroken := 0, false
				f.set(func(r *http.Request) mishap {
					if i++; i != n && i != n+1 {
						return noMishap
					}
					isBroken = true
					return what
				})
				q := relocates(t, g, f.server, "a", "b", wire.File)
				if err := q.finish(); err != nil {
					t.Fatalf("%d after request %d: %v", what, n, err)
				}
				wantObjects(t, f.server, map[string]string{"b": "content"})
				if left := len(f.server.Objects()) - 1; left > 0 {
					t.Errorf("versions %q, mishap %d, request %d: %d files are left", versions, what, n, left)
				}
				if !isBroken {
					break
				}
			}
		}
	}
}

func TestPartsOfAStore(t *testing.T) {
	const gib = 1 << 30
	for _, test := range []struct {
		size, from, most int64
		each, count      int64
	}{
		{5 * gib, 5 * gib, 0, gib / 2, 10},
		{5*gib + 1, 5 * gib, 10_000, gib / 2, 11},
		{600 * gib, 5 * gib, 1000, 644245095, 1000},
		{1000, 10, 1000, 10, 100},
		{1001, 10, 100, 11, 91},
		{20_000 * gib, 5 * gib, 50_000, 2147483648, 10_000},
		{math.MaxInt64, 5 * gib, 0, 922337203685478, 10_000}, // a server can say anything
	} {
		s := &bucket{s3: &rcl.S3{PartsFrom: test.from, MostParts: test.most}}
		each, count := s.partsOf(test.size)
		if each != test.each || count != test.count {
			t.Errorf("%d bytes with at most %d parts: got %d of %d bytes, want %d of %d", test.size, test.most, count, each, test.count, test.each)
		}
	}
	g, server := objectStore(t, map[string]string{"copy_cutoff": "5B", "max_upload_parts": "3"})
	server.Set(func(w *s3test.Switches) { w.MostParts = 3 })
	server.Put("a", strings.Repeat("large ", 20))
	if err := relocates(t, g, server, "a", "b", wire.File).call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, map[string]string{"b": strings.Repeat("large ", 20)})
}

// deadlines notes how long each request may take.
type deadlines struct {
	s3.HTTPClient
	each map[string]time.Duration
}

func (d deadlines) Do(r *http.Request) (*http.Response, error) {
	end, _ := r.Context().Deadline()
	d.each[r.Method] = time.Until(end)
	return d.HTTPClient.Do(r)
}

// A key that lasts only for some hours ends while the originals are removed. The status is the same as for a request that a
// server does not know.
func TestAKeyThatEndsIsNoUnknownRequest(t *testing.T) {
	isDeletion := func(r *http.Request) bool { return about(r, "delete") || r.Method == http.MethodDelete }
	for _, code := range []string{"ExpiredToken", "SomethingElse"} {
		g, f := storeWithFront(t, nil)
		files := New(runtime)
		f.server.Put("first", "")
		first := relocates(t, g, f.server, "first", "second", wire.File)
		first.files = files
		if err := first.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i := range 50 {
			f.server.Put(fmt.Sprint("d/", i), "")
		}
		f.answering(saysAll(isDeletion, http.StatusBadRequest, code))
		n := 0
		f.set(func(r *http.Request) mishap {
			if r.Method == http.MethodDelete {
				n++
			}
			return noMishap
		})
		q := relocates(t, g, f.server, "d", "e", wire.Folder)
		q.files = files
		if err := q.call(t.Context()); err == nil || code == "ExpiredToken" && wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("%s: got %v", code, err)
		}
		if most := map[string]int{"ExpiredToken": 0, "SomethingElse": 2}[code]; n > most { // one file, also without the condition
			t.Errorf("%s: %d requests for one file each", code, n)
		}
		f.answering(nil)
		f.server.Requests()
		if err := q.finish(); err != nil {
			t.Fatal(err)
		}
		if n := f.server.Requests(); n["DeleteObject"] > 0 || n["DeleteObjects"] != 1 {
			t.Errorf("%s: afterwards got the requests %v", code, n)
		}
	}
}

// The same during the try-out: the server must not count as one that replaces files.
func TestTryOutWithAKeyThatEnds(t *testing.T) {
	isCopy := func(r *http.Request) bool { return r.Header.Get("X-Amz-Copy-Source") != "" }
	isDeletion := func(r *http.Request) bool { return about(r, "delete") || r.Method == http.MethodDelete }
	for _, code := range []string{"ExpiredToken", "SomethingElse"} {
		for name, is := range map[string]func(*http.Request) bool{"copies": isCopy, "deletions": isDeletion} {
			g, f := storeWithFront(t, nil)
			f.server.Put("a", "content")
			f.answering(saysAll(is, http.StatusBadRequest, code))
			q := relocates(t, g, f.server, "a", "b", wire.File)
			if err := q.call(t.Context()); err == nil || code == "ExpiredToken" && (wire.CodeOf(err) != wire.CodeRemoteAuthFailed || errors.As(err, new(*queue.Refused))) {
				t.Errorf("%s, %s: got %v", name, code, err)
			}
			f.answering(nil)
			if err := q.finish(); err != nil {
				t.Fatal(err)
			}
			if keeps := q.files.Conditions(g.id, "a"); keeps == nil || !*keeps || len(q.warnings) > 0 {
				t.Errorf("%s, %s: got the warnings %q", name, code, q.warnings)
			}
			if n := f.server.Requests(); n["DeleteObject"] > 2 {
				t.Errorf("%s, %s: got the requests %v", name, code, n)
			}
		}
	}
}

// The question before many copies says how many requests it will be.
func TestSizeCountsTheRequests(t *testing.T) {
	many := map[string]string{}
	for i := range 40 {
		many[fmt.Sprintf("d/%02d", i)] = "some content"
	}
	for _, test := range []struct {
		name    string
		options map[string]string
		set     func(*s3test.Switches)
	}{
		{"plain", nil, func(*s3test.Switches) {}},
		{"in parts", map[string]string{"copy_cutoff": "5B"}, func(*s3test.Switches) {}},
		{"without conditions", nil, func(w *s3test.Switches) { w.IgnoresNew = true }},
	} {
		g, server := objectStore(t, test.options)
		server.Set(test.set)
		fill(server, many)
		server.Put("first", "")
		first := relocates(t, g, server, "first", "second", wire.File) // so that the try-out does not count
		if err := first.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		size, err := first.files.Size(t.Context(), g.at("d"), wire.Folder, wire.OperationMove)
		if err != nil {
			t.Fatal(err)
		}
		server.Requests()
		q := relocates(t, g, server, "d", "e", wire.Folder)
		q.files = first.files
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		sent := 0
		for _, n := range server.Requests() {
			sent += n
		}
		if more := int(size.Requests) - sent; more < 0 || more > 15 {
			t.Errorf("%s: %d requests, and Size has said %d", test.name, sent, size.Requests)
		}
	}
	g, server := objectStore(t, nil)
	server.Put("a", "content")
	size := func(operation wire.Operation) int64 {
		size, err := New(runtime).Size(t.Context(), g.at("a"), wire.File, operation)
		if err != nil {
			t.Fatal(err)
		}
		return size.Requests
	}
	if n := size(wire.OperationDelete); n != 15 {
		t.Errorf("one file takes %d requests", n)
	}
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	if n := size(wire.OperationDelete); n != 6 {
		t.Errorf("one file with versions takes %d requests", n)
	}
}

// A disk is no object store, so nothing of this is for it.
func TestStoreOfAFolder(t *testing.T) {
	files, disk := New(runtime), localDisk(t)
	disk.write("a", "content")
	if _, err := files.Store(t.Context(), disk.at("a")); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Store: got %v", err)
	}
	if _, err := files.Size(t.Context(), disk.at("a"), "", wire.OperationDelete); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Size: got %v", err)
	}
	if err := files.NewFolder(t.Context(), disk.at("c")); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("NewFolder: got %v", err)
	}
	if keeps := files.Conditions(disk.id, "a"); keeps != nil {
		t.Errorf("Conditions: got %v", *keeps)
	}
	r := queue.Relocation{ID: "r1", Connection: disk.id, Way: wire.WayCopy, From: "a", To: "b", Phase: queue.PhaseCopy}
	if err := files.Relocate(t.Context(), r, queue.Relocating{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Relocate: got %v", err)
	}
	disk.wantFile(t, "a", "content")
	disk.wantNone(t, "b", "c")
}

func TestSizeInAStore(t *testing.T) {
	g, server := objectStore(t, nil)
	fill(server, photos)
	server.Put("both", "")
	server.Put("both/x", "")
	server.Put("bad/../x", "")
	files := New(runtime)
	for _, test := range []struct {
		path      string
		kind      wire.EntryKind
		operation wire.Operation
		versions  s3test.Versioning
		want      string
	}{
		{"photos", "", wire.OperationMove, s3test.Enabled, "copy 4 53 true"},
		{"photos", wire.Folder, wire.OperationDelete, s3test.Never, "copy 4 53 true"},
		{"photos/a.jpg", "", wire.OperationDelete, s3test.Suspended, "copy 1 12 true"},
		{"photos", "", wire.OperationDelete, s3test.Enabled, "versions 0 0 true"},
		{"both", "", wire.OperationMove, s3test.Never, "copy 0 0 false changed"},
		{"both", wire.File, wire.OperationMove, s3test.Never, "copy 1 0 true"},
		{"bad", "", wire.OperationMove, s3test.Never, "copy 0 0 false cannot_move"},
	} {
		server.Set(func(w *s3test.Switches) { w.Versions = test.versions })
		size, err := files.Size(t.Context(), g.at(test.path), test.kind, test.operation)
		got := fmt.Sprintln(size.Way, size.Objects, size.Bytes, size.Complete)
		if size.Refused != nil {
			got = strings.TrimSpace(got) + " " + string(size.Refused.Code)
		}
		if err != nil || strings.TrimSpace(got) != test.want {
			t.Errorf("%s %s %s: got %s, %v, want %s", test.operation, test.kind, test.path, got, err, test.want)
		}
	}
	_, err := files.Size(t.Context(), g.at("nothing"), "", wire.OperationMove)
	wantCode(t, err, wire.CodePathNotFound)
	// The number of requests is about what they are.
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
	size, err := files.Size(t.Context(), g.at("photos"), "", wire.OperationMove)
	if err != nil {
		t.Fatal(err)
	}
	server.Requests()
	if err := relocates(t, g, server, "photos", "pictures", "").call(t.Context()); err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, n := range server.Requests() {
		sent += n
	}
	if sent > int(size.Requests)+20 {
		t.Errorf("%d requests, and Size has said %d", sent, size.Requests)
	}
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
	withOption, _ := objectStore(t, map[string]string{"versions": "true"})
	size, err = files.Size(t.Context(), withOption.at("a"), "", wire.OperationMove)
	if err != nil || size.Way != wire.WayNone || size.Refused == nil || size.Refused.Code != wire.CodeCannotMove {
		t.Errorf("with an option in the way: got %+v, %v", size, err)
	}
}

// Buckets with locks want an MD5 for each new object, and older servers for a deletion of many.
func TestRequestsWithMD5(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		isNew := r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") == ""
		if (isNew || about(r, "delete")) && r.Header.Get("Content-Md5") == "" {
			say(w, http.StatusBadRequest, "InvalidRequest")
			return true
		}
		return false
	})
	f.server.Put("a", "content")
	if err := relocates(t, g, f.server, "a", "b", "").call(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.server.Requests(); n["DeleteObject"] > 0 || n["DeleteObjects"] == 0 {
		t.Errorf("got the requests %v", n)
	}
	if err := New(runtime).NewFolder(t.Context(), g.at("new")); err != nil {
		t.Error(err)
	}
}
