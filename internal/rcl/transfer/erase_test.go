package transfer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	system "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The folder of an operation, as TrashFolder makes it, and the things in it.
const (
	operation = "2026-12-25_100000_k3v9qx2m7abc"
	inTrash   = "docs/.filebridge-trash/" + operation
)

// everyEraser runs a test for each kind of connection that can delete for good.
func everyEraser(t *testing.T, test func(t *testing.T, to *target)) {
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	for name, make := range map[string]func(t *testing.T) *target{
		"local":          func(t *testing.T) *target { return localDisk(t) },
		"openssh":        func(t *testing.T) *target { return openSSH(t, nil) },
		"openssh-behind": func(t *testing.T) *target { return openSSHBehind(t) },
		"package sftp": func(t *testing.T) *target {
			to, _ := sftpOn(t, testssh.Config{})
			return to
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, make(t))
		})
	}
}

// news is what an Erase has told.
type news struct {
	mu    sync.Mutex
	gone  int64
	ended map[string]error
	parts map[string]bool // of those that have ended, whether a part is gone
	calls int
	// onGone runs when something is gone.
	onGone func(things int64)
	links  map[string]int // how often the call has told of each, by the name of the thing and the path from it
	onLink func(name string) error
}

func (n *news) erasing(t testing.TB) queue.Erasing {
	n.ended, n.parts, n.links = map[string]error{}, map[string]bool{}, map[string]int{}
	return queue.Erasing{
		Gone: func(things int64) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if things < n.gone {
				t.Errorf("%d things are gone, and before there were %d", things, n.gone)
			}
			n.gone = things
			if n.calls++; n.onGone != nil {
				n.onGone(things)
			}
		},
		Ended: func(name string, partly bool, err error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if _, again := n.ended[name]; again || partly && err == nil {
				t.Errorf("%q has ended twice, or is gone and only partly: %t, %v", name, partly, err)
			}
			n.ended[name], n.parts[name] = err, partly
		},
		Link: func(name, path string) error {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.links[name+":"+path]++; n.onLink != nil {
				return n.onLink(name)
			}
			return nil
		},
	}
}

// wantGone fails unless all of the things have ended without an error.
func (n *news) wantGone(t testing.TB, err error, names ...string) {
	t.Helper()
	if err != nil {
		t.Errorf("the call: %v", err)
	}
	for _, name := range names {
		if err, isOver := n.ended[name]; !isOver || err != nil {
			t.Errorf("%q: ended %t, %v", name, isOver, err)
		}
	}
	if len(n.ended) != len(names) {
		t.Errorf("%d things have ended, want %d: %v", len(n.ended), len(names), n.ended)
	}
}

// wantStays fails unless a thing has ended with a code.
func (n *news) wantStays(t testing.TB, name string, code wire.Code) {
	t.Helper()
	if err := n.ended[name]; err == nil || wire.CodeOf(err) != code {
		t.Errorf("%q: got error %v, want code %s", name, err, code)
	}
}

// checkOwn stops a test that is about to delete something outside of its own folder.
func checkOwn(t testing.TB, root string) {
	t.Helper()
	own, err := filepath.EvalSymlinks(filepath.Dir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || !strings.HasPrefix(real, own+string(filepath.Separator)) {
		t.Fatalf("%s is not in the folder of the test, %s: %v", real, own, err)
	}
}

// things describes what is in the trash as the list has it. The names of a call with the same ones have the
// same ids.
func (g *target) things(t testing.TB, names ...string) queue.Erase {
	t.Helper()
	e := queue.Erase{Folder: g.at(inTrash), Operation: operation, Whole: true}
	for _, name := range names {
		thing := queue.Erased{ID: fmt.Sprintf("e%x", name), Name: name}
		if len(thing.ID) > 64 {
			thing.ID = thing.ID[:64]
		}
		if entry, err := New(runtime).Look(t.Context(), g.at(inTrash+"/"+name)); err == nil {
			thing.Kind, thing.Size, thing.MTime = entry.Kind, entry.Size, entry.MTime
		}
		e.Things = append(e.Things, thing)
	}
	return e
}

func (g *target) erase(t testing.TB, e queue.Erase) (*news, error) {
	t.Helper()
	checkOwn(t, g.root)
	n := &news{}
	err := New(runtime).Erase(t.Context(), e, n.erasing(t))
	return n, err
}

func (g *target) isThere(path string) bool {
	_, err := os.Lstat(filepath.Join(g.root, filepath.FromSlash(path)))
	return err == nil
}

// precious makes things outside of the trash, and links in the trash that lead to them in every way. It
// returns a check that nothing outside has changed.
func precious(t testing.TB, to *target, in string) (check func()) {
	t.Helper()
	for _, name := range []string{"docs/films/a", "docs/films/sub/b", "docs/film", "far/away/c"} {
		to.write(name, "precious")
	}
	folder(t, to.root, "docs/empty")
	folder(t, to.root, in)
	up := strings.Repeat("../", strings.Count(in, "/")) // to docs
	for name, target := range map[string]string{
		"to a folder": up + "films", "to a file": up + "film", "to an empty folder": up + "empty", "to nothing": "nowhere",
		"to itself": "to itself", "above": "..", "to the top": up + "..",
		"absolute": to.root + "/docs/films", "absolute file": to.root + "/docs/film", "far": to.root + "/far",
	} {
		link(t, to.root, in+"/"+name, target)
	}
	return func() {
		t.Helper()
		wantTree(t, filepath.Join(to.root, "docs/films"), map[string]string{"a": "precious", "sub/": "", "sub/b": "precious"})
		wantTree(t, filepath.Join(to.root, "far"), map[string]string{"away/": "", "away/c": "precious"})
		to.wantFile(t, "docs/film", "precious")
		if !to.isThere("docs/empty") {
			t.Error("the empty folder is gone")
		}
	}
}

func TestErase(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		to.write(inTrash+"/photos/2019/a.jpg", "A")
		to.write(inTrash+"/photos/2019/deep/er/b.jpg", "B")
		to.write(inTrash+"/photos/c.jpg", "C")
		to.write(inTrash+"/file", "F")
		to.write(inTrash+"/other", "O")
		to.write("docs/.filebridge-trash/2026-12-24_100000_a/photos/x", "X")
		folder(t, to.root, inTrash+"/photos/empty")
		folder(t, to.root, inTrash+"/empty")
		check := precious(t, to, inTrash+"/photos/2019")
		link(t, to.root, inTrash+"/shortcut", "../../films")
		link(t, to.root, inTrash+"/dead", "../nowhere")

		e := to.things(t, "photos", "file", "empty", "shortcut", "dead")
		n, err := to.erase(t, e)
		n.wantGone(t, err, "photos", "file", "empty", "shortcut", "dead")
		if n.gone != 5+3+10+4 { // folders and files of photos, its links, and the rest
			t.Errorf("%d things are gone", n.gone)
		}
		check()
		want := map[string]string{
			operation + "/": "", operation + "/other": "O",
			"2026-12-24_100000_a/": "", "2026-12-24_100000_a/photos/": "", "2026-12-24_100000_a/photos/x": "X",
		}
		wantTree(t, filepath.Join(to.root, "docs/.filebridge-trash"), want)

		// The queue may not have heard of the end.
		for _, e.Ask = range []bool{true, false} {
			n, err = to.erase(t, e)
			n.wantGone(t, err, "photos", "file", "empty", "shortcut", "dead")
		}
		e = to.things(t, "other")
		e.Ask = true
		if n, err := to.erase(t, e); err != nil || len(n.ended) != 0 {
			t.Errorf("what is still there has ended with %v, %v", n.ended, err)
		}
		wantTree(t, filepath.Join(to.root, "docs/.filebridge-trash"), want)
	})
}

