package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
		if r.Method != http.MethodHead || !about(r, "versionId") || asked.Add(1) > 2 { // the second time is right after the first one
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

// A key that lasts only for some hours ends, whatever has to hear it first. A HeadObject has no text in its answer, so that
// looks like a request which the server does not know, or like a right that is missing. The user has to sign in again, and
// nothing else is wrong.
func TestRelocateWhileTheSignInEnds(t *testing.T) {
	oneByOne, withVersions, late := settings[0], settings[0], settings[1]
	oneByOne.name, oneByOne.set = "one by one", func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresDeleted, w.RefusesMany = true, true, true }
	withVersions.name, withVersions.set = "versions one by one", func(w *s3test.Switches) { w.Versions, w.RefusesMany = s3test.Enabled, true }
	late.name = "late lists" // so only a HeadObject shows the copies
	for _, setting := range append(slices.Clone(settings), oneByOne, withVersions, late) {
		for _, way := range []struct{ name, from, to string }{{"rename", "d", "e"}, {"delete", "d", ".filebridge-trash/op1/d"}, {"back", ".filebridge-trash/op1/d", "d"}} {
			for _, isCancelled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, cancelled %t", setting.name, way.name, isCancelled), func(t *testing.T) {
					t.Parallel()
					g, f := storeWithFront(t, setting.options)
					f.server.Set(setting.set)
					before := map[string]string{way.from + "/a": "a content of more than fifteen bytes", way.from + "/b": "b content of more than fifteen bytes"}
					after := movedTo(before, way.from+"/", way.to+"/")
					if isCancelled {
						after = before
					}
					for n := int32(1); !t.Failed(); n++ {
						empty(f.server)
						fill(f.server, before)
						q := relocates(t, g, f.server, way.from, way.to, wire.Folder)
						if isCancelled {
							q.stopsAtSeal()
							q.r.Phase = queue.PhaseUndo
						}
						if isCancelled && setting.name != late.name { // an engine that has just started knows nothing of late lists
							q.files = New(runtime)
							q.files.hasAnswered(g.id)
							q.wait()
						}
						status, code := 400, "ExpiredToken"
						if n%2 == 0 {
							status, code = 403, "InvalidAccessKeyId"
						}
						var i atomic.Int32
						lists := listsLate(f.server, 3, false)
						if isCancelled {
							lists.shown[way.to+"/"] = map[string]s3test.Version{} // as before the copies
						}
						f.answering(func(w http.ResponseWriter, r *http.Request) bool {
							if i.Add(1) < n {
								return setting.name == late.name && lists.answer(w, r)
							}
							say(w, status, code)
							return true
						})
						err := q.call(t.Context())
						f.answering(nil)
						if i.Load() < n {
							if err != nil {
								t.Fatal(err)
							}
							return
						}
						if wire.CodeOf(err) != wire.CodeRemoteAuthFailed || errors.As(err, new(*queue.Refused)) {
							t.Errorf("from request %d on: got %v (%s)", n, err, wire.CodeOf(err))
						}
						if err := q.finish(); err != nil {
							t.Errorf("after request %d: %v", n, err)
						}
						wantObjects(t, f.server, after)
						if left := len(f.server.Objects()) - len(after); left > 0 {
							t.Errorf("after request %d: %d files of the try-out are left", n, left)
						}
						if setting.name != "suspended, and nobody says so" { // only markers can stay there
							wantNoTrial(t, f.server)
						}
					}
				})
			}
		}
	}
}

