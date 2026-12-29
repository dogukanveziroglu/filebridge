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
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// eraseIn is Files.Erase with the bucket of the tests. The paths of the connection are the keys.
func eraseIn(ctx context.Context, t testing.TB, to *target, server *s3test.Server, files *Files, e queue.Erase) (*news, error) {
	t.Helper()
	return eraseWith(ctx, t, to, bucketFor(t, server), files, e)
}

func eraseWith(ctx context.Context, t testing.TB, to *target, s versioned, files *Files, e queue.Erase) (*news, error) {
	t.Helper()
	n := &news{}
	e.Folder, e.Operation = to.at(inTrash), operation
	w := &erasing{Erase: e, files: files, on: n.erasing(t), said: time.Now(), begun: map[string]bool{}, folder: inTrash}
	err := files.useSoon(ctx, to.id, func(ctx context.Context, b *rcl.Backend) error {
		leave, err := files.reserve(ctx, to.id, inTrash)
		if err != nil {
			return err
		}
		defer leave()
		w.b = b
		defer w.say()
		return w.inStore(ctx, func(path string) (versioned, string, error) { return s, path, nil })
	})
	w.stop(ctx, err)
	for _, why := range n.ended {
		wantReadable(t, why)
	}
	wantReadable(t, err)
	return n, err
}

// fromShelf is an entry of the trash that a deletion by versions has made.
func (h *shelf) fromShelf() queue.Erased {
	return queue.Erased{ID: "e" + nameOf(h.key), Name: nameOf(h.key), Kind: h.counted.Kind, Hidden: &queue.Hidden{Path: h.key, Known: func(part int) ([]queue.Object, error) {
		if part >= len(h.parts) {
			return nil, nil
		}
		return h.parts[part], nil
	}}}
}

func sizeOf(content string) *int64 {
	n := int64(len(content))
	return &n
}

// What was copied into the trash goes with all of its versions, and nothing else does.
func TestEraseInAStore(t *testing.T) {
	for name, change := range map[string]func(*s3test.Switches){
		"without versions":      func(w *s3test.Switches) {},
		"with versions":         func(w *s3test.Switches) { w.Versions = s3test.Enabled },
		"suspended":             func(w *s3test.Switches) { w.Versions = s3test.Suspended },
		"no lists of versions":  func(w *s3test.Switches) { w.NoVersions = true },
		"no right to list them": func(w *s3test.Switches) { w.Denies = []string{"s3:ListBucketVersions", "s3:GetBucketVersioning"} },
		"small pages":           func(w *s3test.Switches) { w.Versions, w.Page = s3test.Enabled, 2 },
	} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(change)
			keep := []string{"docs/a.txt", inTrash + "/a.txt2", inTrash + "/folder2/x", inTrash + "/other", "docs/.filebridge-trash/" + operation + "0/a.txt", inTrash + "/a"}
			for _, key := range keep {
				server.Put(key, "keep")
			}
			server.Put(inTrash+"/a.txt", "12345")
			server.Put(inTrash+"/a.txt", "123")
			for _, end := range strangeEnds {
				server.Put(inTrash+"/folder"+end, "x")
			}
			server.Put(inTrash+"/folder/hidden", "by somebody else")
			server.Delete(inTrash + "/folder/hidden")
			e := queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a.txt", Kind: wire.File, Size: sizeOf("123")}, {ID: "2", Name: "folder", Kind: wire.Folder}, {ID: "3", Name: "not there"}}}

			ask := e
			ask.Ask = true
			server.Requests()
			files := New(runtime)
			// The engine before this one can have sent something.
			n, err := eraseIn(t.Context(), t, to, server, files, ask)
			if !errors.Is(err, queue.ErrAtWork) {
				t.Errorf("got %v, want ErrAtWork", err)
			}
			n.wantGone(t, nil, "not there")
			later(files, server)
			n, err = eraseIn(t.Context(), t, to, server, files, ask)
			n.wantGone(t, err, "not there")
			if got := server.Requests(); got["DeleteObjects"] > 0 {
				t.Errorf("a question has sent %v", got)
			}
			n, err = eraseIn(t.Context(), t, to, server, New(runtime), e)
			n.wantGone(t, err, "a.txt", "folder", "not there")
			if want := int64(1 + len(strangeEnds)); n.gone != want {
				t.Errorf("%d files are gone, want %d", n.gone, want)
			}
			for key := range server.Versions() {
				if keep := server.Objects()[key]; keep != "keep" {
					t.Errorf("%q is still there", key)
				}
			}
			if n := len(server.Objects()); n != len(keep) {
				t.Errorf("%d files are there, want %d: %q", n, len(keep), server.Objects())
			}
			n, err = eraseIn(t.Context(), t, to, server, New(runtime), ask)
			n.wantGone(t, err, "a.txt", "folder", "not there")
		})
	}
}

// Something else is at the place: nothing of it goes.
func TestEraseSomethingElseInAStore(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Put(inTrash+"/size", "12")
	server.Put(inTrash+"/file/x", "a folder")
	server.Put(inTrash+"/folder", "a file")
	server.Put(inTrash+"/both", "x")
	server.Put(inTrash+"/both/x", "x")
	before := server.Versions()
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{
		{ID: "1", Name: "size", Kind: wire.File, Size: sizeOf("1")}, {ID: "2", Name: "file", Kind: wire.File}, {ID: "3", Name: "folder", Kind: wire.Folder}, {ID: "4", Name: "both", Kind: wire.File},
	}})
	if err != nil {
		t.Error(err)
	}
	for _, name := range []string{"size", "file", "folder", "both"} {
		n.wantStays(t, name, wire.CodeChanged)
	}
	wantVersions(t, server, before)
}

