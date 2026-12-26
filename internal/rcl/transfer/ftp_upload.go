package transfer

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"reflect"
	"time"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/fs"
)

// An FTP server knows the end of a file only by the end of its connection. With TLS 1.3 it also sends something there itself: the
// tickets with which the next connection can go on with the session. An upload does not read them. If a connection is closed with
// something unread, the system throws away what it has not sent yet, and the server gets half of the file and an error. rclone
// closes it like that. So here the end is said first, and the connection stays until the server has closed it.

// toFTP returns the target for an upload. It is another one only for an FTP server.
func toFTP(f fs.Fs) fs.Fs {
	if server, ok := f.(*ftp.Fs); ok {
		return ftpTarget{server}
	}
	return f
}

type ftpTarget struct{ *ftp.Fs }

func (t ftpTarget) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	return t.Fs.Put(ctx, untilClosed{ctx, in}, src, options...)
}

// Features has PutStream, which rclone takes if nobody knows the size.
func (t ftpTarget) Features() *fs.Features {
	features := *t.Fs.Features()
	features.PutStream = t.Put
	return &features
}

// untilClosed is a file whose upload ends when the server has read it. The library for FTP lets it write itself to the connection.
type untilClosed struct {
	ctx context.Context
	io.Reader
}

// closesWithin is how long a server can take to read the rest and to close the connection. rclone waits as long for its answer.
const closesWithin = time.Minute

func (u untilClosed) WriteTo(to io.Writer) (int64, error) {
	n, err := io.Copy(to, u.Reader)
	conn, isTLS := to.(*tls.Conn)
	if err != nil || !isTLS {
		return n, err
	}
	ctx, cancel := context.WithTimeout(u.ctx, closesWithin)
	defer cancel()
	defer context.AfterFunc(ctx, func() { _ = conn.NetConn().Close() })()
	if err := conn.HandshakeContext(ctx); err != nil { // an empty file has not begun one
		return n, err
	}
	if err := conn.CloseWrite(); err != nil {
		return n, err
	}
	// Some servers may wait for the end of the connection and not for that of TLS. rclone has put its own type around it, unless it
	// goes through a proxy.
	if wrapped := reflect.Indirect(reflect.ValueOf(conn.NetConn())); wrapped.Kind() == reflect.Struct {
		if inner := wrapped.FieldByName("Conn"); inner.IsValid() && inner.CanInterface() {
			if raw, ok := inner.Interface().(*net.TCPConn); ok {
				_ = raw.CloseWrite()
			}
		}
	}
	_, _ = io.Copy(io.Discard, conn) // whether the file has arrived is in the answer to the command
	return n, nil
}
