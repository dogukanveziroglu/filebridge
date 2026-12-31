package drops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeQueue has transfers that do nothing until a test ends them.
type fakeQueue struct {
	mu        sync.Mutex
	transfers map[string]*wire.Transfer // by the origin
	asked     []wire.NewTransfer
	left      map[string][]wire.Location
	fail      error // of Create, which has made the transfer all the same if makes is true
	makes     bool
	silent    error  // of From and Left
	during    func() // called by From when it has its answer
	changed   func(wire.Transfer)
	removed   func(id string)
}

func (q *fakeQueue) Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail == nil || q.makes {
		q.asked = append(q.asked, n)
		q.transfers[n.Origin] = &wire.Transfer{ID: fmt.Sprintf("t_%d", len(q.asked)), Origin: n.Origin, State: wire.TransferActive, Target: n.Target}
	}
	if q.fail != nil {
		return wire.Transfer{}, q.fail
	}
	return *q.transfers[n.Origin], ctx.Err()
}

func (q *fakeQueue) From(ctx context.Context, origin string) (wire.Transfer, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := errors.Join(q.silent, ctx.Err()); err != nil {
		return wire.Transfer{}, err
	}
	if t := q.transfers[origin]; t != nil {
		found := *t
		if q.during != nil {
			q.during()
		}
		return found, nil
	}
	return wire.Transfer{}, wire.Errorf(wire.CodeNotFound, "none")
}

func (q *fakeQueue) Left(_ context.Context, origin string) (left []wire.Location, isOver, isThere bool, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := q.transfers[origin]
	if t == nil || q.silent != nil {
		return nil, false, false, q.silent
	}
	return q.left[origin], hasEnded(*t), true, nil
}

func (q *fakeQueue) Subscribe(changed func(wire.Transfer), removed func(id string)) {
	q.changed, q.removed = changed, removed
}

func (q *fakeQueue) set(fail error, makes bool, silent error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.fail, q.makes, q.silent = fail, makes, silent
}

// ends changes a transfer and tells the drops.
func (q *fakeQueue) ends(origin string, state wire.TransferState, left ...wire.Location) {
	q.mu.Lock()
	t := q.transfers[origin]
	t.State, q.left[origin] = state, left
	told := *t
	q.mu.Unlock()
	q.changed(told)
}

func (q *fakeQueue) remove(origin string) {
	q.mu.Lock()
	id := q.transfers[origin].ID
	delete(q.transfers, origin)
	q.mu.Unlock()
	q.removed(id)
}

type world struct {
	*Service
	t      *testing.T
	queue  *fakeQueue
	folder string
	room   int64
	beside string // the connection that is on the same disk
	config Config
}

var then = time.Date(2020, 5, 17, 10, 30, 0, 0, time.UTC)

// hasRights says that files have the permissions of Unix. Windows has lists, which a new file takes from its folder, and a mode is only what Go
// makes of it.
const hasRights = runtime.GOOS != "windows"

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, queue: &fakeQueue{transfers: map[string]*wire.Transfer{}, left: map[string][]wire.Location{}}, folder: filepath.Join(t.TempDir(), "filebridge", ".incoming"), room: 1 << 40, beside: wire.LocalID}
	w.config = Config{
		Folder: w.folder, State: "/state", Queue: w.queue, Logger: slog.New(slog.NewTextHandler(t.Output(), nil)),
		At: func(file string) wire.Location {
			return wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.ToSlash(file), "/")}
		},
		Check: func(path string) error {
			if path == "" || strings.Contains(path, "..") {
				return wire.Errorf(wire.CodeBadRequest, "refused")
			}
			return nil
		},
		MayUse:   func() error { return nil },
		Room:     func(string) (int64, error) { return w.room, nil },
		IsBeside: func(target wire.Location) bool { return target.Connection == w.beside },
	}
	w.start()
	return w
}

func (w *world) start() {
	w.t.Helper()
	s, err := Open(w.t.Context(), w.config)
	if err != nil {
		w.t.Fatal(err)
	}
	w.Service = s
	w.t.Cleanup(w.end)
}

func (w *world) end() {
	if err := w.Close(context.Background()); err != nil {
		w.t.Error(err)
	}
}

// begin makes a drop for some files.
func (w *world) begin(files int) (id string) {
	w.t.Helper()
	d, err := w.Create(wire.NewDrop{Target: wire.Location{Connection: "c_1", Path: "photos"}, TargetHas: "a", OnConflict: wire.Replace, Files: files, Bytes: 100})
	if err != nil {
		w.t.Fatal(err)
	}
	return d.ID
}

func piece(n int, path string, from, size int64) wire.DropPiece {
	return wire.DropPiece{N: n, Path: path, From: from, Size: size, MTime: then}
}

