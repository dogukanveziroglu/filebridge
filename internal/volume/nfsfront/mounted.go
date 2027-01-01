package nfsfront

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// macMount is a view that the system shows. It implements volume.Mounted.
type macMount struct {
	front   *front
	volume  string
	from    string // by which the table knows it
	number  uint32
	handler nfs3.Handler
	server  Server
	last    atomic.Pointer[[]string] // the places when somebody could last say them

	// below is the folder on the disk of this computer. It stays open, because it goes along when a folder above it gets another name. The table goes on
	// saying the old one then.
	below *volume.Own

	leave       sync.Once
	gone, ended chan struct{}
}

var _ volume.Mounted = (*macMount)(nil)

// A command can outlive even the outer deadline. Reserve the place until the command and its rollback have ended.
// If the rollback fails, the service can unmount what is left. No caller waits for the command.
type lateMount struct {
	place              string
	ready, gone, ended chan struct{}
	now                *macMount // after ready, nil if the command left nothing
}

func (m *lateMount) finish(now *macMount) {
	m.now = now
	close(m.ready)
	if now != nil {
		<-now.Gone()
	}
	close(m.gone)
	if now != nil {
		<-now.Ended()
	}
	close(m.ended)
}

func (m *lateMount) Places() []string {
	select {
	case <-m.ready:
		if m.now == nil {
			return nil
		}
		return m.now.Places()
	default:
		return []string{m.place}
	}
}

func (m *lateMount) Unmount(force bool) error {
	select {
	case <-m.ready:
		if m.now == nil {
			return nil
		}
		return m.now.Unmount(force)
	default:
		return wire.Errorf(wire.CodeRemoteTimeout, "macOS has not finished mounting %s yet.", m.place)
	}
}

func (m *lateMount) Number() uint32         { return 0 } // unknown when the service records it
func (m *lateMount) Gone() <-chan struct{}  { return m.gone }
func (m *lateMount) Ended() <-chan struct{} { return m.ended }

// line returns what the table says of the mount, and nil if it does not have it. That does not say yet that it has gone, see isGone. all is the whole table.
func (m *macMount) line() (l *line, all []line, err error) {
	select {
	case <-m.gone:
		return nil, nil, nil
	default:
	}
	if all, err = m.front.os.table(); err != nil {
		return nil, nil, wire.Errorf(wire.CodeInternal, "Nobody can say what is mounted on this Mac: %w", err)
	}
	if i := indexOf(all, m.from); i >= 0 {
		return &all[i], all, nil
	}
	return nil, all, nil
}

// isGone reports whether a mount that a table does not have has really gone. The table is without it from the moment on in which somebody begins to unmount it,
// and has it again if a program is in the way (read: dounmount, mount_iterdrain, getfsstat). If the server went in that time, the folder would be dead although
// the system still has the mount, and everybody would wait who looks at the place. Once, the next mount there said that the disk does not answer.
func (m *macMount) isGone(all []line) bool {
	select {
	case <-m.gone:
		return true
	default:
	}
	covered, err := m.front.os.isCovered(m.below)
	if err != nil {
		// That says nothing about the mount, unless the folder below it is gone too: somebody has deleted it right after the unmount (ENOENT), or its disk is away
		// (EBADF). Nothing can be mounted there then, and the same question would fail for ever (read: hfs_vnop_getattr, dead_vnops.c).
		// fs.ErrClosed: this front has just let go of the folder, which it does only after the mount.
		return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EBADF) || errors.Is(err, fs.ErrClosed)
	}
	if !covered {
		return true
	}
	// Another mount there covers the folder. Its last name can belong to a different folder by now.
	at, err := m.below.Where()
	return err == nil && slices.ContainsFunc(all, func(l line) bool { return volume.SamePlace(l.at, at) })
}

// settled is line for whoever has to know for certain whether the mount is there. It waits while somebody else is unmounting it.
func (m *macMount) settled() (l *line, all []line, err error) {
	for end := time.Now().Add(m.front.limit); ; time.Sleep(m.front.busyPause) {
		if l, all, err = m.line(); err != nil || l != nil || m.isGone(all) {
			return l, all, err
		}
		if time.Now().After(end) {
			return nil, nil, wire.Errorf(wire.CodeRemoteTimeout, "macOS has begun to unmount %s, and has not ended after %s", (*m.last.Load())[0], m.front.limit)
		}
	}
}

// at is where the mount is at the moment.
func (m *macMount) at(l *line) string {
	if where, err := m.below.Where(); err == nil && !volume.SamePlace(where, l.at) {
		return where
	}
	return l.at
}

