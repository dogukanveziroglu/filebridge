package volume

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// view is the core of a volume.
type view struct {
	common *Common
	at     wire.Location
	shown  func(name string) string
	warn   func(text string)

	space struct {
		sync.Mutex
		known wire.Space
		asked time.Time // when the server was asked for that
		until time.Time // when somebody may ask again
		asks  *job
	}
}

// NewView is the core of a volume. shown says how this system writes a name of a listing. The tests of the fronts use it too.
func NewView(c *Common, at wire.Location, shown func(name string) string, warn func(text string)) View {
	return &view{common: c, at: at, shown: shown, warn: warn}
}

// Root implements View.
func (v *view) Root() Node { return Node{Kind: wire.Folder, File: fileOf("", wire.Folder, "")} }

// place returns where something in the volume is at the server.
func (v *view) place(path string) wire.Location {
	return wire.Location{Connection: v.at.Connection, Path: join(v.at.Path, path)}
}

// fileOf is Node.File. No path has a zero in it.
func fileOf(path string, kind wire.EntryKind, version string) string {
	return string(kind) + "\x00" + path + "\x00" + version
}

// Many programs that make packages give all files one fixed time, so that the same content is always the same package: 1 January 1970 and
// one second later (Nix), the first days that a ZIP file can have (30 November 1979 to 1 February 1980), and 26 October 1985 (npm).
var (
	firstTime = time.Date(1980, time.March, 1, 0, 0, 0, 0, time.UTC)
	npmTime   = time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)
)

// isFixed reports whether a time says nothing about when somebody has changed the file.
func isFixed(mtime time.Time) bool { return mtime.Before(firstTime) || mtime.Equal(npmTime) }

// isYoung reports whether a time is too new to prove that a file is the same: many servers know only full seconds, and somebody can save
// twice in one. Most lists over FTP have only minutes, and some only days, in the time of the server: if that is west of here, a file that
// was saved a moment ago seems to be hours old.
func isYoung(mtime, said time.Time) bool {
	const day = 24 * time.Hour
	step := 3 * time.Second
	switch {
	case mtime.Truncate(day).Equal(mtime):
		step = 2 * day
	case mtime.Truncate(time.Minute).Equal(mtime):
		step = day
	}
	return said.Sub(mtime) <= step
}

// The versions of files whose size is not in the list begin with one of these.
const (
	noSize   = "unknown " // nobody knows it yet
	wasWhole = "whole "   // it was found out by reading the file
)

func hasNoSize(version string) bool {
	return strings.HasPrefix(version, noSize) || strings.HasPrefix(version, wasWhole)
}

// IsUnmeasured reports whether nobody knows the size of a file yet. The first Open finds it out, and says changed. A front whose client reads no more than
// the size that it was told has to do that before anybody reads.
func (n Node) IsUnmeasured() bool {
	return n.Kind == wire.File && strings.HasPrefix(n.Version, noSize)
}

// IsOurs reports whether programs have saved this version here, and it is whole. If the server has it, it can be weak, because somebody else can save as many
// bytes in the same second. But it keeps the time that they know.
func (n Node) IsOurs() bool {
	return n.Kind == wire.File && strings.HasPrefix(n.Version, ours) && !strings.HasSuffix(n.Version, half)
}

// nodeOf turns what a server has said about something into a node. said is when it was asked. isWhole says that the list has no size for
// the file, and that this one was found out by reading it.
func nodeOf(path string, e wire.Entry, said time.Time, isWhole bool) Node {
	n := Node{Path: path, Kind: e.Kind, MTime: cmp.Or(e.MTime, e.Listed), Mode: fs.FileMode(e.Mode)}
	if e.Kind != wire.File {
		n.Kind = wire.Folder
		n.File = fileOf(path, n.Kind, "")
		return n
	}
	at := "-"
	if n.MTime != nil {
		at = fmt.Sprintf("%d.%d", n.MTime.Unix(), n.MTime.Nanosecond())
	}
	n.IsWeak = n.MTime == nil || isFixed(*n.MTime) || isYoung(*n.MTime, said)
	switch {
	case e.Size == nil:
		n.Version = noSize + at
	case isWhole:
		n.Size, n.Version = *e.Size, fmt.Sprintf("%s%d %s", wasWhole, *e.Size, at)
	default:
		n.Size, n.Version = *e.Size, fmt.Sprintf("%d %s", *e.Size, at)
	}
	n.File = fileOf(path, wire.File, n.Version)
	return n
}

