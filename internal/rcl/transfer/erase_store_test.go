package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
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

// bucketBehind is bucketFor with a front before the server.
func bucketBehind(t testing.TB, f *front) versioned {
	s := bucketFor(t, f.server).(*bucket)
	s.s3.Client = s3.New(s.s3.Client.Options(), func(o *s3.Options) { o.BaseEndpoint = &f.url })
	return s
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

// A deletion has only hidden a thing, and nobody may take the marker away. No list shows that afterwards, so the queue has to say
// it to the next call, which must not take an empty list for a proof.
func TestEraseWhatAnEarlierCallHasHidden(t *testing.T) {
	for _, c := range []struct {
		thing queue.Erased
		keys  []string
	}{
		{queue.Erased{ID: "1", Name: "a.txt", Kind: wire.File, Size: sizeOf("x")}, []string{"/a.txt"}},
		{queue.Erased{ID: "1", Name: "a", Kind: wire.Folder}, []string{"/a/1", "/a/2"}},
	} {
		t.Run(c.thing.Name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			denied := []string{"s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:DeleteObjectVersion"}
			server.Set(func(w *s3test.Switches) { w.Versions, w.Denies = s3test.Enabled, denied })
			for _, key := range c.keys {
				server.Put(inTrash+key, "x")
			}
			e := queue.Erase{Things: []queue.Erased{c.thing}}
			erase := func(why string) {
				t.Helper()
				n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
				if n.wantReason(t, c.thing.Name, wire.CodeCannotErase, why); err != nil || !n.parts[c.thing.Name] || !errors.As(n.ended[c.thing.Name], new(queue.AfterAChange)) {
					t.Errorf("got %v and %v, and only a part is there: %t", err, n.ended, n.parts[c.thing.Name])
				}
			}
			for range c.keys { // each call hides one, and then goes no further
				erase("so nothing was deleted for good")
				e.Things[0].CanBeHidden = true
			}
			wantVisible(t, server)
			for range 2 {
				erase(fmt.Sprintf("so nobody knows whether %q was deleted for good", c.thing.Name))
			}
			if n := server.Requests()["DeleteObjects"]; n != 2*len(c.keys) {
				t.Errorf("%d deletions were sent, want %d", n, 2*len(c.keys))
			}
			ask, files := e, New(runtime)
			ask.Ask = true
			_, _ = eraseIn(t.Context(), t, to, server, files, ask)
			later(files, server)
			if n, err := eraseIn(t.Context(), t, to, server, files, ask); err != nil || len(n.ended) > 0 {
				t.Errorf("a question has ended with %v and %v", err, n.ended)
			}

			// With the rights, a list shows it.
			server.Set(func(w *s3test.Switches) { w.Denies = nil })
			n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
			if n.wantGone(t, err, c.thing.Name); len(server.Versions()) > 0 {
				t.Errorf("%v is left", server.Versions())
			}
		})
	}

	// Somebody has brought the file back meanwhile, and the bucket keeps nothing. So what the queue knows is out of date.
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:ListBucketVersions", "s3:GetBucketVersioning"} })
	server.Put(inTrash+"/a.txt", "x")
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a.txt", Kind: wire.File, CanBeHidden: true}}})
	n.wantGone(t, err, "a.txt")
}

// The connection is lost right after the service has refused to take a marker away. The queue hears of that all the same, because
// no later call could find it out.
func TestEraseSaysAtOnceWhatIsHidden(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) {
		w.Versions, w.Denies = s3test.Enabled, []string{"s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:DeleteObjectVersion"}
	})
	server.Put(inTrash+"/a.txt", "x")
	server.Put(inTrash+"/b.txt", "x")
	deletions := 0
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			deletions++
		} else if deletions == 2 { // the second one is about the marker
			return s3test.Busy
		}
		return s3test.None
	})
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a.txt", Kind: wire.File}, {ID: "2", Name: "b.txt", Kind: wire.File}}})
	if n.wantReason(t, "a.txt", wire.CodeCannotErase, "so nothing was deleted for good"); wire.CodeOf(err) != wire.CodeRemoteUnreachable || !n.parts["a.txt"] {
		t.Errorf("got %v and %v, and only a part is there: %t", err, n.ended, n.parts["a.txt"])
	}

	// The request that takes the marker away has no answer, or somebody pauses or cancels while it is sent again and again. An answer
	// has named the marker before that.
	for name, c := range map[string]struct {
		fault s3test.Fault
		stops bool
	}{"lost": {s3test.Lost, false}, "late": {s3test.Late, false}, "broken": {s3test.Broken, false}, "stopped while it waits": {s3test.Hangs, true}, "stopped while the service is busy": {s3test.Busy, true}} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) {
				w.Versions, w.Denies = s3test.Enabled, []string{"s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:DeleteObjectVersion"}
			})
			server.Put(inTrash+"/a.txt", "x")
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			deletions := 0
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation != "DeleteObjects" {
					return s3test.None
				}
				if deletions++; deletions == 1 {
					return s3test.None
				}
				if c.stops {
					stop()
				}
				return c.fault
			})
			n, err := eraseIn(ctx, t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a.txt", Kind: wire.File}}})
			if n.wantReason(t, "a.txt", wire.CodeCannotErase, "so nothing was deleted for good"); err == nil || !n.parts["a.txt"] || !errors.As(n.ended["a.txt"], new(queue.AfterAChange)) {
				t.Errorf("got %v and %v, and only a part is there: %t", err, n.ended, n.parts["a.txt"])
			}
		})
	}
}