// One deletion gets an error about the sign-in, and the next request works again. That is no refusal of the object: nobody
// would try it again then, and it would be at both places, or behind a marker.
func TestRelocateWithOneRefusedDeletion(t *testing.T) {
	const locks = "locks, so markers go there" // and one of those gets the error
	for name, set := range map[string]func(*s3test.Switches){
		locks: func(w *s3test.Switches) {
			w.RefusesMany, w.Versions, w.LockedUntil = true, s3test.Enabled, time.Now().Add(time.Hour)
		},
		"one by one":         func(w *s3test.Switches) { w.RefusesMany = true },
		"ignores conditions": func(w *s3test.Switches) { w.IgnoresDeleted = true },
		"versions":           func(w *s3test.Switches) { w.RefusesMany, w.Versions = true, s3test.Enabled },
	} {
		for _, way := range []struct{ from, to string }{{"d", "e"}, {"d", ".filebridge-trash/op1/d"}, {".filebridge-trash/op1/d", "d"}} {
			for _, isCancelled := range []bool{false, true} {
				g, f := storeWithFront(t, nil)
				f.server.Set(set)
				before := map[string]string{way.from + "/a": "of a", way.from + "/b": "of b"}
				fill(f.server, before)
				q := relocates(t, g, f.server, way.from, way.to, wire.Folder)
				q.stopsAtSeal()
				place, want := way.from, movedTo(before, way.from+"/", way.to+"/")
				if isCancelled {
					q.r.Phase, place, want = queue.PhaseUndo, way.to, before
				}
				var isSaid atomic.Bool
				f.set(func(r *http.Request) mishap {
					if r.Method == http.MethodDelete && r.URL.Path == "/"+s3test.Bucket+"/"+place+"/a" && (name != locks || !about(r, "versionId")) && isSaid.CompareAndSwap(false, true) {
						return signInEnds
					}
					return noMishap
				})
				if err := q.call(t.Context()); wire.CodeOf(err) != wire.CodeRemoteAuthFailed || errors.As(err, new(*queue.Refused)) {
					t.Errorf("%s, %+v, cancelled %t: got %v (%s)", name, way, isCancelled, err, wire.CodeOf(err))
				}
				if err := q.finish(); err != nil {
					t.Errorf("%s, %+v, cancelled %t: %v", name, way, isCancelled, err)
				}
				wantObjects(t, f.server, want)
				for _, warning := range q.warnings {
					if name != locks && strings.HasPrefix(warning, onlyHidden) {
						t.Errorf("%s, %+v, cancelled %t: got the warning %q", name, way, isCancelled, warning)
					}
				}
			}
		}
	}
}

// The same for a HeadObject, whose answer has no text, so nobody can know that it is about the sign-in. The second one is good.
func TestRelocateWithOneRefusedLook(t *testing.T) {
	for _, way := range []struct{ from, to string }{{"d", "e"}, {"d", ".filebridge-trash/op1/d"}, {".filebridge-trash/op1/d", "d"}} {
		for _, isLate := range []bool{false, true} { // then it is about a copy that no list shows, or it is the one right before a deletion
			for _, isCancelled := range []bool{false, true} {
				g, f := storeWithFront(t, nil)
				f.server.Set(func(w *s3test.Switches) { w.IgnoresDeleted, w.RandomETags = !isLate, true })
				before := map[string]string{way.from + "/a": "of a"} // and nothing else for which the call would look again
				fill(f.server, before)
				q := relocates(t, g, f.server, way.from, way.to, wire.Folder)
				q.stopsAtSeal()
				place, want := way.from, movedTo(before, way.from+"/", way.to+"/")
				if isCancelled {
					q.r.Phase, want = queue.PhaseUndo, before
				}
				if isCancelled || isLate {
					place = way.to
				}
				if isLate {
					lists := listsLate(f.server, 3, false)
					lists.shown[way.to+"/"] = map[string]s3test.Version{} // as before the copies
					f.answering(lists.answer)
				}
				var isSaid atomic.Bool
				f.set(func(r *http.Request) mishap {
					if r.Method == http.MethodHead && r.URL.Path == "/"+s3test.Bucket+"/"+place+"/a" && isSaid.CompareAndSwap(false, true) {
						return signInEnds
					}
					return noMishap
				})
				if err := q.call(t.Context()); err != nil || !isSaid.Load() || len(q.warnings) > 1 {
					t.Errorf("%+v, late lists %t, cancelled %t: got %v and the warnings %q", way, isLate, isCancelled, err, q.warnings)
				}
				wantObjects(t, f.server, want)
			}
		}
	}
}

