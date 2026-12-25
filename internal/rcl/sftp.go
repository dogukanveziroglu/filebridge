package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
)

// lstatOnSFTP describes something on an SFTP server without following a link. rclone always follows them,
// and then the server says that there is nothing if a link leads nowhere. But the sftp-server of OpenSSH
// replaces such a link when another link or a special file gets its name.
func lstatOnSFTP(ctx context.Context, f *sftp.Fs, name string) (os.FileInfo, error) {
	defer keepOpen(f)()
	_, info, err := askSFTP(ctx, f, name)
	return info, err
}

// FollowsLink reports whether something is a link that an SFTP server takes for what it leads to when it
// describes it. ProFTPD does the same when it gives a link another name: it moves the file or folder that
// the link leads to. For all other backends it is false.
func (b *Backend) FollowsLink(ctx context.Context, name string) (bool, error) {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return false, nil
	}
	name, err := b.Path(name)
	if err != nil {
		return false, err
	}
	defer keepOpen(f)()
	client, info, err := askSFTP(ctx, f, name)
	if client == nil {
		return false, err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}
	// Only a link has a target, whatever the server has just said about it.
	_, err = client.ReadLink(pathOnSFTP(f, name))
	if err != nil && !IsAnswerOfSFTP(err) {
		return false, err
	}
	return err == nil, nil
}

// askSFTP describes something without following a link, and returns the connection that has answered. The
// caller has to call keepOpen before. If there is no connection, there is an error and no client.
func askSFTP(ctx context.Context, f *sftp.Fs, name string) (*pkgsftp.Client, os.FileInfo, error) {
	for range 10 {
		if client := openClient(f); client != nil {
			info, err := client.Lstat(pathOnSFTP(f, name))
			if err == nil || IsAnswerOfSFTP(err) {
				return client, info, err
			}
			// The connection was lost. rclone takes it out of the pool and opens another one.
		}
		// See lstatOnSMB.
		if _, err := f.NewObject(ctx, name); err != nil && !errors.Is(err, fs.ErrorObjectNotFound) && !errors.Is(err, fs.ErrorIsDir) {
			return nil, nil, err
		}
	}
	return nil, nil, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q exists: all connections to the server are in use", name)
}

// IsAnswerOfSFTP reports whether an error of the SFTP library is the answer of the server to one request, so
// that the connection still works.
func IsAnswerOfSFTP(err error) bool {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	var status *pkgsftp.StatusError
	return errors.As(err, &status) && status.FxCode() != pkgsftp.ErrSSHFxNoConnection && status.FxCode() != pkgsftp.ErrSSHFxConnectionLost
}

// pathOnSFTP returns the path that the server knows for a path in the connection.
func pathOnSFTP(f *sftp.Fs, name string) string {
	value := reflect.ValueOf(f)
	return path.Join(value.Elem().FieldByName("absRoot").String(), encodingOf(value).FromStandardPath(name))
}

// openClient returns one of the connections that rclone keeps open, or nil. Several calls can use it at the
// same time.
func openClient(f *sftp.Fs) *pkgsftp.Client {
	value := reflect.ValueOf(f).Elem()
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	pool := value.FieldByName("pool")
	if pool.Len() == 0 {
		return nil
	}
	return (*pkgsftp.Client)(pool.Index(pool.Len() - 1).Elem().FieldByName("sftpClient").UnsafePointer())
}

// keepOpen keeps rclone from closing its connections until done is called, although nobody has borrowed the
// one that openClient returns. rclone does the same while it reads a file: it counts the sessions
// (backend/sftp/sftp.go:989).
func keepOpen(f *sftp.Fs) (done func()) {
	sessions := (*atomic.Int32)(reflect.ValueOf(f).Elem().FieldByName("sessions").Addr().UnsafePointer())
	sessions.Add(1)
	return func() { sessions.Add(-1) }
}