// The server answers a list of versions with one of what can be seen. As soon as everything is hidden, both are empty, and that proves
// nothing. Where the server lists versions, an empty list does.
func TestEraseWhereNobodyListsVersions(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Put(inTrash+"/a.txt", "x")
	server.Put("other", "x")
	e := queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a.txt", Kind: wire.File}}}
	for _, isSilent := range []bool{true, false} { // the bucket says that it keeps versions, so nothing goes
		server.Set(func(w *s3test.Switches) {
			w.Versions, w.NoVersions, w.SilentMarkers, w.Denies = s3test.Enabled, true, isSilent, []string{"s3:DeleteObjectVersion"}
		})
		n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
		if n.wantReason(t, "a.txt", wire.CodeCannotErase, "nothing was deleted for good"); err != nil || n.parts["a.txt"] {
			t.Errorf("got %v, and only a part is there: %t", err, n.parts["a.txt"])
		}
		wantVisible(t, server, inTrash+"/a.txt", "x", "other", "x")
	}
	server.Set(func(w *s3test.Switches) { w.Denies = append(w.Denies, "s3:GetBucketVersioning") })
	for range 3 {
		n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
		if n.wantReason(t, "a.txt", wire.CodeCannotErase, cannotSee); err != nil || !n.parts["a.txt"] {
			t.Errorf("got %v and %v, and only a part is there: %t", err, n.ended, n.parts["a.txt"])
		}
		e.Things[0].CanBeHidden = true
	}
	files, ask := New(runtime), e
	ask.Ask = true
	_, _ = eraseIn(t.Context(), t, to, server, files, ask)
	later(files, server)
	if n, err := eraseIn(t.Context(), t, to, server, files, ask); err != nil || len(n.ended) > 0 {
		t.Errorf("a question has ended with %v and %v", err, n.ended)
	}

	server.Set(func(w *s3test.Switches) { w.NoVersions, w.Denies = false, nil })
	for range 2 { // the second time, only the rest of the bucket shows that there are such lists
		n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
		n.wantGone(t, err, "a.txt")
		if all := server.Versions(); len(all) != 1 || len(all["other"]) != 1 {
			t.Errorf("%v is left", all)
		}
	}
}

// All versions have gone, and the list of what can be seen still has the file. That is no server without lists of versions.
func TestEraseWithALateListOfWhatCanBeSeen(t *testing.T) {
	for _, hasLeft := range []bool{false, true} { // the second one is about a call that comes when all has gone
		to, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true })
		f.server.Put(inTrash+"/a", "x")
		f.server.Put("other", "x")
		lists := listsLate(f.server, 100, false)
		lists.shown[inTrash+"/"] = lists.below(inTrash + "/")
		f.answering(lists.answer)
		if hasLeft {
			f.server.DeleteVersion(inTrash+"/a", f.server.Versions()[inTrash+"/a"][0].ID)
		}
		f.server.Requests()
		n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a", Kind: wire.File}}})
		n.wantGone(t, err, "a")
		if want := map[bool]int{false: 1}[hasLeft]; n.gone != int64(want) || f.server.Requests()["DeleteObjects"] != want || len(f.server.Versions()) != 1 {
			t.Errorf("it had left before: %t; it said that %d are gone, and %v is left", hasLeft, n.gone, f.server.Versions())
		}
	}
}

// The server has no lists of versions, and shows a folder that it does not know when somebody asks for it. What is in it is still there.
func TestEraseInAFolderThatNoQuestionFinds(t *testing.T) {
	to, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.NoVersions = true })
	f.server.Put(inTrash+"/a/", "")
	f.server.Put(inTrash+"/a/1", "x")
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		isFolder := r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/")
		if isFolder {
			w.WriteHeader(http.StatusNotFound)
		}
		return isFolder
	})
	n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a", Kind: wire.Folder}}})
	n.wantGone(t, err, "a")
	wantVisible(t, f.server)
}

