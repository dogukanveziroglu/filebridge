package transfer

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Who may not take a marker away cannot bring anything back, so nothing is deleted there by versions. But a rename goes on.
func TestTryOutWithoutAWayBack(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	fill(f.server, photos)
	f.answering(keepsVersions)
	files := New(runtime)
	q := relocates(t, g, f.server, "photos", "", wire.Folder)
	q.files, q.r.Way, q.r.Phase = files, wire.WayVersions, queue.PhaseRemove
	err := q.call(t.Context())
	wantCode(t, err, wire.CodeRemoteDenied)
	if !errors.As(err, new(*queue.Refused)) || !strings.Contains(err.Error(), "s3:DeleteObjectVersion") {
		t.Errorf("got %v", err)
	}
	wantObjects(t, f.server, photos)
	q = relocates(t, g, f.server, "photos", "pictures", wire.Folder)
	q.files = files
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, movedTo(photos, "photos/", "pictures/"))
	if n := len(f.server.Objects()); n != len(photos) {
		t.Errorf("%d objects are left of the try-out", n-len(photos))
	}
}

// hides is a relocation that deletes something by versions.
func hides(t testing.TB, g *target, server *s3test.Server, path string, kind wire.EntryKind) *relocating {
	q := relocates(t, g, server, path, "", kind)
	q.r.Way, q.r.Phase = wire.WayVersions, queue.PhaseRemove
	return q
}

// show brings back what a deletion by versions has hidden.
func (q *relocating) show(ctx context.Context) error {
	r := q.r
	r.ID, r.From, r.To, r.Begun = r.ID+"-back", "", r.From, false
	return q.files.Relocate(ctx, r, queue.Relocating{
		Counted: func(queue.Counted) error { return nil },
		Known:   func(part int) ([]queue.Object, error) { return slices.Clone(q.parts[part]), nil },
		Moved:   func(wire.ObjectProgress) {},
		Warn:    func(text string) { q.warnings = append(q.warnings, text) },
	})
}

// The key has lost a right since the last engine has begun. That one has already hidden or copied everything, so the next one
// must not say that nothing has happened.
func TestTryOutRefusesNothingAfterTheSeal(t *testing.T) {
	for _, right := range []string{"s3:PutObject", "s3:DeleteObject", ""} { // without one of these, the storage is full
		for _, way := range []wire.Way{wire.WayVersions, wire.WayCopy} {
			t.Run(right+" "+string(way), func(t *testing.T) {
				g, server := objectStore(t, nil)
				fill(server, photos)
				var q *relocating
				if way == wire.WayVersions {
					server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
					q = hides(t, g, server, "photos", wire.Folder)
				} else {
					q = relocates(t, g, server, "photos", "pictures", wire.Folder)
				}
				// The engine ends after the files were hidden, and before it could write that down.
				hasGone := func() bool { _, isThere := server.Objects()["photos/a.jpg"]; return !isThere }
				q.before = func(string) error {
					if hasGone() {
						return errEnds
					}
					return nil
				}
				if way == wire.WayCopy { // it is right after the seal
					stop := make(chan struct{})
					q.stop = stop
					q.before = func(what string) error {
						if what == "Seal" {
							close(stop)
						}
						return nil
					}
				}
				if err := q.call(t.Context()); err == nil {
					t.Fatal("the first call has come to its end")
				}
				q.stop, q.before = nil, func(string) error { return nil }
				q.restart()
				server.Set(func(w *s3test.Switches) { w.Denies, w.IsFull = []string{right}, right == "" })
				err := q.finish()
				if errors.As(err, new(*queue.Refused)) || err != nil && strings.Contains(err.Error(), "nothing was") {
					t.Errorf("got %v, although everything is at its new place", err)
				}
				if mayEnd := right != "s3:DeleteObject" || way == wire.WayVersions; mayEnd != (err == nil) {
					t.Errorf("got %v", err)
				}
				if way == wire.WayVersions && err == nil && !hasGone() {
					t.Error("the files are there again")
				}
			})
		}
	}
}

