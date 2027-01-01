package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"

	"github.com/cloudsoda/go-smb2"
	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/smb"
)

// This file is for uploads that go on with what an earlier one has left, on the local disk, on SFTP and on SMB servers. See docs/design/resume.md.

// Begun is a file that an earlier PutNew has not finished.
type Begun struct {
	At   int64       // how much of it stays as it is; the new content comes behind that
	Mode fs.FileMode // what the last call has said with Flushed
	// Check looks at what is there, through the open file. Nothing is written before it has said yes.
	Check func(half io.ReaderAt) error
}

// ErrNoHalf says that a file which PutNew shall go on with is not there any more, or is something else.
var ErrNoHalf = errors.New("the unfinished file is not there any more")

// FlushEvery is how often PutNew waits until all that it has written is on the disk of the target. What takes less than that is written in one go.
var FlushEvery = 10 * time.Second

// errNotFlushed says that a server has refused to bring a file to its disk, and that it still takes the rest of it. Some do that each time.
var errNotFlushed = errors.New("the server does not bring the file to its disk")

// flushPatience is how much longer than for other questions a server may say nothing while it writes to its disk.
const flushPatience = 2 * time.Minute

// piece is the content until the next flush.
type piece struct {
	*sized
	until    time.Time
	hasBegun bool
	ended    bool // there is no more
}

func (p *piece) Read(b []byte) (int, error) {
	if p.hasBegun && !time.Now().Before(p.until) {
		return 0, io.EOF
	}
	n, err := p.sized.Read(b)
	p.hasBegun = true
	p.ended = p.ended || err == io.EOF
	return n, err
}

// Size is for the library for SFTP, which sends more at once if there is more.
func (p *piece) Size() int64 { return max(p.size-p.read, 0) }

// writeFlushed writes the content behind what is there already, and flushes it now and then. last is how much of the file was on the disk then, or 0. After
// errNotFlushed, the rest is written as if nobody kept halves: the copy is proven at the end in any case.
func (n NewFile) writeFlushed(ctx context.Context, in *sized, mode fs.FileMode, write func(io.Reader) error, flush func() error) (last int64, err error) {
	if n.Flushed == nil {
		return 0, write(in)
	}
	at := int64(0)
	if n.From != nil {
		at = n.From.At
	}
	for hasFlushed := n.From != nil; ; hasFlushed = true {
		p := &piece{sized: in, until: time.Now().Add(FlushEvery)}
		if err := write(p); err != nil {
			return last, err
		}
		if p.ended && !hasFlushed {
			return last, nil // a small one, and the proof comes right after it
		}
		Patience(ctx, flushPatience)
		if err := flush(); errors.Is(err, errNotFlushed) {
			if p.ended {
				return last, nil
			}
			return last, write(in)
		} else if err != nil {
			return last, err
		}
		Progress(ctx)
		last = at + in.read
		n.Flushed(last, mode)
		if p.ended {
			return last, nil
		}
	}
}

// opensHalf checks what somebody has found under the name of an unfinished file, before anything is written.
func (n NewFile) opensHalf(info os.FileInfo, half io.ReaderAt) error {
	if info == nil || !info.Mode().IsRegular() || info.Size() < n.From.At || info.Size() > n.Size {
		return ErrNoHalf
	}
	if n.From.Check == nil {
		return nil
	}
	return n.From.Check(half)
}

// goOnOnDisk opens an unfinished file on the local disk. It makes nothing and empties nothing.
func goOnOnDisk(ctx context.Context, f *local.Fs, n NewFile) (out *os.File, first fs.FileMode, err error) {
	out, info, err := openRegular(ctx, pathOnDisk(f, n.Name), os.O_RDWR, false)
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrOther), errors.Is(err, os.ErrPermission): // which it is each time
		return nil, 0, ErrNoHalf
	case err != nil:
		return nil, 0, err
	}
	if err = n.opensHalf(info, out); err == nil {
		_, err = out.Seek(n.From.At, io.SeekStart)
	}
	if err != nil {
		return nil, 0, errors.Join(err, out.Close())
	}
	if first = n.From.Mode; first == 0 {
		first = info.Mode().Perm()
	}
	return out, first, nil
}

// halfAtServer is an unfinished file at a server. What is read of it counts as content.
type halfAtServer struct {
	ctx context.Context
	at  io.ReaderAt
}

func (h halfAtServer) ReadAt(b []byte, from int64) (n int, err error) {
	for n < len(b) && err == nil {
		most := max(1, min(pace.In(h.ctx).Piece(pace.Down), mostAtOnce, len(b)-n))
		var got int
		if got, err = h.at.ReadAt(b[n:n+most], from+int64(n)); got > 0 {
			n += got
			if err := takeTurn(h.ctx, pace.Down, got); err != nil {
				return n, err
			}
		}
		if n == len(b) {
			return n, nil
		}
	}
	return n, err
}