// If nobody can see the versions, a deletion must not count as one for good, and hide the thing from everybody.
func TestEraseWithoutSeeingVersions(t *testing.T) {
	for name, c := range map[string]struct {
		denies   []string
		requests int  // to delete something
		isHidden bool // by a marker that nobody can take away
	}{
		"the bucket says it": {[]string{"s3:ListBucketVersions"}, 0, false},
		"the answer says it": {[]string{"s3:ListBucketVersions", "s3:GetBucketVersioning"}, 2, false},
		"nobody may undo it": {[]string{"s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:DeleteObjectVersion"}, 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions, w.Denies = s3test.Enabled, c.denies })
			server.Put(inTrash+"/a/1", "x")
			server.Put(inTrash+"/a/2", "x")
			server.Put(inTrash+"/b", "x")
			before := server.Versions()
			n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}})
			if c.requests == 0 {
				if wire.CodeOf(err) != wire.CodeCannotErase || !errors.As(err, new(queue.AfterAChange)) || len(n.ended) > 0 {
					t.Errorf("got %v and %v", err, n.ended)
				}
			} else {
				n.wantStays(t, "a", wire.CodeCannotErase)
				n.wantStays(t, "b", wire.CodeCannotErase)
				if !errors.As(n.ended["a"], new(queue.AfterAChange)) || !errors.As(n.ended["b"], new(queue.AfterAChange)) {
					t.Errorf("nobody hears that another try can help: %v", n.ended)
				}
				if n.parts["a"] != c.isHidden || n.parts["b"] {
					t.Errorf("only a part is there: %v", n.parts)
				}
			}
			if !c.isHidden {
				wantVersions(t, server, before)
			} else if left := len(server.Objects()); left != 2 {
				t.Errorf("%d files can be seen, want 2", left)
			}
			if n := server.Requests()["DeleteObjects"]; n != c.requests {
				t.Errorf("%d deletions were sent, want %d", n, c.requests)
			}
			if n.gone > 0 {
				t.Errorf("it said that %d are gone", n.gone)
			}
		})
	}
}

// The same where the bucket has stopped to keep versions. A marker replaces what is from that time, for good, and hides what is
// from the time before.
func TestEraseWhereVersionsAreSuspended(t *testing.T) {
	for name, c := range map[string]struct {
		old, denied bool // a/2 is from the time before, and nobody may take a marker away
		text        string
		left        int // how many files can be seen afterwards
	}{
		"all go":            {},
		"one is older":      {old: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 1},
		"a marker stays":    {denied: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 3},
		"both of the above": {old: true, denied: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 3},
	} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			for _, end := range []string{"/a/1", "/a/2", "/a/3", "/b"} {
				server.Set(func(w *s3test.Switches) {
					if w.Versions = s3test.Suspended; c.old && end == "/a/2" {
						w.Versions = s3test.Enabled
					}
				})
				server.Put(inTrash+end, "x")
			}
			server.Set(func(w *s3test.Switches) {
				if w.Versions, w.Denies = s3test.Suspended, []string{"s3:ListBucketVersions"}; c.denied {
					w.Denies = append(w.Denies, "s3:DeleteObjectVersion")
				}
			})
			e := queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}}
			n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
			if c.text == "" {
				n.wantGone(t, err, "a", "b")
				if n.gone != 4 || len(server.Versions()) > 0 {
					t.Errorf("it said that %d are gone, and %v is left", n.gone, server.Versions())
				}
				return
			}
			if n.wantReason(t, "a", wire.CodeCannotErase, c.text); err != nil || !n.parts["a"] {
				t.Errorf("got %v, and only a part of a is there: %t", err, n.parts["a"])
			}
			if got := len(server.Objects()); got != c.left {
				t.Errorf("%d files can be seen, want %d", got, c.left)
			}
			for key, all := range server.Versions() {
				if c.old && key == inTrash+"/a/2" && !slices.ContainsFunc(all, func(v s3test.Version) bool { return v.Content == "x" }) {
					t.Errorf("%s was deleted for good", key)
				}
			}
			if left := server.Objects()[inTrash+"/b"]; left == "x" { // nothing of this one has gone
				n.wantReason(t, "b", wire.CodeCannotErase, "so nothing was deleted for good")
			}
		})
	}
}

// The service has no time for the request that takes the markers away again. That is no refusal, and as long as they are there,
// nobody can see what is behind them. So it gets the same request again, and all of the thing goes. One list is enough to see
// that nothing was only hidden.
func TestEraseWhereVersionsAreSuspendedWithoutTime(t *testing.T) {
	for _, fault := range []s3test.Fault{s3test.Busy, s3test.Conflict, s3test.Broken, s3test.Lost} {
		t.Run(fmt.Sprint(fault), func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions, w.Denies = s3test.Suspended, []string{"s3:ListBucketVersions"} })
			for i := range 40 {
				server.Put(fmt.Sprintf("%s/a/%d/x", inTrash, i), "x")
			}
			server.Put(inTrash+"/b", "x")
			deletions := 0
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" {
					if deletions++; deletions == 2 || deletions == 5 { // the first two are about one file, to find out what happens
						return fault
					}
				}
				return s3test.None
			})
			server.Requests()
			n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}})
			n.wantGone(t, err, "a", "b")
			if n.gone != 41 || len(server.Versions()) > 0 || deletions != 6 {
				t.Errorf("it said that %d are gone after %d requests, and %v is left", n.gone, deletions, server.Versions())
			}
			if lists := server.Requests()["ListObjectsV2"]; lists > 6 {
				t.Errorf("%d lists for 41 files", lists)
			}
		})
	}

	// Whichever request that is, all goes at last, and nobody reads that a right is missing.
	for _, fault := range []s3test.Fault{s3test.Busy, s3test.Conflict, s3test.OneBusy} {
		for at, hasFailed := 1, true; hasFailed; at++ {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions, w.Denies = s3test.Suspended, []string{"s3:ListBucketVersions"} })
			for i := range 5 {
				server.Put(fmt.Sprintf("%s/a/%d", inTrash, i), "x")
			}
			n := 0
			hasFailed = false
			server.Fail(func(s3test.Request) s3test.Fault {
				if n++; n == at {
					hasFailed = true
					return fault
				}
				return s3test.None
			})
			files, e := New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}}}
			got, err := eraseIn(t.Context(), t, to, server, files, e)
			if err != nil {
				got, err = eraseIn(t.Context(), t, to, server, files, e)
			}
			if got.wantGone(t, err, "a"); len(server.Versions()) > 0 {
				t.Errorf("fault %d at request %d: %v is left", fault, at, server.Versions())
			}
		}
	}
}