// Before many files go with one request, the answer about one has to show that a deletion does not only hide. But these answers do
// not: MinIO deletes the marker of a folder for good everywhere, nothing happens to a file that is another one by then, and a version
// goes for good, also if the key may not see them right after that.
func TestEraseWhatProvesNothing(t *testing.T) {
	denied := []string{"s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:DeleteObjectVersion"}
	for name, c := range map[string]struct {
		change func(server *s3test.Server)
		before func(server *s3test.Server, deletion int)
		gone   int64
		text   string
	}{
		"the marker of a folder": {change: func(server *s3test.Server) {
			server.Put(inTrash+"/a/", "")
			server.Set(func(w *s3test.Switches) { w.NoFolderVersions, w.Denies = true, denied })
		}, gone: 1, text: "nothing was deleted for good"},
		"another file": {change: func(server *s3test.Server) {
			server.Set(func(w *s3test.Switches) { w.Denies = denied })
		}, before: func(server *s3test.Server, deletion int) {
			if deletion == 1 {
				server.Put(inTrash+"/a/1", "y")
			}
		}, text: "nothing was deleted for good"},
		"a version": {change: func(server *s3test.Server) {
			for i := range 5 { // the older ones go first
				server.Put(fmt.Sprint(inTrash, "/a/", i+1), "newer")
			}
		}, before: func(server *s3test.Server, deletion int) {
			server.Set(func(w *s3test.Switches) { w.Denies = denied[:min(deletion+1, 3)] })
		}, text: "nobody knows whether what has gone was deleted for good"},
	} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			for i := range 5 {
				server.Put(fmt.Sprint(inTrash, "/a/", i+1), "x")
			}
			c.change(server)
			deletions := 0
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" {
					if deletions++; c.before != nil {
						c.before(server, deletions)
					}
				}
				return s3test.None
			})
			n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a", Kind: wire.Folder}}})
			if n.wantReason(t, "a", wire.CodeCannotErase, c.text); err != nil || n.gone != c.gone {
				t.Errorf("got %v, and it said that %d are gone, want %d", err, n.gone, c.gone)
			}
			files := 0
			for key := range server.Objects() {
				if !strings.HasSuffix(key, "/") {
					files++
				}
			}
			if files != 4 {
				t.Errorf("%d of 5 files can be seen, want 4: %v", files, server.Versions())
			}
		})
	}
}

// The files go one by one, some of them at a time. The answer about a part of one thing names a marker, and the one about another thing
// is lost. No later call could find out that the first one is only hidden.
func TestEraseNamesAMarkerBesideALostAnswer(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
	server.Put(inTrash+"/a/1", "x") // a marker replaces this one, so deletions seem to be for good
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put(inTrash+"/a/2", "x")
	server.Put(inTrash+"/b", "x")
	server.Set(func(w *s3test.Switches) {
		w.Versions, w.RefusesMany, w.Denies = s3test.Suspended, true, []string{"s3:ListBucketVersions", "s3:GetBucketVersioning"}
	})
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObject" && r.Key == inTrash+"/b" {
			return s3test.Lost
		}
		return s3test.None
	})
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a", Kind: wire.Folder}, {ID: "2", Name: "b", Kind: wire.File}}})
	if n.wantReason(t, "a", wire.CodeCannotErase, `so nobody knows whether "a" was deleted for good`); wire.CodeOf(err) != wire.CodeRemoteUnreachable || !n.parts["a"] {
		t.Errorf("got %v and %v, and only a part is there: %t", err, n.ended, n.parts["a"])
	}
	if _, hasEnded := n.ended["b"]; hasEnded {
		t.Errorf("nobody knows what has become of b, and it has ended with %v", n.ended["b"])
	}
}

// The service has no time for one of the files in a request, or an error that says nothing about it. All of them are counted, and each
// one only once.
func TestEraseCountsWhatGoesBesideAnError(t *testing.T) {
	for _, code := range []string{"SlowDown", "InternalError"} {
		to, f := storeWithFront(t, nil)
		for i := range 4 {
			f.server.Put(fmt.Sprint(inTrash, "/a/", i), "x")
		}
		isOver := false
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if !about(r, "delete") || isOver {
				return false
			}
			isOver = true
			keepsOne(f, w, r, code)
			return true
		})
		n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}}})
		if n.wantGone(t, err, "a"); n.gone != 4 {
			t.Errorf("%s: it said that %d are gone, want 4", code, n.gone)
		}
	}
}

