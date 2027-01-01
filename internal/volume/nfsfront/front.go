package nfsfront

// This file, table.go and mounted.go are what the system has to do for a mount. What the client gets as answers is in handler.go and the other files.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Handler makes what answers for a view, and the path with which it lets the system in. If the handler is an io.Closer, it is closed when nobody asks it any
// more.
type Handler func(volume.View, volume.Mount) (nfs3.Handler, string)

// Server is one of nfs3 that answers with a handler.
type Server interface {
	Close()                 // ends all calls, and does not wait for them
	Ended() <-chan struct{} // closed when no call runs any more
}

// Parts are what a front is made of besides the system.
type Parts struct {
	Handler Handler
	Serve   func(net.Listener, nfs3.Handler, *slog.Logger) Server
	Guard   func() (*exec.Cmd, error) // the second process, see guard.go. Without it, nobody answers for an engine that is dead
}

// computer is what a front needs of macOS. Nothing here may ask a mount, but for users. Tests have one in memory.
type computer interface {
	problem() error
	// table returns what is mounted, in the order in which it has come. What somebody is just unmounting is not in it, also if that fails in the end.
	table() ([]line, error)
	// isCovered reports whether something is mounted on a folder, also while somebody is unmounting it.
	isCovered(folder *volume.Own) (bool, error)
	// mount ends soon after ctx. Something can have been mounted all the same then. The text is what the program has said.
	mount(ctx context.Context, from, at, options string) (said string, err error)
	unmount(at string, force bool) error // of the system, such as syscall.EBUSY
	// users are the programs of this user that use what is mounted at a place, and can wait for it.
	users(at string) []wire.Program
	// isWritten reports whether one of them has a file there open for writing.
	isWritten(at string) bool
	// hasOpen reports whether a program still has something open with a number. It asks no mount what that is.
	hasOpen(w writer) bool
	isAlive(pid int) bool         // a process of this user
	isMine(info fs.FileInfo) bool // a file or a folder of this user
	// watch begins to look at the table. wait returns soon after something was mounted or unmounted since, or after a while.
	watch() (wait func(most time.Duration), end func())
}

// front implements volume.Front.
type front struct {
	Parts
	log    *slog.Logger
	os     computer
	keeper *keeper // or nil

	// Tests change these.
	sockets   string        // the folder in which the folders of the sockets are
	limit     time.Duration // for a mount, an unmount and everything else that asks the system
	every     time.Duration // between two looks into the table of mounts, if nobody tells of a change
	busyLimit time.Duration // for whatever uses a folder that nobody can name
	busyPause time.Duration
	finishes  time.Duration // for programs that save while the folder is unmounted with force
	leaving   time.Duration // for a mount that somebody else is taking away at the moment
	stands    time.Duration // for an engine that says nothing to its guard
}

var _ volume.Limited = (*front)(nil)

// New returns the front of this system.
func New(logger *slog.Logger) volume.Front { return newFront(logger, usual, thisComputer()) }

var usual = Parts{
	Handler: NewHandler,
	Serve:   func(l net.Listener, h nfs3.Handler, log *slog.Logger) Server { return nfs3.Serve(l, h, log) },
	Guard:   guardCommand,
}

func newFront(logger *slog.Logger, parts Parts, os computer) *front {
	// By itself a mount takes a tenth of a second. But a Mac with much to do has needed more than 12 seconds for several of them at the same moment (tried).
	f := &front{Parts: parts, log: logger, os: os, sockets: socketsIn(), limit: 25 * time.Second, every: 5 * time.Second,
		busyLimit: time.Second, busyPause: 20 * time.Millisecond, finishes: 2 * time.Second, leaving: 5 * time.Second, stands: standsFor}
	if parts.Guard != nil {
		f.keeper = newKeeper(parts.Guard, logger)
	}
	return f
}

// Problem implements volume.Front.
func (f *front) Problem() error { return f.os.problem() }

// MayWrite implements volume.Limited.
func (f *front) MayWrite() error { return nil }

