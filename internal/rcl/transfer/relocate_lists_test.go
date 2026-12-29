package transfer

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// lateLists is a server whose lists show a change only some lists later, each folder for itself.
type lateLists struct {
	server *s3test.Server
	by     int  // so many lists of a folder are old after a change
	isDeep bool // HeadObject shows no more than the last list

	mu    sync.Mutex
	shown map[string]map[string]s3test.Version // by what was asked for
	old   map[string]int
}

func listsLate(server *s3test.Server, by int, isDeep bool) *lateLists {
	return &lateLists{server: server, by: by, isDeep: isDeep, shown: map[string]map[string]s3test.Version{}, old: map[string]int{}}
}

func (l *lateLists) beLateBy(lists int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.by = lists
}

// below returns what can be seen at keys that begin like this.
func (l *lateLists) below(prefix string) map[string]s3test.Version {
	all := map[string]s3test.Version{}
	for key, versions := range l.server.Versions() {
		if strings.HasPrefix(key, prefix) && !versions[0].IsMarker {
			all[key] = versions[0]
		}
	}
	return all
}

func (l *lateLists) answer(w http.ResponseWriter, r *http.Request) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := r.URL.Query()
	if key := strings.TrimPrefix(r.URL.Path, "/"+s3test.Bucket+"/"); r.Method == http.MethodHead && l.isDeep {
		list := "" // the one of the folder, and not one that somebody has asked for a single name
		for prefix := range l.shown {
			if strings.HasPrefix(key, prefix) && len(prefix) > len(list) {
				list = prefix
			}
		}
		if l.old[list] > 0 {
			if v, isThere := l.shown[list][key]; isThere {
				w.Header().Set("ETag", v.ETag)
				w.Header().Set("Content-Length", strconv.Itoa(len(v.Content)))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return true
		}
	}
	if q.Get("list-type") != "2" {
		return false
	}
	prefix := q.Get("prefix")
	is := l.below(prefix)
	isSame := maps.EqualFunc(is, l.shown[prefix], func(a, b s3test.Version) bool { return a.ETag == b.ETag })
	if l.shown[prefix] == nil || isSame || l.old[prefix] == l.by {
		l.shown[prefix], l.old[prefix] = is, 0
	} else {
		l.old[prefix]++
	}
	w.Header().Set("Content-Type", "application/xml")
	_, _ = fmt.Fprint(w, "<ListBucketResult>")
	most, _ := strconv.Atoi(q.Get("max-keys"))
	for i, key := range slices.Sorted(maps.Keys(l.shown[prefix])) {
		if v := l.shown[prefix][key]; i < most {
			_, _ = fmt.Fprint(w, "<Contents><Key>")
			_ = xml.EscapeText(w, []byte(key))
			_, _ = fmt.Fprintf(w, "</Key><ETag>%s</ETag><Size>%d</Size></Contents>", v.ETag, len(v.Content))
		}
	}
	_, _ = fmt.Fprint(w, "</ListBucketResult>")
	return true
}

// lateWays are all that a relocation can be about, with what is there before. No ETag says anything about the content.
var lateWays = []struct {
	name, from, to string
	kind           wire.EntryKind
}{
	{"folder", "photos", "pictures", wire.Folder}, {"file", "letter", "brief", wire.File},
	{"delete a folder", "photos", trashedPhotos, wire.Folder}, {"delete a file", "letter", ".filebridge-trash/op1/letter", wire.File},
	{"folder back", trashedPhotos, "photos", wire.Folder}, {"file back", ".filebridge-trash/op1/letter", "letter", wire.File},
}

func thingAt(place string, kind wire.EntryKind) map[string]string {
	if kind == wire.File {
		return map[string]string{place: "a letter", "z": "last"}
	}
	return map[string]string{place + "/a": "content of a", place + "/b": "content of b", place + "/c/d": "content of d", "z": "last"}
}

// Some services show in a list only later what they have just done. That is neither a copy that is missing, nor one of
// somebody else, nor an original that nobody may delete.
func TestRelocateWithLateLists(t *testing.T) {
	for _, way := range lateWays {
		for _, late := range []struct {
			by     int
			isDeep bool
			ends   bool // the engine ends right after the copies
			copies int  // of each file, at most
		}{{1, false, false, 1}, {30, false, false, 1}, {1, false, true, 2}, {30, false, true, 2}, {1, true, false, 1}, {3, true, false, 2}, {3, true, true, 3}} {
			t.Run(fmt.Sprintf("%s, %+v", way.name, late), func(t *testing.T) {
				g, f := storeWithFront(t, nil)
				f.server.Set(func(w *s3test.Switches) { w.RandomETags = true })
				before, after := thingAt(way.from, way.kind), thingAt(way.to, way.kind)
				fill(f.server, before)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				lists := listsLate(f.server, late.by, late.isDeep)
				f.answering(func(w http.ResponseWriter, r *http.Request) bool {
					if late.ends && ctx.Err() == nil && about(r, "list-type") && strings.HasPrefix(r.URL.Query().Get("prefix"), way.to) && len(visibleIn(f.server)) == len(before)+len(after)-1 {
						cancel()
						panic(http.ErrAbortHandler)
					}
					return lists.answer(w, r)
				})
				q := relocates(t, g, f.server, way.from, way.to, way.kind)
				f.server.Requests()
				if late.ends {
					if err := q.call(ctx); err == nil || q.seals > 0 {
						t.Fatalf("got %v and %d seals, but the engine has ended", err, q.seals)
					}
					q.restart()
				}
				if err := q.call(t.Context()); err != nil {
					t.Fatal(err)
				}
				wantObjects(t, f.server, after)
				if len(q.warnings) > 0 {
					t.Errorf("got the warnings %q", q.warnings)
				}
				// The try-out needs three, and four if it has to begin again.
				if n := f.server.Requests()["CopyObject"]; n > (len(before)-1)*late.copies+2*4 {
					t.Errorf("%d copies of %d files", n, len(before)-1)
				}
			})
		}
	}
}

