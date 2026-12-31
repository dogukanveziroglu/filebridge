package rcl

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/textproto"
	"os"
	"reflect"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
)

// This file gives a file that is at the server already another time.

// SetsTimes reports whether SetTime can work. It asks nobody: what an FTP server can do was asked when the connection was made, and over WebDAV only
// a Nextcloud and an ownCloud can do it. An object store keeps the time of a file in a note beside the content, and to change that means to copy the
// whole object, which can cost money and hours, makes one more version of it, and could take away what somebody else has just put there.
func (b *Backend) SetsTimes() bool {
	switch f := b.Fs.(type) {
	case *local.Fs:
		return !isOn(f, "NoSetModTime")
	case *sftp.Fs:
		return isOn(f, "SetModTime")
	case *smb.Fs:
		return true
	case *ftp.Fs:
		return f.Precision() != fs.ModTimeNotSupported
	case *webdav.Fs:
		return reflect.ValueOf(f).Elem().FieldByName("propsetMtime").Bool()
	}
	return false
}

// SetTime gives a file another time, if it is still the one that is describes, as Look has just said it, with the time of TimeOnFTP: ErrOther. Most servers
// take only a name, so for the time of one request another file can still come to its place. A link there is not followed where the server says what is one.
// The error is errors.ErrUnsupported if the server does not know the request, ErrRefused if it does not do it for this file, and ErrTime if it cannot keep a
// time like this. A server can also say yes and do nothing, so somebody has to look.
func (b *Backend) SetTime(ctx context.Context, name string, is wire.Entry, to time.Time) error {
	if !b.SetsTimes() {
		return errors.ErrUnsupported
	}
	asked := name
	name, err := b.Path(name)
	if err != nil {
		return err
	}
	if to.Before(time.Unix(0, math.MinInt64)) || to.After(time.Unix(0, math.MaxInt64)) {
		return ErrTime
	}
	isIt := func(now os.FileInfo, isSame func(a, b time.Time) bool) bool {
		return now.Mode().IsRegular() && (is.Size == nil || *is.Size == now.Size()) && (is.MTime == nil || isSame(*is.MTime, now.ModTime()))
	}
	switch f := b.Fs.(type) {
	case *local.Fs:
		return setTimeOf(ctx, pathOnDisk(f, name), func(now os.FileInfo) bool { return isIt(now, time.Time.Equal) }, to)
	case *sftp.Fs:
		if to.Unix() < 0 || to.Unix() > math.MaxUint32 {
			return ErrTime
		}
		defer keepOpen(f)()
		client, info, err := askSFTP(ctx, f, name)
		switch {
		case err != nil:
		case info.Mode()&os.ModeSymlink != 0: // a look shows it as what it leads to
			err = b.ErrLinkTime(name)
		case !isIt(info, isAt):
			err = errOther(name)
		}
		if err != nil {
			return err
		}
		return setTimeOnSFTP(&openedOnSFTP{client: client, path: pathOnSFTP(f, name), info: info, done: func() {}}, to)
	}
	start := time.Now()
	o, err := b.Fs.NewObject(ctx, name)
	if err != nil {
		return err
	}
	now := newEntry(ctx, b.Fs, o, name, start)
	if now.MTime == nil {
		if now.MTime, err = b.TimeOnFTP(ctx, asked); err != nil {
			return err
		}
	}
	hasSize := is.Size == nil || now.Size != nil && *now.Size == *is.Size
	isSame := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	if !hasSize || !isSame(now.MTime, is.MTime) || is.MTime == nil && !isSame(now.Listed, is.Listed) {
		return errOther(name)
	}
	err = o.SetModTime(ctx, to)
	var said *textproto.Error
	switch {
	case errors.Is(err, fs.ErrorCantSetModTime): // a Nextcloud knows the request, and has answered for this file
		return ErrRefused
	case errors.As(err, &said) && (said.Code == 500 || said.Code == 502 || said.Code == 504):
		return errors.ErrUnsupported
	case errors.As(err, &said) && (said.Code == 550 || said.Code == 553): // most servers do it only for the owner of a file
		return ErrRefused
	}
	return err
}

// ErrLinkTime is the error for a link.
func (b *Backend) ErrLinkTime(name string) error {
	return wire.Errorf(wire.CodeRemoteDenied, "%q is a link, and the time of what it leads to stays as it is", b.Shown(name))
}

// ErrTime means that a server cannot keep a time, such as one from before 1970 over SFTP.
var ErrTime = fmt.Errorf("the server cannot keep this time: %w", errors.ErrUnsupported)

// ErrRefused means that a server can do it, but not for this file, such as one that somebody has shared only to read.
var ErrRefused = fmt.Errorf("the server does not change the time of this file: %w", errors.ErrUnsupported)

// setTimeOf is SetTime on the local disk. Its owner can do that also with a file that he may not read.
func setTimeOf(ctx context.Context, name string, isIt func(now os.FileInfo) bool, to time.Time) error {
	file, info, err := openToRead(ctx, name, false)
	if errors.Is(err, os.ErrPermission) {
		if info, err = os.Lstat(name); err == nil && !isIt(info) {
			err = errOther(name)
		}
		if err != nil {
			return err
		}
		return setTimeOfName(name, to)
	}
	if err != nil {
		return err
	}
	if !isIt(info) {
		return errors.Join(errOther(name), file.Close())
	}
	return errors.Join(setTimeOnDisk(file, to), file.Close())
}

// setTimeOnSFTP changes the open file, so that nobody can put a link in its place that leads to another one. Some servers refuse that or do nothing,
// and change only what has a name. So it is with a file that its owner may not read.
func setTimeOnSFTP(o *openedOnSFTP, to time.Time) error {
	defer o.close()
	byName := func() error {
		if err := o.compare(o.client.Lstat(o.path)); err != nil {
			return err
		}
		return o.client.Chtimes(o.path, to, to)
	}
	err := o.open()
	if errors.Is(err, os.ErrPermission) {
		return orUnknown(byName())
	}
	if err == nil {
		err = setTimeOfOpened(o.client, o.file, to)
	}
	switch now, lookErr := o.client.Lstat(o.path); {
	case err != nil && !isUnknownToSFTP(err):
		return err
	case lookErr != nil:
		return lookErr
	case err == nil && isAt(now.ModTime(), to):
		return nil
	}
	return orUnknown(byName())
}

func orUnknown(err error) error {
	if isUnknownToSFTP(err) {
		return errors.ErrUnsupported
	}
	return err
}
