package transfer

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"

	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
)

// forOthers are the bits for everybody but the owner of a file.
const forOthers iofs.FileMode = 0o077

// newFiles returns the target for uploads under a new name. On the local disk and on an SFTP server, nobody can lead such an upload to
// another file, see PutNew. old is the file that the new one will replace, or "", and shuts are the bits of others that it must not have.
//
// The same is so on an SMB server for an upload whose half somebody keeps, and for a new file whose temporary name is given more than once. A small file has
// no half, and rclone needs a request less for it.
func newFiles(ctx context.Context, to *rcl.Backend, old string, shuts iofs.FileMode, i *item, src *source) fs.Fs {
	server, isOnSMB := to.Fs.(*smb.Fs)
	switch {
	case isLocal(to), isSFTP(to.Fs), isOnSMB && (queue.NewFileItem(ctx) != "" || src.half != nil && src.Size() > smallOnSMB):
		return newTarget{Fs: to.Fs, to: to, old: old, shuts: shuts, item: i, smb: server, src: src, from: src.half.begun(ctx, to, src.sums)}
	}
	return evenly(to.Fs, src.comes)
}

// evenly returns the target for an upload that sends what is there, see rcl.InPieces, and that goes into a folder which is there. It is another one only for the
// backends that read with a large buffer or would make the folder, and no lens is one.
func evenly(f fs.Fs, comes bool) fs.Fs {
	switch server := f.(type) {
	case *smb.Fs:
		return smbTarget{server, comes}
	case *webdav.Fs:
		return davTarget{server}
	}
	return toFTP(f)
}

// davTarget makes no folder for a file, see rcl.InItsFolder.
type davTarget struct{ *webdav.Fs }

func (t davTarget) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	return t.Fs.Put(rcl.InItsFolder(ctx, t.Fs, src.Remote()), in, src, options...)
}

// Features has PutStream, which rclone takes if nobody knows the size, only if that of rclone has it. Most kinds of servers want to know the length first, and for
// these rclone keeps such a file on this computer until it knows that.
func (t davTarget) Features() *fs.Features {
	features := *t.Fs.Features()
	if features.PutStream != nil {
		features.PutStream = t.Put
	}
	return &features
}

const smallOnSMB = 256 << 10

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
	smb   *smb.Fs // or nil
	src   *source
	from  *rcl.Begun // what an earlier try has left, or nil
}

func (t newTarget) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, _ ...fs.OpenOption) (fs.Object, error) {
	if t.smb != nil {
		in = rcl.InRequests(ctx, in, t.src.comes)
	} else {
		in = rcl.InPieces(ctx, in)
	}
	planned := queue.NewFileItem(ctx) != ""
	put := func() (os.FileInfo, iofs.FileMode, error) {
		return t.to.PutNew(ctx, rcl.NewFile{
			Name: src.Remote(), Content: in, Size: src.Size(), Time: src.ModTime(ctx), Replaces: t.old, Shuts: t.shuts,
			From: t.from, Flushed: t.src.half.flushed(t.src), Planned: planned,
		})
	}
	made, mode, err := put()
	if errors.Is(err, rcl.ErrNoHalf) {
		return nil, queue.BeginsAnew{Why: whyGone}
	}
	if planned && errors.Is(err, os.ErrExist) { // somebody has got the name since we have looked, and what they have stays
		return nil, err
	}
	if t.smb != nil {
		if err != nil {
			return nil, err
		}
		o, err := t.Fs.NewObject(ctx, src.Remote())
		if err == nil {
			err = o.SetModTime(ctx, src.ModTime(ctx))
		}
		return o, err
	}
	if errors.Is(err, os.ErrExist) && t.from == nil { // an earlier try with the same name has left it, and nothing was read yet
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
