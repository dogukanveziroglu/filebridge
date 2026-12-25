package rcl

import (
	"context"
	"net"
	"os"
	"path"
	"reflect"
	"strings"
	_ "unsafe" // for go:linkname

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/smb"
)

// lstatOnSMB describes something on an SMB server without following a link. rclone always follows them,
// and Samba says that there is nothing if a link leads nowhere or out of the share. But a file that gets
// the name of such a link ends where the link leads to.
func lstatOnSMB(ctx context.Context, f *smb.Fs, name string) (info os.FileInfo, err error) {
	err = onSMB(ctx, f, name, func(share *smb2.Share, below string) error {
		info, err = share.Lstat(below) // to its end, because a file that is left open cannot be renamed
		return err
	})
	return info, err
}

// maxDead is how many connections in a row may turn out to be dead. rclone keeps one for each request that
// was sent at the same time.
const maxDead = 20

// onSMB runs fn with a connection to an SMB server that nobody else uses meanwhile, and with a path as the
// server writes it, below its share. It is one of the connections that rclone keeps, or a new one.
//
// It has to be taken out of the pool of rclone: a timer closes what is in there, and a request on a
// connection that has signed off waits for ever. fn must not end a request with a context. The library
// would use the same memory for the next one while the first is perhaps still on its way (conn.go, sendWith),
// and the server would keep open what it has opened. A server that says nothing ends the connection after
// five minutes, and all of its requests with it.
func onSMB(ctx context.Context, f *smb.Fs, name string, fn func(share *smb2.Share, below string) error) error {
	shareName, below, _ := strings.Cut(path.Join(f.Root(), name), "/")
	below = strings.ReplaceAll(encodingOf(reflect.ValueOf(f)).FromStandardPath(below), "/", `\`)
	for dead := 0; ; dead++ {
		c, err := getConnection(f, ctx, shareName)
		if err != nil {
			return err
		}
		if err = c.smbSession.Echo(); err == nil {
			err = fn(c.smbShare, below)
			putConnection(f, &c, err)
			return err
		}
		putConnection(f, &c, err) // closes it
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case dead == maxDead:
			return err
		}
	}
}

// smbConn has the fields of a connection in the pool of rclone (backend/smb/connpool.go). rclone hides them
// and these methods. A test fails when they change.
type smbConn struct {
	conn       *net.Conn
	smbSession *smb2.Session
	smbShare   *smb2.Share
	shareName  string
}

//go:linkname getConnection github.com/rclone/rclone/backend/smb.(*Fs).getConnection
func getConnection(f *smb.Fs, ctx context.Context, share string) (*smbConn, error)

// putConnection gives a connection back. If err is not one of the usual answers, rclone tries the connection
// first, and closes it if it is dead.
//
//go:linkname putConnection github.com/rclone/rclone/backend/smb.(*Fs).putConnection
func putConnection(f *smb.Fs, c **smbConn, err error)
