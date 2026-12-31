package nfsfront

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// client does what decides in the client of macOS what a program gets: what it remembers and for how long, what makes it forget, when it looks for a name
// again, and where it fills up with zeros. It follows nfs_vnops.c, nfs_bio.c, nfs_subs.c and nfs_socket.c, with the options soft, dumbtimer, rdirplus,
// nonegnamecache and actimeo=1.
type client struct {
	h     nfs3.Handler
	size  uint64        // of a block
	ahead uint64        // how many blocks it reads in advance
	limit time.Duration // for an answer
	gone  chan struct{} // closed when the mount has gone, and with it everybody who waits. Nil: never

	mu  sync.Mutex // not held while the server is asked
	all map[nfs3.Handle]*vnode
	top *vnode

	// slow is how many calls the server has told for the second time to come again. As long as there is one, all attributes and rights that the client has
	// count, however old they are, and also with the option mutejukebox (nfs_use_cache).
	slow int

	perName  time.Duration  // how long a program needs for a name in a list
	programs *theirPrograms // or nil
	number   int            // of the names that it has made up

	late    int     // so many calls had no answer in time, and after some of these the whole mount is dead
	odd     int     // so many answers were ones that make this client show less than there is
	unheard []error // from the list of a folder that was open already. Most programs do not look at these
}

const (
	attrFor    = time.Second
	accessFor  = time.Minute
	readsFor   = 50 * time.Millisecond // between the open of a folder and the first question for its list
	partOfList = 100                   // names that a program gets at once
	slowFrom   = 5 * time.Second       // the pause before the next try from which on a call counts as slow (NFS_TPRINTF_INITIAL_DELAY)
)

type vnode struct {
	fh     nfs3.Handle
	isDir  bool
	parent *vnode
	name   string

	attr      nfs3.Attr
	at        time.Time // when attr has come, or zero
	mtime     time.Time // for which blocks, names and lists count
	size      uint64    // which a new one replaces only between two blocks
	newSize   *uint64
	mustEmpty bool // before the next read
	access    time.Time
	rights    nfs3.Access
	opens     int
	blocks    map[uint64]block
	coming    map[uint64]chan struct{} // those that somebody gets at the moment
	empties   int                      // how often blocks were thrown away

	// Of a folder.
	names  map[string]*vnode
	list   []nfs3.Entry // from the start on, as far as somebody has read it
	listed time.Time    // when it has begun
	isAll  bool

	writes // see client_write_test.go
}

type block struct {
	data []byte
	end  uint64 // of what counts
}

var (
	errTimedOut  = errors.New("operation timed out")
	errUnmounted = errors.New("device not configured")
	errStale     = nfs3.ErrStale
)

// newClient makes one with small blocks, so that a few bytes are a large file.
func newClient(h nfs3.Handler, top nfs3.Handle) *client {
	c := &client{h: h, size: 8, ahead: 1, limit: 24 * time.Second, all: map[nfs3.Handle]*vnode{}}
	c.top = &vnode{fh: top, isDir: true, names: map[string]*vnode{}}
	c.all[top] = c.top
	return c
}

// asks makes a call, and repeats it as long as the server says so. The caller holds the lock.
func (c *client) asks(v *vnode, call func(ctx context.Context) error) error {
	isSlow := false
	defer func() {
		if isSlow {
			c.slow--
		}
	}()
	for delay := 4 * time.Second; ; delay *= 2 {
		c.mu.Unlock()
		began := time.Now()
		err := call(context.Background())
		isLate := time.Since(began) > c.limit
		if err == nfs3.ErrJukebox && delay >= slowFrom && !isSlow {
			c.mu.Lock()
			isSlow = true
			c.slow++
			c.mu.Unlock()
		}
		if err == nfs3.ErrJukebox && delay <= 16*time.Second {
			select {
			case <-time.After(delay):
			case <-c.gone:
			}
		}
		c.mu.Lock()
		select {
		case <-c.gone:
			return errUnmounted
		default:
		}
		if isLate {
			c.late++
			return errTimedOut
		}
		switch {
		case err == nfs3.ErrJukebox && delay > 16*time.Second:
			return errTimedOut
		case err == nfs3.ErrJukebox:
			continue
		case err == errStale && v.parent != nil && v.parent.names[v.name] == v:
			delete(v.parent.names, v.name)
		}
		return err
	}
}

func (c *client) usesCache() bool { return c.slow > 0 }

func (v *vnode) empty() {
	v.blocks, v.mustEmpty = nil, false
	v.empties++
}

func (v *vnode) takes(a *nfs3.Attr) {
	if a == nil {
		return
	}
	v.attr, v.at = *a, time.Now()
	if a.Size != v.size {
		v.newSize = &v.attr.Size
	}
}

// takesAlso is for attributes that come with another answer. They never make a file shorter, but then they do not count.
func (v *vnode) takesAlso(a *nfs3.Attr) {
	if a != nil && a.Size < v.size {
		v.at = time.Time{}
		return
	}
	v.takes(a)
}

