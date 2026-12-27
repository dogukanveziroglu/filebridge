package testssh

import (
	"errors"
	"net"
	"syscall"
	"testing"
)

// Nobody else gets the port of a server that has closed, or that has not started, and a client that is too late or too early is
// refused.
func TestPortWithoutItsServer(t *testing.T) {
	s := Start(t, Config{})
	s.Close()
	for name, address := range map[string]string{"after the end": s.Addr(), "before the start": Port(t)} {
		if c, err := net.Dial("tcp", address); !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("%s: got %v, %v", name, c, err)
		}
		// Go shares a port on which nobody listens, if somebody asks for exactly that one.
		alone := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
			return c.Control(func(socket uintptr) {
				_ = syscall.SetsockoptInt(int(socket), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
			})
		}}
		if l, err := alone.Listen(t.Context(), "tcp", address); err == nil {
			_ = l.Close()
			t.Errorf("%s: another server has got the port", name)
		}
		l, err := net.Listen("tcp", address)
		if err != nil {
			t.Errorf("%s: its own server does not get it: %v", name, err)
			continue
		}
		_ = l.Close()
	}
}