// The deletion was given up without an answer. As long as that can still arrive, nobody knows whether the thing is hidden.
func TestEraseAfterADeletionWithoutAnAnswer(t *testing.T) {
	for _, name := range []string{"it has arrived", "it has hidden something newer", "it arrives after the next look", "it never arrives"} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true })
			server.Put("d/a", "old")
			server.Put("d/b", "old")
			h := shelfFor(t, server, "d", wire.Folder)
			h.at = to.id
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" {
					return s3test.Late
				}
				return s3test.None
			})
			if err := h.call(t.Context()); err == nil {
				t.Fatal("the deletion has come to its end")
			}
			server.Fail(nil)
			if name == "it has hidden something newer" {
				server.Put("d/a", "newer")
			}
			server.DeleteVersion("d/b", server.Versions()["d/b"][0].ID) // so this one is gone for certain
			e := queue.Erase{Things: []queue.Erased{h.fromShelf()}}
			if _, err := eraseIn(t.Context(), t, to, server, h.files, e); !errors.Is(err, queue.ErrAtWork) || !strings.Contains(err.Error(), "waits for about two minutes") {
				t.Fatalf("got %v, want ErrAtWork", err)
			}
			ask := e
			ask.Ask = true
			if n, _ := eraseIn(t.Context(), t, to, server, h.files, ask); len(n.ended) > 0 && n.ended["d"] == nil {
				t.Error("it said that all is gone")
			}
			s := bucketFor(t, server)
			switch name {
			case "it never arrives":
				later(h.files, s3test.Start(t))
			case "it arrives after the next look":
				later(h.files, s3test.Start(t))
				s = afterEachLook{s, func() { server.Deliver() }}
			default:
				later(h.files, server)
			}
			n, err := eraseWith(t.Context(), t, to, s, h.files, e)
			if name == "it has hidden something newer" {
				n.wantStays(t, "d", wire.CodeChanged)
				h.mustComeBack()
				wantVisible(t, server, "d/a", "newer")
				return
			}
			n.wantGone(t, err, "d")
			if left := server.Versions()["d/a"]; name == "it never arrives" {
				wantVisible(t, server, "d/a", "old") // so it is not in the trash any more, and the other one is gone
			} else if len(left) > 0 {
				t.Errorf("%+v is left", left)
			}
		})
	}
}

// Somebody deletes the marker with which a page of the list has ended. Then the next page does not have what is below it.
func TestEraseWithAHoleInTheList(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.Page = s3test.Enabled, 1 })
	server.Put("d/a", "a")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.Delete("d/a")
	n := 0
	server.Fail(func(r s3test.Request) s3test.Fault {
		if n++; r.Operation == "ListObjectVersions" && n == 2 {
			server.DeleteVersion("d/a", server.Versions()["d/a"][0].ID)
		}
		return s3test.None
	})
	news, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{h.fromShelf()}})
	news.wantGone(t, err, "d")
	wantVersions(t, server, nil)
}

// With such an option, nothing in the bucket is changed, and the user reads which one it is.
func TestEraseWithAnOptionInTheWay(t *testing.T) {
	to, server := objectStore(t, map[string]string{"versions": "true"})
	server.Put(inTrash+"/a", "x")
	n := &news{}
	e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "1", Name: "a"}}}
	err := New(runtime).Erase(t.Context(), e, n.erasing(t))
	if wire.CodeOf(err) != wire.CodeCannotErase || !strings.Contains(err.Error(), "this connection has the option versions on") || len(server.Objects()) != 1 {
		t.Errorf("got %v, and %d objects are left", err, len(server.Objects()))
	}

	// The engine before this one can have asked for something, and that says nothing about it. So whoever asks has to wait.
	files := New(runtime)
	e.Ask = true
	if err := files.Erase(t.Context(), e, n.erasing(t)); !errors.Is(err, queue.ErrAtWork) {
		t.Errorf("got %v, want ErrAtWork", err)
	}
	later(files, server)
	if err := files.Erase(t.Context(), e, n.erasing(t)); wire.CodeOf(err) != wire.CodeCannotErase {
		t.Errorf("got %v", err)
	}

	// The time begins with an answer of the server, and the option is none.
	to, f := storeWithFront(t, map[string]string{"versions": "true"})
	files, e.Folder = New(runtime), to.at(inTrash)
	f.answering(func(http.ResponseWriter, *http.Request) bool { panic(http.ErrAbortHandler) })
	for range 2 {
		wantCode(t, files.Erase(t.Context(), e, n.erasing(t)), wire.CodeRemoteUnreachable)
		later(files, f.server)
	}
	f.answering(func(w http.ResponseWriter, _ *http.Request) bool {
		say(w, http.StatusForbidden, "InvalidAccessKeyId")
		return true
	})
	wantCode(t, files.Erase(t.Context(), e, n.erasing(t)), wire.CodeRemoteAuthFailed)
	later(files, f.server)
	f.answering(nil)
	if err := files.Erase(t.Context(), e, n.erasing(t)); !errors.Is(err, queue.ErrAtWork) {
		t.Errorf("right after the first answer: %v", err)
	}
}

// lockedOne is a bucket in which every version is locked.
type lockedOne struct {
	versioned
	until time.Time
}

func (l lockedOne) lockedUntil(context.Context, stored) (time.Time, error) { return l.until, nil }

// Some services do not say that they have refused something because of a right, or because of a lock.
func TestReasonOfALock(t *testing.T) {
	v, until := stored{key: "d/a", version: "1"}, time.Now().AddDate(1, 0, 0)
	x := &storeErasing{s: lockedOne{bucketFor(t, s3test.Start(t)), until}, refused: map[string]error{versionID(v): &smithy.GenericAPIError{Code: "InvalidRequest"}}}
	err := x.reason(t.Context(), &storeThing{Erased: queue.Erased{Name: "d"}, key: "d", there: 1, first: v})
	if want := `"d/a" is locked by the bucket until ` + until.Format("2 January 2006"); wire.CodeOf(err) != wire.CodeCannotErase || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want %s", err, want)
	}
}

