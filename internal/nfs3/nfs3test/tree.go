package nfs3test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// Tree is a nfs3.Handler with files in memory, for tests in which a real client reads and writes. It has no permissions.
type Tree struct {
	// Path is what can be mounted.
	Path string
	// Before runs before every call, with its name as in nfs3.Handler, and the name or the path that it is about, if it has one. An error of
	// it is the answer.
	Before func(ctx context.Context, call, name string) error

	mu       sync.Mutex
	root     *item
	all      map[nfs3.Handle]*item
	made     uint64
	verifier nfs3.Verifier
}

type item struct {
	nfs3.Attr
	handle   nfs3.Handle
	parent   *item
	children map[string]*child // of a folder
	data     []byte            // or where a link leads to
	verifier *nfs3.Verifier    // nil unless an exclusive Create made it
}

type child struct {
	*item
	cookie uint64
}

var _ nfs3.Handler = (*Tree)(nil)

// NewTree makes a tree of files, with their paths and contents. A path with a "/" at its end is an empty folder.
func NewTree(files map[string]string) *Tree {
	t := &Tree{Path: "/", all: map[nfs3.Handle]*item{}, verifier: nfs3.Verifier{'t', 'r', 'e', 'e'}}
	t.root = t.make(nfs3.Directory, 0o755)
	t.root.parent = t.root
	for _, path := range slices.Sorted(maps.Keys(files)) {
		at := t.root
		folders := strings.Split(path, "/")
		for _, name := range folders[:len(folders)-1] {
			if at.children[name] == nil {
				t.put(at, name, t.make(nfs3.Directory, 0o755))
			}
			at = at.children[name].item
		}
		if name := folders[len(folders)-1]; name != "" {
			f := t.make(nfs3.Regular, 0o644)
			f.data = []byte(files[path])
			t.put(at, name, f)
		}
	}
	return t
}

func (t *Tree) make(kind nfs3.FileType, mode uint32) *item {
	t.made++
	now := time.Now()
	i := &item{
		Attr: nfs3.Attr{
			Type: kind, Mode: mode, Links: 1, UID: uint32(max(os.Getuid(), 0)), GID: uint32(max(os.Getgid(), 0)), FileSystem: 0xfb, FileID: t.made + 1,
			ATime: now, MTime: now, CTime: now,
		},
		handle: nfs3.Handle(fmt.Sprintf("%032d", t.made)),
	}
	if kind == nfs3.Directory {
		i.children = map[string]*child{}
	}
	t.all[i.handle] = i
	return i
}

func (t *Tree) put(dir *item, name string, i *item) {
	t.made++
	dir.children[name] = &child{i, t.made + 2}
	if i.Type == nfs3.Directory {
		i.parent = dir
	}
	dir.MTime = time.Now()
	dir.CTime = dir.MTime
}

func (i *item) attr() *nfs3.Attr {
	a := i.Attr
	a.Size = uint64(len(i.data))
	a.Used = a.Size
	return &a
}

// find begins a call for something that has a handle.
func (t *Tree) find(ctx context.Context, call, name string, h nfs3.Handle) (*item, error) {
	if t.Before != nil {
		t.mu.Unlock()
		err := t.Before(ctx, call, name)
		t.mu.Lock()
		if err != nil {
			return nil, err
		}
	}
	if i := t.all[h]; i != nil {
		return i, nil
	}
	return nil, nfs3.ErrStale
}

// folder is find for a folder. The change has what it was before.
func (t *Tree) folder(ctx context.Context, call, name string, h nfs3.Handle) (*item, nfs3.Change, error) {
	dir, err := t.find(ctx, call, name, h)
	if err != nil {
		return nil, nfs3.Change{}, err
	}
	change := nfs3.Change{Before: dir.attr(), After: dir.attr()}
	if dir.Type != nfs3.Directory {
		return nil, change, nfs3.ErrNotDir
	}
	return dir, change, nil
}

func (t *Tree) Mount(ctx context.Context, _ *nfs3.Caller, path string) (nfs3.Handle, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	root, err := t.find(ctx, "Mount", path, t.root.handle)
	if err != nil {
		return "", err
	}
	if path != t.Path {
		return "", nfs3.ErrNoEnt
	}
	return root.handle, nil
}

// Knows implements nfs3.Knower.
func (t *Tree) Knows(h nfs3.Handle) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.all[h] != nil
}

func (t *Tree) Unmounted(path string) {
	if t.Before != nil {
		_ = t.Before(context.Background(), "Unmounted", path)
	}
}

