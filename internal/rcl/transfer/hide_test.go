package transfer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// shelf is what the queue knows about one thing that was deleted by versions.
type shelf struct {
	t       testing.TB
	files   *Files
	server  *s3test.Server
	s       versioned
	at      string // the connection
	key     string
	path    string // that of the thing in the connection, if it is not the key
	kind    wire.EntryKind
	size    *int64
	parts   [][]queue.Object
	isBack  bool // the calls are about the way back
	begun   bool
	counted queue.Counted
	warned  []string
	stop    chan struct{}
	beside  func(name string, number int, fits func(string) bool) (file, folder string, err error)
	twin    func(name string) string // FolderOf
	last    wire.ObjectProgress
	isLess  bool    // the last number was less than the one before; only the end of a call can say that
	steps   []int64 // how many were done, each time that the call has said so
	// before is called at the beginning of each function of the queue that writes, and its error is that of the function.
	before func(what string) error
}

func (h *shelf) does(what string) error {
	if h.before == nil {
		return nil
	}
	return h.before(what)
}

// call is one call of hide.
func (h *shelf) call(ctx context.Context) error {
	h.t.Helper()
	r := queue.Relocation{ID: "entry-" + nameOf(h.key), Connection: h.at, Way: wire.WayVersions, From: h.key, Kind: h.kind, Size: h.size, Phase: queue.PhaseRemove, Begun: h.begun}
	if h.isBack {
		r.ID, r.From, r.To = "back-"+nameOf(h.key), "", h.key
	}
	if !h.isBack && !h.begun {
		h.parts = nil
	}
	h.last, h.isLess, h.steps = wire.ObjectProgress{}, false, nil
	err := h.files.hideIn(ctx, h.s, h.key, cmp.Or(h.path, h.key), r, queue.Relocating{
		Stop: h.stop, Beside: h.beside, FolderOf: h.twin,
		Counted: func(c queue.Counted) error {
			if h.begun {
				h.t.Error("it has begun twice")
			}
			if err := h.does("Counted"); err != nil {
				return err
			}
			h.begun, h.counted = true, c
			return nil
		},
		Known: func(part int) ([]queue.Object, error) {
			if part >= len(h.parts) {
				return nil, nil
			}
			return slices.Clone(h.parts[part]), nil
		},
		Save: func(part int, list []queue.Object) error {
			if h.isBack || len(list) == 0 || len(list) > 1000 || part > len(h.parts) {
				h.t.Errorf("part %d with %d objects was saved, on the way back: %t", part, len(list), h.isBack)
			}
			if err := h.does("Save"); err != nil {
				return err
			}
			if part == len(h.parts) {
				h.parts = append(h.parts, nil)
			}
			h.parts[part] = slices.Clone(list)
			return nil
		},
		Seal: func() error { h.t.Error("nothing is sealed here"); return nil },
		Moved: func(p wire.ObjectProgress) {
			if p.Done > p.Total || p.BytesDone > p.BytesTotal || (p.Phase == wire.ObjectsCounting) == h.begun || h.isLess {
				h.t.Errorf("after %+v came %+v", h.last, p)
			}
			h.isLess = p.Done < h.last.Done || p.BytesDone < min(h.last.BytesDone, p.BytesTotal)
			h.last = p
			if p.Phase == wire.ObjectsRemoving {
				h.steps = append(h.steps, p.Done)
			}
		},
		Warn: func(text string) {
			if !strings.HasSuffix(text, ".") {
				h.t.Errorf("%q is no sentence", text)
			}
			h.warned = append(h.warned, text)
		},
	})
	wantReadable(h.t, err)
	return err
}

// later makes everything that this engine waits for two minutes old, after what was on its way has arrived.
func later(files *Files, server *s3test.Server) {
	server.Deliver()
	files.mu.Lock()
	defer files.mu.Unlock()
	for c, since := range files.heard {
		files.heard[c] = since.Add(-onItsWayFor)
	}
	for _, i := range files.items {
		for name, since := range i.lost {
			if !since.IsZero() {
				i.lost[name] = since.Add(-onItsWayFor)
			}
		}
	}
}

// runsForLong makes this engine one that has heard of the server an hour ago. So nothing of the one before it can arrive.
func (h *shelf) runsForLong() {
	h.files.mu.Lock()
	defer h.files.mu.Unlock()
	h.files.heard[h.at] = time.Now().Add(-time.Hour)
}

// keeping starts a server with a bucket that keeps versions.
func keeping(t testing.TB, change ...func(*s3test.Switches)) *s3test.Server {
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	for _, c := range change {
		server.Set(c)
	}
	return server
}

func shelfFor(t testing.TB, server *s3test.Server, key string, kind wire.EntryKind) *shelf {
	return &shelf{t: t, files: New(runtime), server: server, s: bucketFor(t, server), at: "c", key: key, kind: kind}
}

func (h *shelf) mustDelete() {
	h.t.Helper()
	if err := h.call(h.t.Context()); err != nil {
		h.t.Fatalf("the deletion of %q: %v", h.key, err)
	}
}

func (h *shelf) mustComeBack() {
	h.t.Helper()
	h.isBack, h.begun = true, false
	if err := h.call(h.t.Context()); err != nil {
		h.t.Fatalf("the way back of %q: %v", h.key, err)
	}
}

func (h *shelf) wantWarnings(texts ...string) {
	h.t.Helper()
	isAsWanted := len(h.warned) == len(texts)
	for i, text := range texts {
		isAsWanted = isAsWanted && strings.Contains(h.warned[i], text)
	}
	if !isAsWanted {
		h.t.Errorf("got the warnings %q, want %q", h.warned, texts)
	}
	h.warned = nil
}

// wantVisible fails unless that is everything to see in the bucket. Each pair is a key and its content.
func wantVisible(t testing.TB, server *s3test.Server, pairs ...string) {
	t.Helper()
	want := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		want[pairs[i]] = pairs[i+1]
	}
	if got := server.Objects(); !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func wantsNothing(t testing.TB, err error, code wire.Code, text string) {
	t.Helper()
	if !errors.As(err, new(refusal)) || wire.CodeOf(err) != code || !strings.Contains(err.Error(), text) {
		t.Errorf("got %v (%s), want a refusal with %s and %q", err, wire.CodeOf(err), code, text)
	}
}

// wantsPart is for an error after which a part can be done.
func wantsPart(t testing.TB, err error, code wire.Code, text string) {
	t.Helper()
	if err == nil || errors.As(err, new(refusal)) || wire.CodeOf(err) != code || !strings.Contains(err.Error(), text) {
		t.Errorf("got %v (%s), want %s and %q, and no refusal", err, wire.CodeOf(err), code, text)
	}
}

// strangeEnds are the ends of keys that are easy to get wrong.
var strangeEnds = []string{"/", "/a", "//a", "/a//b", "/a b+c%20&<>\"'?#=.txt", "/line\nbreak\ttab\rreturn", "/\u00fc", "/u\u0308", "/a/", "/d/e/", "/🙂", "/" + strings.Repeat("x", 1000)}

// What is deleted by versions is hidden, and comes back exactly as it was.
func TestHide(t *testing.T) {
	for _, page := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(page), func(t *testing.T) {
			server := keeping(t, func(w *s3test.Switches) { w.Page = page })
			// Next to it are a file with the same name, and others that a list of the wrong beginning would have.
			for _, key := range []string{"in/photos", "in/photos-2", "in/photos.jpg", "in/photo", "photos/a", "in/photos0"} {
				server.Put(key, "of "+key)
			}
			size := int64(0)
			for i, end := range strangeEnds {
				server.Put("in/photos"+end, "old")
				content := strings.Repeat("x", i)
				server.Put("in/photos"+end, content)
				size += int64(i)
			}
			server.Put("in/photos/gone", "gone long ago")
			server.Delete("in/photos/gone")
			before, versions := server.Objects(), server.Versions()

			h := shelfFor(t, server, "in/photos", wire.Folder)
			h.mustDelete()
			n := int64(len(strangeEnds))
			if want := (queue.Counted{Kind: wire.Folder, Objects: n, Bytes: size, Earlier: n, EarlierBytes: 3 * n}); h.counted != want {
				t.Errorf("got %+v, want %+v", h.counted, want)
			}
			if want := (wire.ObjectProgress{Phase: wire.ObjectsRemoving, Total: n, Done: n, BytesTotal: size, BytesDone: size}); h.last != want {
				t.Errorf("at the end it said %+v, want %+v", h.last, want)
			}
			for key, content := range server.Objects() {
				if strings.HasPrefix(key, "in/photos/") || before[key] != content {
					t.Errorf("%q is there with %q", key, content)
				}
			}
			if n := len(server.Objects()); n != 6 {
				t.Errorf("%d files are there, want 6", n)
			}
			h.mustComeBack()
			h.wantWarnings()
			if got := server.Objects(); !maps.Equal(got, before) {
				t.Errorf("got %q, want %q", got, before)
			}
			wantVersions(t, server, versions)
		})
	}
}

func wantVersions(t testing.TB, server *s3test.Server, want map[string][]s3test.Version) {
	t.Helper()
	ids := func(all map[string][]s3test.Version) map[string]string {
		text := map[string]string{}
		for key, versions := range all {
			for _, v := range versions {
				text[key] += fmt.Sprintf("%s %q %t, ", v.ID, v.Content, v.IsMarker)
			}
		}
		return text
	}
	if got, want := ids(server.Versions()), ids(want); !maps.Equal(got, want) {
		t.Errorf("got the versions %q, want %q", got, want)
	}
}

func TestHideAFile(t *testing.T) {
	server := keeping(t)
	server.Put("a", "1")
	server.Put("a", "22")
	server.Put("a/b", "x")
	server.Put("ab", "x")
	h, size := shelfFor(t, server, "a", wire.File), int64(2)
	h.size = &size
	h.mustDelete()
	if want := (queue.Counted{Kind: wire.File, Objects: 1, Bytes: 2, Earlier: 1, EarlierBytes: 1}); h.counted != want {
		t.Errorf("got %+v, want %+v", h.counted, want)
	}
	wantVisible(t, server, "a/b", "x", "ab", "x")
	server.Put("a/c", "new")
	h.mustComeBack() // beside the folder, where it has been before
	h.wantWarnings()
	wantVisible(t, server, "a", "22", "a/b", "x", "a/c", "new", "ab", "x")
}

// The promise of the design for large folders, and that a pause stops in the middle of it.
func TestHideManyFiles(t *testing.T) {
	server := keeping(t)
	const n = 2100
	for i := range n {
		server.Put(fmt.Sprintf("d/%05d", i), "x")
	}
	h := shelfFor(t, server, "d", wire.Folder)
	h.stop = make(chan struct{})
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			close(h.stop)
		}
		return s3test.None
	})
	if err := h.call(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if left := len(server.Objects()); left != n-1000 {
		t.Errorf("%d are left", left)
	}
	if got, want := server.Requests(), map[string]int{"ListObjectVersions": 3, "GetBucketVersioning": 1, "DeleteObjects": 1}; !maps.Equal(got, want) {
		t.Errorf("got the requests %v, want %v", got, want)
	}
	server.Fail(nil)
	h.stop = nil
	h.mustDelete() // at once, because every request had an answer
	h.wantWarnings()
	wantVisible(t, server)
	// A list has the markers too.
	if got, want := server.Requests(), map[string]int{"ListObjectVersions": 4 + 5, "GetBucketVersioning": 2, "DeleteObjects": 2}; !maps.Equal(got, want) {
		t.Errorf("got the requests %v, want %v", got, want)
	}
	h.mustComeBack()
	if got, want := server.Requests(), map[string]int{"ListObjectVersions": 5 + 3, "DeleteObjects": 3}; !maps.Equal(got, want) {
		t.Errorf("got the requests %v, want %v", got, want)
	}
	if left := len(server.Objects()); left != n {
		t.Errorf("%d are back", left)
	}
}

func TestHideRefuses(t *testing.T) {
	size := int64(7)
	most := mostObjects
	defer func() { mostObjects = most }()
	mostObjects = 3
	for name, c := range map[string]struct {
		keys  []string
		kind  wire.EntryKind
		size  *int64
		deny  string
		alone bool // the bucket keeps no versions of names with a slash at the end
		code  wire.Code
		text  string
	}{
		"nothing there":            {kind: wire.File, code: wire.CodePathNotFound, text: `"d" does not exist`},
		"only a folder":            {keys: []string{"d/a"}, kind: wire.File, code: wire.CodePathNotFound, text: `"d" does not exist`},
		"only a file":              {keys: []string{"d", "da/b"}, kind: wire.Folder, code: wire.CodePathNotFound, text: `"d" does not exist`},
		"both":                     {keys: []string{"d", "d/a"}, code: wire.CodeChanged, text: `there is a file and a folder with the name "d"`},
		"another size":             {keys: []string{"d"}, kind: wire.File, size: &size, code: wire.CodeChanged, text: `"d" was changed`},
		"two dots":                 {keys: []string{"d/a", "d/../x"}, code: wire.CodeCannotMove, text: `"d/../x" has a name`},
		"a dot at the end":         {keys: []string{"d/a/."}, code: wire.CodeCannotMove, text: `"d/a/." has a name`},
		"no XML":                   {keys: []string{"d/a\x01"}, code: wire.CodeCannotMove, text: `cannot be sent to the service`},
		"content behind a slash":   {keys: []string{"d/a", "d/x/"}, alone: true, code: wire.CodeCannotMove, text: `"d/x/" is a file with a slash at the end of its name`},
		"a trash":                  {keys: []string{"d/x/.filebridge-trash/" + operation + "/a"}, code: wire.CodeCannotMove, text: `"d" holds things that were deleted before`},
		"too many":                 {keys: []string{"d/1", "d/2", "d/3", "d/4"}, code: wire.CodeCannotMove, text: `"d" has more than 3 files`},
		"no right to list":         {keys: []string{"d/1"}, deny: "s3:ListBucketVersions", code: wire.CodeRemoteDenied, text: `this key may not list them (s3:ListBucketVersions)`},
		"no right to delete":       {keys: []string{"d/1"}, deny: "s3:DeleteObject", code: wire.CodeRemoteDenied, text: `the service refuses to delete "d/1", so nothing was deleted: the server says "`},
		"no right to see versions": {keys: []string{"d/1"}, deny: "s3:GetBucketVersioning", text: "AccessDenied"},
	} {
		t.Run(name, func(t *testing.T) {
			server := keeping(t, func(w *s3test.Switches) { w.Denies, w.NoFolderVersions = []string{c.deny}, c.alone })
			for _, key := range c.keys {
				server.Put(key, "x")
			}
			before := server.Versions()
			h := shelfFor(t, server, "d", c.kind)
			h.size = c.size
			err := h.call(t.Context())
			if c.code == "" {
				if err == nil || !strings.Contains(err.Error(), c.text) {
					t.Errorf("got %v", err)
				}
			} else {
				wantsNothing(t, err, c.code, c.text)
			}
			wantVersions(t, server, before)
			if n := server.Requests()["DeleteObjects"]; n > 0 && c.deny != "s3:DeleteObject" {
				t.Errorf("%d deletions were sent", n)
			}
		})
	}

	// The marker of a trash with nothing in it is no reason, and what was deleted there by versions is not there.
	server := keeping(t)
	server.Put("d/.filebridge-trash/", "")
	server.Put("d/.filebridge-trash/a/b", "x")
	server.Delete("d/.filebridge-trash/a/b")
	shelfFor(t, server, "d", wire.Folder).mustDelete()
	wantVisible(t, server)
}