// Places implements volume.Mounted. macOS cannot show one mount at two places. If nobody can say where it is, it is still where it was: otherwise the volume
// would count as unmounted.
func (m *macMount) Places() []string {
	l, all, err := m.line()
	if err != nil {
		m.front.log.Error("nobody can say where a volume is", "volume", m.volume, "error", err)
		return slices.Clone(*m.last.Load())
	}
	switch {
	case l != nil:
	case m.isGone(all):
		return nil
	default:
		return slices.Clone(*m.last.Load())
	}
	places := []string{m.at(l)}
	m.last.Store(&places)
	return slices.Clone(places)
}

// Unmount implements volume.Mounted.
func (m *macMount) Unmount(force bool) error {
	_, err := m.unmount(force)
	return err
}

// unmount also returns the number seen during a rollback, before the mount was recorded.
func (m *macMount) unmount(force bool) (number uint32, err error) {
	for range 3 { // somebody can give a folder above it another name in between
		l, all, unknown := m.settled()
		if unknown != nil {
			return number, unknown
		}
		if l == nil {
			m.leaves()
			return 0, nil
		}
		number = l.number
		at := m.at(l)
		if on := coveredAt(all, indexOf(all, m.from), at); on != "" {
			return number, errCovered(on)
		}
		if err = m.front.unmount(at, force); err == nil {
			m.leaves()
			return 0, nil
		}
		if wire.CodeOf(err) == wire.CodeInUse {
			return number, err
		}
		err = wire.Errorf(wire.CodeInternal, "%s cannot be unmounted: %w", at, err)
	}
	return number, err
}

// unmount unmounts one place. The error is in_use if something uses it. That can be over before somebody looks what it was: the system looks into each new
// disk for a moment. So if nobody can say what it is, this tries it again for a while, and once more after each look: beside the folder of an engine that was
// killed, a look takes seconds.
func (f *front) unmount(at string, force bool) error {
	for end := time.Now().Add(f.busyLimit); ; time.Sleep(f.busyPause) {
		err, ok := inTime(f.limit, func() error { return f.os.unmount(at, force) }, nil)
		if !ok {
			return fmt.Errorf("macOS has not answered for %s", f.limit)
		}
		if force || !errors.Is(err, syscall.EBUSY) {
			return err
		}
		isLast := !time.Now().Before(end)
		programs, _ := inTime(f.limit, func() []wire.Program { return f.os.users(at) }, nil)
		if len(programs) > 0 || isLast {
			return inUse(programs)
		}
	}
}

// wait looks after a mount until the table does not have it any more, whoever has done that: "umount", "Eject" in Finder, or the system itself.
func (m *macMount) wait(next func(time.Duration), end func()) {
	defer end()
	for {
		// The first look comes before the first wait: it can have gone before somebody was here.
		if l, all, err := m.line(); err == nil && l == nil && m.isGone(all) {
			m.leaves()
			return
		}
		next(m.front.every)
	}
}

// leaves is for a mount that is not in the table any more, or has never come. The server goes only now: as long as the system has the mount, everybody who
// touches it would wait.
func (m *macMount) leaves() {
	m.leave.Do(func() {
		close(m.gone)
		m.server.Close()
		m.below.Close()
		go func() {
			<-m.server.Ended()
			closeHandler(m.handler)
			close(m.ended)
		}()
	})
}

// Gone implements volume.Mounted.
func (m *macMount) Gone() <-chan struct{} { return m.gone }

// Number implements volume.Mounted.
func (m *macMount) Number() uint32 { return m.number }

// Ended implements volume.Mounted. An unmount with force also ends what programs have open there, so it comes soon after Gone.
func (m *macMount) Ended() <-chan struct{} { return m.ended }

func inUse(programs []wire.Program) error {
	if len(programs) == 0 {
		return wire.Errorf(wire.CodeInUse, "Something uses this folder, and nobody can say what. Close the windows and the programs that have shown it")
	}
	const most = 3 // in the text
	var names []string
	for _, p := range programs[:min(most, len(programs))] {
		names = append(names, fmt.Sprintf("%s (%d)", p.Name, p.PID))
	}
	text := strings.Join(names, ", ")
	if more := len(programs) - most; more > 0 {
		text = fmt.Sprintf("%s and %d more", text, more)
	}
	e := wire.Errorf(wire.CodeInUse, "These programs use this folder: %s", text)
	if len(programs) == 1 {
		e = wire.Errorf(wire.CodeInUse, "%s uses this folder", text)
	}
	e.Details = &wire.Details{Programs: programs}
	return e
}
