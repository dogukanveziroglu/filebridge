package rcl

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/lib/rest"
)

// smallTogether is how many small files are on their way at the same time: over one connection to an SFTP server, whose requests do not wait for each
// other, and over as many as rclone keeps to a WebDAV server.
const smallTogether, smallOnDAV = 32, 16

// SmallFiles reads files that have a few bytes each and that nobody changes once they are there. Nobody asks what each of them is before, so a server
// that is far away answers for a thousand of them in a few seconds and not in a minute. What could not be read is nil, for whatever reason: the caller
// asks for that alone, and hears why. The error is errors.ErrUnsupported if the backend has nothing better than one after the other, and otherwise one of
// the connection.
func (b *Backend) SmallFiles(ctx context.Context, paths []string, most int64) (contents [][]byte, err error) {
	written := make([]string, len(paths))
	for i, path := range paths {
		if written[i], err = b.Path(path); err != nil {
			return nil, err
		}
	}
	contents = make([][]byte, len(paths))
	switch b.Fs.(type) {
	case *sftp.Fs:
		err = b.WithOwnSFTP(ctx, func(c *pkgsftp.Client, at func(string) string) error {
			var closing sync.WaitGroup
			defer closing.Wait()
			return together(ctx, len(paths), smallTogether, func(i int) error {
				f, err := c.Open(at(written[i]))
				if err != nil {
					return unlessAnswer(err)
				}
				contents[i], err = readSmallOnSFTP(f, most, &closing)
				if err != nil {
					return unlessAnswer(err)
				}
				progress(ctx)
				return nil
			})
		})
	case *webdav.Fs:
		err = together(ctx, len(paths), smallOnDAV, func(i int) error {
			resp, err := b.sendDAV(ctx, &rest.Opts{Method: http.MethodGet, Path: written[i], ExtraHeaders: map[string]string{"Accept-Encoding": "identity"}})
			if status := httpStatus(err); status != 0 && status != http.StatusUnauthorized { // the server has said no to this one
				return nil
			}
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }()
			content, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
			if err != nil {
				return err
			}
			if resp.StatusCode == http.StatusOK && int64(len(content)) <= most {
				contents[i] = content
			}
			return nil
		})
	default:
		return nil, errors.ErrUnsupported
	}
	if err != nil {
		return nil, err
	}
	return contents, nil
}

func readSmallOnSFTP(f interface {
	io.ReaderAt
	io.Closer
}, most int64, closing *sync.WaitGroup) ([]byte, error) {
	content := make([]byte, most+1)
	n, err := f.ReadAt(content, 0)
	// Close invalidates the handle. Only after the read may it run alongside the next request.
	closing.Go(func() { _ = f.Close() })
	if err != nil && err != io.EOF { // a connection that breaks has io.EOF in its error too, and is no end of a file
		return nil, err
	}
	if int64(n) > most {
		return nil, nil
	}
	return content[:n:n], nil
}

// unlessAnswer returns an error that says something about the connection, and nil for one about a file.
func unlessAnswer(err error) error {
	if IsAnswerOfSFTP(err) {
		return nil
	}
	return err
}

// together calls do for each number, some at the same time, and stops at the first error.
func together(ctx context.Context, count, most int, do func(i int) error) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	next := make(chan int)
	var working sync.WaitGroup
	for range min(most, count) {
		working.Go(func() {
			for i := range next {
				if err := do(i); err != nil {
					stop(err)
				}
			}
		})
	}
	for i := range count {
		select {
		case next <- i:
			continue
		case <-ctx.Done():
		}
		break
	}
	close(next)
	working.Wait()
	return context.Cause(ctx)
}
