package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
)

// lstatOnSFTP describes something on an SFTP server without following a link. rclone always follows them,
// and then the server says that there is nothing if a link leads nowhere. But the sftp-server of OpenSSH
// replaces such a link when another link or a special file gets its name.
func lstatOnSFTP(ctx context.Context, f *sftp.Fs, name string) (os.FileInfo, error) {
	value := reflect.ValueOf(f)
	full := path.Join(value.Elem().FieldByName("absRoot").String(), encodingOf(value).FromStandardPath(name))
	for range 10 {
		if client := openClient(f); client != nil {
			info, err := client.Lstat(full)
			if err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.As(err, new(*pkgsftp.StatusError)) {
				return info, err
			}
			// The connection was lost. rclone takes it out of the pool and opens another one.
		}
		// See lstatOnSMB.
		if _, err := f.NewObject(ctx, name); err != nil && !errors.Is(err, fs.ErrorObjectNotFound) && !errors.Is(err, fs.ErrorIsDir) {
			return nil, err
		}
	}
	return nil, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q exists: all connections to the server are in use", name)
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