// longestName is what the Linux kernel takes. After a longer one it ends the whole list with an error.
const longestName = 1024

// isUsable reports whether programs can have a name.
func isUsable(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= longestName && !strings.ContainsAny(name, "/\x00")
}

// isHidden reports whether something in a folder of the volume is not shown on purpose.
func isHidden(folder string, name string, kind wire.EntryKind) bool {
	switch {
	case kind != wire.File && kind != wire.Folder:
		return true // links and special files of this computer
	case names.IsTemporary(name), kind == wire.Folder && names.IsTrash(name):
		return true
	case folder != "":
		return false
	}
	// File managers would use them as a trash of their own, which the list of filebridge does not know.
	rest, isTrash := strings.CutPrefix(name, ".Trash")
	return isTrash && (rest == "" || rest[0] == '-' && len(rest) > 1 && strings.Trim(rest[1:], "0123456789") == "")
}

func missing(name string) error {
	return wire.Errorf(wire.CodePathNotFound, "%q does not exist", name)
}

const (
	spaceFor   = time.Minute     // how long the space is known
	spaceLimit = 2 * time.Second // how long a program waits for it
)

// Space implements View.
func (v *view) Space(ctx context.Context) wire.Space {
	c := v.common
	v.dropsOldSpace()
	c.mu.Lock()
	isRefused := c.refusal != nil
	c.mu.Unlock()
	v.space.Lock()
	j := v.space.asks
	if j == nil && !isRefused && time.Now().After(v.space.until) {
		is := newJob()
		j = &is
		v.space.asks = j
		go v.askForSpace(j)
	}
	known := v.space.known
	v.space.Unlock()
	if j == nil {
		return known
	}
	ctx, cancel := context.WithTimeout(ctx, spaceLimit)
	defer cancel()
	c.mu.Lock()
	refused := c.join(j)
	c.mu.Unlock()
	_ = c.wait(ctx, j, refused)
	v.dropsOldSpace() // the answer can have been on its way during the change
	v.space.Lock()
	defer v.space.Unlock()
	return v.space.known
}

// dropsOldSpace forgets what a server has said before the connection was changed, because it can lead to another one since. After an outage or
// a sleep it is the same server, and what it has said last is better than nothing: many programs take "unknown" for a lot of room.
func (v *view) dropsOldSpace() {
	c := v.common
	_, way := c.roomOf(v.at)
	v.space.Lock()
	defer v.space.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if v.space.asked.Before(way.changed) {
		v.space.known, v.space.asked, v.space.until = wire.Space{}, time.Time{}, time.Time{}
	}
}

func (v *view) askForSpace(j *job) {
	c, began := v.common, time.Now()
	r, _ := c.roomOf(v.at)
	p, err := c.enter(&r.lists, v.at, j)
	if err == nil {
		c.holds(j, p)
		err = c.asks(context.Background(), v.at, p, func(ctx context.Context) error {
			asked := time.Now()
			space, err := c.files.Space(ctx, v.at)
			if err == nil {
				v.space.Lock()
				defer v.space.Unlock()
				v.space.known, v.space.asked, v.space.until = space, asked, time.Now().Add(spaceFor) // also if nobody waits any more
			}
			return err
		})
	}
	isShut := err != nil && c.gates.Shut(v.at) != nil // then the server has not said it, and the user can open the gate at any moment
	v.space.Lock()
	v.space.asks = nil
	switch {
	case err == nil:
	case waits(err), isShut, err == errNobody:
		v.space.until = time.Now().Add(failedFor)
	default:
		v.space.known, v.space.asked, v.space.until = wire.Space{}, began, time.Now().Add(spaceFor) // it does not say it
	}
	v.space.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	p.ends()
	j.ends()
}