func (t *Tree) GetAttr(ctx context.Context, h nfs3.Handle) (*nfs3.Attr, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "GetAttr", "", h)
	if err != nil {
		return nil, err
	}
	return i.attr(), nil
}

func (t *Tree) Access(ctx context.Context, _ *nfs3.Caller, h nfs3.Handle, wants nfs3.Access) (nfs3.Access, *nfs3.Attr, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "Access", "", h)
	if err != nil {
		return 0, nil, err
	}
	return wants, i.attr(), nil
}

func (t *Tree) Lookup(ctx context.Context, h nfs3.Handle, name string) (nfs3.Lookup, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dir, change, err := t.folder(ctx, "Lookup", name, h)
	found := nfs3.Lookup{Directory: change.After}
	if err != nil {
		return found, err
	}
	i := dir
	switch name {
	case ".":
	case "..":
		i = dir.parent
	default:
		if dir.children[name] == nil {
			return found, nfs3.ErrNoEnt
		}
		i = dir.children[name].item
	}
	found.Handle, found.Attr = i.handle, i.attr()
	return found, nil
}

func (t *Tree) ReadLink(ctx context.Context, h nfs3.Handle) (string, *nfs3.Attr, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "ReadLink", "", h)
	if err != nil {
		return "", nil, err
	}
	if i.Type != nfs3.Symlink {
		return "", i.attr(), nfs3.ErrInval
	}
	return string(i.data), i.attr(), nil
}

func (t *Tree) Read(ctx context.Context, h nfs3.Handle, offset uint64, count uint32) (nfs3.Read, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "Read", "", h)
	if err != nil {
		return nfs3.Read{}, err
	}
	if i.Type != nfs3.Regular {
		return nfs3.Read{Attr: i.attr()}, nfs3.ErrIsDir
	}
	from := min(offset, uint64(len(i.data)))
	to := min(from+uint64(count), uint64(len(i.data)))
	return nfs3.Read{Data: slices.Clone(i.data[from:to]), IsEnd: to == uint64(len(i.data)), Attr: i.attr()}, nil
}

func (t *Tree) ReadDir(ctx context.Context, h nfs3.Handle, cookie uint64, verifier nfs3.Verifier, isPlus bool, most int) (nfs3.List, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dir, change, err := t.folder(ctx, "ReadDir", "", h)
	if err != nil {
		return nfs3.List{Directory: change.After}, err
	}
	if cookie != 0 && verifier != t.verifier {
		return nfs3.List{Directory: change.After}, nfs3.ErrBadCookie
	}
	l := nfs3.List{Directory: change.After, Parent: dir.parent.FileID, Verifier: t.verifier}
	for name, c := range dir.children {
		if c.cookie > cookie {
			e := nfs3.Entry{FileID: c.FileID, Name: name, Cookie: c.cookie}
			if isPlus {
				e.Attr, e.Handle = c.attr(), c.handle
			}
			l.Entries = append(l.Entries, e)
		}
	}
	slices.SortFunc(l.Entries, func(a, b nfs3.Entry) int { return cmp.Compare(a.Cookie, b.Cookie) })
	l.IsEnd = len(l.Entries) <= most
	l.Entries = l.Entries[:min(most, len(l.Entries))]
	return l, nil
}

func (t *Tree) FSStat(ctx context.Context, h nfs3.Handle) (nfs3.FSStat, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "FSStat", "", h)
	if err != nil {
		return nfs3.FSStat{}, err
	}
	const all = 1 << 30
	return nfs3.FSStat{
		Attr: i.attr(), TotalBytes: all, FreeBytes: all / 2, AvailableBytes: all / 2, TotalFiles: 1e6, FreeFiles: 1e5, AvailableFiles: 1e5,
	}, nil
}

func (t *Tree) FSInfo(ctx context.Context, h nfs3.Handle) (nfs3.FSInfo, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "FSInfo", "", h)
	if err != nil {
		return nfs3.FSInfo{}, err
	}
	const most, best = nfs3.MostData, nfs3.MostData
	return nfs3.FSInfo{
		Attr: i.attr(), MostRead: most, BestRead: best, MostWrite: most, BestWrite: best, BestList: 32 << 10, MostSize: 1<<63 - 1,
		TimeStep: 1, CanSetTime: true, HasHardLinks: true, HasSymlinks: true,
	}, nil
}