// The engine ends right after it has asked for the deletion of an outdated copy. If that arrives late, a server that does not
// look at the ETag deletes whatever has the name by then: perhaps the only copy of what somebody has written since.
func TestRelocateWaitsForWhatTheEngineBeforeHasTakenBack(t *testing.T) {
	for _, to := range []string{"e", ".filebridge-trash/op1/d"} {
		for _, isLikeGarage := range []bool{false, true} {
			for _, meanwhile := range []string{"", "an error", "an old list"} { // what the next engine gets first
				t.Run(fmt.Sprintf("to %s, Garage %t, %s", to, isLikeGarage, meanwhile), func(t *testing.T) {
					g, f := storeWithFront(t, nil)
					f.server.Set(func(w *s3test.Switches) { w.IgnoresNew, w.IgnoresDeleted, w.AnyVersion = true, true, isLikeGarage })
					fill(f.server, map[string]string{"d/a": "old", "d/b": "of b"})
					q := relocates(t, g, f.server, "d", to, wire.Folder)
					q.arrive = f.arrive
					var hasChanged, isLate atomic.Bool
					f.set(func(r *http.Request) mishap {
						if r.URL.Query().Get("prefix") == "d/" && len(visibleIn(f.server)) == 4 && hasChanged.CompareAndSwap(false, true) {
							f.server.Put("d/a", "new content")
						}
						if r.Method == http.MethodDelete && hasChanged.Load() && isLate.CompareAndSwap(false, true) {
							return comesLater
						}
						return noMishap
					})
					if err := q.call(t.Context()); err == nil || !isLate.Load() || q.seals > 0 {
						t.Fatalf("got %v, late: %t", err, isLate.Load())
					}
					q.restart()
					switch meanwhile {
					case "an error":
						isBusy := false
						f.set(func(r *http.Request) mishap {
							if about(r, "list-type") && !isBusy {
								isBusy = true
								return answersBusy
							}
							return noMishap
						})
						wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
					case "an old list":
						old := listsLate(f.server, 1, false)
						old.shown[to+"/"] = map[string]s3test.Version{}
						f.answering(old.answer)
					}
					if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) || !strings.HasSuffix(err.Error(), "filebridge has deleted none of the originals") {
						t.Errorf("got %v, want ErrAtWork", err)
					}
					f.answering(nil)
					if err := q.finish(); err != nil {
						t.Fatal(err)
					}
					f.arrive()
					wantObjects(t, f.server, map[string]string{to + "/a": "new content", to + "/b": "of b"})
				})
			}
		}
	}
}

// Something on the way to the service answers for it, and says SlowDown with the status 500. The deletion behind it is still at
// work then, as after every other answer with that status, and another one that works does not change that.
func TestRelocateWaitsAfterAnAnswerOfAGateway(t *testing.T) {
	for _, ignores := range []bool{false, true} { // then each original goes alone
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.IgnoresDeleted = ignores })
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		q := relocates(t, g, f.server, "d", "e", wire.Folder)
		q.stopsAtSeal()
		q.arrive = f.arrive
		var isLate atomic.Bool
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if about(r, "delete") && !ignores || r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/d/a") {
				if isLate.CompareAndSwap(false, true) {
					f.mu.Lock()
					f.waiting = append(f.waiting, func() { f.server.ServeHTTP(httptest.NewRecorder(), r) })
					f.mu.Unlock()
					say(w, http.StatusInternalServerError, "SlowDown")
					return true
				}
			}
			return false
		})
		if err := q.call(t.Context()); err == nil || errors.Is(err, queue.ErrAtWork) {
			t.Errorf("without conditions %t: got %v", ignores, err)
		}
		if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
			t.Errorf("without conditions %t: got %v, want ErrAtWork", ignores, err)
		}
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		wantObjects(t, f.server, map[string]string{"e/a": "of a", "e/b": "of b"})
	}
}