// Without a way back, nothing is deleted. A deletion that has begun goes on.
func TestHideWithoutAWayBack(t *testing.T) {
	server := keeping(t)
	server.Put("a", "x")
	s := &bucket{noWayBack: true}
	err := New(runtime).hide(t.Context(), s, "a", "a", queue.Relocation{ID: "x", From: "a", Phase: queue.PhaseRemove}, queue.Relocating{})
	wantsNothing(t, err, wire.CodeRemoteDenied, "this key may not bring them back (s3:DeleteObjectVersion)")
	for _, r := range []queue.Relocation{{ID: "x", From: "a", To: "b", Phase: queue.PhaseRemove}, {ID: "x", Phase: queue.PhaseRemove}, {ID: "x", From: "a", Phase: queue.PhaseCopy}} {
		if err := New(runtime).hideIn(t.Context(), s, "a", "a", r, queue.Relocating{}); wire.CodeOf(err) != wire.CodeInternal {
			t.Errorf("%+v: got %v", r, err)
		}
	}
}

// Somebody writes a file right before the request that hides it, or adds one.
func TestHideWhatIsNewer(t *testing.T) {
	for _, ignores := range []bool{false, true} {
		t.Run(fmt.Sprint(ignores), func(t *testing.T) {
			server := keeping(t, func(w *s3test.Switches) { w.IgnoresDeleted = ignores })
			server.Put("d/a", "old")
			server.Put("d/b", "b")
			h := shelfFor(t, server, "d", wire.Folder)
			isFirst := true
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" && isFirst {
					isFirst = false
					server.Put("d/a", "newer")
					server.Put("d/c", "c")
				}
				return s3test.None
			})
			h.mustDelete()
			if ignores {
				h.wantWarnings(`"d/a" was changed while it was deleted, and the new version is in the trash.`, `"d" was deleted, but 1 file is still at the old place, because somebody has added or changed something meanwhile. The first one is "d/c".`)
				wantVisible(t, server, "d/c", "c")
			} else {
				h.wantWarnings(`"d" was deleted, but 2 files are still at the old place, because somebody has added or changed something meanwhile. The first one is "d/a".`)
				wantVisible(t, server, "d/a", "newer", "d/c", "c")
			}
			h.mustComeBack()
			wantVisible(t, server, "d/a", "newer", "d/b", "b", "d/c", "c")
			h.wantWarnings()
		})
	}

	// The program has deleted the old one first, as many do. So another marker is right above that.
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresDeleted = true })
	server.Put("a", "old")
	h := shelfFor(t, server, "a", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.Delete("a")
			server.Put("a", "newer")
		}
		return s3test.None
	})
	h.mustDelete()
	server.Fail(nil)
	h.wantWarnings(`"a" was changed while it was deleted, and the new version is in the trash.`)
	h.mustComeBack()
	wantVisible(t, server, "a", "newer")

	// If that is all there is, nothing was deleted.
	server = keeping(t)
	server.Put("a", "old")
	h = shelfFor(t, server, "a", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.Put("a", "newer")
		}
		return s3test.None
	})
	wantsNothing(t, h.call(t.Context()), wire.CodeChanged, `"a" was changed meanwhile, so it was not deleted`)
	wantVisible(t, server, "a", "newer")
}

// When a thing comes back and something newer has its name, nothing is replaced, and nothing is lost.
func TestBackBesideSomethingNewer(t *testing.T) {
	server := keeping(t)
	for _, key := range []string{"d/a.txt", "d/b.txt", "d/c.txt", "d/same.txt", "d/shown.txt"} {
		server.Put(key, "old "+key)
	}
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.Put("d/a.txt", "new")
	server.Put("d/a (2).txt", "new too")
	server.Put("d/a (3).txt/x", "a folder")
	server.Put("d/b.txt", "new, and deleted again")
	server.Delete("d/b.txt")
	server.Put("d/same.txt", "old d/same.txt")
	server.DeleteVersion("d/shown.txt", server.Versions()["d/shown.txt"][0].ID) // another program has brought it back
	server.Put("d/more", "more")
	want := []string{"d/a.txt", "new", "d/a (2).txt", "new too", "d/a (3).txt/x", "a folder", "d/a (4).txt", "old d/a.txt",
		"d/b.txt", "old d/b.txt", "d/c.txt", "old d/c.txt", "d/same.txt", "old d/same.txt", "d/shown.txt", "old d/shown.txt", "d/more", "more"}
	parts := h.parts
	h.mustComeBack()
	h.wantWarnings(`"d/a.txt" exists again, so the old one came back as "d/a (4).txt".`)
	wantVisible(t, server, want...)
	if n := len(server.Versions()["d/same.txt"]); n != 3 {
		t.Errorf("d/same.txt has %d versions and markers, want 3, because nobody has copied it", n)
	}
	// A call that does not know how the last one has ended finds the copy.
	h.begun, h.parts = true, parts
	if err := h.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantVisible(t, server, want...)
}

// In an encrypted folder the layer makes the new name. The server writes a folder of that name in another way, and it is taken all the same.
// Here the names can be read, and those of files have an ending.
func TestBackBesideInAnEncryptedFolder(t *testing.T) {
	server := keeping(t)
	server.Put("d/a.txt.bin", "old")
	server.Put("d/theirs.txt", "old")
	h := shelfFor(t, server, "d", wire.Folder)
	h.beside = func(name string, number int, fits func(string) bool) (file, folder string, err error) {
		if !fits(strings.Repeat("x", longestKey-len("d/"))) || fits(strings.Repeat("x", longestKey-1)) {
			t.Error("a name fits if the whole key has at most 1,024 bytes")
		}
		plain, isOurs := strings.CutSuffix(name, ".bin")
		if !isOurs {
			return "", "", nil
		}
		folder = queue.Numbered(plain, true, number)
		return folder + ".bin", folder, nil
	}
	h.mustDelete()
	server.Put("d/a.txt.bin", "new")
	server.Put("d/theirs.txt", "new")
	server.Put("d/a (2).txt/b.bin", "in a folder")
	server.Put("d/a (3).txt", "of somebody else") // which does not hide the folder with the same name
	server.Put("d/a (3).txt/b.bin", "in a folder")
	server.Put("d/a (4).txt", "of somebody else") // whose name takes none of ours
	h.mustComeBack()
	wantVisible(t, server, "d/a.txt.bin", "new", "d/a (2).txt/b.bin", "in a folder", "d/a (3).txt", "of somebody else", "d/a (3).txt/b.bin", "in a folder",
		"d/a (4).txt", "of somebody else", "d/a (4).txt.bin", "old", "d/theirs.txt", "new", "d/theirs (2).txt", "old")
}

// Names that are too long can all become the same one with a number. No file is gone then, and none comes back twice, although the server
// replaces what has the name of a copy, as MinIO does. Nobody asks for all numbers once more for each file.
func TestBackBesideWithOneNameForAll(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresNew = true })
	const n = 4 * atOnce
	want := []string{}
	write := func(content string) {
		for i := range n {
			server.Put(fmt.Sprintf("d/%02d", i), fmt.Sprintf("%s %02d", content, i))
			want = append(want, fmt.Sprintf("%s %02d", content, i))
		}
	}
	write("old")
	h := shelfFor(t, server, "d", wire.Folder)
	h.beside = func(_ string, number int, _ func(string) bool) (file, folder string, err error) {
		return fmt.Sprintf("cut (%d)", number), "", nil
	}
	h.mustDelete()
	write("new")
	// All copies of the first turn arrive before one of them is made. The last one is made too, but its answer says something else.
	var copies atomic.Int32
	all := make(chan struct{})
	server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		if r.Operation != "CopyObject" {
			return s3test.None
		}
		number := copies.Add(1)
		if number == atOnce {
			close(all)
		}
		awaits(t, "the other copies", all)
		if number == atOnce {
			from, _, _ := strings.Cut(r.HTTP.Header.Get("X-Amz-Copy-Source"), "?")
			server.Put(r.Key, "old "+from[len(from)-2:])
			return s3test.Conflict
		}
		return s3test.None
	})
	lists, parts := server.Requests()["ListObjectsV2"], h.parts
	h.mustComeBack()
	if lists = server.Requests()["ListObjectsV2"] - lists; lists > 5*n {
		t.Errorf("%d lists for %d files", lists, n)
	}
	h.begun, h.parts = true, parts // a call that does not know how the last one has ended
	if err := h.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Values(server.Objects())); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("there are %d files with %d contents, want %d", len(got), len(slices.Compact(got)), len(want))
	}
}

// An upload is about to get the new name, and the server replaces what has it.
func TestBackBesideAnUpload(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresNew = true })
	server.Put("root/d/a.txt", "old")
	h := shelfFor(t, server, "root/d", wire.Folder)
	h.path = "d"
	h.mustDelete()
	server.Put("root/d/a.txt", "new")
	leave, err := h.files.reserve(t.Context(), h.at, "d/a (2).txt") // as Commit does it
	if err != nil {
		t.Fatal(err)
	}
	isBack := make(chan error, 1)
	h.isBack, h.begun = true, false
	go func() { isBack <- h.call(t.Context()) }()
	eventually(t, "the way back", func() bool {
		return len(isBack) > 0 || h.files.calls(&target{id: h.at}, "d/a (2).txt") > 1
	})
	server.Put("root/d/a (2).txt", "of the upload")
	leave()
	if err := <-isBack; err != nil {
		t.Fatal(err)
	}
	wantVisible(t, server, "root/d/a.txt", "new", "root/d/a (2).txt", "of the upload", "root/d/a (3).txt", "old")
}

// Somebody writes the name of a file right before the request that takes its marker away. So nobody has seen the old one, and
// it comes back beside the new one.
func TestBackBelowWhatCameFirst(t *testing.T) {
	server := keeping(t)
	server.Put("d/a.txt", "old")
	server.Put("d/b.txt", "of b")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" && server.Objects()["d/a.txt"] == "" {
			server.Put("d/a.txt", "new")
		}
		return s3test.None
	})
	h.mustComeBack()
	h.wantWarnings(`"d/a.txt" exists again, so the old one came back as "d/a (2).txt".`)
	wantVisible(t, server, "d/a.txt", "new", "d/a (2).txt", "old", "d/b.txt", "of b")
}

// A folder has got the name of a deleted file. That has the name then, as everywhere, so the file comes back beside it.
func TestBackBesideANewFolder(t *testing.T) {
	server := keeping(t)
	server.Put("report.txt", "old")
	h := shelfFor(t, server, "report.txt", wire.File)
	h.mustDelete()
	server.Put("report.txt/notes", "new")
	server.Put("report (2).txt/x", "a folder too")
	h.isBack, h.begun = true, false
	for range 2 { // the second call does not know how the first one has ended
		if err := h.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		h.wantWarnings(`A folder has the name "report.txt", so the file came back as "report (3).txt".`)
		wantVisible(t, server, "report.txt/notes", "new", "report (2).txt/x", "a folder too", "report (3).txt", "old")
	}

	server = keeping(t)
	for _, key := range []string{"d/a", "d/b", "d/c", "d/c/x", "d/e", "d/e/x", "d/f/", "d/f/x", "d/g/h"} {
		server.Put(key, strings.TrimSuffix("old "+key, "old d/f/"))
	}
	server.Set(func(w *s3test.Switches) { w.Protected = []string{"d/e/x"} }) // so it stays, and the file beside it goes
	h = shelfFor(t, server, "d", wire.Folder)
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `"d/e/x"`)
	server.Put("d/a/x", "new")
	server.Put("d/b/", "")     // a folder with nothing in it
	server.Put("d/c/y", "new") // this folder and the file were deleted together
	server.Put("d/f//y", "new")
	server.Put("d/g/x", "new")
	server.Put("d/g/h/x", "new, and deleted again")
	server.Delete("d/g/h/x")
	h.mustComeBack()
	h.wantWarnings(`A folder has the name "d/a", so the file came back as "d/a (2)".`, `A folder has the name "d/b", so the file came back as "d/b (2)".`)
	wantVisible(t, server, "d/a/x", "new", "d/a (2)", "old d/a", "d/b/", "", "d/b (2)", "old d/b", "d/c", "old d/c", "d/c/x", "old d/c/x", "d/c/y", "new",
		"d/e", "old d/e", "d/e/x", "old d/e/x", "d/f/", "", "d/f/x", "old d/f/x", "d/f//y", "new", "d/g/h", "old d/g/h", "d/g/x", "new")
}

// In an encrypted folder whose names can be read, the folder has another name at the server than the file, and the user sees one. The name of a
// file can come before that of its folder or after it, with whatever is behind it there.
func TestBackBesideANewFolderInAnEncryptedFolder(t *testing.T) {
	const byNow, atServer = `A folder has the name "d/a%s", so the file came back as "d/a (2)%[1]s".`, `At the server, a folder has the name of "d/a%s", so the file came back as "d/a (2)%[1]s".`
	for _, ending := range []string{".bin", "~"} {
		named := func(name string, number int, _ func(string) bool) (file, folder string, err error) {
			folder = queue.Numbered(strings.TrimSuffix(name, ending), true, number)
			return folder + ending, folder, nil
		}
		for name, c := range map[string]struct {
			before, after []string // what there is besides the file when it is deleted, and when it comes back
			warning       string
		}{
			"a new folder":                     {nil, []string{"d/a/x"}, byNow},
			"a new one with nothing in it":     {nil, []string{"d/a/"}, byNow},
			"the folder was there":             {[]string{"d/a/x"}, []string{"d/a/y"}, ""},
			"another one at the server":        {nil, []string{"d/a" + ending + "/x"}, atServer},
			"that one was there":               {[]string{"d/a" + ending + "/x"}, []string{"d/a" + ending + "/y"}, ""},
			"both are new":                     {nil, []string{"d/a/x", "d/a" + ending + "/x"}, byNow},
			"a file of somebody else":          {nil, []string{"d/a"}, ""},
			"a folder that has gone meanwhile": {nil, nil, ""},
		} {
			for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
				t.Run(fmt.Sprintf("%s, %s, %s", name, ending, kind), func(t *testing.T) {
					server := keeping(t)
					file := "d/a" + ending
					server.Put(file, "old")
					for _, key := range c.before {
						server.Put(key, "before")
					}
					h := shelfFor(t, server, map[wire.EntryKind]string{wire.File: file, wire.Folder: "d"}[kind], kind)
					h.beside, h.twin = named, func(name string) string { return strings.TrimSuffix(name, ending) }
					h.mustDelete()
					want := []string{}
					for _, key := range c.after {
						server.Put(key, "new")
						want = append(want, key, "new")
					}
					for _, key := range c.before {
						want = append(want, key, "before")
					}
					h.isBack, h.begun = true, false
					for range 2 { // the second call does not know how the first one has ended
						if err := h.call(t.Context()); err != nil {
							t.Fatal(err)
						}
						if c.warning == "" {
							h.wantWarnings()
							wantVisible(t, server, append(want, file, "old")...)
							continue
						}
						h.wantWarnings(fmt.Sprintf(c.warning, ending))
						wantVisible(t, server, append(want, "d/a (2)"+ending, "old")...)
					}
				})
			}
		}
	}
}