func (t *Tree) PathConf(ctx context.Context, h nfs3.Handle) (nfs3.PathConf, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "PathConf", "", h)
	if err != nil {
		return nfs3.PathConf{}, err
	}
	return nfs3.PathConf{Attr: i.attr(), MostLinks: 100, LongestName: 255, KeepsCase: true, RefusesLongName: true}, nil
}

// mostContent is how large a file can become. A test, or a fuzz test, must not take all memory.
const mostContent = 64 << 20

func (i *item) canHave(size uint64) error {
	switch {
	case i.Type != nfs3.Regular:
		return nfs3.ErrInval
	case size > mostContent:
		return nfs3.ErrNoSpc
	}
	return nil
}

func (i *item) set(to nfs3.SetAttr) {
	for _, one := range []struct{ to, from *uint32 }{{&i.Mode, to.Mode}, {&i.UID, to.UID}, {&i.GID, to.GID}} {
		if one.from != nil {
			*one.to = *one.from
		}
	}
	if to.Size != nil && i.Type == nfs3.Regular {
		i.data = append(i.data[:min(uint64(len(i.data)), *to.Size)], make([]byte, *to.Size-min(uint64(len(i.data)), *to.Size))...)
	}
	for _, one := range []struct{ to, from *time.Time }{{&i.ATime, to.ATime}, {&i.MTime, to.MTime}} {
		if one.from != nil {
			if *one.to = *one.from; one.from.IsZero() {
				*one.to = time.Now()
			}
		}
	}
	i.CTime = time.Now()
}

func (t *Tree) SetAttr(ctx context.Context, _ *nfs3.Caller, h nfs3.Handle, to nfs3.SetAttr, guard *time.Time) (nfs3.Change, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "SetAttr", "", h)
	if err != nil {
		return nfs3.Change{}, err
	}
	change := nfs3.Change{Before: i.attr(), After: i.attr()}
	if guard != nil && !guard.Equal(i.CTime) {
		return change, nfs3.ErrNotSync
	}
	if to.Size != nil {
		if err := i.canHave(*to.Size); err != nil {
			return change, err
		}
	}
	i.set(to)
	change.After = i.attr()
	return change, nil
}

func (t *Tree) Write(ctx context.Context, h nfs3.Handle, offset uint64, data []byte, _ nfs3.Stable) (nfs3.Write, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "Write", "", h)
	if err != nil {
		return nfs3.Write{}, err
	}
	w := nfs3.Write{Count: uint32(len(data)), Committed: nfs3.FileSync, Verifier: t.verifier, Change: nfs3.Change{Before: i.attr()}}
	end := offset + uint64(len(data))
	if err := i.canHave(end); err != nil {
		return nfs3.Write{}, err
	}
	if end > uint64(len(i.data)) {
		i.set(nfs3.SetAttr{Size: &end})
	}
	copy(i.data[offset:], data)
	i.MTime = time.Now()
	i.CTime = i.MTime
	w.Change.After = i.attr()
	return w, nil
}

func (t *Tree) Commit(ctx context.Context, h nfs3.Handle, _ uint64, _ uint32) (nfs3.Verifier, nfs3.Change, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.find(ctx, "Commit", "", h)
	if err != nil {
		return nfs3.Verifier{}, nfs3.Change{}, err
	}
	return t.verifier, nfs3.Change{Before: i.attr(), After: i.attr()}, nil
}

// new makes something at a name that is free.
func (t *Tree) new(
	ctx context.Context, call string, h nfs3.Handle, name string, kind nfs3.FileType, mode uint32, attr nfs3.SetAttr,
) (*item, nfs3.Made, error) {
	dir, change, err := t.folder(ctx, call, name, h)
	if err == nil && attr.Size != nil && *attr.Size > mostContent {
		err = nfs3.ErrNoSpc
	}
	if err != nil {
		return nil, nfs3.Made{Directory: change}, err
	}
	if old := dir.children[name]; old != nil {
		return old.item, nfs3.Made{Directory: change}, nfs3.ErrExist
	}
	i := t.make(kind, mode)
	i.set(attr)
	t.put(dir, name, i)
	change.After = dir.attr()
	return i, nfs3.Made{Handle: i.handle, Attr: i.attr(), Directory: change}, nil
}

