package transfer

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The same as in TestEraseWhileALateRequestHappens where the disk is full, so that the thing itself is the folder in which it is emptied for a
// moment, see makeRoom. In the second half, the connection was lost once before: right after the first such rename, so the call after it uses the
// other name.
func TestEraseOnAFullDiskWhileALateRequestHappens(t *testing.T) {
	t.Parallel()
	needsLinks(t)
	const changes = 24 // more than there are. Most of the time goes by with waiting for a new connection.
	sideBySide(2*changes, 12, func(i int) {
		at, before := i%changes+1, 0
		if i >= changes {
			before = 4
			at += before
		}
		for after := 1 + at%2; !t.Failed(); after += 2 {
			var mu sync.Mutex
			var room atomic.Int32
			var late func() error
			var server *testssh.Server
			var to *target
			passed, since, hasHappened := 0, 0, false
			happens := func() { // needs mu
				if late != nil {
					_ = late()
				}
				late, hasHappened = nil, true
			}
			follows := func() {
				if since > 0 {
					if since++; since == after+1 {
						happens()
					}
				}
			}
			to, server = sftpOn(t, testssh.Config{Links: testssh.Honest,
				OnStat: func(string) {
					mu.Lock()
					defer mu.Unlock()
					follows()
				},
				OnCommand: func(method, _, _ string, do func() error) error {
					mu.Lock()
					defer mu.Unlock()
					do = onAFullDisk(method, &room, do)
					follows()
					switch passed++; passed {
					case before:
						_ = do()
						server.DropConnections()
						return syscall.EIO
					case at:
						since, late = 1, do
						server.DropConnections()
						return syscall.EIO
					}
					return do()
				}})
			for _, name := range []string{"thing/a", "thing/sub/b", "other"} {
				to.write(inTrash+"/"+name, "x")
			}
			e, isGone := to.things(t, "thing"), false
			var said []string
			for call := 0; call < 10 && !isGone; call++ {
				n, err := to.erase(t, e)
				end, hasEnded := n.ended["thing"]
				said = append(said, fmt.Sprintf("%v, %v", err, n.ended))
				if err != nil && wire.CodeOf(err) != wire.CodeRemoteUnreachable || hasEnded && end != nil && end != err {
					break
				}
				isGone = hasEnded && end == nil
			}
			mu.Lock()
			isOver := !hasHappened
			happens()
			mu.Unlock()
			got := tree(t, filepath.Join(to.root, inTrash))
			delete(got, "fb-"+e.Things[0].ID+".partial/")
			delete(got, "fb-"+e.Things[0].ID+"-2.partial/")
			if len(got) != 1 || !isGone {
				t.Errorf("change %d happens before request %d after it, and change %d without an answer: %q; %q", at, after, before, got, said)
			}
			server.Close()
			if isOver {
				return
			}
		}
	})
}
