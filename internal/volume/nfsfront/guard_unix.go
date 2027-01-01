//go:build unix

package nfsfront

import (
	"io"
	"net"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// guardCommand is the program itself, with a name in the list of processes that says what it is.
func guardCommand() (*exec.Cmd, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	c := exec.Command(program, "engine", "guard")
	c.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + os.Getenv("HOME"), "LC_ALL=C"}
	c.Dir = "/" // that of the engine can be in a volume
	c.Stderr = os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl+C in a terminal is for the engine
	return c, nil
}

// pairOfSockets returns both ends of a line between two processes. No other program that is started meanwhile gets one of them, or the guard would never hear
// that the engine has ended.
func pairOfSockets() (ours *net.UnixConn, theirs *os.File, err error) {
	syscall.ForkLock.RLock()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(pair[0])
		unix.CloseOnExec(pair[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	theirs = os.NewFile(uintptr(pair[1]), "the end of the guard")
	mine := os.NewFile(uintptr(pair[0]), "the end of the engine")
	defer mine.Close()
	c, err := net.FileConn(mine)
	if err != nil {
		_ = theirs.Close()
		return nil, nil, err
	}
	return c.(*net.UnixConn), theirs, nil
}

// sendsWith sends a line and a file together. It is os.ErrClosed if somebody has closed the file, and then nothing was sent.
func sendsWith(c *net.UnixConn, line []byte, file *os.File) error {
	raw, err := file.SyscallConn() // Fd would let every Accept of the engine wait in the system
	if err != nil {
		return err
	}
	n := 0
	if controlErr := raw.Control(func(fd uintptr) { n, _, err = c.WriteMsgUnix(line, unix.UnixRights(int(fd)), nil) }); controlErr != nil {
		// Only a closed file is an error here. What Control says of it has the text of os.ErrClosed, and is another one (read: os/rawconn.go).
		return &os.PathError{Op: "send", Path: file.Name(), Err: os.ErrClosed}
	}
	if err == nil && n < len(line) {
		_, err = c.Write(line[n:])
	}
	return err
}

// receives waits for more of what the engine says, and for the sockets that come with it.
func receives(c *net.UnixConn) (text []byte, files []*os.File, err error) {
	text, more := make([]byte, 32<<10), make([]byte, unix.CmsgSpace(16*4))
	n, size, _, _, err := c.ReadMsgUnix(text, more) // the guard starts no programs, so nobody gets one of these between this and CloseOnExec
	messages, _ := unix.ParseSocketControlMessage(more[:max(size, 0)])
	for _, m := range messages {
		numbers, _ := unix.ParseUnixRights(&m)
		for _, number := range numbers {
			unix.CloseOnExec(number)
			files = append(files, os.NewFile(uintptr(number), "a socket of the engine"))
		}
	}
	if err == nil && n == 0 && size == 0 {
		err = io.EOF
	}
	return text[:max(n, 0)], files, err
}

// hasWord reports whether something was said on a line. It stays there for the next one who asks.
func hasWord(c *net.UnixConn) (isThere bool) {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	_ = raw.Control(func(fd uintptr) {
		n, _, err := unix.Recvfrom(int(fd), make([]byte, 1), unix.MSG_PEEK|unix.MSG_DONTWAIT)
		isThere = err == nil && n > 0
	})
	return isThere
}

// hangsUp ends a connection for everybody who has it.
func hangsUp(file *os.File) {
	if raw, err := file.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { _ = unix.Shutdown(int(fd), unix.SHUT_RDWR) })
	}
	_ = file.Close()
}