// put hands over a whole file.
func (w *world) put(id string, n int, path, content string) error {
	return w.Write(w.t.Context(), id, piece(n, path, 0, int64(len(content))), []byte(content))
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func want(t *testing.T, what string, err error, code wire.Code) {
	t.Helper()
	if err == nil || wire.CodeOf(err) != code || !errors.As(err, new(*wire.Error)) {
		t.Errorf("%s: got %v, want %s", what, err, code)
	}
}

// has compares what is on the disk of a drop. Folders end with a slash.
func (w *world) has(what, id string, all map[string]string) {
	w.t.Helper()
	got := map[string]string{}
	root := filepath.Join(w.folder, id)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		name, _ := filepath.Rel(root, path)
		name = filepath.ToSlash(name)
		if entry.IsDir() {
			got[name+"/"] = ""
			return nil
		}
		content, err := os.ReadFile(path)
		got[name] = string(content)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) && all == nil {
		return
	}
	if err != nil || all == nil || !maps.Equal(got, all) {
		w.t.Errorf("%s: %v, and there is %q, want %q", what, err, got, all)
	}
}

func TestPieces(t *testing.T) {
	w := newWorld(t)
	id := w.begin(3)
	for _, folder := range []string{w.folder, filepath.Join(w.folder, id)} {
		if info, err := os.Stat(folder); err != nil || hasRights && info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", folder, info, err)
		}
	}
	write := func(p wire.DropPiece, content string) error { return w.Write(t.Context(), id, p, []byte(content)) }
	want(t, "the second piece first", write(piece(1, "a/b/ışık.txt", 3, 9), "def"), wire.CodeChanged)
	w.has("nothing is there", id, map[string]string{})
	w.must(write(piece(1, "a/b/ışık.txt", 0, 9), "abc"))
	w.must(write(piece(1, "a/b/ışık.txt", 0, 9), "abc")) // the answer was lost
	want(t, "a gap", write(piece(1, "a/b/ışık.txt", 6, 9), "ghi"), wire.CodeChanged)
	want(t, "too long", write(piece(1, "a/b/ışık.txt", 3, 9), "defghij"), wire.CodeBadRequest)
	want(t, "before the beginning", write(piece(1, "a/b/ışık.txt", -1, 9), "defghij"), wire.CodeBadRequest)
	want(t, "at the end of all numbers", write(piece(2, "x", 1<<62, 1<<63-1), "defghij"), wire.CodeChanged)
	want(t, "a size below zero", write(piece(2, "x", 0, -1), ""), wire.CodeBadRequest)
	want(t, "another size", write(piece(1, "a/b/ışık.txt", 3, 8), "def"), wire.CodeChanged)
	want(t, "another name", write(piece(1, "a/b/c", 3, 9), "def"), wire.CodeChanged)
	want(t, "no time", write(wire.DropPiece{N: 2, Path: "x", Size: 1}, "x"), wire.CodeBadRequest)
	later := piece(1, "a/b/ışık.txt", 3, 9)
	later.MTime = then.Add(time.Second)
	want(t, "another time", write(later, "def"), wire.CodeChanged)
	want(t, "number 0", write(piece(0, "x", 0, 1), "x"), wire.CodeBadRequest)
	want(t, "a number that was not announced", write(piece(4, "x", 0, 1), "x"), wire.CodeBadRequest)
	_, err := w.Send(t.Context(), id, 1)
	want(t, "half a file", err, wire.CodeChanged)
	w.must(write(piece(1, "a/b/ışık.txt", 3, 9), "def"))
	w.must(write(piece(1, "a/b/ışık.txt", 6, 9), "ghi"))
	w.must(write(piece(1, "a/b/ışık.txt", 6, 9), "ghi"))
	w.must(write(piece(1, "a/b/ışık.txt", 3, 9), "def")) // a late one changes nothing, and the file stays whole
	w.must(write(piece(2, "empty", 0, 0), ""))
	w.must(w.MakeFolder(t.Context(), id, "a/none/deep"))
	w.must(w.MakeFolder(t.Context(), id, "a/none"))
	all := map[string]string{"a/": "", "a/b/": "", "a/none/": "", "a/none/deep/": "", "a/b/ışık.txt": "abcdefghi", "empty": ""}
	w.has("all of it", id, all)
	for _, name := range []string{"a/b/ışık.txt", "empty"} {
		if info, err := os.Stat(filepath.Join(w.folder, id, name)); err != nil || !info.ModTime().Equal(then) || hasRights && info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}

	_, err = w.Send(t.Context(), id, 3)
	want(t, "one file less than handed over", err, wire.CodeChanged)
	_, err = w.Send(t.Context(), id, 1)
	want(t, "one file more than handed over", err, wire.CodeChanged)
	sent, err := w.Send(t.Context(), id, 2)
	w.must(err)
	n := w.queue.asked[0]
	at := func(name string) wire.Source {
		return wire.Source{Location: w.At(filepath.Join(w.folder, id, name))}
	}
	if n.Origin != "drop:"+id || n.Operation != "" || *n.Target != (wire.Location{Connection: "c_1", Path: "photos"}) || n.TargetHas != "a" || n.OnConflict != wire.Replace ||
		!slices.EqualFunc(n.Sources, []wire.Source{at("a"), at("empty")}, func(a, b wire.Source) bool { return a.Location == b.Location }) {
		t.Errorf("the transfer is %+v", n)
	}
	again, err := w.Send(t.Context(), id, 2)
	if err != nil || again.ID != sent.ID || len(w.queue.asked) != 1 {
		t.Errorf("once more: %+v %v, and there are %d transfers", again, err, len(w.queue.asked))
	}
	want(t, "a piece that comes too late", write(piece(2, "empty", 0, 0), ""), wire.CodeChanged)
	want(t, "a folder that comes too late", w.MakeFolder(t.Context(), id, "b"), wire.CodeChanged)
	err = w.Delete(t.Context(), id)
	if want(t, "the end of a drop that was sent", err, wire.CodeInUse); err != nil && err.(*wire.Error).Details.Transfer != sent.ID {
		t.Errorf("the transfer is not named: %+v", err)
	}
	w.has("as long as it is copied", id, all)
	w.queue.ends(n.Origin, wire.TransferFinished)
	w.has("at the end", id, nil)
	if again, err := w.Send(t.Context(), id, 2); err != nil || again.ID != sent.ID {
		t.Errorf("after the end: %+v %v", again, err)
	}
}