// A link was chosen, and lists show what it leads to.
func TestEraseALink(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		check := precious(t, to, inTrash)
		names := []string{
			"to a folder", "to a file", "to an empty folder", "to nothing", "to itself", "above", "to the top", "absolute",
			"absolute file", "far",
		}
		n, err := to.erase(t, to.things(t, names...))
		n.wantGone(t, err, names...)
		check()
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
	})
}

// Names in every form that a disk can have. A wrong reading would hit another one.
// Entries of the list can seem to be inside of a thing although the way to them leads through a link. What is
// behind that stays, so the caller hears of each link before anything of the thing is gone.
func TestEraseTellsOfLinks(t *testing.T) {
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	everyEraser(t, func(t *testing.T, to *target) {
		for _, name := range []string{"far/" + trash + "/x", "far/sub/" + trash + "/y", inTrash + "/home/real/" + trash + "/z", inTrash + "/home/a"} {
			to.write(name, "x")
		}
		link(t, to.root, inTrash+"/home/far", to.root+"/far")
		link(t, to.root, inTrash+"/home/real/far", to.root+"/far/sub")
		link(t, to.root, inTrash+"/home/other", to.root+"/far")
		link(t, to.root, inTrash+"/link", to.root+"/far")
		e := to.things(t, "home", "link")
		e.Things[0].Holds = []string{"far/" + trash, "far/sub/" + trash, "gone/" + trash, "real/" + trash, "real/far/" + trash}
		e.Things[1].Holds = []string{trash, "sub/" + trash}
		far, home := tree(t, filepath.Join(to.root, "far")), tree(t, filepath.Join(to.root, inTrash))

		full := errors.New("the disk with the list is full")
		n := &news{onLink: func(string) error { return full }}
		checkOwn(t, to.root)
		if err := New(runtime).Erase(t.Context(), e, n.erasing(t)); !errors.Is(err, full) || len(n.ended) != 0 {
			t.Errorf("without the list: %v, %v", err, n.ended)
		}
		wantTree(t, filepath.Join(to.root, inTrash), home)

		n = &news{onLink: func(name string) error {
			for _, path := range map[string][]string{"home": {"home/a", "home/far", "home/real/far"}, "link": {"link"}}[name] {
				if !to.isThere(inTrash + "/" + path) {
					t.Errorf("%s is gone, and the caller has not heard of all links yet", path)
				}
			}
			return nil
		}}
		err := New(runtime).Erase(t.Context(), e, n.erasing(t))
		n.wantGone(t, err, "home", "link")
		if want := map[string]int{"home:far": 1, "home:real/far": 1, "link:": 1}; !maps.Equal(n.links, want) {
			t.Errorf("links: %v, want %v", n.links, want)
		}
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
		wantTree(t, filepath.Join(to.root, "far"), far)
	})
}

// The way to a link goes through folders whose names the connection writes in another way than the server.
func TestEraseTellsOfLinksBehindStrangeNames(t *testing.T) {
	t.Parallel()
	const trash = ".filebridge-trash/2026-12-24_100000_a"
	everyEraser(t, func(t *testing.T, to *target) {
		in := filepath.Join(to.root, inTrash, "home")
		want := map[string]int{}
		for _, name := range []string{"plain", "tab\tx", "line\nx", "a\u201b\uff0fb", "a\uff0fb", "a\u201bb", "a\u201b\u201bb", "\u2409", "back\\slash", "space ", "dot.", "%2F"} {
			to.write(inTrash+"/home/"+name+"/file", "x")
			link(t, in, name+"/link", to.root+"/far")
		}
		to.write("far/"+trash+"/x", "x")
		listing, err := New(runtime).List(t.Context(), to.at(inTrash+"/home"))
		if err != nil || len(listing.Entries) != 12 {
			t.Fatalf("%d entries, %v", len(listing.Entries), err)
		}
		e := to.things(t, "home")
		for _, entry := range listing.Entries {
			e.Things[0].Holds = append(e.Things[0].Holds, entry.Name+"/link/"+trash)
			want["home:"+entry.Name+"/link"] = 1
		}
		n, err := to.erase(t, e)
		n.wantGone(t, err, "home")
		if !maps.Equal(n.links, want) {
			t.Errorf("links: %v, want %v", n.links, want)
		}
		to.wantFile(t, "far/"+trash+"/x", "x")
	})
}

// Where nobody can see whether there is a link on the way, the thing stays.
func TestEraseWithoutKnowingTheLinks(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		if os.Geteuid() == 0 {
			t.Skip("no folder is closed")
		}
		to.write(inTrash+"/home/closed/a", "x")
		to.write(inTrash+"/home/b", "x")
		closed := filepath.Join(to.root, inTrash, "home/closed")
		if err := os.Chmod(closed, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		e := to.things(t, "home")
		e.Things[0].Holds = []string{"closed/a/.filebridge-trash/2026-12-24_100000_a"}
		n, err := to.erase(t, e)
		if err != nil || len(n.links) != 0 || n.parts["home"] {
			t.Errorf("%v, %v, partly %v", err, n.links, n.parts)
		}
		n.wantStays(t, "home", wire.CodeRemoteDenied)
		to.wantFile(t, inTrash+"/home/b", "x")
	})
}