// ClosesFiles implements volume.Limited.
func (f *front) ClosesFiles() bool { return true }

// MakesFolders implements volume.Limited. Seconds after its engine was killed, macOS has taken a mount away, and "rsync --delete" ended with the code 0 and an
// empty copy where the folder below was one of the user (tried).
func (f *front) MakesFolders() bool { return true }

// options are what mount_nfs gets, with the socket of the server. An option that a system does not know is only a warning there (tried).
func options(socket string, isReadOnly bool) string {
	var all []string
	if isReadOnly { // the kernel refuses every change with "Read-only file system" and asks nobody
		all = append(all, "rdonly")
	}
	return strings.Join(append(all,
		// Nothing starts from there, as on Linux.
		"nosuid", "nodev", "noexec",
		// Everything at our socket, see socket.go. The manual does not name this, but the program and the kernel have it (tried).
		"vers=3", "proto=ticotsord", "port="+socket, "mountport="+socket,
		// One try with 8 seconds. By itself it takes two with 30, and a person waits for this.
		"retrycnt=0",
		// Without "soft" a program waits for ever for an engine that is dead (tried). Without "dumbtimer", the client goes by how fast the answers were: after many
		// fast ones, a slow server would be an error after half a second. "timeo" is in tenths of a second and has to be more than patience: a few calls that
		// have no answer by then shorten the time for all others (read: nfs_request_timer). An engine that stands still is an error after 28 to 46 seconds, and
		// one that has gone after 8 (tried). Then the client opens folders with what it remembers, and gets no list for them. So the mount has to go at once:
		// "deadtimeout" is a second. The kernel takes a "retrans" of 1 for none, and then it is 10 (tried).
		"soft", "intr", "dumbtimer", "timeo=240", "retrans=2", "deadtimeout=1",
		// "Ask again" is what the handler says while a server far away is slow. The system would count that as a mount that does not answer, show a window about
		// it, and take the mount away after deadtimeout (read, in the source of the client: nfs_down).
		"mutejukebox",
		// An unmount tells the server of it, and waits for 6 seconds if that says nothing. The table says the same.
		"nocallumnt",
		// Locks and quotas have servers of their own, which are not there. Locks work between the programs of this computer, and that is all there are.
		"locallocks", "noquota",
		// As on Linux: names and attributes count for a second, and a name that is missing not at all. By itself it is up to a minute.
		"actimeo=1", "nonegnamecache",
		// 128 KiB at once, as on Linux, and at most eight of them in advance: a stream has 1 MiB in store, and whoever asks beyond that gets "ask again".
		"rsize=131072", "wsize=131072", "readahead=8",
		// With 8 KiB, which it takes by itself, a large folder is hundreds of calls.
		"dsize=65536",
	), ",")
	// No "nobrowse": people look for the disk in Finder. No "nfc": the handler has to see what a program has asked for, because a server can have both forms.
}

// inTime runs something that can hang in the system. After some time it is left to itself, and late gets the result, if somebody wants it.
func inTime[T any](limit time.Duration, run func() T, late func(T)) (result T, ok bool) {
	ends := make(chan T, 1)
	go func() { ends <- run() }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case result = <-ends:
		return result, true
	case <-timer.C:
		if late != nil {
			go func() { late(<-ends) }()
		}
		return result, false
	}
}

// Mount implements volume.Front.
func (f *front) Mount(v volume.View, m volume.Mount) (volume.Mounted, error) {
	if err := f.Problem(); err != nil {
		return nil, err
	}
	type result struct {
		*macMount
		error
	}
	// All that waits in there has a limit of its own. But a disk with the place can be silent, and nobody can end a mount_nfs that waits for the system.
	most := f.leaving + 3*f.limit
	if f.keeper != nil {
		most += f.keeper.within
	}
	pending := &lateMount{place: m.Place, ready: make(chan struct{}), gone: make(chan struct{}), ended: make(chan struct{})}
	r, ok := inTime(most, func() result {
		now, err := f.mount(v, m)
		return result{now, err}
	}, func(late result) {
		defer pending.finish(late.macMount)
		if late.error != nil {
			return
		}
		if err := late.Unmount(true); err != nil {
			f.log.Error("a mount that has come too late stays", "volume", m.Volume, "error", err)
		}
	})
	if !ok {
		return pending, wire.Errorf(wire.CodeRemoteTimeout, "macOS has not finished mounting %s within %s. It may still be mounted.", m.Place, most)
	}
	if r.macMount == nil {
		return nil, r.error
	}
	return r.macMount, r.error
}