// The bucket keeps versions only since the try-out, so nobody has found out yet whether this key can take a marker away.
func TestTryOutAfterVersionsWereSwitchedOn(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:DeleteObjectVersion"} })
	fill(server, photos)
	first := relocates(t, g, server, "z", "y", wire.File)
	if err := first.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	store := func() wire.Way {
		t.Helper()
		store, err := first.files.Store(t.Context(), g.at("photos"))
		if err != nil {
			t.Fatal(err)
		}
		return store.Way
	}
	if way := store(); way != wire.WayVersions {
		t.Fatalf("got the way %s", way)
	}
	q := hides(t, g, server, "photos", wire.Folder)
	q.files = first.files
	wantRefusal(t, q.call(t.Context()), wire.CodeRemoteDenied, "s3:DeleteObjectVersion")
	if _, isThere := server.Objects()["photos/a.jpg"]; !isThere {
		t.Error("it is hidden, and nobody can bring it back")
	}
	// The next one asks only whether that is still so, and leaves nothing in the bucket.
	store()
	server.Requests()
	left := len(server.Versions())
	if err := q.call(t.Context()); err == nil {
		t.Error("the second one was not refused")
	}
	if n := server.Requests()["PutObject"]; n > 0 || len(server.Versions()) != left {
		t.Errorf("the bucket was tried out %d times more", n)
	}
	server.Set(func(w *s3test.Switches) { w.Denies = nil })
	server.Fail(func(r s3test.Request) s3test.Fault { // the question can fail like every other one
		if r.Operation == "DeleteObjects" {
			server.Fail(nil)
			return s3test.Broken
		}
		return s3test.None
	})
	if store(); q.finish() != nil {
		t.Error("the key may do it by now, and the deletion was refused")
	}
	wantObjects(t, server, map[string]string{"photos.txt": "not in the folder", "y": "last"})
	if err := q.show(t.Context()); err != nil {
		t.Error(err)
	}
}

// Where a deletion sets no marker, nobody could bring anything back. So the first deletion hides nothing and comes again, and
// then the bucket counts as one without versions.
func TestStoreWithoutMarkers(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.NoMarkers = s3test.Enabled, true })
	fill(server, photos)
	files := New(runtime)
	way := func() wire.Way {
		t.Helper()
		store, err := files.Store(t.Context(), g.at("photos"))
		if err != nil {
			t.Fatal(err)
		}
		return store.Way
	}
	if way() != wire.WayVersions {
		t.Fatal("nobody knows it before the try-out")
	}
	q := hides(t, g, server, "photos", wire.Folder)
	q.files = files
	err := q.call(t.Context())
	wantCode(t, err, wire.CodeRemoteError) // which the queue tries again
	if errors.As(err, new(*queue.Refused)) || strings.Contains(err.Error(), "s3:") || q.r.Begun {
		t.Errorf("got %v, begun: %v", err, q.r.Begun)
	}
	wantObjects(t, server, photos)
	if way() != wire.WayCopy {
		t.Fatal("the bucket still counts as one that hides")
	}
	q = relocates(t, g, server, "photos", trashedPhotos, wire.Folder)
	q.files = files
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, movedTo(photos, "photos/", trashedPhotos+"/"))
	b := relocates(t, g, server, trashedPhotos, "photos", wire.Folder)
	b.files = files
	if err := b.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, photos)
	if n := len(server.Objects()); n != len(photos) {
		t.Errorf("%d objects are left of the try-out", n-len(photos))
	}
	// Deleting for good works too, by the engine that knows it and by a new one.
	for _, by := range []*Files{files, New(runtime)} {
		server.Put(inTrash+"/x/1", "one")
		server.Put(inTrash+"/x/2", "two")
		n := &news{}
		err := by.Erase(t.Context(), queue.Erase{Folder: g.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "1", Name: "x", Kind: wire.Folder}}}, n.erasing(t))
		n.wantGone(t, err, "x")
		wantObjects(t, server, photos)
	}
}

// Not every service names the marker in its answer. Then the list has it.
func TestTryOutWithMarkersThatOnlyAListHas(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.SilentMarkers = s3test.Enabled, true })
	fill(server, photos)
	q := hides(t, g, server, "photos", wire.Folder)
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	if way, err := q.files.Store(t.Context(), g.at("photos")); err != nil || way.Way != wire.WayVersions {
		t.Errorf("got %v, %v", way, err)
	}
	wantObjects(t, server, map[string]string{"photos.txt": photos["photos.txt"], "z": photos["z"]})
	wantNoTrial(t, server)
	if err := q.show(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, photos)
}