// The file needs a copy only because of the folder. So if there can be none, the user reads what stands in the way.
func TestBackBesideANewFolderWithoutACopy(t *testing.T) {
	const advice = `; a folder has this name by now, so it needs a copy; give that folder another name, and it comes back without one`
	for name, c := range map[string]struct {
		denies string
		code   wire.Code
		text   string
	}{
		"nobody may read it":  {"s3:GetObjectVersion", wire.CodeRemoteDenied, `(s3:GetObjectVersion, s3:PutObject); it stays in the trash, and nothing is lost`},
		"nobody may write it": {"s3:PutObject", wire.CodeRemoteDenied, `(s3:GetObjectVersion, s3:PutObject); it stays in the trash, and nothing is lost`},
		"it is archived":      {"", wire.CodeCannotMove, `is archived and cannot be copied, so it stays in the trash; restore it first with the console of the service`},
	} {
		for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
			t.Run(name+", "+string(kind), func(t *testing.T) {
				server := keeping(t)
				server.Put("d/report", "old")
				if c.denies == "" {
					server.Change("d/report", func(v *s3test.Version) { v.IsAsleep = true })
				}
				h := shelfFor(t, server, map[wire.EntryKind]string{wire.File: "d/report", wire.Folder: "d"}[kind], kind)
				h.mustDelete()
				server.Put("d/report/notes", "new")
				server.Set(func(w *s3test.Switches) { w.Denies = []string{c.denies} })
				h.isBack, h.begun = true, false
				err := h.call(t.Context())
				wantsNothing(t, err, c.code, c.text+advice)
				wantsNothing(t, err, c.code, `"d/report"`)
				wantVisible(t, server, "d/report/notes", "new")
				h.twin, h.begun = func(string) string { return "another" }, false // which is not there, and somebody tries it once more
				wantsNothing(t, h.call(t.Context()), c.code, strings.Replace(c.text+advice, "a folder has this name", "at the server, a folder has the name of this file", 1))
				h.twin = nil

				server.Put("d/other/notes", "new")
				server.Delete("d/report/notes")
				h.mustComeBack()
				h.wantWarnings()
				wantVisible(t, server, "d/report", "old", "d/other/notes", "new")
			})
		}
	}
}

// What this call has shown again belongs to everybody. If somebody changes it before the end, nobody misses the old one.
func TestBackAndThenChanged(t *testing.T) {
	server := keeping(t)
	server.Put("d/a", "old a")
	server.Put("d/b", "old b")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.Put("d/b", "new b")
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "CopyObject" { // there was a list after the marker of the other one had gone
			server.Put("d/a", "new a")
		}
		return s3test.None
	})
	server.Requests()
	h.s = &slowly{versioned: h.s}
	h.mustComeBack()
	h.wantWarnings(`"d/b" exists again, so the old one came back as "d/b (2)".`)
	wantVisible(t, server, "d/a", "new a", "d/b", "new b", "d/b (2)", "old b")

	// The same if the deletion was given up before it has hidden anything.
	server.Put("e", "old")
	h = shelfFor(t, server, "e", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetBucketVersioning" {
			return s3test.Busy
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil || !h.begun {
		t.Fatalf("got %v", err)
	}
	server.Fail(nil)
	server.Put("e", "new")
	h.runsForLong()
	h.mustComeBack()
	h.wantWarnings()
	if _, isThere := server.Objects()["e (2)"]; isThere {
		t.Error("nobody has deleted the old one, and it is there again")
	}
}

// slowly is a bucket that has no time for the first copy, so another look comes before the second one.
type slowly struct {
	versioned
	copies atomic.Int32
}

func (s *slowly) copy(ctx context.Context, from stored, to string, saved func(string) error) (stored, error) {
	if s.copies.Add(1) == 1 {
		return stored{}, queue.ErrExists
	}
	return s.versioned.copy(ctx, from, to, saved)
}

// The marker has hidden something newer, and the deletion was given up before it saw that.
func TestBackAfterADeletionWasGivenUp(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresDeleted = true })
	server.Put("a", "old")
	h := shelfFor(t, server, "a", wire.File)
	isSent := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if isSent {
			return s3test.Denied
		}
		if isSent = r.Operation == "DeleteObjects"; isSent {
			server.Put("a", "newer")
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil {
		t.Fatal("the deletion has come to its end")
	}
	server.Fail(nil)
	h.mustComeBack()
	wantVisible(t, server, "a", "newer")
}

// The same with a request that comes so late that nobody has an answer to it.
func TestBackAfterALateDeletionOfSomethingNewer(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresDeleted = true })
	server.Put("a", "old")
	h := shelfFor(t, server, "a", wire.File)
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
	server.Put("a", "newer")
	h.isBack, h.begun = true, false
	if err := h.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v, want ErrAtWork", err)
	}
	later(h.files, server)
	wantVisible(t, server)
	h.mustComeBack()
	wantVisible(t, server, "a", "newer")
}

// Somebody has deleted it right before the request, and the deletion was given up before it saw that. So there are two markers.
func TestBackFromBehindTwoMarkers(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresDeleted = true })
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File)
	isSent := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if isSent {
			return s3test.Denied
		}
		if isSent = r.Operation == "DeleteObjects"; isSent {
			server.Delete("a")
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil {
		t.Fatal("the deletion has come to its end")
	}
	server.Fail(nil)
	h.mustComeBack()
	wantVisible(t, server, "a", "x")
}

// Somebody deletes the marker with which a page of the list has ended. Then the next page does not have what is below it.
func TestBackWithAHoleInTheList(t *testing.T) {
	server := keeping(t)
	server.Put("d/a", "a")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.Delete("d/a")
	server.Set(func(w *s3test.Switches) { w.Page = 1 })
	n := 0
	server.Fail(func(r s3test.Request) s3test.Fault {
		if n++; r.Operation == "ListObjectVersions" && n == 2 {
			server.DeleteVersion("d/a", server.Versions()["d/a"][0].ID)
		}
		return s3test.None
	})
	h.mustComeBack()
	h.wantWarnings()
	wantVisible(t, server, "d/a", "a")
}

// Another program has brought it back and written it anew, and then that was deleted. So nothing is there to see.
func TestBackBelowALaterDeletion(t *testing.T) {
	server := keeping(t)
	server.Put("a", "1")
	first, second := shelfFor(t, server, "a", wire.File), shelfFor(t, server, "a", wire.File)
	first.mustDelete()
	server.DeleteVersion("a", server.Versions()["a"][0].ID)
	server.Put("a", "2")
	second.mustDelete()
	first.mustComeBack()
	wantVisible(t, server, "a", "1")
	second.mustComeBack()
	second.wantWarnings(`"a" exists again, so the old one came back as "a (2)".`)
	wantVisible(t, server, "a", "1", "a (2)", "2")
}

// Markers of others right above the version go too, because the user wants to see it.
func TestBackBelowOtherMarkers(t *testing.T) {
	server := keeping(t)
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	server.Delete("a")
	server.Delete("a")
	h.mustComeBack()
	wantVisible(t, server, "a", "x")
	if n := len(server.Versions()["a"]); n != 1 {
		t.Errorf("there are %d versions and markers, want 1", n)
	}
}

// The rules of the bucket have deleted what was hidden.
func TestBackWithoutTheVersion(t *testing.T) {
	server := keeping(t)
	server.Put("d/a", "a")
	server.Put("d/b", "b")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.DeleteVersion("d/a", server.Versions()["d/a"][1].ID)
	h.mustComeBack()
	h.wantWarnings(`"d/a" is not in the bucket any more: its rules, another program or an earlier try to empty the trash have deleted it for good.`)
	wantVisible(t, server, "d/b", "b")

	// Without an id of its own, another version has taken its place.
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Never })
	server.Put("d/n", "from before the time of the versions")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	h = shelfFor(t, server, "d/n", wire.File)
	h.mustDelete()
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
	server.Put("d/n", "new")
	server.DeleteVersion("d/n", server.Versions()["d/n"][1].ID)
	h.isBack, h.begun = true, false
	wantsNothing(t, h.call(t.Context()), wire.CodePathNotFound, `"d/n" is not in the bucket any more`)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })

	server.Put("d/c", "c")
	h = shelfFor(t, server, "d/c", wire.File)
	h.mustDelete()
	server.DeleteVersion("d/c", server.Versions()["d/c"][1].ID)
	h.isBack, h.begun = true, false
	wantsNothing(t, h.call(t.Context()), wire.CodePathNotFound, `"d/c" is not in the bucket any more: its rules, another program or an earlier try to empty the trash have deleted it for good`)
}

// The version is gone, but there is an older one. Nobody has deleted that, so it stays hidden.
func TestBackIsNoOlderVersion(t *testing.T) {
	server := keeping(t)
	for _, key := range []string{"d/a", "d/b"} {
		server.Put(key, "draft")
		server.Put(key, "final")
	}
	h, single := shelfFor(t, server, "d", wire.Folder), shelfFor(t, server, "d/a", wire.File)
	single.mustDelete()
	server.DeleteVersion("d/a", server.Versions()["d/a"][1].ID)
	before := server.Versions()
	single.isBack, single.begun = true, false
	wantsNothing(t, single.call(t.Context()), wire.CodePathNotFound, `"d/a" is not in the bucket any more: its rules, another program or an earlier try to empty the trash have deleted it for good`)
	wantVersions(t, server, before)

	server.Put("d/a", "draft")
	server.Put("d/a", "final")
	h.mustDelete()
	server.DeleteVersion("d/a", server.Versions()["d/a"][1].ID)
	h.mustComeBack()
	h.wantWarnings(`"d/a" is not in the bucket any more`)
	wantVisible(t, server, "d/b", "final")
}

// In a bucket that has stopped to keep versions, everything new has the id "null". So it would replace what was hidden with
// that id, and that can be the only copy of something in the trash.
func TestBackReplacesNothingThatIsHidden(t *testing.T) {
	never, enabled := func(w *s3test.Switches) { w.Versions = s3test.Never }, func(w *s3test.Switches) { w.Versions = s3test.Enabled }
	suspended := func(w *s3test.Switches) { w.Versions = s3test.Suspended }
	server := s3test.Start(t)
	server.Set(never)
	server.Put("a (2).txt", "from long ago")
	server.Put("b", "from long ago")
	server.Set(enabled)
	hidden := shelfFor(t, server, "a (2).txt", wire.File)
	hidden.mustDelete()
	server.Put("a.txt", "old")
	h := shelfFor(t, server, "a.txt", wire.File)
	h.mustDelete()
	server.Put("a.txt", "new")
	server.Set(suspended)
	h.mustComeBack()
	h.wantWarnings(`"a.txt" exists again, so the old one came back as "a (3).txt".`)
	hidden.mustComeBack()
	wantVisible(t, server, "a.txt", "new", "a (2).txt", "from long ago", "a (3).txt", "old", "b", "from long ago")

	// Its own old name. Between the two, another program has brought it back and written it anew.
	server.Set(enabled)
	first, second := shelfFor(t, server, "b", wire.File), shelfFor(t, server, "b", wire.File)
	first.mustDelete()
	server.Put("b", "2")
	second.mustDelete()
	server.Put("b", "3")
	server.Delete("b")
	server.Set(suspended)
	second.isBack, second.begun = true, false
	before := server.Versions()
	wantsNothing(t, second.call(t.Context()), wire.CodeCannotMove, `"b" stays in the trash, and nothing is lost: this bucket does not keep versions any more, and it would delete an older file with the same name for good`)
	wantVersions(t, server, before)
	server.Set(enabled)
	second.mustComeBack()
	first.mustComeBack()
	first.wantWarnings(`"b" exists again, so the old one came back as "b (2)".`)
	if got := server.Objects(); got["b"] != "2" || got["b (2)"] != "from long ago" {
		t.Errorf("got %q", got)
	}
}

// liar is a bucket that says of each copy that it is made, or that something has its name. only is the one key for which it
// does that, if it is not empty.
type liar struct {
	versioned
	only   string
	says   error
	copies atomic.Int32
}

func (l *liar) copy(ctx context.Context, from stored, to string, saved func(string) error) (stored, error) {
	if l.only != "" && from.key != l.only {
		return l.versioned.copy(ctx, from, to, saved)
	}
	l.copies.Add(1)
	return stored{key: to, etag: from.etag, size: from.size}, l.says
}

// Only a list says whether something is back.
func TestBackByACopyThatNobodyHasMade(t *testing.T) {
	for name, isTaken := range map[string]bool{"to its old name": false, "beside it": true} {
		t.Run(name, func(t *testing.T) {
			server := keeping(t)
			server.Put("a.txt", "old")
			h := shelfFor(t, server, "a.txt", wire.File)
			h.mustDelete()
			server.Put("a.txt", "new")
			want := []string{"a.txt", "new", "a (2).txt", "old"}
			if !isTaken {
				server.Delete("a.txt")
				want = []string{"a.txt", "old"}
			}
			good := h.s
			h.s, h.isBack, h.begun = &liar{versioned: good}, true, false
			wantsPart(t, h.call(t.Context()), wire.CodeRemoteError, `"a.txt" stays in the trash, and nothing is lost: the service says that it has brought it back, and does not show it`)
			h.wantWarnings()
			h.s = good
			h.mustComeBack()
			wantVisible(t, server, want...)
		})
	}
}

// One that does not come back is no reason for the others to stay.
func TestBackOfAllOthers(t *testing.T) {
	server := keeping(t)
	const n = 2 * atOnce
	write := func(content string) {
		for i := range n {
			server.Put(fmt.Sprintf("d/%02d", i), content)
		}
	}
	write("old")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	write("new")
	good := h.s
	h.s, h.isBack, h.begun = &liar{versioned: good, only: "d/00"}, true, false
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteError, `"d/00" stays in the trash, and nothing is lost: the service says that it has brought it back`)
	if there := len(server.Objects()); there != n+n-1 || len(h.warned) != n-1 {
		t.Errorf("%d files are there with %d warnings, want %d and %d", there, len(h.warned), n+n-1, n-1)
	}
	h.s = good
	h.mustComeBack()
	if there := len(server.Objects()); there != n+n {
		t.Errorf("%d files are there, want %d", there, n+n)
	}
}

// The answer that a condition was not kept can be about the new name or about the version that is copied.
func TestBackEndsAfterRefusedCopies(t *testing.T) {
	// The version has no id of its own, and somebody replaces it right before the copy.
	server := s3test.Start(t)
	server.Put("a", "old")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	server.Put("a", "newer")
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "CopyObject" {
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
			server.Put("a", "newest")
		}
		return s3test.None
	})
	h.isBack, h.begun = true, false
	wantsPart(t, h.call(t.Context()), wire.CodeChanged, `"a" is not in the bucket any more`)
	wantVisible(t, server, "a", "newest")

	// A server that says it every time.
	server = keeping(t)
	server.Put("a", "old")
	h = shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	server.Put("a", "new")
	l := &liar{versioned: h.s, says: queue.ErrExists}
	h.s, h.isBack, h.begun = l, true, false
	wantsPart(t, h.call(t.Context()), wire.CodeChanged, `"a" was changed again and again while it was put back`)
	if n := l.copies.Load(); n > hideRounds {
		t.Errorf("%d copies were sent", n)
	}
	wantVisible(t, server, "a", "new")
}

// The name of a single file, and the longest one that there can be.
func TestBackOfAFileBesideSomethingNewer(t *testing.T) {
	for key, want := range map[string]string{
		"notes.txt":                                 "notes (2).txt",
		"a" + strings.Repeat("\u6f22", 341):         "a" + strings.Repeat("\u6f22", 339) + " (2)",
		"in/" + strings.Repeat("\u6f22", 340) + ".": "in/" + strings.Repeat("\u6f22", 338) + " (2).",
	} {
		server := keeping(t)
		server.Put(key, "old")
		h := shelfFor(t, server, key, wire.File)
		h.mustDelete()
		server.Put(key, "new")
		h.mustComeBack()
		wantVisible(t, server, key, "new", want, "old")
		h.wantWarnings(fmt.Sprintf("%q exists again, so the old one came back as %q.", key, want))
	}
}

