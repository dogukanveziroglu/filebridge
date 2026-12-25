package rcl

import (
	"context"
	"errors"
	"reflect"
	"sync"
	_ "unsafe" // for go:linkname

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/lib/encoder"
)

// SMBShare is a share on a connection that nobody else uses. Its paths are those of the server, with a
// backslash between the names. No request may get a context, see onSMB.
type SMBShare struct {
	*smb2.Share
	encoding encoder.MultiEncoder
}

// OnSMB runs fn with a share of its own, and with a path of the connection as the server writes it. The
// error is errors.ErrUnsupported if the backend is not an SMB server.
func (b *Backend) OnSMB(ctx context.Context, path string, fn func(share *SMBShare, below string) error) error {
	f, ok := b.Fs.(*smb.Fs)
	if !ok {
		return errors.ErrUnsupported
	}
	encoding := encodingOf(reflect.ValueOf(f))
	return onSMB(b.opening.mark(ctx), f, path, func(share *smb2.Share, below string) error {
		return fn(&SMBShare{share, encoding}, below)
	})
}

// OnServer returns how the server writes a name of the connection.
func (s *SMBShare) OnServer(name string) string { return s.encoding.FromStandardName(name) }

// Remove deletes one file, link or empty folder with one try. That of the library tries again without the
// attribute "read-only" when the server refuses. It would follow a link for that, and change what the link
// leads to.
func (s *SMBShare) Remove(path string) error { return removeOnce(s.Share, path) }

//go:linkname removeOnce github.com/cloudsoda/go-smb2.(*Share).remove
func removeOnce(s *smb2.Share, path string) error

// Sent returns how many requests this connection has sent. No request may be on its way.
//
// If the server has refused to close a file, the library asks once more by itself, whenever Go collects the memory, and
// nobody can tell from outside that this has happened. So the number can be too large by one for each of these files.
func (s *SMBShare) Sent() uint64 {
	conn := reflect.ValueOf(s.Share)
	for _, name := range []string{"treeConn", "session", "conn"} {
		conn = conn.Elem().FieldByName(name)
	}
	mu := (*sync.Mutex)(conn.Elem().FieldByName("m").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	return conn.Elem().FieldByName("sequenceWindow").Uint()
}