// What the bucket has locked stays, with its marker, and everything else goes.
func TestEraseWhatIsLocked(t *testing.T) {
	until := time.Now().AddDate(1, 0, 0)
	date := until.Format("2 January 2006")
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for _, key := range []string{"docs/d/a", "docs/d/b", inTrash + "/copied/a", inTrash + "/copied/b"} {
		server.Put(key, "old")
		server.Put(key, "x")
	}
	server.Change("docs/d/a", func(v *s3test.Version) { v.LockedUntil = until })
	server.Change(inTrash+"/copied/a", func(v *s3test.Version) { v.LockedUntil = until })
	h := shelfFor(t, server, "docs/d", wire.Folder)
	h.mustDelete()
	e := queue.Erase{Things: []queue.Erased{h.fromShelf(), {ID: "2", Name: "copied"}}}
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
	if err != nil {
		t.Error(err)
	}
	for _, name := range []string{"d", "copied"} {
		n.wantStays(t, name, wire.CodeCannotErase)
		if want := fmt.Sprintf(`"%s/a" is locked by the bucket until %s, so it stays`, name, date); !strings.Contains(fmt.Sprint(n.ended[name]), want) || !n.parts[name] {
			t.Errorf("got %v, want %s; partly: %t", n.ended[name], want, n.parts[name])
		}
	}
	left := ""
	for _, key := range []string{"docs/d/a", "docs/d/b", inTrash + "/copied/a", inTrash + "/copied/b"} {
		for _, v := range server.Versions()[key] {
			left += fmt.Sprintf("%s%q", map[bool]string{true: "marker"}[v.IsMarker], v.Content)
		}
		left += ";"
	}
	if want := `marker"""x";;"x";;`; left != want {
		t.Errorf("got %s, want %s", left, want)
	}
	// It can still be put back.
	h.mustComeBack()
	wantVisible(t, server, "docs/d/a", "x", inTrash+"/copied/a", "x")

	// Without the right to ask for the time, and without any right to delete.
	server.Put("docs/e", "x")
	h = shelfFor(t, server, "docs/e", wire.File)
	h.mustDelete()
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:DeleteObjectVersion", "s3:GetObjectRetention"} })
	before := server.Versions()
	n, _ = eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{h.fromShelf()}})
	n.wantStays(t, "e", wire.CodeRemoteDenied)
	if n.parts["e"] {
		t.Error("it said that a part is gone")
	}
	wantVersions(t, server, before)
}

// One version of a file is locked, and the service has no time for another one. That is no refusal of the second one.
func TestEraseBesideWhatIsLocked(t *testing.T) {
	to, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	key := inTrash + "/copied"
	f.server.Put(key, "locked")
	f.server.Change(key, func(v *s3test.Version) { v.LockedUntil = time.Now().AddDate(1, 0, 0) })
	id := f.server.Put(key, "x").ID
	isFirst := true
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") || !isFirst {
			return false
		}
		isFirst = false
		body, _ := io.ReadAll(r.Body)
		one := "<Object><Key>" + key + "</Key><VersionId>" + id + "</VersionId></Object>"
		if !strings.Contains(string(body), one) {
			t.Errorf("got %s", body)
		}
		r.Body, r.Header = io.NopCloser(strings.NewReader(strings.Replace(string(body), one, "", 1))), http.Header{}
		out := httptest.NewRecorder()
		f.server.ServeHTTP(out, r)
		_, _ = io.WriteString(w, strings.Replace(out.Body.String(), "</DeleteResult>", "<Error><Key>"+key+"</Key><VersionId>"+id+"</VersionId><Code>SlowDown</Code></Error></DeleteResult>", 1))
		return true
	})
	s := bucketFor(t, f.server).(*bucket)
	s.s3.Client = s3.New(s.s3.Client.Options(), func(o *s3.Options) { o.BaseEndpoint = &f.url })
	n, err := eraseWith(t.Context(), t, to, s, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "copied"}}})
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "copied", wire.CodeCannotErase)
	if left := f.server.Versions()[key]; isFirst || len(left) != 1 || left[0].Content != "locked" {
		t.Errorf("got the versions %+v", left)
	}
}

// A locked file is beside one with which the service has trouble each time. That does not keep back why the first one stays.
func TestEraseBesideTrouble(t *testing.T) {
	to, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for _, name := range []string{"locked", "broken"} {
		f.server.Put(inTrash+"/"+name, "x")
	}
	f.server.Change(inTrash+"/locked", func(v *s3test.Version) { v.LockedUntil = time.Now().AddDate(1, 0, 0) })
	id := f.server.Versions()[inTrash+"/broken"][0].ID
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if !about(r, "delete") {
			return false
		}
		body, _ := io.ReadAll(r.Body)
		one := "<Object><Key>" + inTrash + "/broken</Key><VersionId>" + id + "</VersionId></Object>"
		answer := "<DeleteResult></DeleteResult>"
		if rest := strings.Replace(string(body), one, "", 1); strings.Contains(rest, "<Object>") {
			r.Body, r.Header = io.NopCloser(strings.NewReader(rest)), http.Header{}
			out := httptest.NewRecorder()
			f.server.ServeHTTP(out, r)
			answer = out.Body.String()
		}
		_, _ = io.WriteString(w, strings.Replace(answer, "</DeleteResult>", "<Error><Key>"+inTrash+"/broken</Key><VersionId>"+id+"</VersionId><Code>InternalError</Code></Error></DeleteResult>", 1))
		return true
	})
	s := bucketFor(t, f.server).(*bucket)
	s.s3.Client = s3.New(s.s3.Client.Options(), func(o *s3.Options) { o.BaseEndpoint = &f.url })
	n, err := eraseWith(t.Context(), t, to, s, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "locked"}, {ID: "2", Name: "broken"}}})
	wantCode(t, err, wire.CodeRemoteUnreachable)
	n.wantStays(t, "locked", wire.CodeCannotErase)
	if _, isOver := n.ended["broken"]; isOver || len(n.ended) != 1 {
		t.Errorf("got the ends %v", n.ended)
	}
}

// The same with a request for each version: a refusal counts for a name only if every version of it has an answer.
func TestRefusalsOfOneByOne(t *testing.T) {
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions, w.RefusesMany = s3test.Enabled, true })
	all := []stored{}
	for _, key := range []string{"a", "b", "b"} {
		v := server.Put(key, "x")
		server.Change(key, func(v *s3test.Version) { v.LockedUntil = time.Now().AddDate(1, 0, 0) })
		all = append(all, stored{key: key, version: v.ID})
	}
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.HTTP.URL.Query().Get("versionId") == all[2].version {
			return s3test.Busy
		}
		return s3test.None
	})
	_, refused, err := bucketFor(t, server).remove(t.Context(), all)
	if outcomeOf(err) != isBusy || refused["a"] == nil || len(refused) != 1 {
		t.Errorf("got the refusals %v, %v", refused, err)
	}
}

// Only what is right below the marker of an entry goes, and every name shows what it has shown before.
func TestEraseWhatIsHidden(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for _, key := range []string{"d/twice", "d/newer", "d/back", "d/marked", "d/ruled"} {
		server.Put(key, "0")
		server.Put(key, "1")
	}
	first := shelfFor(t, server, "d", wire.Folder)
	first.mustDelete()
	server.Put("d/twice", "2")
	second := shelfFor(t, server, "d/twice", wire.File)
	second.mustDelete()
	server.Put("d/newer", "3")
	server.DeleteVersion("d/back", server.Versions()["d/back"][0].ID) // another program has brought it back
	server.Delete("d/marked")
	server.DeleteVersion("d/ruled", server.Versions()["d/ruled"][1].ID) // by a rule of the bucket, and "0" is still there
	before := server.Objects()

	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
	n.wantGone(t, err, "d")
	if got := server.Objects(); !maps.Equal(got, before) {
		t.Errorf("now %q can be seen, and before it was %q", got, before)
	}
	left := map[string]string{}
	for key, all := range server.Versions() {
		for _, v := range all {
			left[key] += map[bool]string{true: "-"}[v.IsMarker] + v.Content
		}
	}
	if want := map[string]string{"d/twice": "-2", "d/newer": "3", "d/back": "10", "d/marked": "-"}; !maps.Equal(left, want) {
		t.Errorf("got %q, want %q", left, want)
	}
	second.mustComeBack()
	wantVisible(t, server, "d/twice", "2", "d/newer", "3", "d/back", "1")
}