func TestNamesInADrop(t *testing.T) {
	w := newWorld(t)
	id := w.begin(20)
	w.must(w.put(id, 1, "report.pdf", "one"))
	w.must(w.put(id, 2, "İş/Özet.txt", "two"))
	w.must(w.put(id, 3, "é", "three"))
	for name, path := range map[string]string{
		"a second file": "report.pdf", "in another case": "Report.PDF", "in another case, in a folder": "İş/özet.txt", "in another form": norm.NFD.String("é"),
		"the name of a folder": "İş", "below a file": "report.pdf/x", "far below a file": "Report.pdf/x/y",
	} {
		want(t, name, w.put(id, 4, path, "other"), wire.CodeExists)
	}
	for name, path := range map[string]string{"a folder like a file": "report.pdf", "a folder below a file": "report.pdf/x"} {
		want(t, name, w.MakeFolder(t.Context(), id, path), wire.CodeExists)
	}
	for name, path := range map[string]string{"nothing": "", "out of the folder": "../x"} {
		want(t, name, w.put(id, 4, path, "other"), wire.CodeBadRequest)
		want(t, name+", as a folder", w.MakeFolder(t.Context(), id, path), wire.CodeBadRequest)
	}
	want(t, "a name that no disk takes", w.put(id, 4, strings.Repeat("x", 300), "other"), wire.CodeBadRequest)
	want(t, "a folder that no disk takes", w.MakeFolder(t.Context(), id, strings.Repeat("x", 300)), wire.CodeBadRequest)
	// The disk can take two names for the same one that are not the same for us.
	there := filepath.Join(w.folder, id, "there")
	w.must(os.WriteFile(there, []byte("there"), 0o600))
	want(t, "a name that only the disk takes for another one", w.put(id, 4, "there", "other"), wire.CodeExists)
	if content, err := os.ReadFile(there); string(content) != "there" {
		t.Errorf("it has %q now, %v", content, err)
	}
	w.must(os.Remove(there))
	// What was refused has not used up the number.
	w.must(w.put(id, 4, "report (2).pdf", "four"))
	w.has("what was refused has left nothing", id, map[string]string{"report.pdf": "one", "İş/": "", "İş/Özet.txt": "two", "é": "three", "report (2).pdf": "four"})
	if _, err := w.Send(t.Context(), id, 4); err != nil {
		t.Error(err)
	}

	// Somebody puts a link into the folder. Nothing leaves through it.
	id = w.begin(2)
	outside := t.TempDir()
	if err := errors.Join(os.Symlink(outside, filepath.Join(w.folder, id, "out")), os.Symlink(filepath.Join(outside, "new"), filepath.Join(w.folder, id, "file"))); err != nil {
		t.Skip(err)
	}
	for _, path := range []string{"out/x", "file"} {
		if err := w.put(id, 1, path, "other"); err == nil {
			t.Errorf("%s was written", path)
		}
	}
	if all, err := os.ReadDir(outside); err != nil || len(all) > 0 {
		t.Errorf("outside there is %v %v", all, err)
	}
}

// The browser refuses to read a file that was changed after the drop. The page gives it up, wherever it was, and says one file less.
func TestFileThatThePageGivesUp(t *testing.T) {
	w := newWorld(t)
	id := w.begin(3)
	w.must(w.put(id, 1, "a", "whole"))
	w.must(w.Write(t.Context(), id, piece(2, "docs/half", 0, 10), []byte("half")))
	sent, err := w.Send(t.Context(), id, 1)
	w.must(err)
	w.has("only the whole one", id, map[string]string{"a": "whole", "docs/": ""})
	if n := w.queue.asked[0]; sent.ID != "t_1" || len(n.Sources) != 2 {
		t.Errorf("the transfer is %+v", n)
	}

	id = w.begin(1)
	w.must(w.Write(t.Context(), id, piece(1, "half", 0, 10), []byte("half")))
	_, err = w.Send(t.Context(), id, 0)
	want(t, "nothing is left", err, wire.CodeBadRequest)
	w.must(w.put(id, 1, "half", "now whole")) // and somebody tries again
	_, err = w.Send(t.Context(), id, 1)
	w.must(err)
}