// An interrupted call says of each thing that it has not begun with that nothing has happened to it, and does not
// begin with it any more: by then somebody can have put it back.
func TestEraseEndsWhatItHasNotBegunWith(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		var names []string
		for i := range 60 {
			names = append(names, fmt.Sprint(i))
			for j := range 40 {
				to.write(fmt.Sprintf("%s/%d/sub/%d", inTrash, i, j), "x")
			}
		}
		// The call tells of this link before it begins with the thing, and that is when it is cancelled.
		folder(t, to.root, "far")
		link(t, to.root, inTrash+"/30/far", to.root+"/far")
		e := to.things(t, names...)
		e.Things[30].Holds = []string{"far/.filebridge-trash/2026-12-24_100000_a"}
		before := map[string]map[string]string{}
		for _, name := range names {
			before[name] = tree(t, filepath.Join(to.root, inTrash, name))
		}
		checkOwn(t, to.root)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		n := &news{onLink: func(string) error { cancel(); return nil }}
		files := New(runtime)
		if err := files.Erase(ctx, e, n.erasing(t)); err == nil {
			t.Fatal("the call has not noticed that it was cancelled")
		}
		untouched := 0
		for name, err := range n.ended {
			if err == nil {
				continue
			}
			if untouched++; n.parts[name] || !errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v, partly %t", name, err, n.parts[name])
			}
			wantTree(t, filepath.Join(to.root, inTrash, name), before[name])
		}
		if untouched < 10 {
			t.Errorf("the call has not begun with only %d things", untouched)
		}
		// The next call waits for the end of the first one, and deletes the rest.
		n = &news{}
		err := files.Erase(t.Context(), e, n.erasing(t))
		n.wantGone(t, err, names...)
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
	})
}

// inFolder is what is in the folder of an operation. What nobody may read is left out.
func inFolder(root string) map[string]string {
	all := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		content, _ := os.ReadFile(path)
		all[filepath.ToSlash(strings.TrimPrefix(path, root))] = fmt.Sprintf("%s %q", entry.Type(), content)
		return nil
	})
	return all
}

// takeUntouched takes the things out of ended with which an interrupted call has not begun, as it says with its own
// error. Nothing may have happened to them since before.
func takeUntouched(t testing.TB, root string, before map[string]string, ended map[string]error, err error) {
	t.Helper()
	now := inFolder(root)
	for name, end := range ended {
		if err == nil || end != err {
			continue
		}
		delete(ended, name)
		for path, content := range before {
			if (path == "/"+name || strings.HasPrefix(path, "/"+name+"/")) && now[path] != content {
				t.Errorf("the call says that it has not touched %q, and %s was %s and is %s", name, path, content, now[path])
			}
		}
	}
}

func TestNothingBeginsAfterTheEndOfTheCall(t *testing.T) {
	t.Parallel()
	errSignIn, errHostKey := wire.Errorf(wire.CodeRemoteAuthFailed, "x"), wire.Errorf(wire.CodeTrustRequired, "x")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, test := range map[string]struct {
		ctx context.Context
		err error
		ask bool
		end error // of what has not begun
	}{
		"cancelled": {ctx, context.Canceled, false, context.Canceled}, "at work": {t.Context(), errAtWork, false, errAtWork},
		"another sign-in": {t.Context(), errSignIn, false, errSignIn}, "a new host key": {t.Context(), errHostKey, false, errHostKey},
		"another reason": {t.Context(), errOther("x"), false, nil}, "no error": {t.Context(), nil, false, nil}, "a question": {ctx, context.Canceled, true, nil},
	} {
		n := &news{}
		w := &erasing{Erase: queue.Erase{Things: []queue.Erased{{Name: "a"}, {Name: "b"}}, Ask: test.ask}, on: n.erasing(t), begun: map[string]bool{}}
		isFirst := w.begins("a")
		w.stop(test.ctx, test.err)
		if isAfter := w.begins("b"); !isFirst || isAfter {
			t.Errorf("%s: %t before the end, and %t after it", name, isFirst, isAfter)
		}
		if err, hasEnded := n.ended["b"]; hasEnded != (test.end != nil) || err != test.end || len(n.ended) > 1 || n.parts["b"] {
			t.Errorf("%s: %v, partly %v", name, n.ended, n.parts)
		}
	}
}

func TestEraseNames(t *testing.T) {
	t.Parallel()
	if system.GOOS == "darwin" {
		t.Skip("its disks do not take all of these names")
	}
	everyEraser(t, func(t *testing.T, to *target) {
		names := []string{
			"\xff\xfe not utf-8", "latin1 \xe9", "back\\slash", "new\nline", "tab\t", " ", "  spaces  ", "trailing.", "...", "..a",
			"-rf", "*", "?", "[a]", "~", "~root", "$HOME", "`id`", "'", `"`, "\x01\x7f", "\uff0f", "\u201b\uff0f", "\uff05\uff12\uff26", "%2F", "%00",
			"\u202e rtl", "e\u0301", "\u00e9", strings.Repeat("x", 255), "a:b", "\u2024\u2024", "\uff0e\uff0e", "\u201b\uff0e", "\u2400", "\u240a",
		}
		similar := []string{"\ufffd\ufffd not utf-8", "latin1 ", "back", "new", "line", "x", "..b", "\u2025"}
		in := filepath.Join(to.root, inTrash)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range names {
			must(os.MkdirAll(in+"/thing/"+name+"/"+name, 0o700))
			must(os.WriteFile(in+"/thing/"+name+"/"+name+"/file", nil, 0o600))
			must(os.MkdirAll(in+"/thing/all of them", 0o700))
			must(os.WriteFile(in+"/thing/all of them/"+name, nil, 0o600))
			must(os.MkdirAll(in+"/"+name, 0o700))
			must(os.WriteFile(in+"/"+name+"/file", nil, 0o600))
		}
		for _, name := range similar {
			must(os.WriteFile(in+"/"+name, nil, 0o600))
		}
		n, err := to.erase(t, to.things(t, "thing"))
		n.wantGone(t, err, "thing")
		// The names of the things themselves come from a list.
		listing, err := New(runtime).List(t.Context(), to.at(inTrash))
		if err != nil || len(listing.Entries) != len(names)+len(similar) {
			t.Fatalf("%d entries, %v", len(listing.Entries), err)
		}
		var chosen []string
		for _, entry := range listing.Entries {
			if entry.Kind == wire.Folder {
				chosen = append(chosen, entry.Name)
			}
		}
		n, err = to.erase(t, to.things(t, chosen...))
		n.wantGone(t, err, chosen...)
		want := map[string]string{}
		for _, name := range similar {
			want[name] = ""
		}
		wantTree(t, in, want)
	})
}