// Nobody may ask whether the bucket keeps versions, but each answer names one. So the user reads that something stays.
func TestRelocateNamesOldVersionsWithoutTheRightToAsk(t *testing.T) {
	for name, test := range map[string]struct {
		versions  s3test.Versioning
		noMarkers bool // the bucket says that it keeps versions, but that is of no use
		denies    []string
	}{
		"may not ask":             {s3test.Enabled, false, []string{"s3:GetBucketVersioning"}},
		"may not see any version": {s3test.Enabled, false, []string{"s3:GetBucketVersioning", "s3:ListBucketVersions"}},
		"without markers":         {s3test.Enabled, true, nil},
		"without versions":        {s3test.Never, false, []string{"s3:GetBucketVersioning"}},
	} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) {
			w.Versions, w.NoMarkers, w.Denies = test.versions, test.noMarkers, test.denies
		})
		server.Put("a", "content")
		q := relocates(t, g, server, "a", ".filebridge-trash/op1/a", wire.File)
		if way, err := q.files.Store(t.Context(), g.at("a")); err != nil || way.Way != wire.WayCopy && !test.noMarkers {
			t.Errorf("%s: got %v, %v", name, way, err)
		}
		if err := q.call(t.Context()); err != nil {
			t.Fatal(name, err)
		}
		if hasWarned := len(q.warnings) == 1 && strings.Contains(q.warnings[0], "kept versions"); hasWarned != (test.versions == s3test.Enabled) {
			t.Errorf("%s: got the warnings %q", name, q.warnings)
		}
		if way, err := q.files.Store(t.Context(), g.at("a")); err != nil || way.Way != wire.WayCopy {
			t.Errorf("%s, afterwards: got %v, %v", name, way, err)
		}
	}
	// A key that loses the right in the middle of a deletion does not hear that the bucket has stopped to keep versions.
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	fill(server, photos)
	q := hides(t, g, server, "photos", wire.Folder)
	q.before = func(what string) error {
		if what == "Counted" {
			server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:GetBucketVersioning"} })
		}
		return nil
	}
	wantCode(t, q.call(t.Context()), wire.CodeRemoteDenied)
	wantObjects(t, server, photos)
}

// A server refuses the ETag for a deletion of one file, and does not look at it for many. So each one goes without it, after a
// look. An erase begins with that without a try-out.
func TestRemoveWithoutAnETag(t *testing.T) {
	for _, set := range []func(*s3test.Switches){
		func(w *s3test.Switches) { w.IgnoresDeleted, w.RefusesDeleted = true, true },
		func(w *s3test.Switches) { w.IgnoresDeleted, w.RefusesDeleted, w.Versions = true, true, s3test.Enabled },
		func(w *s3test.Switches) { w.MostDeleted, w.RefusesDeleted = 2, true },
		func(w *s3test.Switches) { w.RefusesMany, w.RefusesDeleted = true, true },
	} {
		g, server := objectStore(t, nil)
		server.Set(set)
		fill(server, photos)
		q := relocates(t, g, server, "photos", "pictures", wire.Folder)
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, server, movedTo(photos, "photos/", "pictures/"))
		wantConditions(t, q, false)
		wantNoTrial(t, server)
		// Somebody writes in the last moment.
		old := stored{key: "z", etag: server.Versions()["z"][0].ETag}
		server.Put("z", "NEW")
		withBucket(t, q.files, g.id, func(ctx context.Context, s *bucket) {
			if err := s.tryOut(ctx, "z", false); err != nil {
				t.Error(err)
			}
			if _, refused, err := s.remove(ctx, []stored{old}); err != nil || len(refused) > 0 {
				t.Errorf("got %v, %v", refused, err)
			}
		})
		if got := server.Objects()["z"]; got != "NEW" {
			t.Errorf("z is %q, and somebody has just written it", got)
		}
	}
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.RefusesMany, w.RefusesDeleted, w.NoVersions = true, true, true })
	fill(server, map[string]string{inTrash + "/x/1": "one", inTrash + "/x/2": "two"})
	n := &news{}
	err := New(runtime).Erase(t.Context(), queue.Erase{Folder: g.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "1", Name: "x", Kind: wire.Folder}}}, n.erasing(t))
	n.wantGone(t, err, "x")
	wantObjects(t, server, map[string]string{})
}

