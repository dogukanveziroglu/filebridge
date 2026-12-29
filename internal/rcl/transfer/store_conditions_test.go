package transfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about servers that do not keep a condition, or refuse it, and about what nobody could find out.

func wantConditions(t testing.TB, q *relocating, want bool) {
	t.Helper()
	if keeps := q.files.Conditions(q.r.Connection, q.r.From); keeps == nil || *keeps != want {
		t.Errorf("the server keeps conditions: got %v, want %v", keeps, want)
	}
}

// After the try-out, a server refuses to delete so many files at once, and from there on they go one by one. It has shown that
// it looks at the ETag of many, but nobody knows that of one alone. Somebody writes a file in the last moment.
func TestRemoveOneByOneAfterTheTryOut(t *testing.T) {
	for _, most := range []int{1, 2} { // with 1, the last deletion of the try-out finds it
		for _, ignoresIt := range []bool{true, false} {
			t.Run(fmt.Sprint(most, " at once, ignores the ETag: ", ignoresIt), func(t *testing.T) {
				g, server := objectStore(t, nil)
				server.Set(func(w *s3test.Switches) { w.MostDeleted, w.IgnoresDeletedAlone = most, ignoresIt })
				fill(server, map[string]string{"d/a": "a", "d/b": "old", "d/c": "c"})
				q := relocates(t, g, server, "d", "e", wire.Folder)
				var isSealed, isWritten atomic.Bool
				q.before = func(what string) error {
					if what == "Seal" {
						isSealed.Store(true)
					}
					return nil
				}
				server.Fail(func(r s3test.Request) s3test.Fault {
					if (r.Operation == "DeleteObjects" || r.Key == "d/b") && isSealed.Load() && isWritten.CompareAndSwap(false, true) {
						server.Put("d/b", "NEW")
					}
					return s3test.None
				})
				if err := q.call(t.Context()); err != nil {
					t.Fatal(err)
				}
				wantObjects(t, server, map[string]string{"d/b": "NEW", "e/a": "a", "e/b": "old", "e/c": "c"})
				wantConditions(t, q, false)
				// The next one says so.
				next := relocates(t, g, server, "e", "f", wire.Folder)
				next.files = q.files
				if err := next.call(t.Context()); err != nil || len(next.warnings) != 1 || !strings.Contains(next.warnings[0], "does not protect files") {
					t.Errorf("got %v and the warnings %q", err, next.warnings)
				}
			})
		}
	}
}

// One call finds that out while another one is at work, whose try-out was before.
func TestRemoveOneByOneAfterAnotherCall(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.MostDeleted, w.IgnoresDeletedAlone = 2, true })
	files := New(runtime)
	withBucket(t, files, g.id, func(ctx context.Context, one *bucket) {
		if err := one.tryOut(ctx, "x", false); err != nil || one.ignores {
			t.Fatalf("got %v, ignores: %v", err, one.ignores)
		}
		withBucket(t, files, g.id, func(ctx context.Context, other *bucket) {
			var all []stored
			for i := range 3 {
				all = append(all, stored{key: fmt.Sprint("x", i), etag: server.Put(fmt.Sprint("x", i), "x").ETag})
			}
			if _, refused, err := other.remove(ctx, all); err != nil || len(refused) > 0 {
				t.Fatalf("got %v, %v", refused, err)
			}
		})
		old := stored{key: "a", etag: server.Put("a", "old").ETag}
		server.Put("a", "NEW")
		if _, refused, err := one.remove(ctx, []stored{old}); err != nil || len(refused) > 0 {
			t.Errorf("got %v, %v", refused, err)
		}
	})
	wantObjects(t, server, map[string]string{"a": "NEW"})
}

// A server that has shown that it looks gets no question before each deletion.
func TestRemoveOneByOneWithoutALook(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.RefusesMany = true })
	fill(server, photos)
	q := relocates(t, g, server, "photos", "pictures", wire.Folder)
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := server.Requests(); n["HeadObject"] > 0 || n["DeleteObjects"] > 1 {
		t.Errorf("got the requests %v", n)
	}
	wantConditions(t, q, true)
}