// Something that is not the thing of the list stays.
func TestEraseOnlyWhatWasPutThere(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		check := precious(t, to, inTrash)
		for _, name := range []string{"size", "time", "was a folder", "same", "same time", "no time"} {
			to.write(inTrash+"/"+name, "content")
		}
		to.write(inTrash+"/was a file/x", "X")
		to.write(inTrash+"/folder/x", "X")
		names := []string{"size", "time", "was a folder", "was a file", "same", "same time", "folder", "to a folder", "no time"}
		e := to.things(t, names...)
		if err := os.Chtimes(filepath.Join(to.root, inTrash, "no time"), time.Time{}, time.Unix(0, 0)); err != nil { // as if nobody knew it
			t.Fatal(err)
		}
		size, long, moment := int64(3), time.Now().Add(-time.Hour), *e.Things[5].MTime
		moment = moment.Add(900 * time.Millisecond) // some disks and lists have only seconds
		e.Things[0].Size = &size
		e.Things[1].MTime = &long
		e.Things[2].Kind, e.Things[2].Size, e.Things[2].MTime = wire.Folder, nil, nil
		e.Things[3].Kind = wire.File
		e.Things[4].Kind, e.Things[4].Size, e.Things[4].MTime = "", nil, nil // nobody knows more
		e.Things[5].MTime = &moment
		e.Things[7].Kind = wire.Folder // what the link leads to
		n, err := to.erase(t, e)
		if err != nil {
			t.Error(err)
		}
		stay := []string{"size", "time", "was a folder", "was a file", "no time"}
		if strings.HasSuffix(t.Name(), "/local") {
			stay = append(stay, "to a folder") // whose list shows links
		}
		for _, name := range stay {
			n.wantStays(t, name, wire.CodeChanged)
			if n.parts[name] || !to.isThere(inTrash+"/"+name) {
				t.Errorf("%q: partly %t, there %t", name, n.parts[name], to.isThere(inTrash+"/"+name))
			}
		}
		for _, name := range names {
			if err, isOver := n.ended[name]; !isOver || err == nil && to.isThere(inTrash+"/"+name) {
				t.Errorf("%q: %t, %v", name, isOver, err)
			}
		}
		if len(n.ended) != len(names) || to.isThere(inTrash+"/same") || to.isThere(inTrash+"/folder") {
			t.Errorf("%v", n.ended)
		}
		check()
	})
}

// With this option, lists of the local disk show what a link leads to, as those of the servers do.
func TestEraseALinkThatIsListedAsItsTarget(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	root := t.TempDir()
	to := onDisk(t, connect(t, "local", root, map[string]string{"copy_links": "true"}), root)
	check := precious(t, to, inTrash)
	e := to.things(t, "to a folder", "to a file", "to nothing")
	if e.Things[0].Kind != wire.Folder || e.Things[1].Kind != wire.File {
		t.Fatalf("the list has %+v", e.Things)
	}
	n, err := to.erase(t, e)
	n.wantGone(t, err, "to a folder", "to a file", "to nothing")
	if to.isThere(inTrash+"/to a folder") || to.isThere(inTrash+"/to a file") {
		t.Error("the links are still there")
	}
	check()
}

// The reasons go to the database of the queue, so no secret may be in them.
func TestEraseTellsNoSecrets(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(string, string, string, func() error) error {
		return errors.New("you are " + testssh.Password)
	}})
	to.write(inTrash+"/a", "A")
	n, err := to.erase(t, to.things(t, "a"))
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "a", wire.CodeRemoteError)
	if text := fmt.Sprint(n.ended["a"]); !strings.Contains(text, "you are") || strings.Contains(text, testssh.Password) {
		t.Errorf("%s", text)
	}
}

// The folder of the operation is another one, or not there, or a link leads to it.
func TestEraseInAnotherFolder(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		to.write(inTrash+"/a", "A")
		to.write("elsewhere/"+operation+"/a", "A")
		to.write("elsewhere2/a", "A")
		to.write("plain/"+operation+"/a", "A")
		folder(t, to.root, "one")
		link(t, to.root, "one/.filebridge-trash", "../elsewhere")
		folder(t, to.root, "two/.filebridge-trash")
		link(t, to.root, "two/.filebridge-trash/"+operation, "../../elsewhere2")
		folder(t, to.root, "three")
		link(t, to.root, "three/.filebridge-trash-"+operation, "../elsewhere2")
		folder(t, to.root, "four")
		to.write("four/.filebridge-trash", "a file")
		folder(t, to.root, "without/.filebridge-trash")
		before := tree(t, to.root)
		e := to.things(t, "a")
		e.Things[0].Size, e.Things[0].MTime = nil, nil // the others with this name are from another moment
		for path, want := range map[string]wire.Code{
			"one/.filebridge-trash/" + operation: wire.CodeChanged, "two/.filebridge-trash/" + operation: wire.CodeChanged,
			"three/.filebridge-trash-" + operation: wire.CodeChanged, "plain/" + operation: wire.CodeChanged, "docs": wire.CodeChanged,
			"docs/.filebridge-trash": wire.CodeChanged, inTrash + "x": wire.CodeChanged, inTrash + "/a": wire.CodeChanged,
			"without/.filebridge-trash/" + operation: wire.CodePathNotFound, "gone/.filebridge-trash/" + operation: wire.CodePathNotFound,
			"without/.filebridge-trash-" + operation: wire.CodePathNotFound,
		} {
			e.Folder.Path = path
			for _, e.Ask = range []bool{false, true} {
				n, err := to.erase(t, e)
				if wire.CodeOf(err) != want || len(n.ended) != 0 {
					t.Errorf("%s: got error %v and %v, want code %s", path, err, n.ended, want)
				}
			}
		}
		e.Folder.Path, e.Ask = "four/.filebridge-trash/"+operation, false
		if n, err := to.erase(t, e); err == nil || len(n.ended) != 0 {
			t.Errorf("a file in place of the trash: %v, %v", err, n.ended)
		}
		wantTree(t, to.root, before)

		// Everything else that TrashFolder makes is fine, and so is a link above.
		folder(t, to.root, "real")
		link(t, to.root, "by link", "real")
		for _, trash := range []string{".filebridge-trash-", "filebridge-trash/", "filebridge-trash-"} {
			to.write("real/"+trash+operation+"/a", "A")
			e.Folder.Path = "by link/" + trash + operation
			n, err := to.erase(t, e)
			n.wantGone(t, err, "a")
			if to.isThere("real/" + trash + operation + "/a") {
				t.Errorf("%s: it is still there", trash)
			}
		}
	})
}

