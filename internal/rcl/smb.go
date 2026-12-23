package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"strings"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// lstatOnSMB describes something on an SMB server without following a link. rclone always follows them,
// and Samba says that there is nothing if a link leads nowhere or out of the share. But a file that gets
// the name of such a link ends where the link leads to.
func lstatOnSMB(ctx context.Context, f *smb.Fs, name string) (os.FileInfo, error) {
	shareName, below, _ := strings.Cut(path.Join(f.Root(), name), "/")
	below = strings.ReplaceAll(encodingOf(reflect.ValueOf(f)).FromStandardPath(below), "/", `\`)
	for range 10 {
		if share := openShare(f, shareName); share != nil {
			return share.Lstat(below) // to its end, because a file that is left open cannot be renamed
		}
		// Others use all of the connections. After a question there is one more, or one is free again.
		if _, err := f.NewObject(ctx, name); err != nil && !errors.Is(err, fs.ErrorObjectNotFound) && !errors.Is(err, fs.ErrorIsDir) {
			return nil, err
		}
	}
	return nil, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q exists: all connections to the server are in use", name)
}

// openShare returns a share of one of the connections that rclone keeps open, or nil. Several calls can
// use it at the same time.
func openShare(f *smb.Fs, name string) *smb2.Share {
	value := reflect.ValueOf(f).Elem()
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	pool := value.FieldByName("pool")
	for i := range pool.Len() {
		if c := pool.Index(i).Elem(); c.FieldByName("shareName").String() == name {
			return (*smb2.Share)(c.FieldByName("smbShare").UnsafePointer())
		}
	}
	return nil
}