// MinIO keeps no versions of the markers of folders.
func TestHideFoldersWithoutVersions(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.NoFolderVersions = true })
	server.Put("d/", "")
	server.Put("d/empty/", "")
	server.Put("d/a", "a")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	h.wantWarnings()
	wantVisible(t, server)
	h.mustComeBack()
	h.wantWarnings()
	wantVisible(t, server, "d/", "", "d/empty/", "", "d/a", "a")
	if kind := server.Versions()["d/empty/"][0].Header.Get("Content-Type"); kind != "application/x-directory" {
		t.Errorf("the marker of the folder has the type %q", kind)
	}
}

// The marker of a folder is made like a new folder: with the options of the connection, and also where the server does not
// know the condition. If the key may not write, the files come back all the same.
func TestBackMakesTheMarkerLikeANewFolder(t *testing.T) {
	g, f := storeWithFront(t, map[string]string{"acl": "bucket-owner-full-control", "server_side_encryption": "AES256", "requester_pays": "true"})
	f.server.Set(func(w *s3test.Switches) { w.Versions, w.NoFolderVersions = s3test.Enabled, true })
	f.server.Put("d/", "")
	f.server.Put("d/a", "a")
	f.server.Put("d/b", "old")
	q := relocates(t, g, f.server, "d", "", wire.Folder)
	q.r.Way, q.r.Phase = wire.WayVersions, queue.PhaseRemove
	if err := q.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.server.Put("d/b", "new")
	back := func(answer func(w http.ResponseWriter, r *http.Request) bool) error {
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			return r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/d/") && answer(w, r)
		})
		b := relocates(t, g, f.server, "", "d", "")
		b.r.Way, b.r.Phase, b.r.Begun, b.parts, b.files = wire.WayVersions, queue.PhaseRemove, true, q.parts, q.files
		err := b.call(t.Context())
		wantReadable(t, err)
		return err
	}
	says := func(w http.ResponseWriter, status int, code string) bool {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
		return true
	}
	for status, want := range map[int]string{
		http.StatusForbidden:      `the bucket does not let this key bring "d/" back (s3:PutObject)`,
		http.StatusNotImplemented: `"d/" stays in the trash, and nothing is lost: the server says`,
	} {
		err := back(func(w http.ResponseWriter, _ *http.Request) bool {
			return says(w, status, map[int]string{http.StatusForbidden: "AccessDenied", http.StatusNotImplemented: "NotImplemented"}[status])
		})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
		wantVisible(t, f.server, "d/a", "a", "d/b", "new", "d/b (2)", "old")
	}
	err := back(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("If-None-Match") != "" {
			return says(w, http.StatusNotImplemented, "NotImplemented")
		}
		for name, want := range map[string]string{"x-amz-acl": "bucket-owner-full-control", "x-amz-server-side-encryption": "AES256", "x-amz-request-payer": "requester"} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s is %q, want %q", name, got, want)
			}
		}
		if r.Header.Get("Content-MD5") == "" {
			t.Error("the marker has no checksum")
		}
		return false
	})
	if err != nil {
		t.Error(err)
	}
	wantVisible(t, f.server, "d/", "", "d/a", "a", "d/b", "new", "d/b (2)", "old")
}

// The owner of the bucket suspends the versions, or the service says that it keeps them and does not.
func TestHideWithoutVersions(t *testing.T) {
	suspend := func(w *s3test.Switches) { w.Versions = s3test.Suspended }
	many := func(server *s3test.Server) {
		for i := range 1001 {
			server.Put(fmt.Sprintf("d/%05d", i), "x")
		}
	}

	server := keeping(t)
	many(server)
	h := shelfFor(t, server, "d", wire.Folder)
	asked := 0
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetBucketVersioning" {
			if asked++; asked == 2 {
				server.Set(suspend)
			}
		}
		return s3test.None
	})
	wantsPart(t, h.call(t.Context()), wire.CodeChanged, `the bucket does not keep versions any more, so nothing else of "d" was deleted`)
	if n := len(server.Objects()); n != 1 {
		t.Errorf("%d files are there, want 1", n)
	}
	h.wantWarnings()
	h.mustComeBack()
	if n := len(server.Objects()); n != 1001 {
		t.Errorf("%d files are there, want 1001", n)
	}

	// Between the question and the request. What is hidden behind a marker without an id can come back too.
	server.Fail(nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	h = shelfFor(t, server, "d", wire.Folder)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.Set(suspend)
		}
		return s3test.None
	})
	wantsPart(t, h.call(t.Context()), wire.CodeChanged, `the bucket does not keep versions any more`)
	if n := len(server.Objects()); n != 1 {
		t.Errorf("%d files are there, want 1", n)
	}
	h.mustComeBack()
	if n := len(server.Objects()); n != 1001 {
		t.Errorf("%d files are there, want 1001", n)
	}

	// The service says that it keeps versions, and does not. Nothing of the first request is hidden, so nothing else goes.
	server = keeping(t, func(w *s3test.Switches) { w.Versions = s3test.Never })
	many(server)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	h = shelfFor(t, server, "d", wire.Folder)
	server.Fail(func(r s3test.Request) s3test.Fault {
		server.Set(func(w *s3test.Switches) {
			if w.Versions = s3test.Enabled; r.Operation == "DeleteObjects" {
				w.Versions = s3test.Never
			}
		})
		return s3test.None
	})
	wantsNothing(t, h.call(t.Context()), wire.CodeChanged, `the bucket has stopped to keep versions just now, or another program has deleted something for good at the same moment, so 1,000 files are gone; nothing else of "d" was deleted after that; the first one is "d/00000"`)
	if n := server.Requests()["DeleteObjects"]; n != 1 {
		t.Errorf("%d deletions were sent, want 1", n)
	}
	h.wantNoRows()

	// Somebody else has deleted it for good, before the engine has begun anew.
	server = keeping(t)
	server.Put("a", "x")
	h = shelfFor(t, server, "a", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			return s3test.Busy
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil {
		t.Fatal("the service had no time, and nobody says so")
	}
	server.Fail(nil)
	server.DeleteVersion("a", server.Versions()["a"][0].ID)
	wantsNothing(t, h.call(t.Context()), wire.CodeChanged, `"a" is not in the bucket any more: its rules or another program have deleted it for good`)
	h.wantNoRows()
}

// wantNoRows fails if something is written down that can be in the trash. Otherwise the queue does not drop the entry.
func (h *shelf) wantNoRows() {
	h.t.Helper()
	for _, o := range slices.Concat(h.parts...) {
		if !isNothing(o) {
			h.t.Fatalf("%+v is in the trash", o)
		}
	}
}

// A server that takes no large requests needs a while for a thousand objects. The user sees that something happens.
func TestHideSaysHowManyHaveGone(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.RefusesMany = true })
	for i := range 300 {
		server.Put(fmt.Sprintf("d/%03d", i), "content")
	}
	h := shelfFor(t, server, "d", wire.Folder)
	h.s.(*bucket).state.oneByOne = true // as after a try-out
	h.mustDelete()
	if n := len(slices.Compact(h.steps)); n < 4 || h.last.Done != 300 {
		t.Errorf("the steps of the deletion are %v", h.steps)
	}
	h.mustComeBack()
	if n := len(slices.Compact(h.steps)); n < 4 || h.last.Done != 300 {
		t.Errorf("the steps of the way back are %v", h.steps)
	}
	h.isBack, h.begun = false, false
	h.mustDelete()
	for i := range 300 {
		server.Put(fmt.Sprintf("d/%03d", i), "something newer") // so they come back as copies
	}
	h.mustComeBack()
	if n := len(slices.Compact(h.steps)); n < 4 || h.last.Done != 300 {
		t.Errorf("the steps of the way back beside something newer are %v", h.steps)
	}
}

// Many files come back as copies beside something newer, and somebody suspends the versions after the first ones. From then on
// a copy would replace what is hidden behind a marker and has no id of its own.
func TestBackWhenVersionsAreSuspendedMeanwhile(t *testing.T) {
	server := keeping(t)
	hiddenOld(server, "d/39 (2)")
	fillMany := func(content string) {
		for i := range 40 {
			server.Put(fmt.Sprintf("d/%02d", i), content)
		}
	}
	fillMany("old")
	h := shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	fillMany("new")
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "CopyObject" {
			suspend(server)
		}
		return s3test.None
	})
	h.mustComeBack()
	wantHiddenOld(t, server, "d/39 (2)")
	if got := server.Objects(); got["d/38 (2)"] != "old" || got["d/39 (3)"] != "old" {
		t.Errorf("got the objects %q", got)
	}
}

// Somebody writes a new file right before the old one gets its name back. In a bucket whose versions are suspended both have
// the id "null", and that is no hidden file for which the old one would have to stay in the trash.
func TestBackBesideWhatWasJustWritten(t *testing.T) {
	server := keeping(t)
	server.Put("a", "old")
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	suspend(server)
	server.Put("a", "of somebody else")
	server.Delete("a") // so a marker without an id of its own is on top
	isNew := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetBucketVersioning" && !isNew {
			isNew = true
			server.Put("a", "new")
		}
		return s3test.None
	})
	h.mustComeBack()
	if got := server.Objects(); !isNew || got["a"] != "new" || got["a (2)"] != "old" {
		t.Errorf("got the objects %q", got)
	}
}

// Some servers compare the condition of a copy with what can be seen, also if the request names a version. That can never
// fit if something newer is there. But a version with an id of its own is always the same, so it needs no condition.
func TestBackWhereAConditionIsAboutWhatCanBeSeen(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.ComparesTop = true })
	server.Put("a", "old")
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	server.Put("a", "new")
	h.mustComeBack()
	wantVisible(t, server, "a", "new", "a (2)", "old")
}

// A pause between single requests, on a server that knows no large ones, leaves none of them without an answer. So the next
// call goes on at once.
func TestHideAfterAPauseBetweenRequests(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.RefusesMany = true })
	for i := range 40 {
		server.Put(fmt.Sprintf("d/%02d", i), "x")
	}
	h := shelfFor(t, server, "d", wire.Folder)
	h.stop = make(chan struct{})
	h.s.(*bucket).stop = h.stop
	var n atomic.Int32
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObject" && n.Add(1) == 5 {
			close(h.stop)
		}
		return s3test.None
	})
	if err := h.call(t.Context()); !errors.Is(err, context.Canceled) || n.Load() == 40 {
		t.Fatalf("got %v after %d requests", err, n.Load())
	}
	h.stop, h.s = nil, bucketFor(t, server)
	h.mustDelete()
	wantVisible(t, server)
}

// Objects go one by one, one of the requests gets no time, or somebody pauses, and the answers to the others do not name their
// markers. The entry still has what these have hidden.
func TestHideOneByOneWithSilentMarkers(t *testing.T) {
	for name, change := range map[string]func(w *s3test.Switches){
		"the server ignores the ETag":   func(w *s3test.Switches) { w.IgnoresDeleted = true },
		"it knows no large requests":    func(w *s3test.Switches) { w.RefusesMany = true },
		"neither the one nor the other": func(w *s3test.Switches) { w.IgnoresDeleted, w.RefusesMany = true, true },
	} {
		for _, fault := range []s3test.Fault{s3test.None, s3test.Busy, s3test.Conflict} { // None is for a pause
			t.Run(fmt.Sprintf("%s, fault %d", name, fault), func(t *testing.T) {
				server := keeping(t, change, func(w *s3test.Switches) { w.SilentMarkers = true })
				for i := range 40 {
					server.Put(fmt.Sprintf("d/%02d", i), "x")
				}
				h := shelfFor(t, server, "d", wire.Folder)
				if name != "it knows no large requests" {
					h.triedOut(true)
				}
				h.stop = make(chan struct{})
				h.s.(*bucket).stop = h.stop
				var n atomic.Int32
				server.Fail(func(r s3test.Request) s3test.Fault {
					if r.Operation != "DeleteObject" || n.Add(1) != 20 {
						return s3test.None
					}
					if fault == s3test.None {
						close(h.stop)
					}
					return fault
				})
				for try := 0; ; try++ {
					err := h.call(t.Context())
					if err == nil {
						break
					}
					if try == 5 {
						t.Fatal(err)
					}
					h.stop, h.s.(*bucket).stop = nil, nil
				}
				if n.Load() < 20 {
					t.Fatalf("only %d requests were sent", n.Load())
				}
				wantVisible(t, server)
				h.wantWarnings()
				h.mustComeBack()
				if n := len(server.Objects()); n != 40 {
					t.Errorf("%d files are back, want 40", n)
				}
			})
		}
	}
}

// inSteps is a bucket that takes only n objects with each request.
type inSteps struct {
	versioned
	n int
	// ignoresAfter says that its lists of versions begin with the first name, whatever somebody asks for, and refusesAfter that
	// there are no others.
	ignoresAfter, refusesAfter bool
}

func (b inSteps) step(stored) int { return b.n }

func (b inSteps) versionsAfter(ctx context.Context, prefix, after string, each func([]stored) error) error {
	if b.refusesAfter && after != "" {
		return unknownThere{errors.New("not here")}
	}
	if b.ignoresAfter {
		after = ""
	}
	return b.versioned.versionsAfter(ctx, prefix, after, each)
}

// wholeLists counts the lists of versions that begin with the first name.
func wholeLists(server *s3test.Server, more func(r s3test.Request) s3test.Fault) *atomic.Int32 {
	n := new(atomic.Int32)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "ListObjectVersions" && r.HTTP.URL.Query().Get("key-marker") == "" {
			n.Add(1)
		}
		return more(r)
	})
	return n
}

// The answers name no marker, so after each request a list has to say what has become of its objects. With the whole one, a large
// folder would never come to its end.
func TestHideInStepsWithSilentMarkers(t *testing.T) {
	for _, step := range []int{1, 5} {
		for _, page := range []int{0, 3} {
			for _, after := range []string{"known", "ignored", "refused"} {
				t.Run(fmt.Sprint(step, page, after), func(t *testing.T) {
					server := keeping(t, func(w *s3test.Switches) { w.Page, w.SilentMarkers = page, true })
					for _, key := range []string{"in/photos", "in/photos-2", "in/photos.jpg", "in/photos0"} {
						server.Put(key, "of "+key)
					}
					for i, end := range strangeEnds {
						server.Put("in/photos"+end, "old")
						server.Put("in/photos"+end, strings.Repeat("x", i))
						server.Put("in/photos"+end+" gone", "gone long ago")
						server.Delete("in/photos" + end + " gone")
					}
					before, versions := server.Objects(), server.Versions()
					h := shelfFor(t, server, "in/photos", wire.Folder)
					h.s = inSteps{h.s, step, after == "ignored", after == "refused"}
					lists := wholeLists(server, func(s3test.Request) s3test.Fault { return s3test.None })
					h.mustDelete()
					if n := lists.Load(); n > 3 && after == "known" { // before the first request, after it, and at the end
						t.Errorf("%d lists have begun with the first name, want 3", n)
					}
					if n := len(slices.Compact(h.steps)); n < len(strangeEnds)/step {
						t.Errorf("the steps are %v", h.steps)
					}
					if n := len(server.Objects()); n != 4 {
						t.Errorf("%d files are there, want 4", n)
					}
					h.mustComeBack()
					h.wantWarnings()
					if got := server.Objects(); !maps.Equal(got, before) {
						t.Errorf("got %q, want %q", got, before)
					}
					wantVersions(t, server, versions)
				})
			}
		}
	}
}

// Somebody writes one file of each request right before it goes. The service says that nothing has happened to it, so nobody has to
// look at once.
func TestHideInStepsWhatIsNewer(t *testing.T) {
	server := keeping(t)
	for i := range 12 {
		server.Put(fmt.Sprintf("d/%02d", i), "old")
	}
	h, sent := shelfFor(t, server, "d", wire.Folder).triedOut(false), 0
	h.s = inSteps{versioned: h.s, n: 3}
	lists := wholeLists(server, func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.Put(fmt.Sprintf("d/%02d", 3*sent), "newer")
			sent++
		}
		return s3test.None
	})
	h.mustDelete()
	h.wantWarnings(`"d" was deleted, but 4 files are still at the old place, because somebody has added or changed something meanwhile.`)
	wantVisible(t, server, "d/00", "newer", "d/03", "newer", "d/06", "newer", "d/09", "newer")
	if n := lists.Load(); n != 2 || sent != 4 {
		t.Errorf("%d lists have begun with the first name, and %d deletions were sent, want 2 and 4", n, sent)
	}
}

