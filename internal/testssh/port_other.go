//go:build !linux

package testssh

import "net"

// CloseForGood closes the listener of a server. On macOS, a port that somebody keeps without listening there gives no answer at
// all, so nobody keeps it.
func CloseForGood(l net.Listener) { _ = l.Close() }
