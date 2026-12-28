package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// stopsAtSeal lets a call end when all copies are there, as if somebody had cancelled just then.
func (q *relocating) stopsAtSeal() {
	q.t.Helper()
	q.before = func(what string) error {
		if what == "Seal" {
			return context.Canceled
		}
		return nil
	}
	if err := q.call(q.t.Context()); !errors.Is(err, context.Canceled) {
		q.t.Fatalf("got %v, want the error of Seal", err)
	}
	q.before = func(string) error { return nil }
}

// The service refuses one question about versions, for a reason that has nothing to do with them. That is no proof that
// nothing is hidden, neither at the new place nor behind an original.
func TestRelocateSparesWhenAQuestionIsRefused(t *testing.T) {
	for _, hidden := range []string{"e/a", "d/a"} {
		for _, refusal := range []struct {
			status int
			code   string
		}{{400, "ExpiredToken"}, {403, "RequestTimeTooSkewed"}, {403, "InvalidAccessKeyId"}, {400, "BadRequest"}, {403, "AccessDenied"}} {
			for _, what := range []string{"versioning", "versions"} {
				if what == "versions" && refusal.code == "AccessDenied" {
					continue // whoever may not see versions has never deleted anything by them
				}
				for number := int32(1); ; number++ {
					g, f := storeWithFront(t, nil)
					f.server.Set(func(w *s3test.Switches) { w.NoNullID = true })
					hiddenOld(f.server, hidden)
					fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
					suspend(f.server)
					var asked atomic.Int32
					f.answering(func(w http.ResponseWriter, r *http.Request) bool {
						if !about(r, what) || asked.Add(1) != number {
							return false
						}
						say(w, refusal.status, refusal.code)
						return true
					})
					q := relocates(t, g, f.server, "d", "e", "")
					err := q.call(t.Context())
					if asked.Load() < number {
						break
					}
					if err == nil || q.seals > 0 {
						t.Errorf("%s: question %d for %s gets %s: got %v and %d seals", hidden, number, what, refusal.code, err, q.seals)
					}
					wantCode(t, q.finish(), wire.CodeCannotMove)
					if q.r.Begun {
						if err := q.undo(); err != nil {
							t.Error(err)
						}
					}
					wantHiddenOld(t, f.server, hidden)
					wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
				}
			}
		}
	}
}

// The answer to a deletion is lost, and then the service refuses to list anything. If the move ended with that, the original
// would seem to have stayed. Whoever deletes the copy then would lose both, as soon as the deletion arrives.
func TestRelocateWaitsBehindARefusal(t *testing.T) {
	for _, isNew := range []bool{false, true} {
		g, f := storeWithFront(t, nil)
		fill(f.server, map[string]string{"d/a": "of a"})
		q := relocates(t, g, f.server, "d", "e", "")
		q.stopsAtSeal()
		f.server.Fail(func(r s3test.Request) s3test.Fault {
			if strings.HasPrefix(r.Operation, "Delete") {
				return s3test.Late
			}
			return s3test.None
		})
		if err := q.call(t.Context()); err == nil || errors.Is(err, queue.ErrAtWork) {
			t.Fatalf("the deletion: %v", err)
		}
		if isNew {
			q.restart()
		}
		refuses := func(code string) {
			f.answering(func(w http.ResponseWriter, _ *http.Request) bool {
				say(w, http.StatusForbidden, code)
				return true
			})
		}
		refuses("InvalidAccessKeyId") // which nobody sends again and again
		wantCode(t, q.call(t.Context()), wire.CodeRemoteAuthFailed)
		refuses("AccessDenied")
		if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
			t.Errorf("new engine %t: got %v, want ErrAtWork", isNew, err)
		}
		f.server.Deliver()
		q.wait()
		wantCode(t, q.call(t.Context()), wire.CodeRemoteDenied)
		f.server.Fail(nil)
		f.answering(nil)
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		wantObjects(t, f.server, map[string]string{"e/a": "of a"})
	}
}