// A bucket stops to keep versions right before one of many requests, and the answer to the question before it is out of date. That
// one can delete for good, and nothing else goes after it, whether its answer names markers without an id or none at all, and also
// if the service has had no time for one of its objects.
func TestHideInStepsUntilTheVersionsEnd(t *testing.T) {
	for _, state := range []s3test.Versioning{s3test.Never, s3test.Suspended, "Suspended, and the files have versions"} {
		for _, fault := range []s3test.Fault{s3test.None, s3test.OneBusy} {
			for _, isSilent := range []bool{true, false} {
				for last := 1; last <= 3; last++ {
					t.Run(fmt.Sprintf("%q, fault %d, silent: %t, request %d", state, fault, isSilent, last), func(t *testing.T) {
						gone := map[s3test.Fault]string{s3test.None: "2 files", s3test.OneBusy: "1 file"}[fault]
						text := "has deleted something for good at the same moment, so " + gone
						if state == s3test.Suspended && !isSilent {
							text = "the bucket has stopped to keep versions just now, so " + gone
						}
						server := s3test.Start(t)
						if state != s3test.Never && state != s3test.Suspended {
							state, text = s3test.Suspended, `the bucket does not keep versions any more, so nothing else of "d" was deleted`
							server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
						}
						for i := range 10 { // without versions, a marker takes the place of each one
							server.Put(fmt.Sprintf("d/%d", i), "x")
						}
						server.Set(func(w *s3test.Switches) { w.Versions, w.SilentMarkers = s3test.Enabled, isSilent })
						h, sent := shelfFor(t, server, "d", wire.Folder).triedOut(false), 0
						h.s = inSteps{versioned: h.s, n: 2}
						server.Fail(func(r s3test.Request) s3test.Fault {
							if r.Operation != "DeleteObjects" {
								server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
								return s3test.None
							}
							if sent++; sent >= last {
								server.Set(func(w *s3test.Switches) { w.Versions = state })
							}
							return fault
						})
						if err := h.call(t.Context()); wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), text) {
							t.Errorf("got %v, want %q", err, text)
						}
						if sent != last {
							t.Errorf("%d deletions were sent, want %d", sent, last)
						}
					})
				}
			}
		}
	}
}

// lateVersions is a bucket of which some lists of the versions are late. They show it as the first one did.
type lateVersions struct {
	versioned
	isLate func(n int) bool // n counts the lists from 1 on
	n      int
	first  [][]stored
	fails  bool // each answer to a request that has hidden something is an InternalError
}

func (b *lateVersions) removeTouched(ctx context.Context, all []stored) (map[string]string, map[string]error, map[string]bool, error) {
	markers, refused, touched, err := b.versioned.removeTouched(ctx, all)
	if b.fails && err == nil && slices.Contains(slices.Collect(maps.Values(touched)), true) {
		return map[string]string{}, refused, touched, noTime{errors.New("InternalError")}
	}
	return markers, refused, touched, err
}

func (b *lateVersions) versionsAfter(ctx context.Context, prefix, after string, each func([]stored) error) error {
	if b.n++; b.n == 1 || !b.isLate(b.n) {
		return b.versioned.versionsAfter(ctx, prefix, after, func(all []stored) error {
			if b.n == 1 {
				b.first = append(b.first, slices.Clone(all))
			}
			return each(all)
		})
	}
	for _, all := range b.first {
		if all[0].key > after {
			if err := each(slices.Clone(all)); err != nil {
				return err
			}
		}
	}
	return nil
}

// A list is late, and the next request finds nothing any more. What the first one has hidden is in the entry all the same, and
// nobody takes it for that of a later deletion. Several such lists in a row do no harm either, unless the service has answered with
// an error: then nobody knows whether it has hidden anything.
func TestHideWithLateLists(t *testing.T) {
	for _, answer := range []string{"with a marker", "silent", "an error"} {
		for _, ignores := range []bool{false, true} {
			for _, inARow := range []int{1, 2, 5} {
				if answer == "an error" && inARow > 1 {
					continue
				}
				for first := 2; ; first++ {
					server := keeping(t, func(w *s3test.Switches) { w.SilentMarkers, w.IgnoresDeleted = answer == "silent", ignores })
					files := []string{"d/0", "0", "d/1", "1", "d/2", "2", "d/3", "3"}
					for i := 0; i < len(files); i += 2 {
						server.Put(files[i], files[i+1])
					}
					h := shelfFor(t, server, "d", wire.Folder).triedOut(ignores)
					s := &lateVersions{versioned: h.s, isLate: func(n int) bool { return n >= first && n < first+inARow }, fails: answer == "an error"}
					h.s = inSteps{versioned: s, n: 2}
					what := fmt.Sprintf("%s, ignores: %t, late from list %d on: %d", answer, ignores, first, inARow)
					err := h.call(t.Context())
					for try := 0; s.fails && isPassing(err) && try < 5; try++ {
						err = h.call(t.Context())
					}
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					if s.n < first {
						break
					}
					h.s = s.versioned
					h.mustComeBack()
					h.wantWarnings()
					if wantVisible(t, server, files...); t.Failed() {
						t.Fatal(what)
					}
				}
			}
		}
	}
}

// The answer names markers without an id, and all lists after it are late. So nothing says what has become of the files, and
// nothing else goes.
func TestHideEndsBehindLateLists(t *testing.T) {
	server := s3test.Start(t)
	for i := range 6 {
		server.Put(fmt.Sprintf("d/%d", i), "x")
	}
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	h, sent := shelfFor(t, server, "d", wire.Folder).triedOut(false), 0
	h.s = inSteps{versioned: &lateVersions{versioned: h.s, isLate: func(int) bool { return true }}, n: 2}
	server.Fail(func(r s3test.Request) s3test.Fault {
		state := s3test.Enabled
		if r.Operation == "DeleteObjects" {
			sent, state = sent+1, s3test.Suspended
		}
		server.Set(func(w *s3test.Switches) { w.Versions = state })
		return s3test.None
	})
	wantsNothing(t, h.call(t.Context()), wire.CodeChanged, `the bucket does not keep versions any more, so nothing else of "d" was deleted`)
	if n := len(server.Objects()); sent != 1 || n != 4 {
		t.Errorf("%d deletions were sent, and %d files are there, want 1 and 4", sent, n)
	}
}

// The service has an error of its own for all objects of the first request, and nothing has happened to them. The next call goes on.
func TestHideInStepsAfterAnErrorOfTheService(t *testing.T) {
	server := keeping(t)
	server.Put("d/a", "of a")
	server.Put("d/b", "of b")
	f, sent := inFront(t, server), 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		sent++
		_, _ = fmt.Fprint(w, "<DeleteResult><Error><Key>d/a</Key><Code>InternalError</Code></Error></DeleteResult>")
		return true
	})
	h := shelfFor(t, &s3test.Server{URL: f.url}, "d", wire.Folder).triedOut(false)
	h.s = inSteps{versioned: h.s, n: 1}
	if err := h.call(t.Context()); !isPassing(err) || sent != 1 {
		t.Errorf("got %v after %d deletions", err, sent)
	}
	f.answering(nil)
	h.mustDelete()
	h.wantWarnings()
	wantVisible(t, server)
	h.mustComeBack()
	wantVisible(t, server, "d/a", "of a", "d/b", "of b")
}

// It has such an error for one object of each request, and names the markers of the others. So the bucket still keeps versions, and
// the first ones get another try after all others.
func TestHideInStepsWithAnErrorInEach(t *testing.T) {
	server := keeping(t)
	for i := range 9 {
		server.Put(fmt.Sprintf("d/%d", i), "x")
	}
	lists := wholeLists(server, func(s3test.Request) s3test.Fault { return s3test.None })
	f, sent := inFront(t, server), 0
	f.answering(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || sent == 3 {
			return false
		}
		text := fmt.Sprintf("<Error><Key>d/%d</Key><Code>InternalError</Code></Error>", 3*sent)
		for i := 3*sent + 1; i < 3*sent+3; i++ {
			key := fmt.Sprintf("d/%d", i)
			server.Delete(key)
			text += "<Deleted><Key>" + key + "</Key><DeleteMarker>true</DeleteMarker><DeleteMarkerVersionId>" + server.Versions()[key][0].ID + "</DeleteMarkerVersionId></Deleted>"
		}
		sent++
		_, _ = fmt.Fprintf(w, "<DeleteResult>%s</DeleteResult>", text)
		return true
	})
	h := shelfFor(t, &s3test.Server{URL: f.url}, "d", wire.Folder).triedOut(false)
	h.s = inSteps{versioned: h.s, n: 3}
	h.mustDelete()
	h.wantWarnings()
	wantVisible(t, server)
	if n := lists.Load(); n != 4 || sent != 3 { // before the first request, two after the first try of all, and at the end
		t.Errorf("%d lists have begun with the first name, and %d requests had an error, want 4 and 3", n, sent)
	}
}

// It has such an error for the first object of each request, and names no markers. Those of the others are in the list, and that is
// enough to go on: one bad object does not end each call after one request. If the others are gone for good, nothing else goes.
func TestHideInStepsAroundABadObject(t *testing.T) {
	for _, isKept := range []bool{true, false} {
		server := keeping(t)
		for i := range 9 {
			server.Put(fmt.Sprintf("d/%d", i), "x")
		}
		lists := wholeLists(server, func(s3test.Request) s3test.Fault { return s3test.None })
		f, sent := inFront(t, server), 0
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPost {
				return false
			}
			sent++
			body, _ := io.ReadAll(r.Body)
			text := ""
			for i, part := range strings.Split(string(body), "<Key>")[1:] {
				switch key, _, _ := strings.Cut(part, "</Key>"); {
				case i == 0:
					text += "<Error><Key>" + key + "</Key><Code>InternalError</Code></Error>"
				case isKept:
					server.Delete(key)
				default:
					server.DeleteVersion(key, server.Versions()[key][0].ID)
				}
			}
			_, _ = fmt.Fprintf(w, "<DeleteResult>%s</DeleteResult>", text)
			return true
		})
		h := shelfFor(t, &s3test.Server{URL: f.url}, "d", wire.Folder).triedOut(false)
		h.s = inSteps{versioned: h.s, n: 3}
		if err := h.call(t.Context()); !isKept {
			if wire.CodeOf(err) != wire.CodeChanged || sent != 1 || len(server.Objects()) != 7 {
				t.Errorf("got %v after %d deletions, and %d files are there, want 1 and 7", err, sent, len(server.Objects()))
			}
			continue
		} else if n := lists.Load(); !isPassing(err) || sent != 4 || n != 4 {
			// One list comes before the first request and one after it, and two after the third one. The last request is for those
			// that had the error.
			t.Errorf("got %v after %d deletions, want 4, and %d lists have begun with the first name, want 4", err, sent, n)
		}
		wantVisible(t, server, "d/0", "x")
		f.answering(nil)
		h.mustDelete()
		h.wantWarnings()
		wantVisible(t, server)
		h.mustComeBack()
		if n := len(server.Objects()); n != 9 {
			t.Errorf("%d files have come back, want 9", n)
		}
	}
}

// The sign-in ends at any request, and works again with the next one or with the next call. That is no refusal of what the request
// was about: the call says so, and another one does the rest.
func TestHideWhileTheSignInEnds(t *testing.T) {
	for name, change := range map[string]func(w *s3test.Switches){
		"many at once":             func(*s3test.Switches) {},
		"one by one":               func(w *s3test.Switches) { w.RefusesMany = true },
		"silent":                   func(w *s3test.Switches) { w.SilentMarkers = true },
		"the ETag is ignored":      func(w *s3test.Switches) { w.IgnoresDeleted = true },
		"ignored, one by one, too": func(w *s3test.Switches) { w.IgnoresDeleted, w.RefusesMany, w.SilentMarkers = true, true, true },
	} {
		for _, isOnce := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, once: %t", name, isOnce), func(t *testing.T) {
				t.Parallel()
				for n := int32(1); !t.Failed(); n++ {
					server := keeping(t, change, func(w *s3test.Switches) { w.NoFolderVersions = true })
					for _, key := range []string{"d/", "d/a", "d/b", "d/c"} {
						server.Put(key, strings.TrimPrefix(key, "d/"))
					}
					f := inFront(t, server)
					h := shelfFor(t, &s3test.Server{URL: f.url}, "d", wire.Folder).triedOut(strings.Contains(name, "ignored"))
					h.s = inSteps{versioned: h.s, n: 2}
					var number atomic.Int32
					f.answering(func(w http.ResponseWriter, _ *http.Request) bool {
						if i := number.Add(1); i < n || isOnce && i > n {
							return false
						}
						say(w, http.StatusBadRequest, "ExpiredToken")
						return true
					})
					until := func() {
						t.Helper()
						for try := 0; ; try++ {
							err := h.call(t.Context())
							if err == nil {
								return
							}
							if !isAboutSignIn(err) || errors.As(err, new(refusal)) || try == 1 {
								t.Fatalf("request %d: on the way back %t, got %v", n, h.isBack, err)
							}
							f.answering(nil)
						}
					}
					until()
					wantVisible(t, server)
					server.Put("d/b", "B")
					h.isBack, h.begun = true, false
					until()
					h.warned = slices.Compact(h.warned) // each call has it
					h.wantWarnings(`"d/b" exists again, so the old one came back as "d/b (2)".`)
					wantVisible(t, server, "d/", "", "d/a", "a", "d/b", "B", "d/b (2)", "b", "d/c", "c")
					if number.Load() < n {
						return
					}
				}
			})
		}
	}
}

// The same for one of several objects in one answer. What has gone with the same request counts.
func TestHideWithOneRefusedBySignIn(t *testing.T) {
	for _, isBack := range []bool{false, true} {
		server := keeping(t)
		server.Put("d/a", "of a")
		server.Put("d/b", "of b")
		f := inFront(t, server)
		h := shelfFor(t, &s3test.Server{URL: f.url}, "d", wire.Folder).triedOut(false)
		if isBack {
			h.mustDelete()
			h.isBack, h.begun = true, false
		}
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPost {
				return false
			}
			done := ""
			if _, isThere := server.Objects()["d/b"]; isThere && !isBack {
				server.Delete("d/b")
				done = "<Deleted><Key>d/b</Key><DeleteMarker>true</DeleteMarker><DeleteMarkerVersionId>" + server.Versions()["d/b"][0].ID + "</DeleteMarkerVersionId></Deleted>"
			} else if !isThere && isBack {
				server.DeleteVersion("d/b", server.Versions()["d/b"][0].ID)
				done = "<Deleted><Key>d/b</Key></Deleted>"
			}
			_, _ = fmt.Fprintf(w, "<DeleteResult><Error><Key>d/a</Key><Code>ExpiredToken</Code></Error>%s</DeleteResult>", done)
			return true
		})
		if err := h.call(t.Context()); !isAboutSignIn(err) || errors.As(err, new(refusal)) {
			t.Errorf("on the way back %t: got %v", isBack, err)
		}
		if !isBack && (h.last.Done != 1 || h.parts[0][1].Marker == "" || h.parts[0][0].Parts != "") {
			t.Errorf("it says %+v, and has written down %+v", h.last, h.parts)
		}
		f.answering(nil)
		if err := h.call(t.Context()); err != nil {
			t.Error(err)
		}
		if h.wantWarnings(); isBack {
			wantVisible(t, server, "d/a", "of a", "d/b", "of b")
		} else {
			wantVisible(t, server)
		}
	}
}