// The same where the bucket has stopped to keep versions. A marker replaces what is from that time, for good, and hides what is
// from the time before.
func TestEraseWhereVersionsAreSuspended(t *testing.T) {
	for name, c := range map[string]struct {
		old, denied         bool // a/2 is from the time before, and nobody may take a marker away
		isUnnamed, isSecret bool // the answers leave out the id "null", like those of MinIO, and the key may not ask about the bucket
		text                string
		left                int // how many files can be seen afterwards
	}{
		"all go":            {},
		"without names":     {isUnnamed: true},
		"nobody can tell":   {isUnnamed: true, isSecret: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 3},
		"one is older":      {old: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 1},
		"a marker stays":    {denied: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 3},
		"both of the above": {old: true, denied: true, text: "so nobody knows whether what has gone was deleted for good; the rest stays", left: 3},
	} {
		t.Run(name, func(t *testing.T) {
			to, f := storeWithFront(t, nil)
			server := f.server
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				isOurs := c.isUnnamed && about(r, "delete")
				if isOurs {
					got := httptest.NewRecorder()
					server.ServeHTTP(got, r)
					_, _ = io.WriteString(w, strings.ReplaceAll(got.Body.String(), "<DeleteMarkerVersionId>null</DeleteMarkerVersionId>", ""))
				}
				return isOurs
			})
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
				if c.isSecret {
					w.Denies = append(w.Denies, "s3:GetBucketVersioning")
				}
			})
			e := queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}}
			n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), e)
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
	hasLabel(t, to.id, "The bucket") // which the user perhaps sees through an encrypted folder in it
	server.Put(inTrash+"/a", "x")
	n := &news{}
	e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "1", Name: "a"}}}
	err := New(runtime).Erase(t.Context(), e, n.erasing(t))
	if wire.CodeOf(err) != wire.CodeCannotErase || !errors.As(err, new(queue.AfterAChange)) || !strings.Contains(err.Error(), "“The bucket” has the option versions on") || len(server.Objects()) != 1 {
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
	thing := h.fromShelf()
	thing.CanBeHidden = true // an earlier call was not allowed to list the versions, and that says nothing about this one
	n, _ = eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{thing}})
	n.wantStays(t, "e", wire.CodeRemoteDenied)
	if n.parts["e"] {
		t.Error("it said that a part is gone")
	}
	wantVersions(t, server, before)
}

// One earlier version of a file is locked, and the service has no time for another one. That is no refusal of the second one. The
// file itself stays with the locked one, so that the next call finds it.
func TestEraseBesideWhatIsLocked(t *testing.T) {
	to, f := storeWithFront(t, nil)
	f.server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	key := inTrash + "/copied"
	f.server.Put(key, "locked")
	f.server.Change(key, func(v *s3test.Version) { v.LockedUntil = time.Now().AddDate(1, 0, 0) })
	id := f.server.Put(key, "x").ID
	f.server.Put(key, "the file")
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
	n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "copied"}}})
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "copied", wire.CodeCannotErase)
	if left := f.server.Versions()[key]; isFirst || len(left) != 2 || left[0].Content != "the file" || left[1].Content != "locked" {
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
	n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "locked"}, {ID: "2", Name: "broken"}}})
	wantCode(t, err, wire.CodeRemoteUnreachable)
	n.wantStays(t, "locked", wire.CodeCannotErase)
	if _, isOver := n.ended["broken"]; isOver || len(n.ended) != 1 {
		t.Errorf("got the ends %v", n.ended)
	}
}

// The sign-in ends right before a deletion, or the service says so only about one of many files, and later it works again. That is
// no refusal of these files. If the key works at once, the one gets a second try, and otherwise the call ends with that error, and
// the next one goes on.
func TestEraseWhileTheSignInEnds(t *testing.T) {
	for name, c := range map[string]struct {
		isAlone, isOne bool // whether the server takes only one at a time, and whether the answer is about one of many
		comesBack      bool
		gone           int64
	}{
		"the whole request":             {},
		"one of many":                   {isOne: true, gone: 3},
		"one of many, and it is back":   {isOne: true, comesBack: true, gone: 4},
		"one by one":                    {isAlone: true, gone: 3},
		"one by one, and it works soon": {isAlone: true, comesBack: true, gone: 4},
	} {
		t.Run(name, func(t *testing.T) {
			to, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) { w.Versions, w.RefusesMany = s3test.Enabled, c.isAlone })
			for _, key := range []string{"d/a", "d/b", inTrash + "/copied/a", inTrash + "/copied/b"} {
				f.server.Put(key, "x")
			}
			h := shelfFor(t, f.server, "d", wire.Folder)
			h.mustDelete()
			var isOver atomic.Bool
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				isDeletion := about(r, "delete") && !c.isAlone || r.Method == http.MethodDelete
				isList := r.Method == http.MethodGet && isOver.Load() && !c.comesBack
				if !isList && (!isDeletion || isOver.Swap(true)) {
					return false
				}
				if isDeletion && c.isOne {
					keepsOne(f, w, r, "ExpiredToken")
				} else {
					say(w, http.StatusBadRequest, "ExpiredToken")
				}
				return true
			})
			files, e := New(runtime), queue.Erase{Things: []queue.Erased{h.fromShelf(), {ID: "2", Name: "copied"}}}
			n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), files, e)
			if n.gone != c.gone {
				t.Errorf("%d files are gone, want %d", n.gone, c.gone)
			}
			if !c.comesBack {
				if wantCode(t, err, wire.CodeRemoteAuthFailed); len(n.ended) > 0 {
					t.Errorf("got the ends %v", n.ended)
				}
				f.answering(nil)
				if n, err = eraseWith(t.Context(), t, to, bucketBehind(t, f), files, e); n.gone != 4-c.gone {
					t.Errorf("then %d files are gone, want %d", n.gone, 4-c.gone)
				}
			}
			n.wantGone(t, err, "d", "copied")
			wantVersions(t, f.server, nil)
		})
	}
}