func (f *front) mount(v volume.View, m volume.Mount) (*macMount, error) {
	// It is opened before anything is mounted there, because the path leads to the volume afterwards.
	below, err := volume.OpenOwn(m.Place)
	if err != nil {
		return nil, wire.Errorf(wire.CodeBadRequest, "The folder %s cannot be opened: %s", m.Place, textOf(err))
	}
	// The core has looked too, and somebody can have put another one there since.
	if info, err := below.Stat(); err != nil || !m.IsOurs || info.Mode().Perm() != volume.Closed {
		below.Close()
		return nil, wire.Errorf(wire.CodeBadRequest, "The folder %s is not the one that filebridge has made. Try again.", m.Place)
	}
	f.sweeps()
	at, err := listen(f.sockets)
	if err != nil {
		below.Close()
		return nil, wire.Errorf(wire.CodeMountUnavailable, "This Mac cannot show a server at %s, because filebridge can make no socket for it: %w", m.Place, err)
	}
	handler, path := f.Handler(v, m)
	if h, ok := handler.(interface{ logsTo(log *slog.Logger) }); ok {
		h.logsTo(f.log)
	}
	now := &macMount{front: f, volume: m.Volume, from: "<" + at.path + ">:" + path, below: below, handler: handler, server: f.Serve(at, handler, f.log),
		gone: make(chan struct{}), ended: make(chan struct{})}
	if w, ok := handler.(writing); ok {
		w.isMounted(func() bool {
			l, _, err := now.line()
			return (l != nil || err != nil) && !f.isTaken(now.from)
		})
	}
	_, isWritable := v.(volume.Writable)
	if w, canTell := handler.(writing); canTell && isWritable && f.keeper != nil { // before any program can write there
		if err := f.keeper.keeps(now.from, at); err != nil {
			now.leaves()
			if err == errLate { // as in notMounted: at a sign-in, every program is late
				return nil, wire.Errorf(wire.CodeRemoteTimeout, "Programs could not hear of it if filebridge crashed while they save, because a second process has not started within %s. This Mac can have too much to do at the moment. Try it again.", f.keeper.within)
			}
			return nil, wire.Errorf(wire.CodeMountUnavailable, "Programs could not hear of it if filebridge crashed while they save, because a second process does not start: %w", err)
		}
		w.isWatched(watching{f.keeper, now.from})
	}
	// Whoever looks into it meanwhile gets an error, and does not take it for an empty one.
	if err := below.Chmod(volume.ToMount); err != nil {
		now.leaves()
		return nil, wire.Errorf(wire.CodeBadRequest, "The folder %s cannot be changed: %w", m.Place, err)
	}
	now.last.Store(&[]string{m.Place})
	wait, end := f.os.watch() // before anybody can unmount it
	undo := func(code wire.Code, reason string) error {
		// The system can have mounted it even if mount_nfs says otherwise. Keep serving until it has really gone.
		if number, err := now.unmount(true); err != nil {
			now.number = number
			go now.wait(wait, end)
			return wire.Errorf(code, "%s may still be mounted. %s", m.Place, join(reason, textOf(err)))
		}
		end()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), f.limit)
	defer cancel()
	said, err := f.os.mount(ctx, now.from, m.Place, options(at.path, !isWritable))
	// The mount of a dead engine can have left the table, and the system is not done with it yet (tried).
	for err != nil && strings.HasSuffix(strings.TrimSpace(said), "Resource busy") && ctx.Err() == nil && !f.isTakenByOthers(m.Place) {
		select {
		case <-time.After(f.busyPause * 10):
		case <-ctx.Done():
		}
		said, err = f.os.mount(ctx, now.from, m.Place, options(at.path, !isWritable))
	}
	if err := below.Chmod(volume.Closed); err != nil { // before anybody can unmount it, and also if nothing is mounted
		f.log.Error("the folder of a volume is not closed", "volume", m.Volume, "error", err)
	}
	if err != nil {
		code := wire.CodeMountUnavailable
		if ctx.Err() != nil {
			code = wire.CodeRemoteTimeout
		}
		reason := cmp.Or(strings.TrimSpace(said), err.Error())
		if left := undo(code, reason); left != nil {
			return now, left
		}
		if code == wire.CodeRemoteTimeout {
			return nil, notMounted(m.Place, f.limit)
		}
		return nil, wire.Errorf(code, "%s", whyNot(m.Place, reason))
	}
	if said != "" { // such as an option that this system does not know
		f.log.Info("mount_nfs has said something", "volume", m.Volume, "text", said)
	}
	e, _, err := now.settled()
	if err == nil && e == nil {
		err = errors.New("it is not in the table of mounts")
	}
	if err != nil {
		code := wire.CodeMountUnavailable
		if wire.CodeOf(err) == wire.CodeRemoteTimeout {
			code = wire.CodeRemoteTimeout
		}
		if left := undo(code, ""); left != nil {
			return now, left
		}
		return nil, wire.Errorf(code, "%s has gone right after it was mounted. %s", m.Place, textOf(err))
	}
	now.number = e.number
	go now.wait(wait, end)
	return now, nil
}