// Another program has brought all of it back.
func TestEraseWhatIsThereAgain(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.NoFolderVersions = s3test.Enabled, true })
	server.Put("d/", "")
	server.Put("d/a", "1")
	server.Put("empty/", "")
	h, empty := shelfFor(t, server, "d", wire.Folder), shelfFor(t, server, "empty", wire.Folder)
	h.mustDelete()
	empty.mustDelete()
	server.DeleteVersion("d/a", server.Versions()["d/a"][0].ID)
	files := New(runtime)
	files.hasAnswered(to.id)
	later(files, server)
	for _, isAsked := range []bool{true, false} {
		n, err := eraseIn(t.Context(), t, to, server, files, queue.Erase{Ask: isAsked, Things: []queue.Erased{h.fromShelf(), empty.fromShelf()}})
		if err != nil || n.ended["empty"] != nil || len(n.ended) != map[bool]int{true: 1, false: 2}[isAsked] {
			t.Errorf("got %v and %v", err, n.ended)
		}
		if !isAsked {
			n.wantStays(t, "d", wire.CodePathNotFound)
		}
	}
	wantVisible(t, server, "d/a", "1")
}

// Another program has brought it back, and then it was deleted once more. What the second entry has stays.
func TestEraseTheFirstOfTwoDeletions(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("a", "x")
	first, second := shelfFor(t, server, "a", wire.File), shelfFor(t, server, "a", wire.File)
	first.mustDelete()
	server.DeleteVersion("a", server.Versions()["a"][0].ID)
	second.mustDelete()
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "a", wire.CodePathNotFound)
	second.mustComeBack()
	wantVisible(t, server, "a", "x")

	// The first deletion could not hide all of it, or the bucket did not keep versions any more, and the second one has the rest.
	for name, stops := range map[string]func(w *s3test.Switches){
		"protected": func(w *s3test.Switches) { w.Protected = []string{"d/b"} }, "suspended": func(w *s3test.Switches) { w.Versions = s3test.Suspended },
	} {
		server := keeping(t)
		for i := range 1001 {
			server.Put(fmt.Sprintf("d/a%04d", i), "x")
		}
		server.Put("d/b", "b")
		first, second := shelfFor(t, server, "d", wire.Folder), shelfFor(t, server, "d", wire.Folder)
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "DeleteObjects" {
				server.Set(stops)
			}
			return s3test.None
		})
		if err := first.call(t.Context()); err == nil {
			t.Fatalf("%s: the first deletion has come to its end", name)
		}
		server.Fail(nil)
		server.Set(func(w *s3test.Switches) { w.Versions, w.Protected = s3test.Enabled, nil })
		second.mustDelete()
		n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
		n.wantGone(t, err, "d")
		second.mustComeBack()
		if got := server.Objects()["d/b"]; got != "b" {
			t.Errorf("%s: d/b has %q", name, got)
		}
	}
}

// A version without an id of its own can be another file by now, unless the bucket keeps versions.
func TestEraseVersionsWithoutAnID(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Put("a", "from before the time of the versions")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("b", "1")
	a, b := shelfFor(t, server, "a", wire.File), shelfFor(t, server, "b", wire.File)
	a.mustDelete()
	b.mustDelete()
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
	e := queue.Erase{Things: []queue.Erased{a.fromShelf(), b.fromShelf()}}
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
	if err != nil || n.ended["b"] != nil {
		t.Errorf("got %v and %v", err, n.ended)
	}
	n.wantStays(t, "a", wire.CodeCannotErase)
	if got := server.Versions(); len(got) != 1 || len(got["a"]) != 2 {
		t.Errorf("got %v", got)
	}
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	n, err = eraseIn(t.Context(), t, to, server, New(runtime), e)
	n.wantGone(t, err, "a", "b")
	if got := server.Versions(); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

// The list is from a time without versions. Right after it somebody writes a new file, which gets the same id, and then the
// bucket keeps versions again.
func TestEraseAfterVersionsWereSwitchedOnAgain(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Put("a", "from before the time of the versions")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	a := shelfFor(t, server, "a", wire.File)
	a.mustDelete()
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
	isNew := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetBucketVersioning" && !isNew {
			isNew = true
			server.Put("a", "new")
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
		}
		return s3test.None
	})
	if _, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{a.fromShelf()}}); err != nil {
		t.Error(err)
	}
	if !isNew {
		t.Error("nobody has asked whether the bucket keeps versions")
	}
	wantVisible(t, server, "a", "new")
}

// The service refuses, has no time, or says the same for ever.
func TestEraseWithoutAnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		fault s3test.Fault
		code  wire.Code
	}{"busy": {s3test.Busy, wire.CodeRemoteUnreachable}, "conflict": {s3test.Conflict, wire.CodeRemoteError}, "nothing happens": {s3test.None, wire.CodeRemoteError}} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			server.Put(inTrash+"/a", "x")
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" {
					if c.fault == s3test.None {
						server.Put(inTrash+"/a", "again")
					}
					return c.fault
				}
				return s3test.None
			})
			_, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}}})
			if wire.CodeOf(err) != c.code {
				t.Errorf("got %v, want %s", err, c.code)
			}
			if n := server.Requests()["DeleteObjects"]; n != eraseRounds+1 && n != eraseRounds {
				t.Errorf("%d deletions were sent", n)
			}
		})
	}
}