// The service says each time about the deletion of one file that something is wrong with the sign-in, for example because a proxy
// changes its name on the way. Everything else works. So that is a refusal of this file, and the queue does not wait for the user.
func TestEraseWithOneSignatureThatIsWrong(t *testing.T) {
	for _, isAlone := range []bool{false, true} {
		to, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.RefusesMany = isAlone })
		for _, name := range []string{"a/odd", "a/x", "b"} {
			f.server.Put(inTrash+"/"+name, "x")
		}
		var asked atomic.Int64
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			isOdd := r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/odd")
			if about(r, "delete") && !isAlone {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if isOdd = bytes.Contains(body, []byte("/odd</Key>")); isOdd {
					keepsOne(f, w, r, "SignatureDoesNotMatch") // the first one of the list is this one
				}
			} else if isOdd {
				say(w, http.StatusForbidden, "SignatureDoesNotMatch")
			}
			if isOdd {
				asked.Add(1)
			}
			return isOdd
		})
		n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}})
		n.wantReason(t, "a", wire.CodeRemoteDenied, `to delete "a/odd" for good, although this key works otherwise, so it stays: the server says "SignatureDoesNotMatch"`)
		if err != nil || n.ended["b"] != nil || len(n.ended) != 2 || !n.parts["a"] || n.gone != 2 || asked.Load() != 2 {
			t.Errorf("one by one: %t: got %v and %v after %d requests, and %d files are gone", isAlone, err, n.ended, asked.Load(), n.gone)
		}
		wantObjects(t, f.server, map[string]string{inTrash + "/a/odd": "x"})
	}
}

// The service deletes some of the versions of one request, and keeps an earlier one: it has no time for that, the sign-in ends, or
// that one is locked. Then the call ends. The next one finds all that is left, also if the queue does not know the marker, because
// the deletion was given up before, or if only the size says that a file is ours. It never says that the thing is gone, or
// that something else is there.
func TestEraseKeepsTheFileUntilItsEarlierVersionsHaveGone(t *testing.T) {
	for _, code := range []string{"SlowDown", "ExpiredToken", "AccessDenied"} {
		t.Run(code, func(t *testing.T) {
			to, f := storeWithFront(t, nil)
			f.server.Set(func(w *s3test.Switches) {
				w.Versions, w.IgnoresDeleted, w.SilentMarkers = s3test.Enabled, true, true
			})
			oldest := map[string]string{} // the id, by the key
			for _, key := range []string{"d/a", inTrash + "/f"} {
				if oldest[key] = f.server.Put(key, "the first").ID; code == "AccessDenied" {
					f.server.Change(key, func(v *s3test.Version) { v.LockedUntil = time.Now().AddDate(1, 0, 0) })
				}
				f.server.Put(key, "the second")
				f.server.Put(key, "x")
			}
			h, isSent := shelfFor(t, f.server, "d", wire.Folder), false
			f.server.Fail(func(r s3test.Request) s3test.Fault {
				if isSent {
					return s3test.Denied
				}
				isSent = r.Operation == "DeleteObjects"
				return s3test.None
			})
			if err := h.call(t.Context()); err == nil {
				t.Fatal("the deletion has come to its end")
			}
			f.server.Fail(nil)
			e := queue.Erase{Things: []queue.Erased{h.fromShelf(), {ID: "2", Name: "f", Kind: wire.File, Size: sizeOf("x")}}}
			if code == "AccessDenied" {
				for range 2 {
					n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), e)
					n.wantReason(t, "d", wire.CodeCannotErase, `"d/a" is locked by the bucket until`)
					n.wantReason(t, "f", wire.CodeCannotErase, `"f" is locked by the bucket until`)
					if err != nil || n.gone > 0 {
						t.Errorf("got %v, and %d files are gone", err, n.gone)
					}
				}
				return
			}
			deletions := 0
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				isDeletion := about(r, "delete")
				if isDeletion {
					deletions++
				}
				if isDeletion && deletions == 1 {
					keeps(f, w, r, code, func(object string) bool {
						return strings.Contains(object, oldest["d/a"]) || strings.Contains(object, oldest[inTrash+"/f"])
					})
				} else if deletions > 0 {
					say(w, http.StatusBadRequest, "ExpiredToken")
				}
				return deletions > 0
			})
			n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), e)
			if wantCode(t, err, wire.CodeRemoteAuthFailed); len(n.ended) > 0 || deletions == 0 {
				t.Errorf("got the ends %v after %d requests", n.ended, deletions)
			}
			f.answering(nil)
			n, err = eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), e)
			if n.wantGone(t, err, "d", "f"); n.gone != 2 {
				t.Errorf("%d files are gone", n.gone)
			}
			wantVersions(t, f.server, nil)
		})
	}
}