// Nobody may delete the files of a transfer, also if the queue gives no answer about it.
func TestQueueWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		all := map[string]string{"a": "content"}
		begin := func(fail error, makes bool, silent error) string {
			id := w.begin(1)
			w.must(w.put(id, 1, "a", "content"))
			w.queue.set(fail, makes, silent)
			return id
		}
		bad := errors.New("the disk is full")

		id := begin(bad, true, nil)
		if sent, err := w.Send(t.Context(), id, 1); err != nil || sent.Origin != "drop:"+id {
			t.Errorf("a transfer that was made all the same: %+v %v", sent, err)
		}

		id = begin(bad, true, bad)
		if _, err := w.Send(t.Context(), id, 1); !errors.Is(err, bad) {
			t.Errorf("nobody knows: %v", err)
		}
		for name, err := range map[string]error{"a piece": w.put(id, 1, "a", "CONTENT"), "a folder": w.MakeFolder(t.Context(), id, "b"), "the end": w.Delete(t.Context(), id)} {
			if !errors.Is(err, bad) {
				t.Errorf("%s: %v", name, err)
			}
		}
		time.Sleep(3 * forgottenAfter)
		w.has("nobody knows whether it was sent", id, all)
		w.queue.set(nil, false, nil)
		time.Sleep(forgottenAfter)
		synctest.Wait()
		w.has("it was sent", id, all)
		want(t, "a piece then", w.put(id, 1, "a", "CONTENT"), wire.CodeChanged)

		id = begin(bad, false, nil)
		if _, err := w.Send(t.Context(), id, 1); !errors.Is(err, bad) {
			t.Errorf("a refusal: %v", err)
		}
		w.queue.set(nil, false, nil)
		if _, err := w.Send(t.Context(), id, 1); err != nil {
			t.Errorf("after a refusal: %v", err)
		}

		// Whoever asks can go away in that moment.
		id = begin(nil, false, nil)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := w.Send(ctx, id, 1); err != nil {
			t.Error(err)
		}
		time.Sleep(3 * forgottenAfter)
		w.has("nobody has read the answer", id, all)
	})
}

func TestForgottenDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		id, sent, ended := w.begin(20), w.begin(1), w.begin(1)
		w.must(w.put(sent, 1, "a", "a"))
		_, err := w.Send(t.Context(), sent, 1)
		w.must(err)
		w.must(w.Delete(t.Context(), ended))
		w.has("deleted", ended, nil)
		w.must(w.Delete(t.Context(), ended)) // twice, because the answer was lost
		want(t, "a piece after the end", w.put(ended, 1, "a", "a"), wire.CodeNotFound)
		_, err = w.Send(t.Context(), ended, 0)
		want(t, "a transfer after the end", err, wire.CodeNotFound)

		for n := range 3 {
			time.Sleep(forgottenAfter - time.Second)
			w.must(w.put(id, n+1, fmt.Sprint(n), "x"))
		}
		time.Sleep(forgottenAfter - time.Second)
		w.must(w.MakeFolder(t.Context(), id, "folder"))
		w.giveUp(w.open[id]) // the time was over right before that
		time.Sleep(forgottenAfter - time.Second)
		synctest.Wait()
		w.has("somebody is still at it", id, map[string]string{"0": "x", "1": "x", "2": "x", "folder/": ""})
		time.Sleep(time.Second)
		synctest.Wait()
		w.has("after ten minutes", id, nil)
		want(t, "a piece after ten minutes", w.put(id, 5, "a", "a"), wire.CodeNotFound)
		w.has("what was sent", sent, map[string]string{"a": "a"})
	})
}

func TestNextEngine(t *testing.T) {
	w := newWorld(t)
	put := func() string {
		id := w.begin(1)
		w.must(w.put(id, 1, "a", "a"))
		return id
	}
	send := func() string {
		id := put()
		_, err := w.Send(t.Context(), id, 1)
		w.must(err)
		return id
	}
	open, active, done, failed, removed := put(), send(), send(), send(), send()
	w.end()
	w.queue.ends("drop:"+done, wire.TransferFinished)
	w.queue.ends("drop:"+failed, wire.TransferFinished, w.At(filepath.Join(w.folder, failed, "a")))
	w.queue.remove("drop:" + removed)
	content := map[string]string{"a": "a"}
	w.has("a closed service deletes nothing", done, content)

	// Another engine has the same folder, and something of the user is there too.
	mine := w.config
	w.config.State, w.config.Queue = "/other/state", &fakeQueue{transfers: map[string]*wire.Transfer{}, left: map[string][]wire.Location{}}
	w.start()
	other := put()
	w.must(os.Mkdir(filepath.Join(w.folder, "d_own"), 0o700))
	w.end()
	for _, id := range []string{open, active, done, failed, removed} {
		w.has("another engine", id, content)
	}

	w.config = mine
	w.config.IsBeside = func(target wire.Location) bool {
		t.Errorf("the vault can ask the user for its password, because the engine wants to know where %s is", target.Connection)
		return false
	}
	w.start()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if all, err := os.ReadDir(w.folder); err != nil || len(all) == 4 {
			break
		}
	}
	for id, all := range map[string]map[string]string{open: nil, active: content, done: nil, failed: content, removed: nil, other: content, "d_own": {}} {
		w.has("after the start", id, all)
	}
	want(t, "a piece of a drop from before", w.put(open, 1, "a", "a"), wire.CodeNotFound)
	want(t, "a piece of a drop that was sent before", w.put(active, 1, "a", "a"), wire.CodeChanged)
	w.queue.ends("drop:"+active, wire.TransferCancelled)
	w.has("cancelled", active, nil)
	w.queue.remove("drop:" + failed)
	w.has("removed from the list", failed, nil)
	w.has("nobody touches that of another engine", other, content)
}

