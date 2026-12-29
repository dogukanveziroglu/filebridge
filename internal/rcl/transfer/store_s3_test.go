package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// strange are names that a request or an answer can get wrong.
var strange = []string{"", "a//b", "a+b", "a b", "100%41", "line\nbreak", "é", "e\u0301", "ü/ñ?x=1&y", "<&>\"'", strings.Repeat("n", 900)}

// withBucket calls fn with the bucket of a connection, as the requests of the engine get it.
func withBucket(t testing.TB, files *Files, id string, fn func(ctx context.Context, s *bucket)) {
	t.Helper()
	if err := runtime.Use(t.Context(), []string{id}, func(ctx context.Context, b []*rcl.Backend) error {
		s, _, err := files.bucketOf(ctx, b[0], "x")
		if err == nil {
			fn(ctx, s)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// storeWithFront is an object store whose requests can get answers from the test.
func storeWithFront(t testing.TB, options map[string]string) (*target, *front) {
	t.Helper()
	g, server := objectStore(t, nil)
	f := inFront(t, server)
	all := map[string]string{"endpoint": f.url}
	maps.Copy(all, options)
	return connectAgain(t, g, server, all), f
}

func TestListsOfAStore(t *testing.T) {
	g, server := objectStore(t, nil)
	want := map[string]string{}
	for i, name := range strange {
		want["d/"+name] = fmt.Sprint(i)
	}
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	fill(server, map[string]string{"d": "", "d.": "", "d0": ""})
	fill(server, want)
	fill(server, want)
	server.Delete("d/a//b")
	delete(want, "d/a//b")
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		for _, page := range []int{1, 3, 7, 0} {
			server.Set(func(w *s3test.Switches) { w.Page = page })
			got, last := map[string]string{}, ""
			err := s.list(ctx, "d/", 0, func(o stored) error {
				if o.key < last {
					t.Errorf("%q comes after %q", o.key, last)
				}
				last, got[o.key] = o.key, server.Objects()[o.key]
				return nil
			})
			if err != nil || !maps.Equal(got, want) {
				t.Errorf("pages of %d: got %q, %v, want %q", page, got, err, want)
			}
			n := 0
			if err := s.list(ctx, "d/", 2, func(stored) error { n++; return nil }); err != nil || n != 2 {
				t.Errorf("pages of %d: got %d of 2 objects, %v", page, n, err)
			}
			all := map[string][]s3test.Version{}
			err = s.versions(ctx, "d/", func(versions []stored) error {
				for _, v := range versions {
					all[v.key] = append(all[v.key], s3test.Version{ID: v.version, IsMarker: v.isMarker, ETag: v.etag})
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for key, versions := range server.Versions() {
				for i, v := range versions {
					versions[i] = s3test.Version{ID: v.ID, IsMarker: v.IsMarker, ETag: v.ETag}
				}
				same := slices.EqualFunc(all[key], versions, func(a, b s3test.Version) bool {
					return a.ID == b.ID && a.IsMarker == b.IsMarker && a.ETag == b.ETag
				})
				if strings.HasPrefix(key, "d/") && !same {
					t.Errorf("pages of %d: got the versions %v of %q, want %v", page, all[key], key, versions)
				}
			}
		}
	})
}

// A server with poor lists must not make a folder end too early, or its versions change places.
func TestPoorListsOfAStore(t *testing.T) {
	g, f := storeWithFront(t, nil)
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		body := ""
		f.answering(func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, body)
			return true
		})
		none := func(stored) error { return nil }
		body = `<ListBucketResult><IsTruncated>true</IsTruncated><Contents><Key>d/a</Key></Contents></ListBucketResult>`
		if err := s.list(ctx, "d/", 0, none); wire.CodeOf(err) != wire.CodeCannotMove {
			t.Errorf("without a next page: got %v", err)
		}
		body = `<ListBucketResult><Contents><Key>d/a+b%41</Key></Contents></ListBucketResult>`
		if err := s.list(ctx, "d/", 0, func(o stored) error {
			if o.key != "d/a+b%41" {
				t.Errorf("a name that is not encoded: got %q", o.key)
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
		entries := func(latest ...int) (text string) {
			for i := range 3 {
				text += fmt.Sprintf("<Version><Key>d/a</Key><VersionId>%d</VersionId><IsLatest>%v</IsLatest></Version>", i, slices.Contains(latest, i))
			}
			return "<ListVersionsResult>" + text + "</ListVersionsResult>"
		}
		for latest, want := range map[int]string{0: "012", 2: "210", 1: ""} {
			got := ""
			body = entries(latest)
			err := s.versions(ctx, "d/", func(all []stored) error {
				for _, v := range all {
					got += v.version
				}
				return nil
			})
			if got != want || (want == "") != (wire.CodeOf(err) == wire.CodeCannotMove) {
				t.Errorf("the latest is number %d: got %q, %v, want %q", latest, got, err, want)
			}
		}
	})
}

// An empty body or the page of a proxy has the status 200 too, and says nothing about what is there. The client refuses it for the
// requests of filebridge itself too.
func TestAnswersThatAreNoList(t *testing.T) {
	for _, options := range []map[string]string{nil, {"list_version": "1"}} {
		g, f := storeWithFront(t, options)
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		q := relocates(t, g, f.server, "d", "e", wire.Folder)
		q.stopsAtSeal()
		q.r.Phase = queue.PhaseRemove
		body := ""
		answers := func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && (about(r, "prefix") || about(r, "versions")) {
				_, _ = io.WriteString(w, body)
				return true
			}
			return false
		}
		f.answering(answers)
		for _, body = range []string{"", "maintenance", "<html><body>maintenance</body></html>", "<html><br>maintenance</html>", "<html>", "<Error><Code>SlowDown</Code></Error>"} {
			withBucket(t, q.files, g.id, func(ctx context.Context, s *bucket) {
				list, versions := s.list(ctx, "d/", 0, func(stored) error { return nil }), s.versions(ctx, "d/", func([]stored) error { return nil })
				if !isNoAnswer(list) || !isNoAnswer(versions) {
					t.Errorf("%v, the answer %q: got %v and %v", options, body, list, versions)
				}
			})
			if err := q.call(t.Context()); err == nil || len(f.server.Objects()) != 4 { // and not that all originals are gone
				t.Errorf("%v, the answer %q: got %v", options, body, err)
			}
		}
		// Those of other servers have other names, and nothing in them that is not needed.
		for _, body = range []string{"<ListBucketResult/>", "<ListVersionsResult/>", "<ListBucketVersionsResult/>"} {
			withBucket(t, q.files, g.id, func(ctx context.Context, s *bucket) {
				if err := cmp.Or(s.list(ctx, "d/", 0, func(stored) error { return nil }), s.versions(ctx, "d/", func([]stored) error { return nil })); err != nil {
					t.Errorf("%s: %v", body, err)
				}
			})
		}
		f.answering(nil)
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		wantObjects(t, f.server, map[string]string{"e/a": "of a", "e/b": "of b"})
	}
}

// What a list does not say about the size of an object is no 0. Only who needs it asks, and once.
func TestListsWithoutSizes(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions, w.Unsized, w.Page = s3test.Enabled, []string{"d/"}, 2 })
	fill(f.server, map[string]string{"d/a": "1", "d/b": "22", "d/c": "", "d/d": "4444", "da": "55555"})
	fill(f.server, map[string]string{"d/a": "333"})
	f.server.Delete("d/d")
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		read := func() (listed, versions string, err error) {
			say := func(o stored) string {
				if o.isUnsaid {
					return "? "
				}
				return fmt.Sprint(o.size, " ")
			}
			err = s.sized(ctx, "d/", 0, func(o stored) error { listed += say(o); return nil })
			return listed, versions, cmp.Or(err, s.versions(ctx, "d", func(all []stored) error {
				err := s.measure(ctx, all)
				for _, v := range all {
					versions += say(v)
				}
				return err
			}))
		}
		heads := func(r *http.Request) bool { return r.Method == http.MethodHead }
		f.server.Requests()
		for range 2 {
			if listed, versions, err := read(); listed != "3 2 0 " || versions != "3 1 2 0 0 4 5 " || err != nil {
				t.Errorf("got %s and %s, %v", listed, versions, err)
			}
		}
		if n := f.server.Requests()["HeadObject"]; n != 8 { // three that can be seen, and five versions
			t.Errorf("got %d requests for the sizes, want 8", n)
		}
		if err := cmp.Or(s.list(ctx, "d", 0, func(stored) error { return nil }), s.versions(ctx, "d", func([]stored) error { return nil })); err != nil || f.server.Requests()["HeadObject"] > 0 {
			t.Errorf("a list has asked for sizes, %v", err)
		}
		s.sizes = new(sizes)
		f.answering(saysAll(heads, http.StatusForbidden, "AccessDenied")) // then only the ETags say what is the same
		if listed, versions, err := read(); listed != "? ? ? " || versions != "? ? ? ? 0 ? 5 " || err != nil {
			t.Errorf("without the right to ask: got %s and %s, %v", listed, versions, err)
		}
		s.sizes = new(sizes)
		f.answering(saysAll(heads, http.StatusServiceUnavailable, "SlowDown"))
		if listed, _, err := read(); err == nil {
			t.Errorf("without an answer: got %s", listed)
		}
		f.answering(func(w http.ResponseWriter, r *http.Request) bool { // the answer to a HeadObject has no text that says so
			isOver := heads(r) || r.URL.Query().Get("prefix") == "d/a"
			if isOver {
				say(w, http.StatusBadRequest, "ExpiredToken")
			}
			return isOver
		})
		if listed, _, err := read(); !isAboutSignIn(err) {
			t.Errorf("when the sign-in is over: got %s, %v", listed, err)
		}
	})
}

