package nfsfront

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// The client of the system comes to a server through a socket in a folder that only this user can enter, "/private/tmp/filebridge-<process>-<random>/nfs".
//
// It must not be a port of 127.0.0.1. Everybody on this computer can connect to one, and whoever has the handle of the volume can read all of it. macOS tells
// that handle to everybody who asks (nfsstat -m -v), and the table of mounts has the port. When the engine is dead, somebody else could also take the
// port, and give the programs of this user whatever he likes.
const (
	socketFolder, socketName = "filebridge-", "nfs"
	// newFor is how long a folder without a server can be one that somebody is just making.
	newFor = time.Minute
	// sendsAtOnce is how much of an answer the system takes before the client has read any of it. By itself that are 8 KiB, and a file comes slowly then.
	sendsAtOnce = 1 << 20
)

// socketsIn is where the folders are. The path of a socket can have only 103 bytes, so it cannot be in the folder of the user, which can have a long name. Nor
// in the one for temporary files of a user, from which macOS deletes what is some days old.
func socketsIn() string {
	if runtime.GOOS == "darwin" {
		return "/private/tmp"
	}
	return os.TempDir()
}

// socket is where a server listens. Its folder goes with it.
type socket struct {
	net.Listener
	path  string
	share atomic.Pointer[func(*net.UnixConn) net.Conn] // with the guard, see keeper
}

func listen(in string) (*socket, error) {
	folder, err := os.MkdirTemp(in, socketFolder+strconv.Itoa(os.Getpid())+"-") // for nobody else
	if err != nil {
		return nil, err
	}
	path := filepath.Join(folder, socketName)
	l, err := net.Listen("unix", path)
	if err != nil {
		_ = os.Remove(folder)
		return nil, err
	}
	return &socket{Listener: l, path: path}, nil
}

func (s *socket) Accept() (net.Conn, error) {
	c, err := s.Listener.Accept()
	client, ok := c.(*net.UnixConn)
	if !ok {
		return c, err
	}
	_ = client.SetWriteBuffer(sendsAtOnce)
	share := s.share.Load()
	if share == nil {
		return c, nil
	}
	if c = (*share)(client); c != nil {
		return c, nil
	}
	// The guard answers from now on, and has the same socket. Its path stays, because the client comes again by that.
	if l, ok := s.Listener.(*net.UnixListener); ok {
		l.SetUnlinkOnClose(false)
	}
	_ = s.Listener.Close()
	return nil, net.ErrClosed
}

func (s *socket) Close() error {
	err := s.Listener.Close()
	removeSocket(s.path)
	return err
}

// ownerOf returns the process that has made a socket for a volume, or 0 if it is another one.
func ownerOf(path string) int {
	rest, ok := strings.CutPrefix(filepath.Base(filepath.Dir(path)), socketFolder)
	pid, _, _ := strings.Cut(rest, "-")
	number, err := strconv.ParseUint(pid, 10, 31)
	if !ok || err != nil || filepath.Base(path) != socketName || !filepath.IsAbs(path) {
		return 0
	}
	return int(number)
}

// removeSocket deletes a socket and its folder. It takes nothing else along.
func removeSocket(path string) {
	if ownerOf(path) == 0 {
		return
	}
	if info, err := os.Lstat(path); err == nil && info.Mode().Type() == fs.ModeSocket {
		_ = os.Remove(path)
	}
	_ = os.Remove(filepath.Dir(path)) // which fails if it has anything else
}

// isHeard reports whether a server listens at a socket. An engine that stands still does, because the system takes the connections for it.
func isHeard(path string) bool {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, fs.ErrNotExist)
	}
	_ = c.Close()
	return true
}

// sweeps deletes the sockets of engines that were killed and whose mounts have gone by themselves. Everybody can make a folder with such a name there. That of
// another user is left alone: he could put a link in its place at any moment, and what it leads to would lose its socket, such as an engine that is alive.
func (f *front) sweeps() {
	all, err := f.os.table()
	if err != nil {
		return
	}
	folders, _ := filepath.Glob(filepath.Join(f.sockets, socketFolder+"*"))
	for _, folder := range folders {
		path := filepath.Join(folder, socketName)
		info, err := os.Lstat(folder)
		isUsed := func() bool {
			for _, l := range all {
				if l.socket == path {
					return true
				}
			}
			return false
		}
		if err != nil || !info.IsDir() || !f.os.isMine(info) || time.Since(info.ModTime()) < newFor || isUsed() || isHeard(path) {
			continue
		}
		removeSocket(path)
	}
}
