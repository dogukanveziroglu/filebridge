package nfsfront

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// This file is what the client of macOS does for programs that write, see client. It follows the same source, and what a real Mac has sent (macOS 26.7.3): a
// block is written as soon as it is full, and all others at a close, an fsync or after some seconds; an error of a write is told once, at the next write, fsync or
// close; one of a COMMIT is told nobody; and "not there" is a success for a rename and a deletion.

// dirt is what of a block is not written yet.
type dirt struct{ from, to uint64 }

// writes is what a vnode has besides if programs write.
type writes struct {
	dirty      map[uint64]dirt
	isModified bool
	failed     error // n_error
	silly      string
	writing    *sync.WaitGroup          // what is on its way
	unsafe     map[uint64]dirt          // what the server has not on its disk yet
	verifier   nfs3.Verifier            // with which it has said that
	busy       map[uint64]chan struct{} // blocks that are being written, each once at a time
	program    map[int]int              // how often each program has it open for writing
}

// file is what a program has open.
type opened struct {
	c         *client
	v         *vnode
	pid       int
	isWriting bool
	isAppend  bool
	at        uint64
}

var errNotThere = nfs3.ErrNoEnt

// walk returns the folder of a path and the last name. The caller holds the lock.
func (c *client) walk(name string) (dir *vnode, last string, err error) {
	dir = c.top
	folder, last := path.Split(name)
	for part := range strings.SplitSeq(strings.Trim(folder, "/"), "/") {
		if part == "" {
			continue
		}
		if dir, err = c.lookup(dir, part); err != nil {
			return nil, "", err
		}
		if !dir.isDir {
			return nil, "", nfs3.ErrNotDir
		}
	}
	return dir, last, nil
}

func (c *client) at(name string) (*vnode, error) {
	if name == "" || name == "." {
		return c.top, nil
	}
	dir, last, err := c.walk(name)
	if err != nil {
		return nil, err
	}
	return c.lookup(dir, last)
}

// takesNow is nfs_loadattrcache. As long as something is not written, a smaller size does not count.
func (v *vnode) takesNow(a *nfs3.Attr) {
	if a == nil {
		v.at = time.Time{}
		return
	}
	if v.isModified && a.Size < v.size {
		now := *a
		now.Size = v.size
		v.attr, v.at = now, time.Now()
		return
	}
	v.takes(a)
}

// takesChange is what a change says of the file that was changed (wcc_data). If the time before is the one that the client knows, nobody else was there, and what
// it has of the content stays.
func (v *vnode) takesChange(change nfs3.Change) {
	isOurs := change.Before != nil && change.Before.MTime.Equal(v.mtime)
	v.takesNow(change.After)
	if isOurs && change.After != nil {
		v.mtime = change.After.MTime
		if v.newSize != nil && *v.newSize >= v.size { // it has become longer by this
			v.size, v.newSize = *v.newSize, nil
		}
	}
}

// openFor is an open of a program. how has some of "r", "w" (which also means that it can write), "a", "c" (make it), "x" (it must be new) and "t" (empty it).
func (c *client) openFor(pid int, name, how string) (*opened, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	is := func(what string) bool { return strings.Contains(how, what) }
	isWriting := is("w") || is("a")
	dir, last, err := c.walk(name)
	if err != nil {
		return nil, err
	}
	v, err := c.lookup(dir, last)
	switch {
	case err == errNotThere && is("c"):
		if v, err = c.create(dir, last, is("x")); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case is("x"):
		return nil, nfs3.ErrExist
	case v.isDir && isWriting:
		return nil, nfs3.ErrIsDir
	default:
		want := nfs3.AccessRead
		if isWriting {
			want |= nfs3.AccessModify | nfs3.AccessExtend
		}
		if err := c.may(v, want); err != nil {
			return nil, err
		}
	}
	if v.mustEmpty || v.isModified { // nfs_vnop_open
		_ = c.flush(v)
		v.empty()
	}
	if err := c.getAttr(v); err != nil {
		return nil, err
	}
	if is("t") && v.size > 0 {
		if err := c.cut(v, 0); err != nil {
			return nil, err
		}
	}
	v.opens++
	if isWriting {
		if v.program == nil {
			v.program = map[int]int{}
		}
		v.program[pid]++
		c.programs.begins(pid)
	}
	return &opened{c: c, v: v, pid: pid, isWriting: isWriting, isAppend: is("a")}, nil
}