// Some of the questions for sizes get no answer because the service has no time. Those are asked again, and a move does not begin anew.
func TestSizesFromABusyService(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Unsized = []string{""} })
	before, after := map[string]string{}, map[string]string{}
	for i := range 200 {
		before[fmt.Sprintf("d/%03d", i)], after[fmt.Sprintf("e/%03d", i)] = fmt.Sprint(i), fmt.Sprint(i)
	}
	fill(f.server, before)
	asked := 0
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodHead {
			if asked++; asked%20 == 0 {
				return answersBusy
			}
		}
		return noMishap
	})
	q := relocates(t, g, f.server, "d", "e", wire.Folder)
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, after)
	if asked > 450 { // one for each file at each place, and those that were asked again
		t.Errorf("%d questions for the sizes of 200 files", asked)
	}
}

// All questions for sizes together take no more turns than a connection has.
func TestSizesTakeTurns(t *testing.T) {
	const files, folders = 60, 8
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Unsized = []string{""} })
	for i := range files * folders {
		f.server.Put(fmt.Sprintf("d%d/%d", i%folders, i), "x")
	}
	running, most := 0, 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodHead {
			return false
		}
		f.mu.Lock()
		running++
		most = max(most, running)
		f.mu.Unlock()
		time.Sleep(time.Millisecond)
		f.mu.Lock()
		running--
		f.mu.Unlock()
		return false
	})
	all := New(runtime)
	sideBySide(folders, folders, func(i int) {
		size, err := all.Size(t.Context(), g.at(fmt.Sprint("d", i)), wire.Folder, wire.OperationMove)
		if err != nil || size.Bytes != files || size.Requests != 3*files+14 { // two more for each file than with sizes
			t.Errorf("got %+v, %v", size, err)
		}
	})
	if most > atOnce {
		t.Errorf("%d requests at a time, want at most %d", most, atOnce)
	}
}

