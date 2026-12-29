package transfer

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The try-out finds out what a server ignores and what the key may not do, and leaves nothing.
func TestTryOut(t *testing.T) {
	denies := func(is func(r *http.Request) bool, status int, code string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if is(r) {
				say(w, status, code)
				return true
			}
			return false
		}
	}
	isCopy := func(r *http.Request) bool { return r.Header.Get("X-Amz-Copy-Source") != "" }
	isPut := func(r *http.Request) bool { return r.Method == http.MethodPut }
	isDelete := func(r *http.Request) bool { return about(r, "delete") || r.Method == http.MethodDelete }
	for _, test := range []struct {
		name    string
		set     func(*s3test.Switches)
		instead func(http.ResponseWriter, *http.Request) bool
		code    wire.Code // of the refusal
		ignores bool
	}{
		{name: "all is well", set: func(*s3test.Switches) {}},
		{name: "with versions", set: func(w *s3test.Switches) { w.Versions = s3test.Enabled }},
		{name: "suspended", set: func(w *s3test.Switches) { w.Versions = s3test.Suspended }},
		{name: "new names", set: func(w *s3test.Switches) { w.IgnoresNew = true }, ignores: true},
		{name: "originals", set: func(w *s3test.Switches) { w.IgnoresSource = true }, ignores: true},
		{name: "deletions", set: func(w *s3test.Switches) { w.IgnoresDeleted = true }, ignores: true},
		{name: "deletions with versions", set: func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true }, ignores: true},
		{name: "no DeleteObjects", instead: denies(func(r *http.Request) bool { return about(r, "delete") }, 501, "NotImplemented")},
		{name: "no DeleteObjects and no If-Match", ignores: true, instead: denies(func(r *http.Request) bool {
			return about(r, "delete") || r.Method == http.MethodDelete && r.Header.Get("If-Match") != ""
		}, 501, "NotImplemented")},
		{name: "no If-None-Match", ignores: true, instead: denies(func(r *http.Request) bool { return isCopy(r) && r.Header.Get("If-None-Match") != "" }, 501, "NotImplemented")},
		{name: "no RestoreStatus", instead: denies(func(r *http.Request) bool { return r.Header.Get("X-Amz-Optional-Object-Attributes") != "" }, 501, "NotImplemented")},
		{name: "may not write", instead: denies(isPut, 403, "AccessDenied"), code: wire.CodeRemoteDenied},
		{name: "may not copy", instead: denies(isCopy, 403, "AccessDenied"), code: wire.CodeRemoteDenied},
		{name: "cannot copy", instead: denies(isCopy, 501, "NotImplemented"), code: wire.CodeCannotMove},
		{name: "no ETag in DeleteObjects", instead: keepsEach("<ETag>", "InvalidArgument"), code: wire.CodeCannotMove},
		{name: "may not delete", instead: denies(isDelete, 403, "AccessDenied"), code: wire.CodeRemoteDenied},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, f := storeWithFront(t, nil)
			if test.set != nil {
				f.server.Set(test.set)
			}
			f.server.Put("a", "content")
			f.answering(test.instead)
			files := New(runtime)
			if keeps := files.Conditions(g.id, "a"); keeps != nil {
				t.Errorf("before the try-out: got %v", *keeps)
			}
			q := relocates(t, g, f.server, "a", "b", wire.File)
			q.files = files
			err := q.call(t.Context())
			if test.code != "" {
				wantCode(t, err, test.code)
				if refused := new(queue.Refused); !errors.As(err, &refused) || !refused.Lasting || q.r.Begun {
					t.Errorf("got %#v, begun: %v", err, q.r.Begun)
				}
				if got := visibleIn(f.server); got["a"] != "content" || len(got) != 1 {
					t.Errorf("got the objects %q", got)
				}
				if n := len(f.server.Objects()) - 1; n != 0 {
					t.Errorf("%d objects are left of the try-out", n)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := f.server.Objects(); got["b"] != "content" || len(got) != 1 {
				t.Errorf("got the objects %q", got)
			}
			if keeps := files.Conditions(g.id, "a"); keeps == nil || *keeps == test.ignores {
				t.Errorf("the server keeps conditions: got %v, want %v", keeps, !test.ignores)
			}
			hasWarned := len(q.warnings) == 1 && strings.Contains(q.warnings[0], `Do not write to "a" or "b" until this is done`)
			if hasWarned != test.ignores || !hasWarned && len(q.warnings) > 0 {
				t.Errorf("got the warnings %q", q.warnings)
			}
			for key, versions := range f.server.Versions() {
				if isTrial(key) {
					t.Errorf("%d versions of %s are left", len(versions), key)
				}
			}
			// It does that only once.
			f.server.Requests()
			q = relocates(t, g, f.server, "b", "c", wire.File)
			q.files = files
			if err := q.call(t.Context()); err != nil {
				t.Fatal(err)
			}
			if n := f.server.Requests(); n["PutObject"] > 0 || n["CopyObject"] != 1 {
				t.Errorf("the second one has sent %v", n)
			}
		})
	}
}