func (v *vnode) resize() {
	if v.newSize != nil {
		v.size, v.newSize, v.mustEmpty = *v.newSize, nil, true
	}
}

// getAttr is nfs_getattr. The caller holds the lock.
func (c *client) getAttr(v *vnode) error {
	v.resize()
	for v.at.IsZero() || !c.usesCache() && time.Now().Unix()-v.at.Unix() >= int64(attrFor/time.Second) {
		var a *nfs3.Attr
		fh := v.fh
		err := c.asks(v, func(ctx context.Context) (err error) { a, err = c.h.GetAttr(ctx, fh); return err })
		if err == errStale && !v.isDir && v.opens == 0 { // nfs_refresh_fh
			v.empty()
			var found nfs3.Lookup
			if c.asks(v.parent, func(ctx context.Context) (err error) { found, err = c.h.Lookup(ctx, v.parent.fh, v.name); return err }) != nil {
				return errStale
			}
			v.fh = found.Handle
			v.takes(found.Attr)
			continue
		}
		if err != nil {
			return err
		}
		v.takesNow(a)
		v.resize()
	}
	if !v.attr.MTime.Equal(v.mtime) {
		v.mtime = v.attr.MTime
		if v.isDir {
			clear(v.names)
			v.list, v.isAll = nil, false
		} else {
			if v.isModified {
				_ = c.flush(v)
			}
			v.empty()
		}
	}
	return nil
}

// may is nfs_vnop_access. A right that somebody has got counts for a minute, and one that is missing is asked for again.
func (c *client) may(v *vnode, want nfs3.Access) error {
	if !v.access.IsZero() && (time.Since(v.access) < accessFor && v.rights&want == want || c.usesCache()) {
		if v.rights&want != want {
			return nfs3.ErrAcces
		}
		return nil
	}
	var a *nfs3.Attr
	var rights nfs3.Access
	err := c.asks(v, func(ctx context.Context) (err error) {
		rights, a, err = c.h.Access(ctx, ours, v.fh, 0x3f)
		return err
	})
	if err != nil {
		return err
	}
	v.access, v.rights = time.Now(), rights
	v.takesAlso(a)
	if rights&want != want {
		return nfs3.ErrAcces
	}
	return nil
}

// node is nfs_nget.
func (c *client) node(dir *vnode, name string, fh nfs3.Handle, a *nfs3.Attr) *vnode {
	v := c.all[fh]
	if v == nil || v.fh != fh {
		v = &vnode{fh: fh, isDir: a.Type == nfs3.Directory, names: map[string]*vnode{}}
		c.all[fh] = v
	}
	v.parent, v.name = dir, name
	v.takesNow(a)
	return v
}

func (c *client) lookup(dir *vnode, name string) (*vnode, error) {
	if err := c.may(dir, nfs3.AccessLookup); err != nil {
		return nil, err
	}
	if err := c.getAttr(dir); err != nil {
		return nil, err
	}
	if v := dir.names[name]; v != nil {
		return v, nil
	}
	var found nfs3.Lookup
	if err := c.asks(dir, func(ctx context.Context) (err error) { found, err = c.h.Lookup(ctx, dir.fh, name); return err }); err != nil {
		return nil, err
	}
	if found.Attr == nil {
		if err := c.asks(dir, func(ctx context.Context) (err error) { found.Attr, err = c.h.GetAttr(ctx, found.Handle); return err }); err != nil {
			return nil, err
		}
	}
	v := c.node(dir, name, found.Handle, found.Attr)
	dir.names[name] = v
	return v, nil
}

func (c *client) open(dir, name string) (*vnode, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.top
	for _, name := range []string{dir, name} {
		var err error
		if v, err = c.lookup(v, name); err != nil {
			return nil, err
		}
	}
	if err := c.may(v, nfs3.AccessRead); err != nil {
		return nil, err
	}
	v.resize()
	if v.mustEmpty {
		v.empty()
	}
	if err := c.getAttr(v); err != nil {
		return nil, err
	}
	v.opens++
	return v, nil
}

func (c *client) close(v *vnode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v.opens--
}

// block returns one, and waits if somebody gets it already.
func (c *client) block(v *vnode, n uint64) (block, error) {
	for {
		if b, isThere := v.blocks[n]; isThere {
			return b, nil
		}
		coming := v.coming[n]
		if coming == nil {
			return c.fetch(v, n)
		}
		c.mu.Unlock()
		<-coming
		c.mu.Lock()
	}
}