// A name of the list can only be one in the folder.
func TestEraseOutsideOfTheFolder(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		to.write(inTrash+"/folder/x", "X")
		to.write(inTrash+"/a", "A")
		to.write("docs/b", "B")
		before := tree(t, to.root)
		e := queue.Erase{Folder: to.at(inTrash), Operation: operation}
		names := []string{"", ".", "..", "../../b", "folder/x", "folder/../a", "/a", "a/", "a\x00"}
		for i, name := range names {
			e.Things = append(e.Things, queue.Erased{ID: fmt.Sprint("x", i), Name: name})
		}
		n, err := to.erase(t, e)
		if err != nil || len(n.ended) != len(names) {
			t.Errorf("%v, %v", n.ended, err)
		}
		for name, err := range n.ended {
			if err == nil {
				t.Errorf("%q is gone", name)
			}
		}
		wantTree(t, to.root, before)
		for _, wrong := range []string{"", "..", operation + "x", "a/b"} {
			e.Operation = wrong
			if n, err := to.erase(t, e); wire.CodeOf(err) != wire.CodeChanged || len(n.ended) != 0 {
				t.Errorf("operation %q: %v", wrong, err)
			}
		}
	})
}

// Go modules, for example, have folders in which not even their owner may write.
func TestEraseReadOnlyFolders(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root may write everywhere")
	}
	everyEraser(t, func(t *testing.T, to *target) {
		check := precious(t, to, inTrash+"/thing/mod")
		for _, name := range []string{"mod/pkg/a.go", "mod/pkg/sub/b.go", "none/c", "no way in/d/e", "only through/f", "g"} {
			to.write(inTrash+"/thing/"+name, "x")
		}
		folder(t, to.root, inTrash+"/thing/empty")
		at := func(name string) string { return filepath.Join(to.root, inTrash, "thing", name) }
		modes := map[string]os.FileMode{
			"g": 0, "mod/pkg/a.go": 0o444, "mod/pkg/sub": 0o555, "mod/pkg": 0o555, "mod": 0o555, "none": 0, "no way in": 0o600,
			"only through": 0o111, "empty": 0o555,
		}
		for _, name := range []string{"g", "mod/pkg/a.go", "mod/pkg/sub", "mod/pkg", "mod", "none", "no way in", "only through", "empty"} {
			if err := os.Chmod(at(name), modes[name]); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(filepath.Join(to.root, "docs/films"), 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { open(to.root) })
		n, err := to.erase(t, to.things(t, "thing"))
		check()
		if info, err := os.Stat(filepath.Join(to.root, "docs/films")); err != nil || info.Mode().Perm() != 0o555 {
			t.Errorf("what a link leads to has other rights now: %v, %v", info.Mode(), err)
		}
		n.wantGone(t, err, "thing")
		if to.isThere(inTrash + "/thing") {
			t.Error("it is still there")
		}
	})
}

// open gives the test the right to delete its folders again.
func open(root string) {
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, _ error) error {
		if entry != nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
}

// Who may not change the folder of the operation deletes nothing, and hears why.
func TestEraseWithoutTheRight(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root may write everywhere")
	}
	everyEraser(t, func(t *testing.T, to *target) {
		to.write(inTrash+"/a", "A")
		folder(t, to.root, inTrash+"/empty")
		e := to.things(t, "a", "empty")
		closed := filepath.Join(to.root, inTrash)
		if err := os.Chmod(closed, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		n, err := to.erase(t, e)
		if err != nil {
			t.Error(err)
		}
		for _, name := range []string{"a", "empty"} {
			n.wantStays(t, name, wire.CodeRemoteDenied)
			if n.parts[name] || !strings.Contains(fmt.Sprint(n.ended[name]), "permission denied") {
				t.Errorf("%q: partly %t, %v", name, n.parts[name], n.ended[name])
			}
		}
		wantTree(t, closed, map[string]string{"a": "A", "empty/": ""})
	})
}

func TestEraseIsNotPossibleEverywhere(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]*target{"webdav": webDAV(t, nil), "ftp": ftpServer(t, ftpConfig{isUnknown: true}), "service": service(t, nil)} {
		to.write(inTrash+"/a", "A")
		n, err := to.erase(t, to.things(t, "a"))
		if wire.CodeOf(err) != wire.CodeCannotErase || len(n.ended) != 0 {
			t.Errorf("%s: %v, %v", name, err, n.ended)
		}
		to.wantFile(t, inTrash+"/a", "A")
	}
}

// After a pause the walk may still wait for an answer. The next call must not begin before that has come, and
// neither may one that only asks.
func TestEraseWaitsForTheLastCall(t *testing.T) {
	t.Parallel()
	started, wait := make(chan bool), make(chan bool)
	release := sync.OnceFunc(func() { close(wait) })
	t.Cleanup(release)
	var removes atomic.Int32
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Remove" && removes.Add(1) == 1 {
			started <- true
			<-wait
		}
		return do()
	}})
	to.write(inTrash+"/a", "A")
	files := New(runtime)
	e := to.things(t, "a")
	checkOwn(t, to.root)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	first := &news{}
	go func() { ended <- files.Erase(ctx, e, first.erasing(t)) }()
	<-started
	cancel()
	if err := <-ended; err == nil || errors.Is(err, queue.ErrAtWork) {
		t.Errorf("the first call: %v", err)
	}
	for _, e.Ask = range []bool{true, false} {
		var n *news
		err := shortly(t, isStillAtIt, func(ctx context.Context) error {
			n = &news{}
			return files.Erase(ctx, e, n.erasing(t))
		})
		// This call has not touched it, but the first one has.
		if !errors.Is(err, queue.ErrAtWork) || wire.CodeOf(err) != wire.CodeRemoteTimeout || !e.Ask && n.ended["a"] != err || e.Ask && len(n.ended) != 0 {
			t.Errorf("ask %t: %v, %v", e.Ask, err, n.ended)
		}
	}
	release()
	e.Ask = true
	n := &news{}
	n.wantGone(t, files.Erase(t.Context(), e, n.erasing(t)), "a")
	first.mu.Lock()
	defer first.mu.Unlock()
	if len(first.ended) != 0 {
		t.Errorf("the first call has said %v after its end", first.ended)
	}
	if removes.Load() != 1 {
		t.Errorf("%d requests", removes.Load())
	}
}