// After an interruption at each point, a question and another call end what was begun.
func TestEraseInAStoreAfterEachFault(t *testing.T) {
	for name, fault := range map[string]s3test.Fault{"busy": s3test.Busy, "one busy": s3test.OneBusy, "lost": s3test.Lost, "denied": s3test.Denied, "broken": s3test.Broken, "late": s3test.Late, "hollow": s3test.Hollow, "killed": s3test.Hangs} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, _ := objectStore(t, nil) // only for the paths
			for n := 1; ; n++ {
				server := keeping(t, func(w *s3test.Switches) { w.Page = 3 })
				for _, key := range []string{"docs/d/a", "docs/d/b", inTrash + "/copied/a", inTrash + "/copied/b"} {
					server.Put(key, "0")
					server.Delete(key)
					server.Put(key, "1")
					server.Put(key, "2")
				}
				server.Put("docs/other", "x")
				h := shelfFor(t, server, "docs/d", wire.Folder)
				h.mustDelete()
				server.Put("docs/d/b", "new")
				things := []queue.Erased{h.fromShelf(), {ID: "2", Name: "copied"}}
				number := atomic.Int64{}
				isAsked, files := false, New(runtime)
				for try := 0; len(things) > 0; try++ {
					if try == 12 {
						t.Fatalf("with an interruption of request %d it never ends", n)
					}
					ctx, cancel := context.WithCancel(t.Context())
					server.Fail(func(s3test.Request) s3test.Fault {
						if number.Add(1) != int64(n) {
							return s3test.None
						}
						if fault == s3test.Hangs {
							cancel()
						}
						return fault
					})
					news, err := eraseIn(ctx, t, to, server, files, queue.Erase{Things: things, Ask: isAsked})
					if ctx.Err() != nil {
						files = New(runtime)
					}
					cancel()
					rest := []queue.Erased{}
					for _, thing := range things {
						if why, isOver := news.ended[thing.Name]; !isOver || why != nil {
							rest = append(rest, thing)
						}
					}
					things, isAsked = rest, err != nil && (!isAsked || errors.Is(err, queue.ErrAtWork))
					if errors.Is(err, queue.ErrAtWork) {
						later(files, server)
					}
				}
				server.Fail(nil)
				wantVisible(t, server, "docs/d/b", "new", "docs/other", "x")
				server.Deliver()
				wantVisible(t, server, "docs/d/b", "new", "docs/other", "x")
				for key, all := range server.Versions() {
					text := ""
					for _, v := range all {
						text += v.Content + ","
					}
					// What was deleted before stays hidden. Only the folder of the operation is empty.
					if want := map[string]string{"docs/d/a": ",0,", "docs/d/b": "new,,0,", "docs/other": "x,"}[key]; text != want {
						t.Errorf("request %d: %s has %q, want %q", n, key, text, want)
					}
				}
				if t.Failed() {
					return
				}
				if number.Load() < int64(n) {
					if n < 6 {
						t.Errorf("only %d requests were interrupted", n)
					}
					return
				}
			}
		})
	}
}

// Without the parts that the queue has, nothing goes, and a question does not say that a thing is gone.
func TestEraseWithoutTheParts(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	thing, fails := h.fromShelf(), errors.New("the disk is broken")
	thing.Hidden.Known = func(int) ([]queue.Object, error) { return nil, fails }
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{thing}})
	if err != nil || !errors.Is(n.ended["a"], fails) {
		t.Errorf("got %v and %v", err, n.ended)
	}
	n, err = eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{thing}, Ask: true})
	if !errors.Is(err, fails) || len(n.ended) > 0 {
		t.Errorf("got %v and %v", err, n.ended)
	}
	h.mustComeBack()
}

// The same through Relocate and Erase, with a path that is not the key.
func TestVersionsThroughFiles(t *testing.T) {
	server := keeping(t)
	files, id := New(runtime), connect(t, "s3", "", server.Options())
	at := func(path string) wire.Location {
		return wire.Location{Connection: id, Path: s3test.Bucket + "/" + path}
	}
	server.Put("d/a", "old")
	server.Put("d/a", "a")
	server.Put("d/b", "b")
	var parts [][]queue.Object
	on := queue.Relocating{
		Counted: func(queue.Counted) error { return nil },
		Known: func(part int) ([]queue.Object, error) {
			if part < len(parts) {
				return parts[part], nil
			}
			return nil, nil
		},
		Save:  func(_ int, list []queue.Object) error { parts = [][]queue.Object{list}; return nil },
		Moved: func(wire.ObjectProgress) {},
		Warn:  func(text string) { t.Errorf("got the warning %q", text) },
	}
	r := queue.Relocation{ID: "entry1", Connection: id, Way: wire.WayVersions, From: at("d").Path, Phase: queue.PhaseRemove}
	if err := files.Relocate(t.Context(), r, on); err != nil {
		t.Fatal(err)
	}
	wantVisible(t, server)
	r.ID, r.From, r.To = "back1", "", at("d").Path
	if err := files.Relocate(t.Context(), r, on); err != nil {
		t.Fatal(err)
	}
	wantVisible(t, server, "d/a", "a", "d/b", "b")
	r.ID, r.From, r.To = "entry2", at("d").Path, ""
	if err := files.Relocate(t.Context(), r, on); err != nil {
		t.Fatal(err)
	}
	server.Put(inTrash+"/copied", "x")
	n := &news{}
	err := files.Erase(t.Context(), queue.Erase{Folder: at(inTrash), Operation: operation, Things: []queue.Erased{
		{ID: "entry2", Name: "d", Kind: wire.Folder, Hidden: &queue.Hidden{Path: at("d").Path, Known: on.Known}}, {ID: "entry3", Name: "copied", Kind: wire.File, Size: sizeOf("x")},
	}}, n.erasing(t))
	n.wantGone(t, err, "d", "copied")
	for key, all := range server.Versions() {
		if strings.HasPrefix(key, "d/") || strings.HasPrefix(key, "docs/") {
			t.Errorf("%s still has %d versions and markers", key, len(all))
		}
	}
}

// A request without an answer can still arrive. If somebody put the thing back before that, its version would go for good.
func TestEraseWaitsForALateDeletion(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("a", "x")
	h, files := shelfFor(t, server, "a", wire.File), New(runtime)
	h.mustDelete()
	things := []queue.Erased{h.fromShelf()}
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			return s3test.Late
		}
		return s3test.None
	})
	if n, err := eraseIn(t.Context(), t, to, server, files, queue.Erase{Things: things}); err == nil || len(n.ended) > 0 {
		t.Fatalf("got %v and %v", err, n.ended)
	}
	for _, things := range [][]queue.Erased{things, nil} {
		if n, err := eraseIn(t.Context(), t, to, server, files, queue.Erase{Things: things, Ask: true}); !errors.Is(err, queue.ErrAtWork) || len(n.ended) > 0 {
			t.Errorf("got %v and %v, want ErrAtWork", err, n.ended)
		}
	}
	later(files, server) // it has arrived, but the marker was not in it
	n, err := eraseIn(t.Context(), t, to, server, files, queue.Erase{Things: things, Ask: true})
	if err != nil || len(n.ended) > 0 {
		t.Errorf("got %v and %v", err, n.ended)
	}
	server.Fail(nil)
	n, err = eraseIn(t.Context(), t, to, server, files, queue.Erase{Things: things})
	n.wantGone(t, err, "a")
	if n := len(server.Versions()); n != 0 {
		t.Errorf("%d keys are left", n)
	}
}