// notMounted is for a system that takes too long. The core tries it again by itself for a volume that has to come back.
func notMounted(place string, after time.Duration) error {
	return wire.Errorf(wire.CodeRemoteTimeout, "macOS has not mounted anything at %s within %s. This Mac can have too much to do at the moment. Try it again.", place, after)
}

// isTaken reports whether the guard answers for a mount in place of this engine.
func (f *front) isTaken(from string) bool {
	return f.keeper != nil && watching{f.keeper, from}.isTaken()
}

// isTakenByOthers reports whether the table has something at a place that does not go by itself, or nobody can say it. A mount of this engine is one that has come
// too late, see Mount.
func (f *front) isTakenByOthers(place string) bool {
	all, err := f.os.table()
	return err != nil || slices.ContainsFunc(all, func(l line) bool { return volume.SamePlace(l.at, place) && !(l.isOurs && l.pid == os.Getpid()) })
}

// whyNot says why nothing could be mounted. mount_nfs says it like this: "mount_nfs: can't mount / from <> onto /Volumes/a: Operation not permitted".
func whyNot(place, said string) string {
	said = strings.TrimSpace(said)
	text := strings.TrimPrefix(said[strings.LastIndexByte(said, '\n')+1:], "mount_nfs: ") // warnings come first
	reason := text[strings.LastIndex(text, ": ")+1:]
	switch reason = strings.TrimSpace(reason); reason {
	case "Operation not permitted":
		return fmt.Sprintf("macOS does not let you mount anything at %s. Choose a folder in your home folder", place)
	case "Resource busy":
		return fmt.Sprintf("Something else is mounted at %s already, or is just being mounted there", place)
	case "Operation timed out", "Connection refused", "No route to host", "Network is unreachable", "RPC prog. not avail":
		return fmt.Sprintf("macOS cannot reach filebridge on this Mac, so it shows nothing at %s: %s", place, reason)
	}
	return fmt.Sprintf("macOS does not mount anything at %s: %s", place, text)
}

// textOf is what an error says to people. The code in front of some is for programs.
func textOf(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return e.Message
	}
	return err.Error()
}

func join(texts ...string) string {
	var all []string
	for _, text := range texts {
		if text != "" {
			all = append(all, text)
		}
	}
	return strings.Join(all, "; ")
}