// A service without time for one of the deletions has said nothing about conditions.
func TestTryOutWithoutTime(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.IgnoresDeleted = true })
	f.server.Put("a", "content")
	keeps, n := keepsEach("<ETag>", "SlowDown"), 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if about(r, "delete") {
			n++
		}
		return n == 1 && keeps(w, r)
	})
	q := relocates(t, g, f.server, "a", "b", wire.File)
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	if keeps := q.files.Conditions(g.id, "a"); keeps != nil || q.r.Begun {
		t.Errorf("got the conditions %v, begun: %v", keeps, q.r.Begun)
	}
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	if got := visibleIn(f.server); got["b"] != "content" || len(got) != 1 {
		t.Errorf("got the objects %q", got)
	}
	if keeps := q.files.Conditions(g.id, "a"); keeps == nil || *keeps {
		t.Errorf("got the conditions %v of a server that ignores one", keeps)
	}
}

// Where versions are suspended, most servers do not name the one that they have made. Then the try-out has to go by the ETag, and
// must not leave a marker for each of its objects.
func TestTryOutWhereVersionsAreSuspended(t *testing.T) {
	for _, ignores := range []bool{false, true} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) {
			w.Versions, w.NoNullID, w.IgnoresNew, w.IgnoresDeleted = s3test.Suspended, true, ignores, ignores
		})
		server.Put("d/a", "a")
		if err := relocates(t, g, server, "d", "e", "").finish(); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, server, map[string]string{"e/a": "a"})
		for key, versions := range server.Versions() {
			if strings.Contains(key, "fb-") {
				t.Errorf("without conditions %t: %q still has %+v", ignores, key, versions)
			}
		}
	}
}

// The service does not name the marker, and refuses the list that has it, because something is wrong with the sign-in. That does
// not mean that the bucket sets no markers: nothing would come back from the trash then until the engine ends.
func TestTryOutWithoutAListOfTheMarkers(t *testing.T) {
	for code, status := range map[string]int{"ExpiredToken": 400, "RequestTimeTooSkewed": 403} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions, w.SilentMarkers = s3test.Enabled, true })
		f.server.Put("a", "content")
		isSaid := false
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if isSaid || !about(r, "versions") || !isTrial(r.URL.Query().Get("prefix")) {
				return false
			}
			isSaid = true
			say(w, status, code)
			return true
		})
		q := hides(t, g, f.server, "a", wire.File)
		if err := q.call(t.Context()); err == nil || !isSaid || errors.As(err, new(*queue.Refused)) {
			t.Errorf("%s: got %v", code, err)
		}
		if err := q.finish(); err != nil {
			t.Fatal(err)
		}
		if way, err := q.files.Store(t.Context(), g.at("a")); err != nil || way.Way != wire.WayVersions {
			t.Errorf("%s: got %+v, %v", code, way, err)
		}
		if err := q.show(t.Context()); err != nil {
			t.Errorf("%s: the way back: %v", code, err)
		}
		if got := f.server.Objects(); got["a"] != "content" || len(got) != 1 {
			t.Errorf("%s: got the objects %q", code, got)
		}
	}
}

// One deletion of the try-out gets an error about the sign-in, and the next request works again. That says nothing about how this
// server deletes, so nothing is refused for good.
func TestTryOutWithOneRefusedDeletion(t *testing.T) {
	for _, versions := range []s3test.Versioning{s3test.Never, s3test.Enabled} {
		for n, isOver := 1, false; !isOver; n++ {
			g, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.Versions, w.RefusesMany = versions, true })
			f.server.Put("a", "content")
			i := 0
			f.set(func(r *http.Request) mishap {
				if r.Method == http.MethodDelete && isTrial(r.URL.Path) {
					if i++; i == n {
						return signInEnds
					}
				}
				return noMishap
			})
			q := relocates(t, g, f.server, "a", "b", wire.File)
			err := q.call(t.Context())
			if isOver = i < n; !isOver && err != nil && (wire.CodeOf(err) != wire.CodeRemoteAuthFailed || errors.As(err, new(*queue.Refused))) {
				t.Errorf("versions %q, deletion %d: got %v", versions, n, err)
			}
			if err != nil {
				err = q.finish()
			}
			if err != nil {
				t.Errorf("versions %q, deletion %d: %v", versions, n, err)
			}
			for _, state := range q.files.stores[g.id].buckets {
				if state.noWayBack {
					t.Errorf("versions %q, deletion %d: it counts as a bucket from which nothing comes back", versions, n)
				}
			}
			wantObjects(t, f.server, map[string]string{"b": "content"})
			wantNoTrial(t, f.server)
		}
	}
}