// What has failed stays for another try, with the folders around it, and all the rest goes.
func TestOnlyWhatHasFailedStays(t *testing.T) {
	w := newWorld(t)
	id := w.begin(9)
	files := []string{"a", "b", "docs/one", "docs/two", "docs/deep/three", "docs/deep/four", "pictures/1", "pictures/more/2", "Docs2/x"}
	for i, path := range files {
		w.must(w.put(id, i+1, path, path))
	}
	w.must(w.MakeFolder(t.Context(), id, "none/at/all"))
	_, err := w.Send(t.Context(), id, len(files))
	w.must(err)
	origin := "drop:" + id
	at := func(path string) wire.Location { return w.At(filepath.Join(w.folder, id, path)) }
	w.queue.changed(*w.queue.transfers[origin]) // it goes on
	if all, err := os.ReadDir(filepath.Join(w.folder, id)); err != nil || len(all) != 6 {
		t.Errorf("before the end: %v %v", all, err)
	}
	w.queue.ends(origin, wire.TransferFinished, at("b"), at("docs/deep/three"), at("pictures"))
	w.has("the first try", id, map[string]string{
		"b": "b", "docs/": "", "docs/deep/": "", "docs/deep/three": "docs/deep/three", "pictures/": "", "pictures/1": "pictures/1", "pictures/more/": "", "pictures/more/2": "pictures/more/2",
	})
	w.queue.set(nil, false, errors.New("busy"))
	w.queue.ends(origin, wire.TransferFinished)
	w.has("nobody knows", id, map[string]string{
		"b": "b", "docs/": "", "docs/deep/": "", "docs/deep/three": "docs/deep/three", "pictures/": "", "pictures/1": "pictures/1", "pictures/more/": "", "pictures/more/2": "pictures/more/2",
	})
	w.queue.set(nil, false, nil)
	outside, docs := t.TempDir(), filepath.Join(w.folder, id, "docs")
	w.must(errors.Join(os.WriteFile(filepath.Join(outside, "precious"), nil, 0o600), os.Rename(docs, docs+" away"), os.Symlink(outside, docs)))
	w.queue.ends(origin, wire.TransferFinished, at("docs/deep/three"))
	if _, err := os.Stat(filepath.Join(outside, "precious")); err != nil {
		t.Errorf("a link has led out of the drop: %v", err)
	}
	w.must(errors.Join(os.Remove(docs), os.MkdirAll(docs+"/deep", 0o700), os.WriteFile(docs+"/deep/three", []byte("docs/deep/three"), 0o600)))
	w.queue.ends(origin, wire.TransferActive)
	w.queue.ends(origin, wire.TransferFinished, at("docs/deep/three"))
	w.has("the second try", id, map[string]string{"docs/": "", "docs/deep/": "", "docs/deep/three": "docs/deep/three"})
	w.queue.ends(origin, wire.TransferFinished)
	w.has("the third try", id, nil)
	// A transfer that nobody here has made.
	w.queue.changed(wire.Transfer{ID: "t_9", Origin: "drop:", State: wire.TransferFinished})
	w.queue.changed(wire.Transfer{ID: "t_9", State: wire.TransferFinished})
	if _, err := os.Stat(w.folder); err != nil {
		t.Error(err)
	}
}

// The next engine can be started with another path to the same home folder. The transfer has the one from before.
func TestHomeFolderWithTwoPaths(t *testing.T) {
	w := newWorld(t)
	id := w.begin(3)
	for i, path := range []string{"good", "bad", "docs/bad"} {
		w.must(w.put(id, i+1, path, path))
	}
	_, err := w.Send(t.Context(), id, 3)
	w.must(err)
	bad, inDocs := w.At(filepath.Join(w.folder, id, "bad")), w.At(filepath.Join(w.folder, id, "docs/bad"))
	left := map[string]string{"bad": "bad", "docs/": "", "docs/bad": "docs/bad"}
	w.queue.ends("drop:"+id, wire.TransferFinished, bad, inDocs)
	w.has("the first try", id, left)
	w.end()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(w.folder), link); err != nil {
		t.Skip(err)
	}
	w.config.Folder = filepath.Join(link, filepath.Base(w.folder))
	w.start()
	w.queue.ends("drop:"+id, wire.TransferFinished, bad, inDocs)
	w.has("the second try", id, left)
	w.queue.ends("drop:"+id, wire.TransferFinished, inDocs)
	w.has("the third try", id, map[string]string{"docs/": "", "docs/bad": "docs/bad"})
	w.queue.ends("drop:"+id, wire.TransferFinished)
	w.has("the last try", id, nil)
}