// CleanUp implements volume.Front. A mount whose engine is dead is never asked for anything: whoever does that waits for up to 20 seconds.
func (f *front) CleanUp(place string, number uint32) error {
	all, err := f.os.table()
	if err != nil {
		return wire.Errorf(wire.CodeInternal, "Nobody can say what is mounted on this Mac: %w", err)
	}
	var isUsed error
	for i := len(all) - 1; i >= 0; i-- { // the one on top first
		e := all[i]
		if !e.isOurs || !volume.SamePlace(e.at, place) && (number == 0 || e.number != number) {
			continue
		}
		if f.isServed(e) {
			isUsed = wire.Errorf(wire.CodeInUse, "Another engine of filebridge shows a server at %s", e.at)
			continue // the dead one can be elsewhere
		}
		if f.passes(e) {
			continue
		}
		if err := f.away(e.from); err != nil {
			return wire.Errorf(wire.CodeInternal, "%s", textOf(err))
		}
		removeSocket(e.socket)
	}
	return isUsed
}

// isServed reports whether an engine is still at work for a mount. Only its process and its socket are asked.
func (f *front) isServed(e line) bool { return f.os.isAlive(e.pid) && isHeard(e.socket) }

// away takes away what comes from one source, if the table has it. It is an error if that stays, or if nobody can say it.
func (f *front) away(from string) error {
	all, err := f.os.table()
	if err != nil {
		return err
	}
	i := indexOf(all, from)
	if i < 0 {
		return nil
	}
	at := all[i].at
	if on := coveredAt(all, i, at); on != "" {
		return errCovered(on)
	}
	for end := time.Now().Add(f.leaving); ; time.Sleep(f.busyPause) {
		err, ok := inTime(f.limit, func() error { return f.os.unmount(at, true) }, nil)
		if !ok {
			err = fmt.Errorf("macOS has not answered for %s", f.limit)
		}
		if err == nil {
			return nil
		}
		// Somebody else can have been faster, such as the system itself. Without the table, nobody knows it.
		if all, unknown := f.os.table(); unknown == nil && indexOf(all, from) < 0 {
			return nil
		}
		// While the system takes a dead mount away, there is nothing at its path any more, but the table still has it (tried).
		if !errors.Is(err, syscall.EINVAL) || time.Now().After(end) {
			return fmt.Errorf("%s cannot be unmounted: %w", at, err)
		}
	}
}

func errCovered(on string) error {
	return wire.Errorf(wire.CodeInUse, "Something else is mounted on top of %s. Unmount that first", on)
}

// Abort implements volume.Front. On macOS, KILL also ends a thread that waits for a mount, so hardly anybody ever needs it.
func (f *front) Abort(numbers []uint32) {
	all, err := f.os.table()
	if err != nil {
		f.log.Warn("the folder of an engine that cannot end has stayed", "error", err)
		return
	}
	for _, e := range all {
		for _, number := range numbers {
			if !e.isOurs || e.number != number || e.pid == os.Getpid() {
				continue
			}
			if err := f.away(e.from); err != nil {
				f.log.Warn("the folder of an engine that cannot end has stayed", "error", err)
			}
		}
	}
}

// writing is a handler for a volume in which programs can write.
type writing interface {
	// halts makes whoever begins something new wait, until goesOn. It is false if programs can only read there. refuses is for an unmount that waits for the
	// handler: nobody waits any more, and all get an error.
	halts() bool
	refuses()
	goesOn()
	// isWritten is true for a moment after each step of a program that writes, because the system shows an open file late.
	isWritten() bool
	// settles is for right before an unmount with force: the system says of what is still written there whether a program has it open, and afterwards
	// nobody can say it. closes is for right before one without force, and false if that has not worked: if the mount goes, all files were closed.
	settles()
	closes(is bool)
	// isWatched names somebody who hears of all files that programs write.
	isWatched(by watcher)
	// isMounted names somebody who can say whether the system still has the mount.
	isMounted(isThere func() bool)
}

// closeHandler ends what a handler keeps for the next one who asks, such as an open file.
func closeHandler(h nfs3.Handler) {
	if c, ok := h.(io.Closer); ok {
		_ = c.Close()
	}
}
