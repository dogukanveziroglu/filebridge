package fusefront

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// largest is how much the kernel asks for at once.
const largest = 128 << 10

// mounted is a view that go-fuse serves.
type mounted struct {
	front  *front
	tree   *tree
	root   *inode
	number uint32
	server *fuse.Server
	last   atomic.Pointer[[]string] // the places that the table had when it could last be read

	device      device
	forgets     sync.Mutex // see forget
	leave       sync.Once  // for gone
	gone, ended chan struct{}
	// isUnmounted says that the table does not have it any more, so somebody has unmounted it, see isAway. A mount whose connection was cut stays
	// there until somebody takes it away. That can be us, and afterwards nobody could tell the two apart, so the first answer counts.
	isUnmounted func() bool
}

var _ volume.Mounted = (*mounted)(nil)

// Mount implements volume.Front.
func (f *front) Mount(v volume.View, m volume.Mount) (volume.Mounted, error) {
	if err := f.Problem(); err != nil {
		return nil, err
	}
	type result struct {
		*mounted
		error
	}
	r, ok := within(f.limit, func() result {
		now, err := f.mount(v, m)
		return result{now, err}
	}, func(late result) {
		if late.error != nil {
			return
		}
		if err := late.Unmount(true); err != nil {
			f.log.Error("a mount that has come too late stays", "volume", m.Volume, "error", err)
		}
	})
	if !ok {
		return nil, wire.Errorf(wire.CodeMountUnavailable, "%s has not answered for %s", m.Place, f.limit)
	}
	if r.error != nil {
		return nil, r.error
	}
	return r.mounted, nil
}

func (f *front) mount(v volume.View, m volume.Mount) (_ *mounted, err error) {
	if m.IsOurs {
		// It is opened before anything is mounted there, because the path leads to the volume afterwards.
		below, done, err := volume.OpenOwn(m.Place)
		if err != nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "The folder %s cannot be opened: %s", m.Place, textOf(err))
		}
		defer done()
		// fusermount3 goes into the folder and asks for the right to write. Without the right to read, nobody can take it for an empty one
		// meanwhile.
		if err := os.Chmod(below, volume.ToMount); err != nil {
			return nil, wire.Errorf(wire.CodeBadRequest, "The folder %s cannot be changed: %w", m.Place, err)
		}
		defer os.Chmod(below, volume.Closed)
	}
	tree := newTree(v, m.Volume)
	tree.log = f.log
	how := "ro,default_permissions"
	if tree.writing != nil {
		// Folders belong to nobody. If the kernel went by that, tar, cp and rsync would fail, because they set the time of each folder.
		how = "rw"
	}
	file, err := f.open(m, how)
	if err != nil {
		return nil, err
	}
	now := &mounted{front: f, tree: tree, gone: make(chan struct{}), ended: make(chan struct{})}
	now.root = now.tree.inode(v.Root())
	now.isUnmounted = sync.OnceValue(now.isAway)
	all, err := find(func(e entry) bool { return e.at == m.Place })
	if len(all) > 0 {
		now.number = all[len(all)-1].number
		now.last.Store(&[]string{m.Place})
	}
	if err == nil && now.number == 0 {
		err = errors.New("it is not in the table of mounts")
	}
	if err == nil {
		err = now.device.keep(file)
	}
	if err != nil {
		unix.Close(file)
		return nil, wire.Errorf(wire.CodeMountUnavailable, "%s has gone right after it was mounted: %s", m.Place, textOf(err, f.away(m.Place)))
	}
	now.server, err = serve(fmt.Sprintf("/dev/fd/%d", file), now.tree, now.root, &fs.Options{
		RootStableAttr: &fs.StableAttr{Ino: 1},
		MountOptions: fuse.MountOptions{
			// Reads of one file come one after the other then. And only for such reads the kernel tells of a signal.
			SyncRead: true,
			// If a list had attributes, the kernel would enter all its names. While another program waits for the answer about one of them, the
			// list would wait too, and no signal would reach it there.
			DisableReadDirPlus: true,
			// There are none; and splice only writes errors into the log.
			DisableXAttrs: true, DisableSplice: true,
			MaxWrite: largest, MaxReadAhead: largest,
			// A program that was ended does not take its answer, and go-fuse writes a line for each.
			Logger: slog.NewLogLogger(f.log.Handler(), slog.LevelDebug),
			PanicHandler: func(cause any) fuse.Status {
				f.log.Error("a request of the system has failed", "volume", m.Volume, "cause", cause, "stack", string(debug.Stack()))
				return fuse.EIO
			},
		},
	})
	if err != nil {
		now.device.close() // go-fuse has closed file itself, and its number can belong to somebody else by now
		return nil, wire.Errorf(wire.CodeMountUnavailable, "This computer cannot show a server at %s: %s", m.Place, textOf(err, f.away(m.Place)))
	}
	apart(func() { err = askFirst(m.Place) })
	if err != nil { // most likely somebody has unmounted it already, and then the table says so
		f.log.Warn("the first file of a volume cannot be opened", "volume", m.Volume, "error", err)
	}
	now.tree.isUsed.Store(true)
	go now.wait()
	return now, nil
}