// A copy to the same disk needs its room until it has ended, also the one of an engine from before, and once more if it is tried again.
func TestRoomUntilACopyHasEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.room = leave + 100<<20
		create := func(connection string, bytes int64) (string, error) {
			d, err := w.Create(wire.NewDrop{Target: wire.Location{Connection: connection}, Files: 1, Bytes: bytes})
			return d.ID, err
		}
		wantRoom := func(what string, mebibytes int64) {
			t.Helper()
			_, err := create("c_1", mebibytes<<20+1)
			want(t, what+", one byte too much", err, wire.CodeNoRoom)
			kept := w.room>>20 - leave>>20 - mebibytes
			if says := fmt.Sprintf(" Another %s are kept for files that are still being handed over or copied", units.Size(kept<<20)); err != nil && strings.Contains(err.Error(), says) != (kept > 0) {
				t.Errorf("%s: %d << 20 are kept, and the message is %v", what, kept, err)
			}
			id, err := create("c_1", mebibytes<<20)
			if err != nil {
				t.Errorf("%s: %v", what, err)
			} else {
				w.must(w.Delete(t.Context(), id))
			}
		}
		send := func(connection string, mebibytes int64) (id string) {
			t.Helper()
			id, err := create(connection, mebibytes<<20)
			w.must(err)
			w.must(w.put(id, 1, "a", strings.Repeat("a", int(mebibytes)<<20)))
			w.room -= mebibytes << 20
			_, err = w.Send(t.Context(), id, 1)
			w.must(err)
			return id
		}
		id := send(wire.LocalID, 40)
		step := func(state wire.TransferState, isScanned bool, done int64, left ...wire.Location) {
			tr := w.queue.transfers["drop:"+id]
			tr.Scanned, tr.Bytes.Total, tr.Bytes.Done = isScanned, 40<<20, done<<20
			w.queue.ends(tr.Origin, state, left...)
		}
		wantRoom("the copy is still to come", 20)
		step(wire.TransferActive, false, 0)
		wantRoom("nobody knows its size yet", 20)
		step(wire.TransferActive, true, 30)
		w.room -= 30 << 20
		wantRoom("a part is copied", 20)

		step(wire.TransferPaused, true, 30)
		wantRoom("a pause", 20)
		w.end()
		w.start()
		wantRoom("the next engine, without any news", 20)
		synctest.Wait()
		wantRoom("it has looked at everything", 20)
		step(wire.TransferActive, true, 30)
		wantRoom("the copy goes on", 20)
		step(wire.TransferFinished, true, 30, w.At(filepath.Join(w.folder, id, "a")))
		wantRoom("a part has failed", 30)
		step(wire.TransferActive, true, 30)
		wantRoom("it is tried again", 20)
		w.room -= 10 << 20
		step(wire.TransferFinished, true, 40)
		w.room += 40 << 20 // what was handed over is gone
		wantRoom("at the end", 60)

		send("c_1", 10)
		wantRoom("a copy to another disk", 50)
		if len(w.rest) > 0 {
			t.Errorf("the disk still has to take %v", w.rest)
		}
	})
}

// The folders of a copy are still being read when the engine ends. The next one keeps room for all that was handed over, and none for a copy to
// another disk of this computer.
func TestRoomAfterAStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		send := func(path string) string {
			d, err := w.Create(wire.NewDrop{Target: wire.Location{Connection: wire.LocalID, Path: path}, Files: 2, Bytes: 100})
			w.must(err)
			w.must(w.put(d.ID, 1, "a", strings.Repeat("a", 40)))
			w.must(w.put(d.ID, 2, "docs/b", strings.Repeat("b", 60)))
			_, err = w.Send(t.Context(), d.ID, 2)
			w.must(err)
			return d.ID
		}
		news := func(id string, state wire.TransferState, isScanned bool, total, done int64) {
			tr := w.queue.transfers["drop:"+id]
			tr.Scanned, tr.Bytes.Total, tr.Bytes.Done = isScanned, total, done
			w.queue.ends(tr.Origin, state)
		}
		wantRest := func(what string, want map[string]int64) {
			t.Helper()
			if !maps.Equal(w.rest, want) {
				t.Errorf("%s: the disk still has to take %v, want %v", what, w.rest, want)
			}
		}
		unread, half, away := send("photos"), send("photos"), send("mnt/photos")
		news(unread, wire.TransferPaused, false, 0, 0)
		news(half, wire.TransferPaused, false, 40, 10)
		news(away, wire.TransferPaused, true, 100, 10)
		w.end()
		w.config.IsBeside = func(target wire.Location) bool { return target.Path == "photos" }
		w.start()
		synctest.Wait()
		wantRest("after the start", map[string]int64{unread: 100, half: 90})
		news(half, wire.TransferActive, false, 40, 20)
		wantRest("a part was found", map[string]int64{unread: 100, half: 90})
		news(half, wire.TransferActive, false, 140, 20) // somebody has put more there
		wantRest("more was found", map[string]int64{unread: 100, half: 120})
		news(half, wire.TransferActive, true, 140, 60)
		wantRest("all was found", map[string]int64{unread: 100, half: 80})
		w.end()
	})
}

