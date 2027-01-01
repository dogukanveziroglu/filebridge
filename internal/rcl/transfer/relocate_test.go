package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// relocating does what the queue does around Relocate, with a database in memory.
type relocating struct {
	t      testing.TB
	files  *Files
	server *s3test.Server
	r      queue.Relocation
	parts  map[int][]queue.Object
	// uploads are the ids of all copies in parts that were ever saved, with their names. If the engine ends before that,
	// nobody knows the id.
	uploads map[string]string
	stop    chan struct{}
	// arrive lets the requests happen that have hung on the way.
	arrive func()
	// rest waits for the requests that were at the server when the engine ended.
	rest func()

	counted  queue.Counted
	seals    int
	warnings []string
	progress []wire.ObjectProgress
	// before is called in front of every function that writes something down.
	before func(what string) error
}

const trashedPhotos = ".filebridge-trash/op1/photos"

func relocates(t testing.TB, g *target, server *s3test.Server, from, to string, kind wire.EntryKind) *relocating {
	return &relocating{t: t, files: New(runtime), server: server, parts: map[int][]queue.Object{}, uploads: map[string]string{}, before: func(string) error { return nil }, arrive: func() {}, rest: func() {},
		r: queue.Relocation{ID: fmt.Sprintf("r%d", number.Add(1)), Connection: g.id, Way: wire.WayCopy, From: from, To: to, Kind: kind, Phase: queue.PhaseCopy}}
}

func (q *relocating) call(ctx context.Context) error {
	q.t.Helper()
	if !q.r.Begun && q.r.From != "" { // a way back needs what the deletion has written
		q.parts = map[int][]queue.Object{}
	}
	do := func(what string, fn func()) error {
		err := q.before(what)
		if err == nil {
			fn()
		}
		return err
	}
	err := q.files.Relocate(ctx, q.r, queue.Relocating{
		Stop:    q.stop,
		Counted: func(c queue.Counted) error { return do("Counted", func() { q.counted, q.r.Begun = c, true }) },
		Known:   func(part int) ([]queue.Object, error) { return slices.Clone(q.parts[part]), nil },
		Save: func(part int, list []queue.Object) error {
			return do("Save", func() {
				q.parts[part] = append([]queue.Object{}, list...)
				for _, o := range list {
					if o.Parts != "" {
						q.uploads[o.Parts] = o.Name
					}
				}
			})
		},
		Seal: func() error {
			return do("Seal", func() {
				q.seals++
				if q.r.Phase != queue.PhaseCopy {
					q.t.Errorf("Seal in the phase %s", q.r.Phase)
				}
				q.r.Phase = queue.PhaseRemove
			})
		},
		Moved: func(p wire.ObjectProgress) { q.progress = append(q.progress, p) },
		Warn:  func(text string) { q.warnings = append(q.warnings, text) },
	})
	wantReadable(q.t, err)
	return err
}

// wantReadable fails if an error has a text of the S3 library, which nobody understands.
func wantReadable(t testing.TB, err error) {
	t.Helper()
	for _, raw := range []string{"operation error", "api error", "response error", "StatusCode", "RequestID", "http://"} {
		if err != nil && strings.Contains(err.Error(), raw) {
			t.Errorf("got the text %q", err)
		}
	}
}

// wait lets the time pass that a request without an answer can need.
func (q *relocating) wait() {
	q.arrive()
	q.files.mu.Lock()
	defer q.files.mu.Unlock()
	long := time.Now().Add(-time.Hour)
	q.files.heard[q.r.Connection] = long
	if i := q.files.items[q.r.ID]; i != nil && i.late.isOpen() {
		i.late.since = long
	}
}

// wantNoParts fails if there are parts of a copy that has not ended.
func (q *relocating) wantNoParts() {
	q.t.Helper()
	for id, name := range q.uploads {
		r := httptest.NewRequest(http.MethodDelete, q.server.URL+"/", nil)
		r.URL.Path, r.URL.RawQuery = "/"+s3test.Bucket+"/"+q.r.To+"/"+name, "uploadId="+id
		w := httptest.NewRecorder()
		if q.server.ServeHTTP(w, r); w.Code != http.StatusNotFound {
			q.t.Errorf("the copy in parts of %q has not ended", name)
		}
	}
}

// restart is a new engine with the same database.
func (q *relocating) restart() {
	old := q.files
	eventually(q.t, "the end of the call", func() bool { return !old.isBusy(q.r.ID) })
	if _, leave, err := old.take(q.t.Context(), q.r.ID); err != nil { // so that nothing of the call comes after what the test does now
		q.t.Fatal(err)
	} else {
		leave()
	}
	q.rest()
	q.files = New(runtime)
}