// A question for the older one that would be replaced is refused. That says nothing about its content.
func TestRelocateBackWhenAQuestionIsRefused(t *testing.T) {
	g, f := storeWithFront(t, nil)
	hiddenOld(f.server, "photos/a")
	f.server.Set(func(w *s3test.Switches) { w.RandomETags = true })
	f.server.Put(trashedPhotos+"/a", "the only one")
	suspend(f.server)
	var asked atomic.Int32
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodHead || !about(r, "versionId") || asked.Add(1) != 1 {
			return false
		}
		say(w, 400, "ExpiredToken")
		return true
	})
	q := relocates(t, g, f.server, trashedPhotos, "photos", "")
	if err := q.call(t.Context()); err == nil || strings.Contains(err.Error(), "the bucket still has an older") {
		t.Errorf("got %v", err)
	}
	if err := q.finish(); err != nil {
		t.Error(err)
	}
	wantObjects(t, f.server, map[string]string{"photos/a": "the only one"})
}

// saysOfLocks changes what the server of the tests says about a version that is locked.
func saysOfLocks(f *front, code string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") {
			return false
		}
		got := httptest.NewRecorder()
		f.server.ServeHTTP(got, r)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(got.Code)
		_, _ = io.WriteString(w, strings.ReplaceAll(got.Body.String(), "<Code>AccessDenied</Code>", "<Code>"+code+"</Code>"))
		return true
	}
}

const onlyHidden = `The service refuses to delete some of the copies of "d" for good, `

// A bucket locks every new object, so nobody can delete a copy. A marker hides it, whatever code the server has for a lock,
// and the user reads once that something stays.
func TestCopiesThatAreLocked(t *testing.T) {
	for _, code := range []string{"AccessDenied", "InvalidRequest"} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions, w.LockedUntil = s3test.Enabled, time.Now().Add(time.Hour) })
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		f.answering(saysOfLocks(f, code))
		q := relocates(t, g, f.server, "d", "e", "")
		q.stopsAtSeal()
		if err := q.undo(); err != nil {
			t.Errorf("%s: %v", code, err)
		}
		wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		if len(q.warnings) != 1 || !strings.HasPrefix(q.warnings[0], onlyHidden) {
			t.Errorf("%s: got the warnings %q", code, q.warnings)
		}
	}
}

// A copy of an original that somebody changes meanwhile goes behind a marker too, and the rename goes on.
func TestRelocateTakesBackWhatIsLocked(t *testing.T) {
	for _, code := range []string{"AccessDenied", "InvalidRequest"} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions, w.LockedUntil = s3test.Enabled, time.Now().Add(time.Hour) })
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		locked, lists := saysOfLocks(f, code), 0
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("prefix") == "d/" && f.server.Objects()["e/a"] != "" {
				if lists++; lists == 1 {
					f.server.Put("d/a", "changed")
				}
			}
			return locked(w, r)
		})
		q := relocates(t, g, f.server, "d", "e", "")
		if err := q.finish(); err != nil {
			t.Errorf("%s: %v", code, err)
		}
		wantObjects(t, f.server, map[string]string{"e/a": "changed", "e/b": "of b"})
		if len(q.warnings) != 1 || !strings.HasPrefix(q.warnings[0], onlyHidden) {
			t.Errorf("%s: got the warnings %q", code, q.warnings)
		}
	}
}

// Between the request that deletes a copy by its version and the marker in its place, somebody suspends the versions. Then the
// marker would replace what was deleted there before.
func TestUndoAsksBeforeEachMarker(t *testing.T) {
	g, f := storeWithFront(t, nil)
	hiddenOld(f.server, "e/a")
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	f.server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:DeleteObjectVersion"} })
	q := relocates(t, g, f.server, "d", "e", "")
	q.stopsAtSeal()
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") {
			return false
		}
		f.answering(nil)
		f.server.ServeHTTP(w, r)
		suspend(f.server)
		return true
	})
	err := q.undo()
	if wantCode(t, err, wire.CodeRemoteDenied); !strings.HasPrefix(textOf(err), `1 copy of "d" is still at "e", because the service refuses to delete it`) {
		t.Errorf("got %v", err)
	}
	wantHiddenOld(t, f.server, "e/a")
	wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b", "e/a": "of a"})
}