func (t *Tree) Create(ctx context.Context, _ *nfs3.Caller, h nfs3.Handle, name string, how nfs3.Create) (nfs3.Made, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, m, err := t.new(ctx, "Create", h, name, nfs3.Regular, 0o644, how.Attr)
	switch {
	case err == nil && how.Verifier != nil:
		i.verifier = new(*how.Verifier)
	case err == nfs3.ErrExist && i != nil && i.Type == nfs3.Regular && !how.IsGuarded:
		if how.Verifier == nil {
			i.set(how.Attr)
		} else if i.verifier == nil || *how.Verifier != *i.verifier {
			return m, err
		}
		m.Handle, m.Attr = i.handle, i.attr()
		return m, nil
	}
	return m, err
}

func (t *Tree) MkDir(ctx context.Context, _ *nfs3.Caller, h nfs3.Handle, name string, attr nfs3.SetAttr) (nfs3.Made, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, m, err := t.new(ctx, "MkDir", h, name, nfs3.Directory, 0o755, attr)
	return m, err
}

func (t *Tree) SymLink(ctx context.Context, _ *nfs3.Caller, h nfs3.Handle, name, target string, attr nfs3.SetAttr) (nfs3.Made, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, m, err := t.new(ctx, "SymLink", h, name, nfs3.Symlink, 0o777, attr)
	if err == nil {
		i.data = []byte(target)
		m.Attr = i.attr()
	}
	return m, err
}

// take removes a name, and what it stands for if it has no other one.
func (t *Tree) take(ctx context.Context, call string, h nfs3.Handle, name string, isFolder bool) (nfs3.Change, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dir, change, err := t.folder(ctx, call, name, h)
	if err != nil {
		return change, err
	}
	i := dir.children[name]
	switch {
	case i == nil:
		return change, nfs3.ErrNoEnt
	case isFolder && i.Type != nfs3.Directory:
		return change, nfs3.ErrNotDir
	case !isFolder && i.Type == nfs3.Directory:
		return change, nfs3.ErrIsDir
	case len(i.children) > 0:
		return change, nfs3.ErrNotEmpty
	}
	t.drop(dir, name)
	change.After = dir.attr()
	return change, nil
}

func (t *Tree) drop(dir *item, name string) {
	i := dir.children[name]
	delete(dir.children, name)
	if i.Links--; i.Links == 0 {
		delete(t.all, i.handle)
	}
	dir.MTime = time.Now()
	dir.CTime = dir.MTime
}

func (t *Tree) Remove(ctx context.Context, dir nfs3.Handle, name string) (nfs3.Change, error) {
	return t.take(ctx, "Remove", dir, name, false)
}

func (t *Tree) RmDir(ctx context.Context, dir nfs3.Handle, name string) (nfs3.Change, error) {
	return t.take(ctx, "RmDir", dir, name, true)
}

func (t *Tree) Rename(ctx context.Context, from nfs3.Handle, name string, to nfs3.Handle, newName string) (source, target nfs3.Change, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	old, source, err := t.folder(ctx, "Rename", name, from)
	if err != nil {
		return source, target, err
	}
	dir := t.all[to]
	if dir == nil || dir.Type != nfs3.Directory {
		return source, target, nfs3.ErrStale
	}
	target = nfs3.Change{Before: dir.attr(), After: dir.attr()}
	i := old.children[name]
	if i == nil {
		return source, target, nfs3.ErrNoEnt
	}
	if i.Type == nfs3.Directory {
		for at := dir; at != t.root; at = at.parent {
			if at == i.item {
				return source, target, nfs3.ErrInval
			}
		}
	}
	if there := dir.children[newName]; there != nil {
		if there.item == i.item {
			return source, target, nil
		}
		if there.Type != i.Type || len(there.children) > 0 {
			return source, target, nfs3.ErrExist
		}
		t.drop(dir, newName)
	}
	delete(old.children, name)
	t.put(dir, newName, i.item)
	source.After, target.After = old.attr(), dir.attr()
	return source, target, nil
}

func (t *Tree) Link(ctx context.Context, h, to nfs3.Handle, name string) (*nfs3.Attr, nfs3.Change, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dir, change, err := t.folder(ctx, "Link", name, to)
	if err != nil {
		return nil, change, err
	}
	i := t.all[h]
	switch {
	case i == nil:
		return nil, change, nfs3.ErrStale
	case i.Type == nfs3.Directory:
		return i.attr(), change, nfs3.ErrInval
	case dir.children[name] != nil:
		return i.attr(), change, nfs3.ErrExist
	}
	i.Links++
	t.put(dir, name, i)
	change.After = dir.attr()
	return i.attr(), change, nil
}
