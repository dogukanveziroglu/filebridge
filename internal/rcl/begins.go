package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/lib/encoder"
)

// Begins returns the folder of the server in which a connection begins, and an absolute path of the server, both as the server writes them
// itself, without links, but with their names as rclone shows them. So whoever has the two can see whether one is in the other. It is for SFTP and FTP, the only ones where a path
// that begins with a slash is another one than without it: a connection without a root begins in the folder of the user there.
func (r *Runtime) Begins(ctx context.Context, id, absolute string) (begin, written string, err error) {
	c, err := r.store.Connection(id)
	if err != nil {
		return "", "", err
	}
	err = r.UseSoon(ctx, id, func(ctx context.Context, b *Backend) (err error) {
		switch f := b.Fs.(type) {
		case *sftp.Fs:
			begin, written, err = beginsOnSFTP(ctx, f, sentAs(b.Fs, c.Options["encoding"], absolute))
		case *ftp.Fs:
			begin, written, err = b.beginsOnFTP(ctx, sentAs(b.Fs, c.Options["encoding"], absolute))
		default:
			return wire.Errorf(wire.CodeNotSupported, "this service has no paths that begin with a slash")
		}
		encoding := encodingOf(reflect.ValueOf(b.Fs))
		begin, written = encoding.ToStandardPath(begin), encoding.ToStandardPath(written)
		return err
	})
	if err != nil {
		return "", "", err
	}
	return toCompare(begin, written)
}

// sentAs returns an absolute path as rclone sends it with a value of its option encoding, which can be empty. Over SFTP that can be another one than the
// engine has set, and then a quote sign in a name leads to another folder, see ownEncoding.
func sentAs(f fs.Fs, value, absolute string) string {
	encoding := encodingOf(reflect.ValueOf(f))
	if _, isSFTP := f.(*sftp.Fs); isSFTP {
		if encoding = encoder.Base; value != "" && encoding.Set(value) != nil {
			encoding = encodingOf(reflect.ValueOf(f))
		}
	}
	if encoding == encoder.EncodeRaw {
		absolute = exactPath(absolute)
	}
	return encoding.FromStandardPath(path.Clean(absolute)) // or some encodings take “..” for a name
}

// toCompare returns two paths of a server in one form. It is an error if one of them says nothing.
func toCompare(begin, written string) (string, string, error) {
	for _, answer := range []string{begin, written} {
		if !strings.HasPrefix(answer, "/") {
			return "", "", wire.Errorf(wire.CodeRemoteError, "the server does not say where a folder is: %q", answer)
		}
	}
	return path.Clean(begin), path.Clean(written), nil
}

func beginsOnSFTP(ctx context.Context, f *sftp.Fs, absolute string) (begin, written string, err error) {
	defer keepOpen(f)()
	client, _, err := askSFTP(ctx, f, "")
	if client == nil {
		return "", "", err
	}
	if begin, err = client.RealPath(pathOnSFTP(f, "")); err == nil {
		written, err = client.RealPath(absolute)
	}
	if errors.Is(err, os.ErrNotExist) {
		err = wire.Errorf(wire.CodePathNotFound, "%q does not exist", absolute)
	}
	return begin, written, err
}

func (b *Backend) beginsOnFTP(ctx context.Context, absolute string) (begin, written string, err error) {
	c, err := b.TakeFTP(ctx, "x") // any name, for which rclone has to ask the server
	if err != nil {
		return "", "", err
	}
	defer c.Close() // it is in another folder now
	ask := func(commands ...string) (at string, err error) {
		answers, err := c.Send(append(commands, "PWD")...)
		if err != nil {
			return "", err
		}
		for _, answer := range answers {
			if !answer.IsDone() {
				return "", wire.Errorf(answer.CodeOr(wire.CodePathNotFound), "the server refuses the folder %q: %s", absolute, answer)
			}
		}
		return quotedIn(answers[len(answers)-1].Text), nil
	}
	var first []string
	if root := b.FTPPath(""); root != "" && root != "." {
		first = []string{"CWD " + root}
	}
	if begin, err = ask(first...); err == nil {
		written, err = ask("CWD " + absolute)
	}
	return begin, written, err
}

// quotedIn returns the path in the answer to PWD. A quote in it is written twice.
func quotedIn(answer string) string {
	from, to := strings.IndexByte(answer, '"'), strings.LastIndexByte(answer, '"')
	if from < 0 || from == to {
		return ""
	}
	return strings.ReplaceAll(answer[from+1:to], `""`, `"`)
}