// The look before a deletion was refused once, so that gets a second try, and this one has no answer. Another copy goes only behind a
// marker, and there the service has no time for the next request. Everybody has to wait for the lost one all the same.
func TestUndoWaitsForTheSecondTry(t *testing.T) {
	for busy, isNext := range map[string]func(r *http.Request) bool{
		"the versions": func(r *http.Request) bool { return about(r, "versioning") },
		"the marker":   func(r *http.Request) bool { return r.Method == http.MethodDelete },
	} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) {
			w.Versions, w.IgnoresDeleted, w.LockedUntil = s3test.Enabled, true, time.Now().Add(time.Hour)
		})
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("X-Amz-Copy-Source") == "" || !strings.HasSuffix(r.URL.Path, "/e/a") {
				return false
			}
			got := httptest.NewRecorder() // which does not name the version, so this copy goes by its ETag
			f.server.ServeHTTP(got, r)
			got.Header().Del("X-Amz-Version-Id")
			maps.Copy(w.Header(), got.Header())
			_, _ = w.Write(got.Body.Bytes())
			return true
		})
		q := relocates(t, g, f.server, "d", "e", wire.Folder)
		q.stopsAtSeal()
		q.arrive = f.arrive
		isRefused := false
		var isLate atomic.Bool
		f.set(func(r *http.Request) mishap {
			switch isCopy := strings.HasSuffix(r.URL.Path, "/e/a"); {
			case isCopy && r.Method == http.MethodHead && !isRefused:
				isRefused = true
				return answersDenied
			case isCopy && r.Method == http.MethodDelete && isLate.CompareAndSwap(false, true):
				return comesLater
			case isLate.Load() && isNext(r):
				return answersBusy
			}
			return noMishap
		})
		q.r.Phase = queue.PhaseUndo
		if err := q.call(t.Context()); err == nil || errors.Is(err, queue.ErrAtWork) || !isLate.Load() {
			t.Fatalf("no time for %s: got %v, late: %t", busy, err, isLate.Load())
		}
		f.set(nil)
		if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
			t.Errorf("no time for %s: got %v, want ErrAtWork", busy, err)
		}
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	}
}

// An error inside an answer with 200 is from the service itself, although the library makes 500 of it. So the copy is not on its
// way: it is sent again at once, and after a cancellation nobody reads that it can still come.
func TestRelocateAfterABusyAnswerWith200(t *testing.T) {
	for _, options := range []map[string]string{nil, {"copy_cutoff": "3B"}} {
		for _, ignores := range []bool{false, true} {
			for _, isCancelled := range []bool{false, true} {
				name := fmt.Sprintf("%v, without conditions %t, cancelled %t", options, ignores, isCancelled)
				g, f := storeWithFront(t, options)
				f.server.Set(func(w *s3test.Switches) { w.IgnoresNew = ignores })
				before, want := map[string]string{"d/a": "of a", "d/b": "of b"}, map[string]string{"e/a": "of a", "e/b": "of b"}
				fill(f.server, before)
				said := 0
				f.set(func(r *http.Request) mishap { // one after the other
					isEnd := r.Header.Get("X-Amz-Copy-Source") != "" && !about(r, "uploadId") || r.Method == http.MethodPost && about(r, "uploadId")
					if isEnd && strings.HasSuffix(r.URL.Path, "/e/a") && (said == 0 || isCancelled) {
						said++
						return answersBusyWith200
					}
					return noMishap
				})
				q := relocates(t, g, f.server, "d", "e", wire.Folder)
				err := q.call(t.Context())
				if isCancelled {
					want = before
					wantCode(t, err, wire.CodeRemoteUnreachable)
					err = q.undo()
				}
				if err != nil || said == 0 {
					t.Errorf("%s: got %v after %d such answers", name, err, said)
				}
				wantObjects(t, f.server, want)
				if strings.Contains(strings.Join(q.warnings, " "), "can still get") {
					t.Errorf("%s: got the warnings %q", name, q.warnings)
				}
			}
		}
	}
}

// After a restart, the first call finds all copies and begins to delete the originals. The next one has nothing to wait for if
// the service has no time once, because this engine has sent every deletion itself.
func TestRelocateGoesOnAfterSeal(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, f.server, "d", "e", wire.Folder)
	q.stopsAtSeal()
	q.restart()
	isBusy := false
	f.set(func(r *http.Request) mishap {
		if about(r, "delete") && q.r.Phase == queue.PhaseRemove && !isBusy {
			isBusy = true
			return answersBusy
		}
		return noMishap
	})
	if err := q.call(t.Context()); err == nil || errors.Is(err, queue.ErrAtWork) || !isBusy {
		t.Errorf("got %v, want an error of the service", err)
	}
	if err := q.call(t.Context()); err != nil {
		t.Error(err)
	}
	wantObjects(t, f.server, map[string]string{"e/a": "of a", "e/b": "of b"})
}
