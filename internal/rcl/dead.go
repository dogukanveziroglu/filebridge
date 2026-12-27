package rcl

import (
	"context"
	"errors"
	"io"
	"net/textproto"
	"reflect"
	"sync"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// askAgain asks a question that changes nothing, and asks it again if it has met a connection that had ended before. rclone keeps those
// to FTP and SMB servers for a minute. If such a server was restarted meanwhile, or ends what nobody uses, only the next question on
// each of them finds that out, and then rclone throws that one away. Without this, a user would see an error for each.
//
// Questions that are asked at the same time share these connections. One that finds none opens its own, and what comes of that is the
// answer. If the server is off or full, asking on would only keep the user waiting, and hide the reason behind the time limit. If
// another question takes the last connection right after this one has looked, this one asks once more than it should. How many there
// were at the beginning is the end of that.
func askAgain(ctx context.Context, o *opening, ask func() error) error {
	for old := inPool(o); ; old-- {
		opensOne := inPool(o) == 0
		if err := ask(); err == nil || ctx.Err() != nil || old <= 0 || opensOne || !hasEnded(err) {
			return err
		}
	}
}

// hasEnded reports whether an FTP or an SMB server has ended a connection. FTP servers can say so before they do it.
func hasEnded(err error) bool {
	var said *textproto.Error
	return isUnreachable(err) || errors.Is(err, io.EOF) || errors.As(err, &said) && said.Code == closing
}

// inPool returns how many connections to FTP and SMB servers an open connection has that nobody uses at the moment. A wrapper such as
// crypt has those of what is below it.
func inPool(o *opening) (n int) {
	o.any(func(f fs.Fs) bool {
		n += inPoolOf(f)
		return false
	})
	return n
}

func inPoolOf(f fs.Fs) int {
	switch f.(type) {
	case *ftp.Fs, *smb.Fs:
	default:
		return 0
	}
	value := reflect.ValueOf(f).Elem()
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	return value.FieldByName("pool").Len()
}