// The sign-in has run out just when parts of a copy have to go. The next call takes them away.
func TestRelocateTakesPartsAwayLater(t *testing.T) {
	for _, isCancelled := range []bool{false, true} {
		g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
		f.server.Put("d/a", "content of a")
		f.set(func(r *http.Request) mishap {
			if about(r, "partNumber") {
				return answersBusy
			}
			return noMishap
		})
		q := relocates(t, g, f.server, "d", "e", "")
		wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
		f.set(nil)
		var asked atomic.Int32
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodDelete || !about(r, "uploadId") || asked.Add(1) != 1 {
				return false
			}
			say(w, 400, "ExpiredToken")
			return true
		})
		want := map[string]string{"e/a": "content of a"}
		if isCancelled {
			q.r.Phase, want = queue.PhaseUndo, map[string]string{"d/a": "content of a"}
		}
		wantCode(t, q.call(t.Context()), wire.CodeRemoteAuthFailed)
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		wantObjects(t, f.server, want)
	}
}

// If some originals may not go, and others have no copy because somebody has written them meanwhile, nobody may believe that
// the old folder has nothing else.
func TestRelocateNamesWhatIsOnlyAtTheOldPlace(t *testing.T) {
	const why = `, because the service refuses to delete it: the server says "AccessDenied"; `
	for _, test := range []struct {
		from, to, path string
		new            []string
		text           string
	}{
		{"d", "e", "d", nil, `all of "d" is at "e", but 1 file is still at the old place too` + why + `try again when this key may delete there`},
		{"d", "e", "d", []string{"new"}, `all of "d" is at "e", but 1 file is still at the old place too` + why +
			`1 file is only there, because somebody has added or changed something meanwhile, and the first one is "d/new"; try again when this key may delete there`},
		{"d", "e", "d", []string{"new", "b"}, `all of "d" is at "e", but 1 file is still at the old place too` + why +
			`2 files are only there, because somebody has added or changed something meanwhile, and the first one is "d/b"; try again when this key may delete there`},
		{trashedPhotos, "photos", "photos", nil, `all of "photos" is at "photos", but 1 file is still at the old place in the trash too` + why + `try again when this key may delete there`},
	} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.Protected = []string{test.from + "/a"} })
		fill(server, map[string]string{test.from + "/a": "of a", test.from + "/b": "of b"})
		q := relocates(t, g, server, test.from, test.to, "")
		q.before = func(what string) error {
			for _, name := range test.new {
				if what == "Seal" {
					server.Put(test.from+"/"+name, "only here")
				}
			}
			return nil
		}
		err := q.call(t.Context())
		if wantCode(t, err, wire.CodeRemoteDenied); textOf(err) != test.text {
			t.Errorf("got %q\nwant %q", err, test.text)
		}
		if len(q.warnings) > 0 {
			t.Errorf("got the warnings %q", q.warnings)
		}
	}
}

// A bucket keeps versions, and its server answers the question for them with an ordinary list. So an empty answer proves nothing
// about the trash.
func TestRelocateBackWithoutAListOfVersions(t *testing.T) {
	for _, versions := range []s3test.Versioning{s3test.Suspended, s3test.Enabled} {
		for _, kind := range []wire.EntryKind{wire.Folder, wire.File} {
			g, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions, w.NoVersions = versions, true })
			objects := thingAt(trashedPhotos, kind)
			fill(server, objects)
			q := relocates(t, g, server, trashedPhotos, "photos", kind)
			if err := q.call(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantObjects(t, server, movedTo(objects, trashedPhotos, "photos"))
		}
	}
}

