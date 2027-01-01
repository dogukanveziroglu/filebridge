package copies

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file writes what a server has said into records, and reads them again. The JSON of the API leaves out what only the engine needs, such as
// wire.Listing.Lost, and a list without that would look whole. So every field is in a record, and TestEveryFieldIsPacked stops a new one until somebody
// has put it here. Whoever changes the format gives it another number: a record of another one is no answer, and neither is one that is damaged or cut.

// format is the first byte of each record.
const format = 1

// errRecord means that a record cannot be read.
var errRecord = errors.New("a record of the store is damaged, or of another version")

// What can be missing in an entry, or what is as usual.
const (
	hasSize = 1 << iota
	hasMTime
	hasListed
	hasPath    // another one than that of its folder with its name
	hasPathB64 // that of the path
	hasOtherB64
	hasVolume
	hasWhy
	hasMode
	hasStamp
	hasHash
	allOfEntry = 1<<iota - 1
)

// And in a listing. What is nil stays so.
const (
	isOne = 1 << iota // the answer about one name, and no list
	isComplete
	isUnseen
	followsLinks
	noLoops
	hasNext
	hasEntries
	hasWarnings
	hasDead
	allOfListing = 1<<iota - 1
)

var kinds = []wire.EntryKind{wire.File, wire.Folder, wire.Link, wire.Special, wire.Foreign}

