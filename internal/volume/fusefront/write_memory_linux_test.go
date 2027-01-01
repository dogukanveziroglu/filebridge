package fusefront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// writable is a view of files in memory in which programs can write. Two mounts can show the same one. Whoever opens a file to write has
// fetched it, and then nobody waits for the server any more who reads it. Everything that the front asks is in memory.asked, also "write",
// "cut", "flush", "sync", "close", "abandon", "time" and, for an open file, "own time" with the path, and can be held or fail.
type writable struct{ *memory }

var _ volume.Writable = writable{}

func newWritable(files ...string) writable { return writable{newMemory(files...)} }

// by notes who asks, behind the question.
func (w writable) by(question string, who volume.Program) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, fmt.Sprintf("%s by %d", question, who.PID))
}

// text is what a file has.
func (w writable) text(name string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.files[name]; t != nil {
		return t.text
	}
	return "(nothing)"
}

// now is Now for whoever holds the lock.
func (w writable) now(file volume.Node) volume.Node {
	for _, t := range w.files {
		if t.node.File == file.File {
			return t.node
		}
	}
	return file
}

// in returns the path of something in a folder. While a folder gets another name, a front can still have the old path, so its File counts.
func (w writable) in(folder volume.Node, name string) string {
	return path.Join(w.Now(folder).Path, name)
}

func (w writable) IsShared() bool { return w.isShared }

func (w writable) Here(volume.Node, string) (volume.Node, bool) { return volume.Node{}, false }

func (w writable) Look(ctx context.Context, folder volume.Node, name string) (volume.Node, error) {
	return w.memory.Look(ctx, w.Now(folder), name)
}

func (w writable) List(ctx context.Context, folder volume.Node) ([]volume.Named, error) {
	return w.memory.List(ctx, w.Now(folder))
}

// Lists asks nobody, and the front has to say it before each list.
func (w writable) Lists(folder volume.Node, who volume.Program) {
	w.by("list "+w.Now(folder).Path, who)
}

func (w writable) OpenFor(ctx context.Context, file volume.Node, how volume.Access, who volume.Program) (volume.File, error) {
	if how.Size != nil && *how.Size == 0 {
		how.Size, how.Empty = nil, true
	}
	w.by("open "+file.Path, who)
	if err := w.ask(ctx, "open "+file.Path); err != nil {
		return nil, err
	}
	w.mu.Lock()
	t := w.files[w.now(file).Path]
	if t == nil || t.node.File != file.File {
		w.mu.Unlock()
		return nil, wire.Errorf(wire.CodeChanged, "%s is another file", file.Path)
	}
	w.open++
	t.isHere = t.isHere || how.Write
	f := &writableFile{w: w, thing: t, how: how, isWriter: how.Empty}
	if how.Empty {
		f.set("")
	}
	w.mu.Unlock()
	if how.Empty {
		w.has("emptied", file.Path)
	}
	if how.Size != nil {
		if err := f.Truncate(ctx, *how.Size); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	return f, nil
}

func (w writable) Room() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return cmp.Or(w.room, math.MaxInt64)
}

func (w writable) MakesRoom() error { return nil }

func (w writable) Longest(volume.Node) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return cmp.Or(w.longest, volume.LongestName)
}

func (writable) Written(_ volume.Node, name string) (string, bool) { return name, true }

// has waits after something was done and before the front hears of it, if a test holds that, as "has cut x".
func (w writable) has(done, name string) {
	w.mu.Lock()
	silent := w.silent["has "+done+" "+name]
	w.mu.Unlock()
	if silent != nil {
		w.waiting <- "has " + done + " " + name
		<-silent
	}
}

func (w writable) Create(ctx context.Context, folder volume.Node, name string, how volume.Access, who volume.Program) (volume.File, error) {
	at := w.in(folder, name)
	if err := w.ask(ctx, "create "+at); err != nil {
		return nil, err
	}
	w.mu.Lock()
	at = path.Join(w.now(folder).Path, name) // in the lock of a rename
	old := w.files[at]
	if old == nil {
		w.files[at] = &thing{node: volume.Node{Path: at, File: fmt.Sprint("new ", len(w.asked)), Kind: wire.File, MTime: new(time.Now()), Mode: how.Mode}}
		old = w.files[at]
	} else if w.mu.Unlock(); how.IsNew || old.node.Kind == wire.Folder {
		return nil, wire.Errorf(wire.CodeExists, "%s exists", at)
	} else {
		return nil, wire.Errorf(wire.CodeChanged, "%s is there by now", at)
	}
	node := old.node
	w.mu.Unlock()
	return w.OpenFor(ctx, node, how, who)
}

