package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
)

// While a file is replaced, there is no file with its name for a moment. What is here needs only one request
// where rclone sends several, and does not follow links.

// RenameOnSFTP sends the simple rename of SFTP, and nothing before or after it. By the protocol, it fails if
// something has the new name. isSent is false if nothing can have reached the server. For all other backends
// the error is errors.ErrUnsupported.
//
// Until the answer, the connection belongs to this call, as in rclone: a server keeps to the order of the requests, so
// everybody else would have to wait for a slow disk too. And rclone keeps none that was lost meanwhile.
func (b *Backend) RenameOnSFTP(ctx context.Context, from, to string) (isSent bool, err error) {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return false, errors.ErrUnsupported
	}
	conn, err := getSFTPConnection(f, ctx)
	if err != nil {
		return false, err
	}
	err = conn.sftpClient.Rename(pathOnSFTP(f, from), pathOnSFTP(f, to))
	putSFTPConnection(f, &conn, err)
	return true, err
}

// Reading returns a context for reading a whole file in a call with the short time limit of UseSoon. Between two
// signs of life, the server may be silent as long as in Use.
func (r *Runtime) Reading(ctx context.Context) context.Context {
	long := context.WithValue(ctx, progressKey{}, func() {
		progress(ctx)
		Patience(ctx, r.limits.transfer-r.limits.call)
	})
	progress(long)
	return long
}

// LookAtSelf is Look with one request, on the local disk and on SFTP and SMB servers. There, a link is always
// a link, and not what it leads to. On all other servers it is Look, but an FTP server that can say enough about one
// file is not asked for the whole folder of a place that is ours. The rights are those of a file, on the local
// disk and on SFTP servers, and otherwise nil. If an SMB server does not show what is a link, it is asked for more,
// except for a place that is ours, where nothing can be that this engine has not put there. The error is ErrUntold if
// it does not answer that.
func (b *Backend) LookAtSelf(ctx context.Context, name string, isOurs bool) (entry wire.Entry, rights *Rights, err error) {
	if name, err = b.Path(name); err != nil {
		return wire.Entry{}, nil, err
	}
	var info os.FileInfo
	if f, ok := b.Fs.(*smb.Fs); ok && !isShare(f, name) {
		info, err = lstatOnSMB(b.opening.mark(ctx), f, name, !isOurs)
	} else {
		info, err = b.lstat(ctx, name)
	}
	if err == nil {
		rights, err = b.rightsIn(name, info)
	}
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		if isOurs { // its folder has all files that were replaced before, and Look can want the whole list for each new one
			start := time.Now()
			if kind, err := b.SureKindOnFTP(ctx, name); err != nil {
				return wire.Entry{}, nil, err
			} else if kind == wire.File {
				o, err := b.Fs.NewObject(ctx, name) // which asks for the same facts
				if err == nil {
					return newEntry(ctx, b.Fs, o, path.Base(name), start), nil, nil
				} else if !isNotFound(err) {
					return wire.Entry{}, nil, err
				}
			}
		}
		entry, err = b.Look(ctx, name)
		return entry, nil, err
	case isMissing(err), errors.Is(err, syscall.ENOTDIR):
		return wire.Entry{}, nil, errMissing(b.Fs, name)
	case err != nil:
		return wire.Entry{}, nil, err
	}
	progress(ctx)
	entry = withRawPath(wire.Entry{Name: path.Base(name), Path: name, Kind: wire.Special})
	switch mode := info.Mode(); {
	case mode.IsRegular():
		size, t := info.Size(), info.ModTime().UTC()
		entry.Kind, entry.Size = wire.File, &size
		if SaysTime(t) {
			entry.MTime = &t
		}
		if rights != nil {
			entry.Mode = shownMode(rights.mode)
		}
	case mode.IsDir():
		entry.Kind = wire.Folder
	case mode&os.ModeSymlink != 0:
		entry.Kind = wire.Link
	}
	return entry, rights, nil
}

// lstat describes something without following a link, on the local disk and on SFTP and SMB servers. For all other
// backends the error is errors.ErrUnsupported.
func (b *Backend) lstat(ctx context.Context, name string) (os.FileInfo, error) {
	if disk, ok := b.Fs.(*local.Fs); ok {
		return os.Lstat(pathOnDisk(disk, name))
	}
	return lstatOnServer(ctx, b.Fs, name)
}

// HasTwin reports whether a folder of an SMB server has a name in two spellings that differ only in case. The disk
// of a server can have both, but Samba finds the one under the name of the other as soon as that is free. For all
// other backends it is false.
func (b *Backend) HasTwin(ctx context.Context, name string) (bool, error) {
	f, ok := b.Fs.(*smb.Fs)
	if !ok {
		return false, nil
	}
	name, err := b.Path(name)
	if err != nil {
		return false, err
	}
	folder, last := path.Split(name)
	// The server sends only the names that fit to a pattern. In a folder with 20,000 files, that takes a tenth of
	// the time (measured).
	encoding := encodingOf(reflect.ValueOf(f))
	pattern := strings.Map(func(r rune) rune {
		if unicode.ToUpper(r) != unicode.ToLower(r) || r == '[' || r == ']' {
			return '?'
		}
		return r
	}, encoding.FromStandardName(last))
	var names []string
	err = onSMB(ctx, f, name, func(share *smb2.Share, below string) error {
		above := below[:strings.LastIndex(below, `\`)+1]
		if strings.ContainsAny(above, "*?[") {
			return nil // the library would take it for a pattern too, and look into other folders
		}
		found, err := share.Glob(above + pattern)
		for _, other := range found {
			names = append(names, encoding.ToStandardName(other[strings.LastIndex(other, `\`)+1:]))
		}
		return err
	})
	isAlike := func(other string) bool { return strings.EqualFold(other, last) }
	if err != nil || !slices.ContainsFunc(names, isAlike) { // the name can have another character of a pattern
		if names, _, err = b.NamesIn(ctx, strings.TrimSuffix(folder, "/")); err != nil {
			return false, err
		}
	}
	return len(slices.DeleteFunc(names, func(other string) bool { return !isAlike(other) })) > 1, nil
}