// The service answers a question with an error and not with a list. That says nothing about the last request, so whoever asks has
// to wait all the same, and from the first answer on. An engine that has ended meanwhile knows nothing of the request.
func TestEraseWaitsBehindAnError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status     int // 0 if there is no answer
		code       string
		now, after wire.Code // of the answer to a question, while the request can arrive and later, if there is one then
	}{
		{403, "AccessDenied", wire.CodeRemoteTimeout, wire.CodeCannotErase},
		{500, "InternalError", wire.CodeRemoteTimeout, wire.CodeRemoteError},
		{503, "SlowDown", wire.CodeRemoteTimeout, wire.CodeRemoteUnreachable},
		{403, "InvalidAccessKeyId", wire.CodeRemoteAuthFailed, ""},
		{0, "no answer", wire.CodeRemoteUnreachable, ""},
	} {
		for _, isNew := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d %s, new engine %t", c.status, c.code, isNew), func(t *testing.T) {
				t.Parallel()
				to, f := storeWithFront(t, nil)
				f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
				f.server.Put("a", "x")
				h, files := shelfFor(t, f.server, "a", wire.File), New(runtime)
				h.mustDelete()
				erase := func(isQuestion bool, things ...queue.Erased) error {
					t.Helper()
					n := &news{}
					err := files.Erase(t.Context(), queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: things, Ask: isQuestion}, n.erasing(t))
					wantReadable(t, err)
					if len(n.ended) > 0 && isQuestion {
						t.Errorf("a question has said %v", n.ended)
					}
					return err
				}
				f.server.Fail(func(r s3test.Request) s3test.Fault {
					if r.Operation == "DeleteObjects" {
						return s3test.Late
					}
					return s3test.None
				})
				if err := erase(false, h.fromShelf()); err == nil {
					t.Fatal("the answer is not lost")
				}
				if isNew { // which does not know the region of the bucket either, so another question comes first
					files, to = New(runtime), connectAgain(t, to, f.server, map[string]string{"endpoint": f.url})
				}
				f.answering(func(w http.ResponseWriter, _ *http.Request) bool {
					if c.status == 0 {
						panic(http.ErrAbortHandler)
					}
					say(w, c.status, c.code)
					return true
				})
				for _, things := range [][]queue.Erased{{h.fromShelf()}, nil} {
					err := erase(true, things...)
					if wantCode(t, err, c.now); errors.Is(err, queue.ErrAtWork) != (c.now == wire.CodeRemoteTimeout) {
						t.Errorf("about %d things: %v", len(things), err)
					}
				}
				if c.after == "" { // nobody waits yet, so the time has not begun
					later(files, f.server)
					f.answering(nil)
					if err := erase(true, h.fromShelf()); !errors.Is(err, queue.ErrAtWork) {
						t.Errorf("right after the first answer: %v", err)
					}
				}
				later(files, f.server)
				if err := erase(true, h.fromShelf()); c.after != "" {
					wantCode(t, err, c.after)
				} else if err != nil {
					t.Errorf("after the wait: %v", err)
				}
				f.answering(nil)
				f.server.Fail(nil)
				if err := erase(true); err != nil {
					t.Errorf("a question at the end: %v", err)
				}
			})
		}
	}
}

// rclone's own S3 server is a second opinion: it was not made for these tests, and knows fewer requests.
func TestEraseOnTheServerOfRclone(t *testing.T) {
	to := s3Bucket(t, nil, nil)
	for _, path := range []string{"docs/a.txt", inTrash + "/a.txt", inTrash + "/a.txt2", inTrash + "/folder/a b+c%20", inTrash + "/folder/d/ü", inTrash + "/folder2/x"} {
		to.write(path, "content")
	}
	n := &news{}
	err := New(runtime).Erase(t.Context(), to.things(t, "a.txt", "folder"), n.erasing(t))
	n.wantGone(t, err, "a.txt", "folder")
	for path, isKept := range map[string]bool{"docs/a.txt": true, inTrash + "/a.txt": false, inTrash + "/a.txt2": true, inTrash + "/folder/a b+c%20": false, inTrash + "/folder/d/ü": false, inTrash + "/folder2/x": true} {
		if to.isThere(path) != isKept {
			t.Errorf("%s is there: %t", path, !isKept)
		}
	}
}

// Somebody has deleted the file right before the request, so his marker is between the two. Perhaps another entry has that, and
// nothing goes.
func TestEraseFromBehindTwoMarkers(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true })
	server.Put("a", "x")
	first, second := shelfFor(t, server, "a", wire.File), shelfFor(t, server, "a", wire.File)
	isSent := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if isSent {
			return s3test.Denied
		}
		if isSent = r.Operation == "DeleteObjects"; isSent {
			server.Fail(nil)
			second.mustDelete()
			server.Fail(func(s3test.Request) s3test.Fault { return s3test.Denied })
		}
		return s3test.None
	})
	if err := first.call(t.Context()); err == nil {
		t.Fatal("the deletion has come to its end")
	}
	server.Fail(nil)
	before := server.Versions()
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "a", wire.CodeChanged, "put it back, and then delete it again")
	if n.parts["a"] {
		t.Error("a part is gone")
	}
	wantVersions(t, server, before)
	second.mustComeBack()
	wantVisible(t, server, "a", "x")
}

// Somebody has written the file anew right before the request, and the deletion was given up before it saw that. Nobody knows of
// the newer one before the entry is put back.
func TestEraseLeavesSomethingNewerBehindTheMarker(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true })
	server.Put("d/a", "older")
	server.Put("d/a", "old")
	server.Put("d/b", "b")
	h := shelfFor(t, server, "d", wire.Folder)
	isSent := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if isSent {
			return s3test.Denied
		}
		if isSent = r.Operation == "DeleteObjects"; isSent {
			server.Put("d/a", "newer")
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil {
		t.Fatal("the deletion has come to its end")
	}
	server.Fail(nil)
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{h.fromShelf()}})
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "d", wire.CodeChanged, "put it back, and then delete it again")
	if n := len(server.Versions()["d/a"]); n != 4 || len(server.Versions()["d/b"]) > 0 {
		t.Errorf("%v is left", server.Versions())
	}
	h.mustComeBack()
	wantVisible(t, server, "d/a", "newer")
}

