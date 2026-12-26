//go:build !unix

package testssh

import "net"

// CloseForGood closes the listener of a server.
func CloseForGood(l net.Listener) { _ = l.Close() }
