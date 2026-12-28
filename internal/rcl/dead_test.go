package rcl

import (
	"net"
	"os"
	"reflect"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// setPool gives an FTP or an SMB backend as many connections that nobody uses. Nothing can be sent on them.
func setPool(f fs.Fs, connections int) {
	pool := reflect.ValueOf(f).Elem().FieldByName("pool")
	reflect.NewAt(pool.Type(), pool.Addr().UnsafePointer()).Elem().Set(reflect.MakeSlice(pool.Type(), connections, connections))
}

func TestAskAgain(t *testing.T) {
	ended := &net.OpError{Op: "write", Err: os.NewSyscallError("write", syscall.EPIPE)}
	refused := wire.Errorf(wire.CodeRemoteDenied, "no")
	for name, test := range map[string]struct {
		left    []int   // how many old connections there are before each question
		answers []error // the last one comes again and again
		asked   int
	}{
		"the server was restarted":       {[]int{3, 2, 1, 0}, []error{ended, ended, ended, nil}, 4},
		"it is off":                      {[]int{3, 2, 1, 0}, []error{ended}, 4},
		"it is off, and others ask too":  {[]int{8, 4, 0, 0, 0, 0, 0, 0, 0}, []error{ended}, 3},
		"it is back, and others ask too": {[]int{8, 0}, []error{ended, nil}, 2},
		"others leave theirs":            {[]int{2, 2, 2, 2}, []error{ended}, 3},
		"no old connection":              {[]int{0, 0}, []error{ended}, 1},
		"an answer":                      {[]int{3, 3}, []error{refused}, 1},
	} {
		// The second one is as below crypt, and the third as with combine.
		for kind, backends := range map[string][]fs.Fs{
			"ftp": {&ftp.Fs{}}, "smb below another": {&smb.Fs{}, &local.Fs{}}, "two": {&ftp.Fs{}, &smb.Fs{}},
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
}