// The deletion was given up before it saw a list, and an erase does not get everything at once. What is left after our version has
// gone is older, and the user has read of it. So it goes too.
func TestEraseEarlierVersionsAfterTheOneThatWasDeleted(t *testing.T) {
	for _, isSilent := range []bool{false, true} { // whether the answer names the marker
		to, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) {
			w.Versions, w.IgnoresDeleted, w.RefusesMany, w.SilentMarkers = s3test.Enabled, true, true, isSilent
		})
		older := server.Put("a", "older").ID
		server.Put("a", "old")
		h, isSent := shelfFor(t, server, "a", wire.File), false
		server.Fail(func(r s3test.Request) s3test.Fault {
			if isSent {
				return s3test.Denied
			}
			isSent = r.Operation == "DeleteObject"
			return s3test.None
		})
		if err := h.call(t.Context()); err == nil {
			t.Fatal("the deletion has come to its end")
		}
		var isBusy atomic.Bool
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "DeleteObject" && r.HTTP.URL.Query().Get("versionId") == older && !isBusy.Swap(true) {
				return s3test.Busy
			}
			return s3test.None
		})
		h.runsForLong()
		n, err := eraseIn(t.Context(), t, to, server, h.files, queue.Erase{Things: []queue.Erased{h.fromShelf()}})
		n.wantGone(t, err, "a")
		if wantVersions(t, server, nil); !isBusy.Load() {
			t.Error("nothing went wrong")
		}
	}
}

// The server knew DeleteObjects in the try-out, and refuses a larger one. From then on nobody knows whether it looks at the
// ETag, so the last request can have hidden something newer.
func TestEraseAfterTheLargeRequestsHaveEnded(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeletedAlone, w.MostDeleted = s3test.Enabled, true, 5 })
	for i := range 6 {
		server.Put(fmt.Sprint("d/", i), "old")
	}
	h := shelfFor(t, server, "d", wire.Folder).triedOut(false)
	h.at = to.id
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObject" && r.Key != "d/0" { // which is the first one
			return s3test.Late
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil {
		t.Fatal("the deletion has come to its end")
	}
	server.Fail(nil)
	for i := range 6 {
		if i == 0 {
			server.DeleteVersion("d/0", server.Versions()["d/0"][0].ID)
		} else {
			server.Put(fmt.Sprint("d/", i), "newer")
		}
	}
	e := queue.Erase{Things: []queue.Erased{h.fromShelf()}}
	if _, err := eraseWith(t.Context(), t, to, h.s, h.files, e); !errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v, want ErrAtWork", err)
	}
	later(h.files, server)
	n, err := eraseWith(t.Context(), t, to, h.s, h.files, e)
	if err != nil {
		t.Error(err)
	}
	n.wantReason(t, "d", wire.CodeChanged, "put it back, and then delete it again")
	h.mustComeBack()
	for key, content := range server.Objects() {
		if want := map[bool]string{true: "old", false: "newer"}[key == "d/0"]; content != want {
			t.Errorf("%s has %q, want %q", key, content, want)
		}
	}
}

// The list of the copies is in memory too, and nobody knows before it how long it is.
func TestEraseManyCopies(t *testing.T) {
	most := mostObjects
	defer func() { mostObjects = most }()
	mostObjects = 5
	for _, isBlind := range []bool{false, true} {
		to, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.NoVersions, w.Protected = isBlind, []string{inTrash + "/d1/"} })
		e, names := queue.Erase{}, []string{}
		for i := range 5 {
			name := fmt.Sprint("d", i)
			for n := range 4 {
				server.Put(fmt.Sprint(inTrash, "/", name, "/", n), "x")
			}
			names = append(names, name)
			e.Things = append(e.Things, queue.Erased{ID: name, Name: name, Kind: wire.Folder})
		}
		n, err := eraseWith(t.Context(), t, to, smallRequests{bucketFor(t, server), t}, New(runtime), e)
		if err != nil || len(n.ended) != 5 || n.gone != 16 {
			t.Errorf("got %v and %v, and %d files are gone", err, n.ended, n.gone)
		}
		n.wantStays(t, "d1", wire.CodeRemoteDenied)
		if left := server.Objects(); len(left) != 4 {
			t.Errorf("%v is left", left)
		}
		server.Set(func(w *s3test.Switches) { w.Protected = nil })
		n, err = eraseWith(t.Context(), t, to, smallRequests{bucketFor(t, server), t}, New(runtime), e)
		n.wantGone(t, err, names...)
	}
}

// smallRequests is a bucket that gets no more than mostObjects at once.
type smallRequests struct {
	versioned
	t testing.TB
}

func (b smallRequests) remove(ctx context.Context, all []stored) (map[string]string, map[string]error, error) {
	if len(all) > mostObjects {
		b.t.Errorf("%d objects are in memory", len(all))
	}
	return b.versioned.remove(ctx, all)
}

// The lists of all things of a call are in memory. So the next ones are only read when there is room for them.
func TestEraseLargeThingsOneAfterTheOther(t *testing.T) {
	most := mostObjects
	defer func() { mostObjects = most }()
	mostObjects = 5
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	e := queue.Erase{}
	names := []string{}
	left := func(name string) int {
		n := 0
		for key := range server.Versions() {
			if strings.HasPrefix(key, name+"/") {
				n++
			}
		}
		return n
	}
	for i := range 5 {
		name := fmt.Sprint("d", i)
		for n := range 2 {
			server.Put(fmt.Sprint(name, "/", n), "x")
		}
		h := shelfFor(t, server, name, wire.Folder)
		h.mustDelete()
		thing := h.fromShelf()
		known := thing.Hidden.Known
		thing.Hidden.Known = func(part int) ([]queue.Object, error) {
			rows := 0
			for _, before := range names[:i] {
				rows += left(before)
			}
			if part == 0 && rows+2 > mostObjects+1 { // the one that has no room beside the others is there while they go
				t.Errorf("%s is read beside %d others", name, rows)
			}
			return known(part)
		}
		names = append(names, name)
		e.Things = append(e.Things, thing)
	}
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
	n.wantGone(t, err, names...)
	if n.gone != 10 {
		t.Errorf("%d files are gone, want 10", n.gone)
	}
	wantVersions(t, server, nil)
}