// write puts an object with everything that a copy has to keep.
func write(t testing.TB, server *s3test.Server, key, content string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPut, server.URL+"/", strings.NewReader(content))
	r.URL.Path = "/" + s3test.Bucket + "/" + key
	for name, value := range map[string]string{
		"Content-Type": "image/x", "Cache-Control": "no-store", "Content-Disposition": "attachment", "Content-Language": "tr", "X-Amz-Meta-Mtime": "1700000000.5",
		"X-Amz-Storage-Class": "STANDARD_IA", "X-Amz-Tagging": "a=1+2&b=%26",
	} {
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	if server.ServeHTTP(w, r); w.Code != http.StatusOK {
		t.Fatalf("PUT %s: %d %s", key, w.Code, w.Body)
	}
}

func TestCopyInAStore(t *testing.T) {
	for _, cutoff := range []string{"1Gi", "10B"} {
		g, server := objectStore(t, map[string]string{"copy_cutoff": cutoff})
		withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
			var from stored
			for i, name := range strange {
				content := fmt.Sprint("a content of more than ten bytes ", i)
				write(t, server, "from/"+name, content)
				if err := s.list(ctx, "from/"+name, 1, func(o stored) error { from = o; return nil }); err != nil {
					t.Fatal(err)
				}
				id := ""
				made, err := s.copy(ctx, from, "to/"+name, func(parts string) error { id = parts; return nil })
				if err != nil {
					t.Fatalf("%q: %v", name, err)
				}
				old, v := server.Versions()["from/"+name][0], server.Versions()["to/"+name][0]
				if v.Content != content || !maps.EqualFunc(v.Header, old.Header, slices.Equal) || v.Tags != old.Tags || made.etag != v.ETag {
					t.Errorf("%q: got %+v, want %+v; the answer is %+v", name, v, old, made)
				}
				if (id != "") != (cutoff == "10B") {
					t.Errorf("%q: got the id %q of a copy in parts", name, id)
				}
			}
			none := func(string) error { return nil }
			if _, err := s.copy(ctx, from, "to/a b", none); !errors.Is(err, queue.ErrExists) {
				t.Errorf("a name that is taken: got %v", err)
			}
			server.Put(from.key, "another content of more than ten bytes")
			if _, err := s.copy(ctx, from, "to/new", none); !errors.Is(err, queue.ErrExists) {
				t.Errorf("an original that was changed: got %v", err)
			}
			if _, isThere := server.Objects()["to/new"]; isThere || len(server.Unfinished()) > 0 {
				t.Errorf("there is a copy, or a part of %q", server.Unfinished())
			}
			if err := s.list(ctx, from.key, 1, func(o stored) error { from = o; return nil }); err != nil {
				t.Fatal(err)
			}
			stopped := errors.New("the database is full")
			if _, err := s.copy(ctx, from, "to/new", func(string) error { return stopped }); cutoff == "10B" && !errors.Is(err, stopped) {
				t.Errorf("got %v", err)
			}
			if cutoff == "10B" {
				if n := server.Requests()["CompleteMultipartUpload"]; len(server.Unfinished()) > 0 || n == 0 {
					t.Errorf("a copy that nobody could write down goes on: %q", server.Unfinished())
				}
			}
		})
	}
}