// serve is fs.Mount. Where programs can write, the front hears more than go-fuse says.
func serve(place string, t *tree, root *inode, o *fs.Options) (*fuse.Server, error) {
	all := fs.NewNodeFS(root, o)
	if t.writing != nil {
		// Otherwise an open that empties the file is two requests, and nobody could say which open file has done it.
		o.ExtraCapabilities = fuse.CAP_ATOMIC_O_TRUNC | fuse.CAP_DIRECT_IO_ALLOW_MMAP
		all = raw{all, t.writing}
	}
	server, err := fuse.NewServer(all, place, &o.MountOptions)
	if err != nil {
		return nil, err
	}
	if t.writing != nil {
		t.mapsAll.Store(server.KernelSettings().Flags64()&fuse.CAP_DIRECT_IO_ALLOW_MMAP != 0)
	}
	go server.Serve()
	return server, server.WaitMount()
}

// open mounts and returns the open device, through which the kernel asks. No other program that the engine starts may ever get it: that
// one would keep the mount alive after a crash, and everybody who touches the folder would hang.
func (f *front) open(m volume.Mount, how string) (file int, err error) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	ours := sync.OnceFunc(func() { unix.Close(pair[0]) })
	defer ours()
	theirs := os.NewFile(uintptr(pair[1]), "")
	// What follows a comma would be another option, such as one that opens the folder for all users.
	name := strings.NewReplacer(`\`, `\\`, `,`, `\,`).Replace(m.Name)
	err = f.helped("-o", fmt.Sprintf("%s,nosuid,nodev,noexec,subtype=%s,fsname=%s%s,max_read=%d", how, mountType, source, name, largest),
		"--", m.Place, theirs)
	theirs.Close()
	if err != nil {
		hint := ""
		if strings.Contains(err.Error(), "mount failed: Permission denied") { // AppArmor
			hint = ". Choose a folder in your home folder, because some systems allow only a few places"
		}
		// If it had too little time, it can have mounted something all the same. That is dead as soon as our end is closed.
		ours()
		return -1, wire.Errorf(wire.CodeMountUnavailable, "This computer does not mount anything at %s: %s%s", m.Place, textOf(err, f.CleanUp(m.Place, 0)), hint)
	}
	data, rights := make([]byte, 1), make([]byte, unix.CmsgSpace(4))
	_, n, _, _, err := unix.Recvmsg(pair[0], data, rights, unix.MSG_CMSG_CLOEXEC|unix.MSG_DONTWAIT)
	if err == nil {
		var messages []unix.SocketControlMessage
		if messages, err = unix.ParseSocketControlMessage(rights[:n]); err == nil && len(messages) == 1 {
			var files []int
			if files, err = unix.ParseUnixRights(&messages[0]); err == nil && len(files) == 1 {
				return files[0], nil
			}
		}
	}
	return -1, wire.Errorf(wire.CodeMountUnavailable, "This computer has mounted something at %s, but does not say how to use it: %s", m.Place,
		textOf(err, errors.New("no open device"), f.away(m.Place)))
}

// helped runs fusermount3. An argument that is a file goes to it as the one through which it answers. The error is what it has written.
func (f *front) helped(args ...any) error {
	program, err := f.helper(system)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), f.limit)
	defer cancel()
	c := exec.CommandContext(ctx, program)
	c.Args = []string{"fusermount3"} // it writes this in front of what it says
	c.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	for _, a := range args {
		if file, ok := a.(*os.File); ok {
			c.ExtraFiles, c.Env = []*os.File{file}, append(c.Env, "_FUSE_COMMFD=3")
		} else {
			c.Args = append(c.Args, a.(string))
		}
	}
	type result struct {
		said []byte
		error
	}
	// On a disk that does not answer, it cannot even be ended.
	r, ok := within(f.limit+time.Second, func() result {
		said, err := c.CombinedOutput()
		return result{said, err}
	}, nil)
	if !ok || r.error != nil && ctx.Err() != nil {
		return fmt.Errorf("fusermount3 has not ended after %s", f.limit)
	}
	if said := strings.TrimSpace(strings.ReplaceAll(string(r.said), "fusermount3: ", "")); r.error != nil && said != "" {
		return errors.New(said)
	}
	return r.error
}

// away takes away what is mounted at a place, if it is ours. It is an error if that stays, or if nobody can say it.
func (f *front) away(place string) error {
	all, err := find(func(e entry) bool { return e.at == place })
	if err != nil || len(all) == 0 {
		return err
	}
	if isThere, err := uncovered(all[len(all)-1]); err != nil || !isThere {
		return err
	}
	return f.helped("-uz", "--", place)
}

// askFirst opens and closes a file that is only for this, before anybody else uses the mount. The kernel hears that the front knows nothing
// of two requests, and never makes them again.
//
// One asks whether a file can be read without waiting. A program in Go that opens a file of its own mount could wait for itself for ever,
// because its runtime registers each open file in a call that keeps its processor.
//
// The other one comes with each close. Nothing ends a program that waits for its answer, not even KILL, and every program that ends closes
// its files. So with an engine that is stopped, they would all stay. And if the engine starts a program while it has such a file open, the
// copy of it is closed while the engine cannot answer.
func askFirst(place string) error {
	file, err := unix.Open(filepath.Join(place, firstName), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	unix.Poll([]unix.PollFd{{Fd: int32(file), Events: unix.POLLIN}}, 0)
	return unix.Close(file)
}

// device is a second handle for the open device. The number of a mount belongs to the next one as soon as it has ended, and only this
// handle says for certain whether that has happened.
type device struct {
	mu   sync.Mutex
	file int // 0 if it is closed
}

func (d *device) keep(file int) (err error) {
	d.file, err = unix.FcntlInt(uintptr(file), unix.F_DUPFD_CLOEXEC, 3)
	return err
}

// close must come right after go-fuse has closed its own. With this one open and nobody who reads, programs would wait for ever.
func (d *device) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	unix.Close(d.file)
	d.file = 0
}

// isCut reports whether the kernel asks nothing any more. It cuts the connection before it gives the number away.
func (d *device) isCut() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.file == 0 {
		return true
	}
	is := []unix.PollFd{{Fd: int32(d.file)}}
	_, err := unix.Poll(is, 0)
	return err == nil && is[0].Revents&unix.POLLERR != 0
}

// wait looks after a mount until the table does not have it any more.
func (m *mounted) wait() {
	go func() {
		m.server.Wait()
		m.device.close()
		m.tree.close(m.isUnmounted())
		close(m.ended)
	}()
	look := time.NewTicker(m.front.every)
	defer look.Stop()
	for {
		select {
		case <-look.C:
			if all, err := m.entries(); err != nil || slices.ContainsFunc(all, func(e entry) bool { return !e.isPart }) {
				m.forget()
				continue
			}
		case <-m.gone:
			return
		case <-m.ended:
		}
		m.isGone()
		return
	}
}

// isGone is for a mount that is not in the table any more, or whose connection is cut.
func (m *mounted) isGone() {
	m.leave.Do(func() {
		if m.device.isCut() {
			m.isUnmounted() // before the folder goes
			// The folder can still be there then, and nobody can use it. Usually it is not, and what has the number now is not dead.
			if err := m.front.CleanUp("", m.number); err != nil && wire.CodeOf(err) != wire.CodeInUse {
				m.front.log.Error("the folder of a volume has stayed, and nobody can use it", "volume", m.tree.volume, "error", err)
			}
		}
		close(m.gone)
	})
}

// lines returns those of the table with the number of the mount.
func (m *mounted) lines() ([]entry, error) {
	return find(func(e entry) bool { return e.number == m.number })
}

// isAway reports whether the table does not have the mount any more, when its connection is cut. As soon as it has gone, the system gives its
// number to the next one, and that can be a volume too, also of another engine. But that one is not dead. If nobody can say it, the mount
// counts as one that is still there: then a file that is perhaps not whole stays on this computer.
func (m *mounted) isAway() bool {
	for range 3 { // the next one can go too, or somebody gives a folder above it another name in between
		all, err := m.lines()
		isKnown := err == nil
		for _, e := range all {
			isThere, err := uncovered(e)
			if err != nil {
				return false
			} else if !isThere {
				continue
			}
			switch asks(e) {
			case nil: // somebody is at work there, so it is another one
			case errGone:
				isKnown = false
			default:
				return false
			}
		}
		if isKnown {
			return true
		}
	}
	return false
}

// entries returns where the table has the mount.
func (m *mounted) entries() ([]entry, error) {
	all, err := m.lines()
	if m.device.isCut() { // looked up afterwards, so the number was still ours in the table
		return nil, nil
	}
	return all, err
}

// Places implements volume.Mounted. If somebody has bound only a folder of the volume to another place (mount --bind), that is not one of
// them: a path below it would be taken for one from the top of the volume, and a transfer would copy another file.
//
// If nobody can say it, such as an engine without room for another open file, it is still where it was: otherwise the volume would count as
// unmounted.
func (m *mounted) Places() (places []string) {
	all, err := m.entries()
	if err != nil {
		m.front.log.Error("nobody can say where a volume is", "volume", m.tree.volume, "error", err)
		return slices.Clone(*m.last.Load())
	}
	for _, e := range all {
		if !e.isPart {
			places = append(places, e.at)
		}
	}
	m.last.Store(&places)
	return slices.Clone(places)
}

// Unmount implements volume.Mounted.
func (m *mounted) Unmount(force bool) (err error) {
	for range 3 { // somebody can give a folder above it another name in between
		all, unknown := m.entries()
		if unknown != nil {
			return unknown
		}
		if len(all) == 0 {
			m.isGone()
			return nil
		}
		err = nil
		var places []string
		for _, e := range all {
			if _, err := uncovered(e); err == nil { // otherwise its path is that of something else, and so are the programs there
				places = append(places, e.at)
			}
		}
		for _, e := range all {
			if isThere, err := uncovered(e); err != nil {
				return err
			} else if !isThere { // it has gone with the one before
				continue
			}
			if failed := m.front.unmount(e.at, force, places); wire.CodeOf(failed) == wire.CodeInUse {
				return failed
			} else if failed != nil {
				err = wire.Errorf(wire.CodeInternal, "%s cannot be unmounted: %w", e.at, failed)
			}
		}
		if err == nil {
			m.leave.Do(func() { close(m.gone) })
			return nil
		}
	}
	return err
}

const (
	busyLimit = time.Second // for whatever uses a folder that nobody can name
	busyPause = 20 * time.Millisecond
)

// unmount unmounts one place. The error is in_use if something uses it, there or at another one of the places: what the system unmounts
// here, it also unmounts where the folder above is bound to a second place.
//
// That can be over before somebody looks what it was. When a program starts another one from a second thread, both have the same files
// open, until the new one is itself. So if nobody can say what it is, this tries it again for a while, and once more after that.
func (f *front) unmount(at string, force bool, places []string) error {
	how := "-u"
	if force {
		how = "-uz"
	}
	for end := time.Now().Add(busyLimit); ; time.Sleep(busyPause) {
		isLast := time.Now().After(end)
		err := f.helped(how, "--", at)
		if err == nil || force || !strings.HasSuffix(err.Error(), " busy") { // the path is in there too
			return err
		}
		if programs := users(places...); len(programs) > 0 || isLast {
			return inUse(programs)
		}
	}
}

// Gone implements volume.Mounted.
func (m *mounted) Gone() <-chan struct{} { return m.gone }

// Number implements volume.Mounted.
func (m *mounted) Number() uint32 { return m.number }

// Ended implements volume.Mounted.
func (m *mounted) Ended() <-chan struct{} { return m.ended }

func inUse(programs []wire.Program) error {
	if len(programs) == 0 {
		return wire.Errorf(wire.CodeInUse, "Something uses this folder, and nobody can say what. Close the programs that have shown it")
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