// The copies of a relocation that somebody has cancelled go, also if no list shows them yet, or some still do.
func TestUndoWithLateLists(t *testing.T) {
	for _, way := range lateWays {
		for _, late := range []struct {
			by       int
			isDeep   bool
			sealed   bool // it is cancelled when all copies were seen, and only then the lists begin to be late
			noLength bool // no HeadObject says how large a copy is
		}{{1, false, false, false}, {30, false, false, false}, {30, false, true, false}, {1, true, true, false}, {1, false, false, true}, {30, false, false, true}, {30, false, true, true}} {
			t.Run(fmt.Sprintf("%s, %+v", way.name, late), func(t *testing.T) {
				g, f := storeWithFront(t, nil)
				f.server.Set(func(w *s3test.Switches) { w.RandomETags = true })
				before := thingAt(way.from, way.kind)
				fill(f.server, before)
				q := relocates(t, g, f.server, way.from, way.to, way.kind)
				lists, heads, once := listsLate(f.server, late.by, late.isDeep), withoutLength(f.server), sync.Once{}
				q.stop = make(chan struct{})
				f.answering(func(w http.ResponseWriter, r *http.Request) bool {
					if !late.sealed && r.Header.Get("X-Amz-Copy-Source") != "" && !isTrial(r.URL.Path) {
						once.Do(func() { close(q.stop) }) // and this copy still comes to its end
					}
					return late.noLength && heads(w, r) || lists.answer(w, r)
				})
				if late.sealed {
					lists.beLateBy(0)
				}
				q.before = func(what string) error {
					if what == "Seal" {
						lists.beLateBy(late.by)
						return context.Canceled
					}
					return nil
				}
				if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
					t.Fatalf("got %v, want context.Canceled", err)
				}
				if len(visibleIn(f.server)) == len(before) {
					t.Fatal("there is no copy")
				}
				if err := q.undo(); err != nil {
					t.Fatal(err)
				}
				wantObjects(t, f.server, before)
				if len(q.warnings) > 0 {
					t.Errorf("got the warnings %q", q.warnings)
				}
			})
		}
	}
}

// Somebody else gets the new name first, and no list shows that yet. It is still not ours, and still a name that is taken, also
// if nobody says how large it is.
func TestRelocateToATakenNameWithLateLists(t *testing.T) {
	for _, test := range []struct {
		from, to, taken string
		kind            wire.EntryKind
		noLength        bool
	}{{"letter", "brief", "brief", wire.File, false}, {"photos", "pictures", "pictures/b", wire.Folder, false}, {"letter", "brief", "brief", wire.File, true}, {"photos", "pictures", "pictures/b", wire.Folder, true}} {
		g, f := storeWithFront(t, nil)
		heads := withoutLength(f.server)
		before := thingAt(test.from, test.kind)
		fill(f.server, before)
		lists := listsLate(f.server, 30, false)
		once := sync.Once{}
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/"+s3test.Bucket+"/"+test.taken && r.Method == http.MethodPut {
				once.Do(func() { f.server.Put(test.taken, "of somebody else") })
			}
			return test.noLength && heads(w, r) || lists.answer(w, r)
		})
		q := relocates(t, g, f.server, test.from, test.to, test.kind)
		err := q.call(t.Context())
		if test.kind == wire.File {
			wantExists(t, err)
		} else if wantCode(t, err, wire.CodeChanged); err != nil && !strings.Contains(err.Error(), `somebody has put "photos/b" at the new place meanwhile`) {
			t.Errorf("got %v", err)
		}
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		before[test.taken] = "of somebody else"
		wantObjects(t, f.server, before)
	}
}