func TestIsSameInAStore(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.RandomETags = true })
	fill(f.server, map[string]string{"a": "content", "b": "content", "c": "CONTENT", "d": "longer than that", "e": "content and more", "f": "con"})
	for _, hasSums := range []bool{true, false} {
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if !hasSums {
				r.Header.Del("X-Amz-Checksum-Mode")
			}
			return false
		})
		withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
			all := map[string]stored{}
			if err := s.list(ctx, "", 0, func(o stored) error { all[o.key] = o; return nil }); err != nil {
				t.Fatal(err)
			}
			f.server.Requests()
			for other, want := range map[string]bool{"b": true, "c": false, "d": false} {
				if got, err := s.isSame(ctx, all["a"], all[other]); got != want || err != nil {
					t.Errorf("a and %s with checksums %v: got %v, %v", other, hasSums, got, err)
				}
			}
			if n := f.server.Requests()["GetObject"]; hasSums && n > 2 {
				t.Errorf("%d objects were read", n)
			}
			old := all["b"]
			f.server.Put("b", "content")
			if got, err := s.isSame(ctx, all["a"], old); got || err != nil {
				t.Errorf("another object: got %v, %v", got, err)
			}
			f.server.Put("b", "content")
			// The size of a copy that no list has shown yet is only what it should be, and not every answer has the real one.
			f.answering(withoutLength(f.server))
			for _, name := range []string{"b", "e", "f"} { // the same, more and less
				other := stored{key: name, etag: f.server.Versions()[name][0].ETag, size: all["a"].size}
				if got, err := s.isSame(ctx, all["a"], other); got != (name == "b") || err != nil {
					t.Errorf("a and %s without a length: got %v, %v", name, got, err)
				}
			}
			f.answering(nil)
		})
	}
}

