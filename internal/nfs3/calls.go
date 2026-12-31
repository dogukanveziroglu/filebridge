package nfs3

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// procedure is one of those of NFS. run reads the arguments from in, asks the handler and writes to out. If in isBad, it has asked nobody,
// and what it has written does not count.
type procedure struct {
	name    string
	run     func(*call)
	empty   int  // how many zeros follow after an error of which nothing else is known
	changes bool // something, so a second one gets the answer to the first one
}

var procedures = [...]procedure{
	0:  {name: "NULL"},
	1:  {name: "GETATTR", run: (*call).getAttr},
	2:  {name: "SETATTR", run: (*call).setAttr, empty: 2, changes: true},
	3:  {name: "LOOKUP", run: (*call).lookup, empty: 1},
	4:  {name: "ACCESS", run: (*call).access, empty: 1},
	5:  {name: "READLINK", run: (*call).readLink, empty: 1},
	6:  {name: "READ", run: (*call).read, empty: 1},
	7:  {name: "WRITE", run: (*call).write, empty: 2, changes: true},
	8:  {name: "CREATE", run: (*call).create, empty: 2, changes: true},
	9:  {name: "MKDIR", run: (*call).mkDir, empty: 2, changes: true},
	10: {name: "SYMLINK", run: (*call).symLink, empty: 2, changes: true},
	11: {name: "MKNOD", run: (*call).mkNod, empty: 2},
	12: {name: "REMOVE", run: (*call).remove, empty: 2, changes: true},
	13: {name: "RMDIR", run: (*call).rmDir, empty: 2, changes: true},
	14: {name: "RENAME", run: (*call).rename, empty: 4, changes: true},
	15: {name: "LINK", run: (*call).link, empty: 3, changes: true},
	16: {name: "READDIR", run: (*call).readDir, empty: 1},
	17: {name: "READDIRPLUS", run: (*call).readDirPlus, empty: 1},
	18: {name: "FSSTAT", run: (*call).fsStat, empty: 1},
	19: {name: "FSINFO", run: (*call).fsInfo, empty: 1},
	20: {name: "PATHCONF", run: (*call).pathConf, empty: 1},
	21: {name: "COMMIT", run: (*call).commit, empty: 2, changes: true},
}

// Procedures are the names of all that the server knows, as in the RFC, without NULL.
func Procedures() (names []string) {
	for _, p := range procedures[1:] {
		names = append(names, p.name)
	}
	return names
}

// isRefused says that the call ends here, because its arguments cannot be read, or because of a name. dots is the answer for "." and "..".
func (c *call) isRefused(dots Status, names ...string) bool {
	if c.in.isBad {
		return true
	}
	for _, name := range names {
		s := OK
		switch {
		case name == "" || strings.ContainsAny(name, "/\x00"):
			s = ErrInval
		case len(name) > mostName:
			s = ErrNameTooLong
		case name == "." || name == "..":
			s = dots
		}
		if s != OK {
			c.fail(s)
			return true
		}
	}
	return false
}

func isBeyond(offset uint64, count uint32) bool { return offset > math.MaxInt64-uint64(count) }

func checkHandle(h Handle) error {
	if h == "" || len(h) > mostHandle {
		return fmt.Errorf("the handle has %d bytes", len(h))
	}
	return nil
}

func (c *call) getAttr() {
	h := c.in.handle()
	if c.isRefused(OK) {
		return
	}
	attr, err := c.to.GetAttr(c.ctx, h)
	if err == nil && attr == nil {
		err = errors.New("there are no attributes")
	}
	if c.ends(err) {
		c.out.attr(attr)
	}
}

func (c *call) setAttr() {
	h, to, guard := c.in.handle(), c.in.setAttr(), optional(c.in, c.in.time)
	if c.isRefused(OK) {
		return
	}
	if to.Size != nil && *to.Size > math.MaxInt64 {
		c.fail(ErrFBig)
		return
	}
	change, err := c.to.SetAttr(c.ctx, c.by, h, to, guard)
	c.ends(err)
	c.out.change(change)
}

func (c *call) lookup() {
	dir, name := c.in.handle(), c.in.name()
	if c.isRefused(OK, name) {
		return
	}
	found, err := c.to.Lookup(c.ctx, dir, name)
	if err == nil {
		err = checkHandle(found.Handle)
	}
	if c.ends(err) {
		c.out.string(string(found.Handle))
		c.out.maybeAttr(found.Attr)
	}
	c.out.maybeAttr(found.Directory)
}