func (c *client) create(dir *vnode, name string, isNew bool) (*vnode, error) {
	how := nfs3.Create{Attr: nfs3.SetAttr{Mode: new(uint32(0o644))}}
	if isNew {
		how = nfs3.Create{Verifier: &nfs3.Verifier{1, 2, 3, byte(time.Now().UnixNano()), byte(time.Now().UnixNano() >> 8), byte(time.Now().UnixNano() >> 16)}}
	}
	var made nfs3.Made
	if err := c.asks(dir, func(ctx context.Context) (err error) {
		made, err = c.h.Create(ctx, ours, dir.fh, name, how)
		return err
	}); err != nil {
		return nil, err
	}
	dir.at, dir.list, dir.isAll = time.Time{}, nil, false
	v := c.node(dir, name, made.Handle, made.Attr)
	v.resize()
	v.mtime, v.access = v.attr.MTime, time.Time{}
	dir.names[name] = v
	if isNew {
		if err := c.sets(v, nfs3.SetAttr{Mode: new(uint32(0o644)), MTime: &time.Time{}, ATime: &time.Time{}}); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (c *client) sets(v *vnode, to nfs3.SetAttr) error {
	var change nfs3.Change
	err := c.asks(v, func(ctx context.Context) (err error) { change, err = c.h.SetAttr(ctx, ours, v.fh, to, nil); return err })
	if err == nil {
		v.takesChange(change)
	}
	return err
}

// cut is nfs_vnop_setattr with a size.
func (c *client) cut(v *vnode, size uint64) error {
	if size == 0 {
		v.dirty = nil
	}
	if err := c.flush(v); err != nil && size > 0 { // it also waits for what is on its way
		return err
	}
	v.isModified = false
	v.empty()
	was := v.size
	v.size, v.newSize = size, nil
	if err := c.sets(v, nfs3.SetAttr{Size: &size}); err != nil {
		v.size = was
		_ = c.sets(v, nfs3.SetAttr{Size: &was}) // it tries to get the size back that it knows, and tells nobody how that went
		return err
	}
	return nil
}

func (o *opened) close() error {
	c := o.c
	c.mu.Lock()
	defer c.mu.Unlock()
	v := o.v
	var err error
	if o.isWriting {
		if v.isModified {
			err = c.flush(v)
			v.at = time.Time{}
		}
		if v.failed != nil {
			err, v.failed = v.failed, nil
		}
		if v.program[o.pid]--; v.program[o.pid] == 0 {
			delete(v.program, o.pid)
		}
	}
	if v.opens--; v.opens == 0 && v.silly != "" { // nfs_vnop_inactive
		name := v.silly
		v.silly = ""
		_ = c.asks(v.parent, func(ctx context.Context) error { _, err := c.h.Remove(ctx, v.parent.fh, name); return err })
	}
	return err
}

func (o *opened) write(p []byte) error {
	c := o.c
	c.mu.Lock()
	defer c.mu.Unlock()
	v := o.v
	if v.failed != nil {
		err := v.failed
		v.failed = nil
		return err
	}
	if v.mustEmpty {
		_ = c.flush(v)
		v.empty()
	}
	if o.isAppend {
		if v.isModified {
			if err := c.flush(v); err != nil {
				v.failed = nil
				return err
			}
		}
		v.at = time.Time{}
		if err := c.getAttr(v); err != nil {
			return err
		}
		v.resize()
		o.at = v.size
	}
	for len(p) > 0 {
		n, from, start := o.at/c.size, o.at%c.size, v.size
		count := min(c.size-from, uint64(len(p)))
		b, isThere := v.blocks[n]
		if !isThere {
			b = block{data: make([]byte, c.size)}
			if first := n * c.size; first < v.size && (from > 0 || o.at+count < min(v.size, first+c.size)) { // it needs what is around
				var err error
				if b, err = c.block(v, n); err != nil {
					return err
				}
			}
		}
		if v.blocks == nil {
			v.blocks = map[uint64]block{}
		}
		b.data = slices.Clone(b.data)
		copy(b.data[from:], p[:count])
		b.end = max(b.end, from+count)
		v.blocks[n] = b
		if v.dirty == nil {
			v.dirty = map[uint64]dirt{}
		}
		d, isDirty := v.dirty[n]
		if !isDirty {
			d = dirt{from, from + count}
		}
		v.dirty[n] = dirt{min(d.from, from), max(d.to, from+count)}
		v.isModified = true
		o.at += count
		if v.size = max(v.size, o.at); v.size > start {
			for k, b := range v.blocks { // what is between the old end and this is zeros
				b.end = max(b.end, min(c.size, max(v.size, k*c.size)-k*c.size))
				v.blocks[k] = b
			}
		}
		if v.newSize != nil && *v.newSize < v.size {
			v.newSize = nil
		}
		p = p[count:]
		if from+count == c.size || o.isAppend { // a full block goes at once, and nobody waits for it
			go func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				_ = c.writeBlock(v, n)
			}()
		}
	}
	return nil
}

// writeBlock is nfs_buf_write. Its error waits for the next program.
func (c *client) writeBlock(v *vnode, n uint64) error {
	for v.busy[n] != nil {
		busy := v.busy[n]
		c.mu.Unlock()
		<-busy
		c.mu.Lock()
	}
	d, isDirty := v.dirty[n]
	if !isDirty {
		return nil
	}
	delete(v.dirty, n)
	data := slices.Clone(v.blocks[n].data[d.from:d.to])
	busy := make(chan struct{})
	if v.busy == nil {
		v.busy = map[uint64]chan struct{}{}
	}
	v.busy[n] = busy
	defer func() {
		delete(v.busy, n)
		close(busy)
	}()
	if v.writing == nil {
		v.writing = new(sync.WaitGroup)
	}
	v.writing.Add(1)
	defer v.writing.Done()
	var w nfs3.Write
	err := c.asks(v, func(ctx context.Context) (err error) {
		w, err = c.h.Write(ctx, v.fh, n*c.size+d.from, data, nfs3.Unstable)
		return err
	})
	if err != nil {
		v.failed, v.mustEmpty, v.at = err, true, time.Time{}
		return err
	}
	if w.Committed == nfs3.Unstable {
		if v.unsafe == nil {
			v.unsafe = map[uint64]dirt{}
		}
		v.unsafe[n], v.verifier = d, w.Verifier
	}
	v.takesChange(w.Change)
	return nil
}

// flush is nfs_flush. All that is left goes at once. The caller holds the lock.
func (c *client) flush(v *vnode) error {
	for len(v.dirty) > 0 || v.writing != nil || len(v.unsafe) > 0 {
		var all sync.WaitGroup
		for n := range v.dirty {
			all.Add(1)
			go func() {
				defer all.Done()
				c.mu.Lock()
				defer c.mu.Unlock()
				_ = c.writeBlock(v, n)
			}()
		}
		running := v.writing
		v.writing = nil
		c.mu.Unlock()
		all.Wait()
		if running != nil {
			running.Wait()
		}
		c.mu.Lock()
		if len(v.dirty) > 0 || v.writing != nil || len(v.unsafe) == 0 {
			continue
		}
		unsafe := v.unsafe
		v.unsafe = nil
		var is nfs3.Verifier
		err := c.asks(v, func(ctx context.Context) (err error) { is, _, err = c.h.Commit(ctx, v.fh, 0, 0); return err })
		if err == nil && is != v.verifier { // the server has forgotten it. An error is told nobody (nfs_buf_write_finish)
			for n, d := range unsafe {
				v.dirty[n] = d
			}
		}
	}
	v.isModified = false
	v.at = time.Time{}
	err := v.failed
	v.failed = nil
	return err
}

func (o *opened) sync() error {
	o.c.mu.Lock()
	defer o.c.mu.Unlock()
	return o.c.flush(o.v)
}

func (o *opened) read(size int, off uint64) (string, error) {
	p := make([]byte, size)
	n, err := o.c.read(o.v, p, off)
	return string(p[:n]), err
}

func (o *opened) size() (uint64, error) {
	o.c.mu.Lock()
	defer o.c.mu.Unlock()
	err := o.c.getAttr(o.v)
	o.v.resize()
	return o.v.size, err
}

// changed is for a folder after a step. The answer says nothing of it, so the client asks.
func (c *client) changed(dir *vnode) {
	dir.at, dir.list, dir.isAll = time.Time{}, nil, false
}

// asksForOther is the look for the file with the attributes of another one, which macOS makes before a rename and after most steps.
func (c *client) asksForOther(dir *vnode, name string) {
	_ = c.asks(dir, func(ctx context.Context) error { _, err := c.h.Lookup(ctx, dir.fh, "._"+name); return err })
}

// putsAside is nfs_sillyrename.
func (c *client) putsAside(dir, v *vnode, name string) error {
	c.number++
	own := fmt.Sprintf(".nfs.%08x.%04x", c.number, 42)
	if err := c.asks(dir, func(ctx context.Context) error { _, err := c.h.Lookup(ctx, dir.fh, own); return err }); err != errNotThere {
		return cmp.Or(err, errors.New("a name of the client is taken"))
	}
	err := c.asks(dir, func(ctx context.Context) error { _, _, err := c.h.Rename(ctx, dir.fh, name, dir.fh, own); return err })
	if err != nil && err != errNotThere {
		return err
	}
	var found nfs3.Lookup
	if err := c.asks(dir, func(ctx context.Context) (err error) { found, err = c.h.Lookup(ctx, dir.fh, own); return err }); err != nil {
		return fmt.Errorf("the client does not find what it has put aside: %w", err)
	}
	if found.Handle != v.fh {
		return errors.New("what the client has put aside has another handle")
	}
	delete(dir.names, name)
	v.silly, v.parent = own, dir
	return nil
}

func (c *client) remove(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir, last, err := c.walk(name)
	if err != nil {
		return err
	}
	v, err := c.lookup(dir, last)
	if err != nil {
		return err
	}
	if v.isDir {
		return nfs3.ErrPerm
	}
	var found nfs3.Lookup // nfs_lookitup
	if c.asks(dir, func(ctx context.Context) (err error) { found, err = c.h.Lookup(ctx, dir.fh, last); return err }) != nil {
		return nil // somebody was faster
	}
	if now := c.all[found.Handle]; now != nil && now != v {
		v = now
	}
	defer c.changed(dir)
	defer c.asksForOther(dir, last)
	if v.opens > 0 && v.silly == "" {
		return c.putsAside(dir, v, last)
	}
	_ = c.flush(v)
	delete(dir.names, last)
	err = c.asks(dir, func(ctx context.Context) error { _, err := c.h.Remove(ctx, dir.fh, last); return err })
	if err == errNotThere {
		err = nil
	}
	if err == nil {
		delete(c.all, v.fh)
	}
	return err
}

func (c *client) rename(from, to string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	source, name, err := c.walk(from)
	if err != nil {
		return err
	}
	target, newName, err := c.walk(to)
	if err != nil {
		return err
	}
	v, err := c.lookup(source, name)
	if err != nil {
		return err
	}
	over, err := c.lookup(target, newName)
	if err != nil && err != errNotThere {
		return err
	}
	if err == nil && over == v {
		return nil
	}
	c.asksForOther(source, name)
	defer c.changed(source)
	defer c.changed(target)
	if err == nil && over.opens > 0 && !over.isDir {
		if err := c.putsAside(target, over, newName); err != nil {
			return err
		}
	}
	err = c.asks(source, func(ctx context.Context) error {
		_, _, err := c.h.Rename(ctx, source.fh, name, target.fh, newName)
		return err
	})
	if err == errNotThere {
		err = nil
	}
	delete(source.names, name)
	delete(target.names, newName)
	if err == nil {
		target.names[newName] = v
		v.parent, v.name = target, newName
	}
	return err
}

func (c *client) mkdir(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir, last, err := c.walk(name)
	if err != nil {
		return err
	}
	if _, err := c.lookup(dir, last); err != errNotThere {
		return cmp.Or(err, error(nfs3.ErrExist))
	}
	defer c.changed(dir)
	return c.asks(dir, func(ctx context.Context) error {
		_, err := c.h.MkDir(ctx, ours, dir.fh, last, nfs3.SetAttr{Mode: new(uint32(0o755))})
		return err
	})
}

func (c *client) rmdir(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir, last, err := c.walk(name)
	if err != nil {
		return err
	}
	v, err := c.lookup(dir, last)
	if err != nil {
		return err
	}
	if !v.isDir {
		return nfs3.ErrNotDir
	}
	defer c.changed(dir)
	err = c.asks(dir, func(ctx context.Context) error { _, err := c.h.RmDir(ctx, dir.fh, last); return err })
	if err == nil {
		delete(dir.names, last)
	}
	return err
}

func (c *client) setsTime(name string, at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, err := c.at(name)
	if err != nil {
		return err
	}
	if err := c.flush(v); err != nil {
		return err
	}
	return c.sets(v, nfs3.SetAttr{MTime: &at, ATime: &at})
}

func (c *client) truncate(name string, size uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, err := c.at(name)
	if err != nil {
		return err
	}
	if v.isDir {
		return nfs3.ErrIsDir
	}
	return c.cut(v, size)
}

// lists goes through all of a folder and returns what is in it, as "find -ls" does.
func (c *client) lists(folder string) (all []string, err error) {
	c.mu.Lock()
	dir, err := c.at(folder)
	if err == nil {
		dir.list, dir.isAll = nil, false
		if err = c.may(dir, nfs3.AccessRead); err == nil {
			err = c.getAttr(dir)
		}
	}
	var names []string
	for err == nil && !dir.isAll {
		var after uint64
		if n := len(dir.list); n > 0 {
			after = dir.list[n-1].Cookie
		}
		var l nfs3.List
		if err = c.asks(dir, func(ctx context.Context) (err error) {
			l, err = c.h.ReadDir(ctx, dir.fh, after, nfs3.Verifier{}, true, 3)
			return err
		}); err == nil {
			dir.list, dir.isAll = append(dir.list, l.Entries...), l.IsEnd
		}
	}
	if err == nil {
		for _, e := range dir.list {
			if !isDots(e.Name) {
				names = append(names, e.Name)
			}
		}
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	for _, name := range names {
		full := path.Join(folder, name)
		c.mu.Lock()
		v, err := c.at(full)
		if err == nil {
			err = c.getAttr(v)
			v.resize()
		}
		if err != nil {
			c.mu.Unlock()
			return nil, fmt.Errorf("%s: %w", full, err)
		}
		isDir, size, at := v.isDir, v.size, v.attr.MTime
		if v.isModified { // the client knows the size of what it has not written yet, and the time comes with the write
			at = time.Now()
		}
		c.mu.Unlock()
		if !isDir {
			when := "now"
			if at.Unix() < 1600000000 {
				when = fmt.Sprint(at.Unix())
			}
			all = append(all, fmt.Sprintf("%s %d %s", full, size, when))
			continue
		}
		all = append(all, full+"/")
		below, err := c.lists(full)
		if err != nil {
			return nil, err
		}
		all = append(all, below...)
	}
	return all, nil
}

// kill ends a program. The system does not know it any more from the first moment on, then closes its files, and says at the end how it has ended.
func (c *client) kill(pid int, files ...*opened) {
	c.programs.leaves(pid)
	for _, o := range files {
		_ = o.close()
	}
	c.programs.ended(pid, true)
}

// theirPrograms are the programs that use a client. Nobody asks a real system.
type theirPrograms struct {
	c        func() *client
	mu       sync.Mutex
	told     map[*func(int, bool)]bool
	isUnsure bool
	mapped   map[int]uint64 // what a program has in its memory
	started  time.Time      // when one was started into which nobody can look
	gone     map[int]bool   // that have ended, or are just ending
	closing  map[int]bool   // that close their files, and have not ended yet
	met      int            // how often somebody has met all of them
	looks    func()         // at the end of each look at all of them, or nil
}

// leaves is for a program that is just ending, and begins for one that is there.
func (p *theirPrograms) leaves(pid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gone == nil {
		p.gone = map[int]bool{}
	}
	p.gone[pid] = true
}

func (p *theirPrograms) begins(pid int) {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.gone, pid)
	}
}