func (w writable) MakeFolder(ctx context.Context, folder volume.Node, name string, mode iofs.FileMode, _ volume.Program) (volume.Node, error) {
	at := w.in(folder, name)
	if err := w.ask(ctx, "mkdir "+at); err != nil {
		return volume.Node{}, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	at = path.Join(w.now(folder).Path, name)
	if w.files[at] != nil {
		return volume.Node{}, wire.Errorf(wire.CodeExists, "%s exists", at)
	}
	node := volume.Node{Path: at, File: fmt.Sprint("new folder ", len(w.asked)), Kind: wire.Folder, MTime: new(time.Now()), Mode: mode}
	w.files[at] = &thing{node: node}
	return node, nil
}

func (w writable) Remove(ctx context.Context, folder volume.Node, name string, who volume.Program) error {
	at := w.in(folder, name)
	w.by("remove "+at, who)
	return w.remove(ctx, at)
}

func (w writable) RemoveFolder(ctx context.Context, folder volume.Node, name string, _ volume.Program) error {
	at := w.in(folder, name)
	w.mu.Lock()
	for other := range w.files {
		if strings.HasPrefix(other, at+"/") {
			w.mu.Unlock()
			return volume.ErrNotEmpty
		}
	}
	w.mu.Unlock()
	return w.remove(ctx, at)
}

func (w writable) remove(ctx context.Context, at string) error {
	if err := w.ask(ctx, "remove "+at); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.files[at] == nil {
		return wire.Errorf(wire.CodePathNotFound, "there is no %s", at)
	}
	delete(w.files, at)
	return nil
}

func (w writable) Rename(ctx context.Context, folder volume.Node, name string, to volume.Node, newName string, isNew bool, who volume.Program) error {
	from, at := w.in(folder, name), path.Join(to.Path, newName)
	w.by("rename "+from+" "+at, who)
	if err := w.ask(ctx, "rename "+from+" "+at); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.files[at] != nil && isNew {
		return wire.Errorf(wire.CodeExists, "%s exists", at)
	}
	for old, t := range maps.Clone(w.files) {
		if rest, ok := strings.CutPrefix(old, from); ok && (rest == "" || rest[0] == '/') {
			delete(w.files, old)
			t.node.Path = at + rest
			w.files[at+rest] = t
		}
	}
	return nil
}

func (w writable) SetTime(ctx context.Context, file volume.Node, at time.Time, _ volume.Program) error {
	if err := w.ask(ctx, "time "+file.Path); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.files[w.now(file).Path]
	if t == nil || t.node.File != file.File {
		return wire.Errorf(wire.CodePathNotFound, "there is no %s", file.Path)
	} else if t.node.Kind != wire.File {
		return errors.ErrUnsupported
	}
	t.node.MTime = &at
	return nil
}

func (w writable) SetMode(ctx context.Context, what volume.Node, mode iofs.FileMode, _ volume.Program) error {
	if err := w.ask(ctx, fmt.Sprintf("mode %s %o", what.Path, mode)); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.files[w.now(what).Path]; t != nil {
		t.node.Mode = mode
	}
	return nil
}

func (w writable) Now(file volume.Node) volume.Node {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now(file)
}

type writableFile struct {
	w writable
	*thing
	how      volume.Access
	isWriter bool
	failed   error
}

// clock is how exact the time of a write is. On many disks, several writes have the same one.
const clock = 20 * time.Millisecond

// set is a write. The caller holds the lock.
func (f *writableFile) set(text string) {
	f.isWriter = true
	f.thing.text, f.node.Size, f.node.MTime = text, int64(len(text)), new(time.Now().Truncate(clock))
	f.node.Version += "'"
}

// does asks, and remembers an error for ever.
func (f *writableFile) does(ctx context.Context, what string) error {
	f.w.mu.Lock()
	at, failed := f.node.Path, f.failed
	f.w.mu.Unlock()
	err := f.w.ask(ctx, what+" "+at)
	if failed != nil {
		return failed
	}
	if ctx.Err() == nil {
		f.w.mu.Lock()
		defer f.w.mu.Unlock()
		f.failed = err
	}
	return err
}

func (f *writableFile) Node() volume.Node {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	n := f.node
	n.IsHere = f.isHere
	return n
}

func (f *writableFile) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	f.w.mu.Lock()
	question, isHere := "read "+f.node.Path, f.isHere
	if isHere {
		f.w.asked = append(f.w.asked, question)
	}
	f.w.mu.Unlock()
	if !isHere {
		if err := f.w.ask(ctx, question); err != nil {
			return 0, err
		}
	}
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	n := copy(p, f.thing.text[min(off, int64(len(f.thing.text))):])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *writableFile) Write(ctx context.Context, p []byte, off int64) (n int, at int64, err error) {
	if err := f.does(ctx, "write"); err != nil {
		return 0, off, err
	}
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	if off == volume.AtEnd {
		off = int64(len(f.thing.text))
	}
	all := []byte(f.thing.text)
	if more := off + int64(len(p)) - int64(len(all)); more > 0 {
		all = append(all, make([]byte, more)...)
	}
	copy(all[off:], p)
	f.set(string(all))
	return len(p), off, nil
}

