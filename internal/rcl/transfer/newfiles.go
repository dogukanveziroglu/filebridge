package transfer

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// forOthers are the bits for everybody but the owner of a file.
const forOthers iofs.FileMode = 0o077

// newFiles returns the target for uploads under a new name. On the local disk and on an SFTP server, nobody can lead such an upload to
// another file, see PutNew. old is the file that the new one will replace, or "", and shuts are the bits of others that it must not have.
func newFiles(to *rcl.Backend, old string, shuts iofs.FileMode, i *item, comes bool) fs.Fs {
	switch to.Fs.(type) {
	case *local.Fs, *sftp.Fs:
		return newTarget{to.Fs, to, old, shuts, i}
	}
	return evenly(to.Fs, comes)
}

// evenly returns the target for an upload that sends what is there, see rcl.InPieces. It is another one only for the backends that read with a
// large buffer, and no lens is one.
func evenly(f fs.Fs, comes bool) fs.Fs {
	if server, ok := f.(*smb.Fs); ok {
		return smbTarget{server, comes}
	}
	return toFTP(f)
}

type smbTarget struct {
	*smb.Fs
	comes bool // see rcl.InRequests
}

func (t smbTarget) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	return t.Fs.Put(ctx, rcl.InRequests(ctx, in, t.comes), src, options...)
}

// Features has PutStream, which rclone takes if nobody knows the size.
func (t smbTarget) Features() *fs.Features {
	features := *t.Fs.Features()
	features.PutStream = t.Put
	return &features
}

type newTarget struct {
	fs.Fs
	to    *rcl.Backend
	old   string
	shuts iofs.FileMode
	item  *item
}

func (t newTarget) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, _ ...fs.OpenOption) (fs.Object, error) {
	put := func() (os.FileInfo, iofs.FileMode, error) {
		return t.to.PutNew(ctx, rcl.NewFile{Name: src.Remote(), Content: rcl.InPieces(ctx, in), Size: src.Size(), Time: src.ModTime(ctx), Replaces: t.old, Shuts: t.shuts})
	}
	made, mode, err := put()
	if errors.Is(err, os.ErrExist) { // an earlier try with the same name has left it, and nothing was read yet
		if last, lookErr := lookAt(ctx, t.to, src.Remote()); lookErr == nil && last != nil && remove(ctx, t.to, last) == nil {
			made, mode, err = put()
		}
	}
	if err != nil {
		return nil, err
	}
	t.item.file, t.item.newMode = made, mode
	return t.Fs.NewObject(ctx, src.Remote())
}

// Features has PutStream, which rclone takes if nobody knows the size.
func (t newTarget) Features() *fs.Features {
	features := *t.Fs.Features()
	features.PutStream = t.Put
	return &features
}