// The engine ends after the copies, somebody changes an original, and the next engine sees an old list. The outdated copy is
// ours all the same. If nobody knew that, it would stay in the trash without being in any list.
func TestRelocateWithLateListsAfterAChange(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, thingAt("photos", wire.Folder))
	q := relocates(t, g, f.server, "photos", trashedPhotos, wire.Folder)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lists := listsLate(f.server, 30, false)
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if ctx.Err() == nil && about(r, "list-type") && f.server.Objects()[trashedPhotos+"/a"] != "" {
			cancel()
			panic(http.ErrAbortHandler)
		}
		return lists.answer(w, r)
	})
	if err := q.call(ctx); err == nil || q.seals > 0 {
		t.Fatalf("got %v and %d seals, but the engine has ended", err, q.seals)
	}
	q.restart()
	f.server.Put("photos/a", "changed")
	old := listsLate(f.server, 30, false)
	old.shown[trashedPhotos+"/"] = map[string]s3test.Version{} // the list of the original place is a new one
	f.answering(old.answer)
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := thingAt(trashedPhotos, wire.Folder)
	want[trashedPhotos+"/a"] = "changed"
	wantObjects(t, f.server, want)
}

// The lists still show an original that somebody has deleted, and nobody can copy it. The others go on when the lists know it.
func TestRelocateWithALateListOfTheOriginals(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, thingAt("photos", wire.Folder))
	lists := listsLate(f.server, 8, false)
	refused, isLost := 0, false
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/"+s3test.Bucket+"/pictures/a" || r.Method != http.MethodPut {
			return lists.answer(w, r)
		}
		if isLost {
			refused++
			return false
		}
		isLost = true // so nobody knows whether there is a copy
		f.server.Delete("photos/a")
		panic(http.ErrAbortHandler)
	})
	q := relocates(t, g, f.server, "photos", "pictures", wire.Folder)
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := thingAt("pictures", wire.Folder)
	delete(want, "pictures/a")
	wantObjects(t, f.server, want)
	if refused > 5 { // with a pause and one more look after each
		t.Errorf("the service was asked %d times for the same copy", refused)
	}
}

// An answer to a HeadObject does not have to name the length. That the copy is empty, or another one, does not follow from that,
// so nothing is copied again.
func TestRelocateWithoutALength(t *testing.T) {
	for _, way := range lateWays {
		for _, test := range []struct {
			by     int // so many lists are late
			loses  bool
			copies int // of each file, at most; nobody asks about one without an answer before the service has made one
		}{{0, true, 1}, {3, false, 1}, {3, true, 2}, {30, false, 1}, {30, true, 2}} {
			t.Run(fmt.Sprintf("%s, %+v", way.name, test), func(t *testing.T) {
				g, f := storeWithFront(t, nil)
				f.server.Set(func(w *s3test.Switches) { w.RandomETags = true })
				before, after := thingAt(way.from, way.kind), thingAt(way.to, way.kind)
				fill(f.server, before)
				heads, lists := withoutLength(f.server), listsLate(f.server, test.by, false)
				isLost, isTakenBack, copies := false, false, map[string]int{}
				f.answering(func(w http.ResponseWriter, r *http.Request) bool { return heads(w, r) || lists.answer(w, r) })
				f.set(func(r *http.Request) mishap {
					if about(r, "delete") {
						body, _ := io.ReadAll(r.Body)
						r.Body = io.NopCloser(bytes.NewReader(body))
						isTakenBack = isTakenBack || strings.Contains(string(body), "<Key>"+way.to)
					}
					if r.Header.Get("X-Amz-Copy-Source") == "" || isTrial(r.URL.Path) {
						return noMishap
					}
					copies[r.URL.Path]++
					if !test.loses || isLost {
						return noMishap
					}
					isLost = true
					return answerLost
				})
				q := relocates(t, g, f.server, way.from, way.to, way.kind)
				if err := q.finish(); err != nil {
					t.Fatal(err)
				}
				wantObjects(t, f.server, after)
				if len(q.warnings) > 0 {
					t.Errorf("got the warnings %q", q.warnings)
				}
				if isTakenBack {
					t.Error("good copies were taken back")
				}
				for path, n := range copies {
					if n > test.copies {
						t.Errorf("%s was copied %d times", path, n)
					}
				}
			})
		}
	}
}

// A service that shows for some lists what it has just deleted, and writes an ETag with quotes in one answer and without them in
// another one, has not refused anything.
func TestUndoWithLateListsWithoutQuotes(t *testing.T) {
	for _, to := range []string{"pictures", trashedPhotos} {
		for by := 1; by <= 3; by++ {
			g, f := storeWithFront(t, nil)
			before := thingAt("photos", wire.Folder)
			fill(f.server, before)
			q := relocates(t, g, f.server, "photos", to, wire.Folder)
			q.stopsAtSeal()
			lists := listsLate(f.server, by, true)
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				if !about(r, "list-type") {
					return lists.answer(w, r)
				}
				got := httptest.NewRecorder()
				lists.answer(got, r)
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, strings.NewReplacer(`<ETag>"`, "<ETag>", `"</ETag>`, "</ETag>").Replace(got.Body.String()))
				return true
			})
			if err := q.undo(); err != nil || len(q.warnings) > 0 {
				t.Errorf("to %s, %d lists late: got %v and the warnings %q", to, by, err, q.warnings)
			}
			wantObjects(t, f.server, before)
		}
	}
}
