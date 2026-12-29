package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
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
	// Commands and screens ask for the requests of a few files only, and go by this: a larger one never takes fewer parts.
	for _, from := range []int64{5 << 20, 200 << 20, 5 * gib, 6000 * gib} {
		for _, most := range []int64{0, 1000, 10_000} {
			s, before := &bucket{s3: &rcl.S3{PartsFrom: from, MostParts: most}}, int64(0)
			limit := cmp.Or(most, 10_000) * min(from, gib/2) // from there on, the parts are larger
			sizes := []int64{limit - 1, limit, limit + 1, limit + 2}
			for size := from; size < 50_000*gib; size += size/9 + 1 {
				sizes = append(sizes, size)
			}
			slices.Sort(sizes)
			for _, size := range sizes {
				_, count := s.partsOf(size)
				if count < before {
					t.Errorf("parts from %d bytes on, at most %d: %d bytes have %d, and a smaller object has %d", from, most, size, count, before)
				}
				before = count
			}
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
	said, sent := size(wire.OperationDelete), int64(0)
	server.Requests()
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	for _, n := range server.Requests() {
		sent += int64(n)
	}
	if more := said - sent; more < 0 || more > 2 { // what the queue asks before that counts too
		t.Errorf("%d requests have hidden one file with versions, and Size has said %d", sent, said)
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

// A refusal is a part of the answer and not its error, so nothing else takes the secrets out of it.
func TestSizeWithoutSecrets(t *testing.T) {
	const secret = "a-very-long-secret-of-this-connection"
	_, server := objectStore(t, nil)
	fill(server, map[string]string{"d/" + secret + "/../x": "", secret: "", secret + "/x": ""})
	options := server.Options()
	options["secret_access_key"] = secret
	whole := connect(t, "s3", "", options)
	for path, code := range map[string]wire.Code{secret: wire.CodeBadRequest, s3test.Bucket + "/" + secret: wire.CodeChanged, s3test.Bucket + "/d": wire.CodeCannotMove} {
		size, err := New(runtime).Size(t.Context(), wire.Location{Connection: whole, Path: path}, "", wire.OperationMove)
		if err != nil || size.Refused == nil || size.Refused.Code != code || strings.Contains(size.Refused.Message, secret) || !strings.Contains(size.Refused.Message, "[redacted]") {
			t.Errorf("%s: got %+v, %v", code, size.Refused, err)
		}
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

// Ceph up to version 18 and Swift do not encode the name with which the next page goes on, although the answer says that all names
// are. Whoever decodes it leaves files out, or gets some of them twice.
func TestNextPageWithARawName(t *testing.T) {
	files := map[string]string{}
	for i, name := range []string{"1", "100% wool", "100%41", "100%50", "100%60", "C++ notes", "D", "zz"} {
		files["d/"+name] = fmt.Sprint(i)
	}
	raw := func(page int) func(*s3test.Switches) {
		return func(w *s3test.Switches) { w.RawNext, w.Page = true, page }
	}
	// What such a list leaves out can be the last version of something.
	g, server := objectStore(t, nil)
	fill(server, map[string]string{"e/1": "", "e/100%41": ""})
	hiddenOld(server, "e/100%50")
	server.Delete("e/1")
	server.Delete("e/100%41")
	server.Put("d/100%50", "new")
	suspend(server)
	server.Set(raw(4))
	err := relocates(t, g, server, "d", "e", "").call(t.Context())
	wantHiddenOld(t, server, "e/100%50")
	wantCode(t, err, wire.CodeCannotMove)

	for _, provider := range []string{"Minio", "Other"} { // the second one gets lists in the first form
		for page := 1; page < 5; page++ {
			g, server := objectStore(t, map[string]string{"provider": provider})
			fill(server, files)
			server.Set(raw(page))
			if err := relocates(t, g, server, "d", "e", wire.Folder).call(t.Context()); err != nil {
				t.Fatalf("%s, %d on a page: %v", provider, page, err)
			}
			wantObjects(t, server, movedTo(files, "d/", "e/"))
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			if err := hides(t, g, server, "e", wire.Folder).call(t.Context()); err != nil {
				t.Fatalf("%s, %d on a page: %v", provider, page, err)
			}
			wantObjects(t, server, nil)
		}
	}
}

// The engine says itself what is in the way, and asks nobody. Then the server can still be as silent as before, with a deletion of the
// last engine in its hands. So the time for which everybody waits has not begun.
func TestOwnAnswersAreNotThoseOfTheServer(t *testing.T) {
	g, server := objectStore(t, nil)
	inTheWay := connectAgain(t, g, server, map[string]string{"versions": "true"})
	server.Requests()
	files := New(runtime)
	for _, at := range []wire.Location{g.at(""), inTheWay.at("a")} {
		if size, err := files.Size(t.Context(), at, "", wire.OperationMove); err != nil || size.Refused == nil || size.Way != wire.WayNone || !size.Complete {
			t.Errorf("Size: got %+v, %v", size, err)
		}
		if found, err := files.HasFolder(t.Context(), at); err != nil || !found {
			t.Errorf("HasFolder: got %t, %v", found, err)
		}
	}
	// With this option, rclone says that every bucket is there.
	unchecked := connectAgain(t, g, server, map[string]string{"no_check_bucket": "true"})
	for _, path := range []string{"", "a"} {
		if err := files.MakeFolder(t.Context(), unchecked.at(path)); err != nil {
			t.Errorf("MakeFolder: %v", err)
		}
	}
	if n := server.Requests(); len(n) > 0 || len(files.heard) > 0 {
		t.Errorf("after the requests %v, the engine has heard of %v", n, files.heard)
	}
}

// During an upload, MinIO has once refused the list that says whether the name is still free. So uploads go without the condition from
// then on. Copies and the markers of folders do not need such a list.
func TestMoveAfterAnUploadWithoutAList(t *testing.T) {
	from := localDisk(t)
	from.write("a", strings.Repeat("x", 32<<20)) // more than a connection holds, or the last look can come before the server knows of the upload
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.LocksUploads = true })
	fill(server, map[string]string{"d/a": "of a"})
	q := relocates(t, g, server, "d", "e", wire.Folder)
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	var refused atomic.Int64
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "ListObjects" && r.HTTP.URL.Query().Get("prefix") == "up" {
			refused.Add(1)
			return s3test.Denied
		}
		return s3test.None
	})
	copyTo(t, q.files, from.at("a"), g.at("up"))
	server.Fail(nil)
	if refused.Load() == 0 {
		t.Fatal("nobody has asked for a list, so this test is about something else")
	}
	back := relocates(t, g, server, "e", "f", wire.Folder)
	back.files = q.files
	if err := back.call(t.Context()); err != nil {
		t.Error(err)
	}
	if got := server.Objects(); got["f/a"] != "of a" || len(got) != 2 {
		t.Errorf("got %d objects, and %q", len(got), got["f/a"])
	}
	// Somebody else makes the folder after the look whether it is there.
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "PutObject" && server.Objects()["new/"] == "" {
			server.Put("new/", "of somebody else")
		}
		return s3test.None
	})
	if err := q.files.NewFolder(t.Context(), g.at("new")); !errors.Is(err, queue.ErrExists) {
		t.Errorf("NewFolder: got %v", err)
	}
	if got := server.Objects()["new/"]; got != "of somebody else" {
		t.Errorf("the folder has become %q", got)
	}
}