func TestVersioningOfOneName(t *testing.T) {
	excluded := func(prefixes ...string) (v versioning) {
		v.Status = "Enabled"
		for _, prefix := range prefixes {
			v.ExcludedPrefixes = append(v.ExcludedPrefixes, struct{ Prefix string }{prefix})
		}
		return v
	}
	folders := excluded()
	folders.ExcludeFolders = true
	for _, test := range []struct {
		versioning versioning
		key        string
		hides      bool
		advice     string
	}{
		{versioning{}, "a", false, "switch the versions of the bucket on again"},
		{versioning{Status: "Suspended"}, "a", false, "switch the versions of the bucket on again"},
		{versioning{Status: "Suspended", isGuess: true}, "a", false, "s3:GetBucketVersioning"},
		{excluded(), "a", true, ""},
		{folders, "a/b", true, ""},
		{folders, "a/", false, "take away the exceptions"},
		{excluded("tmp/", "logs/"), "photos/tmp/a", true, ""},
		{excluded("tmp/", "logs/"), "logs/a", false, "take away the exceptions"},
		{excluded("app*/tmp/"), "apple/a", false, "take away the exceptions"}, // perhaps not, but nobody looks
		{excluded("ap?/tmp/"), "app/tmp/a", false, "take away the exceptions"},
		{excluded("app*/tmp/"), "photos/a", true, ""},
	} {
		hides := test.versioning.hides(test.key)
		if hides != test.hides || !hides && !strings.Contains(test.versioning.whyLost(), test.advice) {
			t.Errorf("%+v and %q: got %v, %s", test.versioning, test.key, hides, test.versioning.whyLost())
		}
	}
}

// The parts of a copy that cannot come to its end cost money, and no list shows them. So the caller hears of it if they stay.
func TestPartsThatStay(t *testing.T) {
	g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
	for code, stay := range map[string]bool{"": false, "AccessDenied": true, "NotImplemented": true, "ExpiredToken": false, "SlowDown": false} {
		from := stored{key: "a", etag: f.server.Put("a", "content of a").ETag, size: 12}
		f.server.Put("a", "CONTENT OF A")
		status := map[string]int{"AccessDenied": 403, "NotImplemented": 501, "ExpiredToken": 400, "SlowDown": 503}[code]
		isAbort := func(r *http.Request) bool { return r.Method == http.MethodDelete && about(r, "uploadId") }
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			return code != "" && saysAll(isAbort, status, code)(w, r)
		})
		withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
			for _, isSaved := range []bool{true, false} {
				s.partsStay.Store(false)
				failed := errors.New("the database is full")
				from.etag = f.server.Versions()["a"][0].ETag // so that it begins
				_, err := s.copy(ctx, from, "b", func(string) error {
					f.server.Put("a", fmt.Sprint(f.server.Objects()["a"][:11], len(f.server.Requests())))
					if !isSaved {
						return failed
					}
					return nil
				})
				switch isExists := errors.Is(err, queue.ErrExists); {
				case !isSaved && !errors.Is(err, failed):
					t.Errorf("%q: got %v", code, err)
				case isSaved && isExists == slices.Contains([]string{"ExpiredToken", "SlowDown"}, code):
					t.Errorf("%q: got %v; the next call has to try it again if that can help", code, err)
				}
				// Nobody knows the id if it could not be saved.
				if want := stay || !isSaved && code != ""; s.partsStay.Load() != want {
					t.Errorf("%q, saved: %v: got %v, want %v", code, isSaved, !want, want)
				}
			}
		})
	}
}
