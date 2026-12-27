//go:build !linux

package testssh

import (
	"net"
	"testing"
)

// CloseForGood closes the listener of a server. On macOS, a port that somebody keeps without listening there gives no answer at
// all, so nobody keeps it.
func CloseForGood(l net.Listener) { _ = l.Close() }

// Port returns an address for a program that is told where to listen. It is only free, for the same reason.
func Port(t testing.TB) (address string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}