func (c *call) access() {
	h, wants := c.in.handle(), Access(c.in.uint32())
	if c.isRefused(OK) {
		return
	}
	may, attr, err := c.to.Access(c.ctx, c.by, h, wants)
	isDone := c.ends(err)
	c.out.maybeAttr(attr)
	if isDone {
		c.out.uint32(uint32(may & wants))
	}
}

func (c *call) readLink() {
	h := c.in.handle()
	if c.isRefused(OK) {
		return
	}
	target, attr, err := c.to.ReadLink(c.ctx, h)
	isDone := c.ends(err)
	c.out.maybeAttr(attr)
	if isDone {
		c.out.string(target)
	}
}

func (c *call) read() {
	h, offset, count := c.in.handle(), c.in.uint64(), min(c.in.uint32(), MostData)
	if c.isRefused(OK) {
		return
	}
	if isBeyond(offset, count) {
		c.fail(ErrInval)
		return
	}
	if !c.takes(count) {
		return
	}
	r, err := c.to.Read(c.ctx, h, offset, count)
	if err == nil {
		err = r.check(offset, count)
	}
	isDone := c.ends(err)
	c.out.maybeAttr(r.Attr)
	if isDone {
		c.out.uint32(uint32(len(r.Data)))
		c.out.bool(r.IsEnd)
		c.out.uint32(uint32(len(r.Data)))
		c.data = r.Data
	}
}

// check finds what no program would notice. If the end comes before the size that the client knows, or if nothing comes at all, that of macOS
// fills the rest with zeros and calls it a success (read in its source). An answer with the attributes tells it the size.
func (r *Read) check(offset uint64, count uint32) error {
	n := uint32(len(r.Data))
	switch {
	case n > count:
		return fmt.Errorf("there are %d bytes, and only %d were wanted", n, count)
	case n == 0 && count > 0 && !r.IsEnd:
		return errors.New("there is nothing, but it is not the end")
	case r.IsEnd && (r.Attr == nil || r.Attr.Size > offset+uint64(n)):
		return fmt.Errorf("the file ends after %d bytes, and its size is not that: %+v", offset+uint64(n), r.Attr)
	}
	return nil
}

func (c *call) write() {
	h, offset, count := c.in.handle(), c.in.uint64(), c.in.uint32()
	stable, data := Stable(c.in.oneOf(3)), c.in.bytes(MostData)
	if uint32(len(data)) != count {
		c.in.isBad = true
	}
	if c.isRefused(OK) {
		return
	}
	if isBeyond(offset, count) {
		c.fail(ErrFBig)
		return
	}
	if !c.takes(count) {
		return
	}
	w, err := c.to.Write(c.ctx, h, offset, data, stable)
	if err == nil && (w.Count > count || w.Count == 0 && count > 0 || w.Committed < stable) {
		err = fmt.Errorf("%d bytes of %d are written, with %d instead of %d", w.Count, count, w.Committed, stable)
	}
	isDone := c.ends(err)
	c.out.change(w.Change)
	if isDone {
		c.out.uint32(w.Count)
		c.out.uint32(uint32(w.Committed))
		c.out.b = append(c.out.b, w.Verifier[:]...)
	}
}

func (c *call) commit() {
	h, offset, count := c.in.handle(), c.in.uint64(), c.in.uint32()
	if c.isRefused(OK) {
		return
	}
	if isBeyond(offset, count) {
		c.fail(ErrInval)
		return
	}
	verifier, change, err := c.to.Commit(c.ctx, h, offset, count)
	isDone := c.ends(err)
	c.out.change(change)
	if isDone {
		c.out.b = append(c.out.b, verifier[:]...)
	}
}

// made writes the answer to everything that makes something new.
func (c *call) made(m Made, err error) {
	if err == nil && m.Handle != "" {
		err = checkHandle(m.Handle)
	}
	if c.ends(err) {
		c.out.maybeHandle(m.Handle)
		c.out.maybeAttr(m.Attr)
	}
	c.out.change(m.Directory)
}

func (c *call) create() {
	dir, name := c.in.handle(), c.in.name()
	var how Create
	switch kind := c.in.oneOf(3); kind {
	case 2:
		how.Verifier = new(c.in.verifier())
	default:
		how.IsGuarded = kind == 1
		how.Attr = c.in.setAttr()
	}
	if !c.isRefused(ErrExist, name) {
		c.made(c.to.Create(c.ctx, c.by, dir, name, how))
	}
}

