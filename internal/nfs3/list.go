package nfs3

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// The parts of a list that are always there, with the attributes of the folder: those, the verifier, and the two marks at the end.
	listSize = 4 + attrSize + 8 + 4 + 4
	// The shortest entry: the mark that it is there, the FileID, a name of one byte and the cookie.
	entrySize = 4 + 8 + 8 + 8
	// What READDIRPLUS says besides, with a handle of 32 bytes.
	plusSize = 4 + attrSize + 4 + 4 + 32

	cookieSelf   = 1
	cookieParent = 2
)

func (c *call) readDir()     { c.list(false) }
func (c *call) readDirPlus() { c.list(true) }

// list writes a part of a folder, up to where the client has no room any more.
func (c *call) list(isPlus bool) {
	dir, cookie, verifier := c.in.handle(), c.in.uint64(), c.in.verifier()
	mostNames := c.in.uint32() // in bytes, without attributes and handles
	most, size := mostNames, entrySize
	if isPlus {
		most, size = c.in.uint32(), entrySize+plusSize
	}
	if c.isRefused(OK) {
		return
	}
	room := int(min(most, MostData))
	if room < listSize {
		c.fail(ErrTooSmall)
		return
	}
	if !c.takes(uint32(room)) {
		return
	}
	after, isAfterDots := cookie, cookie > cookieParent
	if !isAfterDots {
		after, verifier = 0, Verifier{}
	}
	fits := max(min((room-listSize)/size, int(min(mostNames, MostData))/entrySize), 1)
	l, err := c.to.ReadDir(c.ctx, dir, after, verifier, isPlus, fits)
	if err == nil && len(l.Entries) == 0 && !l.IsEnd {
		err = errors.New("the list has nothing more, but it is not at its end")
	}
	self := l.Directory
	if err == nil && self == nil && cookie < cookieSelf {
		if self, err = c.to.GetAttr(c.ctx, dir); err == nil && self == nil {
			err = errors.New("there are no attributes")
		}
	}
	start := len(c.out.b) + 4
	isDone := c.ends(err)
	c.out.maybeAttr(l.Directory)
	if !isDone {
		return
	}
	c.out.b = append(c.out.b, l.Verifier[:]...)

	count, names := 0, 0
	add := func(e Entry) bool {
		before := len(c.out.b)
		c.out.bool(true)
		c.out.uint64(e.FileID)
		c.out.string(e.Name)
		c.out.uint64(e.Cookie)
		names += len(c.out.b) - before
		if isPlus {
			c.out.maybeAttr(e.Attr)
			c.out.maybeHandle(e.Handle)
		}
		// Many clients take mostNames for a wish, so one entry is always right.
		if len(c.out.b)+8-start > room || names > int(min(mostNames, MostData)) && count > 0 {
			c.out.b = c.out.b[:before]
			return false
		}
		count++
		return true
	}
	isWhole := true
	if cookie < cookieSelf {
		isWhole = add(Entry{FileID: self.FileID, Name: ".", Cookie: cookieSelf, Attr: self, Handle: dir})
	}
	if isWhole && cookie < cookieParent {
		isWhole = add(Entry{FileID: l.Parent, Name: "..", Cookie: cookieParent})
	}
	for i := 0; isWhole && i < len(l.Entries); i++ {
		e := l.Entries[i]
		if e.Name == "" || strings.ContainsAny(e.Name, "/\x00") || e.Cookie <= cookieParent || len(e.Handle) > mostHandle {
			c.fail(fmt.Errorf("the entry %q with the cookie %d and a handle of %d bytes cannot be in a list", e.Name, e.Cookie, len(e.Handle)))
			return
		}
		isWhole = add(e)
	}
	if count == 0 && !isWhole {
		c.fail(ErrTooSmall)
		return
	}
	c.out.bool(false)
	c.out.bool(isWhole && l.IsEnd)
}