// keepsOne answers a DeleteObjects as the server does, but the first object stays, with this code.
func keepsOne(f *front, w http.ResponseWriter, r *http.Request, code string) {
	isFirst := true
	keeps(f, w, r, code, func(string) bool { defer func() { isFirst = false }(); return isFirst })
}

// keeps is keepsOne for some of the objects. stays gets what the request says about each one.
func keeps(f *front, w http.ResponseWriter, r *http.Request, code string, stays func(object string) bool) {
	body, _ := io.ReadAll(r.Body)
	kept, isAny := "", false
	rest := regexp.MustCompile("<Object>.*?</Object>").ReplaceAllStringFunc(string(body), func(object string) string {
		if !stays(object) {
			isAny = true
			return object
		}
		kept += "<Error>" + strings.TrimSuffix(strings.TrimPrefix(object, "<Object>"), "</Object>") + "<Code>" + code + "</Code></Error>"
		return ""
	})
	answer := "<DeleteResult></DeleteResult>"
	if isAny {
		r.Body, r.Header = io.NopCloser(strings.NewReader(rest)), http.Header{}
		out := httptest.NewRecorder()
		f.server.ServeHTTP(out, r)
		answer = out.Body.String()
	}
	_, _ = io.WriteString(w, strings.Replace(answer, "</DeleteResult>", kept+"</DeleteResult>", 1))
}

// A server without versions takes only one deletion at a time. The answer to the look before each of them has no text that could
// say that only the sign-in is over, so a list tells.
func TestEraseOneByOneWhileTheSignInEnds(t *testing.T) {
	for _, comesBack := range []bool{false, true} {
		to, f := storeWithFront(t, nil)
		f.server.Set(func(w *s3test.Switches) { w.NoVersions, w.RefusesMany = true, true })
		for i := range 5 {
			f.server.Put(fmt.Sprint(inTrash, "/copied/", i), "x")
		}
		var looks atomic.Int64 // the first one is about the whole folder, see lookBelow
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			isOver := looks.Load() > 2 && !comesBack
			if r.Method == http.MethodHead {
				isOver = looks.Add(1) == 3 || isOver
			}
			if isOver {
				say(w, http.StatusForbidden, "ExpiredToken")
			}
			return isOver
		})
		e := queue.Erase{Things: []queue.Erased{{ID: "1", Name: "copied"}}}
		n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), e)
		if comesBack {
			n.wantGone(t, err, "copied")
			continue
		}
		if wantCode(t, err, wire.CodeRemoteAuthFailed); len(n.ended) > 0 || n.gone != 1 {
			t.Errorf("got the ends %v, and %d files are gone", n.ended, n.gone)
		}
		f.answering(nil)
		n, err = eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), e)
		n.wantGone(t, err, "copied")
	}
}

// The deletion has only hidden a file, and the request that shall take the marker away gets an error or no answer. If the service
// works again soon, the marker goes, and nothing has happened. Otherwise no list shows the file any more, so this call says that it
// was not deleted for good, and not the next one that it is gone.
func TestEraseHidesSomethingInTrouble(t *testing.T) {
	for name, c := range map[string]struct {
		says func(w http.ResponseWriter)
		code wire.Code // of the call, if the trouble does not end
	}{
		"the sign-in ends": {func(w http.ResponseWriter) { say(w, http.StatusBadRequest, "ExpiredToken") }, wire.CodeRemoteAuthFailed},
		"a gateway":        {func(w http.ResponseWriter) { say(w, http.StatusBadGateway, "BadGateway") }, wire.CodeRemoteError},
		"no answer":        {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, wire.CodeRemoteUnreachable},
	} {
		for _, comesBack := range []bool{false, true} {
			for _, versions := range []s3test.Versioning{s3test.Enabled, s3test.Suspended} {
				t.Run(fmt.Sprintf("%s, %v, it works again: %t", name, versions, comesBack), func(t *testing.T) {
					to, f := storeWithFront(t, nil)
					f.server.Set(func(w *s3test.Switches) {
						w.Versions, w.Denies = versions, []string{"s3:ListBucketVersions", "s3:GetBucketVersioning"}
					})
					f.server.Put(inTrash+"/a", "x")
					f.server.Put(inTrash+"/b", "x")
					before, deletions, isOver := f.server.Versions(), 0, false
					f.answering(func(w http.ResponseWriter, r *http.Request) bool {
						if about(r, "delete") {
							deletions++
							isOver = deletions == 2 || isOver && !comesBack
						}
						if isOver {
							c.says(w)
						}
						return isOver
					})
					n, err := eraseWith(t.Context(), t, to, bucketBehind(t, f), New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}})
					switch {
					case comesBack && versions == s3test.Suspended: // the marker has replaced the file
						n.wantGone(t, err, "a", "b")
						return
					case comesBack:
						n.wantStays(t, "b", wire.CodeCannotErase)
						wantVersions(t, f.server, before)
					default:
						wantCode(t, err, c.code)
						if _, isOver := n.ended["b"]; isOver != queue.WasInterrupted(t.Context(), err) { // see queue.Erasing
							t.Errorf("got the ends %v", n.ended)
						}
					}
					text := "so nothing was deleted for good"
					if versions == s3test.Suspended {
						text = "so nobody knows whether what has gone was deleted for good"
					}
					if n.wantReason(t, "a", wire.CodeCannotErase, text); n.parts["a"] == comesBack || n.gone > 0 {
						t.Errorf("only a part is there: %t, and %d files are gone", n.parts["a"], n.gone)
					}
				})
			}
		}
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

