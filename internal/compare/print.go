// Package compare has the rules by which two folders are compared and made the same: what a list proves, whether a file is still the one of the
// last run, what happens with each entry, and when a person has to look first. See docs/design/sync.md. Nothing in it asks a server or a disk.
package compare

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Moment is a time as the database has it: a text with seconds and nanoseconds, as packTime of the queue makes it. The JSON of time.Time
// refuses every year above 9999.
type Moment struct{ time.Time }

// MarshalJSON implements json.Marshaler.
func (m Moment) MarshalJSON() ([]byte, error) {
	return fmt.Appendf(nil, `"%d %d"`, m.Unix(), m.Nanosecond()), nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (m *Moment) UnmarshalJSON(b []byte) error {
	var text string
	if err := json.Unmarshal(b, &text); err != nil {
		return err
	}
	seconds, nanoseconds, _ := strings.Cut(text, " ")
	s, err1 := strconv.ParseInt(seconds, 10, 64)
	ns, err2 := strconv.ParseInt(nanoseconds, 10, 64)
	m.Time = time.Unix(s, ns).UTC()
	return errors.Join(err1, err2)
}

// Saved is a wire.Entry as the database has it, in every column that holds one as JSON. The JSON of wire.Entry is for clients: it has no
// stamp and no hash, and changes a name that is not UTF-8. Listed and Mode are not in it, because nothing here compares them.
type Saved struct {
	Kind  wire.EntryKind `json:"k"`
	Path  []byte         `json:"p"`
	Size  *int64         `json:"s,omitempty"`
	Time  *Moment        `json:"t,omitempty"`
	Stamp string         `json:"e,omitempty"`
	Hash  string         `json:"h,omitempty"`
}

// Save makes the Saved of an entry.
func Save(e wire.Entry) *Saved {
	s := &Saved{Kind: e.Kind, Path: []byte(e.Path), Size: e.Size, Stamp: e.Stamp, Hash: e.Hash}
	if e.MTime != nil {
		s.Time = &Moment{*e.MTime}
	}
	return s
}

// Entry is the opposite of Save.
func (s Saved) Entry() wire.Entry {
	path := string(s.Path)
	e := wire.Entry{Name: path[strings.LastIndex(path, "/")+1:], Path: path, Kind: s.Kind, Size: s.Size, Stamp: s.Stamp, Hash: s.Hash}
	if s.Time != nil {
		e.MTime = &s.Time.Time
	}
	if !utf8.ValidString(path) {
		e.PathB64 = base64.RawURLEncoding.EncodeToString(s.Path)
	}
	return e
}

func (s Saved) print() Print { return Print{Size: s.Size, Time: s.Time, Stamp: s.Stamp} }

// Print is what a side shows of a file. What it does not show is missing, and says nothing.
type Print struct {
	Size  *int64  `json:"s,omitempty"`
	Time  *Moment `json:"t,omitempty"`
	Stamp string  `json:"e,omitempty"` // wire.Entry.Stamp
	// Rough is for a print from the receipt of a copy, of the target or of the source as it was read: a list may show the same time less exactly.
	Rough bool `json:"r,omitempty"`
}

// Answer says whether two files are the same.
type Answer int

// The answers.
const (
	Unclear Answer = iota
	Same
	Differs
)

func sameIf(is bool) Answer {
	if is {
		return Same
	}
	return Differs
}

// sizes is Unclear if one of the two is missing. Two sizes that are equal prove nothing by themselves.
func sizes(a, b *int64) Answer {
	if a == nil || b == nil {
		return Unclear
	}
	return sameIf(*a == *b)
}

// Again compares what one side shows now with what it has shown at the last run. shift is that of its clock since then. No step of a clock and no
// time of an upload matters here, because the side is only compared with itself.
func Again(then, now Print, shift time.Duration) Answer {
	size := sizes(then.Size, now.Size)
	switch {
	case size == Differs:
		return Differs
	case then.Stamp != "" && now.Stamp != "":
		return sameIf(then.Stamp == now.Stamp)
	case then.Time != nil && now.Time != nil:
		at := now.Time.Add(-shift)
		return sameIf(at.Equal(then.Time.Time) || then.Rough && at.Equal(then.Time.Truncate(lastDigit(at))))
	}
	return size
}

// lastDigit returns how much the last digit of a time counts that is not zero: a second, a tenth of one, and so on.
func lastDigit(t time.Time) time.Duration {
	digit := time.Second
	for time.Duration(t.Nanosecond())%digit != 0 {
		digit /= 10
	}
	return digit
}

// Between compares the files of the two sides. A hash is "" or "<type>:<hash>".
func Between(a, b Print, hashA, hashB string, t Times) Answer {
	switch size := sizes(a.Size, b.Size); {
	case size == Differs:
		return Differs
	case size == Same && *a.Size == 0:
		return Same // there is nothing in which they could differ
	}
	if answer := hashes(hashA, hashB); answer != Unclear {
		return answer
	}
	if t.Kept && a.Time != nil && b.Time != nil {
		return sameIf(t.areEqual(*a.Time, *b.Time))
	}
	return Unclear
}

func hashes(a, b string) Answer {
	typeA, a, _ := strings.Cut(a, ":")
	typeB, b, _ := strings.Cut(b, ":")
	if a == "" || b == "" || typeA != typeB {
		return Unclear
	}
	return sameIf(a == b)
}