// finish calls again until nothing is left to do, as the queue does after errors that can pass.
func (q *relocating) finish() error {
	q.t.Helper()
	for range 30 {
		err := q.call(q.t.Context())
		switch code := wire.CodeOf(err); {
		case errors.Is(err, queue.ErrAtWork):
			q.wait()
		case err == nil, err == queue.ErrExists, code != wire.CodeRemoteUnreachable && code != wire.CodeRemoteTimeout && code != wire.CodeRemoteError:
			return err
		}
	}
	q.t.Fatal("the relocation does not end")
	return nil
}

// undo takes everything back, as after a cancellation.
func (q *relocating) undo() error {
	q.t.Helper()
	q.r.Phase, q.stop = queue.PhaseUndo, nil
	return q.finish()
}

// moved returns the objects with other keys for those that begin with from.
func movedTo(objects map[string]string, from, to string) map[string]string {
	all := map[string]string{}
	for key, content := range objects {
		if rest, isIn := strings.CutPrefix(key, from); isIn {
			key = to + rest
		}
		all[key] = content
	}
	return all
}

var photos = map[string]string{
	"photos/": "", "photos/a.jpg": "content of a", "photos/b/c+d %41é.jpg": "content of c, which is longer", "photos/e//f": "content of f",
	"photos.txt": "not in the folder", "z": "last",
}

// settings are the kinds of servers for which every rule has to hold.
var settings = []struct {
	name    string
	set     func(*s3test.Switches)
	options map[string]string
}{
	{"plain", func(w *s3test.Switches) { w.Page = 3 }, nil},
	{"random ETags", func(w *s3test.Switches) { w.RandomETags = true }, nil},
	{"with versions", func(w *s3test.Switches) { w.Versions = s3test.Enabled }, nil},
	{"suspended", func(w *s3test.Switches) { w.Versions = s3test.Suspended }, nil},
	{"random without conditions", func(w *s3test.Switches) {
		w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted, w.RandomETags = true, true, true, true
	}, nil},
	{"versions without conditions", func(w *s3test.Switches) {
		w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted, w.Versions = true, true, true, s3test.Enabled
	}, nil},
	{"without conditions", func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted = true, true, true }, nil},
	{"in parts", func(w *s3test.Switches) { w.RandomETags = true }, map[string]string{"copy_cutoff": "15B"}},
	{"in parts without conditions", func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresSource, w.IgnoresDeleted = true, true, true }, map[string]string{"copy_cutoff": "15B"}},
	{"suspended, and nobody says so", func(w *s3test.Switches) { w.Versions, w.NoNullID = s3test.Suspended, true }, nil},
	{"of Garage, without conditions", func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresDeleted, w.AnyVersion = true, true, true }, nil},
}

func TestRelocate(t *testing.T) {
	for _, setting := range settings {
		t.Run(setting.name, func(t *testing.T) {
			for _, way := range []struct{ from, to string }{{"photos", "pictures/2026"}, {"photos", trashedPhotos}} {
				g, server := objectStore(t, setting.options)
				server.Set(setting.set)
				fill(server, photos)
				q := relocates(t, g, server, way.from, way.to, wire.Folder)
				if err := q.call(t.Context()); err != nil {
					t.Fatalf("to %s: %v", way.to, err)
				}
				wantObjects(t, server, movedTo(photos, "photos/", way.to+"/"))
				if want := (queue.Counted{Kind: wire.Folder, Objects: 4, Bytes: 53}); q.counted != want {
					t.Errorf("counted %+v, want %+v", q.counted, want)
				}
				for key := range server.Objects() {
					if isTrial(key) {
						t.Errorf("%s is left of the try-out", key)
					}
				}
				back := relocates(t, g, server, way.to, "photos", "")
				if err := back.call(t.Context()); err != nil {
					t.Fatalf("back from %s: %v", way.to, err)
				}
				wantObjects(t, server, photos)
				for key, versions := range server.Versions() {
					if isInTrash(key) {
						t.Errorf("the trash still has %d versions of %s, which nobody sees", len(versions), key)
					}
				}
			}
		})
	}
}

func empty(server *s3test.Server) {
	for key, all := range server.Versions() {
		for _, v := range all {
			server.DeleteVersion(key, v.ID)
		}
	}
}

