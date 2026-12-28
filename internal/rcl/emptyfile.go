package rcl

import (
	"context"
	"errors"
	"os"
	"strings"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
)

// MakeEmpty makes an empty file on the local disk or on an SFTP server, directly under its name. The disk or the server itself
// refuses a name that something has, also a link to nowhere and what somebody has made a moment ago: os.ErrExist. It makes no
// folder. For all other backends the error is errors.ErrUnsupported.
func (b *Backend) MakeEmpty(ctx context.Context, path string) error {
	const isNew = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	path, err := b.Path(path)
	if err != nil {
		return err
	}
	switch f := b.Fs.(type) {
	case *local.Fs:
		file, err := os.OpenFile(pathOnDisk(f, path), isNew, 0o666)
		if err != nil {
			return err
		}
		if err := flushAndClose(file); err != nil {
			return err
		}
		return b.Flush(path[:max(0, strings.LastIndex(path, "/"))])
	case *sftp.Fs:
		return b.WithOwnSFTP(ctx, func(c *pkgsftp.Client, at func(path string) string) error {
			if _, err := c.Lstat(at(path)); err == nil {
				return os.ErrExist // a server that does not know that word would make what a link to nowhere leads to
			}
			file, err := c.OpenFile(at(path), isNew)
			if err != nil {
				if IsAnswerOfSFTP(err) { // which is only "failure" from OpenSSH
					if _, lookErr := c.Lstat(at(path)); lookErr == nil {
						return os.ErrExist
					}
				}
				return err
			}
			// A server that does not know that word has opened what was there. Nothing in it has changed.
			info, err := file.Stat()
			if err = errors.Join(err, file.Close()); err == nil && info.Size() > 0 {
				err = os.ErrExist
			}
			return err
		})
	}
	return errors.ErrUnsupported
}