// Of all questions of the try-out one gets an error about the sign-in or the clock, and the next request works again. The
// server must not count as one that keeps conditions, or as one that cannot copy.
func TestTryOutWithOneRefusedQuestion(t *testing.T) {
	sets := map[string]func(*s3test.Switches){ // each time only one question tells it
		"new names": func(w *s3test.Switches) { w.IgnoresNew = true },
		"originals": func(w *s3test.Switches) { w.IgnoresSource = true },
		"deletions": func(w *s3test.Switches) { w.IgnoresDeleted = true },
	}
	// Without a status, the service refuses each object of a deletion.
	for code, status := range map[string]int{"ExpiredToken": 400, "RequestTimeTooSkewed": 403, "AccessDenied": 403, "SomethingElse": 400, "NoSuchKey": 404, "InvalidArgument": 0} {
		for name, set := range sets {
			for n, isOver := 1, false; !isOver; n++ {
				g, f := storeWithFront(t, nil)
				f.server.Set(set)
				withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
					var i atomic.Int32
					f.answering(func(w http.ResponseWriter, r *http.Request) bool {
						if int(i.Add(1)) != n {
							return false
						}
						if status == 0 {
							return keepsEach("<Key>", code)(w, r)
						}
						say(w, status, code)
						return true
					})
					err := s.tryOut(ctx, "x", false)
					if isOver = int(i.Load()) < n; isOver && err != nil {
						t.Error(err)
					}
					if err != nil {
						err = s.tryOut(ctx, "x", false)
					}
					// After a refusal that can be about the condition, it counts as ignored.
					mayBeWrong := (code == "AccessDenied" || code == "SomethingElse") && s.state.noSource
					if err != nil || !s.ignores || s.state.noSource != (name == "originals") && !mayBeWrong {
						t.Errorf("%s ignored, %s for request %d: got %v, ignores: %v, and the ETag of an original: %v", name, code, n, err, s.ignores, s.state.noSource)
					}
				})
			}
		}
	}
}

// Interrupted try-outs have left more than the server deletes at once. The key may delete, so nothing says that it may not.
func TestTryOutTakesAwayWhatIsLeftOneByOne(t *testing.T) {
	for _, versions := range []s3test.Versioning{s3test.Never, s3test.Enabled} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.MostDeleted, w.Versions = 2, versions })
		withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
			for range 3 {
				left := stored{key: trialName("x")}
				if v := server.Put(left.key, ""); versions != s3test.Never {
					left.version = v.ID
				}
				s.state.left = append(s.state.left, left)
			}
			if err := s.tryOut(ctx, "x", false); err != nil {
				t.Error(err)
			}
		})
		wantNoTrial(t, server)
	}
}

// thereAndBack writes another content right before one of the requests that copy from a key, and the first one again right after
// it. count says how often.
func thereAndBack(f *front, key, content string, count int, is func(r *http.Request) bool) {
	var mu sync.Mutex // parts come side by side
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasSuffix(r.Header.Get("X-Amz-Copy-Source"), "/"+key) || !is(r) || count == 0 {
			return false
		}
		count--
		old := f.server.Objects()[key]
		f.server.Put(key, content)
		f.server.ServeHTTP(w, r)
		f.server.Put(key, old)
		return true
	})
}

// Somebody changes a file while the server copies it, and then changes it back. So its ETag is the one from before, and the copy
// has another content, or a part of it. The original must not go for that.
func TestCopyOfAnOriginalThatWasChangedAndChangedBack(t *testing.T) {
	const old = "of a, which is longer than one part"
	other := strings.ToUpper(old)
	isPart := func(r *http.Request) bool {
		return r.URL.Query().Get("partNumber") == "2" && r.Header.Get("X-Amz-Copy-Source-If-Match") == ""
	}
	isAny := func(r *http.Request) bool {
		return r.Header.Get("X-Amz-Copy-Source-Range") == "" || about(r, "partNumber")
	}
	inParts := map[string]string{"copy_cutoff": "15B"}
	for _, test := range []struct {
		name    string
		options map[string]string
		set     func(*s3test.Switches)
		is      func(r *http.Request) bool
		content string
	}{
		{"parts without the condition", inParts, func(w *s3test.Switches) { w.RefusesPartSource = true }, isPart, other},
		{"parts that ignore it", inParts, func(w *s3test.Switches) { w.IgnoresSource = true }, isAny, other},
		{"at once", nil, func(w *s3test.Switches) { w.IgnoresSource = true }, isAny, other},
		{"at once, longer", nil, func(w *s3test.Switches) { w.IgnoresSource, w.NoChecksums = true, true }, isAny, old + ", and more"},
		{"at once, shorter", nil, func(w *s3test.Switches) { w.IgnoresSource, w.NoChecksums = true, true }, isAny, old[:4]},
		{"at once, with versions", nil, func(w *s3test.Switches) { w.IgnoresSource, w.Versions = true, s3test.Enabled }, isAny, other},
		{"at once, with random ETags", nil, func(w *s3test.Switches) { w.IgnoresSource, w.RandomETags = true, true }, isAny, other},
	} {
		for _, count := range []int{1, 100} {
			t.Run(fmt.Sprint(test.name, " ", count), func(t *testing.T) {
				g, f := storeWithFront(t, test.options)
				f.server.Set(test.set)
				fill(f.server, map[string]string{"d/a": old, "d/b": "of b"})
				thereAndBack(f, "d/a", test.content, count, test.is)
				q := relocates(t, g, f.server, "d", "e", wire.Folder)
				err := q.call(t.Context())
				if count == 1 {
					if err != nil {
						t.Fatal(err)
					}
					wantObjects(t, f.server, map[string]string{"e/a": old, "e/b": "of b"})
					return
				}
				wantCode(t, err, wire.CodeChanged)
				if err := q.undo(); err != nil {
					t.Fatal(err)
				}
				wantObjects(t, f.server, map[string]string{"d/a": old, "d/b": "of b"})
			})
		}
	}
}

