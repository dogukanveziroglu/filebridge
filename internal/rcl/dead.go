package rcl

import (
	"context"
	"errors"
	"io"
	"net/textproto"
	"reflect"
	"sync"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// askAgain asks a question that changes nothing, and asks it again if it has met a connection that had ended before. rclone keeps those
// to FTP, SFTP and SMB servers for a minute. If such a server was restarted meanwhile, or ends what nobody uses, only the next question on
// each of them finds that out, and then rclone throws that one away. Without this, a user would see an error for each. rclone looks by
// itself whether an SSH connection has ended, but it gets to know that a moment after whoever was using the connection. And if only the
// program that serves the files has ended, the SSH connection is still there.
//
// Questions that are asked at the same time share these connections. One that finds none opens its own, and what comes of that is the
// answer. If the server is off or full, asking on would only keep the user waiting, and hide the reason behind the time limit. If
// another question takes the last connection right after this one has looked, this one asks once more than it should. And whoever has used a
// connection until now, such as a stream that has just ended, can still put it back meanwhile. So how many there were at the beginning says
// nothing about the end: it comes after maxDead.
func askAgain(ctx context.Context, o *opening, ask func() error) error {
	for dead := 0; ; dead++ {
		opensOne := inPool(o) == 0
		if err := ask(); err == nil || ctx.Err() != nil || dead == maxDead || opensOne || !hasEnded(err) {
			return err
		}
	}
}

// AskAgain is askAgain for the callers of Use.
func (b *Backend) AskAgain(ctx context.Context, ask func() error) error {
	return askAgain(ctx, b.opening, ask)
}

// hasEnded reports whether an FTP, SFTP or SMB server has ended a connection. FTP servers can say so before they do it.
func hasEnded(err error) bool {
	var said *textproto.Error
	return isUnreachable(err) || errors.Is(err, io.EOF) || errors.As(err, &said) && said.Code == closing
}

// inPool returns how many connections to FTP, SFTP and SMB servers an open connection has that nobody uses at the moment. A wrapper such as
// crypt has those of what is below it. An SSH connection of which rclone knows that it has ended does not count: the next question opens
// another one in its place.
func inPool(o *opening) (n int) {
	o.any(func(f fs.Fs) bool {
		n += inPoolOf(f)
		return false
	})
	return n
}

func inPoolOf(f fs.Fs) (n int) {
	switch f.(type) {
	case *ftp.Fs, *sftp.Fs, *smb.Fs:
	default:
		return 0
	}
	value := reflect.ValueOf(f).Elem()
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	pool := value.FieldByName("pool")
	if _, ok := f.(*sftp.Fs); !ok {
		return pool.Len()
	}
	for i := range pool.Len() {
		if pool.Index(i).Elem().FieldByName("err").Len() == 0 { // the channel in which rclone finds the end
			n++
		}
	}
	return n
}