// afterEachRequest is a bucket that says what it was asked to delete.
type afterEachRequest struct {
	versioned
	says func(all []stored)
}

func (b afterEachRequest) removeTouched(ctx context.Context, all []stored) (map[string]string, map[string]error, map[string]bool, error) {
	defer b.says(all)
	return b.versioned.removeTouched(ctx, all)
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

func (b smallRequests) removeTouched(ctx context.Context, all []stored) (map[string]string, map[string]error, map[string]bool, error) {
	if len(all) > mostObjects {
		b.t.Errorf("%d objects are in memory", len(all))
	}
	return b.versioned.removeTouched(ctx, all)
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

// Files with many earlier versions, by both ways. What goes at once has a limit for all things together. Each call ends early, so
// the next one begins again with what the queue has. No marker goes before what is below it, or it would be there to see again,
// and the file itself goes after its earlier versions: until then it can be put back, and the next call finds it.
func TestEraseManyVersions(t *testing.T) {
	most := mostObjects
	defer func() { mostObjects = most }()
	for name, isGivenUp := range map[string]bool{"the deletion has ended": false, "it was given up": true} {
		for _, endsEarly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, each call ends early: %t", name, endsEarly), func(t *testing.T) {
				mostObjects = 5
				to, server := objectStore(t, nil)
				server.Set(func(w *s3test.Switches) {
					w.Versions, w.IgnoresDeleted, w.SilentMarkers = s3test.Enabled, true, isGivenUp
				})
				e, last := queue.Erase{}, map[string]string{} // the file itself, by its key
				for i := range 4 {
					folder := fmt.Sprint("d", i)
					for n := range 2 {
						for _, key := range []string{fmt.Sprint(folder, "/", n), fmt.Sprint(inTrash, "/copied", i, "/", n), fmt.Sprint(inTrash, "/file", i)} {
							for v := range 4 {
								last[key] = server.Put(key, strings.Repeat("x", 4*n+v)).ID
							}
						}
					}
					h, isSent := shelfFor(t, server, folder, wire.Folder), false
					if isGivenUp {
						server.Fail(func(r s3test.Request) s3test.Fault {
							if isSent {
								return s3test.Denied
							}
							isSent = r.Operation == "DeleteObjects"
							return s3test.None
						})
						if err := h.call(t.Context()); err == nil {
							t.Fatal("the deletion has come to its end")
						}
						server.Fail(nil)
					} else {
						h.mustDelete()
					}
					e.Things = append(e.Things, h.fromShelf(), queue.Erased{ID: "c" + folder, Name: fmt.Sprint("copied", i), Kind: wire.Folder},
						queue.Erased{ID: "f" + folder, Name: fmt.Sprint("file", i), Kind: wire.File, Size: sizeOf(strings.Repeat("x", 7))})
				}
				server.Put("other", "x")
				isSent := false
				server.Fail(func(r s3test.Request) s3test.Fault {
					switch {
					case r.Operation == "DeleteObjects":
						isSent = true
					case endsEarly && isSent:
						return s3test.Denied
					}
					return s3test.None
				})
				gone, ended := int64(0), []string{}
				for call := 0; len(e.Things) > 0; call++ {
					if call == 200 {
						t.Fatal("it never ends")
					}
					isSent = false
					n, err := eraseWith(t.Context(), t, to, smallRequests{bucketFor(t, server), t}, New(runtime), e)
					if endsEarly == (err == nil) && len(n.ended) == 0 {
						t.Fatalf("got %v", err)
					}
					gone += n.gone
					for name, why := range n.ended {
						if why != nil {
							t.Fatalf("%s has ended with %v", name, why)
						}
						ended = append(ended, name)
					}
					e.Things = slices.DeleteFunc(e.Things, func(e queue.Erased) bool { return slices.Contains(ended, e.Name) })
					for key, all := range server.Versions() {
						if want := last[key]; want != "" && !slices.ContainsFunc(all, func(v s3test.Version) bool { return v.ID == want }) && len(all) > 1 {
							t.Fatalf("%s has gone before its earlier versions: %+v", key, all)
						}
						if !strings.HasPrefix(key, inTrash) && key != "other" && !all[0].IsMarker {
							t.Fatalf("%s is there to see again: %+v", key, all)
						}
					}
				}
				if gone != 4*5 || len(ended) != 12 {
					t.Errorf("%d files are gone, want 20, and %q have ended", gone, ended)
				}
				wantVisible(t, server, "other", "x")
				for key, all := range server.Versions() {
					// If nobody has seen whose marker it is, and nothing is below it any more, the next call cannot know it either.
					isNobodys := isGivenUp && endsEarly && len(all) == 1 && all[0].IsMarker
					if key != "other" && !isNobodys {
						t.Errorf("%+v of %s is left", all, key)
					}
				}
			})
		}
	}
}

