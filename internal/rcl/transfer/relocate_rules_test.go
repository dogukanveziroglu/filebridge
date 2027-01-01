package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// wantRefusal fails unless nothing has happened, for a reason that stays the same.
func wantRefusal(t testing.TB, err error, code wire.Code, text string) {
	t.Helper()
	wantCode(t, err, code)
	if refused := new(queue.Refused); !errors.As(err, &refused) || !strings.Contains(err.Error(), text) {
		t.Errorf("got %#v (%v), want a refusal with %q", err, err, text)
	}
}

func TestRelocateRefuses(t *testing.T) {
	g, server := objectStore(t, nil)
	objects := map[string]string{
		"d/a": "content", "dots/../x": "", "both": "", "both/x": "", "taken": "", "folder/x": "", "long/" + strings.Repeat("n", 1000): "", "bad/a\x01b": "",
	}
	fill(server, objects)
	write(t, server, "cold/x", "content")
	server.Requests()
	for _, test := range []struct {
		from, to string
		kind     wire.EntryKind
		size     int64
		code     wire.Code
		text     string
	}{
		{from: "dots", to: "new", code: wire.CodeCannotMove, text: `"dots/../x" has a name that some programs read as another folder`},
		{from: "both", to: "new", code: wire.CodeChanged, text: `a file and a folder with the name "both"`},
		{from: "long", to: "a-longer-name-than-before", code: wire.CodeCannotMove, text: "more than the 1,024 bytes"},
		{from: "bad", to: "new", code: wire.CodeCannotMove, text: "has a name that cannot be sent"},
		{from: "d", to: "d/e", code: wire.CodeBadRequest, text: "into itself"},
		{from: "nothing", to: "new", code: wire.CodePathNotFound, text: "does not exist"},
		{from: "d/a", to: "new", size: 8, code: wire.CodeChanged, text: `"d/a" was changed since it was chosen, so it was not moved`},
		{from: "d/a", to: ".filebridge-trash/op1/a", size: 8, code: wire.CodeChanged, text: `"d/a" was changed since it was chosen, so it was not deleted`},
	} {
		q := relocates(t, g, server, test.from, test.to, test.kind)
		if test.size > 0 {
			q.r.Size = &test.size
		}
		wantRefusal(t, q.call(t.Context()), test.code, test.text)
	}
	for _, to := range []string{"taken", "folder", "both"} {
		wantExists(t, relocates(t, g, server, "d", to, "").call(t.Context()))
		wantExists(t, relocates(t, g, server, "d/a", to, "").call(t.Context()))
	}
	mostObjects = 3
	defer func() { mostObjects = 500_000 }()
	for i := range 4 {
		server.Put(fmt.Sprint("many/", i), "")
	}
	wantRefusal(t, relocates(t, g, server, "many", "new", "").call(t.Context()), wire.CodeCannotMove, `"many" has more than 3 files`)
	if n := server.Requests(); n["PutObject"]+n["CopyObject"]+n["DeleteObjects"] > 0 {
		t.Errorf("something was changed: %v", n)
	}
	whole := *g
	whole.id = connect(t, "s3", "", server.Options())
	wantRefusal(t, relocates(t, &whole, server, s3test.Bucket+"/d", "other/d", "").call(t.Context()), wire.CodeCannotMove, "can only be moved within its bucket")
}