// Another program writes a file with such a name after the look. Nobody could take its original away, so the folder stays,
// and that is known before anything goes.
func TestRelocateRefusesAStrangeNameThatComesLater(t *testing.T) {
	for name, text := range map[string]string{
		"x\x01":  `"d/x\x01" has a name that cannot be sent to the service, so "d" stays`,
		"../x":   `"d/../x" has a name that some programs read as another folder, so "d" stays`,
		"\xff.x": `has a name that cannot be sent to the service, so "d" stays`,
	} {
		g, f := storeWithFront(t, nil)
		objects := map[string]string{"d/a": "of a", "d/b": "of b"}
		fill(f.server, objects)
		f.set(func(r *http.Request) mishap {
			if r.URL.Path == "/"+s3test.Bucket+"/e/a" {
				f.hook = nil
				f.server.Put("d/"+name, "strange")
			}
			return noMishap
		})
		q := relocates(t, g, f.server, "d", "e", "")
		err := q.call(t.Context())
		if wantCode(t, err, wire.CodeCannotMove); !strings.Contains(fmt.Sprint(err), text) || errors.As(err, new(*queue.Refused)) || q.seals > 0 {
			t.Errorf("got %v and %d seals, want %q", err, q.seals, text)
		}
		if err := q.undo(); err != nil {
			t.Error(err)
		}
		objects["d/"+name] = "strange"
		wantObjects(t, f.server, objects)
	}
}

// After the seal, another program writes such a file to both places. The library would send another name for it, and there can
// be a file with that one.
func TestRelocateLeavesAStrangeNameAlone(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Put("d/a", "of a")
	others := map[string]string{"d/x\x01": "strange", "e/x\x01": "strange", "d/x\uFFFD": "strange", "d/../x": "strange", "e/../x": "strange"}
	q := relocates(t, g, server, "d", "e", "")
	q.before = func(what string) error {
		if what == "Seal" {
			fill(server, others)
		}
		return nil
	}
	if err := q.call(t.Context()); err != nil {
		t.Error(err)
	}
	others["e/a"] = "of a"
	wantObjects(t, server, others)
	if len(q.warnings) != 1 || !strings.Contains(q.warnings[0], "3 files are still at the old place") {
		t.Errorf("got the warnings %q", q.warnings)
	}
}

// The key stops working while objects go one by one. Nobody has to hear that for each of them.
func TestRelocateWithAKeyThatEnds(t *testing.T) {
	const many = 5 * atOnce * 4
	for name, set := range map[string]func(*s3test.Switches){
		"ignores conditions": func(w *s3test.Switches) { w.IgnoresDeleted = true },
		"one by one":         func(w *s3test.Switches) { w.RefusesMany = true },
		"versions":           func(w *s3test.Switches) { w.RefusesMany, w.Versions = true, s3test.Enabled },
	} {
		for _, isCancelled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cancelled=%v", name, isCancelled), func(t *testing.T) {
				t.Parallel()
				g, f := storeWithFront(t, nil)
				f.server.Set(set)
				objects := map[string]string{}
				for i := range many {
					objects[fmt.Sprintf("d/%03d", i)] = "x"
				}
				fill(f.server, objects)
				q := relocates(t, g, f.server, "d", "e", "")
				q.stopsAtSeal()
				place := "/" + s3test.Bucket + "/d/"
				if isCancelled {
					q.r.Phase, place = queue.PhaseUndo, "/"+s3test.Bucket+"/e/"
				}
				var hasEnded atomic.Bool
				var asked atomic.Int32
				f.answering(func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, place) {
						hasEnded.Store(true)
					}
					if !hasEnded.Load() {
						return false
					}
					asked.Add(1)
					say(w, 403, "InvalidAccessKeyId")
					return true
				})
				wantCode(t, q.call(t.Context()), wire.CodeRemoteAuthFailed)
				if n := asked.Load(); n > 4*atOnce+1 {
					t.Errorf("%d requests with a key that has ended", n)
				}
				f.answering(nil)
				want := objects
				if !isCancelled {
					want = movedTo(objects, "d/", "e/")
				}
				if err := q.finish(); err != nil {
					t.Error(err)
				}
				wantObjects(t, f.server, want)
			})
		}
	}
}
