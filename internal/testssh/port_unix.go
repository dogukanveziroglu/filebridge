//go:build unix

package testssh

import (
	"net"
	"syscall"
)

// CloseForGood closes the listener of a server and keeps its port until the tests end, without listening there. So a client that
// tries once more is refused at once. The server of another test could get the port otherwise, and if it speaks something else, the
// two wait for each other for minutes.
func CloseForGood(l net.Listener) {
	at, isTCP := l.Addr().(*net.TCPAddr)
	_ = l.Close()
	if !isTCP || at.IP.To4() == nil {
		return
	}
	socket, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return
	}
	syscall.CloseOnExec(socket)
	_ = syscall.SetsockoptInt(socket, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	_ = syscall.Bind(socket, &syscall.SockaddrInet4{Port: at.Port, Addr: [4]byte(at.IP.To4())}) // the socket stays open
}
