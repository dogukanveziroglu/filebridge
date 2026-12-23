package rcl

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// This file is all that the packages below internal/rcl see of open backends.

// Backend is the open backend of a connection. All calls that use it at the same time
// share it.
type Backend struct {
	Fs      fs.Fs
	opening *opening
	hashes  func() hash.Set
}

func newBackend(o *opening, f fs.Fs) *Backend {
	return &Backend{Fs: f, opening: o, hashes: sync.OnceValue(f.Hashes)}
}

// Use runs fn on the open backends of one or more connections, in the order of ids. It
// differs from an API call in the time limit without progress, which is long enough for the
// copy of a file: fn has to call Progress for every sign of life. Like Do, it returns when ctx
// ends, even if fn has not, and its error is always a wire.Error, or an OpenError around one.
func (r *Runtime) Use(ctx context.Context, ids []string, fn func(ctx context.Context, backends []*Backend) error) error {
	var calls []*call
	var backends []*Backend
	for _, id := range ids {
		c, err := r.acquireSoon(ctx, id)
		if err != nil {
			for _, c := range calls {
				r.release(c, false)
			}
			return &OpenError{Connection: id, Err: err}
		}
		calls, backends = append(calls, c), append(backends, c.door)
	}
	ctx, cancel := withIdleLimit(ctx, r.limits.transfer)
	defer cancel()
	return r.run(ctx, calls, func(ctx context.Context) error { return fn(ctx, backends) })
}

// OpenError is the error of Use if a connection could not be opened. It says which one.
type OpenError struct {
	Connection string
	Err        error
}

func (e *OpenError) Error() string { return e.Err.Error() }
func (e *OpenError) Unwrap() error { return e.Err }

// acquireSoon is acquire for a transfer. Opening a backend has the time limit of an API call.
func (r *Runtime) acquireSoon(ctx context.Context, id string) (*call, error) {
	asked := time.Now()
	ctx, cancel := withIdleLimit(ctx, r.limits.call)
	defer cancel()
	return r.acquire(ctx, id, asked, r.limits.transfer)
}

// Progress starts the time limit of Use again. Only an answer of a server is progress.
func Progress(ctx context.Context) { progress(ctx) }

// Patience starts the time limit again and makes it longer, until the next progress. It is
// for a question that keeps a healthy server busy without a sign of life.
func Patience(ctx context.Context, extra time.Duration) {
	if extend, ok := ctx.Value(patienceKey{}).(func(time.Duration)); ok {
		extend(extra)
	}
}

// Hashes returns the kinds of hashes that the backend knows. Fs.Hashes must not be called
// directly: the sftp backend asks the server on the first call, without a lock.
func (b *Backend) Hashes() hash.Set { return b.hashes() }

// Any reports whether the backend, or one that it is built on, matches. The features of a
// wrapper do not tell everything about what is below.
func (b *Backend) Any(match func(f fs.Fs) bool) bool {
	b.opening.mu.Lock()
	opened := slices.Clone(b.opening.opened)
	b.opening.mu.Unlock()
	return slices.ContainsFunc(opened, match)
}

// IsDirect reports whether files are uploaded directly to their final name. That is safe in
// object stores, where a file appears when it is complete. Everywhere else a half-written
// file is visible, or nobody knows: rclone sets the flag only for some backends, and not for
// webdav, where it depends on the server. There, only a target that cannot rename leaves no
// choice.
func (b *Backend) IsDirect() bool {
	features := b.Fs.Features()
	return features.Move == nil || features.BucketBased && !b.ShowsUploads()
}

// ShowsUploads reports whether a half-written file is certainly visible.
func (b *Backend) ShowsUploads() bool {
	return b.Any(func(f fs.Fs) bool { return f.Features().PartialUploads })
}

// Path returns a path of the connection as its listings write it. It refuses one that cannot be
// a file or a folder below the root. It has to come before every call of the backend that
// changes something.
func (b *Backend) Path(path string) (string, error) {
	if path == "" {
		return "", wire.Errorf(wire.CodeBadRequest, "the path must not be empty").WithField("path")
	}
	if err := CheckPath(path); err != nil {
		return "", err
	}
	return ownPath(b.Fs, path)
}