// fetch gets a block. If it is not the last one, and nothing comes, it is zeros.
func (c *client) fetch(v *vnode, n uint64) (block, error) {
	coming := make(chan struct{})
	if v.coming == nil {
		v.coming = map[uint64]chan struct{}{}
	}
	v.coming[n] = coming
	defer func() {
		close(coming)
		delete(v.coming, n)
	}()
	data := make([]byte, c.size)
	got, isEnd, empties, fh := 0, false, v.empties, v.fh
	for got < len(data) && !isEnd {
		var r nfs3.Read
		err := c.asks(v, func(ctx context.Context) (err error) {
			r, err = c.h.Read(ctx, fh, n*c.size+uint64(got), uint32(len(data)-got))
			return err
		})
		if err != nil {
			return block{}, err
		}
		if len(r.Data) == 0 || r.IsEnd && n*c.size+uint64(got+len(r.Data)) < v.size {
			c.odd++ // the rest are zeros
		}
		v.takesAlso(r.Attr)
		got += copy(data[got:], r.Data)
		isEnd = r.IsEnd || len(r.Data) == 0
	}
	b := block{data, min(c.size, max(v.size, n*c.size)-n*c.size)} // with the size from before the answer
	if v.empties == empties {
		if v.blocks == nil {
			v.blocks = map[uint64]block{}
		}
		v.blocks[n] = b
	}
	return b, nil
}

// read is nfs_bioread.
func (c *client) read(v *vnode, p []byte, off uint64) (n int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v.resize()
	if v.mustEmpty {
		v.empty()
	}
	if err := c.getAttr(v); err != nil {
		return 0, err
	}
	for n < len(p) && off < v.size {
		at := off / c.size
		for next := at + 1; next <= at+c.ahead && next*c.size < v.size; next++ {
			if _, isThere := v.blocks[next]; !isThere && v.coming[next] == nil {
				go func() { // it reads ahead, and forgets an error
					c.mu.Lock()
					defer c.mu.Unlock()
					if next*c.size < v.size {
						_, _ = c.block(v, next)
					}
				}()
			}
		}
		b, err := c.block(v, at)
		if err != nil {
			return n, err
		}
		from := off % c.size
		if from >= b.end || off >= v.size {
			break
		}
		m := copy(p[n:], b.data[from:min(b.end, v.size-at*c.size)])
		n, off = n+m, off+uint64(m)
		v.resize()
	}
	return n, nil
}

// readDir opens a folder and lists it up to the number of names that a program wants. What it has read stays, and the next one gets it, as long as the folder has
// the same time.
func (c *client) readDir(name string, most int) (names []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir := c.top
	if name != "" {
		if dir, err = c.lookup(c.top, name); err != nil {
			return nil, err
		}
	}
	if err := c.may(dir, nfs3.AccessRead); err != nil {
		return nil, err
	}
	if err := c.getAttr(dir); err != nil {
		return nil, err
	}
	defer func() { // it is open
		if err != nil && err != errUnmounted {
			c.unheard = append(c.unheard, fmt.Errorf("%s at %s: %w", name, time.Now().Format(time.TimeOnly), err))
		}
	}()
	c.mu.Unlock()
	time.Sleep(readsFor)
	c.mu.Lock()
	if dir.isAll && time.Since(dir.listed) >= attrFor {
		dir.list, dir.isAll = nil, false
	}
	if err := c.getAttr(dir); err != nil {
		return nil, err
	}
	for len(dir.list) < most && !dir.isAll {
		var after uint64
		if n := len(dir.list); n > 0 {
			after = dir.list[n-1].Cookie
		} else {
			dir.listed = time.Now()
		}
		var l nfs3.List
		err := c.asks(dir, func(ctx context.Context) (err error) {
			l, err = c.h.ReadDir(ctx, dir.fh, after, nfs3.Verifier{}, true, 3)
			return err
		})
		if err == nfs3.ErrBadCookie { // the folder ends here, and nobody hears why
			c.odd++
			break
		}
		if err != nil {
			dir.list, dir.isAll = nil, false
			return nil, err
		}
		if n := len(dir.list); n > 0 && dir.list[n-1].Cookie != after || n == 0 && after != 0 {
			continue // somebody else has listed it meanwhile
		}
		dir.takesAlso(l.Directory)
		dir.list, dir.isAll = append(dir.list, l.Entries...), l.IsEnd
		for _, e := range l.Entries {
			if !isDots(e.Name) && e.Attr != nil {
				dir.names[e.Name] = c.node(dir, e.Name, e.Handle, e.Attr)
			}
		}
	}
	// getattrlistbulk, which find and rsync use, then looks for each name, and leaves those out for which that is an error (readdirattr in xnu). Nobody hears it.
	// For each part of the list it asks again whether the program may read the folder.
	list := slices.Clone(dir.list)
	for i, e := range list {
		if isDots(e.Name) {
			continue
		}
		if i > 0 && i%partOfList == 0 {
			if err := c.may(dir, nfs3.AccessRead|nfs3.AccessLookup); err != nil {
				return names, err
			}
		}
		if c.perName > 0 {
			c.mu.Unlock()
			time.Sleep(c.perName)
			c.mu.Lock()
		}
		switch _, err := c.lookup(dir, e.Name); err {
		case nil:
			names = append(names, e.Name)
		case nfs3.ErrNoEnt: // it was deleted meanwhile
		case errUnmounted:
			return nil, err
		default:
			c.unheard = append(c.unheard, fmt.Errorf("%s in %s at %s: %w", e.Name, name, time.Now().Format(time.TimeOnly), err))
		}
	}
	return names, nil
}

// isDots is for the first two names of a list. A server says them, and a Handler does not.
func isDots(name string) bool { return name == "." || name == ".." }
