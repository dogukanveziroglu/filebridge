package testcloud

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

const port = "53682" // to which the services send the browser

// reserved keeps what ReservePort has opened.
var reserved net.Listener

// ReservePort keeps the system from giving the port of the sign-in to an outgoing connection, as it can do with every free
// one. When such a connection has ended, nobody can listen on the port for a minute. Tests that make thousands of connections
// would often meet that, so call it in an init function.
func ReservePort() {
	// Linux passes over a port on which somebody listens, at whatever address. Where this address does not exist, nothing
	// happens, and HoldPort waits.
	if l, err := net.Listen("tcp", "127.0.0.2:"+port); err == nil {
		reserved = l
	}
}

// HoldPort lets a test use the port of the sign-in. It is always the same one, and the tests of several packages can run at
// the same time on one computer.
func HoldPort(t testing.TB) {
	t.Helper()
	lock := flock.New(filepath.Join(os.TempDir(), "filebridge-test-port-"+port+".lock"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if held, err := lock.TryLockContext(ctx, 50*time.Millisecond); err != nil || !held {
		t.Fatalf("cannot get the port of the sign-in: %v", err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	for {
		l, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err == nil {
			l.Close()
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("the port of the sign-in does not become free: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