// makeTree writes folders with files into the trash.
func makeTree(t testing.TB, to *target, name string, folders, files int) {
	t.Helper()
	for i := range folders {
		at := filepath.Join(to.root, inTrash, name, fmt.Sprint(i%7), fmt.Sprint(i))
		if err := os.MkdirAll(at, 0o700); err != nil {
			t.Fatal(err)
		}
		for j := range files {
			if err := os.WriteFile(filepath.Join(at, fmt.Sprint(j)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Each call is ended after a while, and the next one goes on, until everything is gone.
func TestEraseGoesOn(t *testing.T) {
	t.Parallel()
	everyEraser(t, func(t *testing.T, to *target) {
		makeTree(t, to, "big", 60, 40)
		to.write(inTrash+"/file", "F")
		check := precious(t, to, inTrash+"/big")
		files := New(runtime)
		e := to.things(t, "big", "file")
		all := map[string]error{}
		calls := 0
		for len(all) < 2 {
			if calls++; calls > 500 {
				t.Fatal("it never ends")
			}
			checkOwn(t, to.root)
			// Longer and longer, because on a slow computer nothing at all may happen in a short time.
			ctx, cancel := context.WithTimeout(t.Context(), time.Duration(calls+calls*calls/50)*2*time.Millisecond)
			n := &news{}
			err := files.Erase(ctx, e, n.erasing(t))
			cancel()
			if err != nil && !wire.CodeOf(err).Retryable() {
				t.Fatalf("call %d: %v", calls, err)
			}
			n.mu.Lock()
			for name, end := range n.ended {
				if end != nil && end == err { // the call has not begun with it
					continue
				}
				if all[name] = end; end != nil {
					t.Errorf("%s: %v", name, end)
				}
			}
			n.mu.Unlock()
			check()
		}
		wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
	})
}

// The connection ends before or after each single change on the server. The next calls go on, and whatever the
// first one says to be gone is.
func TestEraseLosesTheConnection(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	for _, test := range []struct {
		isDone bool
		again  bool // there is a rest already of a call that has not come far
		isFull bool // the disk, so that something has to go before anything new can be made
	}{{false, false, false}, {true, false, false}, {false, true, false}, {true, true, false}, {false, false, true}, {true, false, true}} {
		t.Run(fmt.Sprintf("%+v", test), func(t *testing.T) {
			t.Parallel()
			for at := int32(1); ; at++ {
				var changes, room atomic.Int32
				var server *testssh.Server
				var to *target
				to, server = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
					if test.isFull {
						do = onAFullDisk(method, &room, do)
					}
					if changes.Add(1) != at {
						return do()
					}
					if test.isDone {
						_ = do()
					}
					server.DropConnections()
					return syscall.EIO
				}})
				for _, name := range []string{"thing/a", "thing/sub/b", "thing/sub/deeper/c", "file"} {
					to.write(inTrash+"/"+name, "x")
				}
				folder(t, to.root, inTrash+"/thing/empty")
				check := precious(t, to, inTrash+"/thing/sub")
				e := to.things(t, "thing", "file")
				if test.again {
					work := inTrash + "/fb-" + e.Things[0].ID + ".partial"
					folder(t, to.root, work+"/fb-old-folder/in")
					link(t, to.root, work+"/fb-test-link", ".")
				}
				all := map[string]error{}
				calls := 0
				for ; len(all) < 2 && calls < 10; calls++ {
					n, err := to.erase(t, e)
					if err != nil && wire.CodeOf(err) != wire.CodeRemoteUnreachable {
						t.Fatalf("change %d, call %d: %v", at, calls, err)
					}
					for name, end := range n.ended {
						isThere := to.isThere(inTrash + "/" + name)
						if end != nil && end == err { // this call has not begun with it, but perhaps the one before
							continue
						}
						if all[name] = end; end != nil || isThere {
							t.Errorf("change %d: %s is there: %t, %v", at, name, isThere, end)
						}
					}
				}
				check()
				wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
				server.Close()
				if t.Failed() {
					t.Fatalf("change %d", at)
				}
				if changes.Load() < at { // it was never cut
					if calls != 1 || at < 20 {
						t.Errorf("%d calls and %d changes, so the test tests nothing", calls, at)
					}
					break
				}
			}
		})
	}
}

// onAFullDisk lets only so many new things be made as were deleted before.
func onAFullDisk(method string, room *atomic.Int32, do func() error) func() error {
	return func() error {
		isNew := method == "Mkdir" || method == "Symlink"
		if isNew && room.Add(-1) < 0 {
			room.Add(1)
			return syscall.ENOSPC
		}
		err := do()
		if isNew == (err != nil) && (isNew || method == "Remove" || method == "Rmdir") {
			room.Add(1)
		}
		return err
	}
}

// Somebody else exchanges the folder of the operation for a link after the first look, to a place with a thing
// of the same name, size and time.
func TestEraseAfterTheTrashBecameALink(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	for _, test := range []struct {
		name    string
		isLater bool // when the folder in which it is emptied is made, and not at the first look
	}{{"a", false}, {"folder", false}, {"folder", true}} {
		name := test.name
		var to *target
		var once sync.Once
		isArmed := atomic.Bool{}
		exchange := func() {
			once.Do(func() {
				at := filepath.Join(to.root, inTrash)
				if err := errors.Join(os.Rename(at, at+"-away"), os.Symlink("../../elsewhere", at)); err != nil {
					t.Error(err)
				}
			})
		}
		to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnStat: func(path string) {
			if isArmed.Load() && !test.isLater && strings.HasSuffix(path, operation+"/"+name) {
				exchange()
			}
		}, OnCommand: func(method, _, _ string, do func() error) error {
			if method == "Mkdir" && test.isLater {
				exchange()
			}
			return do()
		}})
		moment := time.Now().Add(-time.Hour)
		for _, folder := range []string{"elsewhere", inTrash} {
			to.write(folder+"/a", "A")
			to.write(folder+"/folder/x", "X")
			if err := os.Chtimes(filepath.Join(to.root, folder, "a"), moment, moment); err != nil {
				t.Fatal(err)
			}
		}
		e := to.things(t, name)
		isArmed.Store(true)
		n, err := to.erase(t, e)
		if wire.CodeOf(err) != wire.CodeRemoteError || !strings.Contains(fmt.Sprint(err), "is a link") || len(n.ended) != 0 {
			t.Errorf("%s: %v, %v", name, err, n.ended)
		}
		to.wantFile(t, "elsewhere/a", "A")
		to.wantFile(t, "elsewhere/folder/x", "X")
	}
}

// Somebody who may write into the folders of a thing exchanges them for links and back, as fast as he can. He
// has opened them before, so it does not help that they get other places.
func TestEraseWhileSomebodyExchangesFolders(t *testing.T) {
	t.Parallel()
	to := openSSH(t, nil)
	films := map[string]string{}
	for i := range 20 {
		films[fmt.Sprint(i)] = "precious"
		to.write(fmt.Sprintf("films/%d", i), "precious")
	}
	for range 5 {
		stop := make(chan bool)
		var others sync.WaitGroup
		for i := range 10 {
			for j := range 10 {
				to.write(fmt.Sprintf("%s/thing/%d/sub/%d", inTrash, i, j), "x")
			}
			his, err := os.OpenRoot(filepath.Join(to.root, inTrash, "thing", fmt.Sprint(i)))
			if err != nil {
				t.Fatal(err)
			}
			others.Go(func() {
				defer his.Close()
				for {
					select {
					case <-stop:
						return
					case <-time.After(50 * time.Microsecond):
					}
					if his.Rename("sub", "aside") == nil {
						_ = his.Symlink(filepath.Join(to.root, "films"), "sub")
						time.Sleep(50 * time.Microsecond)
						_ = his.Remove("sub")
						_ = his.Rename("aside", "sub")
					}
				}
			})
		}
		e := to.things(t, "thing")
		if _, err := to.erase(t, e); err != nil {
			t.Error(err)
		}
		close(stop)
		others.Wait()
		n, err := to.erase(t, e)
		n.wantGone(t, err, "thing")
	}
	wantTree(t, filepath.Join(to.root, "films"), films)
}