// The library writes another character in the place of some, so the clean-up would delete the file of somebody else. Nothing gets
// such a name.
func TestNewNamesThatCannotBeSent(t *testing.T) {
	g, server := objectStore(t, nil)
	files := New(runtime)
	all := map[string]string{"x": "content", "d/a": "content", "b\uFFFDc": "content"}
	fill(server, all)
	for _, name := range []string{"b\x01c", "b\uFFFEc", "b\x01c/x"} {
		for _, from := range []string{"x", "d"} {
			q := relocates(t, g, server, from, name, "")
			wantRefusal(t, q.call(t.Context()), wire.CodeCannotMove, fmt.Sprintf("cannot be sent to the service, so %q stays; choose another name", from))
		}
		err := files.NewFolder(t.Context(), g.at(name))
		if wantCode(t, err, wire.CodeBadRequest); !errors.As(err, new(*queue.Refused)) || !strings.Contains(err.Error(), "choose another name") {
			t.Errorf("got %v", err)
		}
	}
	wantObjects(t, server, all)
	for name := range server.Requests() {
		if !strings.HasPrefix(name, "List") {
			t.Errorf("there was a %s", name)
		}
	}
}

// A server knows the condition for a new name for a copy with one request, and refuses it at the end of one in parts.
func TestCopyInPartsEndsWithoutTheCondition(t *testing.T) {
	for _, isTaken := range []bool{false, true} {
		g, server := objectStore(t, map[string]string{"copy_cutoff": "5B"})
		server.Set(func(w *s3test.Switches) { w.RefusesNewInParts = true })
		server.Put("a", "content of a")
		server.Fail(func(r s3test.Request) s3test.Fault {
			if isTaken && r.Operation == "CompleteMultipartUpload" { // somebody has the name in the last moment
				server.Put("b", "of somebody else")
			}
			return s3test.None
		})
		err := relocates(t, g, server, "a", "b", wire.File).call(t.Context())
		if isTaken {
			wantExists(t, err)
			wantObjects(t, server, map[string]string{"a": "content of a", "b": "of somebody else"})
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		wantObjects(t, server, map[string]string{"b": "content of a"})
		if n := server.Requests(); n["CreateMultipartUpload"] != 1 || n["CompleteMultipartUpload"] != 2 {
			t.Errorf("got the requests %v", n)
		}
	}
}

// The names of the try-out are longer than those of the files there, and would be too long for the service.
func TestTryOutBesideALongName(t *testing.T) {
	g, server := objectStore(t, nil)
	folder := strings.Repeat(strings.Repeat("f", 199)+"/", 5)
	server.Put(folder+"a", "content")
	if err := relocates(t, g, server, folder+"a", folder+"b", wire.File).call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, map[string]string{folder + "b": "content"})
	wantNoTrial(t, server)
	for _, key := range []string{"a", "a/", "d/a", "d/e/", folder[:986] + "/a", folder + "a", strings.Repeat("n", longestKey), folder + strings.Repeat("n", 23) + "/"} {
		name := trialName(key)
		above := name[:strings.LastIndex(name, "/")+1]
		if len(name) > longestKey || !strings.HasPrefix(key, above) || len(key) < 900 && above != key[:strings.LastIndex(strings.TrimSuffix(key, "/"), "/")+1] {
			t.Errorf("beside %q: got %q", key, name)
		}
	}
}

