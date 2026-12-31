package fusefront

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	devicePath = "/dev/fuse"
	// statLimit is how long a mount may take to say whether somebody is at work there.
	statLimit = 3 * time.Second
)

// system are the folders in which programs of the system are. A service of the user can have a short PATH.
var system = []string{"/usr/bin", "/bin"}

// Problem implements volume.Front. It only looks, and starts nothing.
func (f *front) Problem() error { return f.problem(system, devicePath) }

func (f *front) problem(system []string, device string) error {
	if _, err := f.helper(system); err != nil {
		return missing("fuse3", "This computer cannot show servers as folders yet. Install the package fuse3, for example with: sudo apt install fuse3")
	}
	if _, err := os.Stat(device); err != nil {
		return missing(device, "This computer has no "+device+". In a container, it has to be passed on.")
	}
	return nil
}

func missing(what, text string) error {
	return &wire.Error{Code: wire.CodeMountUnavailable, Message: text, Details: &wire.Details{Missing: []string{what}}}
}

// helper finds the program that is allowed to mount for a user, and looks for it only until it is there. A folder in PATH can be in a
// volume, and the engine must never ask its own mounts. Without the program there are none.
func (f *front) helper(system []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.found != "" {
		return f.found, nil
	}
	const name = "fusermount3"
	path, err := "", error(exec.ErrNotFound)
	for _, folder := range system {
		if err != nil {
			path, err = exec.LookPath(filepath.Join(folder, name))
		}
	}
	if err != nil {
		path, err = exec.LookPath(name)
	}
	if err == nil {
		f.found = path
	}
	return path, err
}

// within runs something that can hang in the system. After some time it is left to itself, and late gets the result, if somebody wants it.
func within[T any](limit time.Duration, run func() T, late func(T)) (result T, ok bool) {
	ends := make(chan T, 1)
	go func() { ends <- run() }()
	select {
	case result = <-ends:
		return result, true
	case <-time.After(limit):
		if late != nil {
			go func() { late(<-ends) }()
		}
		return result, false
	}
}

// apart runs something in a thread that shares no open files with the rest of the engine, and waits for it.
//
// A thread that asks a mount of its own process cannot be ended while it waits. It would keep the device open through which only its
// process could answer, and the lock of the engine, for ever. This one has neither: if the engine is killed, the kernel cuts the connection,
// and the thread ends too.
func apart(run func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		if unix.Gettid() == unix.Getpid() {
			// This one never ends, and /proc/self/fd shows its files. While it waits here, nothing else runs in it.
			defer runtime.UnlockOSThread()
			apart(run)
			return
		}
		// It is never unlocked, so the thread ends here too. Some containers do not allow the next step, and then it is as all others.
		if unix.Unshare(unix.CLONE_FILES) == nil {
			const files = "/proc/thread-self/fd/"
			all, _ := os.ReadDir(files)
			for _, f := range all {
				number, _ := strconv.Atoi(f.Name())
				// The runtime of Go needs these two in every thread.
				if to, _ := os.Readlink(files + f.Name()); number > 2 && !strings.HasPrefix(to, "anon_inode:[event") {
					unix.Close(number)
				}
			}
		}
		run()
	}()
	<-done
}

var (
	errGone   = errors.New("nothing is mounted there any more")
	errSilent = errors.New("nobody answers there")
)

// statfs is another one in a test.
var statfs = unix.Statfs

// asks asks one of our mounts whether somebody is at work there. That is so if it answers. A dead one says ENOTCONN at once, and errGone is for a
// path that leads to something else by now. If it lets the question wait, errSilent, it is not dead, or a folder above it is on a server that does not
// answer. The caller has looked that nothing is on top of it.
func asks(e entry) error {
	ask := statfs
	says, ok := within(statLimit, func() (err error) {
		var is unix.Statfs_t
		apart(func() { err = ask(e.at, &is) })
		if err == nil && is.Type != unix.FUSE_SUPER_MAGIC || err == unix.ENOENT {
			return errGone
		}
		return err
	}, nil)
	if !ok {
		return errSilent
	}
	return says
}

// CleanUp implements volume.Front.
func (f *front) CleanUp(place string, number uint32) error {
	all, err := find(func(e entry) bool { return e.at == place || number != 0 && e.number == number })
	if err != nil {
		return err
	}
	var isUsed error
	for _, e := range slices.Backward(all) { // the one on top first
		if isThere, err := uncovered(e); err != nil { // a question would go to that one too
			return wire.Errorf(wire.CodeInternal, "%s", textOf(err))
		} else if !isThere { // somebody else was faster
			continue
		}
		switch says := asks(e); says {
		case errGone: // here too
			continue
		case nil, errSilent:
			isUsed = wire.Errorf(wire.CodeInUse, "Another engine of filebridge shows a server at %s", e.at)
			continue // the dead one can be elsewhere
		case unix.ENOTCONN:
		default:
			return wire.Errorf(wire.CodeInternal, "Nobody can say whether %s is still in use: %w", e.at, says)
		}
		// With -u alone it is busy if a program stands in it.
		if err := f.helped("-uz", "--", e.at); err != nil {
			// Somebody else can have been faster here too, such as a fusermount3 that found nobody to whom it could give the mount.
			if left, _ := find(func(l entry) bool { return l.id == e.id && l.at == e.at }); len(left) > 0 {
				return wire.Errorf(wire.CodeInternal, "%s cannot be unmounted: %w", e.at, err)
			}
		}
	}
	return isUsed
}

// Abort implements volume.Front.
func (f *front) Abort(numbers []uint32) {
	all, err := table()
	if err != nil { // it can be the disk of a container, see below
		f.log.Warn("the folder of an engine that cannot end has stayed", "error", err)
		return
	}
	for _, number := range numbers {
		// The system gives a number again when nobody has it any more, also to a mount that this table does not show, such as the disk of a
		// container. An engine that cannot end waits for its own answer, and hardly anybody else waits at this moment.
		folder := fmt.Sprintf("/sys/fs/fuse/connections/%d/", number)
		waiting, _ := os.ReadFile(folder + "waiting")
		i := slices.IndexFunc(all, func(e entry) bool { return e.number == number })
		if strings.TrimSpace(string(waiting)) == "0" || i >= 0 && !all[i].isOurs {
			continue
		}
		if err := os.WriteFile(folder+"abort", []byte("1"), 0); err != nil && i >= 0 { // otherwise it has gone meanwhile
			f.log.Warn("the folder of an engine that cannot end has stayed", "error", err)
		}
	}
}