// The question for the versions gets such an error. If that counted as a bucket without versions, nobody would find out that this
// key can bring nothing back.
func TestTryOutWithoutAnAnswerAboutVersions(t *testing.T) {
	for n := range 4 {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions, w.Denies = s3test.Enabled, []string{"s3:DeleteObjectVersion"} })
		fill(f.server, photos)
		var i atomic.Int32
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if !about(r, "versioning") || int(i.Add(1)) != n {
				return false
			}
			say(w, http.StatusBadRequest, "ExpiredToken")
			return true
		})
		q := hides(t, g, f.server, "photos", wire.Folder)
		err := q.call(t.Context())
		if wire.CodeOf(err) == wire.CodeRemoteAuthFailed {
			err = q.call(t.Context())
		}
		if wantCode(t, err, wire.CodeRemoteDenied); f.server.Objects()["photos/a.jpg"] != photos["photos/a.jpg"] {
			t.Errorf("after no answer to question %d, it is hidden, and nobody can bring it back", n)
		}
	}
}

const partsStay = `Parts of copies of "d" stay in the bucket, because the service refuses to delete them.`

// If the parts of a copy that has not ended may not go, nobody would ever hear of them.
func TestRelocateNamesPartsThatStay(t *testing.T) {
	denied := func() (*target, *front) {
		g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
		f.server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:AbortMultipartUpload"} })
		f.server.Put("d/a", "content of a")
		return g, f
	}
	wantOne := func(q *relocating) {
		t.Helper()
		if len(q.warnings) != 1 || !strings.HasPrefix(q.warnings[0], partsStay) || !strings.Contains(q.warnings[0], "s3:AbortMultipartUpload") {
			t.Errorf("got the warnings %q", q.warnings)
		}
	}
	cancelled := func(t *testing.T, code string) {
		g, f := denied()
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if code == "" || r.Method != http.MethodDelete || !about(r, "uploadId") {
				return false
			}
			say(w, 501, code)
			return true
		})
		q := relocates(t, g, f.server, "d", "e", "")
		q.stop = make(chan struct{})
		f.set(func(r *http.Request) mishap {
			if about(r, "partNumber") {
				f.hook = nil
				close(q.stop)
			}
			return noMishap
		})
		if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := q.undo(); err != nil {
			t.Error(err)
		}
		if left := f.server.Unfinished(); len(left) != 1 {
			t.Errorf("got the copies in parts %q, want one", left)
		}
		wantOne(q)
	}
	t.Run("after a cancellation", func(t *testing.T) { cancelled(t, "") })
	t.Run("at a server that does not know it", func(t *testing.T) { cancelled(t, "NotImplemented") })
	t.Run("of an original that was changed", func(t *testing.T) {
		g, f := denied()
		f.set(func(r *http.Request) mishap {
			if about(r, "partNumber") {
				f.hook = nil
				f.server.Put("d/a", "CONTENT OF A")
			}
			return noMishap
		})
		q := relocates(t, g, f.server, "d", "e", "")
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		if got := f.server.Objects(); !maps.Equal(got, map[string]string{"e/a": "CONTENT OF A"}) || len(f.server.Unfinished()) == 0 {
			t.Errorf("got the objects %q", got)
		}
		wantOne(q)
	})
	// The old one comes back beside a new one, so that is a copy, also where the bucket keeps versions.
	t.Run("on the way back by versions", func(t *testing.T) {
		g, f := denied()
		f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		q := relocates(t, g, f.server, "d", "", "")
		q.r.Way, q.r.Phase = wire.WayVersions, queue.PhaseRemove
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.server.Put("d/a", "another one")
		f.set(func(r *http.Request) mishap {
			if about(r, "partNumber") {
				return answersDenied
			}
			return noMishap
		})
		q.r.From, q.r.To = "", "d"
		if err := q.call(t.Context()); err == nil || len(f.server.Unfinished()) != 1 {
			t.Errorf("got %v and the copies in parts %q", err, f.server.Unfinished())
		}
		wantOne(q)
	})
	// Whoever writes down that nothing is left has said it before, because the engine can end right after that.
	t.Run("before their ids are forgotten", func(t *testing.T) {
		g, f := denied()
		q := relocates(t, g, f.server, "d", "e", "")
		f.set(func(r *http.Request) mishap {
			if about(r, "partNumber") {
				f.hook = nil
				f.server.Put("d/a", "CONTENT OF A")
			}
			return noMishap
		})
		q.before = func(what string) error {
			for _, o := range q.parts[0] {
				if what == "Save" && o.Parts == "" && len(f.server.Unfinished()) > 0 && len(q.uploads) > 0 && len(q.warnings) == 0 {
					t.Error("the parts are forgotten, and nobody has said a word")
				}
			}
			return nil
		}
		if err := q.finish(); err != nil {
			t.Error(err)
		}
	})
}