// goOnOnSFTP is goOnOnDisk for a server. Those with the library github.com/pkg/sftp can open a file for reading or for writing, and not for both.
func goOnOnSFTP(ctx context.Context, client *pkgsftp.Client, name string, n NewFile) (o *openedOnSFTP, err error) {
	look := func() (os.FileInfo, error) {
		info, err := client.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoHalf
		}
		return info, err
	}
	open := func(mode int) (*pkgsftp.File, error) {
		file, err := client.OpenFile(name, mode)
		if IsAnswerOfSFTP(err) {
			err = ErrNoHalf // such as a server that lets nobody read what it was sent
		}
		return file, err
	}
	info, err := look()
	if err != nil {
		return nil, err
	}
	half, err := open(os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	err = n.opensHalf(info, halfAtServer{ctx, half})
	if closeErr := half.Close(); err == nil && !IsAnswerOfSFTP(closeErr) {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	o = &openedOnSFTP{client: client, path: name, done: func() {}}
	if o.file, err = open(os.O_WRONLY); err != nil {
		return nil, err
	}
	// Some servers empty every file that is opened to write into it, and what comes behind the place would leave a hole in front of it.
	if o.info, err = look(); err == nil && (!o.info.Mode().IsRegular() || o.info.Size() < n.From.At) {
		err = ErrNoHalf
	}
	if err == nil {
		_, err = o.file.Seek(n.From.At, io.SeekStart)
	}
	if err != nil {
		o.close()
		return nil, err
	}
	return o, nil
}

// flush waits until a server has all of an open file on its disk, if it knows such a request. OpenSSH does since 2013.
func (o *openedOnSFTP) flush() error {
	if _, knows := o.client.HasExtension("fsync@openssh.com"); !knows {
		return nil
	}
	return flushedOnSFTP(o.file.Sync())
}

// flushedOnSFTP reads the answer to a flush. OpenSSH says "bad message" for a file system without such a call, which is as good as a server without the
// request.
func flushedOnSFTP(err error) error {
	var status *pkgsftp.StatusError
	if errors.As(err, &status) && (status.FxCode() == pkgsftp.ErrSSHFxOpUnsupported || status.FxCode() == pkgsftp.ErrSSHFxBadMessage) {
		return nil
	} else if IsAnswerOfSFTP(err) {
		return errNotFlushed
	}
	return err
}

// flushedOnSMB is flushedOnSFTP for an SMB server.
func flushedOnSMB(err error) error {
	if isStatus(err, smbNotSupported, smbNoSuchRequest) {
		return nil
	} else if errors.As(err, new(*smb2.ResponseError)) {
		return errNotFlushed
	}
	return err
}

// putOnSMB writes a file on an SMB server. rclone does the same, but it deletes what it has written when the line breaks. The caller sets the time.
func putOnSMB(ctx context.Context, f *smb.Fs, n NewFile) (made os.FileInfo, err error) {
	err = onSMB(ctx, f, n.Name, func(share *smb2.Share, below string) (err error) {
		how := os.O_RDWR | os.O_CREATE | os.O_EXCL
		if n.From != nil {
			info, err := lstatInShare(share, below)
			if err != nil {
				return err
			}
			if info == nil || !info.Mode().IsRegular() {
				return ErrNoHalf
			}
			how = os.O_RDWR
		}
		out, err := share.OpenFile(below, how, 0o644)
		if n.From != nil && (errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist)) {
			return ErrNoHalf
		} else if err != nil {
			return err
		}
		last := int64(0)
		defer func() {
			if closeErr := out.Close(); err == nil {
				err = closeErr
			}
			if err != nil && last == 0 && n.From == nil && !n.Planned {
				_ = removeOnce(share, below)
			}
		}()
		if n.From != nil {
			info, err := out.Stat()
			if err != nil {
				return err
			}
			if err := n.opensHalf(info, halfAtServer{ctx, out}); err != nil {
				return err
			}
			if _, err := out.Seek(n.From.At, io.SeekStart); err != nil {
				return err
			}
		}
		Progress(ctx)
		in := &sized{Reader: n.Content, size: n.rest()}
		last, err = n.writeFlushed(ctx, in, 0, func(in io.Reader) error {
			_, err := out.ReadFrom(in)
			return err
		}, func() error {
			return flushedOnSMB(out.Sync())
		})
		if err != nil {
			return err
		}
		if made, err = out.Stat(); err == nil && made.Size() != n.Size {
			err = fmt.Errorf("the copy is not the same as the source: it has %d bytes instead of %d", made.Size(), n.Size)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return made, nil
}

// What a server says that has no such request.
const (
	smbNotSupported  = 0xC00000BB
	smbNoSuchRequest = 0xC0000010
)

// lstatInShare returns nil if nothing has the name.
func lstatInShare(share *smb2.Share, path string) (os.FileInfo, error) {
	info, err := share.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return info, err
}

// rest is how much is still to be written.
func (n NewFile) rest() int64 {
	if n.From == nil || n.Size < 0 {
		return n.Size
	}
	return n.Size - n.From.At
}

// folderOnDisk returns the folder of a path in a connection.
func folderOnDisk(name string) string {
	if folder := path.Dir(name); folder != "." {
		return folder
	}
	return ""
}