const (
	// end is the last byte of each record.
	end = 0xe7
	// longestText is how long a name or any other text can be.
	longestText = 1 << 24
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// packer writes a record.
type packer struct {
	to     io.Writer
	b      []byte // not in to yet
	folder string
	name   string // of the last entry. The next one often begins like it
	second int64  // and its time
	err    error
}

func (p *packer) byte(b byte)    { p.b = append(p.b, b) }
func (p *packer) count(n uint64) { p.b = binary.AppendUvarint(p.b, n) }
func (p *packer) number(n int64) { p.b = binary.AppendVarint(p.b, n) }
func (p *packer) text(s string)  { p.count(uint64(len(s))); p.b = append(p.b, s...); p.limits(s) }
func (p *packer) texts(s []string) {
	p.count(uint64(len(s)))
	for _, s := range s {
		p.text(s)
	}
}

func (p *packer) limits(s string) {
	if len(s) > longestText {
		p.err = errors.New("a text is too long for the store")
	}
}

func (p *packer) time(at time.Time) {
	p.number(at.Unix() - p.second)
	p.count(uint64(at.Nanosecond()))
	p.second = at.Unix()
}

func (p *packer) entry(e wire.Entry) {
	flags := uint64(0)
	set := func(flag uint64, isSet bool) {
		if isSet {
			flags |= flag
		}
	}
	set(hasSize, e.Size != nil)
	set(hasMTime, e.MTime != nil)
	set(hasListed, e.Listed != nil)
	set(hasPath, e.Path != join(p.folder, e.Name))
	isUsual := e.PathB64 == inBase64(e.Path)
	set(hasPathB64, e.PathB64 != "" && isUsual)
	set(hasOtherB64, e.PathB64 != "" && !isUsual)
	set(hasVolume, e.Volume != "")
	set(hasWhy, e.Why != "")
	set(hasMode, e.Mode != 0)
	set(hasStamp, e.Stamp != "")
	set(hasHash, e.Hash != "")
	p.count(flags)
	kind := uint64(len(kinds))
	for i, k := range kinds {
		if k == e.Kind {
			kind = uint64(i)
		}
	}
	if p.count(kind); kind == uint64(len(kinds)) {
		p.text(string(e.Kind))
	}
	same := 0
	for same < min(len(p.name), len(e.Name)) && p.name[same] == e.Name[same] {
		same++
	}
	p.count(uint64(same))
	p.text(e.Name[same:])
	p.name = e.Name
	if e.Size != nil {
		p.number(*e.Size)
	}
	for _, at := range []*time.Time{e.MTime, e.Listed} {
		if at != nil {
			p.time(*at)
		}
	}
	if flags&hasPath != 0 {
		p.text(e.Path)
	}
	if flags&hasOtherB64 != 0 {
		p.text(e.PathB64)
	}
	for _, text := range []string{e.Volume, e.Why} {
		if text != "" {
			p.text(text)
		}
	}
	if e.Mode != 0 {
		p.count(uint64(e.Mode))
	}
	for _, text := range []string{e.Stamp, e.Hash} {
		if text != "" {
			p.text(text)
		}
	}
	p.limits(e.Name)
	if len(p.b) >= 64<<10 && p.to != nil {
		p.flush()
	}
}

func (p *packer) flush() {
	if _, err := p.to.Write(p.b); err != nil && p.err == nil {
		p.err = err
	}
	p.b = p.b[:0]
}

// unpacker reads a record. After the first mistake, all that it returns means nothing.
type unpacker struct {
	from interface {
		io.Reader
		io.ByteReader
	}
	folder string
	name   string
	second int64
	err    error
	// Each size and each time of an entry is a pointer. One by one, they would be most of the work for a large folder.
	sizes []int64
	times []time.Time
}

func (u *unpacker) fails(err error) {
	if u.err == nil {
		u.err = fmt.Errorf("%w: %w", errRecord, err)
	}
}

func (u *unpacker) byte() byte {
	b, err := u.from.ReadByte()
	if err != nil {
		u.fails(err)
	}
	return b
}

func (u *unpacker) count(most uint64) uint64 {
	n, err := binary.ReadUvarint(u.from)
	if err == nil && n > most {
		err = errors.New("a number is too large")
	}
	if err != nil {
		u.fails(err)
		return 0
	}
	return n
}

func (u *unpacker) number() int64 {
	n, err := binary.ReadVarint(u.from)
	if err != nil {
		u.fails(err)
	}
	return n
}

// text reads a text behind a beginning that is known.
func (u *unpacker) text(begin string) string {
	length := u.count(longestText)
	if u.err != nil {
		return ""
	}
	var b strings.Builder
	if length <= 1<<12 { // otherwise it is taken as it comes, because nobody knows yet whether so much is there
		b.Grow(len(begin) + int(length))
	}
	b.WriteString(begin)
	if _, err := io.CopyN(&b, u.from, int64(length)); err != nil {
		u.fails(err)
	}
	return b.String()
}

func (u *unpacker) texts(isThere bool) []string {
	if !isThere {
		return nil
	}
	all := []string{}
	for n := u.count(math.MaxInt32); n > 0 && u.err == nil; n-- {
		all = append(all, u.text(""))
	}
	return all
}

func (u *unpacker) time() *time.Time {
	u.second += u.number()
	if len(u.times) == cap(u.times) {
		u.times = make([]time.Time, 0, 256)
	}
	u.times = append(u.times, time.Unix(u.second, int64(u.count(999_999_999))).UTC())
	return &u.times[len(u.times)-1]
}

func (u *unpacker) entry() (e wire.Entry) {
	flags := u.count(allOfEntry)
	if kind := u.count(uint64(len(kinds))); kind < uint64(len(kinds)) {
		e.Kind = kinds[kind]
	} else {
		e.Kind = wire.EntryKind(u.text(""))
	}
	same := u.count(uint64(len(u.name)))
	if u.err != nil {
		return e
	}
	if begin := len(join(u.folder, "")); flags&hasPath == 0 { // one text for both
		e.Path = u.text(join(u.folder, u.name[:same]))
		if u.err != nil {
			return e
		}
		e.Name = e.Path[begin:]
	} else {
		e.Name = u.text(u.name[:same])
	}
	u.name = e.Name
	if flags&hasSize != 0 {
		if len(u.sizes) == cap(u.sizes) {
			u.sizes = make([]int64, 0, 256)
		}
		u.sizes = append(u.sizes, u.number())
		e.Size = &u.sizes[len(u.sizes)-1]
	}
	if flags&hasMTime != 0 {
		e.MTime = u.time()
	}
	if flags&hasListed != 0 {
		e.Listed = u.time()
	}
	if flags&hasPath != 0 {
		e.Path = u.text("")
	}
	if flags&hasPathB64 != 0 {
		e.PathB64 = inBase64(e.Path)
	}
	for _, text := range []struct {
		flag uint64
		is   *string
	}{{hasOtherB64, &e.PathB64}, {hasVolume, &e.Volume}, {hasWhy, &e.Why}} {
		if flags&text.flag != 0 {
			*text.is = u.text("")
		}
	}
	if flags&hasMode != 0 {
		e.Mode = uint32(u.count(math.MaxUint32))
	}
	if flags&hasStamp != 0 {
		e.Stamp = u.text("")
	}
	if flags&hasHash != 0 {
		e.Hash = u.text("")
	}
	return e
}

// ends looks whether the record is over where it should be.
func (u *unpacker) ends() error {
	if u.err == nil && u.byte() != end {
		u.fails(errors.New("its end is missing"))
	}
	if _, err := u.from.ReadByte(); u.err == nil && err != io.EOF {
		u.fails(errors.New("something comes after its end"))
	}
	return u.err
}

// squeezers are kept, because each one needs some hundred KiB and a list has only a few.
var squeezers = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, flate.BestSpeed)
	return w
}}