// The first try to take away the parts of the last call has an old sign-in.
func TestPartsOfTheLastCallAfterAnOldSignIn(t *testing.T) {
	g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
	f.server.Put("d/a", "content of a")
	isPart := func(r *http.Request) bool { return about(r, "partNumber") }
	f.answering(saysAll(isPart, http.StatusServiceUnavailable, "SlowDown"))
	q := relocates(t, g, f.server, "d", "e", wire.Folder)
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	if len(f.server.Unfinished()) == 0 {
		t.Fatal("nothing has begun")
	}
	isAbort := func(r *http.Request) bool { return r.Method == http.MethodDelete && about(r, "uploadId") }
	f.answering(saysAll(isAbort, http.StatusBadRequest, "ExpiredToken"))
	wantCode(t, q.call(t.Context()), wire.CodeRemoteAuthFailed)
	f.answering(nil)
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"e/a": "content of a"})
}

// Many programs write 0 or -1 there, which is no time. It means that nobody keeps the file.
func TestCopyKeepsExpires(t *testing.T) {
	for _, cutoff := range []string{"1Gi", "5B"} {
		for _, value := range []string{"0", "-1", "Fri, 01 Jan 2027 00:00:00 GMT", ""} {
			g, server := objectStore(t, map[string]string{"copy_cutoff": cutoff})
			server.Put("a", "content of a")
			server.Change("a", func(v *s3test.Version) {
				if v.Header = (http.Header{}); value != "" {
					v.Header.Set("Expires", value)
				}
			})
			var unsigned atomic.Bool
			server.Fail(func(r s3test.Request) s3test.Fault {
				signed, _, _ := strings.Cut(r.HTTP.Header.Get("Authorization"), ", Signature=")
				if r.HTTP.Header.Get("Expires") != "" && !slices.Contains(strings.Split(signed[strings.LastIndex(signed, "=")+1:], ";"), "expires") {
					unsigned.Store(true)
				}
				return s3test.None
			})
			if err := relocates(t, g, server, "a", "b", wire.File).call(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := server.Versions()["b"][0].Header.Get("Expires"); got != value || unsigned.Load() {
				t.Errorf("with copy_cutoff %s: Expires is %q, want %q; not signed: %v", cutoff, got, value, unsigned.Load())
			}
		}
	}
}

// A server without the condition for the original of a copy takes what a program has written a moment before. That is right, and what
// is written down about the copy has to fit to it: the list of the trash shows the size, and the way back compares it.
func TestCopyHasTheSizeOfWhatWasCopied(t *testing.T) {
	const later = "of a, and much more than before"
	for _, test := range []struct {
		from, to string
		kind     wire.EntryKind
		before   map[string]string
	}{
		{"photos", trashedPhotos, wire.Folder, map[string]string{"/a": "of a", "/b": "of b"}},
		{"photos", trashedPhotos, wire.File, map[string]string{"": "of a"}},
	} {
		t.Run(string(test.kind), func(t *testing.T) {
			g, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted = true, true, true })
			changes, want := "", map[string]string{}
			for name, content := range test.before {
				f.server.Put(test.from+name, content)
				if want[test.to+name] = content; content == "of a" {
					changes, want[test.to+name] = name, later
				}
			}
			var once sync.Once
			f.answering(func(_ http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.Header.Get("X-Amz-Copy-Source"), "/"+test.from+changes) {
					once.Do(func() { f.server.Put(test.from+changes, later) })
				}
				return false
			})
			q := relocates(t, g, f.server, test.from, test.to, test.kind)
			if err := q.finish(); err != nil {
				t.Fatal(err)
			}
			for _, part := range q.parts {
				for _, o := range part {
					if o.Name == strings.TrimPrefix(changes, "/") && o.Size != int64(len(later)) {
						t.Errorf("%q has the size %d, want %d", o.Name, o.Size, len(later))
					}
				}
			}
			wantObjects(t, f.server, want)
		})
	}
}

// The original changes while its parts are copied.
func TestCopyInPartsOfAStoreThatChanges(t *testing.T) {
	for _, isRefused := range []bool{false, true} { // the condition for a part
		g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
		f.server.Put("d/a", "content of a")
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if isRefused && about(r, "partNumber") && r.Header.Get("X-Amz-Copy-Source-If-Match") != "" {
				say(w, http.StatusNotImplemented, "NotImplemented")
				return true
			}
			return false
		})
		n := 0
		f.set(func(r *http.Request) mishap {
			if about(r, "partNumber") && r.Header.Get("X-Amz-Copy-Source-If-Match") == "" == isRefused {
				if n++; n == 2 {
					f.server.Put("d/a", "CONTENT OF A")
				}
			}
			return noMishap
		})
		f.server.Requests()
		q := relocates(t, g, f.server, "d", "e", "")
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, f.server, map[string]string{"e/a": "CONTENT OF A"})
		if ends := f.server.Requests()["CompleteMultipartUpload"]; !isRefused && ends != 1 {
			t.Errorf("%d copies in parts have ended, want only that of the new content", ends)
		}
	}
}