// rclone does not sign the question for tags with an old signature (v2_auth), so the service refuses it like one with a wrong key. And
// some say with 404 that there are none. With every other signature, a refusal says nothing about the tags, so the file stays.
func TestCopyInPartsWithoutAnAnswerAboutTags(t *testing.T) {
	for _, test := range []struct {
		code       string
		status     int
		signature  string
		wantObject string
	}{{"SignatureDoesNotMatch", 403, "true", "b"}, {"SignatureDoesNotMatch", 403, "false", "a"}, {"NoSuchTagSet", 404, "false", "b"}} {
		g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B", "v2_auth": test.signature})
		f.server.Put("a", "a large file")
		f.answering(saysAll(func(r *http.Request) bool { return about(r, "tagging") }, test.status, test.code))
		if err := relocates(t, g, f.server, "a", "b", wire.File).call(t.Context()); (err != nil) != (test.wantObject == "a") {
			t.Errorf("%s, v2_auth %s: got %v", test.code, test.signature, err)
		}
		wantObjects(t, f.server, map[string]string{test.wantObject: "a large file"})
	}
}

// A connection can say that files are copied in parts from a size on that no service takes for a part.
func TestCopyInPartsOfTheSmallestSize(t *testing.T) {
	smallestPart = 5
	defer func() { smallestPart = 1 }()
	g, server := objectStore(t, map[string]string{"copy_cutoff": "2B"})
	server.Set(func(w *s3test.Switches) { w.SmallestPart = 5 })
	files := map[string]string{"d/a": "1234", "d/b": "12345", "d/c": "123456", "d/d": "12345678901"}
	fill(server, files)
	if err := relocates(t, g, server, "d", "e", wire.Folder).call(t.Context()); err != nil {
		t.Error(err)
	}
	wantObjects(t, server, movedTo(files, "d/", "e/"))
	if n := server.Requests()["UploadPartCopy"]; n != 6 {
		t.Errorf("there were %d parts", n)
	}
}

// For trouble without a name, Ceph says UnknownError with the status 500. In the answer about many files there is no status.
func TestRemoveWithAnUnknownError(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, f.server, "d", "e", "")
	q.stopsAtSeal()
	f.answering(keepsEach("<Key>", "UnknownError"))
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	f.answering(nil)
	if err := q.call(t.Context()); err != nil {
		t.Error(err)
	}
	wantObjects(t, f.server, map[string]string{"e/a": "of a", "e/b": "of b"})
}