func (c *call) mkDir() {
	dir, name, attr := c.in.handle(), c.in.name(), c.in.setAttr()
	if !c.isRefused(ErrExist, name) {
		c.made(c.to.MkDir(c.ctx, c.by, dir, name, attr))
	}
}

func (c *call) symLink() {
	dir, name, attr, target := c.in.handle(), c.in.name(), c.in.setAttr(), c.in.name()
	if !c.isRefused(ErrExist, name) {
		c.made(c.to.SymLink(c.ctx, c.by, dir, name, target, attr))
	}
}

// mkNod would make a device or a pipe, which no server has.
func (c *call) mkNod() {
	c.in.handle()
	if name := c.in.name(); !c.isRefused(ErrExist, name) {
		c.fail(ErrNotSupp)
	}
}

func (c *call) remove() {
	dir, name := c.in.handle(), c.in.name()
	if c.isRefused(ErrInval, name) {
		return
	}
	change, err := c.to.Remove(c.ctx, dir, name)
	c.ends(err)
	c.out.change(change)
}

func (c *call) rmDir() {
	dir, name := c.in.handle(), c.in.name()
	if c.isRefused(ErrInval, name) {
		return
	}
	change, err := c.to.RmDir(c.ctx, dir, name)
	c.ends(err)
	c.out.change(change)
}

func (c *call) rename() {
	from, name, to, newName := c.in.handle(), c.in.name(), c.in.handle(), c.in.name()
	if c.isRefused(ErrInval, name, newName) {
		return
	}
	source, target, err := c.to.Rename(c.ctx, from, name, to, newName)
	c.ends(err)
	c.out.change(source)
	c.out.change(target)
}

func (c *call) link() {
	h, dir, name := c.in.handle(), c.in.handle(), c.in.name()
	if c.isRefused(ErrExist, name) {
		return
	}
	attr, directory, err := c.to.Link(c.ctx, h, dir, name)
	c.ends(err)
	c.out.maybeAttr(attr)
	c.out.change(directory)
}

func (c *call) fsStat() {
	h := c.in.handle()
	if c.isRefused(OK) {
		return
	}
	s, err := c.to.FSStat(c.ctx, h)
	isDone := c.ends(err)
	c.out.maybeAttr(s.Attr)
	if !isDone {
		return
	}
	for _, v := range []uint64{s.TotalBytes, s.FreeBytes, s.AvailableBytes, s.TotalFiles, s.FreeFiles, s.AvailableFiles} {
		c.out.uint64(v)
	}
	c.out.uint32(uint32(min(max(s.Unchanged/time.Second, 0), math.MaxUint32)))
}

func (c *call) fsInfo() {
	h := c.in.handle()
	if c.isRefused(OK) {
		return
	}
	i, err := c.to.FSInfo(c.ctx, h)
	isDone := c.ends(err)
	c.out.maybeAttr(i.Attr)
	if !isDone {
		return
	}
	const step = 4096 // of what is read and written
	// macOS takes 0 for what it says, and then its calls have no bytes (read in its source).
	most := func(n, most uint32) uint32 {
		if n == 0 {
			return most
		}
		return min(n, most)
	}
	mostRead, mostWrite := most(i.MostRead, MostData), most(i.MostWrite, MostData)
	for _, v := range []uint32{
		mostRead, most(i.BestRead, mostRead), step, mostWrite, most(i.BestWrite, mostWrite), step, most(i.BestList, MostData),
	} {
		c.out.uint32(v)
	}
	c.out.uint64(i.MostSize)
	c.out.span(i.TimeStep)
	const hardLinks, symlinks, isSameEverywhere, canSetTime = 0x01, 0x02, 0x08, 0x10
	properties := uint32(isSameEverywhere)
	for bit, has := range map[uint32]bool{hardLinks: i.HasHardLinks, symlinks: i.HasSymlinks, canSetTime: i.CanSetTime} {
		if has {
			properties |= bit
		}
	}
	c.out.uint32(properties)
}

func (c *call) pathConf() {
	h := c.in.handle()
	if c.isRefused(OK) {
		return
	}
	p, err := c.to.PathConf(c.ctx, h)
	isDone := c.ends(err)
	c.out.maybeAttr(p.Attr)
	if !isDone {
		return
	}
	c.out.uint32(p.MostLinks)
	c.out.uint32(p.LongestName)
	c.out.bool(p.RefusesLongName)
	c.out.bool(true) // nobody gives a file to somebody else
	c.out.bool(p.IgnoresCase)
	c.out.bool(p.KeepsCase)
}
