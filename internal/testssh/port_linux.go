package testssh

import (
	"net"
	"strconv"
	"syscall"
	"testing"
)

// CloseForGood closes the listener of a server and keeps its port until the tests end, without listening there. So a client that
// tries once more is refused at once. The server of another test could get the port otherwise, and if it speaks something else, the
// two wait for each other for minutes.
func CloseForGood(l net.Listener) {
	at, isTCP := l.Addr().(*net.TCPAddr)
	_ = l.Close()
	if isTCP && at.IP.To4() != nil {
		_, _ = keep(at.Port, [4]byte(at.IP.To4()))
	}
}

// Port returns an address for a program that is told where to listen. Nobody else gets the port until the tests end. If it was only
// free, the server of another test could get it before the program has started, with the same end as above.
func Port(t testing.TB) (address string) {
	t.Helper()
	port, err := keep(0, [4]byte{127, 0, 0, 1})
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

// keep takes a port, or any for 0, and does not listen there. Whoever asks for exactly this port shares it, as all servers allow
// that. The system gives it to nobody who asks for any port.
func keep(port int, ip [4]byte) (int, error) {
	socket, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0) // it stays open
	if err != nil {
		return 0, err
	}
	if err := syscall.SetsockoptInt(socket, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return 0, err
	}
	if err := syscall.Bind(socket, &syscall.SockaddrInet4{Port: port, Addr: ip}); err != nil {
		return 0, err
	}
	at, err := syscall.Getsockname(socket)
	if err != nil {
		return 0, err
	}
	return at.(*syscall.SockaddrInet4).Port, nil
}