// noWay ends some requests before they leave this computer, as if the network had just gone.
type noWay struct {
	next http.RoundTripper
	is   func(r *http.Request) bool
}

func (n noWay) RoundTrip(r *http.Request) (*http.Response, error) {
	if !n.is(r) {
		return n.next.RoundTrip(r)
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENETUNREACH}
}

// Nobody waits for a request that the service has never got.
func TestNobodyWaitsForWhatWasNotSent(t *testing.T) {
	begin := func(options map[string]string, name string, is func(r *http.Request) bool) (g *target, server *s3test.Server, isAway *atomic.Bool) {
		g, server = objectStore(t, options)
		fill(server, map[string]string{"d/a": "of a", "d/b": "of b"})
		isAway = new(atomic.Bool)
		if err := runtime.Use(t.Context(), []string{g.id}, func(_ context.Context, b []*rcl.Backend) error {
			client := (*http.Client)(reflect.ValueOf(b[0].Fs).Elem().FieldByName("srv").UnsafePointer())
			client.Transport = noWay{client.Transport, func(r *http.Request) bool {
				return is(r) && strings.Contains(r.URL.Path+r.Header.Get("X-Amz-Copy-Source"), name) && isAway.Load()
			}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return g, server, isAway
	}
	calls := func(what string, isAway *atomic.Bool, call func() error) {
		t.Helper()
		isAway.Store(true)
		if err := call(); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
			t.Errorf("%s: got %v", what, err)
		}
		isAway.Store(false)
		if err := call(); err != nil {
			t.Errorf("%s, and then once more: %v", what, err)
		}
	}
	isDeletion := func(r *http.Request) bool { return about(r, "delete") }
	moved := map[string]string{"e/a": "of a", "e/b": "of b"}

	g, server, isAway := begin(nil, "", isDeletion)
	q := relocates(t, g, server, "d", "e", "")
	q.stopsAtSeal()
	calls("a deletion of originals", isAway, func() error { return q.call(t.Context()) })
	wantObjects(t, server, moved)

	for what, test := range map[string]struct {
		options map[string]string
		is      func(r *http.Request) bool
	}{
		"a copy":                     {nil, func(r *http.Request) bool { return r.Method == http.MethodPut }},
		"the end of a copy in parts": {map[string]string{"copy_cutoff": "1B"}, func(r *http.Request) bool { return r.Method == http.MethodPost && about(r, "uploadId") }},
	} {
		g, server, isAway := begin(test.options, "/a", test.is)
		server.Set(func(w *s3test.Switches) { w.IgnoresNew = true })
		q := relocates(t, g, server, "d", "e", "")
		calls(what, isAway, func() error { return q.call(t.Context()) })
		wantObjects(t, server, moved)
	}

	// These need two requests, and nobody sends the second one after the first.
	tries := 0
	isTry := func(r *http.Request) bool {
		if isAway.Load() && isDeletion(r) {
			tries++
		}
		return isDeletion(r)
	}
	wantOne := func(what string) {
		t.Helper()
		if tries != 1 {
			t.Errorf("%s: %d tries", what, tries)
		}
		tries = 0
	}
	g, server, isAway = begin(nil, "", isTry)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for i := range manyKeys {
		server.Put(fmt.Sprintf("d/%d", i), "x")
	}
	all := server.Objects()
	h := hides(t, g, server, "d", "")
	h.before = func(what string) error { // after the try-out, which deletes something too
		if what == "Counted" {
			isAway.Store(true)
		}
		return nil
	}
	if err := h.call(t.Context()); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
		t.Errorf("a deletion by versions: got %v", err)
	}
	wantOne("a deletion by versions")
	h.before = func(string) error { return nil }
	isAway.Store(false)
	if err := h.call(t.Context()); err != nil {
		t.Errorf("a deletion by versions once more: %v", err)
	}
	wantObjects(t, server, nil)
	calls("a way back", isAway, func() error { return h.show(t.Context()) })
	wantOne("a way back")
	wantObjects(t, server, all)

	for key := range all {
		server.Put(inTrash+"/copied"+key[1:], "x")
	}
	s := bucketFor(t, server).(*bucket)
	s.s3.Client = s3.New(s.s3.Client.Options(), func(o *s3.Options) {
		o.HTTPClient = &http.Client{Transport: noWay{http.DefaultTransport, func(r *http.Request) bool { return isTry(r) && isAway.Load() }}}
	})
	files, things := New(runtime), []queue.Erased{{ID: "1", Name: "copied"}}
	calls("an erase", isAway, func() error {
		_, err := eraseWith(t.Context(), t, g, s, files, queue.Erase{Things: things})
		if _, asked := eraseWith(t.Context(), t, g, s, files, queue.Erase{Things: things, Ask: true}); asked != nil {
			t.Errorf("a question after the erase: %v", asked)
		}
		return err
	})
	wantOne("an erase")
	wantObjects(t, server, all)
}