func (p *theirPrograms) writers(numbers map[uint64]bool, _ time.Duration) (map[uint64][]writer, bool) {
	c := p.c()
	c.mu.Lock()
	defer c.mu.Unlock()
	by := map[uint64][]writer{}
	for _, v := range c.all {
		if numbers[v.attr.FileID] {
			for pid := range v.program {
				if !p.isThere(pid) {
					continue
				}
				by[v.attr.FileID] = append(by[v.attr.FileID], writer{pid, 0})
			}
		}
	}
	isUnsure := p.isUnsure
	if p.looks != nil {
		c.mu.Unlock()
		defer c.mu.Lock()
		p.looks()
	}
	return by, isUnsure
}

func (p *theirPrograms) writes(w writer, number uint64) bool {
	by, _ := p.writers(map[uint64]bool{number: true}, 0)
	return slices.Contains(by[number], w) || w.fd == isMapped && p.maps(w.pid, number)
}

func (p *theirPrograms) maps(pid int, number uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mapped[pid] == number
}

func (p *theirPrograms) isThere(pid int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.gone[pid]
}
func (p *theirPrograms) isEnding(pid int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closing[pid]
}
func (p *theirPrograms) meets() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.met++
}
func (p *theirPrograms) isMet(pid int) bool { return p.isThere(pid) }
func (p *theirPrograms) hidden() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started
}

func (p *theirPrograms) hears(told func(int, bool)) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told[&told] = true
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.told, &told)
	}
}

func (p *theirPrograms) ended(pid int, isKilled bool) {
	p.mu.Lock()
	all := make([]func(int, bool), 0, len(p.told))
	for told := range p.told {
		all = append(all, *told)
	}
	p.mu.Unlock()
	for _, told := range all {
		told(pid, isKilled)
	}
}
