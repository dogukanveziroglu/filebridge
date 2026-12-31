package nfs3

import (
	"encoding/binary"
	"math"
	"time"
)

// Everything on the wire is big-endian and in steps of four bytes (XDR, RFC 4506).

const (
	mostHandle = 64
	mostName   = 1024 // more than any system allows, so that the Handler says what is too long
	mostPath   = 1024
)

// decoder reads what a client has sent, and believes nothing of it. After the first thing that cannot be, isBad is true, and all that follows
// is empty.
type decoder struct {
	left  []byte
	isBad bool
}

// fixed returns n bytes, or nil. They stay those of the record.
func (d *decoder) fixed(n int) []byte {
	padded := n + -n&3
	if d.isBad || padded > len(d.left) {
		d.isBad = true
		return nil
	}
	b := d.left[:n:n]
	d.left = d.left[padded:]
	return b
}

func (d *decoder) uint32() uint32 {
	if b := d.fixed(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (d *decoder) uint64() uint64 {
	if b := d.fixed(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

// oneOf reads a number below n, for a choice.
func (d *decoder) oneOf(n uint32) uint32 {
	v := d.uint32()
	if v >= n {
		d.isBad = true
		return 0
	}
	return v
}

func (d *decoder) bool() bool { return d.oneOf(2) == 1 }

// bytes reads as many bytes as it says itself, but not more than most.
func (d *decoder) bytes(most int) []byte {
	n := d.uint32()
	if uint64(n) > uint64(most) {
		d.isBad = true
	}
	if d.isBad {
		return nil
	}
	return d.fixed(int(n))
}

func (d *decoder) handle() Handle { return Handle(d.bytes(mostHandle)) }

// name reads a name of any length that fits into a record: one that is too long gets an answer of its own.
func (d *decoder) name() string { return string(d.bytes(MostData)) }

func (d *decoder) verifier() (v Verifier) {
	copy(v[:], d.fixed(len(v)))
	return v
}

func (d *decoder) time() time.Time {
	seconds, nanos := d.uint32(), d.uint32()
	return time.Unix(int64(seconds), int64(nanos))
}

// optional reads what is only there if the bool before it says so.
func optional[T any](d *decoder, read func() T) *T {
	if !d.bool() {
		return nil
	}
	v := read()
	return &v
}

func (d *decoder) setAttr() (to SetAttr) {
	to.Mode = optional(d, d.uint32)
	to.UID = optional(d, d.uint32)
	to.GID = optional(d, d.uint32)
	to.Size = optional(d, d.uint64)
	to.ATime = d.setTime()
	to.MTime = d.setTime()
	return to
}

func (d *decoder) setTime() *time.Time {
	switch d.oneOf(3) {
	case 1:
		return &time.Time{}
	case 2:
		t := d.time()
		return &t
	default:
		return nil
	}
}

// encoder writes an answer.
type encoder struct{ b []byte }

func (e *encoder) uint32(v uint32) { e.b = binary.BigEndian.AppendUint32(e.b, v) }
func (e *encoder) uint64(v uint64) { e.b = binary.BigEndian.AppendUint64(e.b, v) }

func (e *encoder) bool(v bool) {
	if v {
		e.uint32(1)
	} else {
		e.uint32(0)
	}
}

// padding follows after n bytes.
func padding(n int) []byte { return make([]byte, 3)[:-n&3] }

func (e *encoder) string(s string) {
	e.uint32(uint32(len(s)))
	e.b = append(append(e.b, s...), padding(len(s))...)
}

// time has no place for what was before 1970, or is after 2106. A time that nobody knows is 1970 too.
func (e *encoder) time(t time.Time) {
	seconds, nanos := t.Unix(), t.Nanosecond()
	if seconds < 0 {
		seconds, nanos = 0, 0
	} else if seconds > math.MaxUint32 {
		seconds, nanos = math.MaxUint32, 0
	}
	e.uint32(uint32(seconds))
	e.uint32(uint32(nanos))
}

// span writes a duration as a time.
func (e *encoder) span(d time.Duration) { e.time(time.Unix(0, 0).Add(d)) }

const attrSize = 84

func (e *encoder) attr(a *Attr) {
	e.uint32(uint32(a.Type))
	e.uint32(a.Mode & 0o7777)
	e.uint32(a.Links)
	e.uint32(a.UID)
	e.uint32(a.GID)
	e.uint64(a.Size)
	e.uint64(a.Used)
	e.uint64(0) // the numbers of a device
	e.uint64(a.FileSystem)
	e.uint64(a.FileID)
	e.time(a.ATime)
	e.time(a.MTime)
	e.time(a.CTime)
}

func (e *encoder) maybeAttr(a *Attr) {
	e.bool(a != nil)
	if a != nil {
		e.attr(a)
	}
}

func (e *encoder) maybeHandle(h Handle) {
	e.bool(h != "")
	if h != "" {
		e.string(string(h))
	}
}

func (e *encoder) change(c Change) {
	e.bool(c.Before != nil)
	if c.Before != nil {
		e.uint64(c.Before.Size)
		e.time(c.Before.MTime)
		e.time(c.Before.CTime)
	}
	e.maybeAttr(c.After)
}