// Somebody takes a marker away right after the request that has set it, or hides a file again that has just come back. The number
// that the user sees does not go back for that. If a file is gone for good, the last number says so.
func TestVersionsCountOnlyForward(t *testing.T) {
	for _, what := range []string{"away", "back", "gone"} {
		server := keeping(t)
		for _, name := range []string{"a", "b", "c"} {
			server.Put("d/"+name, "x")
		}
		h := shelfFor(t, server, "d", wire.Folder).triedOut(false)
		if what == "back" {
			h.mustDelete()
			h.isBack, h.begun = true, false
		}
		isSent := false
		server.Fail(func(r s3test.Request) s3test.Fault {
			if all := server.Versions()["d/a"]; isSent {
				isSent = false
				server.Fail(nil)
				switch what {
				case "away":
					server.DeleteVersion("d/a", all[0].ID)
				case "back":
					server.Delete("d/a")
				case "gone":
					server.DeleteVersion("d/a", all[1].ID)
				}
			}
			isSent = r.Operation == "DeleteObjects"
			return s3test.None
		})
		if err := h.call(t.Context()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if want := map[string]int64{"away": 3, "back": 3, "gone": 2}[what]; h.last.Done != want || slices.Max(h.steps) != 3 {
			t.Errorf("%s: it says %v and then %+v, want %d at the end", what, h.steps, h.last, want)
		}
	}
}

// The rules of the bucket delete a version right before it is copied. That is no refusal either, and nobody may read then that the
// file is still in the trash. The marker of a folder is made again.
func TestBackOfWhatHasJustGone(t *testing.T) {
	for _, key := range []string{"d/a", "d/"} {
		server := keeping(t)
		server.Put(key, "")
		h := shelfFor(t, server, "d", wire.Folder).triedOut(false)
		h.mustDelete()
		server.Put(key, "")
		server.Delete(key) // so it comes back as a copy
		server.DeleteVersion(key, h.parts[0][0].Marker)
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "CopyObject" {
				server.DeleteVersion(key, h.parts[0][0].Version)
			}
			return s3test.None
		})
		h.isBack, h.begun = true, false
		if err := h.call(t.Context()); key == "d/a" {
			wantsPart(t, err, wire.CodeChanged, `"d/a" is not in the bucket any more`)
			wantVisible(t, server)
		} else if wantVisible(t, server, "d/", ""); err != nil {
			t.Error(err)
		}
	}
}

// The service says of each copy that it does not find something, and the list still has the version. One more try is enough then, and
// the user reads the reason.
func TestBackOfWhatNoCopyFinds(t *testing.T) {
	for _, code := range []string{"NoSuchKey", "NoSuchUpload"} {
		server := keeping(t)
		server.Put("d/a", "a")
		f, copies := inFront(t, server), 0
		h := shelfFor(t, &s3test.Server{URL: f.url}, "d", wire.Folder).triedOut(false)
		h.mustDelete()
		server.Put("d/a", "")
		server.Delete("d/a") // so it comes back as a copy
		server.DeleteVersion("d/a", h.parts[0][0].Marker)
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("X-Amz-Copy-Source") == "" {
				return false
			}
			copies++
			say(w, http.StatusNotFound, code)
			return true
		})
		h.isBack, h.begun = true, false
		wantsNothing(t, h.call(t.Context()), wire.CodeRemoteError, `"d/a" stays in the trash, and nothing is lost: the server says "the server says `+code+`"`)
		if copies != 2 {
			t.Errorf("%s: %d copies, want 2", code, copies)
		}
	}
}

// After a pause, a call begins with what the last one has done, and nobody counts that anew.
func TestVersionsGoOnAfterAPause(t *testing.T) {
	for _, isBack := range []bool{false, true} {
		server := keeping(t)
		for i := range 2_500 {
			server.Put(fmt.Sprintf("d/%04d", i), "x")
		}
		h := shelfFor(t, server, "d", wire.Folder)
		if isBack {
			h.mustDelete()
			h.isBack, h.begun = true, false
		}
		h.stop = make(chan struct{})
		var n atomic.Int32
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "DeleteObjects" && n.Add(1) == 2 {
				close(h.stop)
			}
			return s3test.None
		})
		if err := h.call(t.Context()); !errors.Is(err, context.Canceled) || h.last.Phase != wire.ObjectsRemoving {
			t.Fatalf("on the way back: %t, got %v after %+v", isBack, err, h.last)
		}
		h.stop = nil
		// If the next engine does nothing, a smaller number before the same one would look like progress to the queue.
		h.files = New(runtime)
		h.runsForLong()
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "DeleteObjects" {
				return s3test.Busy
			}
			return s3test.None
		})
		if err := h.call(t.Context()); err == nil || len(h.steps) == 0 || slices.ContainsFunc(h.steps, func(n int64) bool { return n != 2_000 }) {
			t.Errorf("on the way back: %t, it says %v and then %v", isBack, h.steps, err)
		}
		server.Fail(nil)
		if err := h.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if h.last.Phase != wire.ObjectsRemoving || h.last.Done != 2_500 || slices.Min(h.steps) != 2_000 {
			t.Errorf("on the way back: %t, it says %v and then %+v", isBack, h.steps, h.last)
		}
	}
}

// A marker from a time without versions has no id of its own. A new file gets the same one, so nobody may take that away.
func TestBackFromBehindAMarkerWithoutAnID(t *testing.T) {
	server := keeping(t)
	server.Put("docs/a.txt", "old")
	h := shelfFor(t, server, "docs/a.txt", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
		}
		return s3test.None
	})
	wantsPart(t, h.call(t.Context()), wire.CodeChanged, `the bucket does not keep versions any more`)
	isWritten := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if !isWritten && (r.Operation == "DeleteObjects" || r.Operation == "CopyObject") {
			isWritten = true
			server.Put("docs/a.txt", "new")
		}
		return s3test.None
	})
	h.mustComeBack()
	h.wantWarnings(`"docs/a.txt" exists again, so the old one came back as "docs/a (2).txt".`)
	wantVisible(t, server, "docs/a (2).txt", "old", "docs/a.txt", "new")
}

// Some objects may not be deleted. The others go, and another try does the rest.
func TestHideWhatIsProtected(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.Protected = []string{"d/b"} })
	server.Put("d/b/", "")
	for _, key := range []string{"d/a", "d/b1", "d/c"} {
		server.Put(key, "x")
	}
	h := shelfFor(t, server, "d", wire.Folder)
	server.Requests()
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `the service refuses to delete 2 files of "d", and the rest is in the trash; the first one is "d/b/"`)
	if n := server.Requests()["DeleteObjects"]; n != 1 {
		t.Errorf("%d deletions were sent, want 1", n)
	}
	wantVisible(t, server, "d/b/", "", "d/b1", "x")
	server.Set(func(w *s3test.Switches) { w.Protected = nil })
	h.mustDelete()
	wantVisible(t, server)

	// The same for the way back.
	server.Set(func(w *s3test.Switches) { w.Protected = []string{"d/b"} })
	h.isBack, h.begun = true, false
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `the bucket does not let this key bring "d/b/" back (s3:DeleteObjectVersion)`)
	wantVisible(t, server, "d/a", "x", "d/c", "x")
	server.Set(func(w *s3test.Switches) { w.Protected, w.Denies = nil, []string{"s3:DeleteObjectVersion"} })
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `bring "d/b/" back`)
	server.Set(func(w *s3test.Switches) { w.Denies = nil })
	if err := h.call(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantVisible(t, server, "d/a", "x", "d/b/", "", "d/b1", "x", "d/c", "x")
}

// The service refuses one file, and meanwhile another one is deleted for good and a third one is written anew. The error only
// names the first one, and warnings have the others.
func TestHideSaysWhatIsNotInTheTrash(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.Protected = []string{"d/b"} })
	for _, key := range []string{"d/a", "d/b", "d/c", "d/e"} {
		server.Put(key, "x")
	}
	h := shelfFor(t, server, "d", wire.Folder)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.DeleteVersion("d/c", server.Versions()["d/c"][0].ID)
			server.Put("d/e", "newer")
		}
		return s3test.None
	})
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `the service refuses to delete 1 file of "d", and the rest is in the trash; the first one is "d/b"`)
	h.wantWarnings(`"d/c" is not in the bucket any more`, `"d" was deleted, but 1 file is still at the old place, because somebody has added or changed something meanwhile. The first one is "d/e".`)
	wantVisible(t, server, "d/b", "x", "d/e", "newer")
}

// What the deletion could not hide was never away. So if all the others are gone for good, nothing has come back.
func TestBackWithoutWhatWasHidden(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.Protected = []string{"d/b"} })
	server.Put("d/a", "a")
	server.Put("d/b", "bbbb")
	server.Put("d/c", "cc")
	h := shelfFor(t, server, "d", wire.Folder)
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `the service refuses to delete 1 file of "d"`)
	h.warned = nil
	server.DeleteVersion("d/a", server.Versions()["d/a"][1].ID)

	// The one that is left cannot come back now. So the error is about that one, and a warning names the other.
	server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:DeleteObjectVersion"} })
	h.isBack, h.begun = true, false
	wantsNothing(t, h.call(t.Context()), wire.CodeRemoteDenied, `the bucket does not let this key bring "d/c" back`)
	h.wantWarnings(`"d/a" is not in the bucket any more`)
	if want := (queue.Counted{Kind: wire.Folder, Objects: 2, Bytes: 3}); h.counted != want {
		t.Errorf("got %+v, want %+v", h.counted, want)
	}

	server.DeleteVersion("d/c", server.Versions()["d/c"][1].ID)
	h.begun = false
	wantsNothing(t, h.call(t.Context()), wire.CodePathNotFound, `2 files of "d" are not in the bucket any more`)
	h.wantWarnings()
	wantVisible(t, server, "d/b", "bbbb")

	// The deletion has hidden nothing at all, and the engine has ended before the queue heard of that.
	server.Set(func(w *s3test.Switches) { w.Denies = nil })
	h = shelfFor(t, server, "d/b", wire.File)
	wantsNothing(t, h.call(t.Context()), wire.CodeRemoteDenied, `the service refuses to delete "d/b"`)
	h.isBack, h.begun = true, false
	wantsNothing(t, h.call(t.Context()), wire.CodePathNotFound, `"d/b" is not in the trash, because its deletion has hidden nothing`)
	if h.begun {
		t.Error("the way back has begun")
	}
}

// If somebody takes a right away in the middle, the entry keeps what is hidden by then.
func TestHideLosesARight(t *testing.T) {
	server := keeping(t)
	server.Put("d/a", "x")
	h := shelfFor(t, server, "d", wire.Folder)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.Set(func(w *s3test.Switches) { w.Denies = []string{"s3:ListBucketVersions"} })
		}
		return s3test.None
	})
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteDenied, `this key may not list the old versions any more (s3:ListBucketVersions)`)
	server.Fail(nil)
	h.isBack, h.begun = true, false
	wantsNothing(t, h.call(t.Context()), wire.CodeRemoteDenied, `it stays in the trash, and nothing is lost`)
	server.Set(func(w *s3test.Switches) { w.Denies = nil })
	h.mustComeBack()
	wantVisible(t, server, "d/a", "x")
}

func TestBackFromAnArchive(t *testing.T) {
	server := keeping(t)
	server.Put("a.txt", "x")
	server.Change("a.txt", func(v *s3test.Version) { v.IsAsleep = true })
	h := shelfFor(t, server, "a.txt", wire.File)
	h.mustDelete()
	server.Put("a.txt", "new")
	h.isBack, h.begun = true, false
	h.s = noReading{h.s}
	wantsNothing(t, h.call(t.Context()), wire.CodeCannotMove, `"a.txt" is archived and cannot be copied, so it stays in the trash`)
	wantVisible(t, server, "a.txt", "new")
}

// noReading is a bucket where nobody can compare two objects.
type noReading struct{ versioned }

func (noReading) isSame(context.Context, stored, stored) (bool, error) { return false, nil }

// A deletion without an answer can still arrive. So nothing goes on until that is over, or it would hide a file that
// somebody has just brought back.
func TestHideWaitsForALateDeletion(t *testing.T) {
	server := keeping(t)
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			return s3test.Late
		}
		return s3test.None
	})
	if err := h.call(t.Context()); err == nil || errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v", err)
	}
	server.Requests()
	for range 2 {
		if err := h.call(t.Context()); !errors.Is(err, queue.ErrAtWork) || !strings.Contains(err.Error(), "waits for about two minutes, because the service can still be at work on the last request; nothing is lost: what has left its place is in the trash, and the rest follows") {
			t.Fatalf("got %v, want ErrAtWork", err)
		}
	}
	if got := server.Requests(); len(got) != 1 || got["GetBucketVersioning"] != 2 {
		t.Errorf("got the requests %v", got)
	}
	server.Fail(nil)
	later(h.files, server) // it has arrived
	h.mustDelete()
	if got := server.Requests(); got["DeleteObjects"] != 0 {
		t.Errorf("got the requests %v", got)
	}
	// Another engine knows nothing of it, and waits too.
	h.files = New(runtime)
	if err := h.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v, want ErrAtWork", err)
	}
	later(h.files, server)
	h.mustDelete()
}

// A gateway has given up, and the server behind it can still be at work. That is no reason to give the deletion up. If that
// happens all the same, the thing comes back, but nobody says so before the request can do nothing any more.
func TestBackAfterADeletionWithoutAnAnswer(t *testing.T) {
	for _, isNew := range []bool{false, true} {
		t.Run(fmt.Sprint("another engine: ", isNew), func(t *testing.T) {
			server := keeping(t)
			server.Put("d/a", "of a")
			server.Put("d/b", "of b")
			h := shelfFor(t, server, "d", wire.Folder)
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" {
					return s3test.Late
				}
				return s3test.None
			})
			if err := h.call(t.Context()); wire.CodeOf(err) != wire.CodeRemoteUnreachable {
				t.Fatalf("got %v (%s), want %s", err, wire.CodeOf(err), wire.CodeRemoteUnreachable)
			}
			server.Fail(nil)
			if isNew {
				h.files = New(runtime)
			} else {
				h.runsForLong()
			}
			h.isBack, h.begun = true, false
			for range 2 {
				if err := h.call(t.Context()); !errors.Is(err, queue.ErrAtWork) || !strings.Contains(err.Error(), "waits for about two minutes") || !strings.Contains(err.Error(), "all that can come back is there already") {
					t.Fatalf("got %v, want ErrAtWork", err)
				}
				wantVisible(t, server, "d/a", "of a", "d/b", "of b")
			}
			if isNew { // it comes right after the next look
				later(h.files, s3test.Start(t))
				h.s = afterEachLook{h.s, func() { server.Deliver() }}
			} else {
				later(h.files, server)
				wantVisible(t, server) // it has arrived
			}
			if err := h.call(t.Context()); err != nil {
				t.Fatal(err)
			}
			h.wantWarnings()
			wantVisible(t, server, "d/a", "of a", "d/b", "of b")
		})
	}

	server := keeping(t)
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			return s3test.Broken
		}
		return s3test.None
	})
	if err := h.call(t.Context()); wire.CodeOf(err) != wire.CodeRemoteUnreachable || !strings.Contains(err.Error(), "the service has no time or does not answer: the server says") {
		t.Errorf("got %v (%s)", err, wire.CodeOf(err))
	}
}

// afterEachLook is a bucket where something happens after each list of versions.
type afterEachLook struct {
	versioned
	happens func()
}