// Such servers show links as folders, in lists or everywhere, or follow them where they should not.
func TestEraseOnServersThatFollowLinks(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	for name, habit := range map[string]testssh.Links{
		"honest": testssh.Honest, "like ProFTPD": testssh.LikeProFTPD, "lists targets": testssh.ListsTargets,
		"no LSTAT": testssh.NoLstat,
	} {
		for _, keeps := range []bool{false, true} {
			config := testssh.Config{Links: habit, OnDisk: func(string) uint64 { return 7 }}
			if keeps {
				config.OnCommand = keepsLinks
			}
			to, _ := sftpOn(t, config)
			to.write(inTrash+"/thing/x", "X")
			to.write(inTrash+"/thing/sub/y", "Y")
			check := precious(t, to, inTrash+"/thing/sub/links")
			link(t, to.root, inTrash+"/shortcut", "../../films")
			link(t, to.root, inTrash+"/empty", "../../empty")
			names := []string{"thing", "shortcut", "empty"}
			e := to.things(t, names...)
			e.Things[1].Holds = []string{".filebridge-trash/2026-12-24_100000_a"}
			n, err := to.erase(t, e)
			check()
			if !keeps {
				n.wantGone(t, err, names...)
				if n.links["shortcut:"] != 1 {
					t.Errorf("%s: the caller has not heard of the link: %v", name, n.links)
				}
				wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})
				continue
			}
			for _, thing := range names {
				if err := n.ended[thing]; err == nil {
					t.Errorf("%s: %s cannot be gone: %v", name, thing, n.ended)
				}
			}
			if !to.isThere(inTrash+"/shortcut") || to.isThere(inTrash+"/thing/x") {
				t.Errorf("%s: %q", name, tree(t, filepath.Join(to.root, inTrash)))
			}
		}
	}
}

// keepsLinks refuses to remove links, but not the one with which the engine tries the server out.
func keepsLinks(method, path, _ string, do func() error) error {
	if info, err := os.Lstat(path); method == "Remove" && err == nil && info.Mode()&os.ModeSymlink != 0 && filepath.Base(path) != "fb-test-link" {
		return syscall.EACCES
	}
	return do()
}

// The library makes ".." of the name "x/..". A path with it would lead out of the trash.
func TestEraseWithNamesThatLeadAway(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, AlsoLists: []string{"x/..", "", "/", "a/../..", "."}})
	to.write(inTrash+"/thing/sub/x", "X")
	to.write(inTrash+"/other", "O")
	check := precious(t, to, inTrash+"/thing/sub")
	n, err := to.erase(t, to.things(t, "thing"))
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "thing", wire.CodeRemoteError)
	if text := fmt.Sprint(n.ended["thing"]); !strings.Contains(text, "which nothing can have") || !n.parts["thing"] {
		t.Errorf("partly %t: %s", n.parts["thing"], text)
	}
	check()
	to.wantFile(t, inTrash+"/other", "O")
}

// A program still has a file open that is deleted, and the disk of the server gives it another name.
func TestEraseWhatIsStillOpen(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	var names atomic.Int32
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Remove" && strings.Contains(path, "open") {
			next := fmt.Sprintf("%s/.fuse_hidden_open%d", filepath.Dir(path), names.Add(1))
			return os.Rename(path, next)
		}
		return do()
	}})
	to.write(inTrash+"/thing/a", "A")
	to.write(inTrash+"/thing/sub/open", "O")
	n, err := to.erase(t, to.things(t, "thing"))
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "thing", wire.CodeInUse)
	if text := fmt.Sprint(n.ended["thing"]); !strings.Contains(text, "/thing/sub\" cannot be deleted") || names.Load() > 20 {
		t.Errorf("after %d names: %s", names.Load(), text)
	}
}

// Somebody has put another folder at the place while the first one was half gone. A name in work shows that.
func TestEraseTheRestAndNotTheNewOne(t *testing.T) {
	t.Parallel()
	to := openSSH(t, nil)
	e := queue.Erase{Folder: to.at(inTrash), Operation: operation, Things: []queue.Erased{{ID: "e1", Name: "thing", Kind: wire.Folder}}}
	to.write(inTrash+"/fb-e1.partial/fb-old-1/a", "A")
	to.write(inTrash+"/fb-e1.partial/fb-old-2/sub/b", "B")
	to.write(inTrash+"/thing/new", "precious")
	n, err := to.erase(t, e)
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "thing", wire.CodeChanged)
	if !n.parts["thing"] {
		t.Error("nobody says that a part is gone")
	}
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{"thing/": "", "thing/new": "precious"})

	// An empty one says nothing: the call may have ended before the folder was moved.
	folder(t, to.root, inTrash+"/fb-e1.partial")
	n, err = to.erase(t, e)
	n.wantGone(t, err, "thing")
	wantTree(t, filepath.Join(to.root, inTrash), map[string]string{})

	// Only the rest is there, and somebody only asks.
	to.write(inTrash+"/fb-e1.partial/fb-old-1/a", "A")
	e.Ask = true
	if n, err := to.erase(t, e); err != nil || len(n.ended) != 0 {
		t.Errorf("%v, %v", n.ended, err)
	}
	to.wantFile(t, inTrash+"/fb-e1.partial/fb-old-1/a", "A")
}

// A list that takes too long is read in parts, and the names that have come are deleted meanwhile.
func TestEraseWithASlowList(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	var lists atomic.Int32 // of the folder with the files, in work
	to, _ := sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: keepsLinks, OnNames: func(path string, offset int64) {
		if !strings.Contains(path, "fb-") || strings.HasSuffix(path, ".partial") {
			return
		}
		if offset == 0 {
			lists.Add(1)
		} else if offset == 100 && lists.Load() == 1 {
			time.Sleep(listFor + 100*time.Millisecond) // the client has asked for the list before
		}
	}})
	makeTree(t, to, "thing", 1, 250)
	if err := os.Rename(filepath.Join(to.root, inTrash, "thing/0/0"), filepath.Join(to.root, inTrash, "files")); err != nil {
		t.Fatal(err)
	}
	link(t, to.root, inTrash+"/files/!", "nowhere") // the first name, which stays
	n, err := to.erase(t, to.things(t, "files"))
	if err != nil {
		t.Error(err)
	}
	n.wantStays(t, "files", wire.CodeRemoteDenied)
	if n.gone != 250 || lists.Load() < 2 || strings.Contains(fmt.Sprint(n.ended["files"]), "the first one") {
		t.Errorf("%d things are gone after %d lists, and %v", n.gone, lists.Load(), n.ended["files"])
	}
}