// packListing returns the record of the answer about a folder, or about one name in it if only is not empty. The same answer has always the same record.
func packListing(folder, only string, l wire.Listing) ([]byte, error) {
	var to bytes.Buffer
	to.WriteByte(format)
	w := squeezers.Get().(*flate.Writer)
	defer squeezers.Put(w)
	w.Reset(&to)
	p := &packer{to: w, folder: folder}
	flags := uint64(0)
	for _, is := range []struct {
		flag  uint64
		isSet bool
	}{
		{isOne, only != ""}, {isComplete, l.Complete}, {isUnseen, l.Unseen}, {followsLinks, l.FollowsLinks}, {noLoops, l.NoLoops},
		{hasNext, l.Next != nil}, {hasEntries, l.Entries != nil}, {hasWarnings, l.Warnings != nil}, {hasDead, l.Dead != nil},
	} {
		if is.isSet {
			flags |= is.flag
		}
	}
	p.count(flags)
	if l.Next != nil {
		p.text(*l.Next)
	}
	p.text(l.Lost)
	if l.Warnings != nil {
		p.texts(l.Warnings)
	}
	if l.Dead != nil {
		p.texts(l.Dead)
	}
	if l.Entries != nil {
		p.count(uint64(len(l.Entries)))
		for _, e := range l.Entries {
			p.entry(e)
		}
	}
	p.byte(end)
	p.flush()
	if err := errors.Join(p.err, w.Close()); err != nil {
		return nil, err
	}
	return to.Bytes(), nil
}

// unpackListing is the opposite. The caller has compared the record with its print.
func unpackListing(folder, only string, record []byte) (l wire.Listing, err error) {
	if len(record) == 0 || record[0] != format {
		return l, errRecord
	}
	u := &unpacker{from: bufio.NewReaderSize(flate.NewReader(bytes.NewReader(record[1:])), 32<<10), folder: folder}
	flags := u.count(allOfListing)
	if u.err == nil && (flags&isOne != 0) != (only != "") {
		return l, errRecord // or the answer about one name would be a whole list
	}
	l.Complete, l.Unseen, l.FollowsLinks, l.NoLoops = flags&isComplete != 0, flags&isUnseen != 0, flags&followsLinks != 0, flags&noLoops != 0
	if flags&hasNext != 0 {
		next := u.text("")
		l.Next = &next
	}
	l.Lost = u.text("")
	l.Warnings = u.texts(flags&hasWarnings != 0)
	l.Dead = u.texts(flags&hasDead != 0)
	if flags&hasEntries != 0 {
		n := u.count(math.MaxInt32)
		l.Entries = make([]wire.Entry, 0, min(n, uint64(len(record))/4+64)) // an entry has more than four bytes, unless it is the same as many others
		for ; n > 0 && u.err == nil; n-- {
			l.Entries = append(l.Entries, u.entry())
		}
	}
	if err := u.ends(); err != nil {
		return wire.Listing{}, err
	}
	return l, nil
}

// packVersion returns the record of what a list has said about the file of a copy, and of what the server has said about it alone.
func packVersion(folder string, listed, now wire.Entry) ([]byte, error) {
	p := &packer{folder: folder, b: []byte{format}}
	p.entry(listed)
	p.entry(now)
	p.byte(end)
	return binary.BigEndian.AppendUint32(p.b, crc32.Checksum(p.b, castagnoli)), p.err
}

func unpackVersion(folder string, record []byte) (listed, now wire.Entry, err error) {
	last := len(record) - crc32.Size
	if last < 1 || record[0] != format || crc32.Checksum(record[:last], castagnoli) != binary.BigEndian.Uint32(record[last:]) {
		return listed, now, errRecord
	}
	u := &unpacker{from: bytes.NewReader(record[1:last]), folder: folder}
	listed, now = u.entry(), u.entry()
	if err := u.ends(); err != nil {
		return wire.Entry{}, wire.Entry{}, err
	}
	return listed, now, nil
}

// inBase64 is wire.Entry.PathB64 for a path that JSON cannot write.
func inBase64(path string) string { return base64.RawURLEncoding.EncodeToString([]byte(path)) }

// join returns the path of a name in a folder, as listings write it.
func join(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + "/" + name
}

// split is the opposite. The folder of a name without one is "".
func split(path string) (folder, name string) {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i], path[i+1:]
	}
	return "", path
}

// isIn reports whether a path is that of a folder or of something below it.
func isIn(path, folder string) bool {
	rest, isBelow := strings.CutPrefix(path, folder)
	return isBelow && (folder == "" || rest == "" || rest[0] == '/')
}
