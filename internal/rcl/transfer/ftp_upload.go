package transfer

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"reflect"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"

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
	o := rcl.NewOnFTP(t.Fs, src.Remote())
	return o, o.Update(ctx, t.untilClosed(ctx, in), src, options...)
}

// untilClosed returns the file for an upload. The server can take as long to read the rest and to close the connection as rclone waits
// for its answer afterwards, which the user can change for a slow one, and at least a minute.
func (t ftpTarget) untilClosed(ctx context.Context, in io.Reader) untilClosed {
	limit := time.Duration(reflect.ValueOf(t.Fs).Elem().FieldByName("opt").FieldByName("ShutTimeout").Int())
	return untilClosed{ctx, rcl.InPieces(ctx, in), max(time.Minute, limit)}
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
	limit time.Duration
}

func (u untilClosed) WriteTo(to io.Writer) (int64, error) {
	n, err := io.Copy(to, u.Reader)
	conn, isTLS := to.(*tls.Conn)
	if err != nil || !isTLS {
		return n, err
	}
	ctx, cancel := context.WithTimeout(u.ctx, u.limit)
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
	// The time limit for a copy that does not get on is longer for this. Nothing here is an answer of the server.
	rcl.Patience(ctx, u.limit)
	for {
		// By itself, rclone's connection gives up some minutes after the last thing that has arrived. Here only the limit from above counts.
		_ = conn.SetReadDeadline(time.Now().Add(u.limit))
		_, err := io.Copy(io.Discard, conn) // whether the file has arrived is in the answer to the command
		if slow, ok := errors.AsType[net.Error](err); !ok || !slow.Timeout() || ctx.Err() != nil {
			return n, nil
		}
	}
}
