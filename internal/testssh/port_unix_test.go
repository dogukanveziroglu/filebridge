//go:build unix

package testssh

import (
	"errors"
	"net"
	"syscall"
	"testing"
)

// Nobody else gets the port of a server that has closed, and a client that tries once more is refused.
func TestPortAfterTheEnd(t *testing.T) {
	s := Start(t, Config{})
	s.Close()
	if c, err := net.Dial("tcp", s.Addr()); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("got %v, %v", c, err)
	}
	// Go shares a port on which nobody listens, if somebody asks for exactly that one.
	alone := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(socket uintptr) {
			_ = syscall.SetsockoptInt(int(socket), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
		})
	}}
	if l, err := alone.Listen(t.Context(), "tcp", s.Addr()); err == nil {
		_ = l.Close()
		t.Error("another server has got the port")
	}
}