func (f *writableFile) Truncate(ctx context.Context, size int64) error {
	if err := f.does(ctx, "cut"); err != nil {
		return err
	}
	f.w.mu.Lock()
	f.set((f.thing.text + strings.Repeat("\x00", max(0, int(size)-len(f.thing.text))))[:size])
	at := f.node.Path
	f.w.mu.Unlock()
	f.w.has("cut", at)
	return nil
}

func (*writableFile) Made(iofs.FileMode) error { return nil }

func (f *writableFile) SetTime(ctx context.Context, at time.Time) error {
	f.w.mu.Lock()
	isWriter := f.isWriter
	f.w.mu.Unlock()
	if !isWriter {
		return errors.ErrUnsupported
	}
	if err := f.w.ask(ctx, "own time "+f.Node().Path); err != nil {
		return err
	}
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	f.node.MTime = &at
	return nil
}

func (f *writableFile) Flush() error { return f.does(context.Background(), "flush") }
func (f *writableFile) Sync() error  { return f.does(context.Background(), "sync") }
func (*writableFile) Rests()         {}

func (f *writableFile) Close() error {
	f.ends("close")
	return nil
}

func (f *writableFile) Abandon(isLeft func() bool) {
	if isLeft != nil && beforeAbandon != nil {
		beforeAbandon()
	}
	if isLeft != nil && !isLeft() {
		f.ends("close")
	} else {
		f.ends("abandon")
	}
}

// beforeAbandon is for a slow disk, or for somebody who is just at work on the file.
var beforeAbandon func()

func (f *writableFile) ends(how string) {
	_ = f.w.ask(context.Background(), how+" "+f.Node().Path)
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	f.w.open--
}

// The view of these tests does what the contract says about files that several programs have open.
func TestWritableMemory(t *testing.T) {
	w := newWritable("a.txt")
	node, err := w.Look(t.Context(), w.Root(), "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	first, err := w.OpenFor(t.Context(), node, volume.Access{Write: true, Append: true}, volume.Program{PID: 7})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Create(t.Context(), w.Root(), "a.txt", volume.Access{Write: true, Empty: true}, volume.Program{PID: 8}); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("to make a file that is there: %v", err)
	}
	second, err := w.OpenFor(t.Context(), node, volume.Access{Write: true, Empty: true}, volume.Program{PID: 8})
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Truncate(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if n, at, err := first.Write(t.Context(), []byte("x"), volume.AtEnd); n != 1 || at != 2 || err != nil {
		t.Errorf("an append has written %d bytes at %d: %v", n, at, err)
	}
	if err := w.Rename(t.Context(), w.Root(), "a.txt", w.Root(), "b.txt", true, volume.Program{}); err != nil {
		t.Fatal(err)
	}
	if now := w.Now(node); w.text("b.txt") != "\x00\x00x" || now.Path != "b.txt" || now.Size != 3 || now.File != node.File || now.Version == node.Version {
		t.Errorf("the file has %q and is %+v", w.text("b.txt"), now)
	}
	w.fail("write b.txt")(volume.ErrFull)
	_, _, err = first.Write(t.Context(), []byte("y"), 0)
	w.fail("write b.txt")(nil)
	if !errors.Is(err, volume.ErrFull) || !errors.Is(first.Flush(), volume.ErrFull) {
		t.Errorf("after a write without room: %v", err)
	}
	first.Close()
	second.Abandon(nil)
	if !slices.Contains(w.asked, "open a.txt by 7") || w.count("abandon b.txt") != 1 || w.open != 0 {
		t.Errorf("asked: %q", w.asked)
	}
}