// A thing counts as gone only if the folder of the trash is there after that.
func TestEraseWhileTheTrashGoesAway(t *testing.T) {
	t.Parallel()
	var to *target
	away := func() error {
		return os.Rename(filepath.Join(to.root, "docs"), filepath.Join(to.root, "unmounted"))
	}
	to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		if method == "Remove" && strings.HasSuffix(path, "/a") {
			if err := away(); err != nil {
				t.Error(err)
			}
			return syscall.ENOENT
		}
		return do()
	}})
	to.write(inTrash+"/a", "A")
	n, err := to.erase(t, to.things(t, "a"))
	if wire.CodeOf(err) != wire.CodeRemoteError || len(n.ended) != 0 {
		t.Errorf("%v, %v", err, n.ended)
	}
	to.wantFile(t, "unmounted/.filebridge-trash/"+operation+"/a", "A")
}

// The same while a folder is being emptied. That something cannot be deleted there any more is no reason to give up a
// single thing: the call ends, and the next one finds out where the trash is.
func TestEraseWhileTheTrashGoesAwayWithAFolder(t *testing.T) {
	t.Parallel()
	for at := int32(1); ; at++ {
		var changes atomic.Int32
		var to *target
		to, _ = sftpOn(t, testssh.Config{Links: testssh.Honest, OnCommand: func(method, _, _ string, do func() error) error {
			if changes.Add(1) == at {
				if err := os.Rename(filepath.Join(to.root, "docs/.filebridge-trash"), filepath.Join(to.root, "rescued")); err != nil {
					t.Error(err)
				}
			}
			return do()
		}})
		for _, name := range []string{"thing/a", "thing/sub/b", "thing/sub/deeper/c"} {
			to.write(inTrash+"/"+name, "x")
		}
		n, err := to.erase(t, to.things(t, "thing"))
		if changes.Load() < at { // it was never taken away
			n.wantGone(t, err, "thing")
			return
		}
		if n.ended["thing"] != nil && n.ended["thing"] != err || err == nil && len(n.ended) == 0 {
			t.Errorf("at change %d: %v, %v", at, err, n.ended)
		}
	}
}

// The server is busy with one large file after some small ones. The caller hears of these meanwhile.
func TestEraseTellsWhatIsGoneWhileTheServerIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var told []int64
		w := &erasing{on: queue.Erasing{Gone: func(things int64) { told = append(told, things) }}, said: time.Now()}
		for range 3 {
			w.wentAway(t.Context(), 1)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !slices.Equal(told, []int64{3}) {
			t.Errorf("after a minute, the caller has heard of %v", told)
		}
	})
}

// On this computer, somebody has put something at the place of a thing, or has taken the whole folder away, between
// the deletion and the moment in which the disk has it.
func TestEraseSettles(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	const question = "something new, for a question"
	for name, change := range map[string]func(to *target) error{
		"something new": func(to *target) error { to.write(inTrash+"/a", "new"); return nil },
		question:        func(to *target) error { to.write(inTrash+"/a", "new"); return nil },
		"taken away": func(to *target) error {
			return os.Rename(filepath.Join(to.root, "docs"), filepath.Join(to.root, "unmounted"))
		},
		"another one": func(to *target) error {
			err := os.Rename(filepath.Join(to.root, "docs"), filepath.Join(to.root, "unmounted"))
			return errors.Join(err, os.MkdirAll(filepath.Join(to.root, inTrash), 0o700))
		},
		"another one beside it": func(to *target) error {
			at := filepath.Join(to.root, inTrash)
			return errors.Join(os.Rename(at, at+"-aside"), os.Mkdir(at, 0o700))
		},
		"another one in its place": func(to *target) error {
			at := filepath.Join(to.root, "docs/.filebridge-trash")
			return errors.Join(os.Rename(at, at+"-aside"), os.MkdirAll(filepath.Join(to.root, inTrash), 0o700))
		},
	} {
		to := localDisk(t)
		folder(t, to.root, inTrash)
		n := &news{}
		err := runtime.UseSoon(t.Context(), to.id, func(ctx context.Context, b *rcl.Backend) error {
			w := &erasing{Erase: to.things(t, "a", "b"), files: &Files{runtime: runtime}, b: b, folder: inTrash, on: n.erasing(t), begun: map[string]bool{}}
			w.Ask = name == question
			trash, err := b.OpenTrash(w.folder, len(w.ways()))
			if err != nil {
				return err
			}
			defer trash.Close()
			if err := change(to); err != nil {
				return err
			}
			return (&erasingOnDisk{erasing: w, trash: trash, gone: w.Things}).settle(ctx)
		})
		if name == question { // which names only what is gone
			n.wantGone(t, err, "b")
			continue
		}
		if name != "something new" {
			// Other codes can mean that nothing has happened.
			if wire.CodeOf(err) != wire.CodeRemoteError || len(n.ended) != 0 {
				t.Errorf("%s: %v, %v", name, err, n.ended)
			}
			continue
		}
		if err != nil || n.ended["b"] != nil || len(n.ended) != 2 || !n.parts["a"] {
			t.Errorf("%s: %v, %v", name, err, n.ended)
		}
		n.wantStays(t, "a", wire.CodeChanged)
	}
}

// To delete something, nobody has to be allowed to read the folder. But only who can open it can wait until the disk has
// it, and before that a thing is not gone.
func TestEraseInAFolderThatCannotBeRead(t *testing.T) {
	t.Parallel()
	if system.GOOS == "windows" {
		t.Skip("nothing can be deleted for good here yet")
	}
	to := localDisk(t)
	to.write(inTrash+"/a", "A")
	to.write(inTrash+"/thing/b", "B")
	e, at := to.things(t, "a", "thing"), filepath.Join(to.root, inTrash)
	if err := os.Chmod(at, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(at, 0o700) })
	n, err := to.erase(t, e)
	info, statErr := os.Stat(at)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if err == nil && info.Mode().Perm() != 0o700 {
		t.Errorf("the call has not opened the folder, and says that all is well: %v", n.ended)
	}
	if system.GOOS == "linux" { // others cannot even hold it
		n.wantGone(t, err, "a", "thing")
	}
}
