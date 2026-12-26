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
func askAgain(ctx context.Context, f fs.Fs, ask func() error) error {
	for old := inPool(f); ; old-- {
		if err := ask(); err == nil || ctx.Err() != nil || old <= 0 || !hasEnded(err) {
			return err
		}
	}
}

// hasEnded reports whether an FTP or an SMB server has ended a connection. FTP servers can say so before they do it.
func hasEnded(err error) bool {
	var said *textproto.Error
	return isUnreachable(err) || errors.Is(err, io.EOF) || errors.As(err, &said) && said.Code == closing
}

// inPool returns how many connections to an FTP or an SMB server rclone has that nobody uses at the moment.
func inPool(f fs.Fs) int {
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