// CheckFolder returns nil only if path is certainly a folder, and path_not_found only if
// there is certainly none. Object stores say so for a folder without files.
func (b *Backend) CheckFolder(ctx context.Context, path string) error {
	return checkFolder(b.opening.mark(ctx), b.Fs, path)
}

// Has asks the server for one file or folder, with one request and without reading a folder. It
// is false only if the server says that there is no such item. The error is
// errors.ErrUnsupported if the backend has no such request.
//
// rclone has one only for files. What it answers about a folder is up to the backend, and "not
// found" can mean "no file", or come from a list of the folder above. So this is a list of the
// backends that ask for exactly this path and call a folder a folder. In a wrapper, a folder can
// have another name below than a file (crypt), so none of them is in it.
func (b *Backend) Has(ctx context.Context, path string) (bool, error) {
	if path != "" {
		var err error
		if path, err = b.Path(path); err != nil {
			return false, err
		}
	}
	switch f := b.Fs.(type) {
	case *local.Fs:
		_, err := os.Lstat(pathOnDisk(f, path))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	case *smb.Fs:
		if !strings.Contains(strings.Trim(f.Root()+"/"+path, "/"), "/") {
			return false, errors.ErrUnsupported // a share: rclone says yes without asking
		}
	case *sftp.Fs, *webdav.Fs:
	default:
		return false, errors.ErrUnsupported
	}
	_, err := b.Fs.NewObject(ctx, path)
	switch {
	case err == nil, errors.Is(err, fs.ErrorIsDir):
		return true, nil
	case errors.Is(err, fs.ErrorObjectNotFound):
		return false, nil
	}
	return false, err
}

// Flush returns when a file or a folder of the local disk survives a power failure; for a
// folder, that means the names in it. rclone never waits for the disk, so a copy could be
// verified and still be lost. What a server does with its disk is not in our hands.
func (b *Backend) Flush(path string) error {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return nil
	}
	name, mode := pathOnDisk(disk, path), os.O_RDONLY
	if runtime.GOOS == "windows" {
		// Windows wants the right to write, and has no such call for folders.
		if info, err := os.Stat(name); err != nil || info.IsDir() {
			return err
		}
		mode = os.O_RDWR
	}
	f, err := os.OpenFile(name, mode, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
		err = nil // some file systems, mostly those in a network, have no such call
	}
	return errors.Join(err, f.Close())
}

// RenameOnDisk gives a file of the local disk another name in its folder. If that name is
// taken, also by a link to nowhere, the error is os.ErrExist and nothing has changed, even if
// it was taken a moment ago. rclone can only look first and then replace what is there. The
// error is errors.ErrUnsupported if the file system has no such call; NFS, for example.
func (b *Backend) RenameOnDisk(from, to string) error {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return errors.ErrUnsupported
	}
	from, to = pathOnDisk(disk, from), pathOnDisk(disk, to)
	if err := renameNoReplace(from, to); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// OnDisk returns the full name of a file or folder of the local disk, which need not exist. For all
// other backends it is empty.
func (b *Backend) OnDisk(path string) (string, error) {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return "", nil
	}
	path, err := ownPath(disk, path)
	if err != nil {
		return "", err
	}
	return pathOnDisk(disk, path), nil
}

// Find returns a file and its entry, as a listing shows it. The error is path_not_found only
// if there is certainly no such file.
func (b *Backend) Find(ctx context.Context, path string) (fs.Object, wire.Entry, error) {
	path, err := b.Path(path)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	ctx = b.opening.mark(ctx)
	start := time.Now()
	o, err := b.Fs.NewObject(ctx, path)
	switch {
	case err == nil && !o.Storable():
		// Reading from a pipe, for example, can wait for ever.
		return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is not a regular file", path)
	case err == nil:
		return o, newEntry(ctx, b.Fs, o, path[strings.LastIndex(path, "/")+1:], start), nil
	case !isNotFound(err) && !errors.Is(err, fs.ErrorIsDir) && !errors.Is(err, fs.ErrorNotAFile):
		return nil, wire.Entry{}, err
	}
	progress(ctx) // the server has just answered
	entry, err := lookUp(ctx, b.Fs, path)
	switch {
	case err != nil:
		return nil, wire.Entry{}, err
	case entry.Kind == wire.Folder:
		return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is a folder", path)
	default:
		return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is there but cannot be opened", path)
	}
}
