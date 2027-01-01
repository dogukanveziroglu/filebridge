package rcl

import (
	"context"
	"errors"
	"net/http"
	"path"
	"reflect"
	"sync/atomic"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
)

// Before it sends a file and before it gives one another name, rclone makes the folder in which that goes (mkParentDir in the backends for FTP, SFTP and WebDAV).
// Here every caller has seen that folder a moment before. If it is missing now, its disk has gone, and a new folder on the disk below would be in the way when
// the disk comes back: then it gets another name, or none at all. So what is here leaves that step out, and the server says that there is no such folder.

// NewOnFTP returns a file under a name that the caller is about to send to an FTP server. To send it is all that Put of rclone does after it has made the folder.
func NewOnFTP(f *ftp.Fs, remote string) *ftp.Object {
	o := new(ftp.Object)
	value := reflect.ValueOf(o).Elem()
	*(**ftp.Fs)(value.FieldByName("fs").Addr().UnsafePointer()) = f
	*(*string)(value.FieldByName("remote").Addr().UnsafePointer()) = remote
	return o
}

// RenameOnFTP is the rename of rclone for files and folders, and nothing before or after it. The server can replace what has the new name, so the caller looks
// before. isSent is false if nothing can have reached the server. For all other backends the error is errors.ErrUnsupported.
func (b *Backend) RenameOnFTP(ctx context.Context, from, to string) (isSent bool, err error) {
	f, ok := b.Fs.(*ftp.Fs)
	if !ok {
		return false, errors.ErrUnsupported
	}
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return false, err
	}
	err = conn.Rename(b.FTPPath(from), b.FTPPath(to))
	putFTPConnection(f, &conn, err)
	return true, err
}

type folderKey struct{}

// InItsFolder returns a context for one Put, Move or DirMove to a WebDAV server. The first MKCOL that rclone sends then is for the folder, and that is answered
// here. The later ones are about other folders, such as that for the parts of a large file at Nextcloud.
func InItsFolder(ctx context.Context, f fs.Fs, remote string) context.Context {
	if _, ok := f.(*webdav.Fs); !ok || path.Dir(path.Join(f.Root(), remote)) == "." { // rclone never makes the root of the server
		return ctx
	}
	return context.WithValue(ctx, folderKey{}, new(atomic.Bool))
}

// keepFolder answers the request for a folder that is there, see InItsFolder. The server would say the same: it has something with this name.
type keepFolder struct{ next http.RoundTripper }

func (k keepFolder) RoundTrip(req *http.Request) (*http.Response, error) {
	isAnswered, _ := req.Context().Value(folderKey{}).(*atomic.Bool)
	if req.Method != "MKCOL" || isAnswered == nil || isAnswered.Swap(true) {
		return k.next.RoundTrip(req)
	}
	const status = http.StatusMethodNotAllowed
	return &http.Response{Status: "405 " + http.StatusText(status), StatusCode: status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}
