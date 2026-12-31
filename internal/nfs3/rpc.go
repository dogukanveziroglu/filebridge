package nfs3

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"slices"
)

// The calls and answers of RPC version 2 (RFC 5531), as records of a TCP connection.

const (
	lastFragment = 1 << 31
	// mostRecord is a write with everything around it.
	mostRecord = MostData + 4096

	programNFS   = 100003
	programMount = 100005

	authNone = 0
	authSys  = 1
	mostAuth = 400 // bytes

	// Ends of a call that never reached a procedure.
	programUnavailable   = 1
	versionMismatch      = 2
	procedureUnavailable = 3
	garbageArguments     = 4

	badCredentials = 1
	badVerifier    = 3
)

var errGarbage = errors.New("what comes over the connection are no calls")

// readRecord reads one record, which can come in several fragments. It takes memory only for what has come, and not for what is said to come.
func readRecord(r *bufio.Reader) ([]byte, error) {
	var record []byte
	for {
		var mark [4]byte
		if _, err := io.ReadFull(r, mark[:]); err != nil {
			return nil, err
		}
		size := binary.BigEndian.Uint32(mark[:])
		isLast := size&lastFragment != 0
		size &^= lastFragment
		// Empty ones could come for ever.
		if uint64(len(record))+uint64(size) > mostRecord || size == 0 && !isLast {
			return nil, errGarbage
		}
		for left := int(size); left > 0; {
			part := min(left, max(64<<10, len(record)))
			start := len(record)
			record = slices.Grow(record, part)[:start+part]
			if _, err := io.ReadFull(r, record[start:]); err != nil {
				return nil, err
			}
			left -= part
		}
		if isLast {
			return record, nil
		}
	}
}

// question is the beginning of a call.
type question struct {
	xid                      uint32
	program, version, number uint32 // number is that of the procedure
	by                       *Caller
}

// newAnswer begins an answer: a place for the mark of the record, and what every answer has at its beginning.
func newAnswer(xid uint32, isDenied bool) encoder {
	e := encoder{b: make([]byte, 4, 256)}
	e.uint32(xid)
	e.uint32(1) // an answer, and no call
	e.bool(isDenied)
	return e
}

// ended returns an answer to a call that has come to a procedure, or to none for the reason of end.
func ended(xid, end uint32) encoder {
	e := newAnswer(xid, false)
	e.uint32(authNone)
	e.uint32(0)
	e.uint32(end)
	return e
}

// readQuestion takes the beginning of a call from a record. If that is as far as the call comes, refused is the answer. errGarbage: it is no
// call.
func readQuestion(d *decoder) (q question, refused []byte, err error) {
	q.xid = d.uint32()
	kind, rpc := d.uint32(), d.uint32()
	q.program, q.version, q.number = d.uint32(), d.uint32(), d.uint32()
	if d.isBad || kind != 0 {
		return q, nil, errGarbage
	}
	if rpc != 2 {
		e := newAnswer(q.xid, true)
		e.uint32(0) // another version of RPC
		e.uint32(2)
		e.uint32(2)
		return q, e.b, nil
	}
	deny := func(why uint32) (question, []byte, error) {
		e := newAnswer(q.xid, true)
		e.uint32(1) // it is not known who asks
		e.uint32(why)
		return q, e.b, nil
	}
	flavor, body := d.uint32(), decoder{left: d.bytes(mostAuth)}
	switch {
	case d.isBad || flavor > authSys:
		return deny(badCredentials)
	case flavor == authSys:
		if q.by = body.caller(); body.isBad {
			return deny(badCredentials)
		}
	}
	d.uint32()
	d.bytes(mostAuth)
	if d.isBad {
		return deny(badVerifier)
	}
	return q, nil, nil
}

func (d *decoder) caller() *Caller {
	d.uint32() // when it was made
	d.bytes(255)
	by := &Caller{UID: d.uint32(), GID: d.uint32()}
	for range d.oneOf(17) {
		by.Groups = append(by.Groups, d.uint32())
	}
	return by
}
