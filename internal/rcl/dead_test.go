package rcl

import (
	"context"
	"net"
	"net/textproto"
	"os"
	"reflect"
	"sync"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// setPool gives an FTP, SFTP or SMB backend as many connections that nobody uses. Nothing can be sent on them.
func setPool(f fs.Fs, connections int) {
	pool := reflect.ValueOf(f).Elem().FieldByName("pool")
	content := reflect.MakeSlice(pool.Type(), connections, connections)
	for i := range connections {
		content.Index(i).Set(reflect.New(pool.Type().Elem().Elem()))
	}
	reflect.NewAt(pool.Type(), pool.Addr().UnsafePointer()).Elem().Set(content)
}

func TestAskAgain(t *testing.T) {
	ended := &net.OpError{Op: "write", Err: os.NewSyscallError("write", syscall.EPIPE)}
	refused := wire.Errorf(wire.CodeRemoteDenied, "no")
	off := &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	silent := &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}
	full := &textproto.Error{Code: closing, Msg: "Too many connections"}
	closes := &textproto.Error{Code: closing, Msg: "Timeout."}
	for name, test := range map[string]struct {
		left    []int   // how many old connections there are before each question
		answers []error // the last one comes again and again
		asked   int
	}{
		"the server was restarted":       {[]int{3, 2, 1, 0}, []error{ended, ended, ended, nil}, 4},
		"it is off":                      {[]int{3, 2, 1, 0}, []error{ended, ended, ended, off}, 4},
		"it is off, and others ask too":  {[]int{8, 4, 0, 0, 0, 0, 0, 0, 0}, []error{ended, ended, off}, 3},
		"it is back, and others ask too": {[]int{8, 0}, []error{ended, nil}, 2},
		"others leave theirs":            {[]int{2, 2, 2, 2}, []error{ended}, maxDead + 1},
		"some come back late":            {[]int{1, 3, 2, 1, 0}, []error{ended, ended, ended, ended, nil}, 5},
		"no old connection":              {[]int{0, 0}, []error{off}, 1},
		"it is full":                     {[]int{0, 0}, []error{full}, 1},
		"it says nothing":                {[]int{0, 0}, []error{&smb2.TransportError{Err: silent}}, 1},
		"one is back after the look":     {[]int{0, 0}, []error{ended, nil}, 2},
		"three are, one after the other": {[]int{0, 0}, []error{ended, ended, ended, nil}, 4},
		"one that says why it ends":      {[]int{0, 0}, []error{closes, nil}, 2},
		"it ends each new one":           {[]int{0, 0}, []error{ended}, maxLate + 1},
		"an answer":                      {[]int{3, 3}, []error{refused}, 1},
	} {
		// The second one is as below crypt, and the third as with combine.
		for kind, backends := range map[string][]fs.Fs{
			"ftp": {&ftp.Fs{}}, "sftp": {&sftp.Fs{}}, "smb below another": {&smb.Fs{}, &local.Fs{}}, "two": {&ftp.Fs{}, &smb.Fs{}},
		} {
			o, asked := &opening{opened: backends}, 0
			set := func() {
				left := test.left[min(asked, len(test.left)-1)]
				if kind == "two" {
					setPool(backends[1], left/2)
					left -= left / 2
				}
				setPool(backends[0], left)
			}
			set()
			err := askAgain(t.Context(), o, func() error {
				err := test.answers[min(asked, len(test.answers)-1)]
				asked++
				set()
				return err
			})
			if want := test.answers[min(test.asked, len(test.answers))-1]; err != want {
				t.Errorf("%s, %s: got %v, want %v", name, kind, err, want)
			}
			if asked != test.asked {
				t.Errorf("%s, %s: the server was asked %d times, want %d", name, kind, asked, test.asked)
			}
		}
	}
	// Over HTTP, nobody puts a connection back here.
	asked := 0
	_ = askAgain(t.Context(), &opening{opened: []fs.Fs{&local.Fs{}}}, func() error { asked++; return ended })
	if asked != 1 {
		t.Errorf("a server without such connections was asked %d times", asked)
	}
}

// The files of an SSH server end before its connection does, for good or only for a moment. Until rclone knows of it, it gives out what is
// left of the connection. A question is asked again then, and work that can change something is not.
func TestFilesEndBeforeTheConnection(t *testing.T) {
	const lists = 3
	r, s := testRuntime(t, nil)
	var together sync.WaitGroup // so that each list needs a connection of its own
	together.Add(lists)
	arrive := make(chan struct{}, lists)
	server := trustedServer(t, s, "c_1", testssh.Config{OnList: func(string) {
		select {
		case arrive <- struct{}{}:
			together.Done()
			together.Wait()
		default: // a later one
		}
	}})
	server.WriteFile("/hello.txt", "hello")
	var wg sync.WaitGroup
	for range lists {
		wg.Go(func() {
			if _, err := r.List(t.Context(), "c_1", ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := server.Connections(); n != lists || server.OpenConnections() != lists {
		t.Fatalf("%d connections for %d lists", n, lists)
	}
	server.EndSessions()
	asked := 0
	err := r.Use(t.Context(), []string{"c_1"}, func(ctx context.Context, b []*Backend) error {
		asked++
		return b[0].Fs.Mkdir(ctx, "new")
	})
	if wantCode(t, err, wire.CodeRemoteUnreachable); asked != 1 {
		t.Errorf("work that changes something was done %d times", asked)
	}
	wantFile(t, r, "c_1") // over the two that are left
	if n := server.Connections(); n != lists+1 {
		t.Errorf("%d new connections for one list", n-lists)
	}
}

// If rclone knows of the end of a connection, the next question opens another one at once. What comes of that is the answer, and nobody
// waits for a second try.
func TestKnownEndOfAConnection(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := trustedServer(t, s, "c_1", testssh.Config{})
	server.WriteFile("/hello.txt", "hello")
	wantFile(t, r, "c_1")
	r.mu.Lock()
	o := r.generations["c_1"].current.opening
	r.mu.Unlock()
	if n := inPool(o); n != 1 {
		t.Fatalf("%d connections after the first list", n)
	}
	server.DropConnections()
	eventually(t, "rclone to notice the end", func() bool { return inPool(o) == 0 })
	wantFile(t, r, "c_1")
	if n := server.Connections(); n != 2 || inPool(o) != 1 {
		t.Errorf("%d connections for two lists, %d in the pool", n, inPool(o))
	}
}