func (a afterEachLook) versions(ctx context.Context, prefix string, each func([]stored) error) error {
	return a.versionsAfter(ctx, prefix, "", each)
}

func (a afterEachLook) versionsAfter(ctx context.Context, prefix, after string, each func([]stored) error) error {
	defer a.happens()
	return a.versioned.versionsAfter(ctx, prefix, after, each)
}

// After each interruption at each point, another call ends what was begun, and nothing is missing or twice.
func TestHideAfterEachFault(t *testing.T) {
	for name, of := range map[string]struct {
		fault    s3test.Fault
		isKilled bool // the engine ends, and another one goes on
	}{
		"busy": {s3test.Busy, false}, "one busy": {s3test.OneBusy, false}, "lost": {s3test.Lost, false}, "denied": {s3test.Denied, false}, "broken": {s3test.Broken, false}, "late": {s3test.Late, false}, "hollow": {s3test.Hollow, false},
		"conflict": {s3test.Conflict, false}, "killed before": {s3test.Hangs, true}, "killed after": {s3test.Late, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for n := 1; ; n++ {
				server := keeping(t, func(w *s3test.Switches) { w.Page = 3 })
				want := []string{"d/", "", "d/a", "1", "d/b", "2", "d/c.txt", "new", "d/c (2).txt", "3"}
				for _, key := range []string{"d/", "d/a", "d/b", "d/c.txt"} {
					server.Put(key, "old")
				}
				for i := 0; i < 6; i += 2 {
					server.Put(want[i], want[i+1])
				}
				server.Put("d/c.txt", "3")
				h := shelfFor(t, server, "d", wire.Folder)
				var number atomic.Int64
				until := func(what string) {
					for try := 0; ; try++ {
						ctx, cancel := context.WithCancel(t.Context())
						server.Fail(func(r s3test.Request) s3test.Fault {
							if number.Add(1) != int64(n) {
								return s3test.None
							}
							if of.isKilled {
								cancel()
							}
							return of.fault
						})
						err := h.call(ctx)
						if ctx.Err() != nil {
							h.files = New(runtime)
						}
						cancel()
						if err == nil {
							return
						}
						if try == 5 {
							t.Fatalf("%s with an interruption of request %d never ends: %v", what, n, err)
						}
						if errors.Is(err, queue.ErrAtWork) {
							later(h.files, server)
						}
					}
				}
				until("the deletion")
				server.Deliver()
				wantVisible(t, server)
				server.Put("d/c.txt", "new")
				h.isBack, h.begun = true, false
				until("the way back")
				server.Deliver()
				wantVisible(t, server, want...)
				if t.Failed() {
					t.Fatalf("that was request %d", n)
				}
				if number.Load() < int64(n) {
					if n < 10 {
						t.Errorf("only %d requests were interrupted", n)
					}
					return
				}
			}
		})
	}
}

// The database can fail, or somebody can cancel, at each function of the queue.
func TestHideWhenTheQueueFails(t *testing.T) {
	fails := errors.New("the disk is full")
	for n := 1; ; n++ {
		server := keeping(t)
		server.Put("d/a", "1")
		server.Put("d/b", "2")
		h := shelfFor(t, server, "d", wire.Folder)
		number := 0
		h.before = func(string) error {
			if number++; number == n {
				return fails
			}
			return nil
		}
		for try := 0; ; try++ {
			err := h.call(t.Context())
			if err == nil {
				break
			}
			if !errors.Is(err, fails) && !errors.Is(err, queue.ErrAtWork) || try == 3 {
				t.Fatalf("function %d: got %v", n, err)
			}
			if !h.begun {
				wantVisible(t, server, "d/a", "1", "d/b", "2")
			}
			later(h.files, server)
		}
		wantVisible(t, server)
		h.isBack, h.begun = true, false
		if err := h.call(t.Context()); errors.Is(err, fails) {
			err = h.call(t.Context())
		} else if err != nil {
			t.Fatalf("function %d: got %v", n, err)
		}
		wantVisible(t, server, "d/a", "1", "d/b", "2")
		if number < n {
			if n < 3 {
				t.Errorf("only %d functions have failed", n)
			}
			return
		}
	}
}

// A second call for the same entry waits until the first one has ended.
func TestHideOneAfterTheOther(t *testing.T) {
	server := keeping(t)
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File)
	begun, goOn := make(chan struct{}), make(chan struct{})
	h.before = func(string) error { close(begun); <-goOn; h.before = nil; return nil }
	ended := make(chan error)
	go func() { ended <- h.call(t.Context()) }()
	<-begun
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	r := queue.Relocation{ID: "entry-a", From: "a", Phase: queue.PhaseRemove}
	if err := h.files.hideIn(ctx, h.s, h.key, h.key, r, queue.Relocating{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	close(goOn)
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

func TestNumberedKey(t *testing.T) {
	long := strings.Repeat("ü", 511) // 1,022 bytes
	for key, want := range map[string]string{
		"a.txt": "a (2).txt", "d/a": "d/a (2)", "d.e/a": "d.e/a (2)", "d/.env": "d/.env (2)", "a.b c": "a.b c (2)", "a.tar.gz": "a.tar (2).gz",
		long: strings.Repeat("ü", 510) + " (2)",
	} {
		if got := numberedKey(key, 2); got != want {
			t.Errorf("%q: got %q, want %q", key, got, want)
		}
	}
}

// triedOut makes the bucket one that was tried out.
func (h *shelf) triedOut(ignores bool) *shelf {
	s := h.s.(*bucket)
	s.ignores, s.state.isTried, s.state.ignores = ignores, true, ignores
	return h
}

// The first deletion of a file has failed, and then the user deletes what has its name in another one. What that has hidden
// stays with it, whatever becomes of the first one.
func TestHideLeavesWhatALaterDeletionHides(t *testing.T) {
	isRequest := func(r s3test.Request) bool { return strings.HasPrefix(r.Operation, "DeleteObject") }
	for _, ignores := range []bool{false, true} {
		for name, fault := range map[string]func(r s3test.Request, isSent bool) s3test.Fault{
			"before its request": func(r s3test.Request, _ bool) s3test.Fault {
				if r.Operation == "GetBucketVersioning" {
					return s3test.Denied
				}
				return s3test.None
			},
			"no time": func(r s3test.Request, _ bool) s3test.Fault {
				if isRequest(r) {
					return s3test.Busy
				}
				return s3test.None
			},
			"no answer to the question before it": func(r s3test.Request, _ bool) s3test.Fault {
				switch { // which only comes where the server does not look at the ETag
				case r.Operation == "HeadObject":
					return s3test.Broken
				case isRequest(r):
					return s3test.Busy
				}
				return s3test.None
			},
			"refused, and then no list": func(_ s3test.Request, isSent bool) s3test.Fault {
				if isSent {
					return s3test.Denied
				}
				return s3test.None
			},
		} {
			for _, isNew := range []bool{true, false} { // whether somebody has written it anew between the two
				begin := func(t *testing.T) (to *target, server *s3test.Server, first, second *shelf) {
					to, server = objectStore(t, nil)
					server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, ignores })
					server.Put("d/a", "old")
					first, second = shelfFor(t, server, "d/a", wire.File).triedOut(ignores), shelfFor(t, server, "d/a", wire.File).triedOut(ignores)
					isSent := false
					server.Fail(func(r s3test.Request) s3test.Fault {
						isSent = isSent || isRequest(r)
						return fault(r, isSent)
					})
					if err := first.call(t.Context()); err == nil {
						t.Fatal("the first deletion has come to its end")
					}
					server.Fail(nil)
					if isNew {
						server.Put("d/a", "precious")
					}
					second.mustDelete()
					return to, server, first, second
				}
				name := fmt.Sprintf("%s, ignores: %t, new: %t: ", name, ignores, isNew)
				precious := map[bool]string{true: "precious", false: "old"}[isNew]
				t.Run(name+"another try", func(t *testing.T) {
					_, server, first, second := begin(t)
					later(first.files, server)
					wantsNothing(t, first.call(t.Context()), wire.CodeChanged, `"d/a" was deleted in another way meanwhile, so nothing was left to delete here`)
					first.wantNoRows()
					first.wantWarnings()
					second.mustComeBack()
					wantVisible(t, server, "d/a", precious)
				})
				t.Run(name+"deleted for good", func(t *testing.T) {
					to, server, first, second := begin(t)
					n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
					if err != nil {
						t.Error(err)
					}
					n.wantReason(t, "a", wire.CodePathNotFound, "or its deletion has never got so far; nothing was deleted")
					second.mustComeBack()
					wantVisible(t, server, "d/a", precious)
				})
				if isNew {
					t.Run(name+"put back", func(t *testing.T) {
						_, server, first, second := begin(t)
						first.mustComeBack()
						wantVisible(t, server, "d/a", "old")
						second.mustComeBack()
						wantVisible(t, server, "d/a", "old", "d/a (2)", "precious")
					})
				}
			}
		}
	}
}

// Somebody has written the file anew right before the request, and the deletion was given up before it saw that. Then the version
// that was chosen goes, for example by a rule of the bucket. What the marker hides is still in the trash.
func TestHideSomethingNewerInPlaceOfWhatIsGone(t *testing.T) {
	begin := func(t *testing.T) (*target, *s3test.Server, *shelf) {
		to, server := objectStore(t, nil)
		server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true })
		server.Put("d/a", "old")
		server.Put("d/b", "b")
		h, isSent := shelfFor(t, server, "d", wire.Folder), false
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
		server.DeleteVersion("d/a", server.Versions()["d/a"][2].ID)
		return to, server, h
	}
	t.Run("deleted for good and put back", func(t *testing.T) {
		to, server, h := begin(t)
		n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{h.fromShelf()}})
		if err != nil {
			t.Error(err)
		}
		n.wantReason(t, "d", wire.CodeChanged, "put it back, and then delete it again")
		h.mustComeBack()
		h.wantWarnings(`"d/b" is not in the bucket any more`, `1 file of "d" came back in another version, because the one that was deleted is not in the bucket any more. The first one is "d/a".`)
		wantVisible(t, server, "d/a", "newer")
	})
	t.Run("another try", func(t *testing.T) {
		_, server, h := begin(t)
		h.mustDelete()
		h.wantWarnings(`"d/a" was changed while it was deleted, and the new version is in the trash.`)
		h.mustComeBack()
		h.wantWarnings()
		wantVisible(t, server, "d/a", "newer", "d/b", "b")
	})
}

// The answer to the second deletion was lost, and it has done nothing. Then the version that it was about goes, and only what the
// first one has hidden is left. That stays with the first one.
func TestHideLeavesWhatAnEarlierDeletionHides(t *testing.T) {
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, true })
	server.Put("d/a", "precious")
	first, second := shelfFor(t, server, "d/a", wire.File), shelfFor(t, server, "d/a", wire.File)
	first.mustDelete()
	server.Put("d/a", "newer")
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			return s3test.Broken
		}
		return s3test.None
	})
	if err := second.call(t.Context()); err == nil {
		t.Fatal("the second deletion has come to its end")
	}
	server.Fail(nil)
	server.DeleteVersion("d/a", server.Versions()["d/a"][0].ID)
	later(second.files, server)
	if err := second.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v, want ErrAtWork", err)
	}
	later(second.files, server)
	wantsNothing(t, second.call(t.Context()), wire.CodeChanged, `"d/a" is not in the bucket any more`)
	second.wantNoRows()
	_, err := eraseIn(t.Context(), t, to, server, second.files, queue.Erase{Things: []queue.Erased{second.fromShelf()}})
	if err != nil {
		t.Error(err)
	}
	first.mustComeBack()
	wantVisible(t, server, "d/a", "precious")
}

// The answer has named the marker of the deletion, and then the deletion has failed. So it knows for ever what that marker
// hides, also below a later one.
func TestHideKnowsItsOwnMarker(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.IgnoresDeleted = true })
	server.Put("a", "old")
	first, second := shelfFor(t, server, "a", wire.File).triedOut(false), shelfFor(t, server, "a", wire.File)
	isSent := false
	server.Fail(func(r s3test.Request) s3test.Fault {
		if isSent {
			return s3test.Denied
		}
		if isSent = r.Operation == "DeleteObjects"; isSent {
			server.Put("a", "newer")
		}
		return s3test.None
	})
	if err := first.call(t.Context()); err == nil {
		t.Fatal("the deletion has come to its end")
	}
	server.Fail(nil)
	server.Put("a", "precious")
	second.mustDelete()
	first.mustDelete()
	first.wantWarnings(`"a" was changed while it was deleted, and the new version is in the trash.`)
	second.mustComeBack()
	wantVisible(t, server, "a", "precious")
	first.mustComeBack()
	wantVisible(t, server, "a", "precious", "a (2)", "newer")
}

// The answer has named the marker of the first deletion. Somebody brings the file back, and it is deleted once more, before the
// first one has seen a list, or after it has failed. What the second deletion has hidden stays with that one.
func TestHideAfterItsMarkerWasTakenAway(t *testing.T) {
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprint(fails), func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			server.Put("d/a", "precious")
			first, second := shelfFor(t, server, "d/a", wire.File).triedOut(false), shelfFor(t, server, "d/a", wire.File).triedOut(false)
			again := func() {
				server.Fail(nil)
				server.DeleteVersion("d/a", server.Versions()["d/a"][0].ID)
				second.mustDelete()
			}
			isSent := false
			server.Fail(func(r s3test.Request) s3test.Fault {
				switch {
				case isSent && fails:
					return s3test.Denied
				case isSent:
					again()
				}
				isSent = r.Operation == "DeleteObjects"
				return s3test.None
			})
			if err := first.call(t.Context()); (err != nil) != fails {
				t.Fatalf("got %v", err)
			}
			if fails {
				again()
				first.mustDelete()
			}
			if one, other := first.parts[0][0].Marker, second.parts[0][0].Marker; one == other {
				t.Errorf("two entries have the marker %s", one)
			}
			n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
			if err != nil {
				t.Error(err)
			}
			n.wantStays(t, "a", wire.CodePathNotFound)
			second.mustComeBack()
			wantVisible(t, server, "d/a", "precious")
		})
	}
}