// A copy ends while the next engine looks at it. What that has found is old then.
func TestEndDuringAStart(t *testing.T) {
	w := newWorld(t)
	d, err := w.Create(wire.NewDrop{Target: wire.Location{Connection: wire.LocalID}, Files: 2, Bytes: 2})
	w.must(err)
	w.must(w.put(d.ID, 1, "bad", "a"))
	w.must(w.put(d.ID, 2, "good", "a"))
	_, err = w.Send(t.Context(), d.ID, 2)
	w.must(err)
	w.end()
	tr, isTold := w.queue.transfers["drop:"+d.ID], make(chan struct{})
	tr.Bytes.Total = 1
	w.queue.during = func() {
		w.queue.during = nil
		tr.State, w.queue.left[tr.Origin] = wire.TransferFinished, []wire.Location{w.At(filepath.Join(w.folder, d.ID, "bad"))}
		told := *tr
		go func() {
			defer close(isTold)
			w.queue.changed(told)
		}()
		select { // the news waits until the look is over
		case <-isTold:
		case <-time.After(20 * time.Millisecond):
		}
	}
	other, isMade := filepath.Join(w.folder, d.ID, "other"), make(chan struct{})
	w.config.IsBeside = func(wire.Location) bool {
		defer close(isMade)
		<-isTold
		if err := os.WriteFile(other, nil, 0o600); err != nil {
			t.Error(err)
		}
		return true
	}
	w.start()
	<-isMade
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if _, err := os.Stat(other); errors.Is(err, fs.ErrNotExist) { // the engine deletes it when it has looked at everything
			break
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !maps.Equal(w.rest, map[string]int64{d.ID: 0}) {
		t.Errorf("the disk still has to take %v", w.rest)
	}
}

func TestRoomForADrop(t *testing.T) {
	w := newWorld(t)
	w.room = leave + 100<<20
	create := func(bytes int64) (string, error) {
		d, err := w.Create(wire.NewDrop{Files: 1, Bytes: bytes})
		return d.ID, err
	}
	_, err := create(100<<20 + 1)
	want(t, "one byte too much", err, wire.CodeNoRoom)
	for _, text := range []string{"These files have 105 MB, and there is only room for 105 MB", w.folder, "It always leaves 1.00 GB free for other programs."} {
		if err != nil && !strings.Contains(err.Error(), text) {
			t.Errorf("the message has no %q: %v", text, err)
		}
	}
	_, err = create(1<<63 - 1)
	want(t, "more than any disk has", err, wire.CodeNoRoom)
	first, err := create(60 << 20)
	w.must(err)
	_, err = create(60 << 20)
	want(t, "together with the first one", err, wire.CodeNoRoom)
	// What has arrived is missing on the disk already.
	size := int64(60 << 20)
	w.must(w.Write(t.Context(), first, piece(1, "a", 0, size), make([]byte, 4<<20)))
	w.must(w.Write(t.Context(), first, piece(1, "a", 0, size), make([]byte, 4<<20)))
	w.room -= 4 << 20
	_, err = create(40<<20 + 1)
	want(t, "with a piece of the first one", err, wire.CodeNoRoom)
	if _, err = create(40 << 20); err != nil {
		t.Error(err)
	}
	w.must(w.Delete(t.Context(), first))
	w.room += 4 << 20
	if _, err = create(60 << 20); err != nil {
		t.Errorf("after the end of the first one: %v", err)
	}
	w.room = 0
	_, err = create(1)
	want(t, "a full disk", err, wire.CodeNoRoom)
	if _, err = create(0); err != nil {
		t.Errorf("empty files and folders on a full disk: %v", err)
	}

	// On the disk of the target, everything is there twice until the copy has ended.
	w.end()
	w.start()
	w.room = leave + 100<<20
	beside := func(bytes int64) (string, error) {
		d, err := w.Create(wire.NewDrop{Target: wire.Location{Connection: wire.LocalID}, Files: 1, Bytes: bytes})
		return d.ID, err
	}
	for _, bytes := range []int64{50<<20 + 1, 1<<63 - 1} {
		_, err = beside(bytes)
		want(t, "less than twice the room", err, wire.CodeNoRoom)
	}
	_, err = beside(80 << 20)
	if want(t, "80 << 20", err, wire.CodeNoRoom); err != nil && !strings.Contains(err.Error(), "These files need 168 MB, twice their size because they are copied to the same disk, and there is only room for 105 MB") {
		t.Errorf("the message is %v", err)
	}
	first, err = beside(40 << 20)
	w.must(err)
	w.must(w.Write(t.Context(), first, piece(1, "a", 0, 40<<20), make([]byte, 40<<20)))
	w.room -= 40 << 20
	_, err = create(20<<20 + 1)
	want(t, "the copy of the one that has arrived is still to come", err, wire.CodeNoRoom)
	if _, err = create(20 << 20); err != nil {
		t.Error(err)
	}

	w.config.Room = func(string) (int64, error) { return 0, errors.New("no such call") }
	w.start()
	if _, err = create(1 << 40); err != nil {
		t.Errorf("a disk that says nothing: %v", err)
	}

	for name, n := range map[string]wire.NewDrop{"files": {Files: -1}, "bytes": {Bytes: -1}, "on_conflict": {OnConflict: wire.Fail}} {
		if _, err = w.Create(n); err == nil || wire.CodeOf(err) != wire.CodeBadRequest || err.(*wire.Error).Details.Field != name {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err = w.Create(wire.NewDrop{Files: mostFiles + 1})
	if want(t, "too many", err, wire.CodeBadRequest); err != nil && !strings.Contains(err.Error(), "100001 files, and a page can hand over 100000 at most. Open their folder in a pane") {
		t.Errorf("the message is %v", err)
	}
}

// A file that has all its bytes, but not its time, is none that the page has handed over. An empty one has all its bytes from the beginning.
func TestLastPieceThatFails(t *testing.T) {
	if os.Geteuid() == 0 || !hasRights {
		t.Skip("everybody can read everything")
	}
	w := newWorld(t)
	for name, content := range map[string]string{"empty": "", "full": "content"} {
		id := w.begin(2)
		w.must(w.put(id, 1, "good", "good"))
		w.must(w.put(id, 2, name, content))
		at := filepath.Join(w.folder, id, name)
		w.must(os.Chmod(at, 0o200)) // so it cannot be flushed
		size := int64(len(content))
		last := func() error { return w.Write(t.Context(), id, piece(2, name, size, size), nil) }
		want(t, name, last(), wire.CodeCannotWrite)
		_, err := w.Send(t.Context(), id, 2)
		want(t, name+" as a whole file", err, wire.CodeChanged)
		w.must(os.Chmod(at, 0o600))
		w.must(last())
		_, err = w.Send(t.Context(), id, 2)
		w.must(err)
		w.has("the next try", id, map[string]string{"good": "good", name: content})
	}
}

// Go would make a later year of one that it cannot give to a file, without an error.
func TestVeryOldFile(t *testing.T) {
	w := newWorld(t)
	id := w.begin(3)
	for n, test := range []struct{ year, from, to int }{{1601, 1677, 1901}, {1965, 1965, 1965}, {2300, 2038, 2262}} { // some disks can take less than Go
		p := piece(n+1, fmt.Sprint(test.year), 0, 0)
		p.MTime = time.Date(test.year, 6, 1, 0, 0, 0, 0, time.UTC)
		w.must(w.Write(t.Context(), id, p, nil))
		info, err := os.Stat(filepath.Join(w.folder, id, p.Path))
		w.must(err)
		if year := info.ModTime().UTC().Year(); year < test.from || year > test.to {
			t.Errorf("%d has become %d", test.year, year)
		}
	}
}

func TestNoPlaceForDrops(t *testing.T) {
	w := newWorld(t)
	w.must(os.WriteFile(filepath.Dir(w.folder), nil, 0o600)) // as if somebody had put the program there
	_, err := w.Create(wire.NewDrop{})
	want(t, "a file is in the way", err, wire.CodeCannotWrite)
	w.config.Folder = ""
	w.start()
	_, err = w.Create(wire.NewDrop{})
	want(t, "a user without a home folder", err, wire.CodeCannotWrite)
	w.config.Folder, w.config.MayUse = w.folder, func() error { return wire.Errorf(wire.CodeCannotWrite, "a server is shown there") }
	w.start()
	_, err = w.Create(wire.NewDrop{})
	want(t, "a folder of a server", err, wire.CodeCannotWrite)

	s := &Service{Config: w.config}
	for err, code := range map[error]wire.Code{syscall.ENOSPC: wire.CodeNoRoom, syscall.EDQUOT: wire.CodeNoRoom, syscall.EIO: wire.CodeCannotWrite, fs.ErrPermission: wire.CodeCannotWrite, syscall.ENOTDIR: wire.CodeExists} {
		want(t, err.Error(), s.explain(&fs.PathError{Op: "write", Path: "a", Err: err}, "a"), code)
	}
	if !hasRights {
		for number, code := range map[syscall.Errno]wire.Code{39: wire.CodeNoRoom, 112: wire.CodeNoRoom, 123: wire.CodeBadRequest, 206: wire.CodeBadRequest, 5: wire.CodeCannotWrite} {
			want(t, number.Error(), s.explain(&fs.PathError{Op: "write", Path: "a", Err: number}, "a"), code)
		}
	}
}

// Pages, late pieces, the end of a transfer and the end of the engine come at the same time.
func TestManyDropsAtOnce(t *testing.T) {
	w := newWorld(t)
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			for range 20 {
				d, err := w.Create(wire.NewDrop{Files: 4, Bytes: 40})
				if err != nil {
					t.Error(err)
					return
				}
				var parts sync.WaitGroup
				for n := range 4 {
					parts.Go(func() { // two of them have one name, and only one of them gets it
						if err := w.put(d.ID, n+1, fmt.Sprint("folder/", n/2), "content"); err != nil && wire.CodeOf(err) != wire.CodeExists {
							t.Error(err)
						}
					})
				}
				parts.Wait()
				var ends sync.WaitGroup
				ends.Go(func() {
					if _, err := w.Send(t.Context(), d.ID, 2); err != nil && wire.CodeOf(err) != wire.CodeNotFound {
						t.Error(err)
					}
				})
				ends.Go(func() {
					if err := w.Delete(t.Context(), d.ID); err != nil && wire.CodeOf(err) != wire.CodeInUse {
						t.Error(err)
					}
				})
				ends.Wait()
				if _, err := w.queue.From(t.Context(), "drop:"+d.ID); err == nil {
					w.has("sent", d.ID, map[string]string{"folder/": "", "folder/0": "content", "folder/1": "content"})
					w.queue.ends("drop:"+d.ID, wire.TransferFinished)
				}
				w.has("at the end", d.ID, nil)
			}
		})
	}
	all.Wait()
	if len(w.open) > 0 || len(w.sent) > 0 || len(w.rest) > 0 {
		t.Errorf("%d drops are open, %d are sent, and %d still need room", len(w.open), len(w.sent), len(w.rest))
	}
}
