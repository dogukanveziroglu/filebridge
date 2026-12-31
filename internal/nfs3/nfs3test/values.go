package nfs3test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// values are arguments as they go over the wire.
type values []byte

// add writes values one after the other, each as its type has it in the RFC.
func (v *values) add(all ...any) {
	for _, one := range all {
		switch one := one.(type) {
		case nfs3.Handle:
			v.add(string(one))
		case string:
			v.add(uint32(len(one)))
			*v = append(*v, one...)
			for len(*v)%4 != 0 {
				*v = append(*v, 0)
			}
		case time.Time:
			v.add(uint32(one.Unix()), uint32(one.Nanosecond()))
		case nfs3.SetAttr:
			for _, n := range []*uint32{one.Mode, one.UID, one.GID} {
				if v.add(n != nil); n != nil {
					v.add(*n)
				}
			}
			if v.add(one.Size != nil); one.Size != nil {
				v.add(*one.Size)
			}
			for _, t := range []*time.Time{one.ATime, one.MTime} {
				switch {
				case t == nil:
					v.add(uint32(0))
				case t.IsZero():
					v.add(uint32(1))
				default:
					v.add(uint32(2), *t)
				}
			}
		case bool:
			if one {
				v.add(uint32(1))
			} else {
				v.add(uint32(0))
			}
		default: // uint32, uint64, and arrays of bytes
			var b bytes.Buffer
			if err := binary.Write(&b, binary.BigEndian, one); err != nil {
				panic(err)
			}
			*v = append(*v, b.Bytes()...)
		}
	}
}

// source reads an answer. Unlike the server it forgives nothing.
type source struct {
	left []byte
	err  error
}

func (s *source) take(n int) []byte {
	if s.err == nil && n > len(s.left) {
		s.err = fmt.Errorf("there are only %d bytes where %d should be", len(s.left), n)
	}
	if s.err != nil {
		return make([]byte, min(n, 8))
	}
	b := s.left[:n]
	s.left = s.left[n:]
	return b
}

func (s *source) number() uint32 { return binary.BigEndian.Uint32(s.take(4)) }
func (s *source) large() uint64  { return binary.BigEndian.Uint64(s.take(8)) }

func (s *source) yes() bool {
	n := s.number()
	if n > 1 && s.err == nil {
		s.err = fmt.Errorf("%d is neither yes nor no", n)
	}
	return n == 1
}

func (s *source) text() string {
	n := int(s.number())
	text := string(s.take(n))
	for range (4 - n%4) % 4 {
		if b := s.take(1); b[0] != 0 && s.err == nil {
			s.err = fmt.Errorf("a text of %d bytes is filled up with %x", n, b)
		}
	}
	return text
}

func (s *source) time() time.Time {
	seconds, nanos := s.number(), s.number()
	return time.Unix(int64(seconds), int64(nanos))
}

func (s *source) verifier() (v nfs3.Verifier) {
	copy(v[:], s.take(8))
	return v
}

func (s *source) attr() *nfs3.Attr {
	a := &nfs3.Attr{
		Type: nfs3.FileType(s.number()), Mode: s.number(), Links: s.number(), UID: s.number(), GID: s.number(),
		Size: s.large(), Used: s.large(),
	}
	if device := s.large(); device != 0 && s.err == nil {
		s.err = fmt.Errorf("it has the device %x", device)
	}
	a.FileSystem, a.FileID = s.large(), s.large()
	a.ATime, a.MTime, a.CTime = s.time(), s.time(), s.time()
	return a
}

func (s *source) maybeAttr() *nfs3.Attr {
	if s.yes() {
		return s.attr()
	}
	return nil
}

func (s *source) handle() nfs3.Handle { return nfs3.Handle(s.text()) }

func (s *source) maybeHandle() nfs3.Handle {
	if s.yes() {
		return s.handle()
	}
	return ""
}

func (s *source) change() (c nfs3.Change) {
	if s.yes() {
		c.Before = &nfs3.Attr{Size: s.large(), MTime: s.time(), CTime: s.time()}
	}
	c.After = s.maybeAttr()
	return c
}

func (s *source) end() error {
	if s.err == nil && len(s.left) > 0 {
		return fmt.Errorf("%d bytes are left", len(s.left))
	}
	return s.err
}