// The service has kept the file, and says so in its answer about it. So the marker of a later deletion is not that of this one.
func TestHideWhatTheServiceHasKept(t *testing.T) {
	erase := func(t *testing.T, to *target, server *s3test.Server, first, second *shelf) {
		t.Helper()
		n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{first.fromShelf()}})
		if err != nil {
			t.Error(err)
		}
		n.wantReason(t, "a", wire.CodePathNotFound, "or its deletion has never got so far; nothing was deleted")
		second.mustComeBack()
		wantVisible(t, server, "d/a", "precious")
	}
	for _, code := range []string{"SlowDown", "OperationAborted", "PreconditionFailed", "NoSuchKey"} {
		t.Run(code, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			server.Put("d/a", "precious")
			f, isSent := inFront(t, server), false
			f.answering(func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case isSent && code != "SlowDown": // after that no list comes
					say(w, http.StatusForbidden, "AccessDenied")
					return true
				case r.Method == http.MethodPost:
					isSent = true
					_, _ = fmt.Fprintf(w, "<DeleteResult><Error><Key>d/a</Key><Code>%s</Code></Error></DeleteResult>", code)
					return true
				}
				return false
			})
			first, second := shelfFor(t, &s3test.Server{URL: f.url}, "d/a", wire.File), shelfFor(t, server, "d/a", wire.File)
			if err := first.triedOut(false).call(t.Context()); err == nil || !isSent {
				t.Fatalf("got %v", err)
			}
			second.triedOut(false).mustDelete()
			erase(t, to, server, first, second)
		})
	}

	// The second deletion comes right before the request of the first one. Where the server does not look at the ETag, a question
	// finds that out, and the request is never sent.
	for _, ignores := range []bool{false, true} {
		t.Run(fmt.Sprintf("another deletion, ignores: %t", ignores), func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresDeleted = s3test.Enabled, ignores })
			server.Put("d/a", "precious")
			first, second := shelfFor(t, server, "d/a", wire.File).triedOut(ignores), shelfFor(t, server, "d/a", wire.File).triedOut(ignores)
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" || r.Operation == "HeadObject" {
					server.Fail(nil)
					second.mustDelete()
					server.Fail(func(r s3test.Request) s3test.Fault { return s3test.Denied })
				}
				return s3test.None
			})
			if err := first.call(t.Context()); err == nil {
				t.Fatal("the first deletion has come to its end")
			}
			server.Fail(nil)
			erase(t, to, server, first, second)
		})
	}

	// Such an error can also come after the deletion. So the marker can be ours.
	for _, code := range []string{"InternalError", "UnknownError"} {
		server := keeping(t)
		server.Put("a", "x")
		f, isSent := inFront(t, server), false
		f.answering(func(w http.ResponseWriter, r *http.Request) bool {
			if isSent {
				say(w, http.StatusForbidden, "AccessDenied")
			} else if isSent = r.Method == http.MethodPost; isSent {
				server.Delete("a")
				_, _ = fmt.Fprintf(w, "<DeleteResult><Error><Key>a</Key><Code>%s</Code></Error></DeleteResult>", code)
			}
			return isSent
		})
		h := shelfFor(t, &s3test.Server{URL: f.url}, "a", wire.File).triedOut(false)
		if err := h.call(t.Context()); err == nil {
			t.Fatalf("%s: the deletion has come to its end", code)
		}
		f.answering(nil)
		h.mustDelete()
		h.mustComeBack()
		wantVisible(t, server, "a", "x")
	}
}

// Somebody writes the same content anew before a late request arrives. The ETag is the same, so every server hides that.
func TestHideTheSameContentTwice(t *testing.T) {
	server := keeping(t)
	server.Put("a", "x")
	h := shelfFor(t, server, "a", wire.File).triedOut(false)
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
	server.Put("a", "x")
	if err := h.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v, want ErrAtWork", err)
	}
	later(h.files, server)
	wantVisible(t, server)
	h.mustDelete()
	server.DeleteVersion("a", server.Versions()["a"][2].ID) // the rules have deleted the old one
	h.mustComeBack()
	wantVisible(t, server, "a", "x")
}

// otherIDs is a bucket whose answers name a marker in another way than its lists.
type otherIDs struct{ versioned }

func (b otherIDs) removeTouched(ctx context.Context, all []stored) (map[string]string, map[string]error, map[string]bool, error) {
	markers, refused, touched, err := b.versioned.removeTouched(ctx, all)
	for key, id := range markers {
		markers[key] = "marker-" + id
	}
	return markers, refused, touched, err
}

// Nobody knows then that the marker is ours, because it could be that of a later deletion, but the file still comes back.
func TestHideWhereAListNamesAnotherMarker(t *testing.T) {
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprint(fails), func(t *testing.T) {
			server := keeping(t)
			server.Put("a", "x")
			h := shelfFor(t, server, "a", wire.File).triedOut(false)
			h.s = otherIDs{h.s}
			isSent := false
			server.Fail(func(r s3test.Request) s3test.Fault {
				if isSent && fails {
					return s3test.Denied
				}
				isSent = isSent || r.Operation == "DeleteObjects"
				return s3test.None
			})
			if err := h.call(t.Context()); (err != nil) != fails {
				t.Fatalf("got %v", err)
			}
			server.Fail(nil)
			if fails {
				h.mustDelete()
			}
			h.mustComeBack()
			wantVisible(t, server, "a", "x")
		})
	}
}

// Nobody knows the marker of a request without an answer. If one list has a hole there, the next one still finds it.
func TestHideWithAHoleInTheList(t *testing.T) {
	server := keeping(t)
	server.Put("d/a", "a")
	h := shelfFor(t, server, "d", wire.Folder).triedOut(false)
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
	if err := h.call(t.Context()); !errors.Is(err, queue.ErrAtWork) {
		t.Fatalf("got %v, want ErrAtWork", err)
	}
	later(h.files, server)
	server.Delete("d/a")
	server.Set(func(w *s3test.Switches) { w.Page = 1 })
	n := 0
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "ListObjectVersions" {
			if n++; n == 2 {
				server.DeleteVersion("d/a", server.Versions()["d/a"][0].ID)
			}
		}
		return s3test.None
	})
	h.mustDelete()
	h.wantWarnings()
	h.mustComeBack()
	wantVisible(t, server, "d/a", "a")
}

// belowFiles is a bucket like that of MinIO, where a list shows nothing below a file, or below a marker of one.
type belowFiles struct {
	versioned
	server *s3test.Server
}

func (b belowFiles) versions(ctx context.Context, prefix string, each func([]stored) error) error {
	return b.versionsAfter(ctx, prefix, "", each)
}

func (b belowFiles) versionsAfter(ctx context.Context, prefix, after string, each func([]stored) error) error {
	return b.versioned.versionsAfter(ctx, prefix, after, func(all []stored) error {
		there := b.server.Versions()
		for dir := folderOf(all[0].key); dir != ""; dir = folderOf(dir) {
			if len(there[dir]) > 0 {
				return nil
			}
		}
		return each(all)
	})
}

// A file gets the name of a folder that was deleted, or of one inside of it or above it. Where no list shows then what is in
// the folder, nobody says that it is gone.
func TestHiddenBelowAFile(t *testing.T) {
	for _, name := range []string{"top/d", "top/d/c", "top"} {
		t.Run(name, func(t *testing.T) {
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			server.Put("top/d/a", "of a")
			server.Put("top/d/c/b", "of b")
			h := shelfFor(t, server, "top/d", wire.Folder)
			h.s = belowFiles{h.s, server}
			isFirst := true
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" && isFirst { // after the look, and before the list that says how it is
					isFirst = false
					server.Put(name, "a new file")
				}
				return s3test.None
			})
			hint := fmt.Sprintf("there is a file with the name of the folder %q, perhaps a deleted one, and some servers do not show what is in such a folder; give that file another name or delete it for good, and try again", name)
			for range 2 {
				wantsPart(t, h.call(t.Context()), wire.CodeCannotMove, `nobody can see how far the deletion of "top/d" has got, and nothing is lost: `+hint)
				later(h.files, server)
			}

			back := *h
			back.isBack, back.begun = true, false
			wantsNothing(t, back.call(t.Context()), wire.CodeCannotMove, `"top/d" stays in the trash, and nothing is lost: `+hint)

			e := queue.Erase{Things: []queue.Erased{h.fromShelf()}}
			ask := e
			ask.Ask = true
			files := New(runtime)
			later(files, server)
			if n, _ := eraseWith(t.Context(), t, to, h.s, files, ask); len(n.ended) > 0 {
				t.Errorf("a question has ended with %v", n.ended)
			}
			n, err := eraseWith(t.Context(), t, to, h.s, files, e)
			if err != nil {
				t.Error(err)
			}
			if n.wantReason(t, "d", wire.CodeCannotErase, `"d" stays in the trash: `+hint); !errors.As(n.ended["d"], new(queue.AfterAChange)) {
				t.Errorf("nobody hears that another try can help: %v", n.ended["d"])
			}
			if n.parts["d"] != (name == "top/d/c") { // then the other file can be seen, and has gone
				t.Errorf("a part is gone: %t", n.parts["d"])
			}

			server.DeleteVersion(name, server.Versions()[name][0].ID)
			h.mustDelete()
			if name == "top/d/c" {
				h.wantWarnings(`"top/d/a" is not in the bucket any more`)
				h.mustComeBack()
				h.wantWarnings(`"top/d/a" is not in the bucket any more`)
				wantVisible(t, server, "top/d/c/b", "of b")
			} else {
				h.mustComeBack()
				h.wantWarnings()
				wantVisible(t, server, "top/d/a", "of a", "top/d/c/b", "of b")
			}
		})
	}

	// The file can also be above the root of the connection. Then only its key says which one it is.
	server := keeping(t)
	server.Put("top/d/a", "of a")
	h := shelfFor(t, server, "top/d", wire.Folder)
	h.mustDelete()
	server.Put("top", "a new file")
	h.s, h.path, h.isBack, h.begun = belowFiles{h.s, server}, "d", true, false
	wantsNothing(t, h.call(t.Context()), wire.CodeCannotMove, `"d" stays in the trash, and nothing is lost: there is a file with the name of the folder "top"`)

	// Most servers show both. So what they do not show is gone.
	to, server := objectStore(t, nil)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	server.Put("d/c/a", "of a")
	server.Put("d/c/b", "of b")
	h = shelfFor(t, server, "d", wire.Folder)
	h.mustDelete()
	server.Put("d", "a new file")
	server.Put("d/c", "a new file")
	server.DeleteVersion("d/c/a", server.Versions()["d/c/a"][1].ID)
	server.DeleteVersion("d/c/a", server.Versions()["d/c/a"][0].ID)
	h.mustComeBack()
	h.wantWarnings(`"d/c/a" is not in the bucket any more`)
	wantVisible(t, server, "d", "a new file", "d/c", "a new file", "d/c/b", "of b")
	h.isBack, h.begun = false, false
	h.mustDelete()
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), queue.Erase{Things: []queue.Erased{h.fromShelf()}})
	n.wantGone(t, err, "d")
}

// Another program deletes one file for good right before the request. The bucket still keeps versions, as the markers of the
// others say, so the deletion goes on.
func TestHideWhatSomebodyDeletesForGood(t *testing.T) {
	isFirst := true
	server := keeping(t)
	for i := range 1500 {
		server.Put(fmt.Sprintf("d/%04d", i), "x")
	}
	h := shelfFor(t, server, "d", wire.Folder).triedOut(false)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" && isFirst {
			isFirst = false
			server.DeleteVersion("d/0000", server.Versions()["d/0000"][0].ID)
		}
		return s3test.None
	})
	h.mustDelete()
	h.wantWarnings(`"d/0000" is not in the bucket any more: its rules or another program have deleted it for good.`)
	wantVisible(t, server)

	// A single file has no other marker that says so, but the answer does.
	server = keeping(t)
	server.Put("a", "x")
	h = shelfFor(t, server, "a", wire.File).triedOut(false)
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "DeleteObjects" {
			server.DeleteVersion("a", server.Versions()["a"][0].ID)
		}
		return s3test.None
	})
	wantsNothing(t, h.call(t.Context()), wire.CodeChanged, `"a" is not in the bucket any more: its rules or another program have deleted it for good`)
	h.wantNoRows()
}

// A file from before the time of the versions has no id of its own. If somebody suspends them right before the request, its
// marker takes its place, and the user reads that it is lost.
func TestHideReplacesWhatHasNoID(t *testing.T) {
	const lost = `the bucket has stopped to keep versions just now, so 1 file was deleted for good; nothing else of "d" was deleted after that; the first one is "d/old"`
	for _, others := range [][]string{nil, {"d/young"}, {"d/gone", "d/young"}} {
		t.Run(fmt.Sprint(others), func(t *testing.T) {
			server := s3test.Start(t)
			server.Put("d/old", "x")
			server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
			for _, key := range others {
				server.Put(key, "x")
			}
			h := shelfFor(t, server, "d", wire.Folder).triedOut(false)
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "DeleteObjects" {
					server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
				}
				if r.Operation == "ListObjectVersions" && len(others) == 2 {
					if all := server.Versions()["d/gone"]; len(all) == 2 { // it was hidden, and then somebody deletes it for good
						server.DeleteVersion("d/gone", all[1].ID)
					}
				}
				return s3test.None
			})
			err := h.call(t.Context())
			if len(others) == 0 {
				wantsNothing(t, err, wire.CodeChanged, lost)
				h.wantNoRows()
				return
			}
			wantsPart(t, err, wire.CodeChanged, lost)
			if len(others) == 1 {
				h.wantWarnings()
			} else {
				h.wantWarnings(`"d/gone" is not in the bucket any more: its rules or another program have deleted it for good.`)
			}
			server.Fail(nil)
			h.mustComeBack()
			wantVisible(t, server, "d/young", "x")
		})
	}
}

// After the versions were suspended, somebody writes the same content anew, and that takes the place of the old one.
func TestBackWhereTheSameWasWritten(t *testing.T) {
	server := s3test.Start(t)
	server.Put("a", "x")
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	h := shelfFor(t, server, "a", wire.File)
	h.mustDelete()
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Suspended })
	server.Put("a", "x")
	h.mustComeBack()
	h.wantWarnings()
	wantVisible(t, server, "a", "x")
}

// Everything that is hidden there comes back, and an erase takes what belongs to the entry and nothing else.
func TestHideWithVersionsBehindAllMarkers(t *testing.T) {
	server := keeping(t, func(w *s3test.Switches) { w.MarkersFirst = true })
	for i := range 3 {
		server.Put("d/a", fmt.Sprint("a", i))
		server.Delete("d/a")
		server.Put("d/b", fmt.Sprint("b", i))
	}
	server.Put("d/a", "a3")
	server.Put("d/sub/c", "c")
	before := server.Versions()
	for range 2 {
		h := shelfFor(t, server, "d", wire.Folder)
		h.mustDelete()
		wantVisible(t, server)
		h.mustComeBack()
		h.wantWarnings()
		wantVisible(t, server, "d/a", "a3", "d/b", "b2", "d/sub/c", "c")
		wantVersions(t, server, before)
	}
}

// The service answers a list of versions with one of what can be seen, or with nothing, after it has shown all of them before. That does
// not prove that somebody has deleted something for good.
func TestVersionsThatNoListHas(t *testing.T) {
	const text = "still has old versions"
	start := func() (*s3test.Server, *shelf) {
		server := keeping(t)
		fill(server, map[string]string{"d/a": "a", "d/b": "b", "other": "o"})
		return server, shelfFor(t, server, "d", wire.Folder).triedOut(false)
	}
	setLists := func(server *s3test.Server, areThere bool) {
		server.Set(func(w *s3test.Switches) { w.NoVersions = !areThere })
	}
	for fault, codes := range map[s3test.Fault][]wire.Code{
		s3test.None: {wire.CodeRemoteError, wire.CodeRemoteError},
		s3test.Lost: {wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeRemoteError}, // the second one waits for the first
	} {
		server, h := start()
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation != "DeleteObjects" {
				return s3test.None
			}
			setLists(server, false)
			return fault
		})
		for _, code := range codes {
			err := h.call(t.Context())
			if wantCode(t, err, code); code == wire.CodeRemoteError {
				wantsPart(t, err, code, text)
			}
			later(h.files, server)
		}
		server.Fail(nil)
		setLists(server, true)
		h.mustDelete()
		h.mustComeBack()
		wantVisible(t, server, "d/a", "a", "d/b", "b", "other", "o")
	}

	server, h := start()
	h.mustDelete()
	setLists(server, false)
	h.isBack, h.begun = true, false
	wantsPart(t, h.call(t.Context()), wire.CodeRemoteError, text)
	to, _ := objectStore(t, nil)
	e := queue.Erase{Things: []queue.Erased{h.fromShelf()}}
	n, err := eraseIn(t.Context(), t, to, server, New(runtime), e)
	if wantsPart(t, err, wire.CodeRemoteError, text); len(n.ended) > 0 {
		t.Errorf("it has ended with %v", n.ended)
	}
	setLists(server, true)
	n, err = eraseIn(t.Context(), t, to, server, New(runtime), e)
	n.wantGone(t, err, "d")
	wantVisible(t, server, "other", "o")
}