// Something else is at the place of a thing, and has taken all the room before anybody has seen that. The others get it then.
func TestEraseAfterSomethingElseHadAllTheRoom(t *testing.T) {
	most := mostObjects
	defer func() { mostObjects = most }()
	mostObjects = 3
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for range 3 {
		server.Put(inTrash+"/both", "x")
	}
	server.Put(inTrash+"/both/x", "x")
	server.Put(inTrash+"/other", "x")
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "both", Kind: wire.File}, {ID: "2", Name: "other"}}})
	if n.wantStays(t, "both", wire.CodeChanged); err != nil || n.ended["other"] != nil || len(n.ended) != 2 || n.gone != 1 {
		t.Errorf("got %v and %v, and %d files are gone", err, n.ended, n.gone)
	}
}

// The service keeps very many versions, and the reasons are in memory too. So nobody asks for all of them, and everything else
// goes all the same, also of a thing of which only a part stays.
func TestEraseManyVersionsThatStay(t *testing.T) {
	most := mostObjects
	defer func() { mostObjects = most }()
	mostObjects = 4
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for i := range 12 {
		for _, key := range []string{"kept/a", "goes/a", "later/a", "later/b"} {
			server.Put(key, "x")
			if key == "later/a" && (i == 0 || i == 5) {
				server.Change(key, func(v *s3test.Version) { v.LockedUntil = time.Now().AddDate(1, 0, 0) })
			}
		}
	}
	e, kept := queue.Erase{}, shelfFor(t, server, "kept", wire.Folder)
	for _, h := range []*shelf{kept, shelfFor(t, server, "goes", wire.Folder), shelfFor(t, server, "later", wire.Folder)} {
		h.mustDelete()
		e.Things = append(e.Things, h.fromShelf())
	}
	server.Set(func(w *s3test.Switches) { w.Protected = []string{"kept/"} })
	asked := 0 // for how many versions that stay
	s := afterEachRequest{bucketFor(t, server), func(all []stored) {
		for _, v := range all {
			if strings.HasPrefix(v.key, "kept/") {
				asked++
			}
		}
	}}
	n, err := eraseWith(t.Context(), t, to, s, New(runtime), e)
	n.wantStays(t, "kept", wire.CodeRemoteDenied)
	n.wantStays(t, "later", wire.CodeCannotErase)
	if err != nil || n.ended["goes"] != nil || len(n.ended) != 3 || n.gone != 2 {
		t.Errorf("got %v and %v, and %d files are gone", err, n.ended, n.gone)
	}
	if asked > 2*mostObjects {
		t.Errorf("it has asked for %d versions that stay", asked)
	}
	left := map[string]int{}
	for key, all := range server.Versions() {
		left[key] = len(all)
	}
	if want := map[string]int{"kept/a": 13, "later/a": 4}; !maps.Equal(left, want) {
		t.Errorf("got so many versions and markers: %v, want %v", left, want)
	}
	server.Set(func(w *s3test.Switches) { w.Protected = nil })
	kept.mustComeBack()

	// By copy. One thing has almost all of the reasons, and as soon as it has ended, there is room for those of the other.
	server.Set(func(w *s3test.Switches) { w.Protected = []string{inTrash + "/all/", inTrash + "/part/0"} })
	for i := range 9 {
		if i < 3 {
			server.Put(fmt.Sprint(inTrash, "/all/", i), "x")
		}
		server.Put(fmt.Sprint(inTrash, "/part/", i), "x")
	}
	n, err = eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{{ID: "1", Name: "all"}, {ID: "2", Name: "part"}}})
	n.wantStays(t, "all", wire.CodeRemoteDenied)
	n.wantStays(t, "part", wire.CodeRemoteDenied)
	if err != nil || n.gone != 8 {
		t.Errorf("got %v, and %d files are gone, want 8", err, n.gone)
	}
}
