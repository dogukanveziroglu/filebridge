package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"sync"
	"sync/atomic"
	_ "unsafe" // for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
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
func (b *Backend) FollowsLink(ctx context.Context, path string) (bool, error) {
	info, isLink, err := b.lookOnSFTP(ctx, path)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return false, nil
	case err != nil && IsAnswerOfSFTP(err):
		info, err = nil, nil // the target says enough
	}
	return isLink && (info == nil || info.Mode()&os.ModeSymlink == 0), err
}

// IsFolder reports whether something on the local disk or on an SFTP server is a folder, and not a link to one.
// For all other backends the error is errors.ErrUnsupported.
func (b *Backend) IsFolder(ctx context.Context, path string) (bool, error) {
	if _, ok := b.Fs.(*local.Fs); ok {
		name, err := b.OnDisk(path)
		if err != nil {
			return false, err
		}
		info, err := os.Lstat(name)
		return err == nil && info.IsDir(), err
	}
	info, isLink, err := b.lookOnSFTP(ctx, path)
	return !isLink && info != nil && info.IsDir(), err
}

// lookOnSFTP describes something on an SFTP server without following a link. There is no info if the server
// says that there is nothing. isLink says that it has a target, which only a link has, whatever info says.
func (b *Backend) lookOnSFTP(ctx context.Context, path string) (info os.FileInfo, isLink bool, err error) {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return nil, false, errors.ErrUnsupported
	}
	if path, err = b.Path(path); err != nil {
		return nil, false, err
	}
	defer keepOpen(f)()
	client, info, err := askSFTP(ctx, f, path)
	if client == nil {
		return nil, false, err
	}
	_, linkErr := client.ReadLink(pathOnSFTP(f, path))
	switch {
	case linkErr != nil && !IsAnswerOfSFTP(linkErr):
		return nil, false, linkErr
	case errors.Is(err, os.ErrNotExist):
		return nil, linkErr == nil, nil
	}
	return info, linkErr == nil, err
}

// WithSFTP runs fn with a connection to the SFTP server, which stays open until fn returns. Others use it at
// the same time. at returns the path that the server knows for one in the connection. path is where to look
// first, to see whether the connection still works. For all other backends the error is
// errors.ErrUnsupported.
func (b *Backend) WithSFTP(ctx context.Context, path string, fn func(c *pkgsftp.Client, at func(path string) string) error) error {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return errors.ErrUnsupported
	}
	defer keepOpen(f)()
	client, _, err := askSFTP(ctx, f, path)
	if client == nil {
		return err
	}
	return fn(client, func(path string) string { return pathOnSFTP(f, path) })
}

// RemoveOnSFTP sends one request to remove a file. Every server that somebody has read deletes a link itself
// then, and never what it leads to. The method of the library asks for a folder next if the server refuses,
// and there some follow links.
func RemoveOnSFTP(c *pkgsftp.Client, path string) error { return removeFile(c, path) }

//go:linkname removeFile github.com/pkg/sftp.(*Client).removeFile
func removeFile(c *pkgsftp.Client, path string) error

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
	return clientIn(pool.Index(pool.Len() - 1))
}

// clientIn returns the client in a connection of rclone.
func clientIn(connection reflect.Value) *pkgsftp.Client {
	return (*pkgsftp.Client)(connection.Elem().FieldByName("sftpClient").UnsafePointer())
}

// keepOpen keeps rclone from closing its connections until done is called, although nobody has borrowed the
// one that openClient returns. rclone does the same while it reads a file: it counts the sessions
// (backend/sftp/sftp.go:989).
func keepOpen(f *sftp.Fs) (done func()) {
	sessions := (*atomic.Int32)(reflect.ValueOf(f).Elem().FieldByName("sessions").Addr().UnsafePointer())
	sessions.Add(1)
	return func() { sessions.Add(-1) }
}