func TestRelocateArchived(t *testing.T) {
	g, f := storeWithFront(t, nil)
	list := func(class, restored string) {
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("prefix") != "d/" {
				return false
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<ListBucketResult><Contents><Key>d/a</Key><Size>7</Size><ETag>%s</ETag><StorageClass>%s</StorageClass>%s</Contents></ListBucketResult>`,
				f.server.Versions()["d/a"][0].ETag, class, restored)
			return true
		})
	}
	f.server.Put("d/a", "content")
	list("GLACIER", "")
	wantRefusal(t, relocates(t, g, f.server, "d", "new", "").call(t.Context()), wire.CodeCannotMove, `"d/a" is archived (GLACIER)`)
	list("GLACIER", "<RestoreStatus><IsRestoreInProgress>true</IsRestoreInProgress></RestoreStatus>")
	wantRefusal(t, relocates(t, g, f.server, "d", "new", "").call(t.Context()), wire.CodeCannotMove, `"d/a" is archived (GLACIER)`)
	if _, isThere := f.server.Objects()["new/a"]; isThere {
		t.Error("there is a copy")
	}
	// No list shows the archives of INTELLIGENT_TIERING.
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Amz-Copy-Source") != "" && strings.HasSuffix(r.URL.Path, "/new/a") {
			say(w, http.StatusForbidden, "InvalidObjectState")
			return true
		}
		return false
	})
	q := relocates(t, g, f.server, "d", "new", "")
	err := q.finish()
	if wantCode(t, err, wire.CodeCannotMove); !strings.Contains(err.Error(), `"d/a" is archived`) || !q.r.Begun || errors.As(err, new(*queue.Refused)) {
		t.Errorf("got %v", err)
	}
	if err := q.undo(); err != nil {
		t.Error(err)
	}
	wantObjects(t, f.server, map[string]string{"d/a": "content"})
}

// Somebody else gets the new name between the look and the copy.
func TestRelocateToANameThatIsTakenMeanwhile(t *testing.T) {
	for _, ignores := range []bool{false, true} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.IgnoresNew = ignores })
		fill(f.server, map[string]string{"a": "content", "d/a": "of a", "d/b": "of b"})
		meanwhile := func(key, content string) {
			f.set(func(r *http.Request) mishap {
				// A server that ignores the condition would replace what comes after the question of filebridge.
				if r.URL.Path == "/"+s3test.Bucket+"/"+key && (r.Method == http.MethodPut) != ignores {
					f.hook = nil
					f.server.Put(key, content)
				}
				return noMishap
			})
		}
		// Also with the same content it belongs to somebody else.
		meanwhile("new", "content")
		q := relocates(t, g, f.server, "a", "new", "")
		wantExists(t, q.call(t.Context()))
		if list := slices.Concat(slices.Collect(maps.Values(q.parts))...); len(list) > 0 {
			t.Errorf("ignores=%v: the copy is written down as ours: %v", ignores, list)
		}
		wantObjects(t, f.server, map[string]string{"a": "content", "new": "content", "d/a": "of a", "d/b": "of b"})

		meanwhile("e/b", "of b")
		q = relocates(t, g, f.server, "d", "e", "")
		err := q.call(t.Context())
		if wantCode(t, err, wire.CodeChanged); !strings.Contains(err.Error(), `somebody has put "d/b" at the new place meanwhile`) || errors.As(err, new(*queue.Refused)) {
			t.Errorf("ignores=%v: got %v", ignores, err)
		}
		if err := q.undo(); err != nil {
			t.Errorf("ignores=%v: undo: %v", ignores, err)
		}
		wantObjects(t, f.server, map[string]string{"a": "content", "new": "content", "d/a": "of a", "d/b": "of b", "e/b": "of b"})
	}
}

// A copy without an answer whose original was changed since is perhaps ours, and perhaps not. It stays, with a warning, and
// the item does not look for another name as if nothing were there.
func TestRelocateWithACopyThatIsPerhapsOurs(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Put("a", "content")
	f.set(func(r *http.Request) mishap {
		if r.URL.Path == "/"+s3test.Bucket+"/new" {
			f.hook = nil
			return answerLost
		}
		return noMishap
	})
	q := relocates(t, g, f.server, "a", "new", "")
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	f.server.Put("a", "changed")
	err := q.finish()
	wantCode(t, err, wire.CodeChanged)
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"a": "changed", "new": "content"})
	if want := `"new" still has 1 file that can be a copy of "a" or belong to somebody else, so filebridge has left it there. The first one is "new".`; !slices.Equal(q.warnings, []string{want}) {
		t.Errorf("got the warnings %q", q.warnings)
	}
}

func TestRelocateWhatChangesAllTheTime(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	n := 0
	f.set(func(r *http.Request) mishap {
		if r.URL.Path == "/"+s3test.Bucket+"/e/a" && r.Method == http.MethodPut {
			n++
			f.server.Put("d/a", fmt.Sprint("new content ", n))
		}
		return noMishap
	})
	q := relocates(t, g, f.server, "d", "e", "")
	err := q.call(t.Context())
	if wantCode(t, err, wire.CodeChanged); !strings.Contains(err.Error(), `"d/a" was changed again and again`) || n != mostChanges+1 {
		t.Errorf("after %d changes: got %v", n, err)
	}
	f.set(nil)
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"d/a": fmt.Sprint("new content ", n), "d/b": "of b"})
	if len(q.warnings) > 0 {
		t.Errorf("got the warnings %q", q.warnings)
	}
}

// denying answers a DeleteObjects with AccessDenied for some keys, and does the rest.
func denying(f *front, asked map[string]int, is func(key string) bool) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") {
			return false
		}
		body, _ := io.ReadAll(r.Body)
		rest, answer := "", ""
		for _, o := range strings.Split(string(body), "<Object>")[1:] {
			o, _, _ = strings.Cut(o, "</Object>")
			_, key, _ := strings.Cut(o, "<Key>")
			key, _, _ = strings.Cut(key, "</Key>")
			if is(key) {
				asked[key]++
				answer += "<Error><Key>" + key + "</Key><Code>AccessDenied</Code><Message>a rule keeps it</Message></Error>"
			} else {
				rest += "<Object>" + o + "</Object>"
			}
		}
		if answer == "" {
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			return false
		}
		if rest != "" {
			own, _ := http.NewRequest(http.MethodPost, f.server.URL+r.URL.String(), strings.NewReader("<Delete>"+rest+"</Delete>"))
			if resp, err := http.DefaultClient.Do(own); err == nil {
				_ = resp.Body.Close()
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, "<DeleteResult>"+answer+"</DeleteResult>")
		return true
	}
}

// A rule keeps some of the originals. The others go, nobody asks twice, and another try ends it.
func TestRelocateWithOriginalsThatStay(t *testing.T) {
	g, f := storeWithFront(t, nil)
	objects := map[string]string{"d/a": "of a", "d/b": "of b", "d/c": "of c"}
	fill(f.server, objects)
	asked := map[string]int{}
	f.answering(denying(f, asked, func(key string) bool { return key == "d/a" || key == "d/b" }))
	q := relocates(t, g, f.server, "d", "e", "")
	err := q.call(t.Context())
	wantCode(t, err, wire.CodeRemoteDenied)
	if want := `all of "d" is at "e", but 2 files are still at the old place too, because the service refuses to delete them: the server says "a rule keeps it" (AccessDenied); try again when this key may delete there`; textOf(err) != want {
		t.Errorf("got %q\nwant %q", err, want)
	}
	if asked["d/a"] != 1 || asked["d/b"] != 1 {
		t.Errorf("the service was asked %v times", asked)
	}
	want := movedTo(objects, "d/", "e/")
	want["d/a"], want["d/b"] = "of a", "of b"
	wantObjects(t, f.server, want)
	f.answering(nil)
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, movedTo(objects, "d/", "e/"))
}

// The same for copies that nobody may take back. The originals are all there only if somebody has seen that.
func TestUndoOfCopiesThatStay(t *testing.T) {
	for from, of := range map[string]string{"d": `of "d"`, ".filebridge-trash/op1/e": "of what is in the trash"} {
		for _, isDeleted := range []bool{false, true} { // the original of another copy, by somebody else
			g, f := storeWithFront(t, nil)
			fill(f.server, map[string]string{from + "/a": "of a", from + "/b": "of b"})
			asked := map[string]int{}
			f.answering(denying(f, asked, func(key string) bool { return key == "e/a" }))
			q := relocates(t, g, f.server, from, "e", "")
			q.stopsAtSeal()
			want, left := fmt.Sprintf(`1 copy %s is still at "e", because the service refuses to delete it: the server says "a rule keeps it" (AccessDenied)`, of), map[string]string{from + "/a": "of a", "e/a": "of a"}
			if isDeleted {
				f.server.Delete(from + "/b")
				left["e/b"] = "of b"
			} else {
				want += "; the originals are all there"
				left[from+"/b"] = "of b"
			}
			err := q.undo()
			if wantCode(t, err, wire.CodeRemoteDenied); textOf(err) != want {
				t.Errorf("got %q\nwant %q", err, want)
			}
			wantObjects(t, f.server, left)
		}
	}
}

// The same in the trash, and meanwhile somebody has deleted one of the originals. Whoever read that they are all there could
// delete the only copy for good.
func TestUndoOfTheOnlyCopyThatStays(t *testing.T) {
	g, server := objectStore(t, nil)
	fill(server, map[string]string{"photos/a": "of a", "photos/b": "of b"})
	q := relocates(t, g, server, "photos", trashedPhotos, wire.Folder)
	q.stopsAtSeal()
	server.Delete("photos/a")
	server.Set(func(w *s3test.Switches) { w.Protected = []string{trashedPhotos} })
	err := q.undo()
	wantCode(t, err, wire.CodeRemoteDenied)
	if want := `; 1 file is only there, because somebody has deleted the original meanwhile, and the first one is "photos/a"`; !strings.HasSuffix(textOf(err), want) {
		t.Errorf("got %q\nwant %q at the end", err, want)
	}
	wantObjects(t, server, map[string]string{trashedPhotos + "/a": "of a", trashedPhotos + "/b": "of b", "photos/b": "of b"})
}

// What is added or changed after Seal stays, and somebody reads that. If the copies have gone, everything stays.
func TestRelocateWithChangesAfterSeal(t *testing.T) {
	for _, test := range []struct {
		name    string
		change  func(*s3test.Server)
		want    map[string]string
		warning string
		code    wire.Code
	}{
		{"an original was changed", func(s *s3test.Server) { s.Put("d/a", "new") }, map[string]string{"d/a": "new", "e/a": "of a", "e/b": "of b"},
			`"d" was moved, but 1 file is still at the old place, because somebody has added or changed something meanwhile. The first one is "d/a".`, ""},
		{"a file was added", func(s *s3test.Server) { s.Put("d/c", "new") }, map[string]string{"d/c": "new", "e/a": "of a", "e/b": "of b"},
			`"d" was moved, but 1 file is still at the old place, because somebody has added or changed something meanwhile. The first one is "d/c".`, ""},
		{"a copy was changed", func(s *s3test.Server) { s.Put("e/a", "new") }, map[string]string{"d/a": "of a", "e/a": "new", "e/b": "of b"},
			`"d" was moved, but 1 file is still at the old place, because somebody has added or changed something meanwhile. The first one is "d/a".`, ""},
		{"all copies have gone", func(s *s3test.Server) { s.Delete("e/a"); s.Delete("e/b") }, map[string]string{"d/a": "of a", "d/b": "of b"}, "", wire.CodeChanged},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, server := objectStore(t, nil)
			fill(server, map[string]string{"d/a": "of a", "d/b": "of b"})
			q := relocates(t, g, server, "d", "e", "")
			q.before = func(what string) error {
				if what == "Seal" {
					test.change(server)
				}
				return nil
			}
			err := q.call(t.Context())
			if test.code == "" && err != nil || test.code != "" && wire.CodeOf(err) != test.code {
				t.Errorf("got %v, want %q", err, test.code)
			}
			wantObjects(t, server, test.want)
			if got := strings.Join(q.warnings, ""); got != test.warning {
				t.Errorf("got the warning %q, want %q", got, test.warning)
			}
		})
	}
}

// A deletion without an answer can come later, when the same object is back.
func TestRelocateWaitsForALateDeletion(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, f.server, "d", "e", "")
	deletions := 0
	f.set(func(r *http.Request) mishap {
		if about(r, "delete") && q.r.Phase == queue.PhaseRemove {
			deletions++
			return comesLater
		}
		return noMishap
	})
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	for range 2 {
		if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
			t.Fatalf("got %v, want ErrAtWork", err)
		}
	}
	// An engine that has just started cannot know what the one before has sent. That does not count while nothing goes.
	q.restart()
	if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) || !strings.HasSuffix(err.Error(), ", and the rest follows") || deletions != 1 {
		t.Fatalf("got %v after %d deletions, want ErrAtWork", err, deletions)
	}
	f.set(nil)
	q.wait()
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"e/a": "of a", "e/b": "of b"})
	if len(q.files.items) > 0 {
		t.Errorf("the engine still knows %v", q.files.items)
	}

	q = relocates(t, g, f.server, "e", "d", "")
	q.before = func(what string) error {
		if what == "Seal" && q.files != nil && !q.r.Begun {
			t.Error("Seal comes before Counted")
		}
		if what == "Seal" {
			return errors.New("the engine ends")
		}
		return nil
	}
	if err := q.call(t.Context()); err == nil {
		t.Fatal("Seal has failed, and nobody says so")
	}
	q.restart()
	if err := q.call(t.Context()); errors.Is(err, queue.ErrAtWork) {
		t.Error("a new engine waits in the phase copy")
	}
	q.r.Phase = queue.PhaseUndo
	for range 2 { // also after a call in the phase copy, which knows no more
		if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
			t.Errorf("a new engine in the phase undo: got %v, want ErrAtWork", err)
		}
		q.restart()
	}
}

// Pausing and cancelling end the call soon, and nothing is sent after that.
func TestRelocateStops(t *testing.T) {
	g, f := storeWithFront(t, nil)
	objects := map[string]string{}
	for i := range 60 {
		objects[fmt.Sprint("d/", i)] = fmt.Sprint(i)
	}
	fill(f.server, objects)
	q := relocates(t, g, f.server, "d", "e", "")
	q.stop = make(chan struct{})
	n, afterwards := 0, 0
	f.set(func(r *http.Request) mishap {
		if strings.HasPrefix(r.URL.Path, "/"+s3test.Bucket+"/e/") {
			if n++; n == 20 {
				close(q.stop)
			} else if n > 20 {
				afterwards++
			}
		}
		return noMishap
	})
	if err := q.call(t.Context()); err != context.Canceled {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	f.set(nil)
	copies := 0
	for key := range f.server.Objects() {
		if strings.HasPrefix(key, "e/") {
			copies++
		}
	}
	saved := slices.Concat(slices.Collect(maps.Values(q.parts))...)
	if len(saved) != copies || slices.ContainsFunc(saved, func(o queue.Object) bool { return o.Copy == "" }) || afterwards >= atOnce {
		t.Errorf("there are %d copies, %d after the end, and written down are %v", copies, afterwards, saved)
	}
	// The next call ends before it sends anything.
	f.server.Requests()
	if err := q.call(t.Context()); err != context.Canceled || len(f.server.Requests()) > 0 {
		t.Errorf("got %v, want context.Canceled and no request", err)
	}
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, objects)
}

// 1,500 objects take one request for each, and a few for all of them. A service without time gets fewer at once.
func TestRelocateManyObjects(t *testing.T) {
	g, f := storeWithFront(t, nil)
	objects := map[string]string{}
	for i := range 1500 {
		objects[fmt.Sprintf("d/%04d", i)] = fmt.Sprint(i)
	}
	fill(f.server, objects)
	q := relocates(t, g, f.server, "d", "e", "")
	busy, running, most := 0, 0, 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/"+s3test.Bucket+"/e/") {
			return false
		}
		f.mu.Lock()
		busy++
		isBusy := busy%500 == 0
		running++
		most = max(most, running)
		f.mu.Unlock()
		time.Sleep(time.Millisecond)
		if isBusy {
			say(w, http.StatusServiceUnavailable, "SlowDown")
		} else {
			f.server.ServeHTTP(w, r)
		}
		f.mu.Lock()
		running--
		f.mu.Unlock()
		return true
	})
	f.server.Requests()
	err := q.call(t.Context())
	// On a very busy computer, the library can lose a long answer. Then the next call goes on, and the numbers are others.
	isInterrupted := err != nil
	if isInterrupted {
		wantCode(t, err, wire.CodeRemoteUnreachable)
		if err := q.finish(); err != nil {
			t.Fatal(err)
		}
	}
	wantObjects(t, f.server, movedTo(objects, "d/", "e/"))
	n := f.server.Requests()
	if !isInterrupted && (n["DeleteObjects"] > 2+3 || n["ListObjectsV2"] > 40 || n["CopyObject"] != 1500+3 || n["HeadObject"]+n["DeleteObject"] > 0) {
		t.Errorf("got the requests %v", n)
	}
	if most > atOnce {
		t.Errorf("%d copies at a time", most)
	}
	for part, list := range q.parts {
		if len(list) > manyKeys {
			t.Errorf("part %d has %d objects", part, len(list))
		}
	}
	phases := []wire.ObjectPhase{}
	for _, p := range q.progress {
		if len(phases) == 0 || phases[len(phases)-1] != p.Phase {
			phases = append(phases, p.Phase)
		}
		if p.Done > p.Total && p.Total > 0 || p.BytesDone > p.BytesTotal {
			t.Errorf("got the progress %+v", p)
		}
	}
	if phases[0] != wire.ObjectsCounting || phases[1] != wire.ObjectsCopying || phases[len(phases)-1] != wire.ObjectsRemoving {
		t.Errorf("got the phases %v", phases)
	}
	// A service that has no time for any of them ends the call.
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Amz-Copy-Source") == "" {
			return false
		}
		say(w, http.StatusServiceUnavailable, "SlowDown")
		return true
	})
	q2 := relocates(t, g, f.server, "e", "h", "")
	q2.files = q.files
	wantCode(t, q2.call(t.Context()), wire.CodeRemoteUnreachable)
	if n := f.server.Requests()["DeleteObjects"]; n > 0 {
		t.Errorf("%d deletions", n)
	}
}

// Two computers rename the same folder to the same name. Only one of them can count on the copies.
func TestRelocateTwice(t *testing.T) {
	g, server := objectStore(t, nil)
	objects := map[string]string{"d/a": "of a", "d/b": "of b", "d/c": "of c"}
	fill(server, objects)
	one, other := relocates(t, g, server, "d", "e", ""), relocates(t, g, server, "d", "e", "")
	var otherErr error
	one.before = func(what string) error {
		if what == "Counted" { // both have seen that the name is free
			other.before = func(what string) error {
				if what == "Seal" {
					return errors.New("the engine ends here")
				}
				return nil
			}
			otherErr = other.call(t.Context())
		}
		return nil
	}
	err := one.call(t.Context())
	if wantCode(t, err, wire.CodeChanged); otherErr == nil {
		t.Error("the other one has not ended before its Seal")
	}
	if err := one.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, map[string]string{"d/a": "of a", "d/b": "of b", "d/c": "of c", "e/a": "of a", "e/b": "of b", "e/c": "of c"})
	other.before = func(string) error { return nil }
	if err := other.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, movedTo(objects, "d/", "e/"))
}

// While versions are suspended, every new object has the id "null". So a late request with that id would hit the next copy.
func TestRelocateWhereVersionsAreSuspended(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
	f.server.Put("d/a", "content")
	const to = ".filebridge-trash/op1/d"
	q := relocates(t, g, f.server, "d", to, "")
	hasChanged, isLost := false, false
	f.set(func(r *http.Request) mishap {
		if !hasChanged && r.URL.Query().Get("prefix") == "d/" && f.server.Objects()[to+"/a"] != "" {
			hasChanged = true
			f.server.Put("d/a", "changed") // so the copy has to go again
		}
		if !isLost && hasChanged && about(r, "delete") {
			isLost = true
			return comesLater
		}
		return noMishap
	})
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	q.restart() // the next engine does not know of the request
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	f.arrive()
	wantObjects(t, f.server, map[string]string{to + "/a": "changed"})
}

// If an original has gone or was changed, its copy is perhaps the only one, so it stays.
func TestUndoKeepsTheOnlyCopy(t *testing.T) {
	for from, of := range map[string]string{"d": `of "d"`, ".filebridge-trash/op1/e": "of what is in the trash"} {
		g, server := objectStore(t, nil)
		fill(server, map[string]string{from + "/a": "of a", from + "/b": "of b", from + "/c": "of c"})
		q := relocates(t, g, server, from, "e", "")
		q.stopsAtSeal()
		server.Delete(from + "/a")
		server.Put(from+"/b", "new")
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, server, map[string]string{from + "/b": "new", from + "/c": "of c", "e/a": "of a", "e/b": "of b"})
		want := fmt.Sprintf(`"e" still has 2 files that can be copies %s or belong to somebody else, so filebridge has left them there. The first one is "e/a".`, of)
		if !slices.Equal(q.warnings, []string{want}) {
			t.Errorf("got the warnings %q, want %q", q.warnings, want)
		}
	}
}

// Nobody says that all is at its old place if somebody has deleted an original. Its copy is the only one then, whether the
// service has answered to that or not.
func TestUndoSaysWhereEverythingIsOnlyIfThatIsSo(t *testing.T) {
	for from, of := range map[string]string{"d": `of "d"`, ".filebridge-trash/op1/e": "of what is in the trash"} {
		for deleted, want := range map[string][]string{
			"a": {`"e" can still get a copy %s in the next minutes, because the service has not answered.`},
			"b": {`"e" still has 1 file that can be a copy %s or belong to somebody else, so filebridge has left it there. The first one is "e/b".`,
				`"e" can still get a copy %s in the next minutes, because the service has not answered.`},
		} {
			g, f := storeWithFront(t, nil)
			fill(f.server, map[string]string{from + "/a": "of a", from + "/b": "of b"})
			q := relocates(t, g, f.server, from, "e", "")
			f.set(func(r *http.Request) mishap {
				if r.Method == http.MethodPut && r.URL.Path == "/"+s3test.Bucket+"/e/a" {
					return comesLater
				}
				return noMishap
			})
			wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
			f.set(nil)
			f.server.Delete(from + "/" + deleted)
			if err := q.undo(); err != nil {
				t.Fatal(err)
			}
			for i := range want {
				want[i] = fmt.Sprintf(want[i], of)
			}
			if !slices.Equal(q.warnings, want) {
				t.Errorf("without %s/%s: got the warnings %q, want %q", from, deleted, q.warnings, want)
			}
		}
	}
}

// Nobody can look and delete in one step where a server ignores conditions, but right before each deletion there is a look.
func TestRelocateLooksBeforeEachDeletion(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.IgnoresDeleted = true })
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, f.server, "d", "e", "")
	f.set(func(r *http.Request) mishap {
		if q.r.Phase == queue.PhaseRemove && r.Method == http.MethodHead {
			f.hook = nil
			f.server.Put("d/a", "new")
			f.server.Put("d/b", "new")
		}
		return noMishap
	})
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"d/a": "new", "d/b": "new", "e/a": "of a", "e/b": "of b"})
}

// Somebody replaces a copy right before it is taken back.
func TestUndoLeavesWhatOthersHaveWritten(t *testing.T) {
	for _, versions := range []s3test.Versioning{s3test.Never, s3test.Suspended, s3test.Enabled} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions = versions })
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		q := relocates(t, g, f.server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Seal" {
				return context.Canceled
			}
			return nil
		}
		if err := q.call(t.Context()); err != context.Canceled {
			t.Fatal(err)
		}
		f.set(func(r *http.Request) mishap {
			if about(r, "delete") {
				f.hook = nil
				f.server.Put("e/a", "new")
			}
			return noMishap
		})
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b", "e/a": "new"})
	}
}

// A copy without an answer comes between the next look and the next request, which finds the name taken. It is ours.
func TestRelocateWithACopyThatComesLate(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Put("a", "content")
	copies := 0
	f.set(func(r *http.Request) mishap {
		if r.URL.Path != "/"+s3test.Bucket+"/new" || r.Method != http.MethodPut {
			return noMishap
		}
		if copies++; copies == 1 {
			return comesLater
		}
		for _, request := range f.waiting {
			request()
		}
		f.waiting = nil
		return noMishap
	})
	q := relocates(t, g, f.server, "a", "new", "")
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	f.set(nil)
	wantObjects(t, f.server, map[string]string{"new": "content"})
	if copies != 2 {
		t.Errorf("%d copies were sent", copies)
	}
}

// A copy without an answer can come when everything was taken back already. Then nobody takes it away, so the user reads that.
func TestUndoSaysWhatCanStillCome(t *testing.T) {
	g, f := storeWithFront(t, nil)
	files := map[string]string{"d/a": "of a", "d/b": "of b", "d/c": "of c", "z": "content"}
	for _, test := range []struct{ from, to, late, want string }{
		{"z", "new", "new", `"new" can still get a copy of "z" in the next minutes, because the service has not answered. Everything is still at its old place.`},
		{"d", "e", "e/", `"e" can still get 3 copies of "d" in the next minutes, because the service has not answered. Everything is still at its old place.`},
		{"d", ".filebridge-trash/op1/d", ".filebridge-trash/op1/d/", `".filebridge-trash/op1/d" can still get 3 copies of "d" in the next minutes, because the service has not answered. Everything is still at its old place.`},
		{".filebridge-trash/op1/d", "d", "d/", `"d" can still get 3 copies of what is in the trash in the next minutes, because the service has not answered. Everything is still in the trash.`},
	} {
		files := files
		if isInTrash(test.from) {
			files = movedTo(files, "d/", test.from+"/")
		}
		for _, isLongAgo := range []bool{false, true} {
			empty(f.server)
			fill(f.server, files)
			q := relocates(t, g, f.server, test.from, test.to, "")
			f.set(func(r *http.Request) mishap {
				if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/"+s3test.Bucket+"/"+test.late) && !isTrial(r.URL.Path) {
					return comesLater
				}
				return noMishap
			})
			wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
			f.set(nil)
			var want []string
			if isLongAgo {
				for name := range q.files.items[q.r.ID].unclear {
					q.files.items[q.r.ID].unclear[name] = unclearCopies{count: 1, last: time.Now().Add(-onItsWayFor)}
				}
			} else {
				want = []string{test.want}
			}
			if err := q.undo(); err != nil {
				t.Fatal(err)
			}
			if wantObjects(t, f.server, files); !slices.Equal(q.warnings, want) {
				t.Errorf("%s to %s, long ago %v: got the warnings %q", test.from, test.to, isLongAgo, q.warnings)
			}
			late := maps.Clone(files)
			for key, content := range files {
				if rest, isIn := strings.CutPrefix(key, test.from); isIn {
					late[test.to+rest] = content
				}
			}
			f.arrive()
			wantObjects(t, f.server, late)
		}
	}
}

// A copy that is shorter than its original is none, whatever its ETag is.
func TestRelocateWithACopyThatIsTooShort(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Put("d/a", "content")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("prefix") != "e/" || r.URL.Query().Get("max-keys") != "1000" {
			return false
		}
		got := httptest.NewRecorder()
		f.server.ServeHTTP(got, r)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, strings.ReplaceAll(got.Body.String(), "<Size>7</Size>", "<Size>3</Size>"))
		return true
	})
	q := relocates(t, g, f.server, "d", "e", "")
	if err := q.call(t.Context()); err == nil {
		t.Error("the copy is too short, and nobody says so")
	}
	if f.server.Objects()["d/a"] != "content" || q.seals > 0 {
		t.Error("the original has gone")
	}
}

// Where a server ignores conditions, a copy without an answer can still replace what somebody writes at the new place. So
// nothing goes on before that is over. Everywhere else it finds the name taken, and nobody waits.
func TestRelocateWaitsForALateCopy(t *testing.T) {
	for _, test := range []struct {
		ignores bool
		to      string
	}{{false, "e"}, {true, "e"}, {true, ".filebridge-trash/op1/e"}} {
		ignores := test.ignores
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.IgnoresNew = ignores })
		fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
		isLost := false
		f.set(func(r *http.Request) mishap {
			if !isLost && r.Method == http.MethodPut && r.URL.Path == "/"+s3test.Bucket+"/"+test.to+"/a" {
				isLost = true
				return comesLater
			}
			return noMishap
		})
		q := relocates(t, g, f.server, "d", test.to, "")
		q.arrive = f.arrive
		err := q.call(t.Context())
		if !ignores {
			if err != nil {
				t.Error(err)
			}
			continue
		}
		wantCode(t, err, wire.CodeRemoteUnreachable)
		if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
			t.Errorf("got %v, want ErrAtWork", err)
		}
		if err := q.finish(); err != nil {
			t.Error(err)
		}
		wantObjects(t, f.server, map[string]string{test.to + "/a": "of a", test.to + "/b": "of b"})
	}
}

// Every byte of a name goes along, whatever the requests make of it on their way.
func TestRelocateStrangeNames(t *testing.T) {
	for _, setting := range settings {
		g, server := objectStore(t, setting.options)
		server.Set(setting.set)
		objects := map[string]string{}
		for i, name := range append([]string{"tab\there", "car\rriage", "...", "\u2028", "%2F", "\U0001F600"}, strange...) {
			objects["d é+%/"+name] = fmt.Sprint("a content of more than fifteen bytes ", i)
		}
		fill(server, objects)
		if err := relocates(t, g, server, "d é+%", "f +%41", "").call(t.Context()); err != nil {
			t.Fatalf("%s: %v", setting.name, err)
		}
		wantObjects(t, server, movedTo(objects, "d é+%/", "f +%41/"))
	}
}

// The parts of a copy that has not ended cost money, and no list shows them. They go also if nobody needs the copy any more.
func TestRelocateEndsWhatItHasBegun(t *testing.T) {
	g, f := storeWithFront(t, map[string]string{"copy_cutoff": "5B"})
	fill(f.server, map[string]string{"d/a": "content of a", "d/b": "of b"})
	f.set(func(r *http.Request) mishap {
		if about(r, "partNumber") {
			return answersBusy
		}
		return noMishap
	})
	q := relocates(t, g, f.server, "d", "e", "")
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	if left := f.server.Unfinished(); len(left) != 1 {
		t.Fatalf("got the copies in parts %q, want one", left)
	}
	f.set(nil)
	f.server.Delete("d/a")
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"e/b": "of b"})
}

// A key that may not delete a version hides the copy behind a marker.
func TestUndoWithoutTheRightToDeleteVersions(t *testing.T) {
	for _, to := range []string{"pictures", trashedPhotos} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		fill(f.server, photos)
		f.answering(keepsVersions)
		q := relocates(t, g, f.server, "photos", to, "")
		q.before = func(what string) error {
			if what == "Seal" {
				return context.Canceled
			}
			return nil
		}
		if err := q.call(t.Context()); err != context.Canceled {
			t.Fatal(err)
		}
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, f.server, photos)
	}
}

// A service that is gone does not get a request for each of many objects.
func TestRelocateWithoutAService(t *testing.T) {
	g, f := storeWithFront(t, nil)
	for i := range 300 {
		f.server.Put(fmt.Sprint("d/", i), "")
	}
	n := 0
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/"+s3test.Bucket+"/e/") {
			n++
			return crashBefore
		}
		return noMishap
	})
	f.crashWith(func() {}) // only the connection ends
	q := relocates(t, g, f.server, "d", "e", "")
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	f.set(nil)
	if n > 3*atOnce {
		t.Errorf("%d requests without an answer", n)
	}
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	if got := visibleIn(f.server); len(got) != 300 || len(q.progress) == 0 {
		t.Errorf("got %d objects", len(got))
	}
}

// Another try after a failure can have nothing of what was written down. Then the content says what is a copy.
func TestRelocateWithoutWhatWasWrittenDown(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.RandomETags = true })
	fill(server, map[string]string{"d/a": "of a", "d/b": "of b", "d/c": "of c", "e/a": "of a", "e/b": "OF B"})
	q := relocates(t, g, server, "d", "e", "")
	q.r.Phase, q.r.Begun = queue.PhaseRemove, true
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, map[string]string{"d/b": "of b", "d/c": "of c", "e/a": "of a", "e/b": "OF B"})
	if len(q.warnings) != 1 || !strings.Contains(q.warnings[0], "2 files are still at the old place, because somebody has added or changed something") {
		t.Errorf("got the warnings %q", q.warnings)
	}
}

// A service that says yes to every deletion, and deletes nothing, is asked a few times and not for ever. It gets some time each
// time, because perhaps it only does not show it yet. The same goes for one that has never time for some of the objects.
func TestRelocateWithDeletionsThatDoNothing(t *testing.T) {
	g, f := storeWithFront(t, nil)
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, f.server, "d", "e", "")
	n := 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") || q.seals == 0 {
			return false
		}
		if n++; n > 50 {
			t.Error("this does not end")
			return false
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, "<DeleteResult/>")
		return true
	})
	lookAgainAfter = 2 * time.Millisecond
	defer func() { lookAgainAfter = time.Millisecond }()
	start := time.Now()
	err := q.call(t.Context())
	if wantCode(t, err, wire.CodeRemoteDenied); !strings.Contains(err.Error(), "but 2 files are still at the old place too") {
		t.Errorf("got %v", err)
	}
	if took := time.Since(start); n != mostChanges+1 || took < (1+2+4+8+16)*lookAgainAfter {
		t.Errorf("%d deletions in %v", n, took)
	}
	keeps := keepsEach("<ETag>", "InternalError")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if about(r, "delete") {
			if n++; n > 50 {
				t.Error("this does not end")
				return false
			}
		}
		return keeps(w, r)
	})
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	f.answering(nil)
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"e/a": "of a", "e/b": "of b"})
}

// Copies that never appear do not go on for ever.
func TestRelocateWithCopiesThatDoNotAppear(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Put("d/a", "content")
	n := 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/e/a") {
			return false
		}
		if n++; n > 100 {
			t.Error("this does not end")
			return false
		}
		say(w, http.StatusConflict, "OperationAborted")
		return true
	})
	q := relocates(t, g, f.server, "d", "e", "")
	if err := q.call(t.Context()); err == nil || q.seals > 0 {
		t.Errorf("got %v after %d copies", err, n)
	}
	wantObjects(t, f.server, map[string]string{"d/a": "content"})
}

// What a deletion by copy cannot reach is in a warning, and only there.
func TestRelocateNamesOldVersions(t *testing.T) {
	for _, test := range []struct {
		to       string
		versions s3test.Versioning
		want     string
	}{
		{trashedPhotos, s3test.Suspended, `This bucket has kept versions before, so older ones of "photos" can still be there under the old name. filebridge does not delete those.`},
		{trashedPhotos, s3test.Never, ""},
		{"pictures", s3test.Suspended, ""},
	} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.Versions = test.versions })
		fill(server, photos)
		q := relocates(t, g, server, "photos", test.to, "")
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(q.warnings, ""); got != test.want {
			t.Errorf("%s, %s: got the warning %q, want %q", test.to, test.versions, got, test.want)
		}
	}
}

// The root of a connection can be a folder in a bucket, or all buckets of the service.
func TestRelocateBelowAnotherRoot(t *testing.T) {
	for _, test := range []struct{ root, folder, key string }{
		{s3test.Bucket + "/home", "", "home/"}, {"", s3test.Bucket + "/", ""}, {"", s3test.Bucket + "/home/", "home/"},
	} {
		g, server := objectStore(t, nil)
		g.id = connect(t, "s3", test.root, server.Options())
		objects := map[string]string{test.key + "d/a": "of a", test.key + "d/b/c": "of c", "d": "", "other/d/a": ""}
		fill(server, objects)
		q := relocates(t, g, server, test.folder+"d", test.folder+"e", wire.Folder)
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		wantObjects(t, server, movedTo(objects, test.key+"d/", test.key+"e/"))
		if keeps := q.files.Conditions(g.id, test.folder+"e"); keeps == nil || !*keeps {
			t.Errorf("root %q: got the conditions %v", test.root, keeps)
		}
	}
}

// The S3 server of rclone is a second opinion. It keeps few conditions, and has other ideas about names and versions.
func TestRelocateOnTheServerOfRclone(t *testing.T) {
	g := s3Bucket(t, nil, nil)
	files := New(runtime)
	for path, content := range map[string]string{"photos/a b+c%": "of a", "photos/d/e": "of e", "z": "last"} {
		g.write(path, content)
	}
	store, err := files.Store(t.Context(), g.at("photos"))
	if err != nil || store.Way != wire.WayCopy {
		t.Fatalf("Store: got %+v, %v", store, err)
	}
	for _, way := range [][2]string{{"photos", "pictures"}, {"pictures", trashedPhotos}, {trashedPhotos, "photos"}} {
		q := relocates(t, g, nil, way[0], way[1], wire.Folder)
		if err := q.finish(); err != nil {
			t.Fatalf("from %s to %s: %v", way[0], way[1], err)
		}
		g.wantFile(t, way[1]+"/a b+c%", "of a")
		g.wantFile(t, way[1]+"/d/e", "of e")
		g.wantNone(t, way[0]+"/a b+c%", way[0]+"/d/e")
	}
	g.wantFile(t, "z", "last")
	if err := files.NewFolder(t.Context(), g.at("new")); err != nil {
		t.Error(err)
	}
}

// A service that has time for only one of many copies each time gets a pause, and not a list for each of them.
func TestRelocateWithHardlyAnyTime(t *testing.T) {
	g, f := storeWithFront(t, nil)
	for i := range 40 {
		f.server.Put(fmt.Sprint("d/", i), "")
	}
	hasTime, looks := false, 0
	f.set(func(r *http.Request) mishap {
		if r.URL.Query().Get("prefix") == "e/" {
			hasTime = true
			looks++
		}
		if r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, "/"+s3test.Bucket+"/e/") {
			return noMishap
		}
		if !hasTime {
			return answersBusy
		}
		hasTime = false
		return noMishap
	})
	q := relocates(t, g, f.server, "d", "e", "")
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	f.set(nil)
	if looks > mostLooks+1 {
		t.Errorf("%d looks in one call", looks)
	}
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	if got := visibleIn(f.server); len(got) != 40 {
		t.Errorf("got %d objects", len(got))
	}
}

// withoutTags answers a list as the server does, but without the ETags of some keys.
func withoutTags(f *front, is func(key string) bool) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "prefix") {
			return false
		}
		got := httptest.NewRecorder()
		f.server.ServeHTTP(got, r)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, regexp.MustCompile(`<Key>([^<]*)</Key>.*?</ETag>`).ReplaceAllStringFunc(got.Body.String(), func(entry string) string {
			key, _, _ := strings.Cut(strings.TrimPrefix(entry, "<Key>"), "</Key>")
			if key, _ = url.QueryUnescape(key); is(key) {
				return regexp.MustCompile("<ETag>.*").ReplaceAllString(entry, "")
			}
			return entry
		}))
		return true
	}
}

// Nobody can prove the copy of a file without an ETag, so nothing of the thing is copied.
func TestRelocateWithoutETags(t *testing.T) {
	objects := map[string]string{"d/a": "of a", "d/b": "of b"}
	for _, way := range []struct{ from, to, text string }{
		{"d", "e", `this server does not say which content "d/b" has (ETag), so nothing can be moved or deleted here`},
		{"d", ".filebridge-trash/op1/d", `which content "d/b" has`}, {"d/b", "b", `which content "d/b" has`},
	} {
		g, f := storeWithFront(t, nil)
		fill(f.server, objects)
		f.answering(withoutTags(f, func(key string) bool { return key == "d/b" }))
		err := relocates(t, g, f.server, way.from, way.to, "").call(t.Context())
		if wantCode(t, err, wire.CodeCannotMove); err != nil && !strings.Contains(err.Error(), way.text) {
			t.Errorf("got %q, want %q", err, way.text)
		}
		wantObjects(t, f.server, objects)
	}

	// One that is added while the others are copied.
	g, f := storeWithFront(t, nil)
	fill(f.server, objects)
	f.answering(withoutTags(f, func(key string) bool { return key == "d/c" }))
	f.set(func(r *http.Request) mishap {
		if r.URL.Path == "/"+s3test.Bucket+"/e/a" {
			f.server.Put("d/c", "of c")
		}
		return noMishap
	})
	q := relocates(t, g, f.server, "d", "e", "")
	err := q.call(t.Context())
	if wantCode(t, err, wire.CodeCannotMove); !strings.Contains(err.Error(), `which content "d/c" has`) || errors.As(err, new(*queue.Refused)) {
		t.Errorf("got %v", err)
	}
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b", "d/c": "of c"})

	// In the trash, something can go by its version, and nobody has to know its ETag for that.
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	fill(f.server, map[string]string{trashedPhotos + "/a": "old", "photos/a": "new"})
	f.answering(withoutTags(f, func(string) bool { return true }))
	q = relocates(t, g, f.server, trashedPhotos, "photos", "")
	q.r.Phase, q.r.Begun = queue.PhaseRemove, true
	if err := q.finish(); err == nil || f.server.Objects()[trashedPhotos+"/a"] != "old" {
		t.Errorf("got %v, and the only copy is %q", err, f.server.Objects()[trashedPhotos+"/a"])
	}
}

// While versions are suspended, whatever gets the name of a deleted file, and also its marker, replaces a version from the
// time before versions. That one can be in the trash.
func TestRelocateSparesWhatWasDeleted(t *testing.T) {
	const old = "the only one"
	suspended := func(w *s3test.Switches) { w.Versions = s3test.Suspended }
	for _, test := range []struct {
		name     string
		begin    map[string]string // from before versions
		change   func(*s3test.Server)
		then     func(*s3test.Switches)
		from, to string
		kind     wire.EntryKind
		refused  string // the name in the text
	}{
		{"a new name", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("draft", "x") }, suspended, "draft", "report", wire.File, "report"},
		{"a new name for a folder", map[string]string{"d/a": old}, func(s *s3test.Server) { s.Delete("d/a"); fill(s, map[string]string{"e/a": "x", "e/b": "y"}) }, suspended, "e", "d", "", "d/a"},
		{"a deletion", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("report", "x") }, suspended, "report", ".filebridge-trash/op1/report", wire.File, "report"},
		{"a deletion of a folder", map[string]string{"d/a": old}, func(s *s3test.Server) { s.Delete("d/a"); s.Put("d/a", "x"); s.Put("d/b", "y") }, suspended, "d", trashedPhotos, "", "d/a"},
		{"a way back", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put(trashedPhotos, "x") }, suspended, trashedPhotos, "report", wire.File, "report"},
		{"a bucket with exceptions", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("draft", "x") },
			func(w *s3test.Switches) { w.ExcludedPrefixes = []string{"rep"} }, "draft", "report", wire.File, "report"},
		{"with versions", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("draft", "x") }, func(*s3test.Switches) {}, "draft", "report", wire.File, ""},
		{"beside it", map[string]string{"d/a": old, "report": old}, func(s *s3test.Server) { s.Delete("d/a"); s.Delete("report"); s.Put("e/b", "x") }, suspended, "e", "d", "", ""},
		{"an earlier version of what is there", map[string]string{"d/a": "x"}, func(s *s3test.Server) { s.Put("d/a", "y") }, suspended, "d", "e", "", ""},
		// The new one would be the same, but a cancellation takes it away again.
		{"the same content", map[string]string{"d/a": old}, func(s *s3test.Server) { s.Delete("d/a"); s.Put("e/a", old) }, suspended, "e", "d", "", "d/a"},
		{"a way back of the same content", map[string]string{"d/a": old}, func(s *s3test.Server) { s.Delete("d/a"); s.Put(trashedPhotos+"/a", old) }, suspended, trashedPhotos, "d", "", ""},
		// A copy can have another ETag than its original, as with KMS or if that was uploaded in parts.
		{"a way back of the same content with another ETag", map[string]string{"d/a": old, "d/b": "a small one"}, func(s *s3test.Server) {
			s.Delete("d/a")
			s.Delete("d/b")
			s.Set(func(w *s3test.Switches) { w.RandomETags = true })
			fill(s, map[string]string{trashedPhotos + "/a": old, trashedPhotos + "/b": "a small one"})
		}, suspended, trashedPhotos, "d", "", ""},
		{"a way back of other content of the same size", map[string]string{"d/a": old, "d/b": "a small one"}, func(s *s3test.Server) {
			s.Delete("d/a")
			s.Delete("d/b")
			s.Set(func(w *s3test.Switches) { w.RandomETags = true })
			fill(s, map[string]string{trashedPhotos + "/a": "not that one", trashedPhotos + "/b": "a small one"})
		}, suspended, trashedPhotos, "d", "", "d/a"},
		{"only the marker of a folder", map[string]string{"d/": ""}, func(s *s3test.Server) { s.Delete("d/"); fill(s, map[string]string{"d/": "", "d/a": "x"}) }, suspended, "d", trashedPhotos, "", ""},
		{"a file with the name of a folder", map[string]string{"d/e/": old}, func(s *s3test.Server) { s.Delete("d/e/"); s.Put("d/e/", "x") }, suspended, "d", "f", "", "d/e/"},
		{"a bucket with exceptions for folders", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("report", "x") },
			func(w *s3test.Switches) { w.ExcludeFolders = true }, "report", "draft", wire.File, ""},
		{"such a bucket, and a file with the name of a folder", map[string]string{"d/e/": old}, func(s *s3test.Server) { s.Delete("d/e/"); s.Put("d/e/", "x") },
			func(w *s3test.Switches) { w.ExcludeFolders = true }, "d", "f", "", "d/e/"},
		{"a bucket with other exceptions", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("report", "x") },
			func(w *s3test.Switches) { w.ExcludedPrefixes = []string{"tmp/", "rex*"} }, "report", "draft", wire.File, ""},
		{"a bucket with exceptions that leave a part open", map[string]string{"report": old}, func(s *s3test.Server) { s.Delete("report"); s.Put("report", "x") },
			func(w *s3test.Switches) { w.ExcludedPrefixes = []string{"tmp/", "r?p*t"} }, "report", "draft", wire.File, "report"},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, server := objectStore(t, nil)
			fill(server, test.begin)
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			test.change(server)
			server.Set(test.then)
			before := server.Objects()
			q := relocates(t, g, server, test.from, test.to, test.kind)
			err := q.finish()
			if test.refused == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				wantRefusal(t, err, wire.CodeCannotMove, fmt.Sprintf("the bucket still has an older %q, which was deleted, and would lose that for good", test.refused))
				// Behind something that is there, it would stay hidden, because then only a copy of it comes back.
				if helps := strings.HasPrefix(test.refused, test.to); helps != strings.Contains(fmt.Sprint(err), "or put the older one back first") {
					t.Errorf("the advice in %v does not fit", err)
				}
				wantObjects(t, server, before)
			}
			for _, all := range server.Versions() {
				if slices.ContainsFunc(all, func(v s3test.Version) bool { return v.Content == old }) {
					return
				}
			}
			if slices.Contains(slices.Collect(maps.Values(test.begin)), old) {
				t.Error("what was deleted before is gone for good")
			}
		})
	}
}

// hiddenOld makes a file from before versions that somebody has deleted, so that only its id "null" says where it is.
func hiddenOld(server *s3test.Server, key string) {
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
	server.Put(key, "the only one")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Delete(key)
}

func wantHiddenOld(t testing.TB, server *s3test.Server, key string) {
	t.Helper()
	if !slices.ContainsFunc(server.Versions()[key], func(v s3test.Version) bool { return v.Content == "the only one" }) {
		t.Errorf("what was deleted before at %s is gone for good", key)
	}
}

func suspend(server *s3test.Server) {
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
}

// A key may list versions, and not ask whether the bucket keeps them. Then an answer that names a version says it, or if there
// was none since the try-out, only the list itself.
func TestRelocateSparesWhereNobodyMayAsk(t *testing.T) {
	for _, isFirst := range []bool{true, false} {
		for _, way := range [][2]string{{"report", ".filebridge-trash/op1/report"}, {"draft", "report"}} {
			g, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:GetBucketVersioning"} })
			server.Put("other", "y")
			files := New(runtime)
			if !isFirst { // so the bucket was tried out when it had no versions at all
				q := relocates(t, g, server, "other", "another", wire.File)
				q.files = files
				if err := q.finish(); err != nil {
					t.Fatal(err)
				}
			}
			hiddenOld(server, "report")
			server.Put(way[0], "x")
			suspend(server)
			q := relocates(t, g, server, way[0], way[1], wire.File)
			q.files = files
			err := q.finish()
			if wantCode(t, err, wire.CodeCannotMove); err != nil && !strings.Contains(err.Error(), "s3:GetBucketVersioning") {
				t.Errorf("first=%v: got %v", isFirst, err)
			}
			if q.r.Begun {
				if err := q.undo(); err != nil {
					t.Fatal(err)
				}
			}
			wantHiddenOld(t, server, "report")
			if server.Objects()[way[0]] != "x" {
				t.Errorf("first=%v: got the objects %q", isFirst, server.Objects())
			}
		}
	}
}

// Such a key never hears that there are no versions, so it looks once more before the originals go: while they were copied,
// somebody has switched versions on, deleted one, written the same again, and switched them off. No answer names a version.
func TestRelocateLooksAgainWhereNobodyMayAsk(t *testing.T) {
	g, f := storeWithFront(t, nil)
	server := f.server
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:GetBucketVersioning"} })
	namesNoVersion(f)
	server.Put("d/a", "x")
	q := relocates(t, g, server, "d", "e", "")
	q.before = func(what string) error {
		if what == "Save" && server.Objects()["e/a"] == "" {
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			server.Delete("d/a")
			server.Put("d/a", "x")
			suspend(server)
		}
		return nil
	}
	if wantCode(t, q.finish(), wire.CodeCannotMove); q.seals > 0 {
		t.Error("the originals could go")
	}
	if all := server.Versions()["d/a"]; len(all) != 3 || all[2].ID != noVersion || all[2].IsMarker {
		t.Errorf("got the versions %+v", all)
	}
}

// namesNoVersion is for a service that does not say which version a copy has become.
func namesNoVersion(f *front) {
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Amz-Copy-Source") == "" {
			return false
		}
		answer := httptest.NewRecorder()
		f.server.ServeHTTP(answer, r)
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return true
	})
}

// Somebody suspends the versions in the middle of a call. Nothing that was deleted before goes for good, wherever the call is.
func TestRelocateSparesWhenVersionsAreSuspendedMeanwhile(t *testing.T) {
	many := func(server *s3test.Server, n int) {
		for i := range n {
			server.Put(fmt.Sprintf("d/%04d", i), "x")
		}
	}
	t.Run("before the first copy", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "d/a")
		server.Put("d/a", "x")
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Save" {
				suspend(server)
			}
			return nil
		}
		wantCode(t, q.finish(), wire.CodeCannotMove)
		if q.seals > 0 {
			t.Error("the originals could go")
		}
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantHiddenOld(t, server, "d/a")
		wantObjects(t, server, map[string]string{"d/a": "x"})
	})
	// All copies are there, and the next engine finds nothing else to do than to begin with the originals.
	t.Run("after the last copy", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "d/a")
		server.Put("d/a", "x")
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Seal" {
				return context.Canceled
			}
			return nil
		}
		if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		q.restart()
		suspend(server)
		q.before = func(string) error { return nil }
		if wantCode(t, q.finish(), wire.CodeCannotMove); q.seals > 0 {
			t.Error("the originals could go")
		}
		wantHiddenOld(t, server, "d/a")
	})
	// The same for a key that may not ask. That there are versions is only known after a try-out, and it has to come first.
	t.Run("after the last copy, where nobody may ask", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "d/a")
		server.Put("d/a", "x")
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Seal" {
				return context.Canceled
			}
			return nil
		}
		if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		q.restart()
		suspend(server)
		server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:GetBucketVersioning"} })
		q.before = func(string) error { return nil }
		if wantCode(t, q.finish(), wire.CodeCannotMove); q.seals > 0 {
			t.Error("the originals could go")
		}
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantHiddenOld(t, server, "d/a")
		wantObjects(t, server, map[string]string{"d/a": "x"})
	})
	// What has no copy stays anyway, so what is behind it is no reason to stop.
	t.Run("before a new file comes beside the originals", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "d/new")
		fill(server, map[string]string{"d/a": "x", "d/b": "y"})
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Seal" {
				server.Put("d/new", "z")
				suspend(server)
			}
			return nil
		}
		if err := q.finish(); err != nil {
			t.Fatal(err)
		}
		if len(q.warnings) != 1 || !strings.Contains(q.warnings[0], `"d" was moved, but 1 file is still at the old place`) {
			t.Errorf("got the warnings %q", q.warnings)
		}
		wantHiddenOld(t, server, "d/new")
		wantObjects(t, server, map[string]string{"d/new": "z", "e/a": "x", "e/b": "y"})
	})
	// The first list of a large folder after the seal can take long too.
	t.Run("before the first deletion", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "d/a")
		server.Put("d/a", "x")
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Seal" {
				suspend(server)
			}
			return nil
		}
		wantCode(t, q.finish(), wire.CodeCannotMove)
		wantHiddenOld(t, server, "d/a")
		wantObjects(t, server, map[string]string{"d/a": "x", "e/a": "x"})
	})
	// The next engine asks first because of its list of the trash, and nothing is deleted right after that.
	t.Run("before the deletions of the next engine", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "d/a")
		server.Put("d/a", "x")
		q := relocates(t, g, server, "d", trashedPhotos, "")
		q.stop = make(chan struct{})
		q.before = func(what string) error {
			if what == "Seal" {
				close(q.stop)
			}
			return nil
		}
		if err := q.call(t.Context()); !errors.Is(err, context.Canceled) || q.seals != 1 {
			t.Fatal(err)
		}
		q.restart()
		q.stop = nil
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "ListObjectVersions" {
				suspend(server)
			}
			return s3test.None
		})
		wantCode(t, q.finish(), wire.CodeCannotMove)
		wantHiddenOld(t, server, "d/a")
		wantObjects(t, server, map[string]string{"d/a": "x", trashedPhotos + "/a": "x"})
	})
	// Nobody has looked yet what these replace: an original is new, or it has changed, so that its copy goes once more.
	for key, want := range map[string]map[string]string{
		// Only a marker could take the copy away here, so it stays, with a warning.
		"d/b": {"d/a": "x", "d/b": "y", "e/a": "x"},
		"d/a": {"d/a": "y", "e/a": "x"},
	} {
		t.Run("before somebody writes "+key, func(t *testing.T) {
			g, f := storeWithFront(t, nil)
			server := f.server
			namesNoVersion(f)
			hiddenOld(server, "e/a")
			hiddenOld(server, "e/b")
			server.Put("d/a", "x")
			q := relocates(t, g, server, "d", "e", "")
			q.before = func(what string) error {
				if what == "Seal" {
					return context.Canceled
				}
				return nil
			}
			if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			q.before = func(string) error { return nil }
			suspend(server)
			server.Put(key, "y")
			wantCode(t, q.finish(), wire.CodeCannotMove)
			if err := q.undo(); err != nil {
				t.Fatal(err)
			}
			if len(q.warnings) != 1 || !strings.Contains(q.warnings[0], `"e" still has 1 file that can be a copy of "d"`) {
				t.Errorf("got the warnings %q", q.warnings)
			}
			wantObjects(t, server, want)
			wantHiddenOld(t, server, "e/a")
			wantHiddenOld(t, server, "e/b")
		})
	}
	// The bucket was suspended all the time, and the new original comes after the first copy.
	t.Run("after the first look", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "e/b")
		server.Put("d/a", "x")
		suspend(server)
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Save" {
				server.Put("d/b", "y")
			}
			return nil
		}
		wantCode(t, q.finish(), wire.CodeCannotMove)
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantHiddenOld(t, server, "e/b")
		wantObjects(t, server, map[string]string{"d/a": "x", "d/b": "y"})
	})
	// A folder has more files here than one request can copy or delete, and after the first ones the bucket is another one.
	for operation, place := range map[string]string{"CopyObject": "e/1000", "DeleteObjects": "d/1000"} {
		t.Run("after the first "+operation, func(t *testing.T) {
			g, server := objectStore(t, nil)
			hiddenOld(server, place)
			many(server, 1001)
			q := relocates(t, g, server, "d", "e", "")
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == operation && (q.seals > 0 || strings.HasPrefix(r.Key, "e/0")) {
					server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
				}
				return s3test.None
			})
			err := q.finish()
			if wantCode(t, err, wire.CodeCannotMove); err != nil && !strings.Contains(err.Error(), fmt.Sprintf("an older %q", place)) {
				t.Errorf("got %v", err)
			}
			objects := server.Objects()
			if isSealed := operation == "DeleteObjects"; isSealed != (q.seals > 0) || isSealed && len(objects) != 1002 {
				t.Errorf("%d seals, and %d objects are there", q.seals, len(objects))
			}
			if q.seals == 0 {
				if err := q.undo(); err != nil {
					t.Fatal(err)
				}
				if n := len(server.Objects()); n != 1001 {
					t.Errorf("%d objects are there", n)
				}
			}
			wantHiddenOld(t, server, place)
		})
	}
	// Large files can take hours, also if there are only a few.
	t.Run("long before the last copy", func(t *testing.T) {
		defer func(old time.Duration) { asksEvery = old }(asksEvery)
		asksEvery = 0
		g, server := objectStore(t, nil)
		hiddenOld(server, "e/0002")
		many(server, 3)
		q := relocates(t, g, server, "d", "e", "")
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "CopyObject" && r.Key == "e/0000" {
				suspend(server)
			}
			return s3test.None
		})
		wantCode(t, q.finish(), wire.CodeCannotMove)
		if err := q.undo(); err != nil {
			t.Fatal(err)
		}
		wantHiddenOld(t, server, "e/0002")
		wantObjects(t, server, map[string]string{"d/0000": "x", "d/0001": "x", "d/0002": "x"})
	})
	// The copy with the hidden one behind it was made in time, and nothing else is written there. So all goes on.
	t.Run("after the copy that it is about", func(t *testing.T) {
		g, server := objectStore(t, nil)
		hiddenOld(server, "e/0000")
		many(server, 1001)
		q := relocates(t, g, server, "d", "e", "")
		server.FailAtOnce(func(r s3test.Request) s3test.Fault {
			if r.Operation == "CopyObject" && r.Key == "e/0999" {
				for server.Objects()["e/0000"] == "" {
					time.Sleep(time.Millisecond)
				}
				suspend(server)
			}
			return s3test.None
		})
		if err := q.finish(); err != nil {
			t.Fatal(err)
		}
		wantHiddenOld(t, server, "e/0000")
		if objects := server.Objects(); len(objects) != 1001 || objects["e/0000"] != "x" {
			t.Errorf("%d objects are there", len(objects))
		}
	})
	// The originals are from before versions, so the first ones are hidden like something that was deleted long ago.
	t.Run("after the first originals have gone", func(t *testing.T) {
		g, server := objectStore(t, nil)
		many(server, 1001)
		server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		q := relocates(t, g, server, "d", "e", "")
		var hasDeleted atomic.Bool
		server.Fail(func(r s3test.Request) s3test.Fault {
			if hasDeleted.Load() {
				suspend(server)
			}
			if q.seals > 0 && r.Operation == "DeleteObjects" {
				hasDeleted.Store(true)
			}
			return s3test.None
		})
		if err := q.finish(); err != nil {
			t.Fatal(err)
		}
		if n := len(server.Objects()); n != 1001 || !hasDeleted.Load() {
			t.Errorf("%d objects are there", n)
		}
	})
}

// Nobody has to ask a bucket without versions again and again, so its copies never wait for each other.
func TestRelocateCopiesSideBySide(t *testing.T) {
	defer func(old time.Duration) { asksEvery = old }(asksEvery)
	asksEvery = 0
	g, server := objectStore(t, nil)
	fill(server, map[string]string{"d/a": "x", "d/b": "y"})
	var begun atomic.Int32
	both := make(chan struct{})
	server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		if r.Operation == "CopyObject" && strings.HasPrefix(r.Key, "e/") {
			if begun.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
			case <-time.After(time.Minute):
				t.Error("the second copy waits for the first one")
			}
		}
		return s3test.None
	})
	if err := relocates(t, g, server, "d", "e", "").finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, map[string]string{"e/a": "x", "e/b": "y"})
}

// An undo takes a copy away by its version, and what was deleted before stays behind its marker. If nobody may delete a
// version, a marker would do it, and in a bucket that was suspended since, that replaces the old one. So the copy stays.
func TestUndoSparesWhatWasDeleted(t *testing.T) {
	for _, mayDelete := range []bool{true, false} {
		g, server := objectStore(t, nil)
		hiddenOld(server, "e/a")
		fill(server, map[string]string{"d/a": "x", "d/b": "y"})
		q := relocates(t, g, server, "d", "e", "")
		q.before = func(what string) error {
			if what == "Seal" {
				return context.Canceled
			}
			return nil
		}
		if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		q.before = func(string) error { return nil }
		q.restart()
		suspend(server)
		want := map[string]string{"d/a": "x", "d/b": "y"}
		if !mayDelete {
			server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:DeleteObjectVersion"} })
			want["e/a"] = "x"
		}
		err := q.undo()
		if mayDelete != (err == nil) || err != nil && !strings.Contains(err.Error(), `1 copy of "d" is still at "e"`) {
			t.Errorf("may delete: %v, got %v", mayDelete, err)
		}
		wantHiddenOld(t, server, "e/a")
		wantObjects(t, server, want)
	}
}

// A single file costs few requests: the last answer about versions counts for its copy and for its original.
func TestRelocateAsksSeldomForOneFile(t *testing.T) {
	for versions, most := range map[s3test.Versioning]int{s3test.Never: 1, s3test.Enabled: 2, s3test.Suspended: 2} {
		g, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.Versions = versions })
		server.Put("a", "x")
		q := relocates(t, g, server, "a", "b", wire.File)
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := server.Requests()["GetBucketVersioning"]; n > most+1 { // and one for the try-out
			t.Errorf("%q: %d questions", versions, n)
		}
	}
}

// Somebody suspends the versions while a relocation is paused. Before its seal everything goes back, and after it the original
// stays that would take something with it.
func TestRelocateSparesWhatWasDeletedAfterAPause(t *testing.T) {
	for _, isSealed := range []bool{false, true} {
		g, server := objectStore(t, nil)
		server.Put("d/a", "the only one")
		server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		server.Delete("d/a")
		server.Put("d/a", "x")
		q := relocates(t, g, server, "d", "e", "")
		q.stop = make(chan struct{})
		q.before = func(what string) error {
			if what == "Seal" && isSealed || what == "Counted" && !isSealed {
				close(q.stop)
			}
			return nil
		}
		if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
		q.stop, q.before = nil, func(string) error { return nil }
		err := q.finish()
		if wantCode(t, err, wire.CodeCannotMove); errors.As(err, new(*queue.Refused)) {
			t.Errorf("sealed=%v: got %v, but copies can be there", isSealed, err)
		}
		if !isSealed {
			if err := q.undo(); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.ContainsFunc(server.Versions()["d/a"], func(v s3test.Version) bool { return v.Content == "the only one" }) {
			t.Errorf("sealed=%v: what was deleted before is gone for good", isSealed)
		}
		want := map[string]string{"d/a": "x"}
		if isSealed {
			want["e/a"] = "x"
		}
		wantObjects(t, server, want)
	}
}

// Somebody works with what has just come back, before the one in the trash goes. Then that stays there, and the error says so:
// if all were well, the entry would go from the list, and nobody could get at the rest.
func TestRelocateBackWithChangesAfterSeal(t *testing.T) {
	for _, test := range []struct {
		from, to, edited, rest string
		text                   string
	}{
		{trashedPhotos, "photos", "photos/a", trashedPhotos + "/a",
			`"photos" is back, but 1 file is still in the trash too, because somebody has added or changed something meanwhile; put it back once more to get that under another name; the first one is "photos/a"`},
		{trashedPhotos + "/a", "a", "a", trashedPhotos + "/a", `"a" is back, but 1 file is still in the trash too`},
	} {
		g, server := objectStore(t, nil)
		fill(server, map[string]string{trashedPhotos + "/a": "old", trashedPhotos + "/b": "of b"})
		q := relocates(t, g, server, test.from, test.to, "")
		q.before = func(what string) error {
			if what == "Seal" {
				server.Put(test.edited, "edited")
			}
			return nil
		}
		err := q.call(t.Context())
		if wantCode(t, err, wire.CodeChanged); !strings.HasPrefix(textOf(err), test.text) || errors.As(err, new(*queue.Refused)) {
			t.Errorf("got %q, want %q", err, test.text)
		}
		if got := server.Objects(); got[test.rest] != "old" || got[test.edited] != "edited" || len(q.warnings) > 0 {
			t.Errorf("got the objects %q and the warnings %q", got, q.warnings)
		}
	}
}

// What copies lose is in a warning. Nobody has to know the classes of all services.
func TestRelocateWithStorageClasses(t *testing.T) {
	inClass := func(server *s3test.Server, key, class string, isRestored bool) {
		server.Put(key, "of "+key)
		server.Change(key, func(v *s3test.Version) {
			v.Header, v.Restored = http.Header{"X-Amz-Storage-Class": {class}}, isRestored
		})
	}
	g, server := objectStore(t, nil)
	server.Put("d/a", "")
	inClass(server, "d/b", "STANDARD_IA", false)
	call := func(from, to string, want ...string) {
		t.Helper()
		q := relocates(t, g, server, from, to, "")
		if err := q.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(q.warnings, want) {
			t.Errorf("from %s to %s: got the warnings\n%q, want\n%q", from, to, q.warnings, want)
		}
	}
	call("d", "e")
	inClass(server, "e/c", "NEARLINE", false)
	call("e", "f", `filebridge does not know the storage class of "e/c" (NEARLINE), so the copy gets that of the bucket, which can cost more.`)
	inClass(server, "f/d", "NEARLINE", false)
	inClass(server, "f/e", "ARCHIVE", false)
	call("f", trashedPhotos, `filebridge does not know the storage class of 2 files of "f" (ARCHIVE, NEARLINE), so the copies get that of the bucket, which can cost more.`)
	call(trashedPhotos, "f")

	const place = "photos/.filebridge-trash/op1/backup.tar"
	inClass(server, "photos/backup.tar", "GLACIER", true)
	call("photos/backup.tar", place,
		`"photos/backup.tar" was restored from an archive, and its copy is archived again. Before somebody can read, move or put back the copy, it has to be restored there with the console of the service.`)
	// The user finds it in the console only under the name that it has there.
	want := fmt.Sprintf("%q is archived (GLACIER) and cannot be copied; restore it first with the console of the service", place)
	wantRefusal(t, relocates(t, g, server, place, "photos/backup.tar", "").call(t.Context()), wire.CodeCannotMove, want)
	inClass(server, "g/a", "DEEP_ARCHIVE", true)
	inClass(server, "g/b", "DEEP_ARCHIVE", true)
	call("g", "h", `2 files of "g" were restored from an archive, and their copies are archived again. Before somebody can read, move or put back one of the copies, it has to be restored there with the console of the service.`)
}

// A warning can have a text of the server in it, and that can be anything. The secrets of the connection never get out.
func TestWarningsWithoutSecrets(t *testing.T) {
	const secret = "a-very-long-secret-of-this-connection"
	g, server := objectStore(t, nil)
	g = connectAgain(t, g, server, map[string]string{"secret_access_key": secret})
	server.Put("a", "content")
	server.Change("a", func(v *s3test.Version) { v.Header = http.Header{"X-Amz-Storage-Class": {secret}} })
	q := relocates(t, g, server, "a", "b", wire.File)
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	const want = `filebridge does not know the storage class of "a" ([redacted]), so the copy gets that of the bucket, which can cost more.`
	if !slices.Equal(q.warnings, []string{want}) {
		t.Errorf("got the warnings %q, want %q", q.warnings, want)
	}
}

// Where a server does not look at a condition, others can lose what they write. The warning names each place where that is so.
func TestRelocateNamesThePlacesInDanger(t *testing.T) {
	for _, test := range []struct{ from, to, places string }{
		{"d", "e", `"d" or "e"`}, {"d", ".filebridge-trash/op1/d", `"d"`}, {".filebridge-trash/op1/d", "d", `"d"`},
	} {
		for _, set := range []func(*s3test.Switches){func(w *s3test.Switches) { w.IgnoresNew = true }, func(w *s3test.Switches) { w.IgnoresDeleted = true }} {
			g, server := objectStore(t, nil)
			server.Set(set)
			server.Put(test.from+"/a", "of a")
			q := relocates(t, g, server, test.from, test.to, "")
			if err := q.call(t.Context()); err != nil {
				t.Fatal(err)
			}
			if want := "This server does not protect files that somebody writes meanwhile. Do not write to " + test.places + " until this is done."; !slices.Equal(q.warnings, []string{want}) {
				t.Errorf("from %s to %s: got the warnings %q, want %q", test.from, test.to, q.warnings, want)
			}
		}
	}
}

// Where originals go one by one, the number follows them. A call after a pause begins with those that have gone before.
func TestRelocateSaysHowManyHaveGone(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.RefusesMany = true })
	for i := range 300 {
		f.server.Put(fmt.Sprintf("d/%03d", i), "content")
	}
	q := relocates(t, g, f.server, "d", "e", "")
	q.stop = make(chan struct{})
	deletions := 0
	f.set(func(r *http.Request) mishap {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/"+s3test.Bucket+"/d/") {
			if deletions++; deletions == 150 {
				close(q.stop)
			}
		}
		return noMishap
	})
	if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	steps := func() (all []int64) {
		for _, p := range q.progress {
			if p.Phase == wire.ObjectsRemoving {
				all = append(all, p.Done)
				if p.Total != 300 || p.BytesTotal != 300*7 || p.BytesDone != p.Done*7 {
					t.Errorf("got the progress %+v", p)
				}
			}
		}
		return all
	}
	if first := steps(); len(first) < 3 || first[0] != 0 || first[len(first)-1] < 100 {
		t.Errorf("after %d deletions, the steps are %v", deletions, first)
	}
	left := 0
	for key := range f.server.Objects() {
		if strings.HasPrefix(key, "d/") {
			left++
		}
	}
	q.progress, q.stop = nil, nil
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next := steps(); len(next) == 0 || next[0] != int64(300-left) || next[len(next)-1] != 300 {
		t.Errorf("with %d files left, the steps are %v", left, next)
	}
}

// During a pause, somebody gives the connection an option with which nothing can be moved. Copies are there already, so that is
// no refusal, after which nobody would look for them.
func TestRelocateIsInTheWayAfterAPause(t *testing.T) {
	g, server := objectStore(t, nil)
	fill(server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, server, "d", "e", "")
	q.before = func(what string) error {
		if what == "Seal" {
			return context.Canceled
		}
		return nil
	}
	if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	q.r.Connection = connectAgain(t, g, server, map[string]string{"versions": "true"}).id
	err := q.call(t.Context())
	if wantCode(t, err, wire.CodeCannotMove); errors.As(err, new(*queue.Refused)) || !strings.Contains(err.Error(), "option versions on") {
		t.Errorf("got %v, and that is a refusal: %t", err, errors.As(err, new(*queue.Refused)))
	}
}

// The same for copies that go again.
func TestUndoSaysHowManyHaveGone(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.RefusesMany = true })
	for i := range 150 {
		server.Put(fmt.Sprintf("d/%03d", i), "content")
	}
	q := relocates(t, g, server, "d", "e", "")
	q.before = func(what string) error {
		if what == "Seal" {
			return context.Canceled
		}
		return nil
	}
	if err := q.call(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	q.progress = nil
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	var steps []int64
	for _, p := range q.progress {
		if steps = append(steps, p.Done); p.Phase != wire.ObjectsUndoing || p.Total != 150 {
			t.Errorf("got the progress %+v", p)
		}
	}
	if !slices.Equal(steps, []int64{0, 64, 128, 150}) {
		t.Errorf("the steps are %v", steps)
	}
}

// The service says that it has no time, or that something has the name, and has made the copy all the same. In the trash nobody
// else has that name. So the copy is ours, and goes again after a cancellation, or nobody would ever hear of it.
func TestRelocateToTheTrashAfterAWrongAnswer(t *testing.T) {
	const place = ".filebridge-trash/op1/a"
	for i := range 4 {
		isBusy, isCancelled := i%2 == 0, i > 1
		g, f := storeWithFront(t, nil)
		f.server.Put("a", "content")
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("X-Amz-Copy-Source") == "" || !strings.HasSuffix(r.URL.Path, place) || f.server.Objects()[place] != "" {
				return false
			}
			f.server.ServeHTTP(httptest.NewRecorder(), r)
			if isBusy {
				say(w, http.StatusServiceUnavailable, "SlowDown")
			}
			return isBusy // the next one hears that the name is taken
		})
		q := relocates(t, g, f.server, "a", place, wire.File)
		want := map[string]string{place: "content"}
		if isCancelled {
			want = map[string]string{"a": "content"}
			q.before = func(what string) error {
				if what == "Seal" {
					return context.Canceled
				}
				return nil
			}
		}
		if err := q.finish(); errors.Is(err, context.Canceled) != isCancelled || err != nil && !isCancelled {
			t.Fatalf("cancelled %t: got %v", isCancelled, err)
		}
		if isCancelled {
			if err := q.undo(); err != nil {
				t.Fatal(err)
			}
		}
		if got := visibleIn(f.server); !maps.Equal(got, want) {
			t.Errorf("cancelled %t: got %v, want %v", isCancelled, got, want)
		}
	}
}

// While a request without an answer can still arrive, people hear for how long, why, and where everything is.
func TestWhereAllIsMeanwhile(t *testing.T) {
	const bin = "docs/.filebridge-trash/2026-12-01_t1/"
	for name, test := range map[string]struct {
		r    queue.Relocation
		want string
	}{
		"a move":                 {queue.Relocation{From: "docs", To: "new", Phase: queue.PhaseRemove}, "what has left its old place is at the new one, and the rest follows"},
		"a move that goes back":  {queue.Relocation{From: "docs", To: "new", Phase: queue.PhaseUndo}, "filebridge has deleted none of the originals"},
		"copies":                 {queue.Relocation{From: "docs", To: "new", Phase: queue.PhaseCopy}, "filebridge has deleted none of the originals"},
		"a deletion":             {queue.Relocation{From: "docs/a", To: bin + "a", Phase: queue.PhaseRemove}, "what has left its place is in the trash, and the rest follows"},
		"a deletion by versions": {queue.Relocation{From: "docs/a", Phase: queue.PhaseRemove}, "what has left its place is in the trash, and the rest follows"},
		"a way back":             {queue.Relocation{From: bin + "a", To: "docs/a", Phase: queue.PhaseRemove}, "what has left the trash is at its old place, and the rest follows"},
		"a way back that ends":   {queue.Relocation{From: bin + "a", To: "docs/a", Phase: queue.PhaseUndo}, "filebridge has taken nothing out of the trash"},
	} {
		if got := whereAll(test.r); got != "nothing is lost: "+test.want {
			t.Errorf("%s: got %q", name, got)
		}
	}
	err := errCanArrive("nothing is lost")
	if !errors.Is(err, queue.ErrAtWork) || wire.CodeOf(err) != wire.CodeRemoteTimeout || !strings.HasPrefix(textOf(err), "filebridge waits for about two minutes, because ") {
		t.Errorf("got %v", err)
	}
}

// The text of an error is for people. That of the library names its requests and ids, and an address with everything in it.
func TestRelocateSaysWhyInPlainWords(t *testing.T) {
	for _, test := range []struct {
		what mishap
		when string // which request
		want string
	}{
		{answersBusy, "list", `the service has no time or does not answer: the server says "the server says SlowDown" (SlowDown)`},
		{answersError, "list", `the service has no time or does not answer: the server says "the server says InternalError" (InternalError)`},
		{crashBefore, "list", "the service does not answer: "},
		{crashBefore, "first list", "the service does not answer: "}, // which goes through rclone
		{answersDenied, "list", `the server says "the server says AccessDenied" (AccessDenied)`},
		{answersDenied, "copy", `"d/a" cannot be copied: the server says "the server says AccessDenied" (AccessDenied)`},
		{answersError, "delete", `the service has no time or does not answer: the server says "the server says InternalError" (InternalError)`},
		{crashBefore, "delete", "the service does not answer: "},
	} {
		g, f := storeWithFront(t, nil)
		f.server.Put("d/a", "of a")
		q := relocates(t, g, f.server, "d", "e", "")
		f.crashWith(func() {})
		f.set(func(r *http.Request) mishap {
			isFirst := strings.HasPrefix(r.URL.Query().Get("prefix"), "fb-nothing")
			is := map[string]bool{
				"first list": isFirst, "list": !isFirst && about(r, "list-type"), "copy": strings.HasSuffix(r.URL.Path, "/e/a"),
				"delete": about(r, "delete") && q.r.Phase == queue.PhaseRemove,
			}
			if is[test.when] {
				return test.what
			}
			return noMishap
		})
		err := q.call(t.Context())
		if err == nil {
			t.Fatalf("got no error for %q", test.want)
		}
		// What Go says about a connection that has ended is not always the same.
		if got := textOf(err); got != test.want && !(test.what == crashBefore && strings.HasPrefix(got, test.want)) {
			t.Errorf("got %q\nwant %q", got, test.want)
		}
	}
	// Where each deletion comes after a look, only the look goes wrong.
	for what, want := range map[mishap]string{answersError: `the server says "Internal Server Error" (InternalServerError)`, crashBefore: "remote_unreachable: the service does not answer: "} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.IgnoresDeleted = true })
		f.server.Put("d/a", "of a")
		q := relocates(t, g, f.server, "d", "e", "")
		f.crashWith(func() {})
		f.set(func(r *http.Request) mishap {
			if r.Method == http.MethodHead && q.r.Phase == queue.PhaseRemove {
				return what
			}
			return noMishap
		})
		err := q.call(t.Context())
		if wantCode(t, err, wire.CodeRemoteUnreachable); err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("got %q, want %q", err, want)
		}
	}
	// Nobody knows what has become of the copy, so the next call reads both files.
	for what, want := range map[mishap]string{answersBusy: `the server says "the server says SlowDown" (SlowDown)`, crashBefore: "the service does not answer: "} {
		g, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.RandomETags, w.NoChecksums = true, true })
		f.server.Put("d/a", "of a")
		f.crashWith(func() {})
		f.set(func(r *http.Request) mishap {
			if strings.HasSuffix(r.URL.Path, "/e/a") {
				return answerLost
			}
			return noMishap
		})
		q := relocates(t, g, f.server, "d", "e", "")
		wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
		f.set(func(r *http.Request) mishap {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/a") {
				return what
			}
			return noMishap
		})
		err := q.call(t.Context())
		if wantCode(t, err, wire.CodeRemoteUnreachable); err != nil && !strings.Contains(err.Error(), want) || !strings.HasPrefix(f.set(nil), http.MethodGet) {
			t.Errorf("got %q, want %q", err, want)
		}
	}
	// Something between the service and this computer has cut the answer.
	g, f := storeWithFront(t, nil)
	f.server.Put("d/a", "of a")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/e/a") {
			_, _ = io.WriteString(w, "<CopyObjectResult><ETag")
			return true
		}
		return false
	})
	err := relocates(t, g, f.server, "d", "e", "").call(t.Context())
	if wantCode(t, err, wire.CodeRemoteUnreachable); err != nil && !strings.Contains(err.Error(), "nobody can read the answer of the service: ") {
		t.Errorf("got %v", err)
	}
}

// A pause between two looks can be long, and nobody waits for its end.
func TestRelocateStopsWhileItWaits(t *testing.T) {
	lookAgainAfter = time.Hour
	defer func() { lookAgainAfter = time.Millisecond }()
	for _, isPaused := range []bool{true, false} {
		g, f := storeWithFront(t, nil)
		f.server.Put("d/a", "of a")
		q := relocates(t, g, f.server, "d", "e", "")
		q.stop = make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		f.set(func(r *http.Request) mishap {
			if strings.HasSuffix(r.URL.Path, "/e/a") {
				f.server.Put("d/a", "changed")
			}
			if r.URL.Query().Get("prefix") == "e/" && len(q.parts) > 0 { // the last request before the pause
				time.AfterFunc(20*time.Millisecond, func() {
					if isPaused {
						close(q.stop)
					} else {
						cancel()
					}
				})
			}
			return noMishap
		})
		if err := q.call(ctx); err == nil || q.seals > 0 {
			t.Errorf("got %v", err)
		}
		cancel()
		q.restart() // which waits for the end of the call
	}
}

// A server that shows the markers of folders and does not copy them. The new ones have to be like the old ones, also if
// something is in the folder already, and one that somebody else has made meanwhile stays.
func TestRelocateMarkersThatNobodyCanCopy(t *testing.T) {
	g, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.RealFolders = true })
	write(t, server, "d/", "")
	write(t, server, "d/sub/", "")
	fill(server, map[string]string{"d/a": "a", "d/sub/b": "b", "d/sub/c": "c"})
	q := relocates(t, g, server, "d", "e", "")
	if err := q.finish(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, server, map[string]string{"e/": "", "e/a": "a", "e/sub/": "", "e/sub/b": "b", "e/sub/c": "c"})
	for _, key := range []string{"e/", "e/sub/"} {
		if h := server.Versions()[key][0].Header; h.Get("Content-Type") != "image/x" || h.Get("X-Amz-Meta-Mtime") != "1700000000.5" {
			t.Errorf("%q has %v", key, h)
		}
	}

	// The same when it is made again after something has gone, and nothing is replaced.
	withBucket(t, New(runtime), g.id, func(ctx context.Context, s *bucket) {
		server.Put("new/x", "x")
		if err := s.putFolder(ctx, "new/"); err != nil {
			t.Errorf("a marker for a folder that has none: %v", err)
		}
		if err := s.putFolder(ctx, "new/"); !errors.Is(err, queue.ErrExists) {
			t.Errorf("a marker for a folder that has one: %v, want ErrExists", err)
		}
		server.Put("full/", "this is content")
		if err := s.putFolder(ctx, "full/"); err == nil || server.Objects()["full/"] == "" {
			t.Errorf("somebody else's marker: %v, now %q", err, server.Objects()["full/"])
		}
		if _, err := s.copy(ctx, stored{key: "gone/"}, "there/", nil); outcomeOf(err) != isMissing {
			t.Errorf("a marker that has gone: %v", err)
		}
	})
}

// A server that keeps no versions, names one all the same and deletes whatever is there. A late request for the deletion of an
// outdated copy could take the next one away, so everybody has to wait for it, as without versions.
func TestUndoWhereVersionsMeanNothing(t *testing.T) {
	g, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.AnyVersion = true })
	fill(f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
	q := relocates(t, g, f.server, "d", "e", "")
	q.before = func(what string) error {
		if what == "Seal" {
			return wire.Errorf(wire.CodeRemoteUnreachable, "the engine ends")
		}
		return nil
	}
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	for _, list := range q.parts {
		for _, o := range list {
			if o.Copy == "" || o.Version != "" {
				t.Errorf("the copy of %q has the ETag %q and the version %q", o.Name, o.Copy, o.Version)
			}
		}
	}
	isLost := false
	f.set(func(r *http.Request) mishap {
		if !isLost && about(r, "delete") {
			isLost = true
			return comesLater
		}
		return noMishap
	})
	q.r.Phase = queue.PhaseUndo
	wantCode(t, q.call(t.Context()), wire.CodeRemoteUnreachable)
	if err := q.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
		t.Errorf("after a deletion without an answer: %v, want ErrAtWork", err)
	}
	f.set(nil)
	if err := q.undo(); err != nil {
		t.Fatal(err)
	}
	wantObjects(t, f.server, map[string]string{"d/a": "of a", "d/b": "of b"})
}