// Whatever happens to any one request, everything is at one of the two places in the end, and nothing at both. No original
// goes before Seal, and at no time is one of the files at neither place. Each request has one of the mishaps, and with
// FILEBRIDGE_MODEL_RUNS one after the other all of them.
func TestRelocateInTrouble(t *testing.T) {
	files := map[string]string{"photos/": "", "photos/a": "content of a", "photos/b/c": "content of c, which is longer", "z": "last"}
	const kinds = int(signInEnds)
	rounds := 1
	if os.Getenv("FILEBRIDGE_MODEL_RUNS") != "" {
		rounds = kinds
	}
	cell := 0
	for _, setting := range settings {
		for _, way := range []struct{ name, from, to string }{{"rename", "photos", "pictures"}, {"delete", "photos", trashedPhotos}, {"back", trashedPhotos, "photos"}} {
			for _, isCancelled := range []bool{false, true} {
				cell += 3
				first := cell // so that a request has another mishap in each setting
				t.Run(fmt.Sprintf("%s %s cancelled=%v", setting.name, way.name, isCancelled), func(t *testing.T) {
					t.Parallel()
					g, f := storeWithFront(t, setting.options)
					f.server.Set(setting.set)
					for round := range rounds {
						for n := 1; !t.Failed(); n++ {
							what := crashBefore + mishap((n+first+round)%kinds)
							if !inTroubleAt(t, g, f, movedTo(files, "photos/", way.from+"/"), way.from, way.to, n, what, isCancelled) {
								break
							}
						}
					}
				})
			}
		}
	}
}

// inTroubleAt does it with a mishap at the request with a number. It returns false if there is no such request.
func inTroubleAt(t *testing.T, g *target, f *front, files map[string]string, from, to string, n int, what mishap, isCancelled bool) bool {
	server := f.server
	empty(server)
	fill(server, files)
	q := relocates(t, g, server, from, to, wire.Folder)
	q.arrive, q.rest = f.arrive, func() { f.rest(t) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	count := 0
	f.crashWith(cancel)
	check := func() {
		objects := server.Objects()
		for key, content := range files {
			rest, isIn := strings.CutPrefix(key, from+"/")
			if got, isThere := objects[key]; isThere && got == content || !isIn {
				continue
			}
			if q.seals == 0 {
				t.Errorf("request %d: %s has gone before Seal", n, key)
			} else if got, isThere := objects[to+"/"+rest]; !isThere || got != content {
				t.Errorf("request %d: %s is nowhere", n, key)
			}
		}
	}
	f.set(func(r *http.Request) mishap {
		check()
		if count++; count == n {
			return what
		}
		return noMishap
	})
	err := q.call(ctx)
	if ctx.Err() != nil {
		q.restart()
	}
	request := f.set(func(*http.Request) mishap { check(); return noMishap })
	defer f.set(nil)
	hasHappened := request != ""
	hasSealed := q.seals > 0
	switch {
	case isCancelled && !hasSealed && hasHappened:
		err = q.undo()
	case err != nil:
		err = q.finish()
	}
	for tries := 0; err != nil && tries < 3; tries++ { // the user tries again, or the queue takes it back
		if what != answersDenied && what != signInEnds {
			t.Errorf("request %d (%s), mishap %d: %v", n, request, what, err)
		}
		if hasSealed = q.seals > 0; hasSealed {
			err = q.finish()
		} else {
			isCancelled = true
			err = q.undo()
		}
	}
	f.arrive()
	check()
	want := movedTo(files, from+"/", to+"/")
	if isCancelled && !hasSealed && hasHappened {
		want = files
		// What nobody can prove as ours stays at a visible place, and what is late can still come. The user reads both.
		if !strings.Contains(to, queue.TrashName) && len(q.warnings) > 0 {
			for key, content := range visibleIn(server) {
				if rest, isIn := strings.CutPrefix(key, to+"/"); isIn && files[from+"/"+rest] == content {
					server.Delete(key)
				}
			}
		}
	}
	if got := visibleIn(server); !maps.Equal(got, want) {
		t.Errorf("request %d (%s), mishap %d: got the objects %q, want %q, warnings %q", n, request, what, got, want, q.warnings)
	}
	q.wantNoParts()
	return hasHappened
}

// keepsEach answers a DeleteObjects in which a text is with an error for each object.
func keepsEach(with, code string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") {
			return false
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if !strings.Contains(string(body), with) {
			return false
		}
		answer := "<DeleteResult>"
		for _, o := range strings.Split(string(body), "<Key>")[1:] {
			key, _, _ := strings.Cut(o, "</Key>")
			answer += "<Error><Key>" + key + "</Key><Code>" + code + "</Code></Error>"
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, answer+"</DeleteResult>")
		return true
	}
}

// keepsVersions is a service where the key may not delete a version by its id.
var keepsVersions = keepsEach("<VersionId>", "AccessDenied")
