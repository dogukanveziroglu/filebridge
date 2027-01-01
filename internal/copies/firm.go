package copies

import (
	"cmp"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file says when the content that somebody has read is certainly that of a version, see docs/design/offline.md, section 3. A server says only the
// size and the time of a file, and two saves within one second can have both in common.

// Sight is one answer of a server about a file. The times are those of time.Now in this process: the clock on the wall can be turned.
type Sight struct {
	Entry wire.Entry
	// Asked is right before the request was sent, and Answered right after the answer was here. What the answer says was so in between.
	Asked, Answered time.Time
}

// Read says from when to when the content of a file was read: from before the request for the first byte was sent until the last one was here.
type Read struct{ From, To time.Time }

// How long a version has to be known before somebody reads it. A later save has another time then, because the clock of the server has gone on by more
// than what its times leave out. FAT knows only every second second. An FTP server that says only the day can be in another time zone.
const (
	afterSeconds = 2 * time.Second
	afterMinutes = time.Minute
	afterDays    = 2 * 24 * time.Hour
)

// IsFirm reports whether nobody can have saved another content that looks like the same version, before, while or after this one was read. first is the
// first time that somebody has seen this version since the engine has started, and last is after the last byte. It needs a stamp of the
// server that covers the whole read, or a time that was old enough. That somebody puts the time of a file back is the accepted risk of every version.
func IsFirm(first Sight, read Read, last Sight) bool {
	if !isClock(first.Answered) || !isClock(read.From) || !isClock(read.To) || !isClock(last.Asked) {
		return false
	}
	if first.Answered.After(read.From) || read.From.After(read.To) || read.To.After(last.Asked) || !isSameVersion(first.Entry, last.Entry) {
		return false
	}
	if isSaid(first.Entry.Stamp, last.Entry.Stamp) || isSaid(first.Entry.Hash, last.Entry.Hash) {
		return true
	}
	age, isKnown := restOf(first.Entry, last.Entry)
	return isKnown && read.From.Sub(first.Answered) >= age
}

// isClock reports whether a time has the clock of this process in it, which nobody can turn.
func isClock(at time.Time) bool { return at != at.Round(0) }

func isSaid(one, other string) bool { return one != "" && one == other }

// restOf returns how long the version has to be known. It is not known if the two sights have no time in common that says anything. Both have to be of the
// same kind: a list of FTP has the minute, and only whoever asks for the file gets the second.
func restOf(one, other wire.Entry) (age time.Duration, isKnown bool) {
	for _, at := range [][2]*time.Time{{one.MTime, other.MTime}, {one.Listed, other.Listed}} {
		if at[0] == nil || at[1] == nil {
			continue
		}
		switch {
		case SaysNothing(*at[0]):
			return 0, false
		case at[0].Truncate(24 * time.Hour).Equal(*at[0]):
			return afterDays, true
		case at[0].Truncate(time.Minute).Equal(*at[0]):
			return afterMinutes, true
		}
		return afterSeconds, true
	}
	return 0, false
}

// Programs that make packages give all files one fixed time, see isFixed in internal/volume.
var (
	firstTime = time.Date(1980, time.March, 1, 0, 0, 0, 0, time.UTC)
	npmTime   = time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)
)

// SaysNothing reports whether a time says nothing about when somebody has changed the file.
func SaysNothing(at time.Time) bool { return at.Before(firstTime) || at.Equal(npmTime) }

// isSameVersion reports whether two sights of a file can be the same version: nothing that both of them say differs.
func isSameVersion(a, b wire.Entry) bool {
	return a.Kind == wire.File && b.Kind == wire.File && a.Size != nil && b.Size != nil && *a.Size == *b.Size &&
		(a.MTime == nil || b.MTime == nil || a.MTime.Equal(*b.MTime)) && (a.Listed == nil || b.Listed == nil || a.Listed.Equal(*b.Listed)) && hasNoOtherContent(a, b)
}

// hasNoOtherContent reports whether the stamps and the hashes of two entries allow that they are one version. Two kinds of hash cannot be compared.
func hasNoOtherContent(a, b wire.Entry) bool {
	kind := func(text string) string { return text[:max(strings.Index(text, ":"), 0)] }
	canBe := func(a, b string) bool { return a == "" || b == "" || a == b || kind(a) != kind(b) }
	return canBe(a.Stamp, b.Stamp) && canBe(a.Hash, b.Hash)
}

// Matches reports whether a line of a list that has just come shows the version of this copy. If it does not say enough for that, the answer is no.
func (c Copy) Matches(line wire.Entry) bool {
	was := c.Listed
	isSame := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	if was.Name != line.Name || line.Kind != wire.File || (was.Size == nil) != (line.Size == nil) || was.Size != nil && *was.Size != *line.Size ||
		!isSame(was.MTime, line.MTime) || !isSame(was.Listed, line.Listed) || !hasNoOtherContent(was, line) || !hasNoOtherContent(c.Now, line) {
		return false
	}
	at := cmp.Or(was.MTime, was.Listed)
	if at != nil && !SaysNothing(*at) {
		return true
	}
	// Then only what the server says about the content tells two versions apart.
	for _, e := range []wire.Entry{was, c.Now} {
		if isSaid(e.Stamp, line.Stamp) || isSaid(e.Hash, line.Hash) {
			return true
		}
	}
	return false
}
