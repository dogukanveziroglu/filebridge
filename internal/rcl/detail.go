package rcl

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
)

// Detail asks the server for one name, and never with a list of the folder: a list can hide something without a word, and this is the question
// whose answer has to be right, because things are deleted when it is no. So path_not_found is a proof. The error is errors.ErrUnsupported for
// every backend of which nobody has looked at how it asks, for all wrappers, and for FTP, where rclone answers with a list. S3 has its own in
// the package transfer.
//
// The online services are not here yet. Most of them know only the ids of folders, and rclone remembers which one has which path. If somebody
// has put another folder in the place of one, it would ask in the old one, and hear that nothing is there.
func (b *Backend) Detail(ctx context.Context, path string) (wire.Entry, error) {
	path, err := b.Path(path)
	if err != nil {
		return wire.Entry{}, err
	}
	ctx = b.opening.mark(ctx)
	switch f := b.Fs.(type) {
	case *local.Fs, *sftp.Fs:
		return b.Look(ctx, path)
	case *smb.Fs:
		if isShare(f, path) { // rclone says yes without asking
			return wire.Entry{}, errors.ErrUnsupported
		}
		return b.Look(ctx, path)
	case *webdav.Fs:
		return detailOnDAV(ctx, f, path)
	}
	return wire.Entry{}, errors.ErrUnsupported
}

// CanDetail reports whether Detail can work.
func (b *Backend) CanDetail() bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs, *webdav.Fs:
		return true
	}
	return false
}

// detailOnDAV is Detail for a WebDAV server.
func detailOnDAV(ctx context.Context, f *webdav.Fs, path string) (wire.Entry, error) {
	name := path[strings.LastIndex(path, "/")+1:]
	for isSure := false; ; isSure = true {
		start := time.Now()
		o, isMissing, err := askDAV(ctx, f, path)
		switch {
		case errors.Is(err, fs.ErrorIsDir):
			return withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Folder}), nil
		case err != nil && isInFile(ctx, f, path, err):
			return wire.Entry{}, errMissing(f, path)
		case err != nil:
			return wire.Entry{}, err
		case !isMissing:
			return newEntry(ctx, f, o, name, start), nil
		case isSure:
			return wire.Entry{}, errMissing(f, path)
		}
		// A gateway whose server is away says the same of everything, and so does a server that does not know the address any more. So something
		// around the name has to be there. The server can have come back right before it has said that, so the name gets one more question.
		for above := path; isMissing; {
			if above == "" {
				return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "the server does not show the folder of the connection either, so nobody can tell whether %q exists", path)
			}
			above = above[:max(strings.LastIndexByte(above, '/'), 0)]
			if _, isMissing, err = askDAV(ctx, f, above); err != nil && !errors.Is(err, fs.ErrorIsDir) {
				return wire.Entry{}, err
			}
		}
	}
}

// isInFile reports whether a path leads through a file, so that nothing can have it. Some servers do not say then that there is nothing, but that
// the request is not for such a place. err is that answer.
func isInFile(ctx context.Context, f *webdav.Fs, path string, err error) bool {
	for path != "" && httpStatus(err) == http.StatusMethodNotAllowed {
		path = path[:max(strings.LastIndexByte(path, '/'), 0)]
		isMissing := false
		if _, isMissing, err = askDAV(ctx, f, path); err == nil {
			return !isMissing
		}
	}
	return false
}

// askDAV asks a WebDAV server for one thing. isMissing says that the server has answered that there is none: rclone says the same of an answer
// without anything in it, of an address that is another one now, and of one about something that the server may not tell.
func askDAV(ctx context.Context, f *webdav.Fs, path string) (o fs.Object, isMissing bool, err error) {
	said := &lastStatus{}
	o, err = f.NewObject(context.WithValue(ctx, statusKey{}, said), path)
	switch {
	case err == nil, errors.Is(err, fs.ErrorIsDir), !errors.Is(err, fs.ErrorObjectNotFound):
		return o, false, err
	case said.get() != http.StatusNotFound:
		return nil, false, wire.Errorf(wire.CodeRemoteError, "the server does not say whether %q exists, and its answer has the status %d", path, said.get())
	}
	progress(ctx)
	return nil, true, nil
}

type statusKey struct{}

// lastStatus is what a server has last said about the address that somebody has asked for. If it leads to another one, such as the page of a
// sign-in, what is said there is about something else.
type lastStatus struct {
	mu   sync.Mutex
	code int
}

func (s *lastStatus) get() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

func noteStatus(req *http.Request, resp *http.Response) {
	s, ok := req.Context().Value(statusKey{}).(*lastStatus)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case req.Response != nil: // which has led here
		s.code = req.Response.StatusCode
	case resp != nil:
		s.code = resp.StatusCode
	default:
		s.code = 0
	}
}
